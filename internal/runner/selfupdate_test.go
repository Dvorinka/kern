package runner

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dvorinka/kern/internal/update"
)

func TestPlanReplace(t *testing.T) {
	image := update.RunnerImage + "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	raw := []byte(`{
		"Name": "/kern-runner",
		"Config": {
			"User": "",
			"Env": ["KERN_RUNNER_UPDATE=1", "KERN_RUNNER_JOIN_TOKEN=secret", ""],
			"Cmd": ["--control", "https://kern.example", "--name", "ci-runner-901"],
			"Entrypoint": ["kern-runner"]
		},
		"HostConfig": {
			"Binds": ["/var/run/docker.sock:/var/run/docker.sock", "/opt/kern/work:/opt/kern/work"],
			"NetworkMode": "bridge",
			"CgroupnsMode": "host",
			"Privileged": false,
			"RestartPolicy": {"Name": "unless-stopped", "MaximumRetryCount": 0}
		}
	}`)
	args, name, prev, err := planReplace(raw, image)
	if err != nil {
		t.Fatal(err)
	}
	if name != "kern-runner" || prev != "kern-runner-prev" {
		t.Fatalf("names %s %s", name, prev)
	}
	got := strings.Join(args, "\n")
	for _, want := range []string{
		"run\n-d\n--name\nkern-runner",
		"--restart\nunless-stopped",
		"--network\nbridge",
		"--cgroupns\nhost",
		"-v\n/var/run/docker.sock:/var/run/docker.sock",
		"-e\nKERN_RUNNER_JOIN_TOKEN=secret",
		"--entrypoint\nkern-runner",
		image + "\n--control\nhttps://kern.example\n--name\nci-runner-901",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "-e\n\n") {
		t.Fatal("empty env slipped through")
	}

	noSock := bytes.ReplaceAll(raw, []byte("/var/run/docker.sock"), []byte("/tmp/not-the-socket"))
	if _, _, _, err := planReplace(noSock, image); err == nil {
		t.Fatal("missing socket must be refused")
	}
	if _, _, _, err := planReplace(raw, "alpine:3"); err == nil {
		t.Fatal("foreign image must be refused")
	}
}

func TestPlanReplacePreservesContainerShape(t *testing.T) {
	image := update.RunnerImage + "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	raw := []byte(`{
		"Name": "/kern-runner",
		"Config": {
			"Env": ["MULTI=line1\nline2"],
			"Cmd": ["--control", "https://kern.example"],
			"Entrypoint": ["kern-runner", "--config", "/etc/kern/env"],
			"Labels": {"fleet": "ci"}
		},
		"HostConfig": {
			"Binds": ["/var/run/docker.sock:/var/run/docker.sock"],
			"Mounts": [{"Type":"bind","Source":"/github","Target":"/github","ReadOnly":false,"BindOptions":{"Propagation":"rprivate"}}],
			"Memory": 2147483648,
			"NanoCPUs": 1500000000,
			"Devices": [{"PathOnHost":"/dev/kvm","PathInContainer":"/dev/kvm","CgroupPermissions":"rwm"}],
			"SecurityOpt": ["seccomp=unconfined"],
			"ExtraHosts": ["kern.local:10.0.0.1"],
			"RestartPolicy": {"Name": "always"},
			"PortBindings": {"53/udp": [{"HostIp":"127.0.0.1","HostPort":"1053"}]}
		}
	}`)
	args, _, _, err := planReplace(raw, image)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(args, "\n")
	for _, want := range []string{
		"-v\n/var/run/docker.sock:/var/run/docker.sock",
		"--mount\ntype=bind,source=/github,target=/github,propagation=rprivate",
		"--memory\n2147483648",
		"--cpus\n1.5",
		"--device\n/dev/kvm:/dev/kvm:rwm",
		"--security-opt\nseccomp=unconfined",
		"--add-host\nkern.local:10.0.0.1",
		"--label\nfleet=ci",
		"-e\nMULTI=line1\nline2",
		"-p\n127.0.0.1:1053:53/udp",
		image + "\n--config\n/etc/kern/env\n--control\nhttps://kern.example",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in\n%s", want, got)
		}
	}
}

func TestPullImageWithRetry(t *testing.T) {
	t.Run("transient error succeeds on third attempt with backoff", func(t *testing.T) {
		var calls int
		var delays []time.Duration
		wantErr := errors.New("containerd ingest failed")
		err := pullImageWithRetry(context.Background(), 3, 2*time.Second, func(_ context.Context, d time.Duration) {
			delays = append(delays, d)
		}, func(context.Context) error {
			calls++
			if calls < 3 {
				return wantErr
			}
			return nil
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if calls != 3 {
			t.Fatalf("calls = %d, want 3", calls)
		}
		if !slices.Equal(delays, []time.Duration{2 * time.Second, 4 * time.Second}) {
			t.Fatalf("delays = %v, want [2s 4s]", delays)
		}
	})

	t.Run("cancelled context stops without retrying", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var calls int
		err := pullImageWithRetry(ctx, 3, 2*time.Second, func(context.Context, time.Duration) {
			t.Fatal("should not sleep when context already cancelled")
		}, func(context.Context) error {
			calls++
			return errors.New("aborted")
		})
		if err == nil {
			t.Fatal("expected error")
		}
		if calls != 1 {
			t.Fatalf("calls = %d, want 1", calls)
		}
	})

	t.Run("exhausted attempts return last error", func(t *testing.T) {
		var calls int
		wantErr := errors.New("permanent pull failure")
		err := pullImageWithRetry(context.Background(), 3, 2*time.Second, func(context.Context, time.Duration) {}, func(context.Context) error {
			calls++
			return wantErr
		})
		if !errors.Is(err, wantErr) {
			t.Fatalf("got err=%v, want %v", err, wantErr)
		}
		if calls != 3 {
			t.Fatalf("calls = %d, want 3", calls)
		}
	})
}

func TestAwaitReplacementReady(t *testing.T) {
	ok := func(context.Context, string) (replacementHealth, error) {
		return replacementHealth{Running: true, Status: "running", Health: "healthy"}, nil
	}
	if good, why := awaitReplacementReady(context.Background(), "c", 50*time.Millisecond, 5*time.Millisecond, ok); !good {
		t.Fatalf("healthy container rejected: %s", why)
	}

	exited := func(context.Context, string) (replacementHealth, error) {
		return replacementHealth{Status: "exited", ExitCode: 137, Error: "OOMKilled"}, nil
	}
	if good, why := awaitReplacementReady(context.Background(), "c", 50*time.Millisecond, 5*time.Millisecond, exited); good || !strings.Contains(why, "OOMKilled") {
		t.Fatalf("exited container accepted/reason wrong: %v %q", good, why)
	}

	unhealthy := func(context.Context, string) (replacementHealth, error) {
		return replacementHealth{Running: true, Status: "running", Health: "unhealthy"}, nil
	}
	if good, why := awaitReplacementReady(context.Background(), "c", 50*time.Millisecond, 5*time.Millisecond, unhealthy); good || !strings.Contains(why, "healthcheck") {
		t.Fatalf("unhealthy container accepted: %v %q", good, why)
	}

	calls := 0
	starting := func(context.Context, string) (replacementHealth, error) {
		calls++
		if calls < 3 {
			return replacementHealth{Running: true, Status: "running", Health: "starting"}, nil
		}
		return replacementHealth{Running: true, Status: "running", Health: "healthy"}, nil
	}
	if good, why := awaitReplacementReady(context.Background(), "c", time.Second, 2*time.Millisecond, starting); !good {
		t.Fatalf("starting container never became ready: %s", why)
	}

	stuck := func(context.Context, string) (replacementHealth, error) {
		return replacementHealth{Running: true, Status: "running", Health: "starting"}, nil
	}
	if good, _ := awaitReplacementReady(context.Background(), "c", 20*time.Millisecond, 5*time.Millisecond, stuck); good {
		t.Fatal("stuck starting healthcheck should time out")
	}

	noHealth := func(context.Context, string) (replacementHealth, error) {
		return replacementHealth{Running: true, Status: "running"}, nil
	}
	if good, why := awaitReplacementReady(context.Background(), "c", 25*time.Millisecond, 5*time.Millisecond, noHealth); !good {
		t.Fatalf("stable container without healthcheck rejected: %s", why)
	}
}
