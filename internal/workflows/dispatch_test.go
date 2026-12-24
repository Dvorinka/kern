package workflows

import (
	"errors"
	"testing"
)

func TestResolveDispatchInputsDefaultsAndRequired(t *testing.T) {
	src := `on:
  workflow_dispatch:
    inputs:
      env:
        default: staging
      token:
        required: true
      flag:
        required: true
        default: true
      note:
        default: hello
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - run: echo hi
`
	res, err := Compile(src, Compiler{DefaultImage: "ubuntu:24.04"})
	if err != nil || !res.Valid || res.Plan == nil {
		t.Fatalf("compile: err=%v valid=%v diags=%+v", err, res.Valid, res.Diagnostics)
	}
	got, err := ResolveDispatchInputs(res.Plan.Triggers, map[string]any{"note": "custom"})
	if err == nil {
		t.Fatalf("missing required token must fail, got inputs %#v", got)
	}
	var inputErr *DispatchInputError
	if !errors.As(err, &inputErr) || len(inputErr.Inputs) != 1 || inputErr.Inputs[0] != "token" {
		t.Fatalf("error = %v, want DispatchInputError for token", err)
	}

	got, err = ResolveDispatchInputs(res.Plan.Triggers, map[string]any{"token": "abc", "note": "custom"})
	if err != nil {
		t.Fatalf("required supplied: %v", err)
	}
	if got["env"] != "staging" || got["flag"] != true || got["note"] != "custom" || got["token"] != "abc" {
		t.Fatalf("resolved inputs = %#v", got)
	}
	if _, ok := res.Plan.Triggers["workflow_dispatch"]; !ok {
		t.Fatalf("plan triggers lost workflow_dispatch: %#v", res.Plan.Triggers)
	}
}
