package workflows

import (
	"strings"
	"testing"
)

func TestCompileServices(t *testing.T) {
	src := `on: push
jobs:
  j:
    runs-on: self-hosted
    services:
      pg:
        image: postgres:16
        env: {POSTGRES_PASSWORD: x}
        options: "--health-cmd 'pg_isready -U postgres' --health-interval 5s --privileged"
      bad:
        image: ""
    steps:
      - run: echo hi
`
	res, err := Compile(src, testCompiler)
	if err != nil {
		t.Fatal(err)
	}
	if res.Valid {
		t.Fatal("empty service image should be invalid")
	}
	j := findJob(t, res, "j")
	var pg *ServicePlan
	for i := range j.Services {
		if j.Services[i].Name == "pg" {
			pg = &j.Services[i]
		}
	}
	if pg == nil {
		t.Fatalf("pg service missing: %+v", j.Services)
	}
	if pg.Image != "postgres:16" || pg.Env["POSTGRES_PASSWORD"] != "x" {
		t.Fatalf("service spec: %+v", pg)
	}
	if len(pg.Options) != 4 || pg.Options[0] != "--health-cmd" {
		t.Fatalf("health options: %v", pg.Options)
	}
	if !hasDiagnostic(res, "services") {
		t.Fatalf("want services diagnostics (bad image + --privileged warn), got %+v", res.Diagnostics)
	}
}

func TestCompileServicePorts(t *testing.T) {
	src := `on: push
jobs:
  j:
    runs-on: self-hosted
    services:
      pg:
        image: postgres:16
        ports: ["5432:5432"]
      cache:
        image: redis:7
        ports: ["127.0.0.1:6379:6379"]
      remap:
        image: postgres:16
        ports: ["15432:5432"]
    steps:
      - run: echo hi
`
	res, err := Compile(src, testCompiler)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Valid {
		t.Fatalf("diagnostics: %+v", res.Diagnostics)
	}
	j := findJob(t, res, "j")
	got := map[string][]string{}
	for _, s := range j.Services {
		got[s.Name] = s.Ports
	}
	if len(got["pg"]) != 1 || got["pg"][0] != "5432" {
		t.Fatalf("pg ports: %v", got["pg"])
	}
	if len(got["cache"]) != 1 || got["cache"][0] != "6379" {
		t.Fatalf("cache ports: %v", got["cache"])
	}
	if len(got["remap"]) != 1 || got["remap"][0] != "15432:5432" {
		t.Fatalf("remap ports: %v", got["remap"])
	}
	for _, dg := range res.Diagnostics {
		if dg.Code == "services" && strings.Contains(dg.Message, "15432") {
			t.Fatalf("honoured remaps must not warn: %+v", dg)
		}
	}
}

func TestCompileServiceCredentials(t *testing.T) {
	src := `on: push
jobs:
  j:
    runs-on: self-hosted
    services:
      reg:
        image: registry.internal:5000/db:16
        credentials: {username: bot, password: s3cret}
      partial:
        image: postgres:16
        credentials: {username: only-user}
    steps:
      - run: echo hi
`
	res, err := Compile(src, testCompiler)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Valid {
		t.Fatalf("diagnostics: %+v", res.Diagnostics)
	}
	j := findJob(t, res, "j")
	var reg, partial *ServicePlan
	for i := range j.Services {
		switch j.Services[i].Name {
		case "reg":
			reg = &j.Services[i]
		case "partial":
			partial = &j.Services[i]
		}
	}
	if reg == nil || reg.Credentials == nil ||
		reg.Credentials.Username != "bot" || reg.Credentials.Password != "s3cret" {
		t.Fatalf("reg credentials: %+v", reg)
	}
	if partial == nil || partial.Credentials != nil {
		t.Fatalf("partial credentials should be dropped: %+v", partial)
	}
	found := false
	for _, dg := range res.Diagnostics {
		if dg.Code == "services" && strings.Contains(dg.Message, "username and password") {
			found = true
		}
	}
	if !found {
		t.Fatalf("want partial-credentials warning, got %+v", res.Diagnostics)
	}
}

func TestCompileServiceMemoryOptions(t *testing.T) {
	compile := func(options string) Result {
		t.Helper()
		res, err := Compile("on: push\njobs:\n  j:\n    runs-on: linux\n    services:\n      db:\n        image: postgres:17\n        options: >-\n          "+options+"\n    steps:\n      - run: true\n", testCompiler)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := compile("--tmpfs /var/lib/postgresql/data:size=1024m --shm-size=256m")
	if !res.Valid {
		t.Fatal(res.Diagnostics)
	}
	got := strings.Join(findJob(t, res, "j").Services[0].Options, " ")
	if got != "--tmpfs /var/lib/postgresql/data:rw,nosuid,nodev,noexec,size=1024m --shm-size 256m" {
		t.Fatal(got)
	}
	for _, bad := range []string{"--tmpfs /a:exec", "--tmpfs /a:dev", "--tmpfs /a:suid", "--tmpfs /a:size=2g", "--tmpfs /a:size=1m,size=2g", "--tmpfs /host:/a", "--tmpfs /a/../b", "--tmpfs relative", "--tmpfs /", "--tmpfs /a --tmpfs /b", "--shm-size 257m", "--shm-size 0", "--shm-size=18446744073709551616g", "--volume /host:/a", "--mount type=bind,src=/a,dst=/b", "--health-cmd --privileged"} {
		if r := compile(bad); r.Valid || !hasDiagnostic(r, "services") {
			t.Errorf("accepted %q: %+v", bad, r.Diagnostics)
		}
	}
}
