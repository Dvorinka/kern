package runner

import "strconv"

// SizeWorkers picks how many jobs this host runs at once and the --cpus value
// for each of them. concurrency > 0 is an operator pin. Zero means one worker
// per CPU, or hostCPUs/jobCPUs when jobCPUs is a positive number.
//
// Without an explicit jobCPUs pin, --cpus is the host ceiling, not an equal
// share: Docker's CFS quota caps a container only while it is runnable, so a
// lone or skewed job uses every idle core while concurrent jobs still share
// the host fairly through equal cgroup CPU weights. An explicit jobCPUs string
// is kept as written.
func SizeWorkers(hostCPUs, concurrency int, jobCPUs string) (workers int, cpus string) {
	if hostCPUs < 1 {
		hostCPUs = 1
	}
	pinned, err := strconv.ParseFloat(jobCPUs, 64)
	pinnedOK := err == nil && pinned > 0
	workers = concurrency
	if workers <= 0 {
		workers = hostCPUs
		if pinnedOK {
			workers = int(float64(hostCPUs) / pinned)
		}
		if workers < 1 {
			workers = 1
		}
	}
	if pinnedOK {
		return workers, jobCPUs
	}
	return workers, strconv.Itoa(hostCPUs)
}
