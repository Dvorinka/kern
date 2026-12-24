package workflows

import (
	"fmt"
	"strings"
	"testing"
)

func dynamicMatrixSpec(t *testing.T, matrixYAML, runsOn string) (*DynamicMatrixSpec, Result) {
	t.Helper()
	if runsOn == "" {
		runsOn = "ubuntu-latest"
	}
	src := fmt.Sprintf(`name: dynamic
on: push
jobs:
  changes:
    runs-on: ubuntu-latest
    outputs:
      matrix: ${{ steps.m.outputs.matrix }}
      payload: ${{ steps.m.outputs.payload }}
      os: ${{ steps.m.outputs.os }}
    steps:
      - run: echo ok
  build:
    needs: changes
    runs-on: %s
    strategy:
%s
    steps:
      - run: echo ${{ matrix.os }}
`, runsOn, matrixYAML)
	res, err := Compile(src, Compiler{DefaultImage: "ubuntu:24.04"})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if !res.Valid {
		t.Fatalf("compile diagnostics: %+v", res.Diagnostics)
	}
	build := findJob(t, res, "build")
	if build.DynamicMatrix == nil {
		t.Fatalf("build job did not carry a dynamic matrix placeholder: %+v", build)
	}
	return build.DynamicMatrix, res
}

func dynamicCtx(payload string) map[string]any {
	return map[string]any{
		"needs": map[string]any{
			"changes": map[string]any{
				"result": "success",
				"outputs": map[string]any{
					"matrix":  payload,
					"payload": payload,
					"os":      payload,
				},
			},
		},
	}
}

func TestCompileDynamicMatrixWholeExpressionPlaceholder(t *testing.T) {
	spec, res := dynamicMatrixSpec(t, `      fail-fast: false
      matrix: ${{ fromJSON(needs.changes.outputs.matrix) }}`, "ubuntu-latest")
	if len(res.Plan.Jobs) != 2 {
		t.Fatalf("jobs = %d, want changes + one placeholder", len(res.Plan.Jobs))
	}
	build := findJob(t, res, "build")
	if build.Key != "build" || build.JobID != "build" {
		t.Fatalf("placeholder key/id = %q/%q", build.Key, build.JobID)
	}
	if build.FailFast {
		t.Fatal("fail-fast: false was not preserved on the placeholder")
	}
	if build.Steps[0].Run != "echo ${{ matrix.os }}" {
		t.Fatalf("step template = %q", build.Steps[0].Run)
	}
	if !strings.Contains(spec.Expression(), "fromJSON(needs.changes.outputs.matrix)") {
		t.Fatalf("expression metadata = %q", spec.Expression())
	}
	if !hasDiagnostic(res, "matrix") {
		t.Fatalf("expected dynamic matrix info diagnostic, got %+v", res.Diagnostics)
	}
}

func TestCompileDynamicMatrixAxisPlaceholder(t *testing.T) {
	spec, _ := dynamicMatrixSpec(t, `      matrix:
        os: ${{ fromJSON(needs.changes.outputs.os) }}
        go: ["1.22", "1.23"]`, "ubuntu-latest")
	raw, ok := spec.MatrixRaw.(map[string]any)
	if !ok {
		t.Fatalf("MatrixRaw = %T %#v, want map", spec.MatrixRaw, spec.MatrixRaw)
	}
	if _, ok := raw["include"]; ok {
		t.Fatalf("matrix raw unexpectedly rewritten: %#v", raw)
	}
	if _, ok := raw["os"]; !ok {
		t.Fatalf("dynamic axis missing from raw matrix: %#v", raw)
	}
}

func TestExpandDynamicMatrixObjectAndArray(t *testing.T) {
	spec, _ := dynamicMatrixSpec(t, `      matrix: ${{ fromJSON(needs.changes.outputs.matrix) }}`, "ubuntu-latest")

	object := `{"os":["ubuntu","macos"],"go":["1.22","1.23"],"exclude":[{"os":"ubuntu","go":"1.23"}],"include":[{"os":"ubuntu","go":"1.23","experimental":true}]}`
	plans, err := spec.Expand(dynamicCtx(object))
	if err != nil {
		t.Fatalf("object expand: %v", err)
	}
	if len(plans) != 4 {
		keys := make([]string, len(plans))
		for i, p := range plans {
			keys[i] = p.Key
		}
		t.Fatalf("object jobs = %v, want 4", keys)
	}
	seenExperimental := false
	for _, p := range plans {
		if p.Matrix["os"] == "ubuntu" && p.Matrix["go"] == "1.23" {
			if p.Matrix["experimental"] != true {
				t.Fatalf("excluded combination was scheduled: %s %#v", p.Key, p.Matrix)
			}
			seenExperimental = true
		}
		if p.JobID != "build" {
			t.Errorf("job id = %q", p.JobID)
		}
	}
	if !seenExperimental {
		t.Fatal("include entry did not produce a combination")
	}

	array := `[{"target":"api"},{"target":"web"},{"target":"cli"}]`
	plans, err = spec.Expand(dynamicCtx(array))
	if err != nil {
		t.Fatalf("array expand: %v", err)
	}
	if len(plans) != 3 {
		t.Fatalf("array jobs = %d, want 3", len(plans))
	}
	for i, want := range []string{"api", "web", "cli"} {
		if plans[i].Matrix["target"] != want {
			t.Errorf("array job %d matrix = %#v, want target=%s", i, plans[i].Matrix, want)
		}
		if !strings.Contains(plans[i].Key, "target: "+want) {
			t.Errorf("array job key = %q, want target suffix", plans[i].Key)
		}
	}
}

func TestExpandDynamicMatrixAxisValuesAndInterpolation(t *testing.T) {
	spec, _ := dynamicMatrixSpec(t, `      matrix:
        os: ${{ fromJSON(needs.changes.outputs.os) }}`, "${{ matrix.os }}")
	plans, err := spec.Expand(dynamicCtx(`["ubuntu-latest","macos-14"]`))
	if err != nil {
		t.Fatalf("expand: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("jobs = %d, want 2", len(plans))
	}
	wantOS := map[string]bool{"ubuntu-latest": true, "macos-14": true}
	for _, p := range plans {
		os, _ := p.Matrix["os"].(string)
		if !wantOS[os] {
			t.Errorf("matrix.os = %#v", p.Matrix["os"])
		}
		if len(p.RunsOn) != 1 || p.RunsOn[0] != os {
			t.Errorf("runs-on = %v, want [%s]", p.RunsOn, os)
		}
	}
}

func TestExpandDynamicMatrixScalarArray(t *testing.T) {
	spec, _ := dynamicMatrixSpec(t, `      matrix: ${{ fromJSON(needs.changes.outputs.matrix) }}`, "ubuntu-latest")
	plans, err := spec.Expand(dynamicCtx(`["one","two"]`))
	if err != nil {
		t.Fatalf("expand: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("jobs = %d, want 2", len(plans))
	}
	for i, want := range []string{"one", "two"} {
		if plans[i].Matrix["value"] != want {
			t.Errorf("job %d matrix = %#v", i, plans[i].Matrix)
		}
	}
}

func TestExpandDynamicMatrixErrorsAndCap(t *testing.T) {
	spec, _ := dynamicMatrixSpec(t, `      matrix: ${{ fromJSON(needs.changes.outputs.matrix) }}`, "ubuntu-latest")

	cases := map[string]string{
		"empty array":  `[]`,
		"empty map":    `{}`,
		"null":         `null`,
		"invalid json": `not-json`,
		"big product": func() string {
			var xs []string
			for i := 0; i < 17; i++ {
				xs = append(xs, fmt.Sprintf("%d", i))
			}
			axis := "[" + strings.Join(xs, ",") + "]"
			return `{"a":` + axis + `,"b":` + axis + `}`
		}(),
		"too many array rows": func() string {
			rows := make([]string, 0, 257)
			for i := 0; i < 257; i++ {
				rows = append(rows, fmt.Sprintf(`{"target":"t%d"}`, i))
			}
			return "[" + strings.Join(rows, ",") + "]"
		}(),
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			plans, err := spec.Expand(dynamicCtx(payload))
			if err == nil {
				t.Fatalf("expected error, got %d jobs", len(plans))
			}
			if name == "big product" || name == "too many array rows" {
				if !strings.Contains(err.Error(), "256") {
					t.Fatalf("cap error = %v, want 256 mention", err)
				}
			}
		})
	}
}

func TestExpandDynamicMatrixMissingNeedFails(t *testing.T) {
	spec, _ := dynamicMatrixSpec(t, `      matrix: ${{ fromJSON(needs.changes.outputs.matrix) }}`, "ubuntu-latest")
	if _, err := spec.Expand(map[string]any{"needs": map[string]any{}}); err == nil {
		t.Fatal("missing needs output should fail expansion")
	}
}

func TestCompileStaticMatrixStillUsesStaticExpansion(t *testing.T) {
	res, err := Compile(`on: push
jobs:
  build:
    runs-on: ubuntu-latest
    strategy:
      matrix:
        os: [ubuntu-latest, macos-14]
    steps:
      - run: echo hi
`, Compiler{DefaultImage: "ubuntu:24.04"})
	if err != nil || !res.Valid {
		t.Fatalf("compile: %v %+v", err, res.Diagnostics)
	}
	if len(res.Plan.Jobs) != 2 {
		t.Fatalf("jobs = %d, want 2", len(res.Plan.Jobs))
	}
	for _, j := range res.Plan.Jobs {
		if j.DynamicMatrix != nil {
			t.Fatalf("static matrix job marked dynamic: %+v", j)
		}
	}
}
