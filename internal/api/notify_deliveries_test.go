package api

import (
	"strings"
	"testing"
)

func TestMaskNotifyTargetURL(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want []string
		deny []string
	}{
		{
			name: "query secret and userinfo masked",
			raw:  "https://user:supersecret@hooks.example.com/notify?token=abc123&env=prod",
			want: []string{"hooks.example.com", "/notify", "token=***", "env=***", "***:***@"},
			deny: []string{"supersecret", "abc123", "prod"},
		},
		{
			name: "slack-like path tokens masked",
			raw:  "https://hooks.slack.com/services/T01ABC2DEF/B03GHI4JKL/abcdefghijklmnop",
			want: []string{"hooks.slack.com", "/services/***/***/***"},
			deny: []string{"T01ABC2DEF", "B03GHI4JKL", "abcdefghijklmnop"},
		},
		{
			name: "plain path preserved",
			raw:  "https://hooks.example.com/kern/run-completed",
			want: []string{"https://hooks.example.com/kern/run-completed"},
		},
		{
			name: "invalid",
			raw:  "not a url",
			want: []string{"(invalid url)"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := maskNotifyTargetURL(tc.raw)
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("maskNotifyTargetURL(%q) = %q, want substring %q", tc.raw, got, w)
				}
			}
			for _, d := range tc.deny {
				if strings.Contains(got, d) {
					t.Errorf("maskNotifyTargetURL(%q) = %q leaks %q", tc.raw, got, d)
				}
			}
		})
	}
}
