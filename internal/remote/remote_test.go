package remote

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itsyamin/flitnix/internal/devices"
	"github.com/itsyamin/flitnix/internal/session"
	"github.com/itsyamin/flitnix/internal/transfer"
	"github.com/pion/turn/v4"
	"github.com/pion/webrtc/v4"
)

func TestConfigDefaultsAndNoSilentThirdPartyRelay(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Enabled {
		t.Fatalf("expected remote mode disabled by default")
	}
	if len(cfg.STUNURLs) != 0 || len(cfg.TURNURLs) != 0 || cfg.SignalingURL != "" {
		t.Fatalf("expected zero default STUN/TURN/signaling URLs, got %+v", cfg)
	}
	ice := BuildICEServers(cfg)
	if len(ice) != 0 {
		t.Fatalf("expected zero ICE servers when unconfigured, got %+v", ice)
	}

	if _, err := ValidateAndNormalize(Config{Enabled: true}); err == nil {
		t.Fatalf("expected error when enabled without signaling URL")
	}
	if _, err := ValidateAndNormalize(Config{
		Enabled:      true,
		SignalingURL: "ftp://bad.example.com",
	}); err == nil {
		t.Fatalf("expected error for invalid signaling scheme")
	}
	if _, err := ValidateAndNormalize(Config{
		Enabled:      true,
		SignalingURL: "wss://relay.example.com/ws",
		STUNURLs:     []string{"http://not-stun"},
	}); err == nil {
		t.Fatalf("expected error for invalid STUN scheme")
	}

	valid, err := ValidateAndNormalize(Config{
		Enabled:      true,
		SignalingURL: " https://relay.example.com ",
		STUNURLs:     []string{"stun:relay.example.com:3478", "stun:relay.example.com:3478"},
		TURNURLs:     []string{"turn:relay.example.com:3478?transport=udp"},
		TURNUsername: "u",
		TURNCredential: "p",
	})
	if err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}
	if len(valid.STUNURLs) != 1 || len(valid.TURNURLs) != 1 {
		t.Fatalf("expected deduplicated STUN/TURN URLs, got %+v", valid)
	}
	servers := BuildICEServers(valid)
	if len(servers) != 2 {
		t.Fatalf("expected 2 ICE server entries, got %d", len(servers))
	}
}

func TestSignalingEnvelopeAuthAndReplay(t *testing.T) {
	id, err := NewEphemeralIdentity()
	if err != nil {
		t.Fatal(err)
	}
	roomSecret := "super-secret-room-token"
	roomID := DeriveRoomID(roomSecret)

	env := SignalingEnvelope{
		RoomID:  roomID,
		Type:    SignalTypeJoin,
		Payload: `{"role":"peer"}`,
	}
	if err := SignEnvelope(id.PrivKey, id.PubKey, roomSecret, &env); err != nil {
		t.Fatal(err)
	}
	replay := NewReplayCache()
	if err := VerifyEnvelope(env, roomID, roomSecret, replay); err != nil {
		t.Fatalf("expected valid envelope, got %v", err)
	}
	// Replay must fail.
	if err := VerifyEnvelope(env, roomID, roomSecret, replay); err == nil {
		t.Fatalf("expected replay rejection")
	}
	// Tampered payload must fail.
	tampered := env
	tampered.Nonce = "abcdef0123456789abcdef0123456789"
	tampered.Payload = `{"role":"attacker"}`
	if err := VerifyEnvelope(tampered, roomID, roomSecret, nil); err == nil {
		t.Fatalf("expected signature rejection on tampered payload")
	}
	// Wrong room secret must fail.
	if err := VerifyEnvelope(env, roomID, "wrong-secret", nil); err == nil {
		t.Fatalf("expected room HMAC mismatch")
	}
	// Expired timestamp must fail.
	expired := env
	expired.Timestamp = time.Now().UTC().Add(-5 * time.Minute).Unix()
	expired.Nonce = "11111111111111111111111111111111"
	if err := SignEnvelope(id.PrivKey, id.PubKey, roomSecret, &expired); err != nil {
		t.Fatal(err)
	}
	if err := VerifyEnvelope(expired, roomID, roomSecret, nil); err == nil {
		t.Fatalf("expected expired signaling envelope rejection")
	}
}

func TestE2ESessionReplayAndTamperProtection(t *testing.T) {
	var kShared [32]byte
	var tHash [32]byte
	_, _ = rand.Read(kShared[:])
	_, _ = rand.Read(tHash[:])

	hostE2E, err := NewE2ESession(kShared[:], tHash, true, 123456, "123-456", "peer", "pub")
	if err != nil {
		t.Fatal(err)
	}
	peerE2E, err := NewE2ESession(kShared[:], tHash, false, 123456, "123-456", "host", "pub")
	if err != nil {
		t.Fatal(err)
	}

	msg1 := peerE2E.Seal([]byte("hello flitnix"))
	msg2 := peerE2E.Seal([]byte("second frame"))

	out1, err := hostE2E.Open(msg1)
	if err != nil || string(out1) != "hello flitnix" {
		t.Fatalf("unexpected open1: %q %v", out1, err)
	}
	// Replay msg1 must fail.
	if _, err := hostE2E.Open(msg1); err == nil {
		t.Fatalf("expected replay rejection")
	}
	// Tampered ciphertext must fail.
	bad := append([]byte(nil), msg2...)
	bad[len(bad)-1] ^= 0xff
	if _, err := hostE2E.Open(bad); err == nil {
		t.Fatalf("expected authentication failure on tampered ciphertext")
	}
	// Valid msg2 still works.
	out2, err := hostE2E.Open(msg2)
	if err != nil || string(out2) != "second frame" {
		t.Fatalf("unexpected open2: %q %v", out2, err)
	}
}

func TestRelayServerAuthAndZeroStorage(t *testing.T) {
	relay := NewRelayServer(RelayConfig{AuthToken: "relay-secret"})
	ts := httptest.NewServer(relay.Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var health map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatal(err)
	}
	if health["storesFiles"] != false {
		t.Fatalf("relay healthz must advertise storesFiles=false, got %+v", health)
	}

	id, _ := NewEphemeralIdentity()
	roomID := DeriveRoomID("test-room-1")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Wrong token rejected.
	if _, err := NewSignalingClient(ctx, ts.URL, "wrong", roomID, "s", id.PubKey, id.PrivKey); err == nil {
		t.Fatalf("expected unauthorized rejection with wrong relay auth token")
	}
	// Valid token accepted.
	sig, err := NewSignalingClient(ctx, ts.URL, "relay-secret", roomID, "s", id.PubKey, id.PrivKey)
	if err != nil {
		t.Fatalf("expected valid signaling connection, got %v", err)
	}
	_ = sig.Close()
}

func TestWebRTCE2EFileTransferAndSAS(t *testing.T) {
	relay := NewRelayServer(RelayConfig{AuthToken: "test-token"})
	relaySrv := httptest.NewServer(relay.Handler())
	defer relaySrv.Close()

	hostID, err := devices.LoadOrCreateHostIdentity("")
	if err != nil {
		t.Fatal(err)
	}
	peerID, err := NewEphemeralIdentity()
	if err != nil {
		t.Fatal(err)
	}

	hostPub := ed25519.PublicKey(hostID.PublicKeyBytes())
	privBytes, err := hex.DecodeString(hostID.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	hostPriv := ed25519.PrivateKey(privBytes)

	// Setup real local transfer store & HTTP handler backed by Flitnix's transfer engine.
	tempDir := t.TempDir()
	store, err := transfer.NewStore(transfer.StoreConfig{Dir: filepath.Join(tempDir, "recv")})
	if err != nil {
		t.Fatal(err)
	}
	svc := transfer.NewService(transfer.Config{Store: store})
	sessMgr := session.NewManager(session.Config{})
	sess, err := sessMgr.Create()
	if err != nil {
		t.Fatal(err)
	}

	// Simple API handler verifying Bearer token and storing streamed body via transfer.Store.
	payload := bytes.Repeat([]byte("FLITNIX-WEBRTC-E2E-DATA-0123456789ABCDEF"), 64*1024) // ~2.5 MiB
	expectedSum := sha256.Sum256(payload)
	expectedHex := hex.EncodeToString(expectedSum[:])

	apiMux := http.NewServeMux()
	apiMux.HandleFunc("GET /api/ping-check", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+sess.Token() {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	apiMux.HandleFunc("PUT /api/test-upload", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+sess.Token() {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		part, err := store.OpenPart("webrtc-upload.bin")
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(part, h), r.Body)
		if err != nil {
			_ = part.Abort()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if _, err := part.Commit(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = svc
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"bytes":  n,
			"sha256": hex.EncodeToString(h.Sum(nil)),
		})
	})

	roomSecret := sess.Token()
	roomID := DeriveRoomID(roomSecret)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	hostSig, err := NewSignalingClient(ctx, relaySrv.URL, "test-token", roomID, roomSecret, hostPub, hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	defer hostSig.Close()

	peerSig, err := NewSignalingClient(ctx, relaySrv.URL, "test-token", roomID, roomSecret, peerID.PubKey, peerID.PrivKey)
	if err != nil {
		t.Fatal(err)
	}
	defer peerSig.Close()

	var hostSAS, peerSAS string
	hostDone := make(chan *PeerSession, 1)
	hostErr := make(chan error, 1)
	go func() {
		ps, err := ConnectPeer(ctx, hostSig, PeerConnectionOptions{
			Config:      DefaultConfig(),
			IsHost:      true,
			RoomID:      roomID,
			RoomSecret:  roomSecret,
			IdentityID:  hostID.HostID,
			PublicKey:   hostPub,
			PrivateKey:  hostPriv,
			DeviceName:  "DesktopHost",
			HTTPHandler: apiMux,
			VerifySAS: func(_ context.Context, _, _, sas string) bool {
				hostSAS = sas
				return true
			},
		})
		if err != nil {
			hostErr <- err
			return
		}
		hostDone <- ps
	}()

	peerSession, err := ConnectPeer(ctx, peerSig, PeerConnectionOptions{
		Config:          DefaultConfig(),
		IsHost:          false,
		RoomID:          roomID,
		RoomSecret:      roomSecret,
		IdentityID:      peerID.ID,
		PublicKey:       peerID.PubKey,
		PrivateKey:      peerID.PrivKey,
		DeviceName:      "MobilePeer",
		AuthToken:       sess.Token(),
		ExpectedPeerID:  hostID.HostID,
		ExpectedPeerPub: hostID.PublicKey,
		VerifySAS: func(_ context.Context, _, _, sas string) bool {
			peerSAS = sas
			return true
		},
	})
	if err != nil {
		t.Fatalf("peer ConnectPeer failed: %v", err)
	}
	defer peerSession.Close()

	var hostSession *PeerSession
	select {
	case err := <-hostErr:
		t.Fatalf("host ConnectPeer failed: %v", err)
	case hostSession = <-hostDone:
		defer hostSession.Close()
	}

	if hostSAS == "" || hostSAS != peerSAS {
		t.Fatalf("SAS mismatch: host=%q peer=%q", hostSAS, peerSAS)
	}

	hc := peerSession.HTTPClient()
	pingReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:43821/api/ping-check", nil)
	pingReq.Header.Set("Authorization", "Bearer "+sess.Token())
	pingResp, err := hc.Do(pingReq)
	if err != nil {
		t.Fatalf("remote ping failed: %v", err)
	}
	pingResp.Body.Close()
	if pingResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", pingResp.StatusCode)
	}

	putReq, _ := http.NewRequestWithContext(ctx, http.MethodPut, "http://127.0.0.1:43821/api/test-upload", bytes.NewReader(payload))
	putReq.Header.Set("Authorization", "Bearer "+sess.Token())
	putReq.ContentLength = int64(len(payload))
	putResp, err := hc.Do(putReq)
	if err != nil {
		t.Fatalf("remote upload failed: %v", err)
	}
	defer putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		bodyBytes, _ := io.ReadAll(putResp.Body)
		t.Fatalf("expected 200 on remote upload, got %d: %s", putResp.StatusCode, string(bodyBytes))
	}
	var upRes struct {
		Bytes  int64  `json:"bytes"`
		SHA256 string `json:"sha256"`
	}
	if err := json.NewDecoder(putResp.Body).Decode(&upRes); err != nil {
		t.Fatal(err)
	}
	if upRes.Bytes != int64(len(payload)) || upRes.SHA256 != expectedHex {
		t.Fatalf("integrity mismatch: got bytes=%d sha=%s, want bytes=%d sha=%s", upRes.Bytes, upRes.SHA256, len(payload), expectedHex)
	}
}

func TestWebRTCRejectsUntrustedOrIdentityMismatch(t *testing.T) {
	relay := NewRelayServer(RelayConfig{})
	relaySrv := httptest.NewServer(relay.Handler())
	defer relaySrv.Close()

	hostID, _ := devices.LoadOrCreateHostIdentity("")
	peerID, _ := NewEphemeralIdentity()
	hostPub := ed25519.PublicKey(hostID.PublicKeyBytes())
	privBytes, _ := hex.DecodeString(hostID.PrivateKey)
	hostPriv := ed25519.PrivateKey(privBytes)

	visMgr := devices.NewVisibilityManager(devices.VisibilityState{Mode: devices.VisibilityHidden, PreviousRestrictiveMode: devices.VisibilityHidden}, nil)
	devStore, _ := devices.NewStore("")
	sessMgr := session.NewManager(session.Config{})

	mgr := NewManager(ManagerDependencies{
		HostIdentity: hostID,
		Devices:      devStore,
		Visibility:   visMgr,
		Sessions:     sessMgr,
	})
	if err := mgr.Configure(Config{
		Enabled:      true,
		SignalingURL: relaySrv.URL,
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	roomSecret := "room-secret-hidden-test"
	roomID, err := mgr.StartHostRoom(ctx, roomSecret)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Stop()

	peerSig, err := NewSignalingClient(ctx, relaySrv.URL, "", roomID, roomSecret, peerID.PubKey, peerID.PrivKey)
	if err != nil {
		t.Fatal(err)
	}
	defer peerSig.Close()

	// Host is in VisibilityHidden -> must refuse connection and time out / close.
	shortCtx, shortCancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer shortCancel()
	if _, err := ConnectPeer(shortCtx, peerSig, PeerConnectionOptions{
		Config:          DefaultConfig(),
		IsHost:          false,
		RoomID:          roomID,
		RoomSecret:      roomSecret,
		IdentityID:      peerID.ID,
		PublicKey:       peerID.PubKey,
		PrivateKey:      peerID.PrivKey,
		ExpectedPeerID:  hostID.HostID,
		ExpectedPeerPub: hex.EncodeToString(hostPub),
	}); err == nil {
		t.Fatalf("expected peer connection failure when host visibility is hidden")
	}
	_ = hostPriv
}

func TestManagerTrustedDeviceAndSASPrompt(t *testing.T) {
	relay := NewRelayServer(RelayConfig{})
	relaySrv := httptest.NewServer(relay.Handler())
	defer relaySrv.Close()

	hostID, _ := devices.LoadOrCreateHostIdentity("")
	peerID, _ := NewEphemeralIdentity()
	devStore, _ := devices.NewStore("")
	visMgr := devices.NewVisibilityManager(devices.VisibilityState{Mode: devices.VisibilityEveryone, PreviousRestrictiveMode: devices.VisibilityTrustedOnly}, nil)
	sessMgr := session.NewManager(session.Config{})

	var sasCalled atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	mgr := NewManager(ManagerDependencies{
		HostIdentity: hostID,
		Devices:      devStore,
		Visibility:   visMgr,
		Sessions:     sessMgr,
		HTTPHandler:  mux,
		DeviceName:   "FlitnixHost",
		OnSASPrompt: func(pid, name, sas string) bool {
			sasCalled.Store(true)
			return pid == peerID.ID && len(sas) == 7
		},
	})
	_ = mgr.Configure(Config{Enabled: true, SignalingURL: relaySrv.URL})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	roomSecret := "manager-sas-room"
	roomID, err := mgr.StartHostRoom(ctx, roomSecret)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Stop()

	peerSig, err := NewSignalingClient(ctx, relaySrv.URL, "", roomID, roomSecret, peerID.PubKey, peerID.PrivKey)
	if err != nil {
		t.Fatal(err)
	}
	defer peerSig.Close()

	ps, err := ConnectPeer(ctx, peerSig, PeerConnectionOptions{
		Config:          DefaultConfig(),
		IsHost:          false,
		RoomID:          roomID,
		RoomSecret:      roomSecret,
		IdentityID:      peerID.ID,
		PublicKey:       peerID.PubKey,
		PrivateKey:      peerID.PrivKey,
		DeviceName:      "GuestDesktop",
		ExpectedPeerID:  hostID.HostID,
		ExpectedPeerPub: hostID.PublicKey,
	})
	if err != nil {
		t.Fatalf("expected managed connection to succeed via SAS prompt: %v", err)
	}
	defer ps.Close()

	if !sasCalled.Load() {
		t.Fatalf("expected OnSASPrompt to be invoked for unpaired peer")
	}

	resp, err := ps.HTTPClient().Get("http://127.0.0.1:43821/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK over managed tunnel, got %d", resp.StatusCode)
	}
	if st := mgr.Status(); st.ConnectedPeers != 1 || !st.Active {
		t.Fatalf("unexpected manager status: %+v", st)
	}
}

func TestSTUNTURNRelayIntegrationConfig(t *testing.T) {
	// Verify TURN server setup with pion/turn/v4 compiles and allocates cleanly on loopback.
	// Note: actual TURN relay allocation across NAT uses UDP sockets; here we verify server startup
	// and ICE server configuration assembly.
	udpConn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer udpConn.Close()

	authKey := turn.GenerateAuthKey("flitnix", "flitnix", "secret")
	srv, err := turn.NewServer(turn.ServerConfig{
		Realm: "flitnix",
		AuthHandler: func(username, realm string, _ net.Addr) ([]byte, bool) {
			if username == "flitnix" && realm == "flitnix" {
				return authKey, true
			}
			return nil, false
		},
		PacketConnConfigs: []turn.PacketConnConfig{
			{
				PacketConn: udpConn,
				RelayAddressGenerator: &turn.RelayAddressGeneratorStatic{
					RelayAddress: net.ParseIP("127.0.0.1"),
					Address:      "127.0.0.1",
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	cfg := Config{
		Enabled:        true,
		SignalingURL:   "wss://relay.example.com/ws",
		STUNURLs:       []string{"stun:" + udpConn.LocalAddr().String()},
		TURNURLs:       []string{"turn:" + udpConn.LocalAddr().String()},
		TURNUsername:   "flitnix",
		TURNCredential: "secret",
	}
	ice := BuildICEServers(cfg)
	if len(ice) != 2 || ice[1].CredentialType != webrtc.ICECredentialTypePassword {
		t.Fatalf("unexpected TURN ICE configuration: %+v", ice)
	}
}
