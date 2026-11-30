package remote

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/itsyamin/flitnix/internal/devices"
	"github.com/pion/webrtc/v4"
)

const (
	dataChannelLabel       = "flitnix-transfer-v1"
	dcMaxBufferedAmount    = 512 * 1024
	dcBufferedLowThreshold = 128 * 1024
	handshakeTimeout       = 20 * time.Second
)

// HandshakeTimeout returns the deadline for a remote peer handshake. UI prompts
// that block the handshake must finish before it expires.
func HandshakeTimeout() time.Duration { return handshakeTimeout }

var sdpFingerprintRe = regexp.MustCompile(`(?i)a=fingerprint:\s*sha-256\s+([0-9a-f:]+)`)

func extractSDPFingerprint(sdp string) string {
	m := sdpFingerprintRe.FindStringSubmatch(sdp)
	if len(m) < 2 {
		return ""
	}
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(m[1]), ":", ""))
}

// PeerAuthDecision is returned by the host authorization callback after the
// cryptographic identity and SAS transcript are verified.
type PeerAuthDecision struct {
	Allowed       bool
	DeviceName    string
	TrustedDevice bool
	Reason        string
}

// PeerAuthPolicy evaluates whether an authenticated remote peer is permitted
// to establish an E2E tunnel to the host.
type PeerAuthPolicy func(ctx context.Context, peerID, peerPubHex, deviceName, sasCode, authToken string) PeerAuthDecision

// PeerConnectionOptions configures a WebRTC + E2E peer session (host or client).
type PeerConnectionOptions struct {
	Config          Config
	IsHost          bool
	RoomID          string
	RoomSecret      string
	IdentityID      string
	PublicKey       ed25519.PublicKey
	PrivateKey      ed25519.PrivateKey
	DeviceName      string
	AuthToken       string // optional session token sent by client to host
	ExpectedPeerID  string // optional pinned HostID/PeerID
	ExpectedPeerPub string // optional pinned Ed25519 hex public key
	HTTPHandler     http.Handler
	LocalHostHeader string
	AuthPolicy      PeerAuthPolicy
	VerifySAS       func(ctx context.Context, peerID, peerName, sasCode string) bool
	OnStateChange   func(state string)
}

// PeerSession wraps an active WebRTC PeerConnection, DataChannel, E2ESession,
// and HTTP TunnelMux.
type PeerSession struct {
	opts      PeerConnectionOptions
	pc        *webrtc.PeerConnection
	signaling *SignalingClient

	dcMu         sync.Mutex
	dc           *webrtc.DataChannel
	lowWaterCh   chan struct{}
	sendMu       sync.Mutex
	e2e          *E2ESession
	tunnel       *TunnelMux
	localDTLSFP  string
	remoteDTLSFP string

	hsCh     chan HandshakeMsg
	readyCh  chan error
	readyOne sync.Once
	closed   chan struct{}
	closeOne sync.Once

	pendingICEMu sync.Mutex
	remoteSet    bool
	pendingICE   []webrtc.ICECandidateInit
}

// ConnectPeer establishes a WebRTC DataChannel over SignalingClient, verifies
// DTLS + Ed25519 + X25519 + SAS, and starts the E2E encrypted TunnelMux.
func ConnectPeer(ctx context.Context, sig *SignalingClient, opts PeerConnectionOptions) (*PeerSession, error) {
	if sig == nil {
		return nil, errors.New("remote: signaling client required")
	}
	if len(opts.PublicKey) != ed25519.PublicKeySize || len(opts.PrivateKey) != ed25519.PrivateKeySize {
		return nil, devices.ErrInvalidKey
	}
	if opts.IdentityID == "" {
		opts.IdentityID = devices.Fingerprint(opts.PublicKey)
	}

	iceServers := BuildICEServers(opts.Config)
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{
		ICEServers: iceServers,
	})
	if err != nil {
		return nil, fmt.Errorf("remote: create peer connection: %w", err)
	}

	ps := &PeerSession{
		opts:       opts,
		pc:         pc,
		signaling:  sig,
		lowWaterCh: make(chan struct{}, 1),
		hsCh:       make(chan HandshakeMsg, 16),
		readyCh:    make(chan error, 1),
		closed:     make(chan struct{}),
	}

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		_ = sig.Send(SignalTypeCandidate, c.ToJSON())
	})

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if opts.OnStateChange != nil {
			opts.OnStateChange(state.String())
		}
		if state == webrtc.PeerConnectionStateFailed || state == webrtc.PeerConnectionStateClosed {
			ps.failReady(fmt.Errorf("remote: peer connection %s", state.String()))
			_ = ps.Close()
		}
	})

	if opts.IsHost {
		pc.OnDataChannel(func(dc *webrtc.DataChannel) {
			if dc.Label() != dataChannelLabel {
				_ = dc.Close()
				return
			}
			ps.attachDataChannel(dc)
		})
	} else {
		dc, err := pc.CreateDataChannel(dataChannelLabel, nil)
		if err != nil {
			_ = pc.Close()
			return nil, fmt.Errorf("remote: create data channel: %w", err)
		}
		ps.attachDataChannel(dc)
	}

	// Start signaling read loop.
	sigErrCh := make(chan error, 1)
	go func() {
		sigErrCh <- sig.ReadLoop(ctx, ps.handleSignalEnvelope)
	}()

	if !opts.IsHost {
		offer, err := pc.CreateOffer(nil)
		if err != nil {
			_ = ps.Close()
			return nil, err
		}
		if err := pc.SetLocalDescription(offer); err != nil {
			_ = ps.Close()
			return nil, err
		}
		ps.localDTLSFP = extractSDPFingerprint(offer.SDP)
		if err := sig.Send(SignalTypeOffer, offer); err != nil {
			_ = ps.Close()
			return nil, err
		}
	} else {
		// Host announces room presence.
		_ = sig.Send(SignalTypeJoin, map[string]string{
			"hostId": opts.IdentityID,
			"role":   "host",
		})
	}

	select {
	case <-ctx.Done():
		_ = ps.Close()
		return nil, ctx.Err()
	case err := <-ps.readyCh:
		if err != nil {
			_ = ps.Close()
			return nil, err
		}
		return ps, nil
	case err := <-sigErrCh:
		if err != nil {
			_ = ps.Close()
			return nil, err
		}
		return nil, ErrClosed
	}
}

func (ps *PeerSession) failReady(err error) {
	ps.readyOne.Do(func() {
		ps.readyCh <- err
	})
}

func (ps *PeerSession) succeedReady() {
	ps.readyOne.Do(func() {
		ps.readyCh <- nil
	})
}

func (ps *PeerSession) handleSignalEnvelope(env SignalingEnvelope) {
	switch env.Type {
	case SignalTypeOffer:
		if !ps.opts.IsHost {
			return
		}
		var offer webrtc.SessionDescription
		if err := json.Unmarshal([]byte(env.Payload), &offer); err != nil {
			return
		}
		ps.remoteDTLSFP = extractSDPFingerprint(offer.SDP)
		if err := ps.pc.SetRemoteDescription(offer); err != nil {
			ps.failReady(err)
			return
		}
		ps.flushPendingICE()
		answer, err := ps.pc.CreateAnswer(nil)
		if err != nil {
			ps.failReady(err)
			return
		}
		if err := ps.pc.SetLocalDescription(answer); err != nil {
			ps.failReady(err)
			return
		}
		ps.localDTLSFP = extractSDPFingerprint(answer.SDP)
		_ = ps.signaling.Send(SignalTypeAnswer, answer)

	case SignalTypeAnswer:
		if ps.opts.IsHost {
			return
		}
		var answer webrtc.SessionDescription
		if err := json.Unmarshal([]byte(env.Payload), &answer); err != nil {
			return
		}
		ps.remoteDTLSFP = extractSDPFingerprint(answer.SDP)
		if err := ps.pc.SetRemoteDescription(answer); err != nil {
			ps.failReady(err)
			return
		}
		ps.flushPendingICE()

	case SignalTypeCandidate:
		var cand webrtc.ICECandidateInit
		if err := json.Unmarshal([]byte(env.Payload), &cand); err != nil {
			return
		}
		ps.pendingICEMu.Lock()
		if !ps.remoteSet {
			ps.pendingICE = append(ps.pendingICE, cand)
			ps.pendingICEMu.Unlock()
			return
		}
		ps.pendingICEMu.Unlock()
		_ = ps.pc.AddICECandidate(cand)

	case SignalTypeBye:
		ps.failReady(ErrClosed)
		_ = ps.Close()
	}
}

func (ps *PeerSession) flushPendingICE() {
	ps.pendingICEMu.Lock()
	ps.remoteSet = true
	pending := ps.pendingICE
	ps.pendingICE = nil
	ps.pendingICEMu.Unlock()
	for _, c := range pending {
		_ = ps.pc.AddICECandidate(c)
	}
}

func (ps *PeerSession) attachDataChannel(dc *webrtc.DataChannel) {
	dc.SetBufferedAmountLowThreshold(dcBufferedLowThreshold)
	dc.OnBufferedAmountLow(func() {
		select {
		case ps.lowWaterCh <- struct{}{}:
		default:
		}
	})

	ps.dcMu.Lock()
	ps.dc = dc
	ps.dcMu.Unlock()

	dc.OnOpen(func() {
		go ps.runHandshake(dc)
	})

	dc.OnClose(func() {
		ps.failReady(ErrClosed)
		_ = ps.Close()
	})

	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		ps.dcMu.Lock()
		e2e := ps.e2e
		tunnel := ps.tunnel
		ps.dcMu.Unlock()

		if e2e == nil || tunnel == nil {
			var hs HandshakeMsg
			if err := json.Unmarshal(msg.Data, &hs); err == nil && hs.Step != "" {
				select {
				case ps.hsCh <- hs:
				case <-ps.closed:
				}
			}
			return
		}

		pt, err := e2e.Open(msg.Data)
		if err != nil {
			// Tampered, replayed, or invalid frame -> fail closed.
			_ = ps.Close()
			return
		}
		tunnel.HandlePlaintextFrame(pt)
	})
}

func (ps *PeerSession) readHandshakeMsg(ctx context.Context) (HandshakeMsg, error) {
	select {
	case <-ctx.Done():
		return HandshakeMsg{}, ctx.Err()
	case <-ps.closed:
		return HandshakeMsg{}, ErrClosed
	case msg := <-ps.hsCh:
		if msg.Step == "reject" {
			return HandshakeMsg{}, fmt.Errorf("%w: %s", ErrPeerRejected, msg.Reason)
		}
		return msg, nil
	}
}

func (ps *PeerSession) sendHandshakeMsg(dc *webrtc.DataChannel, msg HandshakeMsg) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return dc.SendText(string(raw))
}

func (ps *PeerSession) sendReject(dc *webrtc.DataChannel, reason string) {
	_ = ps.sendHandshakeMsg(dc, HandshakeMsg{
		Step:   "reject",
		Reason: reason,
	})
}

func (ps *PeerSession) runHandshake(dc *webrtc.DataChannel) {
	ctx, cancel := context.WithTimeout(context.Background(), handshakeTimeout)
	defer cancel()

	eph, err := devices.GenerateEphemeralKeyPair()
	if err != nil {
		ps.failReady(err)
		return
	}
	salt, err := devices.GenerateOpeningSalt()
	if err != nil {
		ps.failReady(err)
		return
	}
	commit, err := devices.ComputeCommitment(eph.PublicKey, salt)
	if err != nil {
		ps.failReady(err)
		return
	}

	if ps.opts.IsHost {
		err = ps.runHostHandshake(ctx, dc, eph, salt, commit)
	} else {
		err = ps.runClientHandshake(ctx, dc, eph, salt, commit)
	}
	if err != nil {
		ps.sendReject(dc, err.Error())
		ps.failReady(err)
		_ = ps.Close()
		return
	}
	ps.succeedReady()
}

func (ps *PeerSession) runHostHandshake(ctx context.Context, dc *webrtc.DataChannel, eph *devices.EphemeralKeyPair, salt []byte, commit [32]byte) error {
	nh, err := randomBytes32()
	if err != nil {
		return err
	}

	peerHello, err := ps.readHandshakeMsg(ctx)
	if err != nil || peerHello.Step != "hello" {
		return ErrHandshakeFailed
	}
	peerPub, peerIDBytes, err := VerifyEd25519KeyHex(peerHello.IdentityID, peerHello.PublicKeyHex)
	if err != nil {
		return err
	}
	if ps.opts.ExpectedPeerID != "" && !strings.EqualFold(peerHello.IdentityID, ps.opts.ExpectedPeerID) {
		return ErrIdentityMismatch
	}
	if ps.opts.ExpectedPeerPub != "" && !strings.EqualFold(peerHello.PublicKeyHex, ps.opts.ExpectedPeerPub) {
		return ErrIdentityMismatch
	}
	peerCommit, err := hex.DecodeString(peerHello.CommitHex)
	if err != nil || len(peerCommit) != 32 {
		return ErrHandshakeFailed
	}

	hostIDBytes, err := hex.DecodeString(ps.opts.IdentityID)
	if err != nil || len(hostIDBytes) != 32 {
		return ErrIdentityMismatch
	}

	if err := ps.sendHandshakeMsg(dc, HandshakeMsg{
		Step:            "hello",
		IdentityID:      ps.opts.IdentityID,
		PublicKeyHex:    hex.EncodeToString(ps.opts.PublicKey),
		DeviceName:      ps.opts.DeviceName,
		CommitHex:       hex.EncodeToString(commit[:]),
		NonceNhHex:      hex.EncodeToString(nh),
		DTLSFingerprint: ps.localDTLSFP,
	}); err != nil {
		return err
	}

	peerReveal, err := ps.readHandshakeMsg(ctx)
	if err != nil || peerReveal.Step != "reveal" {
		return ErrHandshakeFailed
	}
	peerEphPub, err := hex.DecodeString(peerReveal.EphemeralPubHex)
	if err != nil || len(peerEphPub) != 32 {
		return ErrHandshakeFailed
	}
	peerSalt, err := hex.DecodeString(peerReveal.SaltHex)
	if err != nil || len(peerSalt) != 16 {
		return ErrHandshakeFailed
	}
	if !devices.VerifyCommitment(peerCommit, peerEphPub, peerSalt) {
		return devices.ErrInvalidCommitment
	}

	if err := ps.sendHandshakeMsg(dc, HandshakeMsg{
		Step:            "reveal",
		EphemeralPubHex: hex.EncodeToString(eph.PublicKey),
		SaltHex:         hex.EncodeToString(salt),
	}); err != nil {
		return err
	}

	kShared, err := devices.ComputeSharedSecret(eph.PrivateKey, peerEphPub)
	if err != nil {
		return err
	}
	roomBind := ComputeRoomBinding(ps.opts.RoomID, ps.opts.RoomSecret, ps.localDTLSFP, ps.remoteDTLSFP)
	tHash, sasNum, sasDisp, err := DeriveTranscriptAndSAS(
		kShared, hostIDBytes, peerIDBytes, peerCommit, commit[:], peerEphPub, eph.PublicKey, nh, roomBind,
	)
	if err != nil {
		return err
	}

	peerProof, err := ps.readHandshakeMsg(ctx)
	if err != nil || peerProof.Step != "proof" {
		return ErrHandshakeFailed
	}
	ok, err := devices.VerifyClientProof(peerPub, tHash, peerProof.ProofSigHex)
	if err != nil || !ok {
		return devices.ErrInvalidSignature
	}

	// Enforce Trusted Devices / Visibility / Session / SAS policy BEFORE sending host proof or opening tunnel.
	peerLabel := peerHello.DeviceName
	if ps.opts.AuthPolicy != nil {
		dec := ps.opts.AuthPolicy(ctx, peerHello.IdentityID, peerHello.PublicKeyHex, peerLabel, sasDisp, peerHello.AuthToken)
		if !dec.Allowed {
			return fmt.Errorf("%w: %s", ErrPeerRejected, dec.Reason)
		}
		if dec.DeviceName != "" {
			peerLabel = dec.DeviceName
		}
	}
	if ps.opts.VerifySAS != nil {
		if !ps.opts.VerifySAS(ctx, peerHello.IdentityID, peerLabel, sasDisp) {
			return fmt.Errorf("%w: SAS verification declined", ErrPeerRejected)
		}
	}

	hostProofSig := hex.EncodeToString(ed25519.Sign(ps.opts.PrivateKey, devices.BuildHostProofPayload(tHash)))
	if err := ps.sendHandshakeMsg(dc, HandshakeMsg{
		Step:        "proof",
		ProofSigHex: hostProofSig,
	}); err != nil {
		return err
	}

	e2e, err := NewE2ESession(kShared, tHash, true, sasNum, sasDisp, peerHello.IdentityID, peerHello.PublicKeyHex)
	if err != nil {
		return err
	}
	tunnel := NewTunnelMux(ps, ps.opts.HTTPHandler, ps.opts.LocalHostHeader, "webrtc:"+peerHello.IdentityID)

	ps.dcMu.Lock()
	ps.e2e = e2e
	ps.tunnel = tunnel
	ps.dcMu.Unlock()
	return nil
}

func (ps *PeerSession) runClientHandshake(ctx context.Context, dc *webrtc.DataChannel, eph *devices.EphemeralKeyPair, salt []byte, commit [32]byte) error {
	peerIDBytes, err := hex.DecodeString(ps.opts.IdentityID)
	if err != nil || len(peerIDBytes) != 32 {
		return ErrIdentityMismatch
	}

	if err := ps.sendHandshakeMsg(dc, HandshakeMsg{
		Step:            "hello",
		IdentityID:      ps.opts.IdentityID,
		PublicKeyHex:    hex.EncodeToString(ps.opts.PublicKey),
		DeviceName:      ps.opts.DeviceName,
		CommitHex:       hex.EncodeToString(commit[:]),
		DTLSFingerprint: ps.localDTLSFP,
		AuthToken:       ps.opts.AuthToken,
	}); err != nil {
		return err
	}

	hostHello, err := ps.readHandshakeMsg(ctx)
	if err != nil || hostHello.Step != "hello" {
		return ErrHandshakeFailed
	}
	hostPub, hostIDBytes, err := VerifyEd25519KeyHex(hostHello.IdentityID, hostHello.PublicKeyHex)
	if err != nil {
		return err
	}
	if ps.opts.ExpectedPeerID != "" && !strings.EqualFold(hostHello.IdentityID, ps.opts.ExpectedPeerID) {
		return ErrIdentityMismatch
	}
	if ps.opts.ExpectedPeerPub != "" && !strings.EqualFold(hostHello.PublicKeyHex, ps.opts.ExpectedPeerPub) {
		return ErrIdentityMismatch
	}
	hostCommit, err := hex.DecodeString(hostHello.CommitHex)
	if err != nil || len(hostCommit) != 32 {
		return ErrHandshakeFailed
	}
	nh, err := hex.DecodeString(hostHello.NonceNhHex)
	if err != nil || len(nh) != 32 {
		return ErrHandshakeFailed
	}

	if err := ps.sendHandshakeMsg(dc, HandshakeMsg{
		Step:            "reveal",
		EphemeralPubHex: hex.EncodeToString(eph.PublicKey),
		SaltHex:         hex.EncodeToString(salt),
	}); err != nil {
		return err
	}

	hostReveal, err := ps.readHandshakeMsg(ctx)
	if err != nil || hostReveal.Step != "reveal" {
		return ErrHandshakeFailed
	}
	hostEphPub, err := hex.DecodeString(hostReveal.EphemeralPubHex)
	if err != nil || len(hostEphPub) != 32 {
		return ErrHandshakeFailed
	}
	hostSalt, err := hex.DecodeString(hostReveal.SaltHex)
	if err != nil || len(hostSalt) != 16 {
		return ErrHandshakeFailed
	}
	if !devices.VerifyCommitment(hostCommit, hostEphPub, hostSalt) {
		return devices.ErrInvalidCommitment
	}

	kShared, err := devices.ComputeSharedSecret(eph.PrivateKey, hostEphPub)
	if err != nil {
		return err
	}
	roomBind := ComputeRoomBinding(ps.opts.RoomID, ps.opts.RoomSecret, ps.remoteDTLSFP, ps.localDTLSFP)
	tHash, sasNum, sasDisp, err := DeriveTranscriptAndSAS(
		kShared, hostIDBytes, peerIDBytes, commit[:], hostCommit, eph.PublicKey, hostEphPub, nh, roomBind,
	)
	if err != nil {
		return err
	}

	clientProofSig := devices.SignClientProof(ps.opts.PrivateKey, tHash)
	if err := ps.sendHandshakeMsg(dc, HandshakeMsg{
		Step:        "proof",
		ProofSigHex: clientProofSig,
	}); err != nil {
		return err
	}

	hostProof, err := ps.readHandshakeMsg(ctx)
	if err != nil || hostProof.Step != "proof" {
		return ErrHandshakeFailed
	}
	sigBytes, err := hex.DecodeString(hostProof.ProofSigHex)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return devices.ErrInvalidSignature
	}
	if !ed25519.Verify(hostPub, devices.BuildHostProofPayload(tHash), sigBytes) {
		return devices.ErrInvalidSignature
	}

	if ps.opts.VerifySAS != nil {
		if !ps.opts.VerifySAS(ctx, hostHello.IdentityID, hostHello.DeviceName, sasDisp) {
			return fmt.Errorf("%w: SAS verification declined", ErrPeerRejected)
		}
	}

	e2e, err := NewE2ESession(kShared, tHash, false, sasNum, sasDisp, hostHello.IdentityID, hostHello.PublicKeyHex)
	if err != nil {
		return err
	}
	tunnel := NewTunnelMux(ps, ps.opts.HTTPHandler, ps.opts.LocalHostHeader, "webrtc:"+hostHello.IdentityID)

	ps.dcMu.Lock()
	ps.e2e = e2e
	ps.tunnel = tunnel
	ps.dcMu.Unlock()
	return nil
}

// SendEncrypted seals and sends plaintext over the WebRTC DataChannel with
// buffered-amount backpressure to prevent unbounded memory growth.
func (ps *PeerSession) SendEncrypted(ctx context.Context, plaintext []byte) error {
	ps.dcMu.Lock()
	dc := ps.dc
	e2e := ps.e2e
	ps.dcMu.Unlock()

	if dc == nil || e2e == nil {
		return ErrClosed
	}

	for dc.BufferedAmount() >= dcMaxBufferedAmount {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ps.closed:
			return ErrClosed
		case <-ps.lowWaterCh:
		case <-time.After(15 * time.Millisecond):
		}
	}

	ps.sendMu.Lock()
	defer ps.sendMu.Unlock()
	select {
	case <-ps.closed:
		return ErrClosed
	default:
	}
	sealed := e2e.Seal(plaintext)
	return dc.Send(sealed)
}

// HTTPClient returns an *http.Client backed by this E2E WebRTC tunnel.
func (ps *PeerSession) HTTPClient() *http.Client {
	ps.dcMu.Lock()
	tunnel := ps.tunnel
	ps.dcMu.Unlock()
	return &http.Client{
		Transport: tunnel,
		Timeout:   0,
	}
}

// SASCode returns the verified 6-digit SAS code ("XXX-YYY") for this session.
func (ps *PeerSession) SASCode() string {
	ps.dcMu.Lock()
	defer ps.dcMu.Unlock()
	if ps.e2e == nil {
		return ""
	}
	return ps.e2e.SASCode
}

// RemoteID returns the verified Ed25519 fingerprint ID of the remote peer.
func (ps *PeerSession) RemoteID() string {
	ps.dcMu.Lock()
	defer ps.dcMu.Unlock()
	if ps.e2e == nil {
		return ""
	}
	return ps.e2e.RemoteID
}

// Close terminates the WebRTC PeerConnection, DataChannel, and TunnelMux.
func (ps *PeerSession) Close() error {
	ps.closeOne.Do(func() {
		close(ps.closed)
		ps.dcMu.Lock()
		tunnel := ps.tunnel
		dc := ps.dc
		ps.dcMu.Unlock()
		if tunnel != nil {
			tunnel.Close()
		}
		if dc != nil {
			_ = dc.Close()
		}
		if ps.signaling != nil {
			_ = ps.signaling.Send(SignalTypeBye, nil)
			_ = ps.signaling.Close()
		}
		_ = ps.pc.Close()
	})
	return nil
}
