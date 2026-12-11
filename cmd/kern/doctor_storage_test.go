package main

import (
	"strings"
	"testing"
)

func TestStorageCheck(t *testing.T) {
	const gib = 1 << 30
	for _, tc := range []struct {
		free, total uint64
		floor       int
		status      string
		has         string
	}{
		{61 * gib, 118 * gib, 15, "ok", "(51%)"},
		{10 * gib, 100 * gib, 15, "warn", "below the 15% floor"},
		{5 * gib, 100 * gib, 0, "warn", "eviction is off"},
		{2 * gib, 100 * gib, 15, "fail", "nearly full"},
	} {
		status, detail := storageCheck(tc.free, tc.total, tc.floor)
		if status != tc.status || !strings.Contains(detail, tc.has) {
			t.Errorf("storageCheck(%d, %d, %d) = %s %q", tc.free, tc.total, tc.floor, status, detail)
		}
	}
}
