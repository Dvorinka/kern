package runner

import "testing"

func TestProbeQuotaCPUs(t *testing.T) {
	prev := cgroupCPUQuotaCountersFn
	t.Cleanup(func() { cgroupCPUQuotaCountersFn = prev })

	cases := []struct {
		name       string
		usage      uint64
		quotaCores float64
		ok         bool
		wantQuota  float64
		wantOK     bool
	}{
		{name: "bounded positive quota", usage: 100, quotaCores: 4.5, ok: true, wantQuota: 4.5, wantOK: true},
		{name: "unbounded quota", usage: 100, quotaCores: 4.0, ok: false, wantQuota: 0, wantOK: false},
		{name: "zero quota", usage: 100, quotaCores: 0, ok: true, wantQuota: 0, wantOK: false},
		{name: "negative quota", usage: 100, quotaCores: -1, ok: true, wantQuota: 0, wantOK: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cgroupCPUQuotaCountersFn = func() (uint64, float64, bool) {
				return tc.usage, tc.quotaCores, tc.ok
			}
			got, ok := probeQuotaCPUs()
			if ok != tc.wantOK || got != tc.wantQuota {
				t.Fatalf("probeQuotaCPUs() = (%v, %v), want (%v, %v)", got, ok, tc.wantQuota, tc.wantOK)
			}
		})
	}
}
