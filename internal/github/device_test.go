package github

import "testing"

func TestWebURLFor(t *testing.T) {
	for in, want := range map[string]string{
		"": "https://github.com", "https://api.github.com": "https://github.com",
		"https://ghe.example/api/v3": "https://ghe.example", "https://ghe.example/api/v3/": "https://ghe.example",
	} {
		if got := WebURLFor(in); got != want {
			t.Errorf("WebURLFor(%q) = %q, want %q", in, got, want)
		}
	}
}
