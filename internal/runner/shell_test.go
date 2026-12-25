package runner

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.uber.org/zap"
)

func newShellTestExecutor(t *testing.T) *executor {
	t.Helper()
	cfg := Config{WorkRoot: t.TempDir(), Executor: "host"}
	claim := &Claim{}
	claim.Job.ID = "shell-render-test"
	claim.Job.Image = "ubuntu:24.04"
	claim.Run.SHA = "deadbeef"
	e, err := newJobExecutor(cfg, &client{}, claim, nil, nil, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func fakeExecutable(t *testing.T, dir, name string) string {
	t.Helper()
	if runtime.GOOS == "windows" && filepath.Ext(name) == "" {
		name += ".exe"
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestShellPwshRender(t *testing.T) {
	e := newShellTestExecutor(t)
	bin := t.TempDir()
	fake := fakeExecutable(t, bin, "pwsh")
	t.Setenv("PATH", bin)
	script, shell, err := e.renderScript(StepSpec{
		Number: 1, Shell: "pwsh", Run: "Write-Host ${{ github.sha }}", WorkingDirectory: "sub/dir",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(script, ".ps1") {
		t.Fatalf("pwsh script = %q, want .ps1", script)
	}
	if shell != fake {
		t.Fatalf("shell = %q, want %q", shell, fake)
	}
	data, err := os.ReadFile(filepath.Join(e.workRoot(), "scripts", filepath.Base(script)))
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{"Write-Host deadbeef", "$env:GITHUB_OUTPUT", "$env:GITHUB_PATH", "Set-Location -LiteralPath", "sub/dir"} {
		if !strings.Contains(got, want) {
			t.Errorf("pwsh script missing %q:\n%s", want, got)
		}
	}
	args := stepShellArgs(shell, script)
	if len(args) != 6 || args[0] != shell || args[1] != "-NoLogo" || args[4] != "-File" || args[5] != script {
		t.Fatalf("pwsh args = %v", args)
	}
}

func TestShellPythonRender(t *testing.T) {
	for _, name := range []string{"python", "python3"} {
		t.Run(name, func(t *testing.T) {
			e := newShellTestExecutor(t)
			bin := t.TempDir()
			fake := fakeExecutable(t, bin, name)
			t.Setenv("PATH", bin)
			script, shell, err := e.renderScript(StepSpec{
				Number: 1, Shell: name, Run: "print('hello')", WorkingDirectory: "pkg",
			})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(script, ".py") {
				t.Fatalf("python script = %q, want .py", script)
			}
			if shell != fake {
				t.Fatalf("shell = %q, want %q", shell, fake)
			}
			data, err := os.ReadFile(filepath.Join(e.workRoot(), "scripts", filepath.Base(script)))
			if err != nil {
				t.Fatal(err)
			}
			got := string(data)
			for _, want := range []string{"import os", `os.environ["GITHUB_OUTPUT"]`, "os.chdir(", "pkg", "print('hello')"} {
				if !strings.Contains(got, want) {
					t.Errorf("python script missing %q:\n%s", want, got)
				}
			}
			args := stepShellArgs(shell, script)
			if len(args) != 2 || args[0] != shell || args[1] != script {
				t.Fatalf("python args = %v", args)
			}
		})
	}
}

func TestShellCmdRenderAndArgs(t *testing.T) {
	script := renderCmdScript(`C:\kern\cmd`, `C:\kern\workspace`, `sub\dir`, "echo hi")
	for _, want := range []string{
		"@echo off\r\n",
		`set "GITHUB_OUTPUT=C:\kern\cmd/GITHUB_OUTPUT"`,
		`cd /d "C:\kern\workspace"`,
		`cd /d "sub\dir"`,
		"echo hi\r\n",
		"exit /b %ERRORLEVEL%",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("cmd script missing %q:\n%s", want, script)
		}
	}
	args := stepShellArgs("cmd.exe", "C:/kern/scripts/step-1-1.cmd")
	if len(args) != 7 || args[0] != "cmd.exe" || args[1] != "/D" || args[4] != "/S" || args[5] != "/C" || args[6] != "C:/kern/scripts/step-1-1.cmd" {
		t.Fatalf("cmd args = %v", args)
	}
	if runtime.GOOS != "windows" {
		e := newShellTestExecutor(t)
		if _, _, err := e.renderScript(StepSpec{Number: 1, Shell: "cmd", Run: "echo hi"}); err == nil ||
			!strings.Contains(err.Error(), "Windows host executors") {
			t.Fatalf("cmd on non-Windows host error = %v", err)
		}
	}
}

func TestShellMissingInterpreterDiagnostic(t *testing.T) {
	e := newShellTestExecutor(t)
	t.Setenv("PATH", t.TempDir())
	for _, name := range []string{"pwsh", "python", "python3"} {
		_, _, err := e.renderScript(StepSpec{Number: 1, Shell: name, Run: "echo hi"})
		if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "was not found on PATH") {
			t.Errorf("shell %s missing interpreter error = %v", name, err)
		}
	}
}

func TestShellUnsupportedDiagnostic(t *testing.T) {
	e := newShellTestExecutor(t)
	if _, _, err := e.renderScript(StepSpec{Number: 1, Shell: "fish", Run: "echo hi"}); err == nil ||
		!strings.Contains(err.Error(), "not supported") {
		t.Fatalf("unsupported shell error = %v", err)
	}
}
