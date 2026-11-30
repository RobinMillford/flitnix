package remote

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/itsyamin/flitnix/internal/devices"
	"golang.org/x/crypto/nacl/secretbox"
)

const (
	e2eKeyExpandTag = "flitnix-remote-e2e-v1\x00"
	roleHostPrefix  = "HOST"
	rolePeerPrefix  = "PEER"
)

// E2ESession encrypts and authenticates DataChannel application frames using
// XSalsa20-Poly1305 (NaCl secretbox) keyed from the verified X25519 + SAS
// transcript on top of WebRTC DTLS.
type E2ESession struct {
	key            [32]byte
	sendRolePrefix [4]byte
	recvRolePrefix [4]byte

	sendSeq atomic.Uint64

	recvMu     sync.Mutex
	maxRecvSeq uint64
	hasRecv    bool

	SASCode        string
	SASNumeric     int
	TranscriptHash [32]byte
	RemoteID       string
	RemotePubHex   string
}

// NewE2ESession constructs an authenticated E2E cipher session from the shared
// secret, transcript hash, and local role ("host" or "peer").
func NewE2ESession(kShared []byte, transcriptHash [32]byte, isHost bool, sasNum int, sasCode, remoteID, remotePubHex string) (*E2ESession, error) {
	if len(kShared) != 32 {
		return nil, errors.New("remote: shared secret must be 32 bytes")
	}
	mac := hmac.New(sha256.New, kShared)
	mac.Write([]byte(e2eKeyExpandTag))
	mac.Write(transcriptHash[:])
	derived := mac.Sum(nil)

	var key [32]byte
	copy(key[:], derived[:32])

	var sendPfx, recvPfx [4]byte
	if isHost {
		copy(sendPfx[:], roleHostPrefix)
		copy(recvPfx[:], rolePeerPrefix)
	} else {
		copy(sendPfx[:], rolePeerPrefix)
		copy(recvPfx[:], roleHostPrefix)
	}

	return &E2ESession{
		key:            key,
		sendRolePrefix: sendPfx,
		recvRolePrefix: recvPfx,
		SASCode:        sasCode,
		SASNumeric:     sasNum,
		TranscriptHash: transcriptHash,
		RemoteID:       remoteID,
		RemotePubHex:   remotePubHex,
	}, nil
}

// Seal encrypts plaintext with a strictly monotonic directional 24-byte nonce:
// [8B seq uint64][encrypted box] where nonce = [4B role][8B seq][12B zero].
func (s *E2ESession) Seal(plaintext []byte) []byte {
	seq := s.sendSeq.Add(1)
	var nonce [24]byte
	copy(nonce[0:4], s.sendRolePrefix[:])
	binary.BigEndian.PutUint64(nonce[4:12], seq)

	out := make([]byte, 8, 8+len(plaintext)+secretbox.Overhead)
	binary.BigEndian.PutUint64(out[:8], seq)
	return secretbox.Seal(out, plaintext, &nonce, &s.key)
}

// Open decrypts and authenticates a sealed frame while rejecting replays or
// out-of-order sequence numbers.
func (s *E2ESession) Open(sealed []byte) ([]byte, error) {
	if len(sealed) < 8+secretbox.Overhead {
		return nil, errors.New("remote: sealed frame truncated")
	}
	seq := binary.BigEndian.Uint64(sealed[:8])
	if seq == 0 {
		return nil, errors.New("remote: invalid zero sequence number")
	}

	s.recvMu.Lock()
	defer s.recvMu.Unlock()

	if s.hasRecv && seq <= s.maxRecvSeq {
		return nil, fmt.Errorf("remote: replay or out-of-order frame seq=%d <= %d", seq, s.maxRecvSeq)
	}

	var nonce [24]byte
	copy(nonce[0:4], s.recvRolePrefix[:])
	binary.BigEndian.PutUint64(nonce[4:12], seq)

	pt, ok := secretbox.Open(nil, sealed[8:], &nonce, &s.key)
	if !ok {
		return nil, errors.New("remote: frame authentication failed")
	}

	s.hasRecv = true
	s.maxRecvSeq = seq
	return pt, nil
}

// HandshakeMsg is exchanged in plaintext (over DTLS) before E2E framing begins.
type HandshakeMsg struct {
	Step            string `json:"step"`                      // "hello", "reveal", "proof", "ack", "reject"
	IdentityID      string `json:"identityId,omitempty"`      // hex SHA-256 of Ed25519 pubkey
	PublicKeyHex    string `json:"publicKeyHex,omitempty"`    // hex 32B Ed25519 pubkey
	DeviceName      string `json:"deviceName,omitempty"`      // friendly peer label
	CommitHex       string `json:"commitHex,omitempty"`       // hex 32B SHA-256(E || salt)
	NonceNhHex      string `json:"nonceNhHex,omitempty"`      // hex 32B host nonce
	DTLSFingerprint string `json:"dtlsFingerprint,omitempty"` // bound DTLS certificate digest
	RoomBindingHex  string `json:"roomBindingHex,omitempty"`  // hex 32B SHA-256(roomSecret || dtls)
	AuthToken       string `json:"authToken,omitempty"`       // optional personal session Bearer token
	EphemeralPubHex string `json:"ephemeralPubHex,omitempty"` // hex 32B X25519 pubkey
	SaltHex         string `json:"saltHex,omitempty"`         // hex 16B commitment salt
	ProofSigHex     string `json:"proofSigHex,omitempty"`     // hex 64B Ed25519 transcript proof
	Reason          string `json:"reason,omitempty"`
}

// EphemeralIdentity creates an Ed25519 identity for one-off CLI/test peers.
type EphemeralIdentity struct {
	ID      string
	PubHex  string
	PubKey  ed25519.PublicKey
	PrivKey ed25519.PrivateKey
}

// NewEphemeralIdentity generates an Ed25519 keypair + SHA-256 ID.
func NewEphemeralIdentity() (*EphemeralIdentity, error) {
	pub, priv, err := devices.GenerateKeyPair()
	if err != nil {
		return nil, err
	}
	return &EphemeralIdentity{
		ID:      devices.Fingerprint(pub),
		PubHex:  hex.EncodeToString(pub),
		PubKey:  pub,
		PrivKey: priv,
	}, nil
}

func randomBytes32() ([]byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return b, nil
}

// ComputeRoomBinding binds the room ID and optional room secret / DTLS
// fingerprints into a 32-byte transcript field.
func ComputeRoomBinding(roomID, roomSecret, hostDTLS, peerDTLS string) []byte {
	a, b := strings.ToLower(strings.TrimSpace(hostDTLS)), strings.ToLower(strings.TrimSpace(peerDTLS))
	h := sha256.New()
	h.Write([]byte("flitnix-remote-bind-v1\x00"))
	h.Write([]byte(roomID))
	h.Write([]byte{0})
	h.Write([]byte(roomSecret))
	h.Write([]byte{0})
	h.Write([]byte(a))
	h.Write([]byte{0})
	h.Write([]byte(b))
	return h.Sum(nil)
}

// VerifyEd25519KeyHex decodes and validates a 32-byte hex Ed25519 key and checks ID fingerprint.
func VerifyEd25519KeyHex(idHex, pubHex string) (ed25519.PublicKey, []byte, error) {
	pubBytes, err := hex.DecodeString(strings.TrimSpace(pubHex))
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		return nil, nil, devices.ErrInvalidKey
	}
	pub := ed25519.PublicKey(pubBytes)
	expectedID := devices.Fingerprint(pub)
	if idHex != "" && !strings.EqualFold(expectedID, strings.TrimSpace(idHex)) {
		return nil, nil, ErrIdentityMismatch
	}
	idBytes, err := hex.DecodeString(expectedID)
	if err != nil || len(idBytes) != 32 {
		return nil, nil, ErrIdentityMismatch
	}
	return pub, idBytes, nil
}

// DeriveTranscriptAndSAS computes the 271-byte Flitnix SAS transcript, hash,
// and 6-digit SAS code using internal/devices/sas.go primitives.
func DeriveTranscriptAndSAS(
	kShared, hostIDBytes, peerIDBytes, commitC, commitH, ec, eh, nh, sessionBind []byte,
) ([32]byte, int, string, error) {
	transcript, err := devices.BuildTranscript(devices.TranscriptParams{
		HostID:     hostIDBytes,
		ClientID:   peerIDBytes,
		CommitC:    commitC,
		CommitH:    commitH,
		Ec:         ec,
		Eh:         eh,
		Nh:         nh,
		SessionKey: sessionBind,
	})
	if err != nil {
		return [32]byte{}, 0, "", err
	}
	tHash, err := devices.ComputeTranscriptHash(transcript)
	if err != nil {
		return [32]byte{}, 0, "", err
	}
	sasNum, sasDisp, err := devices.DeriveSASFromTranscript(nh, kShared, tHash)
	if err != nil {
		return [32]byte{}, 0, "", err
	}
	return tHash, sasNum, sasDisp, nil
}
