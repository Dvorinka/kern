package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// ignorePattern is one .kernignore/--exclude rule. The syntax intentionally
// follows .gitignore: comments, ! negation, trailing / for directories,
// slash-free patterns matching at any depth, and ordered last-match-wins.
type ignorePattern struct {
	pattern  string
	negated  bool
	dirOnly  bool
	basename bool
}

func parseIgnorePattern(line string) (ignorePattern, bool) {
	line = strings.TrimSuffix(line, "\r")
	if line == "" || strings.HasPrefix(line, "#") {
		return ignorePattern{}, false
	}
	p := ignorePattern{}
	if strings.HasPrefix(line, "!") {
		p.negated = true
		line = strings.TrimPrefix(line, "!")
	}
	if strings.HasSuffix(line, "/") {
		p.dirOnly = true
		line = strings.TrimSuffix(line, "/")
	}
	line = strings.TrimPrefix(line, "/")
	if line == "" {
		return ignorePattern{}, false
	}
	p.pattern = filepath.ToSlash(line)
	p.basename = !strings.Contains(p.pattern, "/")
	return p, true
}

func readKernIgnore(dir string) ([]ignorePattern, error) {
	b, err := os.ReadFile(filepath.Join(dir, ".kernignore"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []ignorePattern
	for _, line := range strings.Split(string(b), "\n") {
		if p, ok := parseIgnorePattern(line); ok {
			out = append(out, p)
		}
	}
	return out, nil
}

func parseCLIExcludes(args []string) ([]string, []string, error) {
	var values, rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--exclude":
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("--exclude requires a pattern")
			}
			i++
			values = append(values, args[i])
		case strings.HasPrefix(a, "--exclude="):
			v := strings.TrimPrefix(a, "--exclude=")
			if v == "" {
				return nil, nil, fmt.Errorf("--exclude requires a pattern")
			}
			values = append(values, v)
		default:
			rest = append(rest, a)
		}
	}
	return values, rest, nil
}

func excludePatterns(dir string, cliValues []string) ([]ignorePattern, error) {
	patterns, err := readKernIgnore(dir)
	if err != nil {
		return nil, fmt.Errorf(".kernignore: %w", err)
	}
	for _, line := range cliValues {
		if p, ok := parseIgnorePattern(line); ok {
			patterns = append(patterns, p)
		}
	}
	return patterns, nil
}

// ignored reports whether rel is excluded. Directory-only rules match any
// file beneath the named directory; basename rules also match parent directory
// components so `build` excludes `build/outputs/a.apk`.
func ignoredByPatterns(patterns []ignorePattern, rel string) bool {
	rel = filepath.ToSlash(rel)
	ignored := false
	for _, p := range patterns {
		if matchIgnorePattern(p, rel) {
			ignored = !p.negated
		}
	}
	return ignored
}

func matchIgnorePattern(p ignorePattern, rel string) bool {
	if p.basename {
		parts := strings.Split(rel, "/")
		start := len(parts) - 1
		if p.dirOnly {
			start = len(parts) - 2
		}
		for i := 0; i <= start; i++ {
			if ok, _ := doublestar.Match(p.pattern, parts[i]); ok {
				return true
			}
		}
		return false
	}
	if ok, _ := doublestar.Match(p.pattern, rel); ok {
		return !p.dirOnly
	}
	// A slash-bearing directory rule excludes everything below that directory.
	parts := strings.Split(rel, "/")
	for i := 1; i < len(parts); i++ {
		if ok, _ := doublestar.Match(p.pattern, strings.Join(parts[:i], "/")); ok {
			return true
		}
	}
	return false
}
