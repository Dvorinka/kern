package runner

// actions/upload-artifact and actions/download-artifact, executed natively on the
// runner host: the workspace lives outside the container, so globbing and tar
// happen here. Uploads stream to the control plane, which owns blob storage.

import (
	"archive/tar"
	"compress/gzip"

	"context"
	"fmt"
	"github.com/klauspost/compress/zstd"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

func (e *executor) artifactUpload(step StepSpec) (string, int) {
	name := withString(step, "name", "artifact")
	paths := withLines(step, "path")
	if len(paths) == 0 {
		return "failure", 1
	}
	ws := filepath.Join(e.workRoot(), "workspace")
	// GitHub stores files relative to each search path's literal root
	// (dist/** -> version.txt, not dist/version.txt).
	var files []artifactEntry
	for _, p := range paths {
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
			e.logStep(step, "KERN: invalid artifact pattern "+p)
			return "failure", 1
		}
		for _, m := range matches {
			files = append(files, artifactEntry{file: m, root: filepath.Join(ws, root)})
		}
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
	tmp := filepath.Join(e.workRoot(), name+".tar.gz")
	if err := tarGz(files, tmp); err != nil {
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
	target := filepath.Join(ws, filepath.Clean(dest))
	if strings.HasPrefix(filepath.Clean(dest), "..") {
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
	for _, n := range names {
		tmp := filepath.Join(e.workRoot(), "dl-"+n+".tar.gz")
		if err := e.c.downloadArtifact(context.Background(), e.jobID, n, tmp); err != nil {
			e.logStep(step, "KERN: download artifact "+n+": "+err.Error())
			return "failure", 1
		}
		dir := target
		if name == "" && !mergeMultiple {
			dir = filepath.Join(target, n) // GitHub: unnamed non-merged download extracts each into <name>/
		}
		if err := untarGz(tmp, dir); err != nil {
			e.logStep(step, "KERN: extract artifact: "+err.Error())
			return "failure", 1
		}
		chownTree(dir, e.execUID()) // extract ran as runner user (#369)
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

type artifactEntry struct{ file, root string }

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
		zw, zerr := zstd.NewWriter(fh)
		if zerr != nil {
			return zerr
		}
		cw, closeCodec = zw, zw.Close
	} else {
		gw := gzip.NewWriter(fh)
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
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeSymlink {
			continue // header carries the link target; no body
		}
		src, err := os.Open(f.file)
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
	return untarAuto(archive, dest)
}

// untarAuto extracts a tar archive compressed with gzip or zstd — the
// codec is sniffed from the frame magic so writers can switch codecs
// without breaking older blobs (#369).
func untarAuto(archive, dest string) error {
	fh, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer fh.Close()
	var magic [4]byte
	if _, err := io.ReadFull(fh, magic[:]); err != nil {
		return err
	}
	if _, err := fh.Seek(0, io.SeekStart); err != nil {
		return err
	}
	var cr io.Reader
	var gz *gzip.Reader
	var zd *zstd.Decoder
	if magic == [4]byte{0x28, 0xB5, 0x2F, 0xFD} {
		if zd, err = zstd.NewReader(fh); err != nil {
			return err
		}
		defer zd.Close()
		cr = zd
	} else {
		if gz, err = gzip.NewReader(fh); err != nil {
			return err
		}
		defer gz.Close()
		cr = gz
	}
	root, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	tr := tar.NewReader(cr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(hdr.Name)
		if name == "." || strings.HasPrefix(name, "..") || filepath.IsAbs(name) {
			continue // path traversal guard
		}
		path := filepath.Join(root, name)
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(path, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode)&0o777)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			out.Close()
		case tar.TypeSymlink:
			// Source bundles (kern exec) carry repo symlinks; keep only ones
			// whose target resolves inside the destination.
			resolved := filepath.Clean(filepath.Join(filepath.Dir(path), hdr.Linkname))
			if filepath.IsAbs(hdr.Linkname) ||
				resolved != root && !strings.HasPrefix(resolved, root+string(os.PathSeparator)) {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			_ = os.Remove(path)
			if err := os.Symlink(hdr.Linkname, path); err != nil {
				return err
			}
		}
	}
}
