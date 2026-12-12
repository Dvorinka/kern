package offload

import "testing"

func TestDefaultServePortIsHighTCPPort(t *testing.T) {
	for range 32 {
		port := DefaultServePort()
		if port < 20000 || port >= 60000 {
			t.Fatalf("port = %d", port)
		}
	}
}
