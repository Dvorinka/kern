package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriteSpeedscopeSchemaValid(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	queued := t0.Add(2 * time.Second)
	started := t0.Add(5 * time.Second)
	completed := t0.Add(65 * time.Second)

	metrics := json.RawMessage(`{
		"phases": {
			"checkout_ms": 1000,
			"image_pull_ms": 3000,
			"services_ms": 500,
			"cache_restore_ms": 200,
			"exec_ms": 55000,
			"total_ms": 60000
		}
	}`)

	jobs := []job{
		{
			ID: "job-1", Name: "build", JobKey: "build", Status: "completed",
			Conclusion: "success",
			QueuedAt: &queued, StartedAt: &started, CompletedAt: &completed,
			Metrics: metrics,
		},
		{
			ID: "job-2", Name: "test", JobKey: "test", Status: "completed",
			Conclusion: "success", Needs: []string{"build"},
			QueuedAt: &queued, StartedAt: &started, CompletedAt: &completed,
		},
	}

	path := filepath.Join(t.TempDir(), "flame.json")
	if err := writeSpeedscope(path, "CI #42", jobs, t0); err != nil {
		t.Fatalf("writeSpeedscope: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}

	// Validate against the speedscope evented profile schema shape.
	var doc struct {
		Schema   string `json:"$schema"`
		Shared   struct {
			Frames []struct {
				Name string `json:"name"`
			} `json:"frames"`
		} `json:"shared"`
		Profiles []struct {
			Type       string  `json:"type"`
			Name       string  `json:"name"`
			Unit       string  `json:"unit"`
			StartValue float64 `json:"startValue"`
			EndValue   float64 `json:"endValue"`
			Events     []struct {
				Type  string  `json:"type"`
				At    float64 `json:"at"`
				Frame int     `json:"frame"`
			} `json:"events"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	if doc.Schema != "https://www.speedscope.app/file-format-schema.json" {
		t.Errorf("unexpected $schema: %s", doc.Schema)
	}
	if len(doc.Profiles) != 1 {
		t.Fatalf("expected 1 profile, got %d", len(doc.Profiles))
	}
	p := doc.Profiles[0]
	if p.Type != "evented" {
		t.Errorf("expected evented profile, got %s", p.Type)
	}
	if p.Unit != "seconds" {
		t.Errorf("expected seconds unit, got %s", p.Unit)
	}
	if p.EndValue <= 0 {
		t.Errorf("expected positive endValue, got %f", p.EndValue)
	}
	if len(p.Events) == 0 {
		t.Fatal("expected events")
	}
	// Every event must reference a valid frame index and use O/C types.
	for i, ev := range p.Events {
		if ev.Type != "O" && ev.Type != "C" {
			t.Errorf("event %d: invalid type %q", i, ev.Type)
		}
		if ev.Frame < 0 || ev.Frame >= len(doc.Shared.Frames) {
			t.Errorf("event %d: frame index %d out of range [0,%d)", i, ev.Frame, len(doc.Shared.Frames))
		}
		if ev.At < 0 {
			t.Errorf("event %d: negative timestamp %f", i, ev.At)
		}
	}
	// With phase data, the build job should have phase sub-frames.
	hasPhaseFrame := false
	for _, f := range doc.Shared.Frames {
		if f.Name == "build / exec" || f.Name == "build / image_pull" {
			hasPhaseFrame = true
			break
		}
	}
	if !hasPhaseFrame {
		t.Error("expected phase sub-frames for job with phase metrics")
	}
}

func TestWriteSpeedscopeWithoutPhases(t *testing.T) {
	// Jobs without phase metrics still produce valid speedscope output.
	t0 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	queued := t0.Add(1 * time.Second)
	completed := t0.Add(30 * time.Second)

	jobs := []job{
		{
			ID: "job-1", Name: "lint", Status: "completed",
			QueuedAt: &queued, CompletedAt: &completed,
		},
	}

	path := filepath.Join(t.TempDir(), "flame.json")
	if err := writeSpeedscope(path, "CI #1", jobs, t0); err != nil {
		t.Fatalf("writeSpeedscope: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if doc["$schema"] == nil {
		t.Error("missing $schema")
	}
}
