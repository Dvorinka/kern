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

// execCache is a dependency cache the generated workflow restores and saves
// when its lockfiles exist. KERN caches only workspace paths, so each tool's
// home is pointed at .kern-cache/ (see execCacheEnv) instead of ~/.
type execCache struct {
	name     string
	paths    []string
	keyFiles []string // hashFiles patterns; also gate the step
}

var execCaches = []execCache{
	{"Gradle", []string{".kern-cache/gradle/caches", ".kern-cache/gradle/wrapper"},
		[]string{"**/*.gradle", "**/*.gradle.kts", "**/gradle-wrapper.properties", "**/libs.versions.toml"}},
	{"npm", []string{".kern-cache/npm"}, []string{"**/package-lock.json"}},
	{"pnpm", []string{".kern-cache/pnpm-store"}, []string{"**/pnpm-lock.yaml"}},
}

// execCacheEnv runs before the user's command. pnpm's store is exported only
// for pnpm projects: npm warns about unknown npm_config_* variables.
const execCacheEnv = `export GRADLE_USER_HOME="$PWD/.kern-cache/gradle"
export npm_config_cache="$PWD/.kern-cache/npm"
if [ -n "$(find . -maxdepth 3 -name pnpm-lock.yaml -not -path './.kern-cache/*' -print -quit)" ]; then export npm_config_store_dir="$PWD/.kern-cache/pnpm-store"; fi
`

func writeExecCacheStep(b *strings.Builder, c execCache) {
	pats := make([]string, 0, len(c.keyFiles)+2)
	for _, f := range c.keyFiles {
		pats = append(pats, yamlSingleInExpr(f))
	}
	pats = append(pats, yamlSingleInExpr("!.kern-cache/**"), yamlSingleInExpr("!**/node_modules/**"))
	hash := "hashFiles(" + strings.Join(pats, ", ") + ")"
	slug := strings.ToLower(c.name)
	fmt.Fprintf(b, "      - name: Restore %s cache\n", c.name)
	fmt.Fprintf(b, "        if: ${{ %s != '' }}\n", hash)
	b.WriteString("        uses: actions/cache@v4\n        with:\n          path: |\n")
	b.WriteString(indentBlock(strings.Join(c.paths, "\n"), "            "))
	fmt.Fprintf(b, "          key: kern-exec-%s-${{ %s }}\n", slug, hash)
	fmt.Fprintf(b, "          restore-keys: kern-exec-%s-\n", slug)
}

// yamlSingleInExpr quotes a string literal inside a ${{ }} expression.
func yamlSingleInExpr(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// GeneratedExecWorkflow is the no-YAML offload path: one fleet job that runs
// the caller's shell command, optionally publishes build outputs and then
// holds a static file server open for preview exposure.
func GeneratedExecWorkflow(command string, runsOn, artifacts []string, serveDir string, servePort int) string {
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
	for _, c := range execCaches {
		writeExecCacheStep(&b, c)
	}
	b.WriteString("      - name: Run command\n        run: |\n")
	b.WriteString(indentBlock(execCacheEnv, "          "))
	b.WriteString(indentBlock(command, "          "))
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
		b.WriteString("          cat > /tmp/kern-preview-server.js <<'KERN_PREVIEW_EOF'\n")
		b.WriteString(indentBlock(previewServerJS, "          "))
		b.WriteString("          KERN_PREVIEW_EOF\n")
		fmt.Fprintf(&b, "          echo 'KERN preview server listening on port %d'\n", servePort)
		fmt.Fprintf(&b, "          exec node /tmp/kern-preview-server.js %s %d\n", shellQuote(serveDir), servePort)
	}
	return b.String()
}
