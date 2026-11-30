package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/itsyamin/flitnix/internal/devices"
	"github.com/itsyamin/flitnix/internal/events"
	"github.com/itsyamin/flitnix/internal/server"
	"github.com/itsyamin/flitnix/internal/session"
)

type mockWindowOps struct {
	w, h        int
	minW, minH  int
	x, y        int
	alwaysOnTop bool
}

func (m *mockWindowOps) GetSize() (int, int)     { return m.w, m.h }
func (m *mockWindowOps) SetSize(w, h int)        { m.w, m.h = w, h }
func (m *mockWindowOps) SetMinSize(w, h int)     { m.minW, m.minH = w, h }
func (m *mockWindowOps) GetPosition() (int, int) { return m.x, m.y }
func (m *mockWindowOps) SetPosition(x, y int)    { m.x, m.y = x, y }
func (m *mockWindowOps) SetAlwaysOnTop(b bool)   { m.alwaysOnTop = b }

func TestCompactModeWindowRestoreAndMultiMonitor(t *testing.T) {
	app := newIsolatedApp(t)
	t.Cleanup(func() { app.shutdown(context.Background()) })
	app.startup(context.Background())

	// Simulate secondary monitor at negative X coordinate and custom size.
	mock := &mockWindowOps{w: 1440, h: 900, x: -1920, y: 120}
	app.compactMgr = &compactManager{ops: mock}

	st := app.EnterCompactMode(true)
	if !st.Active || !st.AlwaysOnTop {
		t.Fatalf("expected active compact mode with alwaysOnTop=true: %+v", st)
	}
	if mock.w != compactWindowWidth || mock.h != compactWindowHeight || !mock.alwaysOnTop {
		t.Fatalf("unexpected compact window state: %+v", mock)
	}

	// Toggle alwaysOnTop off while compact.
	st = app.SetCompactAlwaysOnTop(false)
	if st.AlwaysOnTop || mock.alwaysOnTop {
		t.Fatalf("expected alwaysOnTop=false")
	}

	// Exit compact mode must restore exact prior size and multi-monitor position.
	restored := app.ExitCompactMode()
	if restored.Active || restored.AlwaysOnTop {
		t.Fatalf("expected compact mode deactivated: %+v", restored)
	}
	if mock.w != 1440 || mock.h != 900 || mock.x != -1920 || mock.y != 120 {
		t.Fatalf("expected window restored to 1440x900 @ (-1920,120), got %dx%d @ (%d,%d)", mock.w, mock.h, mock.x, mock.y)
	}
}

func TestCompactModeRestoresSmallWindowExactly(t *testing.T) {
	app := newIsolatedApp(t)
	t.Cleanup(func() { app.shutdown(context.Background()) })
	app.startup(context.Background())

	mock := &mockWindowOps{w: 500, h: 400, x: 40, y: 60}
	app.compactMgr = &compactManager{ops: mock}
	app.EnterCompactMode(false)
	restored := app.ExitCompactMode()
	if restored.Active {
		t.Fatalf("compact mode still active: %+v", restored)
	}
	if mock.w != 500 || mock.h != 400 || mock.x != 40 || mock.y != 60 {
		t.Fatalf("small window not restored exactly: %dx%d @ (%d,%d)", mock.w, mock.h, mock.x, mock.y)
	}
	if mock.minW > 300 || mock.minH > 300 {
		t.Fatalf("exit permanently enlarged the minimum size to %dx%d", mock.minW, mock.minH)
	}
}

func TestPingConnectedDevicesRateLimitMuteAndAuth(t *testing.T) {
	app := newIsolatedApp(t)
	t.Cleanup(func() { app.shutdown(context.Background()) })
	app.startup(context.Background())

	// Unknown/unpaired target device must be rejected.
	if _, err := app.PingConnectedDevices("unknown-device-id"); err == nil {
		t.Fatalf("expected error pinging unpaired/unknown device")
	}

	// No active session -> returns ActiveSessions=0, Delivered=false.
	resIdle, err := app.PingConnectedDevices("")
	if err != nil || resIdle.Delivered || resIdle.ActiveSessions != 0 {
		t.Fatalf("expected non-delivered idle result, got %+v err=%v", resIdle, err)
	}

	sess, err := app.sessions.Create()
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _ := devices.GenerateKeyPair()
	dev, err := app.devicesStore.Add("Phone", pub, true)
	if err != nil {
		t.Fatal(err)
	}

	sub, err := app.events.SubscribePersonal(sess.Key())
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	// First ping succeeds and delivers device.ping_alert event.
	res1, err := app.PingConnectedDevices(dev.ID)
	if err != nil || !res1.Delivered || res1.RateLimited {
		t.Fatalf("expected first ping delivered, got %+v err=%v", res1, err)
	}
	select {
	case ev := <-sub.C():
		if ev.Type != events.TypeDevicePingAlert {
			t.Fatalf("expected event type %s, got %s", events.TypeDevicePingAlert, ev.Type)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for ping SSE event")
	}

	// Immediate second ping must be rate-limited.
	res2, err := app.PingConnectedDevices(dev.ID)
	if err != nil || res2.Delivered || !res2.RateLimited || res2.RetryAfterSec < 1 {
		t.Fatalf("expected rate-limited second ping, got %+v err=%v", res2, err)
	}

	// Mute toggle works.
	if !app.SetPingAlertsMuted(true) || !app.IsPingAlertsMuted() {
		t.Fatalf("expected ping alerts muted")
	}
	if app.SetPingAlertsMuted(false) || app.IsPingAlertsMuted() {
		t.Fatalf("expected ping alerts unmuted")
	}
}

func TestHTTPPingAlertEndpointRateLimitAndMute(t *testing.T) {
	sessMgr := session.NewManager(session.Config{})
	devStore, err := devices.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dev, err := devStore.Add("Ping Phone", pub, false)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := sessMgr.CreateForDevice(dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	hub := events.NewHub()
	defer hub.Close()

	muted := false
	srv := server.New(server.Config{
		Services: &server.Services{
			Sessions:    sessMgr,
			Devices:     devStore,
			Events:      hub,
			PingLimiter: server.NewPingRateLimiter(5*time.Second, time.Now),
			IsPingMuted: func() bool { return muted },
		},
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Unauthenticated request rejected.
	unauthResp, err := http.Post(ts.URL+"/api/ping-alert", "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthorized, got %d", unauthResp.StatusCode)
	}

	// A valid but untrusted QR session cannot ping the desktop.
	qrSess, _ := sessMgr.Create()
	qrReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/ping-alert", bytes.NewReader([]byte(`{}`)))
	qrReq.Header.Set("Authorization", "Bearer "+qrSess.Token())
	qrResp, err := http.DefaultClient.Do(qrReq)
	if err != nil {
		t.Fatal(err)
	}
	qrResp.Body.Close()
	if qrResp.StatusCode != http.StatusForbidden {
		t.Fatalf("untrusted QR ping = %d; want 403", qrResp.StatusCode)
	}

	// Authenticated first ping succeeds.
	req1, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/ping-alert", bytes.NewReader([]byte(`{"message":"Where is my laptop?"}`)))
	req1.Header.Set("Authorization", "Bearer "+sess.Token())
	req1.Header.Set("Content-Type", "application/json")
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatal(err)
	}
	var body1 map[string]any
	_ = json.NewDecoder(resp1.Body).Decode(&body1)
	resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK || body1["delivered"] != true {
		t.Fatalf("expected 200 delivered=true, got %d %+v", resp1.StatusCode, body1)
	}

	// Second immediate ping returns 429 Too Many Requests with Retry-After.
	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/ping-alert", bytes.NewReader([]byte(`{}`)))
	req2.Header.Set("Authorization", "Bearer "+sess.Token())
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusTooManyRequests || resp2.Header.Get("Retry-After") == "" {
		t.Fatalf("expected 429 with Retry-After header, got %d", resp2.StatusCode)
	}
}
