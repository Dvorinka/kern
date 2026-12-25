package api

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestGitHubCallRetriesTransientFailures(t *testing.T) {
	prev := githubRetryDelays
	githubRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { githubRetryDelays = prev })

	s := &Server{}
	attempts := 0
	var perCallDeadline time.Duration
	err := s.githubCall(context.Background(), func(ctx context.Context) error {
		attempts++
		if dl, ok := ctx.Deadline(); ok {
			perCallDeadline = time.Until(dl)
		}
		if attempts < 3 {
			return errors.New("github POST /repos/o/r/statuses/abc: 502 bad gateway")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("githubCall: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
	if perCallDeadline <= 0 || perCallDeadline > githubCallTimeout {
		t.Fatalf("per-call deadline = %v, want <= %v", perCallDeadline, githubCallTimeout)
	}

	attempts = 0
	err = s.githubCall(context.Background(), func(context.Context) error {
		attempts++
		return fmt.Errorf("github POST /repos/o/r/statuses/abc: 422 no commit")
	})
	if err == nil || attempts != 1 {
		t.Fatalf("422 should not retry: attempts=%d err=%v", attempts, err)
	}
}

func TestNoteGHFailureThrottlesPerRepoAndMessage(t *testing.T) {
	s := &Server{}
	errA := errors.New("github POST /repos/o/r/statuses/abc: 502 bad")
	errB := errors.New("dial tcp: lookup api.github.com: no such host")
	if !s.noteGHFailure("commit-status", "o/r", errA) {
		t.Fatal("first failure should log")
	}
	if s.noteGHFailure("commit-status", "o/r", errA) {
		t.Fatal("repeat failure within cooldown must be suppressed")
	}
	if !s.noteGHFailure("run-check", "o/r", errA) {
		t.Fatal("different kind should not share cooldown key")
	}
	if !s.noteGHFailure("commit-status", "o/r", errB) {
		t.Fatal("different error message should not share cooldown key")
	}

	s.ghFailMu.Lock()
	for k, until := range s.ghFailLog {
		if k == "commit-status|o/r|"+errA.Error() {
			s.ghFailLog[k] = until.Add(-2 * githubFailCooldown)
		}
	}
	s.ghFailMu.Unlock()
	if !s.noteGHFailure("commit-status", "o/r", errA) {
		t.Fatal("failure should log again after cooldown expires")
	}
}
