package ai

import "testing"

func TestIsFullLogEnv(t *testing.T) {
	for _, raw := range []string{"1", "true", "TRUE", "on", " yes "} {
		if !isFullLogEnv(raw) {
			t.Fatalf("AI_LOG_FULL=%q harus mengaktifkan mode penuh", raw)
		}
	}
	for _, raw := range []string{"", "0", "false", "off", "no", "2"} {
		if isFullLogEnv(raw) {
			t.Fatalf("AI_LOG_FULL=%q harus tetap ringkas", raw)
		}
	}
}
