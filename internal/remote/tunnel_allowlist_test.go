package remote

import "testing"

func TestTunnelAllowsPersonalAndGuestAPIPaths(t *testing.T) {
	for _, path := range []string{"/api/files", "/api/downloads/x/content", "/guest-api/rooms", "/ping", "/healthz"} {
		if !isAllowedTunnelPath(path) {
			t.Errorf("expected %q to be tunnel-allowed", path)
		}
	}
	for _, path := range []string{"", "api/files", "/secret", "/api-escape", "/guest-api-escape"} {
		if isAllowedTunnelPath(path) {
			t.Errorf("expected %q to be tunnel-denied", path)
		}
	}
}
