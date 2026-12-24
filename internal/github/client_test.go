package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestListPullRequestFilesPaginates(t *testing.T) {
	var pages []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/pulls/7/files" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.URL.Query().Get("per_page") != "100" {
			t.Errorf("per_page = %q, want 100", r.URL.Query().Get("per_page"))
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		pages = append(pages, page)
		n := 100
		if page == 2 {
			n = 3
		}
		files := make([]map[string]any, 0, n)
		for i := 0; i < n; i++ {
			files = append(files, map[string]any{"filename": fmt.Sprintf("p%d-file-%03d.go", page, i)})
		}
		_ = json.NewEncoder(w).Encode(files)
	}))
	defer srv.Close()

	c := New(srv.URL, "tok")
	files, err := c.ListPullRequestFiles(context.Background(), "o/r", 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 103 {
		t.Fatalf("files = %d, want 103", len(files))
	}
	if len(pages) != 2 || pages[0] != 1 || pages[1] != 2 {
		t.Fatalf("pages = %v", pages)
	}
	if files[0] != "p1-file-000.go" || files[102] != "p2-file-002.go" {
		t.Fatalf("unexpected file list boundaries: %q / %q", files[0], files[102])
	}
}

func TestListPullRequestFilesCapsAt3000(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		files := make([]map[string]any, 100)
		for i := range files {
			files[i] = map[string]any{"filename": fmt.Sprintf("f-%04d.go", calls*100+i)}
		}
		_ = json.NewEncoder(w).Encode(files)
	}))
	defer srv.Close()

	c := New(srv.URL, "tok")
	files, err := c.ListPullRequestFiles(context.Background(), "o/r", 9)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3000 || calls != 30 {
		t.Fatalf("files=%d calls=%d, want 3000/30", len(files), calls)
	}
}

func TestListPullRequestFilesRetries429(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"message":"secondary rate limit"}`))
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"filename": "src/a.go"}})
	}))
	defer srv.Close()

	c := New(srv.URL, "tok")
	files, err := c.ListPullRequestFiles(context.Background(), "o/r", 11)
	if err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	if calls != 2 || len(files) != 1 || files[0] != "src/a.go" {
		t.Fatalf("calls=%d files=%v", calls, files)
	}
}
