package runner

import (
	"strings"
	"testing"
)

func TestRewriteAutoSplitCommand(t *testing.T) {
	got, note, changed := rewriteAutoSplitCommand("pnpm exec vitest run", 2, 4, nil, nil)
	if !changed || got != "pnpm exec vitest run --shard=2/4" || !strings.Contains(note, "2/4") {
		t.Fatalf("vitest rewrite = (%q, %q, %v)", got, note, changed)
	}
	got, note, changed = rewriteAutoSplitCommand("npx playwright test", 1, 3, nil, nil)
	if !changed || got != "npx playwright test --shard=1/3" || !strings.Contains(note, "1/3") {
		t.Fatalf("playwright rewrite = (%q, %q, %v)", got, note, changed)
	}

	pkgs := []string{"example.com/a", "example.com/b", "example.com/c", "example.com/d"}
	timings := map[string]float64{
		"example.com/a": 10000,
		"example.com/b": 8000,
		"example.com/c": 2000,
		"example.com/d": 1500,
	}
	listFn := func() ([]string, error) { return pkgs, nil }
	s1, _, c1 := rewriteAutoSplitCommand("go test -count=1 ./...", 1, 2, listFn, timings)
	s2, _, c2 := rewriteAutoSplitCommand("go test -count=1 ./...", 2, 2, listFn, timings)
	if !c1 || !c2 {
		t.Fatalf("expected go test split: c1=%v c2=%v", c1, c2)
	}
	// Union of both shards covers all 4 packages with zero overlap.
	seen := map[string]int{}
	for _, s := range []string{s1, s2} {
		if strings.Contains(s, "./...") {
			t.Fatalf("rewritten go test still contains ./...: %q", s)
		}
		for _, tok := range strings.Fields(s) {
			if strings.HasPrefix(tok, "example.com/") {
				seen[tok]++
			}
		}
	}
	for _, p := range pkgs {
		if seen[p] != 1 {
			t.Fatalf("pkg %s appeared %d times across shards (s1=%q s2=%q)", p, seen[p], s1, s2)
		}
	}
	// Heavy packages a (10s) and b (8s) must land on different shards under LPT.
	if strings.Contains(s1, "example.com/a") && strings.Contains(s1, "example.com/b") {
		t.Fatalf("LPT packed both heavy packages on shard 1: %q", s1)
	}

	// Negative cases: never rewrite already-sharded, multi-line, or compound scripts.
	negatives := []string{
		"npx playwright test --shard=1/2",
		"vitest run --shard=$KERN_SHARD/$KERN_SHARDS",
		"vitest run && echo done",
		"go test ./...\necho after",
		"pnpm test",
		"go test ./internal/api",
	}
	for _, cmd := range negatives {
		out, _, ch := rewriteAutoSplitCommand(cmd, 1, 2, listFn, timings)
		if ch || out != cmd {
			t.Errorf("command %q must not rewrite, got (%q, %v)", cmd, out, ch)
		}
	}

	// Invalid shard coordinates are no-ops.
	if _, _, ch := rewriteAutoSplitCommand("vitest run", 0, 2, nil, nil); ch {
		t.Fatal("shard=0 must not rewrite")
	}
	if _, _, ch := rewriteAutoSplitCommand("vitest run", 3, 2, nil, nil); ch {
		t.Fatal("shard>total must not rewrite")
	}
}
