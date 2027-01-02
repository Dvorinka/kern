package runner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// TestResult is one normalized test outcome from a runner-side test report.
type TestResult struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	DurationMS int64  `json:"duration_ms"`
	Message    string `json:"message,omitempty"`
}

const (
	maxTestReportFileBytes  = 8 << 20
	maxTestReportTotalBytes = 24 << 20
	maxTestReportFiles      = 200
	maxTestReportResults    = 2000
	maxTestMessageBytes     = 1000
)

// ParseTestReport auto-detects JUnit XML, Playwright JSON, or go test -json.
func ParseTestReport(data []byte) ([]TestResult, string, error) {
	trim := bytes.TrimSpace(data)
	if len(trim) == 0 {
		return nil, "", errors.New("empty test report")
	}
	if trim[0] == '<' {
		res, err := ParseJUnitXML(data)
		return res, "junit", err
	}
	if trim[0] == '{' {
		var probe map[string]json.RawMessage
		if json.Unmarshal(trim, &probe) == nil {
			if _, ok := probe["suites"]; ok {
				res, err := ParsePlaywrightJSON(data)
				return res, "playwright", err
			}
		}
	}
	res, err := ParseGoTestJSON(data)
	return res, "gotest", err
}

type junitCase struct {
	Name      string  `xml:"name,attr"`
	Classname string  `xml:"classname,attr"`
	Time      float64 `xml:"time,attr"`
	Failure   *struct {
		Message string `xml:"message,attr"`
		Text    string `xml:",chardata"`
	} `xml:"failure"`
	Error *struct {
		Message string `xml:"message,attr"`
		Text    string `xml:",chardata"`
	} `xml:"error"`
	Skipped *struct{} `xml:"skipped"`
}

type junitSuite struct {
	Cases  []junitCase  `xml:"testcase"`
	Suites []junitSuite `xml:"testsuite"`
}

// ParseJUnitXML parses JUnit XML reports, including <testsuites> wrappers and
// nested suites.
func ParseJUnitXML(data []byte) ([]TestResult, error) {
	var doc struct {
		Suites []junitSuite `xml:"testsuite"`
		Cases  []junitCase  `xml:"testcase"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("junit: %w", err)
	}
	var out []TestResult
	collect := func(c junitCase) {
		name := strings.TrimSpace(c.Name)
		cls := strings.TrimSpace(c.Classname)
		if cls != "" && name != "" {
			name = cls + "::" + name
		} else if name == "" {
			name = cls
		}
		if name == "" {
			return
		}
		r := TestResult{Name: name, Status: "pass", DurationMS: int64(c.Time * 1000)}
		switch {
		case c.Failure != nil:
			r.Status = "fail"
			r.Message = truncTestMessage(c.Failure.Message, c.Failure.Text)
		case c.Error != nil:
			r.Status = "fail"
			r.Message = truncTestMessage(c.Error.Message, c.Error.Text)
		case c.Skipped != nil:
			r.Status = "skip"
		}
		out = append(out, r)
	}
	for _, c := range doc.Cases {
		collect(c)
	}
	var walk func(s junitSuite)
	walk = func(s junitSuite) {
		for _, c := range s.Cases {
			collect(c)
		}
		for _, sub := range s.Suites {
			walk(sub)
		}
	}
	for _, s := range doc.Suites {
		walk(s)
	}
	if len(out) == 0 {
		return nil, errors.New("junit: no test cases")
	}
	return out, nil
}

// ParseGoTestJSON parses `go test -json` NDJSON, keeping one result per test
// and folding its output lines into the failure message.
func ParseGoTestJSON(data []byte) ([]TestResult, error) {
	type record struct {
		name string
		res  TestResult
	}
	order := []string{}
	records := map[string]*record{}
	outputs := map[string]*strings.Builder{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev struct {
			Action  string  `json:"Action"`
			Package string  `json:"Package"`
			Test    string  `json:"Test"`
			Output  string  `json:"Output"`
			Elapsed float64 `json:"Elapsed"`
		}
		if json.Unmarshal(line, &ev) != nil || ev.Test == "" {
			continue
		}
		key := ev.Package + "\x00" + ev.Test
		switch ev.Action {
		case "output":
			if outputs[key] == nil {
				outputs[key] = &strings.Builder{}
			}
			if outputs[key].Len() < maxTestMessageBytes*2 {
				outputs[key].WriteString(ev.Output)
			}
		case "pass", "fail", "skip":
			rec := records[key]
			if rec == nil {
				name := ev.Test
				if ev.Package != "" {
					name = ev.Package + "::" + ev.Test
				}
				rec = &record{name: name}
				records[key] = rec
				order = append(order, key)
			}
			rec.res.Name = rec.name
			rec.res.Status = ev.Action
			rec.res.DurationMS = int64(ev.Elapsed * 1000)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("gotest json: %w", err)
	}
	out := make([]TestResult, 0, len(order))
	for _, key := range order {
		rec := records[key]
		if b := outputs[key]; b != nil && rec.res.Status == "fail" {
			rec.res.Message = truncTestMessage("", b.String())
		}
		out = append(out, rec.res)
	}
	if len(out) == 0 {
		return nil, errors.New("gotest json: no test events")
	}
	return out, nil
}

// ParsePlaywrightJSON parses Playwright's JSON reporter, flattening nested
// suites and using the final result per test (retries collapse to the latest).
func ParsePlaywrightJSON(data []byte) ([]TestResult, error) {
	type result struct {
		Status   string  `json:"status"`
		Duration float64 `json:"duration"`
		Error    *struct {
			Message string `json:"message"`
		} `json:"error"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	type test struct {
		Status  string   `json:"status"`
		Results []result `json:"results"`
	}
	type spec struct {
		Title string `json:"title"`
		File  string `json:"file"`
		Tests []test `json:"tests"`
	}
	type suite struct {
		Title  string  `json:"title"`
		File   string  `json:"file"`
		Specs  []spec  `json:"specs"`
		Suites []suite `json:"suites"`
	}
	var doc struct {
		Suites []suite `json:"suites"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("playwright json: %w", err)
	}
	var out []TestResult
	var walk func(s suite)
	walk = func(s suite) {
		for _, sp := range s.Specs {
			file := sp.File
			if file == "" {
				file = s.File
			}
			for _, t := range sp.Tests {
				status := t.Status
				duration := 0.0
				message := ""
				if n := len(t.Results); n > 0 {
					r := t.Results[n-1]
					status = r.Status
					duration = r.Duration
					if r.Error != nil && r.Error.Message != "" {
						message = r.Error.Message
					} else if len(r.Errors) > 0 {
						message = r.Errors[0].Message
					}
				}
				name := strings.TrimSpace(sp.Title)
				if file != "" && name != "" {
					name = file + "::" + name
				} else if name == "" {
					name = strings.TrimSpace(s.Title)
				}
				if name == "" {
					continue
				}
				r := TestResult{Name: name, DurationMS: int64(duration)}
				switch status {
				case "passed":
					r.Status = "pass"
				case "skipped":
					r.Status = "skip"
				case "failed", "timedOut", "interrupted":
					r.Status = "fail"
					r.Message = truncTestMessage("", message)
				default:
					if status == "" {
						r.Status = "pass"
					} else {
						r.Status = "fail"
						r.Message = truncTestMessage("", message)
					}
				}
				out = append(out, r)
			}
		}
		for _, sub := range s.Suites {
			walk(sub)
		}
	}
	for _, s := range doc.Suites {
		walk(s)
	}
	if len(out) == 0 {
		return nil, errors.New("playwright json: no test results")
	}
	return out, nil
}

func truncTestMessage(message, body string) string {
	msg := strings.TrimSpace(message)
	if msg == "" {
		msg = strings.TrimSpace(body)
	}
	if len(msg) > maxTestMessageBytes {
		msg = msg[:maxTestMessageBytes]
	}
	return msg
}

// CollectTestResults scans a job workspace for recognized test reports
// (JUnit XML, go test -json, Playwright JSON) with bounded file count, bytes,
// and result count. Unparseable files are ignored; the operation is
// best-effort by design.
func CollectTestResults(ws string) []TestResult {
	if ws == "" {
		return nil
	}
	skipDirs := map[string]bool{
		".git": true, "node_modules": true, "vendor": true,
		"_cache": true, ".cache": true, "__pycache__": true,
	}
	var paths []string
	totalBytes := int64(0)
	_ = filepath.WalkDir(ws, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != ws && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if len(paths) >= maxTestReportFiles {
			return fs.SkipAll
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		switch ext {
		case ".xml", ".json", ".jsonl", ".ndjson":
		default:
			return nil
		}
		lower := strings.ToLower(path)
		hint := false
		for _, key := range []string{"junit", "test", "report", "result", "playwright", "pytest", "surefire"} {
			if strings.Contains(lower, key) {
				hint = true
				break
			}
		}
		if !hint {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || info.Size() <= 0 || info.Size() > maxTestReportFileBytes {
			return nil
		}
		if totalBytes+info.Size() > maxTestReportTotalBytes {
			return fs.SkipAll
		}
		totalBytes += info.Size()
		paths = append(paths, path)
		return nil
	})
	sort.Strings(paths)
	seen := map[string]bool{}
	var out []TestResult
	for _, path := range paths {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		data, rerr := io.ReadAll(io.LimitReader(f, maxTestReportFileBytes+1))
		f.Close()
		if rerr != nil || len(data) == 0 || len(data) > maxTestReportFileBytes {
			continue
		}
		results, _, perr := ParseTestReport(data)
		if perr != nil {
			continue
		}
		for _, r := range results {
			if seen[r.Name] {
				continue
			}
			seen[r.Name] = true
			out = append(out, r)
			if len(out) >= maxTestReportResults {
				return out
			}
		}
	}
	return out
}

var (
	reGoTestLine   = regexp.MustCompile(`^---\s+(PASS|FAIL|SKIP):\s+(\S+)\s+\(([0-9.]+)s\)`)
	reGoPkgLine    = regexp.MustCompile(`^(ok|\?|FAIL)\s+(\S+)\s+([0-9.]+)s`)
	reVitestLine   = regexp.MustCompile(`^[✓×x]\s+(\S+\.(?:test|spec)\.[a-zA-Z0-9]+)(?:\s+\(\d+\s+tests?(?:,\s*\d+\s+failed)?\))?(?:\s+([0-9.]+)\s*(ms|s))?`)
	reJestLine     = regexp.MustCompile(`^(PASS|FAIL)\s+(\S+\.(?:test|spec)\.[a-zA-Z0-9]+)(?:\s+\(([0-9.]+)\s*(ms|s)\))?`)
	rePlaywrightLn = regexp.MustCompile(`^\s*\[\d+/\d+\]\s+(?:\[[^\]]+\]\s+›\s+)?(.+?\.spec\.[a-zA-Z0-9]+(?::\d+:\d+)?\s+›\s+.+?)\s+\(([0-9.]+)(ms|s)\)\s*$`)
	reCargoLine    = regexp.MustCompile(`^test\s+([A-Za-z0-9_:.-]+)\s+\.\.\.\s+(ok|FAILED|ignored)`)
	rePytestLine   = regexp.MustCompile(`^(\S+::\S+)\s+(PASSED|FAILED|SKIPPED|ERROR)`)
)

func parseDurMS(raw, unit string) int64 {
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v < 0 {
		return 0
	}
	if unit == "ms" {
		return int64(v)
	}
	return int64(v * 1000)
}

// ParseTestOutput extracts normalized test outcomes directly from stdout/stderr
// of Go, Vitest, Jest, Playwright, Cargo, and Pytest runs when workflows do not
// write structured JUnit/JSON report files.
func ParseTestOutput(data []byte) []TestResult {
	if len(data) == 0 {
		return nil
	}
	seen := map[string]TestResult{}
	order := []string{}
	add := func(r TestResult) {
		r.Name = strings.TrimSpace(r.Name)
		if r.Name == "" || len(order) >= maxTestReportResults {
			return
		}
		if _, ok := seen[r.Name]; !ok {
			order = append(order, r.Name)
		}
		seen[r.Name] = r
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(stripANSICodes(sc.Text()))
		if line == "" {
			continue
		}
		if m := reGoTestLine.FindStringSubmatch(line); m != nil {
			status := "pass"
			switch m[1] {
			case "FAIL":
				status = "fail"
			case "SKIP":
				status = "skip"
			}
			add(TestResult{Name: m[2], Status: status, DurationMS: parseDurMS(m[3], "s")})
			continue
		}
		if m := reGoPkgLine.FindStringSubmatch(line); m != nil && m[1] != "?" {
			status := "pass"
			if m[1] == "FAIL" {
				status = "fail"
			}
			add(TestResult{Name: m[2], Status: status, DurationMS: parseDurMS(m[3], "s")})
			continue
		}
		if m := reVitestLine.FindStringSubmatch(line); m != nil {
			status := "pass"
			if strings.HasPrefix(line, "×") || strings.HasPrefix(line, "x ") {
				status = "fail"
			}
			var dur int64
			if m[2] != "" {
				dur = parseDurMS(m[2], m[3])
			}
			add(TestResult{Name: m[1], Status: status, DurationMS: dur})
			continue
		}
		if m := reJestLine.FindStringSubmatch(line); m != nil {
			status := "pass"
			if m[1] == "FAIL" {
				status = "fail"
			}
			var dur int64
			if m[3] != "" {
				dur = parseDurMS(m[3], m[4])
			}
			add(TestResult{Name: m[2], Status: status, DurationMS: dur})
			continue
		}
		if m := rePlaywrightLn.FindStringSubmatch(line); m != nil {
			add(TestResult{Name: m[1], Status: "pass", DurationMS: parseDurMS(m[2], m[3])})
			continue
		}
		if m := reCargoLine.FindStringSubmatch(line); m != nil {
			status := "pass"
			switch m[2] {
			case "FAILED":
				status = "fail"
			case "ignored":
				status = "skip"
			}
			add(TestResult{Name: m[1], Status: status})
			continue
		}
		if m := rePytestLine.FindStringSubmatch(line); m != nil {
			status := "pass"
			switch m[2] {
			case "FAILED", "ERROR":
				status = "fail"
			case "SKIPPED":
				status = "skip"
			}
			add(TestResult{Name: m[1], Status: status})
		}
	}
	out := make([]TestResult, 0, len(order))
	for _, k := range order {
		out = append(out, seen[k])
	}
	return out
}

func stripANSICodes(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	inEsc := false
	for i := 0; i < len(s); i++ {
		if !inEsc && s[i] == '\x1b' {
			inEsc = true
			continue
		}
		if inEsc {
			if (s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z') {
				inEsc = false
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// mergeTestResults combines structured file reports (primary) with
// stdout-parsed results (fallback). Primary entries win on duplicate names.
func mergeTestResults(primary, fallback []TestResult) []TestResult {
	if len(fallback) == 0 {
		return primary
	}
	seen := make(map[string]bool, len(primary))
	out := make([]TestResult, 0, len(primary)+len(fallback))
	for _, r := range primary {
		seen[r.Name] = true
		out = append(out, r)
	}
	for _, r := range fallback {
		if seen[r.Name] {
			continue
		}
		seen[r.Name] = true
		out = append(out, r)
		if len(out) >= maxTestReportResults {
			break
		}
	}
	return out
}
