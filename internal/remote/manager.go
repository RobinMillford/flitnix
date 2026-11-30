package remote

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/itsyamin/flitnix/internal/devices"
	"github.com/itsyamin/flitnix/internal/session"
	"github.com/pion/webrtc/v4"
)

// StatusSnapshot is projected to the desktop UI and mobile diagnostic views.
type StatusSnapshot struct {
	Enabled         bool     `json:"enabled"`
	Active          bool     `json:"active"`
	SignalingURL    string   `json:"signalingUrl,omitempty"`
	RoomID          string   `json:"roomId,omitempty"`
	ConnectedPeers  int      `json:"connectedPeers"`
	STUNCount       int      `json:"stunCount"`
	TURNCount       int      `json:"turnCount"`
	LastError       string   `json:"lastError,omitempty"`
	MetadataWarning string   `json:"metadataWarning"`
	ActivePeerIDs   []string `json:"activePeerIds,omitempty"`
}

const MetadataDisclosureText = "Remote mode routes connection setup (signaling) and optional TURN relay traffic through your configured server. That server can observe connection metadata (IP addresses, timestamps, and room IDs), though it never stores files and transfer payloads remain end-to-end encrypted (DTLS + X25519/XSalsa20-Poly1305)."

// ManagerDependencies provides the host services needed to authorize and serve
// remote WebRTC peers safely.
type ManagerDependencies struct {
	HostIdentity *devices.HostIdentity
	Devices      *devices.Store
	Visibility   *devices.VisibilityManager
	Sessions     *session.Manager
	HTTPHandler  http.Handler
	DeviceName   string
	LocalHost    string
	OnSASPrompt  func(peerID, peerName, sasCode string) bool
	OnStatus     func(StatusSnapshot)
}

type managedPeer struct {
	senderID     string
	pc           *webrtc.PeerConnection
	dc           *webrtc.DataChannel
	lowWaterCh   chan struct{}
	sendMu       sync.Mutex
	dcMu         sync.Mutex
	e2e          *E2ESession
	tunnel       *TunnelMux
	localDTLSFP  string
	remoteDTLSFP string
	hsCh         chan HandshakeMsg
	closed       chan struct{}
	closeOne     sync.Once
	pendingICEMu sync.Mutex
	remoteSet    bool
	pendingICE   []webrtc.ICECandidateInit
}

// Manager runs an optional host-side WebRTC signaling listener only when
// Config.Enabled is true. When disabled, it holds zero network connections and
// spawns zero background goroutines.
type Manager struct {
	deps ManagerDependencies

	mu         sync.Mutex
	cfg        Config
	active     bool
	roomID     string
	roomSecret string
	lastError  string
	cancel     context.CancelFunc
	sig        *SignalingClient
	peers      map[string]*managedPeer
}

// NewManager constructs a remote Manager (inert until Start is called with Enabled=true).
func NewManager(deps ManagerDependencies) *Manager {
	return &Manager{
		deps:  deps,
		cfg:   DefaultConfig(),
		peers: make(map[string]*managedPeer),
	}
}

// Configure updates configuration. If disabled, tears down any active room cleanly.
func (m *Manager) Configure(cfg Config) error {
	norm, err := ValidateAndNormalize(cfg)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.cfg = norm
	m.mu.Unlock()
	if !norm.Enabled {
		m.Stop()
	}
	m.notifyStatus()
	return nil
}

// StartHostRoom starts listening on the configured signaling relay for incoming
// peer offers bound to roomSecret (typically derived from the active session token
// or host pairing secret). Does nothing if remote mode is disabled.
func (m *Manager) StartHostRoom(ctx context.Context, roomSecret string) (string, error) {
	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()

	if !cfg.Enabled {
		return "", ErrRemoteDisabled
	}
	if cfg.SignalingURL == "" {
		return "", ErrMissingSignaling
	}
	if m.deps.HostIdentity == nil {
		return "", errors.New("remote: host identity unavailable")
	}

	m.Stop()

	if roomSecret == "" {
		var raw [16]byte
		_, _ = rand.Read(raw[:])
		roomSecret = hex.EncodeToString(raw[:])
	}
	roomID := DeriveRoomID(roomSecret)

	runCtx, cancel := context.WithCancel(ctx)
	pub := ed25519.PublicKey(m.deps.HostIdentity.PublicKeyBytes())
	privHex := m.deps.HostIdentity.PrivateKey
	privBytes, err := hex.DecodeString(privHex)
	if err != nil || len(privBytes) != ed25519.PrivateKeySize {
		cancel()
		return "", devices.ErrInvalidKey
	}
	priv := ed25519.PrivateKey(privBytes)

	sig, err := NewSignalingClient(runCtx, cfg.SignalingURL, cfg.SignalingAuthToken, roomID, roomSecret, pub, priv)
	if err != nil {
		cancel()
		m.mu.Lock()
		m.lastError = err.Error()
		m.mu.Unlock()
		m.notifyStatus()
		return "", err
	}

	m.mu.Lock()
	m.active = true
	m.roomID = roomID
	m.roomSecret = roomSecret
	m.lastError = ""
	m.cancel = cancel
	m.sig = sig
	m.mu.Unlock()

	_ = sig.Send(SignalTypeJoin, map[string]string{
		"hostId": m.deps.HostIdentity.HostID,
		"role":   "host",
	})
	m.notifyStatus()

	go func() {
		err := sig.ReadLoop(runCtx, func(env SignalingEnvelope) {
			m.handleEnvelope(runCtx, sig, cfg, roomID, roomSecret, pub, priv, env)
		})
		if err != nil && runCtx.Err() == nil {
			m.mu.Lock()
			m.lastError = err.Error()
			m.active = false
			m.mu.Unlock()
			m.notifyStatus()
		}
	}()

	return roomID, nil
}

// Stop closes all active remote peer connections and disconnects signaling.
func (m *Manager) Stop() {
	m.mu.Lock()
	cancel := m.cancel
	sig := m.sig
	peers := m.peers
	m.cancel = nil
	m.sig = nil
	m.active = false
	m.roomID = ""
	m.roomSecret = ""
	m.peers = make(map[string]*managedPeer)
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if sig != nil {
		_ = sig.Send(SignalTypeBye, nil)
		_ = sig.Close()
	}
	for _, p := range peers {
		p.close()
	}
	m.notifyStatus()
}

// Status returns the current remote connectivity snapshot.
func (m *Manager) Status() StatusSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	peerIDs := make([]string, 0, len(m.peers))
	for id := range m.peers {
		peerIDs = append(peerIDs, id)
	}
	return StatusSnapshot{
		Enabled:         m.cfg.Enabled,
		Active:          m.active,
		SignalingURL:    m.cfg.SignalingURL,
		RoomID:          m.roomID,
		ConnectedPeers:  len(peerIDs),
		STUNCount:       len(m.cfg.STUNURLs),
		TURNCount:       len(m.cfg.TURNURLs),
		LastError:       m.lastError,
		MetadataWarning: MetadataDisclosureText,
		ActivePeerIDs:   peerIDs,
	}
}

func (m *Manager) notifyStatus() {
	if m.deps.OnStatus != nil {
		m.deps.OnStatus(m.Status())
	}
}

func (m *Manager) handleEnvelope(
	ctx context.Context,
	sig *SignalingClient,
	cfg Config,
	roomID, roomSecret string,
	hostPub ed25519.PublicKey,
	hostPriv ed25519.PrivateKey,
	env SignalingEnvelope,
) {
	switch env.Type {
	case SignalTypeOffer:
		var offer webrtc.SessionDescription
		if err := json.Unmarshal([]byte(env.Payload), &offer); err != nil {
			return
		}
		m.acceptOffer(ctx, sig, cfg, roomID, roomSecret, hostPub, hostPriv, env.SenderID, offer)

	case SignalTypeCandidate:
		var cand webrtc.ICECandidateInit
		if err := json.Unmarshal([]byte(env.Payload), &cand); err != nil {
			return
		}
		m.mu.Lock()
		p := m.peers[strings.ToLower(env.SenderID)]
		m.mu.Unlock()
		if p != nil {
			p.addICE(cand)
		}

	case SignalTypeBye:
		m.removePeer(strings.ToLower(env.SenderID))
	}
}

func (m *Manager) acceptOffer(
	ctx context.Context,
	sig *SignalingClient,
	cfg Config,
	roomID, roomSecret string,
	hostPub ed25519.PublicKey,
	hostPriv ed25519.PrivateKey,
	senderID string,
	offer webrtc.SessionDescription,
) {
	// Reject immediately if visibility is Hidden.
	if m.deps.Visibility != nil {
		vis := m.deps.Visibility.Evaluate()
		if vis.Mode == devices.VisibilityHidden {
			return
		}
	}

	key := strings.ToLower(senderID)
	m.removePeer(key)

	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{
		ICEServers: BuildICEServers(cfg),
	})
	if err != nil {
		return
	}

	mp := &managedPeer{
		senderID:     key,
		pc:           pc,
		lowWaterCh:   make(chan struct{}, 1),
		remoteDTLSFP: extractSDPFingerprint(offer.SDP),
		hsCh:         make(chan HandshakeMsg, 16),
		closed:       make(chan struct{}),
	}

	m.mu.Lock()
	if len(m.peers) >= 8 {
		m.mu.Unlock()
		_ = pc.Close()
		return
	}
	m.peers[key] = mp
	m.mu.Unlock()

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		_ = sig.Send(SignalTypeCandidate, c.ToJSON())
	})

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed {
			m.removePeer(key)
		}
	})

	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() != dataChannelLabel {
			_ = dc.Close()
			return
		}
		mp.dcMu.Lock()
		mp.dc = dc
		mp.dcMu.Unlock()

		dc.SetBufferedAmountLowThreshold(dcBufferedLowThreshold)
		dc.OnBufferedAmountLow(func() {
			select {
			case mp.lowWaterCh <- struct{}{}:
			default:
			}
		})
		dc.OnClose(func() {
			m.removePeer(key)
		})
		dc.OnMessage(func(msg webrtc.DataChannelMessage) {
			mp.dcMu.Lock()
			e2e := mp.e2e
			tunnel := mp.tunnel
			mp.dcMu.Unlock()
			if e2e == nil || tunnel == nil {
				var hs HandshakeMsg
				if err := json.Unmarshal(msg.Data, &hs); err == nil && hs.Step != "" {
					select {
					case mp.hsCh <- hs:
					case <-mp.closed:
					}
				}
				return
			}
			pt, err := e2e.Open(msg.Data)
			if err != nil {
				m.removePeer(key)
				return
			}
			tunnel.HandlePlaintextFrame(pt)
		})
		dc.OnOpen(func() {
			go m.runManagedHandshake(mp, dc, roomID, roomSecret, hostPub, hostPriv)
		})
	})

	if err := pc.SetRemoteDescription(offer); err != nil {
		m.removePeer(key)
		return
	}
	mp.flushICE()
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		m.removePeer(key)
		return
	}
	if err := pc.SetLocalDescription(answer); err != nil {
		m.removePeer(key)
		return
	}
	mp.localDTLSFP = extractSDPFingerprint(answer.SDP)
	_ = sig.Send(SignalTypeAnswer, answer)
}

func (m *Manager) runManagedHandshake(
	mp *managedPeer,
	dc *webrtc.DataChannel,
	roomID, roomSecret string,
	hostPub ed25519.PublicKey,
	hostPriv ed25519.PrivateKey,
) {
	ctx, cancel := context.WithTimeout(context.Background(), handshakeTimeout)
	defer cancel()

	readMsg := func() (HandshakeMsg, error) {
		select {
		case <-ctx.Done():
			return HandshakeMsg{}, ctx.Err()
		case <-mp.closed:
			return HandshakeMsg{}, ErrClosed
		case msg := <-mp.hsCh:
			if msg.Step == "reject" {
				return HandshakeMsg{}, ErrPeerRejected
			}
			return msg, nil
		}
	}
	sendMsg := func(msg HandshakeMsg) error {
		b, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		return dc.SendText(string(b))
	}
	fail := func(err error) {
		_ = sendMsg(HandshakeMsg{Step: "reject", Reason: err.Error()})
		m.removePeer(mp.senderID)
	}

	eph, err := devices.GenerateEphemeralKeyPair()
	if err != nil {
		fail(err)
		return
	}
	salt, err := devices.GenerateOpeningSalt()
	if err != nil {
		fail(err)
		return
	}
	commit, err := devices.ComputeCommitment(eph.PublicKey, salt)
	if err != nil {
		fail(err)
		return
	}
	nh, err := randomBytes32()
	if err != nil {
		fail(err)
		return
	}

	peerHello, err := readMsg()
	if err != nil || peerHello.Step != "hello" {
		fail(ErrHandshakeFailed)
		return
	}
	peerPub, peerIDBytes, err := VerifyEd25519KeyHex(peerHello.IdentityID, peerHello.PublicKeyHex)
	if err != nil {
		fail(err)
		return
	}
	peerCommit, err := hex.DecodeString(peerHello.CommitHex)
	if err != nil || len(peerCommit) != 32 {
		fail(ErrHandshakeFailed)
		return
	}
	hostID := devices.Fingerprint(hostPub)
	hostIDBytes, err := hex.DecodeString(hostID)
	if err != nil || len(hostIDBytes) != 32 {
		fail(ErrIdentityMismatch)
		return
	}

	if err := sendMsg(HandshakeMsg{
		Step:            "hello",
		IdentityID:      hostID,
		PublicKeyHex:    hex.EncodeToString(hostPub),
		DeviceName:      m.deps.DeviceName,
		CommitHex:       hex.EncodeToString(commit[:]),
		NonceNhHex:      hex.EncodeToString(nh),
		DTLSFingerprint: mp.localDTLSFP,
	}); err != nil {
		fail(err)
		return
	}

	peerReveal, err := readMsg()
	if err != nil || peerReveal.Step != "reveal" {
		fail(ErrHandshakeFailed)
		return
	}
	peerEphPub, err := hex.DecodeString(peerReveal.EphemeralPubHex)
	if err != nil || len(peerEphPub) != 32 {
		fail(ErrHandshakeFailed)
		return
	}
	peerSalt, err := hex.DecodeString(peerReveal.SaltHex)
	if err != nil || len(peerSalt) != 16 {
		fail(ErrHandshakeFailed)
		return
	}
	if !devices.VerifyCommitment(peerCommit, peerEphPub, peerSalt) {
		fail(devices.ErrInvalidCommitment)
		return
	}

	if err := sendMsg(HandshakeMsg{
		Step:            "reveal",
		EphemeralPubHex: hex.EncodeToString(eph.PublicKey),
		SaltHex:         hex.EncodeToString(salt),
	}); err != nil {
		fail(err)
		return
	}

	kShared, err := devices.ComputeSharedSecret(eph.PrivateKey, peerEphPub)
	if err != nil {
		fail(err)
		return
	}
	roomBind := ComputeRoomBinding(roomID, roomSecret, mp.localDTLSFP, mp.remoteDTLSFP)
	tHash, sasNum, sasDisp, err := DeriveTranscriptAndSAS(
		kShared, hostIDBytes, peerIDBytes, peerCommit, commit[:], peerEphPub, eph.PublicKey, nh, roomBind,
	)
	if err != nil {
		fail(err)
		return
	}

	peerProof, err := readMsg()
	if err != nil || peerProof.Step != "proof" {
		fail(ErrHandshakeFailed)
		return
	}
	ok, err := devices.VerifyClientProof(peerPub, tHash, peerProof.ProofSigHex)
	if err != nil || !ok {
		fail(devices.ErrInvalidSignature)
		return
	}

	// Browser clients send the session token in the proof step, after checking
	// the host identity pin. Go clients may still use the legacy hello field.
	authToken := peerHello.AuthToken
	if peerProof.AuthToken != "" {
		authToken = peerProof.AuthToken
	}

	// Enforce Trusted Devices, Visibility, Active Session, and SAS confirmation.
	if !m.authorizePeer(peerHello.IdentityID, peerHello.DeviceName, sasDisp, authToken) {
		fail(ErrPeerRejected)
		return
	}

	hostProofSig := hex.EncodeToString(ed25519.Sign(hostPriv, devices.BuildHostProofPayload(tHash)))
	if err := sendMsg(HandshakeMsg{
		Step:        "proof",
		ProofSigHex: hostProofSig,
	}); err != nil {
		fail(err)
		return
	}

	e2e, err := NewE2ESession(kShared, tHash, true, sasNum, sasDisp, peerHello.IdentityID, peerHello.PublicKeyHex)
	if err != nil {
		fail(err)
		return
	}
	tunnel := NewTunnelMux(mp, m.deps.HTTPHandler, m.deps.LocalHost, "webrtc:"+peerHello.IdentityID)

	mp.dcMu.Lock()
	mp.e2e = e2e
	mp.tunnel = tunnel
	mp.dcMu.Unlock()
	m.notifyStatus()
}

func (m *Manager) authorizePeer(peerID, peerName, sasCode, authToken string) bool {
	if m.deps.Visibility != nil {
		vis := m.deps.Visibility.Evaluate()
		if vis.Mode == devices.VisibilityHidden {
			return false
		}
	}

	// 1. Trusted device already paired (and not revoked) in devices.Store.
	if m.deps.Devices != nil {
		if dev, found := m.deps.Devices.Get(peerID); found {
			_ = m.deps.Devices.Touch(dev.ID)
			return true
		}
	}

	// 2. If Visibility is TrustedOnly, untrusted peers cannot bypass without a live QR/code session token.
	if m.deps.Visibility != nil && m.deps.Visibility.Evaluate().Mode == devices.VisibilityTrustedOnly {
		if authToken != "" && m.deps.Sessions != nil {
			if _, err := m.deps.Sessions.Validate(authToken); err == nil {
				return true
			}
		}
		return false
	}

	// 3. Valid active session Bearer token (e.g. phone scanned QR with session token + remote room).
	if authToken != "" && m.deps.Sessions != nil {
		if _, err := m.deps.Sessions.Validate(authToken); err == nil {
			return true
		}
	}

	// 4. Interactive SAS confirmation callback on desktop.
	if m.deps.OnSASPrompt != nil {
		return m.deps.OnSASPrompt(peerID, peerName, sasCode)
	}
	return false
}

func (m *Manager) removePeer(key string) {
	m.mu.Lock()
	p, ok := m.peers[key]
	if ok {
		delete(m.peers, key)
	}
	m.mu.Unlock()
	if ok && p != nil {
		p.close()
		m.notifyStatus()
	}
}

func (p *managedPeer) addICE(cand webrtc.ICECandidateInit) {
	p.pendingICEMu.Lock()
	if !p.remoteSet {
		p.pendingICE = append(p.pendingICE, cand)
		p.pendingICEMu.Unlock()
		return
	}
	p.pendingICEMu.Unlock()
	_ = p.pc.AddICECandidate(cand)
}

func (p *managedPeer) flushICE() {
	p.pendingICEMu.Lock()
	p.remoteSet = true
	pending := p.pendingICE
	p.pendingICE = nil
	p.pendingICEMu.Unlock()
	for _, c := range pending {
		_ = p.pc.AddICECandidate(c)
	}
}

func (p *managedPeer) SendEncrypted(ctx context.Context, plaintext []byte) error {
	p.dcMu.Lock()
	dc := p.dc
	e2e := p.e2e
	p.dcMu.Unlock()
	if dc == nil || e2e == nil {
		return ErrClosed
	}
	for dc.BufferedAmount() >= dcMaxBufferedAmount {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.closed:
			return ErrClosed
		case <-p.lowWaterCh:
		case <-time.After(15 * time.Millisecond):
		}
	}
	p.sendMu.Lock()
	defer p.sendMu.Unlock()
	select {
	case <-p.closed:
		return ErrClosed
	default:
	}
	return dc.Send(e2e.Seal(plaintext))
}

func (p *managedPeer) close() {
	p.closeOne.Do(func() {
		close(p.closed)
		p.dcMu.Lock()
		tunnel := p.tunnel
		dc := p.dc
		p.dcMu.Unlock()
		if tunnel != nil {
			tunnel.Close()
		}
		if dc != nil {
			_ = dc.Close()
		}
		_ = p.pc.Close()
	})
}

// Compile-time check that managedPeer satisfies frameSender.
var _ frameSender = (*managedPeer)(nil)
