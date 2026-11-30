package remote

import (
	"net/http/httptest"
	"testing"
)

func TestRelayAcceptsTokenViaSubprotocol(t *testing.T) {
	const token = "relay-secret-123"
	srv := NewRelayServer(RelayConfig{AuthToken: token})

	req := httptest.NewRequest("GET", "/ws?roomId=abc", nil)
	req.Header.Set("Sec-WebSocket-Protocol", "flitnix-token-"+token)
	if !srv.authorized(req) {
		t.Fatal("expected subprotocol token to authorize")
	}
	if got := relaySubprotocol(req); got != "flitnix-token-"+token {
		t.Fatalf("negotiated subprotocol = %q", got)
	}

	bad := httptest.NewRequest("GET", "/ws?roomId=abc", nil)
	bad.Header.Set("Sec-WebSocket-Protocol", "flitnix-token-wrong")
	if srv.authorized(bad) {
		t.Fatal("wrong subprotocol token must not authorize")
	}
}

func TestRelayLegacyQueryTokenStillWorks(t *testing.T) {
	const token = "relay-secret-456"
	srv := NewRelayServer(RelayConfig{AuthToken: token})
	req := httptest.NewRequest("GET", "/ws?roomId=abc&token="+token, nil)
	if !srv.authorized(req) {
		t.Fatal("legacy query token should still authorize")
	}
}
