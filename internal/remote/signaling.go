package remote

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/itsyamin/flitnix/internal/devices"
)

const (
	SignalTypeJoin      = "join"
	SignalTypeOffer     = "offer"
	SignalTypeAnswer    = "answer"
	SignalTypeCandidate = "candidate"
	SignalTypeBye       = "bye"

	maxSignalingSkew      = 90 * time.Second
	maxSignalingEnvelope  = 64 * 1024
	signalingPingInterval = 25 * time.Second
)

var validRoomIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,128}$`)

// IsValidRoomID validates that a signaling room ID uses safe URL-safe characters.
func IsValidRoomID(roomID string) bool {
	return validRoomIDPattern.MatchString(roomID)
}

// DeriveRoomID derives an unlinkable signaling room ID from a room secret so
// raw session tokens or invite secrets are never revealed to relay servers.
func DeriveRoomID(roomSecret string) string {
	sum := sha256.Sum256([]byte("flitnix-signal-room-v1\x00" + roomSecret))
	return hex.EncodeToString(sum[:16])
}

// SignalingEnvelope is an Ed25519-signed signaling message routed between peers.
type SignalingEnvelope struct {
	RoomID       string `json:"roomId"`
	SenderID     string `json:"senderId"`
	SenderPubKey string `json:"senderPubKey"`
	Timestamp    int64  `json:"timestamp"`
	Nonce        string `json:"nonce"`
	Type         string `json:"type"`
	Payload      string `json:"payload"`
	RoomHMAC     string `json:"roomHmac,omitempty"` // optional HMAC-SHA256(roomSecret, canonical)
	Signature    string `json:"signature"`
}

func canonicalSignalingBytes(env SignalingEnvelope) []byte {
	pHash := sha256.Sum256([]byte(env.Payload))
	return []byte(fmt.Sprintf(
		"flitnix-signal-v1:%s:%s:%s:%s:%d:%s:%s",
		env.RoomID,
		env.Type,
		strings.ToLower(env.SenderID),
		strings.ToLower(env.SenderPubKey),
		env.Timestamp,
		strings.ToLower(env.Nonce),
		hex.EncodeToString(pHash[:]),
	))
}

// SignEnvelope signs a SignalingEnvelope with the sender's Ed25519 private key
// and optionally attaches a room-secret HMAC to prevent unauthorized room joins.
func SignEnvelope(priv ed25519.PrivateKey, pub ed25519.PublicKey, roomSecret string, env *SignalingEnvelope) error {
	if len(priv) != ed25519.PrivateKeySize || len(pub) != ed25519.PublicKeySize {
		return devices.ErrInvalidKey
	}
	if !IsValidRoomID(env.RoomID) {
		return errors.New("remote: invalid roomId")
	}
	if env.Timestamp == 0 {
		env.Timestamp = time.Now().UTC().Unix()
	}
	if env.Nonce == "" {
		var raw [16]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return err
		}
		env.Nonce = hex.EncodeToString(raw[:])
	}
	env.SenderPubKey = hex.EncodeToString(pub)
	env.SenderID = devices.Fingerprint(pub)
	canon := canonicalSignalingBytes(*env)
	env.Signature = hex.EncodeToString(ed25519.Sign(priv, canon))
	if roomSecret != "" {
		mac := hmac.New(sha256.New, []byte(roomSecret))
		mac.Write(canon)
		env.RoomHMAC = hex.EncodeToString(mac.Sum(nil))
	}
	return nil
}

// ReplayCache tracks recently seen signaling nonces to reject replay attacks.
type ReplayCache struct {
	mu      sync.Mutex
	entries map[string]time.Time
}

func NewReplayCache() *ReplayCache {
	return &ReplayCache{
		entries: make(map[string]time.Time),
	}
}

func (c *ReplayCache) CheckAndAdd(key string, now time.Time, ttl time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= 2048 {
		for k, exp := range c.entries {
			if now.After(exp) {
				delete(c.entries, k)
			}
		}
		// A flood of valid, unexpired nonces must not grow the cache without
		// bound. Evict the earliest-expiring entries until back under the cap.
		for len(c.entries) >= 2048 {
			var oldestKey string
			var oldestExp time.Time
			for k, exp := range c.entries {
				if oldestKey == "" || exp.Before(oldestExp) {
					oldestKey, oldestExp = k, exp
				}
			}
			if oldestKey == "" {
				break
			}
			delete(c.entries, oldestKey)
		}
	}
	if exp, exists := c.entries[key]; exists && now.Before(exp) {
		return false
	}
	c.entries[key] = now.Add(ttl)
	return true
}

// VerifyEnvelope checks Ed25519 signature, sender ID binding, timestamp skew,
// replay nonce, and optional room-secret HMAC.
func VerifyEnvelope(env SignalingEnvelope, expectedRoomID, roomSecret string, replay *ReplayCache) error {
	if expectedRoomID != "" && env.RoomID != expectedRoomID {
		return errors.New("remote: signaling room mismatch")
	}
	if !IsValidRoomID(env.RoomID) {
		return errors.New("remote: invalid signaling roomId")
	}
	switch env.Type {
	case SignalTypeJoin, SignalTypeOffer, SignalTypeAnswer, SignalTypeCandidate, SignalTypeBye:
	default:
		return fmt.Errorf("remote: unknown signaling message type %q", env.Type)
	}
	pub, _, err := VerifyEd25519KeyHex(env.SenderID, env.SenderPubKey)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	ts := time.Unix(env.Timestamp, 0).UTC()
	skew := now.Sub(ts)
	if skew < 0 {
		skew = -skew
	}
	if skew > maxSignalingSkew {
		return devices.ErrChallengeExpired
	}
	if len(env.Nonce) < 16 {
		return errors.New("remote: signaling nonce too short")
	}
	sigBytes, err := hex.DecodeString(strings.TrimSpace(env.Signature))
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return devices.ErrInvalidSignature
	}
	canon := canonicalSignalingBytes(env)
	if !ed25519.Verify(pub, canon, sigBytes) {
		return devices.ErrInvalidSignature
	}
	if roomSecret != "" {
		macBytes, err := hex.DecodeString(strings.TrimSpace(env.RoomHMAC))
		if err != nil {
			return errors.New("remote: missing or invalid room authorization HMAC")
		}
		mac := hmac.New(sha256.New, []byte(roomSecret))
		mac.Write(canon)
		if !hmac.Equal(macBytes, mac.Sum(nil)) {
			return errors.New("remote: room authorization HMAC mismatch")
		}
	}
	if replay != nil {
		replayKey := strings.ToLower(env.SenderID) + ":" + strings.ToLower(env.Nonce)
		if !replay.CheckAndAdd(replayKey, now, maxSignalingSkew*2) {
			return devices.ErrReplayDetected
		}
	}
	return nil
}

// SignalingClient manages an authenticated WebSocket connection to a signaling relay.
type SignalingClient struct {
	wsURL      string
	authToken  string
	roomID     string
	roomSecret string
	pub        ed25519.PublicKey
	priv       ed25519.PrivateKey
	selfID     string

	connMu sync.Mutex
	conn   *websocket.Conn
	writeM sync.Mutex

	replay *ReplayCache
	closed chan struct{}
	once   sync.Once
}

// NewSignalingClient dials a configured WebSocket signaling URL for roomID.
func NewSignalingClient(ctx context.Context, signalingURL, authToken, roomID, roomSecret string, pub ed25519.PublicKey, priv ed25519.PrivateKey) (*SignalingClient, error) {
	if !IsValidRoomID(roomID) {
		return nil, errors.New("remote: invalid signaling room ID")
	}
	wsURL, err := WebSocketSignalingURL(signalingURL, roomID)
	if err != nil {
		return nil, err
	}
	hdr := http.Header{}
	if authToken != "" {
		hdr.Set("Authorization", "Bearer "+authToken)
	}
	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
	}
	conn, resp, err := dialer.DialContext(ctx, wsURL, hdr)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("remote: signaling dial failed: %w", err)
	}
	conn.SetReadLimit(maxSignalingEnvelope)

	return &SignalingClient{
		wsURL:      wsURL,
		authToken:  authToken,
		roomID:     roomID,
		roomSecret: roomSecret,
		pub:        pub,
		priv:       priv,
		selfID:     devices.Fingerprint(pub),
		conn:       conn,
		replay:     NewReplayCache(),
		closed:     make(chan struct{}),
	}, nil
}

// Send signs and transmits a signaling envelope.
func (c *SignalingClient) Send(msgType string, payloadObj any) error {
	var payloadStr string
	if payloadObj != nil {
		switch v := payloadObj.(type) {
		case string:
			payloadStr = v
		default:
			raw, err := json.Marshal(v)
			if err != nil {
				return err
			}
			payloadStr = string(raw)
		}
	}
	env := SignalingEnvelope{
		RoomID:  c.roomID,
		Type:    msgType,
		Payload: payloadStr,
	}
	if err := SignEnvelope(c.priv, c.pub, c.roomSecret, &env); err != nil {
		return err
	}

	c.writeM.Lock()
	defer c.writeM.Unlock()

	select {
	case <-c.closed:
		return ErrClosed
	default:
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return c.conn.WriteJSON(env)
}

// ReadLoop continuously reads, verifies, and dispatches incoming signaling envelopes.
func (c *SignalingClient) ReadLoop(ctx context.Context, onMessage func(SignalingEnvelope)) error {
	pingTicker := time.NewTicker(signalingPingInterval)
	defer pingTicker.Stop()

	donePing := make(chan struct{})
	go func() {
		defer close(donePing)
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.closed:
				return
			case <-pingTicker.C:
				c.writeM.Lock()
				_ = c.conn.WriteControl(websocket.PingMessage, []byte("ping"), time.Now().Add(5*time.Second))
				c.writeM.Unlock()
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.closed:
			return ErrClosed
		default:
		}
		var env SignalingEnvelope
		if err := c.conn.ReadJSON(&env); err != nil {
			return err
		}
		if strings.EqualFold(env.SenderID, c.selfID) {
			continue
		}
		if err := VerifyEnvelope(env, c.roomID, c.roomSecret, c.replay); err != nil {
			// Fail securely on malformed, expired, replayed, or forged signaling envelopes.
			continue
		}
		if onMessage != nil {
			onMessage(env)
		}
	}
}

// Close closes the WebSocket connection cleanly.
func (c *SignalingClient) Close() error {
	var err error
	c.once.Do(func() {
		close(c.closed)
		c.writeM.Lock()
		_ = c.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(2*time.Second))
		c.writeM.Unlock()
		err = c.conn.Close()
	})
	return err
}
