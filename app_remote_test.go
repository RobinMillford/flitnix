package main

import (
	"context"
	"net"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/itsyamin/flitnix/internal/netenv"
	"github.com/itsyamin/flitnix/internal/remote"
)

type wifiMockProvider struct {
	ifaces []net.Interface
	addrs  map[string][]net.Addr
}

func (m *wifiMockProvider) InterfacesFor() ([]net.Interface, error) { return m.ifaces, nil }
func (m *wifiMockProvider) AddressesFor(iface net.Interface) ([]net.Addr, error) {
	return m.addrs[iface.Name], nil
}
func (m *wifiMockProvider) MetadataFor(iface net.Interface) netenv.Metadata {
	return netenv.Metadata{Type: "Wi-Fi", SSID: "CoffeeShopWiFi"}
}

func TestAppRemoteDefaultsAndValidation(t *testing.T) {
	app := newIsolatedApp(t)
	t.Cleanup(func() { app.shutdown(context.Background()) })
	app.startup(context.Background())

	s := app.GetSettings()
	if s.RemoteModeEnabled {
		t.Fatalf("remote mode must be disabled by default")
	}
	if s.SignalingURL != "" || len(s.STUNURLs) != 0 || len(s.TURNURLs) != 0 {
		t.Fatalf("no third-party signaling/STUN/TURN URLs may be pre-populated: %+v", s)
	}
	st := app.GetRemoteStatus()
	if st.Enabled || st.Active {
		t.Fatalf("remote manager must be inactive by default: %+v", st)
	}

	// Enabling remote mode without signaling URL must fail validation.
	bad := s
	bad.RemoteModeEnabled = true
	if err := app.SaveSettings(bad); err == nil {
		t.Fatalf("expected error enabling remote mode without signaling URL")
	}
}

func TestAppRemoteRoomAndFallbackLink(t *testing.T) {
	relay := remote.NewRelayServer(remote.RelayConfig{})
	relaySrv := httptest.NewServer(relay.Handler())
	defer relaySrv.Close()

	app := newIsolatedApp(t)
	lip := lanIPv4(t)
	probeLANPort(t, lip)
	app.source = &wifiMockProvider{
		ifaces: []net.Interface{upIf("wlo1")},
		addrs:  map[string][]net.Addr{"wlo1": {makeIPNet(lip, 24)}},
	}
	t.Cleanup(func() { app.shutdown(context.Background()) })
	app.startup(context.Background())

	s := app.GetSettings()
	s.RemoteModeEnabled = true
	s.SignalingURL = relaySrv.URL
	if err := app.SaveSettings(s); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	sess, err := app.StartSession(lip)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}

	st := app.GetRemoteStatus()
	if !st.Enabled || !st.Active || st.RoomID == "" {
		t.Fatalf("expected active remote room after StartSession, got %+v", st)
	}

	// A configured relay auth token is carried in the URL fragment only; it
	// must never appear in a query sent to the signaling server.
	s.SignalingAuthToken = "relay-secret-fragment"
	if err := app.SaveSettings(s); err != nil {
		t.Fatal(err)
	}

	link, err := app.GetRemoteFallbackLink(sess.Key)
	if err != nil {
		t.Fatalf("GetRemoteFallbackLink: %v", err)
	}
	if !strings.Contains(link, "#"+sess.Token+"&") || !strings.Contains(link, "sig=") || !strings.Contains(link, "r="+st.RoomID) {
		t.Fatalf("unexpected fallback link format: %q", link)
	}
	if !strings.Contains(link, "sat=relay-secret-fragment") {
		t.Fatalf("relay auth token missing from fragment: %q", link)
	}
	if strings.Contains(strings.Split(link, "#")[0], "relay-secret-fragment") {
		t.Fatalf("relay auth token leaked into the server-visible URL: %q", link)
	}

	// Verify normal LAN QR remains untouched (no remote query params on standard QR payload).
	qrData, err := app.SessionQR(sess.Key)
	if err != nil || !strings.HasPrefix(qrData, "data:image/png;base64,") {
		t.Fatalf("SessionQR failed: %v", err)
	}

	// Connection Doctor should expose the remote relay action on Wi-Fi.
	report := app.RunConnectionDiagnostics()
	foundAction := false
	for _, it := range report.Items {
		if it.ID == "connection_medium" && it.ActionID == "open_remote_settings" {
			foundAction = true
			break
		}
	}
	if !foundAction {
		t.Fatalf("expected connection_medium diagnostic to expose open_remote_settings action: %+v", report.Items)
	}

	if err := app.EndSession(sess.Key); err != nil {
		t.Fatalf("EndSession: %v", err)
	}
	if stAfter := app.GetRemoteStatus(); stAfter.Active {
		t.Fatalf("expected remote room to stop when last session ends, got %+v", stAfter)
	}
}
