package api

import (
	"encoding/json"
	"testing"
)

func decodeExecJSON(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out struct {
		Exec map[string]any `json:"exec"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode exec: %v body=%s", err, body)
	}
	return out.Exec
}

func decodeExecFlag(t *testing.T, body []byte, key string) bool {
	t.Helper()
	v, _ := decodeExecJSON(t, body)[key].(bool)
	return v
}

func decodeExecString(t *testing.T, body []byte, key string) string {
	t.Helper()
	v, _ := decodeExecJSON(t, body)[key].(string)
	return v
}

func decodeExecInt(t *testing.T, body []byte, key string) int {
	t.Helper()
	v, _ := decodeExecJSON(t, body)[key].(float64)
	return int(v)
}
