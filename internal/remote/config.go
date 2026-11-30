package remote

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/pion/webrtc/v4"
)

var (
	ErrRemoteDisabled     = errors.New("remote: remote mode is disabled")
	ErrMissingSignaling   = errors.New("remote: signaling URL is required when remote mode is enabled")
	ErrInvalidSignaling   = errors.New("remote: invalid signaling URL scheme (must be ws://, wss://, http://, or https://)")
	ErrInvalidICEURL      = errors.New("remote: invalid STUN/TURN server URL")
	ErrPeerRejected       = errors.New("remote: peer identity or authorization failed")
	ErrIdentityMismatch   = errors.New("remote: peer host/device identity mismatch")
	ErrHandshakeFailed    = errors.New("remote: E2E handshake failed")
	ErrVisibilityRejected = errors.New("remote: host visibility policy rejects remote connection")
	ErrClosed             = errors.New("remote: transport closed")
)

// Config holds strictly opt-in WebRTC and self-hosted relay configuration.
// Default values keep all remote functionality disabled with zero external servers.
type Config struct {
	Enabled            bool     `json:"enabled"`
	SignalingURL       string   `json:"signalingUrl"`
	SignalingAuthToken string   `json:"signalingAuthToken,omitempty"`
	STUNURLs           []string `json:"stunUrls,omitempty"`
	TURNURLs           []string `json:"turnUrls,omitempty"`
	TURNUsername       string   `json:"turnUsername,omitempty"`
	TURNCredential     string   `json:"turnCredential,omitempty"`
}

// DefaultConfig returns a safe disabled configuration with zero third-party relays.
func DefaultConfig() Config {
	return Config{
		Enabled: false,
	}
}

// ValidateAndNormalize cleans URLs and enforces strict scheme checks without
// silently inserting any third-party STUN, TURN, or signaling servers.
func ValidateAndNormalize(cfg Config) (Config, error) {
	cfg.SignalingURL = strings.TrimSpace(cfg.SignalingURL)
	cfg.SignalingAuthToken = strings.TrimSpace(cfg.SignalingAuthToken)
	cfg.TURNUsername = strings.TrimSpace(cfg.TURNUsername)
	cfg.TURNCredential = strings.TrimSpace(cfg.TURNCredential)

	if cfg.SignalingURL != "" {
		u, err := url.Parse(cfg.SignalingURL)
		if err != nil || u.Host == "" {
			return cfg, ErrInvalidSignaling
		}
		switch strings.ToLower(u.Scheme) {
		case "ws", "wss", "http", "https":
		default:
			return cfg, ErrInvalidSignaling
		}
	}

	stunOut := make([]string, 0, len(cfg.STUNURLs))
	seenSTUN := make(map[string]bool)
	for _, raw := range cfg.STUNURLs {
		s := strings.TrimSpace(raw)
		if s == "" || seenSTUN[s] {
			continue
		}
		lower := strings.ToLower(s)
		if !strings.HasPrefix(lower, "stun:") && !strings.HasPrefix(lower, "stuns:") {
			return cfg, fmt.Errorf("%w: %s (expected stun: or stuns:)", ErrInvalidICEURL, s)
		}
		seenSTUN[s] = true
		stunOut = append(stunOut, s)
	}
	cfg.STUNURLs = stunOut

	turnOut := make([]string, 0, len(cfg.TURNURLs))
	seenTURN := make(map[string]bool)
	for _, raw := range cfg.TURNURLs {
		s := strings.TrimSpace(raw)
		if s == "" || seenTURN[s] {
			continue
		}
		lower := strings.ToLower(s)
		if !strings.HasPrefix(lower, "turn:") && !strings.HasPrefix(lower, "turns:") {
			return cfg, fmt.Errorf("%w: %s (expected turn: or turns:)", ErrInvalidICEURL, s)
		}
		seenTURN[s] = true
		turnOut = append(turnOut, s)
	}
	cfg.TURNURLs = turnOut

	if cfg.Enabled && cfg.SignalingURL == "" {
		return cfg, ErrMissingSignaling
	}

	return cfg, nil
}

// BuildICEServers constructs pion/webrtc ICE servers exclusively from explicit
// user-configured STUN/TURN entries. Never injects third-party defaults.
func BuildICEServers(cfg Config) []webrtc.ICEServer {
	var servers []webrtc.ICEServer
	if len(cfg.STUNURLs) > 0 {
		servers = append(servers, webrtc.ICEServer{
			URLs: append([]string(nil), cfg.STUNURLs...),
		})
	}
	if len(cfg.TURNURLs) > 0 {
		srv := webrtc.ICEServer{
			URLs: append([]string(nil), cfg.TURNURLs...),
		}
		if cfg.TURNUsername != "" {
			srv.Username = cfg.TURNUsername
			srv.Credential = cfg.TURNCredential
			srv.CredentialType = webrtc.ICECredentialTypePassword
		}
		servers = append(servers, srv)
	}
	return servers
}

// WebSocketSignalingURL converts an http(s):// or ws(s):// signaling base URL
// into its WebSocket endpoint URL for a given roomID.
func WebSocketSignalingURL(baseURL, roomID string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Host == "" {
		return "", ErrInvalidSignaling
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", ErrInvalidSignaling
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = "/ws"
	}
	q := u.Query()
	if roomID != "" {
		q.Set("roomId", roomID)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}
