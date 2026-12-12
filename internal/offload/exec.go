package offload

// GeneratedExecWorkflow is the shared no-YAML offload shape used by the CLI
// and MCP: one fleet job that runs the caller's shell command, optionally
// publishes build outputs and then holds a static file server open for
// preview exposure.

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"path"
	"strings"
	"time"
)

// GeneratedWorkflowLabel is the client-supplied display label for the shared
// no-YAML offload shape. The control plane stores inline YAML under a
// content-addressed .kern/exec/<digest>.yml row instead.
const GeneratedWorkflowLabel = ".kern/exec.generated.yml"

// CleanServeDir constrains the generated static root to the uploaded
// workspace. Backslashes are accepted so Windows-local agents can pass the
// same relative shape they use locally.
func CleanServeDir(raw string) (string, error) {
	raw = strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if raw == "" {
		return "", nil
	}
	clean := path.Clean(raw)
	if path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("serve directory must be workspace-relative")
	}
	return clean, nil
}

func yamlSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func indentBlock(text, indent string) string {
	text = strings.TrimRight(text, "\n")
	lines := strings.Split(text, "\n")
	var b strings.Builder
	for _, line := range lines {
		b.WriteString(indent)
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if strings.IndexFunc(s, func(r rune) bool {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return false
		}
		return !strings.ContainsRune("_-./:=+,@", r)
	}) == -1 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// DefaultServePort picks a high port for generated static previews. Trusted
// jobs share the runner host network, so a fixed 4173 collides whenever two
// preview jobs land on one runner.
func DefaultServePort() int {
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 4173
	}
	return 20000 + int(binary.LittleEndian.Uint16(b[:])%40000)
}

// previewServerJS is dependency-free because the default ubuntu image ships
// no python or static-file server. KERN provisioned node is already part of
// the runner contract.
const previewServerJS = `const http = require('http');
const fs = require('fs');
const path = require('path');

const root = fs.realpathSync(path.resolve(process.argv[2] || '.'));
const port = Number(process.argv[3] || 4173);
const types = {
  '.html': 'text/html; charset=utf-8', '.js': 'text/javascript', '.mjs': 'text/javascript',
  '.css': 'text/css', '.json': 'application/json', '.svg': 'image/svg+xml',
  '.png': 'image/png', '.jpg': 'image/jpeg', '.jpeg': 'image/jpeg', '.gif': 'image/gif',
  '.ico': 'image/x-icon', '.wasm': 'application/wasm', '.map': 'application/json',
  '.txt': 'text/plain; charset=utf-8', '.woff': 'font/woff', '.woff2': 'font/woff2',
};

function send(res, status, body) {
  res.writeHead(status, {'content-type': 'text/plain; charset=utf-8', 'cache-control': 'no-store'});
  res.end(body);
}

http.createServer((req, res) => {
  try {
    const pathname = decodeURIComponent(new URL(req.url, 'http://preview').pathname);
    let file = path.resolve(root, '.' + pathname);
    if (fs.existsSync(file) && fs.statSync(file).isDirectory()) file = path.join(file, 'index.html');
    if (!fs.existsSync(file) && !path.extname(file)) file = path.join(root, 'index.html');
    const real = fs.realpathSync(file);
    if (real !== root && !real.startsWith(root + path.sep)) return send(res, 403, 'forbidden\n');
    if (!fs.statSync(real).isFile()) return send(res, 404, 'not found\n');
    res.writeHead(200, {
      'content-type': types[path.extname(real).toLowerCase()] || 'application/octet-stream',
      'cache-control': 'no-store',
    });
    fs.createReadStream(real).pipe(res);
  } catch (_) {
    send(res, 404, 'not found\n');
  }
}).listen(port, '127.0.0.1', () => console.log('preview server listening on ' + port));
`

// GeneratedExecWorkflow is the no-YAML offload path: one fleet job that runs
// the caller's shell command, optionally publishes build outputs and then
// holds a static file server open for preview exposure.
//
// tunnelPort > 0 adds a Cloudflare quick tunnel to that port: a zero-setup
// public https://*.trycloudflare.com URL, printed in the job log as
// "KERN preview: <url>". Used when the control plane has no KERN_PREVIEW_URL.
//
// previewTTL > 0 bounds the serving phase: the static server (serveDir) or,
// for --expose, the whole command is stopped after that long and the job
// finishes successfully, which also ends its preview URL.
func GeneratedExecWorkflow(command string, runsOn, artifacts []string, serveDir string, servePort, tunnelPort int, previewTTL time.Duration) string {
	var b strings.Builder
	b.WriteString("name: kern exec\n")
	b.WriteString("on: workflow_dispatch\n")
	b.WriteString("jobs:\n  exec:\n    name: kern exec\n")
	labels := make([]string, len(runsOn))
	for i, label := range runsOn {
		labels[i] = yamlSingle(label)
	}
	b.WriteString("    runs-on: [" + strings.Join(labels, ", ") + "]\n")
	b.WriteString("    timeout-minutes: 360\n")
	b.WriteString("    steps:\n")
	b.WriteString("      - name: Run command\n        run: |\n")
	if tunnelPort > 0 && serveDir == "" {
		b.WriteString(indentBlock(QuickTunnelScript(tunnelPort), "          "))
	}
	if previewTTL > 0 && serveDir == "" {
		// --expose: the command is the server, so it is what expires.
		b.WriteString("          kern_cmd=\"${RUNNER_TEMP:-/tmp}/kern-exec-command.sh\"\n")
		b.WriteString("          cat > \"$kern_cmd\" <<'KERN_EXEC_COMMAND_EOF'\n")
		b.WriteString(indentBlock(command, "          "))
		b.WriteString("          KERN_EXEC_COMMAND_EOF\n")
		b.WriteString(indentBlock(expireAfter(previewTTL, `bash -eo pipefail "$kern_cmd"`), "          "))
	} else {
		b.WriteString(indentBlock(command, "          "))
	}
	if len(artifacts) > 0 {
		b.WriteString("      - name: Upload result artifacts\n")
		b.WriteString("        uses: actions/upload-artifact@v4\n")
		b.WriteString("        with:\n")
		b.WriteString("          name: kern-exec-result\n")
		b.WriteString("          path: |\n")
		b.WriteString(indentBlock(strings.Join(artifacts, "\n"), "            "))
		b.WriteString("          if-no-files-found: warn\n")
	}
	if serveDir != "" {
		b.WriteString("      - name: Serve preview\n        run: |\n")
		if tunnelPort > 0 {
			b.WriteString(indentBlock(QuickTunnelScript(tunnelPort), "          "))
		}
		b.WriteString("          cat > /tmp/kern-preview-server.js <<'KERN_PREVIEW_EOF'\n")
		b.WriteString(indentBlock(previewServerJS, "          "))
		b.WriteString("          KERN_PREVIEW_EOF\n")
		fmt.Fprintf(&b, "          echo 'KERN preview server listening on port %d'\n", servePort)
		server := fmt.Sprintf("node /tmp/kern-preview-server.js %s %d", shellQuote(serveDir), servePort)
		if previewTTL > 0 {
			b.WriteString(indentBlock(expireAfter(previewTTL, server), "          "))
		} else {
			b.WriteString("          exec " + server + "\n")
		}
	}
	return b.String()
}

// MaxPreviewTTL is the generated job's own timeout; a preview cannot outlive it.
const MaxPreviewTTL = 6 * time.Hour

// MinPreviewTTL leaves room for a new quick-tunnel name to propagate (up to
// about a minute) and for someone to actually open it.
const MinPreviewTTL = 5 * time.Minute

// DefaultPreviewTTL keeps a forgotten preview from staying public for hours.
const DefaultPreviewTTL = time.Hour

// ExpiredPrefix marks the job-log line printed when a preview's TTL ends.
const ExpiredPrefix = "KERN preview expired after "

// expireAfter runs cmd under timeout(1) and turns expiry into a clean step
// success. timeout signals its whole process group, so dev servers spawned
// through npm/pnpm die too.
func expireAfter(ttl time.Duration, cmd string) string {
	return fmt.Sprintf(`kern_status=0
timeout -k 15 %d %s || kern_status=$?
if [ "$kern_status" -eq 124 ] || [ "$kern_status" -eq 137 ]; then
  echo "%s%s; the preview URL is closed"
  exit 0
fi
exit "$kern_status"
`, int(ttl.Seconds()), cmd, ExpiredPrefix, FormatTTL(ttl))
}

// FormatTTL renders 1h0m0s as 1h, 90m as 1h30m.
func FormatTTL(d time.Duration) string {
	s := d.Round(time.Second).String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// QuickTunnelPrefix marks the job-log line that carries a quick-tunnel URL.
const QuickTunnelPrefix = "KERN preview: "

// cloudflared is pinned and checksum-verified; the binary is cached on the
// runner's persistent cache mount so repeat previews skip the download.
const (
	cloudflaredVersion     = "2026.12.0"
	cloudflaredAMD64SHA256 = "55a73f40dfac9bee4a3bde83d8e8ff9364ba35816c4921adca949dc4fb9ba3ef"
	cloudflaredARM64SHA256 = "113022beb797eb4bb1fa4a32f451aac7ea013dbfad1a55ee22b59c424bf2d373"
)

// QuickTunnelScript starts a Cloudflare quick tunnel to 127.0.0.1:port in
// the background and prints the public URL. It never fails the step: a
// preview problem must not break the build it decorates.
func QuickTunnelScript(port int) string {
	return fmt.Sprintf(`# Zero-setup public preview URL through a Cloudflare quick tunnel.
(
  set +e
  case "$(uname -m)" in
    x86_64|amd64) a=amd64 s=%[2]s ;;
    aarch64|arm64) a=arm64 s=%[3]s ;;
    *) echo "KERN preview unavailable: unsupported CPU $(uname -m)"; exit 0 ;;
  esac
  d="${KERN_CACHE_DIR:-}"
  { [ -n "$d" ] && [ -w "$d" ]; } || d="${RUNNER_TEMP:-/tmp}"
  bin="$d/cloudflared-%[1]s-$a"
  if ! { [ -x "$bin" ] && echo "$s  $bin" | sha256sum -c --status; } 2>/dev/null; then
    tmp="$bin.$$"
    if curl -fsSL --retry 3 -o "$tmp" "https://github.com/cloudflare/cloudflared/releases/download/%[1]s/cloudflared-linux-$a" &&
      echo "$s  $tmp" | sha256sum -c --status && chmod +x "$tmp" && mv -f "$tmp" "$bin"; then :; else
      rm -f "$tmp"; echo "KERN preview unavailable: cloudflared download failed"; exit 0
    fi
  fi
  log="${RUNNER_TEMP:-/tmp}/kern-quick-tunnel-$$.log"
  "$bin" tunnel --no-autoupdate --url http://127.0.0.1:%[4]d >"$log" 2>&1 &
  for _ in $(seq 90); do
    u=$(grep -o 'https://[a-z0-9]*-[a-z0-9-]*\.trycloudflare\.com' "$log" 2>/dev/null | head -n1)
    if [ -n "$u" ]; then echo "%[5]s$u"; exit 0; fi
    sleep 1
  done
  echo "KERN preview unavailable: cloudflared printed no URL"; tail -n 20 "$log"
) &
`, cloudflaredVersion, cloudflaredAMD64SHA256, cloudflaredARM64SHA256, port, QuickTunnelPrefix)
}
