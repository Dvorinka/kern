package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"testing"
)

func TestPickUpgradeAsset(t *testing.T) {
	const tag = "v0.24.0"
	full := "kern-v0.24.0-windows-arm64.tar.gz"
	cliZip := "kern-cli-v0.24.0-windows-arm64.zip"
	if got := pickUpgradeAsset([]string{"SHA256SUMS", full, cliZip}, tag, "windows", "arm64"); got != cliZip {
		t.Fatalf("want CLI zip, got %q", got)
	}
	// Releases before CLI-only archives still upgrade from the full bundle.
	if got := pickUpgradeAsset([]string{"SHA256SUMS", "kern-v0.23.6-linux-amd64.tar.gz"}, "v0.23.6", "linux", "amd64"); got != "kern-v0.23.6-linux-amd64.tar.gz" {
		t.Fatalf("want full bundle fallback, got %q", got)
	}
	if got := pickUpgradeAsset([]string{"kern-v0.24.0-linux-amd64.tar.gz"}, tag, "linux", "arm64"); got != "" {
		t.Fatalf("wrong arch must not match, got %q", got)
	}
}

func TestChecksumFor(t *testing.T) {
	sums := "aaa  kern-v1-linux-amd64.tar.gz\nbbb *kern-cli-v1-linux-amd64.tar.gz\n"
	if got := checksumFor(sums, "kern-cli-v1-linux-amd64.tar.gz"); got != "bbb" {
		t.Fatalf("got %q", got)
	}
	if got := checksumFor(sums, "kern-v1-linux-amd64"); got != "" {
		t.Fatalf("prefix must not match, got %q", got)
	}
}

func TestExtractBinary(t *testing.T) {
	var tgz bytes.Buffer
	gz := gzip.NewWriter(&tgz)
	tw := tar.NewWriter(gz)
	for _, f := range []struct{ name, body string }{{"./kern-api", "api"}, {"./kern", "cli"}} {
		_ = tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(f.body))
	}
	tw.Close()
	gz.Close()
	var out bytes.Buffer
	if err := extractBinary("x.tar.gz", tgz.Bytes(), "kern", &out); err != nil || out.String() != "cli" {
		t.Fatalf("tar.gz: %q, %v", out.String(), err)
	}

	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	w, _ := zw.Create("kern.exe")
	_, _ = w.Write([]byte("win"))
	zw.Close()
	out.Reset()
	if err := extractBinary("x.zip", zbuf.Bytes(), "kern.exe", &out); err != nil || out.String() != "win" {
		t.Fatalf("zip: %q, %v", out.String(), err)
	}
	if err := extractBinary("x.zip", zbuf.Bytes(), "kern", &out); err == nil {
		t.Fatal("missing binary must error")
	}
}
