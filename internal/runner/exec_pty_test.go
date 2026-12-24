package runner

import (
	"runtime"
	"strings"
	"testing"
)

func TestExecProcessLineModeDefault(t *testing.T) {
	bin, args := execProcess(execOffer{Command: "echo hi"}, "job-ctr")
	if bin != "docker" {
		t.Fatalf("line mode bin = %q", bin)
	}
	joined := strings.Join(args, " ")
	if !strings.HasPrefix(joined, "exec -i job-ctr sh -c") {
		t.Fatalf("line mode argv = %v", args)
	}
	if strings.Contains(joined, " -t ") {
		t.Fatalf("line mode must not allocate a TTY: %v", args)
	}
	if !strings.Contains(joined, "echo hi") {
		t.Fatalf("line mode lost command: %v", args)
	}
}

func TestExecProcessInteractiveShell(t *testing.T) {
	_, args := execProcess(execOffer{Interactive: true}, "job-ctr")
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "exec bash -l") {
		t.Fatalf("interactive argv = %v", args)
	}
	if strings.Contains(joined, "stty") {
		t.Fatalf("interactive line mode should not run stty: %v", args)
	}
}

func TestExecProcessTTYFramingAndInitialSize(t *testing.T) {
	bin, args := execProcess(execOffer{Interactive: true, TTY: true, TTYCols: 132, TTYRows: 44}, "job-ctr")
	if runtime.GOOS == "windows" {
		if bin != "docker" {
			t.Fatalf("tty windows bin = %q", bin)
		}
	} else if bin != "script" {
		t.Fatalf("tty posix bin = %q, want script", bin)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"exec", "-i", "-t", "job-ctr", "stty cols 132 rows 44", "TERM=xterm-256color"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("tty argv missing %q: %v", want, args)
		}
	}
}

func TestExecProcessTTYDefaultsSize(t *testing.T) {
	_, args := execProcess(execOffer{Command: "top", TTY: true}, "job-ctr")
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "stty cols 80 rows 24") {
		t.Fatalf("tty default size missing: %v", args)
	}
	if !strings.Contains(joined, "top") {
		t.Fatalf("tty command missing: %v", args)
	}
}
