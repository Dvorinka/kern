package store

import (
	"math"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSmartSchedulerInvariants(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatal(err)
	}
	makeProj := func(slug string) (uuid.UUID, uuid.UUID, uuid.UUID) {
		t.Helper()
		p, err := s.CreateProject(ctx, org.ID, slug, slug, "", "it/"+slug, "", "main")
		if err != nil {
			t.Fatal(err)
		}
		wf, err := s.UpsertWorkflow(ctx, p.ID, ".github/workflows/ci.yml", "CI")
		if err != nil {
			t.Fatal(err)
		}
		v, err := s.PutWorkflowVersion(ctx, wf.ID, "sha-"+slug, "name: CI", map[string]any{}, true, nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID, wf.ID, v.ID
	}
	pA, wA, vA := makeProj("proj-a")
	pB, wB, vB := makeProj("proj-b")

	r1, err := s.RegisterRunner(ctx, RegisterRunnerParams{
		OrgID: org.ID, Name: "host-r1", Hostname: "host-r1", OS: "linux", Arch: "amd64",
		Labels: []string{"ubuntu-latest"}, Executor: "docker", Concurrency: 2,
		HostGroup: "host-a", HostCPUBudget: 6, TokenHash: "h-host-r1",
	})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.RegisterRunner(ctx, RegisterRunnerParams{
		OrgID: org.ID, Name: "host-r2", Hostname: "host-r2", OS: "linux", Arch: "amd64",
		Labels: []string{"ubuntu-latest"}, Executor: "docker", Concurrency: 2,
		HostGroup: "host-a", HostCPUBudget: 6, TokenHash: "h-host-r2",
	})
	if err != nil {
		t.Fatal(err)
	}

	seedJob := func(pid, wid, vid uuid.UUID, key, class string, cpuMilli int, cpSec float64) Job {
		t.Helper()
		run, err := s.CreateRun(ctx, CreateRunParams{
			ProjectID: pid, WorkflowID: wid, WorkflowVersionID: vid,
			Event: "push", Ref: "refs/heads/main", TrustLevel: "trusted",
		}, []JobSeed{{
			Key: key, JobKey: key, RunsOn: []string{"ubuntu-latest"}, Needs: []string{},
			Image: "ubuntu:24.04", TimeoutSeconds: 600,
			ResourceClass: class, EstCPUMilli: cpuMilli, CriticalPathSeconds: cpSec,
		}})
		if err != nil {
			t.Fatal(err)
		}
		jobs, err := s.JobsForRun(ctx, run.ID)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("jobs: %v len=%d", err, len(jobs))
		}
		if err := s.SetJobQueued(ctx, jobs[0].ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PromoteQueuedRuns(ctx); err != nil {
			t.Fatal(err)
		}
		return jobs[0]
	}

	// 1. Host-group budget: r1 takes 4-CPU heavy job. r2 cannot claim another
	// 4-CPU job (4+4 > 6), can claim a 2-CPU medium job (4+2 <= 6), and
	// LightOnly bypasses the heavy host budget.
	heavy1 := seedJob(pA, wA, vA, "heavy-1", "heavy", 4000, 300)
	c1, err := s.ClaimJob(ctx, r1.ID, 60*time.Second)
	if err != nil || c1 == nil || c1.Job.ID != heavy1.ID {
		t.Fatalf("r1 claim heavy1 = (%v, %v)", c1, err)
	}
	heavy2 := seedJob(pB, wB, vB, "heavy-2", "heavy", 4000, 300)
	if c, err := s.ClaimJob(ctx, r2.ID, 60*time.Second); err != nil || c != nil {
		t.Fatalf("host budget must block second 4-CPU heavy job, got (%v, %v)", c, err)
	}
	light1 := seedJob(pB, wB, vB, "light-1", "light", 500, 15)
	cLight, err := s.ClaimJobWithOptions(ctx, r2.ID, 60*time.Second, ClaimJobOptions{LightOnly: true})
	if err != nil || cLight == nil || cLight.Job.ID != light1.ID {
		t.Fatalf("LightOnly must claim light job despite heavy host budget, got (%v, %v)", cLight, err)
	}
	// Mark light1 complete so r2 load is back to 0 and fair-share test can run cleanly.
	if _, err := s.pool.Exec(ctx, `UPDATE jobs SET status = 'completed' WHERE id = $1`, light1.ID); err != nil {
		t.Fatal(err)
	}
	// 2. Fair-share: proj-a already has heavy1 in_progress; idle proj-b 2-CPU job
	// claims ahead of proj-a's 2-CPU job even though proj-a's has higher critical path.
	medA := seedJob(pA, wA, vA, "med-a", "medium", 2000, 500)
	medB := seedJob(pB, wB, vB, "med-b", "medium", 2000, 100)
	cFair, err := s.ClaimJob(ctx, r2.ID, 60*time.Second)
	if err != nil || cFair == nil || cFair.Job.ID != medB.ID {
		t.Fatalf("fair-share: expected idle proj-b (%s), got (%v, %v) (proj-a=%s)", medB.ID, cFair, err, medA.ID)
	}
	// Clean running jobs so critical-path check runs on an empty host budget.
	if _, err := s.pool.Exec(ctx, `UPDATE jobs SET status = 'completed' WHERE id IN ($1, $2, $3)`, heavy1.ID, heavy2.ID, medB.ID); err != nil {
		t.Fatal(err)
	}
	// 3. Critical-path tie-break within same project (both fresh, equal priority).
	cpLong := seedJob(pA, wA, vA, "cp-long", "medium", 2000, 700)
	cCP, err := s.ClaimJob(ctx, r1.ID, 60*time.Second)
	if err != nil || cCP == nil || cCP.Job.ID != cpLong.ID {
		t.Fatalf("critical path: expected %s ahead of %s, got (%v, %v)", cpLong.ID, medA.ID, cCP, err)
	}
}

type simJob struct {
	id         int
	project    int
	arrivalSec float64
	durSec     float64
	light      bool
	cpus       int
	started    bool
	startSec   float64
	doneSec    float64
}

func percentile(vals []float64, p float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	s := append([]float64(nil), vals...)
	sort.Float64s(s)
	idx := int(math.Ceil(p*float64(len(s)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(s) {
		idx = len(s) - 1
	}
	return s[idx]
}

func simulateFleet(jobsIn []simJob, smart bool) (p50Wait, p95Wait, makespan float64) {
	jobs := make([]simJob, len(jobsIn))
	copy(jobs, jobsIn)
	const (
		numRunners    = 4
		hostCPUBudget = 16
		lightPerRun   = 2
	)
	type slot struct {
		runner int
		light  bool
		jobIdx int
		endSec float64
	}
	var running []slot
	runnerHeavy := make([]int, numRunners)
	runnerLight := make([]int, numRunners)
	projRunning := map[int]int{}
	hostUsedCPUs := 0
	now := 0.0
	completed := 0
	waits := make([]float64, 0, len(jobs))

	pickNext := func(lightOnly bool) int {
		best := -1
		for i := range jobs {
			if jobs[i].started || jobs[i].arrivalSec > now {
				continue
			}
			if lightOnly && !jobs[i].light {
				continue
			}
			if !smart {
				if best == -1 || jobs[i].arrivalSec < jobs[best].arrivalSec {
					best = i
				}
				continue
			}
			if !lightOnly && hostUsedCPUs > 0 && hostUsedCPUs+jobs[i].cpus > hostCPUBudget {
				continue
			}
			if best == -1 {
				best = i
				continue
			}
			starveI := (now - jobs[i].arrivalSec) >= 180
			starveB := (now - jobs[best].arrivalSec) >= 180
			if starveI != starveB {
				if starveI {
					best = i
				}
				continue
			}
			if !starveI {
				if projRunning[jobs[i].project] != projRunning[jobs[best].project] {
					if projRunning[jobs[i].project] < projRunning[jobs[best].project] {
						best = i
					}
					continue
				}
				if jobs[i].durSec != jobs[best].durSec {
					if jobs[i].durSec > jobs[best].durSec {
						best = i
					}
					continue
				}
			}
			if jobs[i].arrivalSec < jobs[best].arrivalSec {
				best = i
			}
		}
		return best
	}

	for completed < len(jobs) {
		// Reap finished slots at <= now.
		kept := running[:0]
		for _, sl := range running {
			if sl.endSec <= now+1e-9 {
				j := &jobs[sl.jobIdx]
				j.doneSec = sl.endSec
				projRunning[j.project]--
				if sl.light {
					runnerLight[sl.runner]--
				} else {
					runnerHeavy[sl.runner]--
					hostUsedCPUs -= j.cpus
				}
				completed++
				continue
			}
			kept = append(kept, sl)
		}
		running = kept

		// Fill light fast-lane slots first in smart mode.
		if smart {
			for r := 0; r < numRunners; r++ {
				for runnerLight[r] < lightPerRun {
					idx := pickNext(true)
					if idx == -1 {
						break
					}
					j := &jobs[idx]
					j.started = true
					j.startSec = now
					waits = append(waits, now-j.arrivalSec)
					runnerLight[r]++
					projRunning[j.project]++
					running = append(running, slot{runner: r, light: true, jobIdx: idx, endSec: now + j.durSec})
				}
			}
		}
		// Fill primary worker slots.
		for r := 0; r < numRunners; r++ {
			for runnerHeavy[r] < 1 {
				idx := pickNext(false)
				if idx == -1 {
					break
				}
				j := &jobs[idx]
				j.started = true
				j.startSec = now
				waits = append(waits, now-j.arrivalSec)
				runnerHeavy[r]++
				hostUsedCPUs += j.cpus
				projRunning[j.project]++
				running = append(running, slot{runner: r, light: false, jobIdx: idx, endSec: now + j.durSec})
			}
		}

		// Advance clock to earliest completion or next arrival.
		nextT := math.Inf(1)
		for _, sl := range running {
			if sl.endSec < nextT {
				nextT = sl.endSec
			}
		}
		for i := range jobs {
			if !jobs[i].started && jobs[i].arrivalSec > now && jobs[i].arrivalSec < nextT {
				nextT = jobs[i].arrivalSec
			}
		}
		if math.IsInf(nextT, 1) {
			break
		}
		now = nextT
	}
	for _, j := range jobs {
		if j.doneSec > makespan {
			makespan = j.doneSec
		}
	}
	return percentile(waits, 0.50), percentile(waits, 0.95), makespan
}

func TestSmartSchedulerThroughputComparison(t *testing.T) {
	// Deterministic LCG workload mirroring the fleet audit:
	// 80 jobs arriving in a burst over 10 minutes: 50% light (2-30s, 1 CPU),
	// 50% heavy (180-300s, 4 CPU), dominant repo generating 60% of traffic.
	var state uint64 = 42
	nextFloat := func() float64 {
		state = state*6364136223846793005 + 1442695040888963407
		return float64(state>>33) / float64(1<<31)
	}
	workload := make([]simJob, 80)
	for i := range workload {
		light := i%2 == 0
		proj := 0 // dominant repo 60%
		if nextFloat() >= 0.6 {
			proj = 1 + int(nextFloat()*3)
		}
		dur := 180 + nextFloat()*120
		cpus := 4
		if light {
			dur = 2 + nextFloat()*28
			cpus = 1
		}
		workload[i] = simJob{
			id:         i,
			project:    proj,
			arrivalSec: float64(i) * 7.5,
			durSec:     dur,
			light:      light,
			cpus:       cpus,
		}
	}

	legP50, legP95, legSpan := simulateFleet(workload, false)
	smtP50, smtP95, smtSpan := simulateFleet(workload, true)
	p50Red := (1 - smtP50/legP50) * 100
	p95Red := (1 - smtP95/legP95) * 100
	spanRed := (1 - smtSpan/legSpan) * 100

	t.Logf("MEASURED scheduler simulation (80 jobs: 50%% light 2-30s, 50%% heavy 180-300s, 60%% dominant repo, 4 runners):")
	t.Logf("  legacy FIFO/1-slot:  wait_p50=%.1fs wait_p95=%.1fs makespan=%.1fs", legP50, legP95, legSpan)
	t.Logf("  smart fair+fastlane: wait_p50=%.1fs wait_p95=%.1fs makespan=%.1fs", smtP50, smtP95, smtSpan)
	t.Logf("  delta:               wait_p50=-%.1f%% wait_p95=-%.1f%% makespan=-%.1f%%", p50Red, p95Red, spanRed)
	if smtP50 >= legP50 || smtP95 >= legP95 {
		t.Fatalf("smart scheduler did not reduce queue wait: legacy=(%.1f, %.1f) smart=(%.1f, %.1f)",
			legP50, legP95, smtP50, smtP95)
	}
}

func TestRunnerHostMemBudgetBigint(t *testing.T) {
	s, ctx := testStore(t)
	org, err := s.FirstOrg(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const wantMem int64 = int64(48) << 30 // exceeds math.MaxInt32 (51539607552)
	if wantMem <= math.MaxInt32 {
		t.Fatalf("test constant %d must exceed int4 max", wantMem)
	}

	reg, err := s.RegisterRunner(ctx, RegisterRunnerParams{
		OrgID: org.ID, Name: "bigint-reg-runner", Hostname: "bigint-reg", OS: "linux", Arch: "amd64",
		Labels: []string{"ubuntu-latest"}, Executor: "docker", Concurrency: 1,
		HostGroup: "big-host", HostCPUBudget: 16, HostMemBudgetBytes: wantMem, TokenHash: "h-bigint-reg",
	})
	if err != nil {
		t.Fatalf("RegisterRunner 48GiB: %v", err)
	}
	if reg.HostMemBudgetBytes != wantMem {
		t.Fatalf("RegisterRunner HostMemBudgetBytes = %d, want %d", reg.HostMemBudgetBytes, wantMem)
	}

	ins, err := s.InsertRunner(ctx, RegisterRunnerParams{
		OrgID: org.ID, Name: "bigint-ins-runner", Hostname: "bigint-ins", OS: "linux", Arch: "amd64",
		Labels: []string{"ubuntu-latest"}, Executor: "docker", Concurrency: 1,
		HostGroup: "big-host", HostCPUBudget: 16, HostMemBudgetBytes: wantMem, TokenHash: "h-bigint-ins",
	})
	if err != nil {
		t.Fatalf("InsertRunner 48GiB: %v", err)
	}
	if ins.HostMemBudgetBytes != wantMem {
		t.Fatalf("InsertRunner HostMemBudgetBytes = %d, want %d", ins.HostMemBudgetBytes, wantMem)
	}

	hbMem := wantMem + (int64(16) << 30)
	if err := s.Heartbeat(ctx, reg.ID, HostMetrics{HostMemBudgetBytes: &hbMem}); err != nil {
		t.Fatalf("Heartbeat 64GiB: %v", err)
	}
	got, err := s.Runner(ctx, reg.ID)
	if err != nil {
		t.Fatalf("Runner: %v", err)
	}
	if got.HostMemBudgetBytes != hbMem {
		t.Fatalf("Heartbeat HostMemBudgetBytes = %d, want %d", got.HostMemBudgetBytes, hbMem)
	}
}
