package runner

import "testing"

func TestUsePreviewHelperForDockerJobs(t *testing.T) {
	host := &executor{host: true, claim: &Claim{}}
	if host.usePreviewHelper() {
		t.Fatal("host executor must dial loopback directly")
	}
	for _, trust := range []string{"trusted", "pull_request", "fork"} {
		job := &executor{claim: &Claim{}}
		job.claim.Run.TrustLevel = trust
		if !job.usePreviewHelper() {
			t.Fatalf("%s docker job must enter the job netns", trust)
		}
	}
}
