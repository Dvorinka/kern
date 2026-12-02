package workflows

import (
	"os"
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
}
