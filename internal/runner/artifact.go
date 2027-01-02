package runner

// actions/upload-artifact and actions/download-artifact, executed natively on the
// runner host: the workspace lives outside the container, so globbing and tar
// happen here. Uploads stream to the control plane, which owns blob storage.

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/dvorinka/kern/internal/archivex"
	"github.com/klauspost/compress/zstd"
)

func (e *executor) artifactUpload(step StepSpec) (string, int) {
	name := withString(step, "name", "artifact")
	paths := withLines(step, "path")
	if len(paths) == 0 {
		return "failure", 1
	}
	ws := filepath.Join(e.workRoot(), "workspace")
	files, err := collectArtifactFiles(ws, paths)
	if err != nil {
		e.logStep(step, "KERN: "+err.Error())
		return "failure", 1
	}
	if len(files) == 0 {
		switch withString(step, "if-no-files-found", "warn") {
		case "error":
			e.logStep(step, "KERN: error: no files were found for artifact path(s)")
			return "failure", 1
		case "ignore":
			return "success", 0
		default:
			e.logStep(step, "KERN: warning: no files were found for artifact path(s)")
			return "success", 0
		}
	}
	tmpFile, err := os.CreateTemp(e.workRoot(), "artifact-upload-*.tar.zst")
	if err != nil {
		e.logStep(step, "KERN: pack artifact: "+err.Error())
		return "failure", 1
	}
	tmp := tmpFile.Name()
	_ = tmpFile.Close()
	if err := tarCompressed(files, tmp, "zstd"); err != nil {
		os.Remove(tmp)
		e.logStep(step, "KERN: pack artifact: "+err.Error())
		return "failure", 1
	}
	defer os.Remove(tmp)
	retention, _ := strconv.Atoi(withString(step, "retention-days", "0"))
	if err := e.c.uploadArtifact(context.Background(), e.jobID, name, tmp, retention); err != nil {
		e.logStep(step, "KERN: upload artifact: "+err.Error())
		return "failure", 1
	}
	e.logStep(step, fmt.Sprintf("KERN: uploaded artifact %q (%d files)", name, len(files)))
	return "success", 0
}

func (e *executor) artifactDownload(step StepSpec) (string, int) {
	name := withString(step, "name", "")
	dest := withString(step, "path", ".")
	ws := filepath.Join(e.workRoot(), "workspace")
	destRel := filepath.Clean(dest)
	if destRel == ".." || strings.HasPrefix(destRel, ".."+string(filepath.Separator)) || filepath.IsAbs(destRel) {
		return "failure", 1
	}
	var names []string
	if name != "" {
		names = []string{name}
	} else {
		list, err := e.c.listArtifacts(context.Background(), e.jobID)
		if err != nil || len(list) == 0 {
			e.logStep(step, "KERN: no artifacts in this run to download")
			return "success", 0
		}
		names = selectArtifactNames(list, withString(step, "pattern", ""))
		if len(names) == 0 {
			e.logStep(step, "KERN: no artifacts match pattern "+withString(step, "pattern", ""))
			return "success", 0
		}
	}
	mergeMultiple := withBool(step, "merge-multiple", false)
	for i, n := range names {
		tmp := filepath.Join(e.workRoot(), fmt.Sprintf("dl-%d.tar.gz", i))
		if err := e.c.downloadArtifact(context.Background(), e.jobID, n, tmp); err != nil {
			e.logStep(step, "KERN: download artifact "+n+": "+err.Error())
			return "failure", 1
		}
		rel := destRel
		if name == "" && !mergeMultiple {
			rel = filepath.Join(destRel, n) // GitHub: unnamed non-merged download extracts each into <name>/
		}
		if err := untarGzWithin(tmp, ws, rel); err != nil {
			e.logStep(step, "KERN: extract artifact: "+err.Error())
			return "failure", 1
		}
		chownTree(filepath.Join(ws, rel), e.execUID()) // extract ran as runner user (#369)
		os.Remove(tmp)
	}
	e.logStep(step, fmt.Sprintf("KERN: downloaded %d artifact(s) into %s", len(names), dest))
	return "success", 0
}

func (e *executor) logStep(step StepSpec, msg string) {
	_ = e.c.appendLog(context.Background(), e.jobID, step.Number, []byte(msg+"\n"))
}

// selectArtifactNames implements actions/download-artifact's glob pattern
// filter. Empty pattern selects every artifact in the run.
func selectArtifactNames(all []string, pattern string) []string {
	if strings.TrimSpace(pattern) == "" {
		return all
	}
	var out []string
	for _, name := range all {
		if ok, err := doublestar.Match(pattern, name); err == nil && ok {
			out = append(out, name)
		}
	}
	return out
}

func withBool(s StepSpec, key string, def bool) bool {
	v, ok := s.With[key]
	if !ok {
		return def
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		if b, err := strconv.ParseBool(t); err == nil {
			return b
		}
	}
	return def
}

func withString(s StepSpec, key, def string) string {
	if v, ok := s.With[key]; ok {
		if str, ok := v.(string); ok && strings.TrimSpace(str) != "" {
			return str
		}
	}
	return def
}

func withLines(s StepSpec, key string) []string {
	v, ok := s.With[key]
	if !ok {
		return nil
	}
	var out []string
	add := func(str string) {
		for _, line := range strings.Split(str, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				out = append(out, line)
			}
		}
	}
	switch t := v.(type) {
	case string:
		add(t)
	case []any:
		for _, item := range t {
			if str, ok := item.(string); ok {
				add(str)
			}
		}
	}
	return out
}

type artifactEntry struct {
	file, root string
	// prefix is an optional archive path prefix (POSIX slashes) for entries
	// stored under a marker directory, e.g. cache paths under ~.
	prefix string
	// workspace is the lexical artifact workspace used to derive the path
	// opened beneath its canonical root. It is set only where the platform
	// can enforce that resolution atomically (Linux openat2).
	workspace string
}

// collectArtifactFiles expands exact directory matches and keeps host-side
// artifact globbing inside the workspace. The workflow file is untrusted input,
// and the glob runs on the runner host rather than inside the job container.
func collectArtifactFiles(ws string, paths []string) ([]artifactEntry, error) {
	wsAbs, err := filepath.Abs(ws)
	if err != nil {
		return nil, err
	}
	wsReal, err := filepath.EvalSymlinks(wsAbs)
	if err != nil {
		return nil, err
	}
	withinWorkspace := func(file string) bool {
		real, err := filepath.EvalSymlinks(file)
		if err != nil {
			return false
		}
		rel, err := filepath.Rel(wsReal, real)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}

	var files []artifactEntry
	seen := map[string]bool{}
	add := func(file, root string) {
		key := file + "\x00" + root
		if !seen[key] && withinWorkspace(file) {
			seen[key] = true
			entry := artifactEntry{file: file, root: filepath.Join(ws, root)}
			if runtime.GOOS == "linux" {
				entry.workspace = wsAbs
			}
			files = append(files, entry)
		}
	}
	for _, p := range paths {
		if !artifactPathSafe(p) {
			return nil, fmt.Errorf("artifact path %q escapes the workspace", p)
		}
		literal := p
		if i := strings.IndexAny(p, "*?["); i >= 0 {
			literal = p[:i]
		}
		var root string
		if info, err := os.Stat(filepath.Join(ws, literal)); err == nil && info.IsDir() {
			root = filepath.Clean(literal)
		} else if i := strings.LastIndex(literal, "/"); i >= 0 {
			root = filepath.Clean(literal[:i])
		} else {
			root = "."
		}
		matches, err := doublestar.FilepathGlob(filepath.Join(ws, p))
		if err != nil {
			return nil, fmt.Errorf("invalid artifact pattern %q", p)
		}
		for _, m := range matches {
			info, err := os.Lstat(m)
			if err != nil {
				continue
			}
			if !info.IsDir() {
				add(m, root)
				continue
			}
			_ = filepath.Walk(m, func(file string, info os.FileInfo, err error) error {
				if err == nil && !info.IsDir() {
					add(file, root)
				}
				return nil
			})
		}
	}
	return files, nil
}

func artifactPathSafe(p string) bool {
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) || (len(p) > 1 && p[1] == ':') {
		return false
	}
	for _, part := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return false
		}
	}
	return true
}

func tarGz(files []artifactEntry, out string) error {
	return tarCompressed(files, out, "gzip")
}

// tarCompressed packs files into a tar stream under the named codec —
// "gzip" or "zstd" (#369). zstd needs klauspost/compress (already an
// indirect dep); the frames self-describe so restore sniffs instead of
// trusting a filename.
func tarCompressed(files []artifactEntry, out, codec string) error {
	fh, err := os.Create(out)
	if err != nil {
		return err
	}
	defer fh.Close()
	var cw io.Writer
	var closeCodec func() error
	if codec == "zstd" {
		conc := min(runtime.GOMAXPROCS(0), 4)
		if conc < 1 {
			conc = 1
		}
		zw, zerr := zstd.NewWriter(fh, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(conc))
		if zerr != nil {
			return zerr
		}
		cw, closeCodec = zw, zw.Close
	} else {
		gw, gerr := gzip.NewWriterLevel(fh, gzip.BestSpeed)
		if gerr != nil {
			return gerr
		}
		cw, closeCodec = gw, gw.Close
	}
	tw := tar.NewWriter(cw)
	for _, f := range files {
		// Lstat preserves symlinks — node_modules/.bin and .pnpm are
		// symlink forests; Stat+IsRegular silently stripped them (#369).
		info, err := os.Lstat(f.file)
		if err != nil || info.IsDir() {
			continue
		}
		var link string
		if info.Mode()&os.ModeSymlink != 0 {
			if link, err = os.Readlink(f.file); err != nil {
				continue
			}
		}
		rel, err := filepath.Rel(f.root, f.file)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if f.prefix != "" {
			hdr.Name = strings.TrimSuffix(f.prefix, "/") + "/" + hdr.Name
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeSymlink {
			continue // header carries the link target; no body
		}
		src, err := openArtifactContent(f)
		if err != nil {
			return err
		}
		if _, err := io.Copy(tw, src); err != nil {
			src.Close()
			return err
		}
		src.Close()
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return closeCodec()
}

func untarGz(archive, dest string) error {
	_, err := archivex.ExtractAuto(archive, dest)
	return err
}

func untarAuto(archive, dest string) error {
	_, err := archivex.ExtractAuto(archive, dest)
	return err
}

func untarGzWithin(archive, root, rel string) error {
	_, err := archivex.ExtractAutoWithin(archive, root, rel)
	return err
}
