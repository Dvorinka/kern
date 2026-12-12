package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ignorePattern is one .kernignore/--exclude rule. The syntax follows git
// pathspecs for the wildcard match itself (* and ? cross directory boundaries,
// as in git ls-files), with .gitignore-style file conveniences around it:
// comments, ! negation, trailing / for directories, slash-free patterns
// matching at any depth, and ordered last-match-wins.
type ignorePattern struct {
	pattern  string
	re       *regexp.Regexp
	negated  bool
	dirOnly  bool
	basename bool
}

func parseIgnorePattern(line string) (ignorePattern, bool, error) {
	line = strings.TrimSuffix(line, "\r")
	if line == "" || strings.HasPrefix(line, "#") {
		return ignorePattern{}, false, nil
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
		return ignorePattern{}, false, nil
	}
	p.pattern = filepath.ToSlash(line)
	p.basename = !strings.Contains(p.pattern, "/")
	re, err := compilePathspec(p.pattern)
	if err != nil {
		return ignorePattern{}, false, err
	}
	p.re = re
	return p, true, nil
}

// compilePathspec converts git's pathspec wildcard form to a regexp. Unlike
// shell pathname matching, git pathspec * and ? match path separators too;
// `a/*.apk` therefore matches `a/b/c.apk` just as `git ls-files` does.
func compilePathspec(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteByte('^')
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '*', '?':
			if pattern[i] == '*' {
				b.WriteString(".*")
			} else {
				b.WriteByte('.')
			}
		case '\\':
			i++
			if i >= len(pattern) {
				return nil, fmt.Errorf("trailing escape")
			}
			b.WriteString(regexp.QuoteMeta(string(pattern[i])))
		case '[':
			end := i + 1
			if end < len(pattern) && (pattern[end] == '!' || pattern[end] == '^') {
				end++
			}
			if end < len(pattern) && pattern[end] == ']' {
				end++
			}
			for end < len(pattern) && pattern[end] != ']' {
				end++
			}
			if end >= len(pattern) {
				return nil, fmt.Errorf("unclosed character class")
			}
			class := pattern[i+1 : end]
			negated := strings.HasPrefix(class, "!") || strings.HasPrefix(class, "^")
			if negated {
				class = class[1:]
			}
			var chars strings.Builder
			for j := 0; j < len(class); j++ {
				switch class[j] {
				case '\\', ']', '[', '^':
					chars.WriteByte('\\')
				}
				chars.WriteByte(class[j])
			}
			b.WriteByte('[')
			if negated {
				b.WriteByte('^')
			}
			b.WriteString(chars.String())
			b.WriteByte(']')
			i = end
		default:
			b.WriteString(regexp.QuoteMeta(string(pattern[i])))
		}
	}
	b.WriteByte('$')
	return regexp.Compile(b.String())
}

func readIgnoreFile(dir, name string) ([]ignorePattern, error) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []ignorePattern
	for i, line := range strings.Split(string(b), "\n") {
		p, ok, err := parseIgnorePattern(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		if ok {
			out = append(out, p)
		}
	}
	return out, nil
}

func readKernIgnore(dir string) ([]ignorePattern, error) {
	return readIgnoreFile(dir, ".kernignore")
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

func excludePatterns(dir string, cliValues []string, includeGitignore bool) ([]ignorePattern, error) {
	var patterns []ignorePattern
	if includeGitignore {
		gitignore, err := readIgnoreFile(dir, ".gitignore")
		if err != nil {
			return nil, fmt.Errorf(".gitignore: %w", err)
		}
		patterns = append(patterns, gitignore...)
	}
	kernignore, err := readKernIgnore(dir)
	if err != nil {
		return nil, fmt.Errorf(".kernignore: %w", err)
	}
	patterns = append(patterns, kernignore...)
	for _, line := range cliValues {
		p, _, err := parseIgnorePattern(line)
		if err != nil {
			return nil, fmt.Errorf("--exclude %q: %w", line, err)
		}
		patterns = append(patterns, p)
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
			if p.re.MatchString(parts[i]) {
				return true
			}
		}
		return false
	}
	if p.re.MatchString(rel) {
		return !p.dirOnly
	}
	// A slash-bearing directory rule excludes everything below that directory.
	parts := strings.Split(rel, "/")
	for i := 1; i < len(parts); i++ {
		if p.re.MatchString(strings.Join(parts[:i], "/")) {
			return true
		}
	}
	return false
}
