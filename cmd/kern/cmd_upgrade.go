package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dvorinka/kern/internal/version"
)

// cmdUpgrade self-updates the CLI from the latest GitHub release (#376):
// picks the archive for GOOS/GOARCH, verifies it against the release's
// SHA256SUMS, extracts the kern binary and swaps it in for the running one.
func (c *cli) cmdUpgrade(ctx context.Context, args []string) error {
	opts, _ := parseFlagsEx(args, []string{"check"})
	if opts["check"] == "true" {
		if err := c.requireAuth(); err != nil {
			return err
		}
		var out map[string]any
		if err := c.api().get(ctx, "/instance/update", nil, &out); err != nil {
			return err
		}
		c.orJSON(out, func() {
			current, _ := out["current"].(string)
			latest, _ := out["latest"].(string)
			available, _ := out["update_available"].(bool)
			if latest == "" {
				latest = fmt.Sprint(out["version"])
			}
			fmt.Printf("current %s latest %s update_available=%v\n", first(current, version.Version), latest, available)
		})
		return nil
	}
	const repo = "Dvorinka/kern"
	var rel struct {
		TagName string `json:"tag_name"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := getJSON(ctx, "https://api.github.com/repos/"+repo+"/releases/latest", &rel); err != nil {
		return fmt.Errorf("release lookup: %w", err)
	}
	if rel.TagName == version.Version {
		fmt.Println("already on", version.Version)
		return nil
	}
	urls := map[string]string{}
	names := make([]string, 0, len(rel.Assets))
	for _, a := range rel.Assets {
		urls[a.Name] = a.BrowserDownloadURL
		names = append(names, a.Name)
	}
	asset := pickUpgradeAsset(names, rel.TagName, runtime.GOOS, runtime.GOARCH)
	if asset == "" {
		return fmt.Errorf("release %s has no archive for %s/%s", rel.TagName, runtime.GOOS, runtime.GOARCH)
	}
	if urls["SHA256SUMS"] == "" {
		return fmt.Errorf("release %s ships no SHA256SUMS; refusing to install unverified", rel.TagName)
	}
	sums, err := download(ctx, urls["SHA256SUMS"], 1<<20)
	if err != nil {
		return fmt.Errorf("SHA256SUMS: %w", err)
	}
	want := checksumFor(string(sums), asset)
	if want == "" {
		return fmt.Errorf("SHA256SUMS has no entry for %s", asset)
	}

	self, err := os.Executable()
	if err != nil {
		return err
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return err
	}
	fmt.Printf("downloading %s (%s)\n", rel.TagName, asset)
	archive, err := download(ctx, urls[asset], 512<<20)
	if err != nil {
		return fmt.Errorf("download %s: %w", asset, err)
	}
	sum := sha256.Sum256(archive)
	if got := hex.EncodeToString(sum[:]); !strings.EqualFold(got, want) {
		return fmt.Errorf("checksum mismatch for %s: got %s, want %s", asset, got, want)
	}
	fmt.Println("checksum verified")

	bin := "kern"
	if runtime.GOOS == "windows" {
		bin = "kern.exe"
	}
	tmp, err := os.CreateTemp(filepath.Dir(self), ".kern-upgrade-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := extractBinary(asset, archive, bin, tmp); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := replaceExecutable(tmp.Name(), self); err != nil {
		return fmt.Errorf("replace %s: %w", self, err)
	}
	fmt.Printf("kern %s -> %s\n", version.Version, rel.TagName)
	return nil
}

// pickUpgradeAsset prefers the CLI-only archive and falls back to the full
// bundle (kern, kern-api, kern-runner, kern-migrate) older releases ship.
func pickUpgradeAsset(names []string, tag, goos, goarch string) string {
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	for _, n := range []string{
		fmt.Sprintf("kern-cli-%s-%s-%s.zip", tag, goos, goarch),
		fmt.Sprintf("kern-cli-%s-%s-%s.tar.gz", tag, goos, goarch),
		fmt.Sprintf("kern-%s-%s-%s.tar.gz", tag, goos, goarch),
	} {
		if have[n] {
			return n
		}
	}
	return ""
}

// checksumFor returns the sha256 sha256sum(1) listed for name, or "".
func checksumFor(sums, name string) string {
	for _, line := range strings.Split(sums, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			return f[0]
		}
	}
	return ""
}

// extractBinary copies the entry whose base name is bin out of a .zip or
// .tar.gz archive held in memory.
func extractBinary(archiveName string, archive []byte, bin string, w io.Writer) error {
	if strings.HasSuffix(archiveName, ".zip") {
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return err
		}
		for _, f := range zr.File {
			if path.Base(f.Name) != bin || f.FileInfo().IsDir() {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return err
			}
			defer rc.Close()
			_, err = io.Copy(w, rc)
			return err
		}
		return fmt.Errorf("%s not found in %s", bin, archiveName)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("%s not found in %s", bin, archiveName)
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeReg && path.Base(h.Name) == bin {
			_, err = io.Copy(w, tr)
			return err
		}
	}
}

// replaceExecutable swaps newPath in for self. Windows cannot overwrite a
// running .exe but can rename it, so the old binary is moved aside first.
func replaceExecutable(newPath, self string) error {
	if runtime.GOOS != "windows" {
		return os.Rename(newPath, self)
	}
	old := self + ".old"
	_ = os.Remove(old) // left by the previous upgrade; may still be locked
	if err := os.Rename(self, old); err != nil {
		return err
	}
	if err := os.Rename(newPath, self); err != nil {
		_ = os.Rename(old, self)
		return err
	}
	return nil
}

func getJSON(ctx context.Context, url string, v any) error {
	body, err := download(ctx, url, 4<<20)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, v)
}

func download(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json, application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("response exceeds %d bytes", limit)
	}
	return body, nil
}
