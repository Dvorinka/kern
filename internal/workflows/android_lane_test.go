package workflows

import (
	"os"
	"strings"
	"testing"
)

func TestAndroidDeviceVerifyLaneCompiles(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/android-device-verify.yml")
	if err != nil {
		t.Fatal(err)
	}
	res, err := Compile(string(b), testCompiler)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Valid {
		t.Fatalf("android lane invalid: %+v", res.Diagnostics)
	}
	if len(res.Plan.Jobs) != 1 || res.Plan.Jobs[0].Key != "verify" {
		t.Fatalf("jobs = %+v", res.Plan.Jobs)
	}
	if len(res.Plan.Jobs[0].Steps) != 12 {
		t.Fatalf("steps = %d, want 12", len(res.Plan.Jobs[0].Steps))
	}
	src := string(b)
	for _, want := range []string{
		`>/dev/null 2>&1 </dev/null &`,
		`"/c/Android"`,
		`$LOCALAPPDATA/Android/Sdk`,
		`cmd.exe //c`,
		`avdmanager list device -c`,
		`cmdline-tools/latest/bin`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("android lane workflow missing %q", want)
		}
	}
	for _, bad := range []string{"pixel_6", "cmd.exe /c"} {
		if strings.Contains(src, bad) {
			t.Errorf("android lane workflow still contains %q", bad)
		}
	}
}
