package remote

import (
	"crypto/subtle"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// RelayConfig configures the self-hostable signaling relay server.
type RelayConfig struct {
	AuthToken string
	// TrustProxyHeaders lets a relay behind a trusted reverse proxy key its
	// rate limits on X-Forwarded-For. Never enable it on an exposed relay.
	TrustProxyHeaders bool
	MaxRooms          int
	MaxPeersPerRoom   int
	MaxMessageBytes   int64
	RateLimitPerMin   int
}

type relayPeer struct {
	conn   *websocket.Conn
	roomID string
	writeM sync.Mutex
}

func (p *relayPeer) sendJSON(v any) error {
	p.writeM.Lock()
	defer p.writeM.Unlock()
	_ = p.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return p.conn.WriteJSON(v)
}

type ipRateBucket struct {
	windowStart time.Time
	count       int
}

// RelayServer is a zero-storage, memory-bounded WebSocket signaling relay.
// It never inspects or persists transferred files and only forwards signed
// signaling envelopes between peers sharing a roomId.
type RelayServer struct {
	cfg      RelayConfig
	upgrader websocket.Upgrader

	mu    sync.RWMutex
	rooms map[string]map[*relayPeer]struct{}

	rateMu  sync.Mutex
	buckets map[string]*ipRateBucket
}

// NewRelayServer creates a new RelayServer with safe bounded defaults.
func NewRelayServer(cfg RelayConfig) *RelayServer {
	if cfg.MaxRooms <= 0 {
		cfg.MaxRooms = 512
	}
	if cfg.MaxPeersPerRoom <= 0 {
		cfg.MaxPeersPerRoom = 8
	}
	if cfg.MaxMessageBytes <= 0 {
		cfg.MaxMessageBytes = maxSignalingEnvelope
	}
	if cfg.RateLimitPerMin <= 0 {
		cfg.RateLimitPerMin = 120
	}
	return &RelayServer{
		cfg: cfg,
		upgrader: websocket.Upgrader{
			ReadBufferSize:  8192,
			WriteBufferSize: 8192,
			// Browser WebRTC fallback connects from http(s):// local or remote origins.
			CheckOrigin: func(r *http.Request) bool { return true },
		},
		rooms:   make(map[string]map[*relayPeer]struct{}),
		buckets: make(map[string]*ipRateBucket),
	}
}

// Handler returns the HTTP handler serving /healthz and /ws.
func (s *RelayServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /ws", s.handleWebSocket)
	return mux
}

func (s *RelayServer) ActiveRoomCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.rooms)
}

func (s *RelayServer) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":      "ok",
		"service":     "flitnix-relay",
		"storesFiles": false,
		"activeRooms": s.ActiveRoomCount(),
	})
}

func (s *RelayServer) allowIP(r *http.Request) bool {
	host := clientIPForRateLimit(r, s.cfg.TrustProxyHeaders)
	now := time.Now()
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if len(s.buckets) > 4096 {
		for k, b := range s.buckets {
			if now.Sub(b.windowStart) > 2*time.Minute {
				delete(s.buckets, k)
			}
		}
	}
	b, ok := s.buckets[host]
	if !ok || now.Sub(b.windowStart) >= time.Minute {
		s.buckets[host] = &ipRateBucket{windowStart: now, count: 1}
		return true
	}
	if b.count >= s.cfg.RateLimitPerMin {
		return false
	}
	b.count++
	return true
}

func clientIPForRateLimit(r *http.Request, trustProxy bool) string {
	remote := r.RemoteAddr
	if trustProxy {
		// Trust only the first hop supplied by the proxy, never a
		// client-controlled list that could inject arbitrary addresses.
		if forwarded := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-For"), ",")[0]); forwarded != "" {
			return forwarded
		}
	}
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		return remote
	}
	return host
}

func (s *RelayServer) authorized(r *http.Request) bool {
	if s.cfg.AuthToken == "" {
		return true
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	const prefix = "Bearer "
	if strings.HasPrefix(auth, prefix) {
		tok := strings.TrimSpace(strings.TrimPrefix(auth, prefix))
		if subtle.ConstantTimeCompare([]byte(tok), []byte(s.cfg.AuthToken)) == 1 {
			return true
		}
	}
	// Browsers cannot set custom Authorization headers on WebSocket upgrades,
	// but they can negotiate a subprotocol. Prefer that: the token stays out of
	// the URL and therefore out of proxy/access logs.
	const subprotoPrefix = "flitnix-token-"
	for _, proto := range strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",") {
		proto = strings.TrimSpace(proto)
		if strings.HasPrefix(proto, subprotoPrefix) {
			tok := strings.TrimPrefix(proto, subprotoPrefix)
			if subtle.ConstantTimeCompare([]byte(tok), []byte(s.cfg.AuthToken)) == 1 {
				return true
			}
		}
	}
	// Legacy fallback for clients that still put the token in the query string.
	if qTok := strings.TrimSpace(r.URL.Query().Get("token")); qTok != "" {
		if subtle.ConstantTimeCompare([]byte(qTok), []byte(s.cfg.AuthToken)) == 1 {
			return true
		}
	}
	return false
}

// relaySubprotocol returns the negotiated subprotocol to echo in the upgrade
// response, so browsers accept the connection when authenticating that way.
func relaySubprotocol(r *http.Request) string {
	const subprotoPrefix = "flitnix-token-"
	for _, proto := range strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",") {
		proto = strings.TrimSpace(proto)
		if strings.HasPrefix(proto, subprotoPrefix) {
			return proto
		}
	}
	return ""
}

func (s *RelayServer) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	if !s.allowIP(r) {
		http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
		return
	}
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	roomID := strings.TrimSpace(r.URL.Query().Get("roomId"))
	if !IsValidRoomID(roomID) {
		http.Error(w, "invalid roomId", http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	peers, exists := s.rooms[roomID]
	if !exists {
		if len(s.rooms) >= s.cfg.MaxRooms {
			s.mu.Unlock()
			http.Error(w, "relay room capacity reached", http.StatusServiceUnavailable)
			return
		}
		peers = make(map[*relayPeer]struct{})
		s.rooms[roomID] = peers
	}
	if len(peers) >= s.cfg.MaxPeersPerRoom {
		s.mu.Unlock()
		http.Error(w, "room is full", http.StatusTooManyRequests)
		return
	}

	upgrader := s.upgrader
	if sub := relaySubprotocol(r); sub != "" {
		upgrader.Subprotocols = []string{sub}
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		if len(peers) == 0 {
			delete(s.rooms, roomID)
		}
		s.mu.Unlock()
		return
	}
	p := &relayPeer{conn: conn, roomID: roomID}
	peers[p] = struct{}{}
	s.mu.Unlock()

	defer func() {
		_ = conn.Close()
		s.mu.Lock()
		if roomPeers, ok := s.rooms[roomID]; ok {
			delete(roomPeers, p)
			if len(roomPeers) == 0 {
				delete(s.rooms, roomID)
			}
		}
		s.mu.Unlock()
	}()

	conn.SetReadLimit(s.cfg.MaxMessageBytes)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Minute))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(5 * time.Minute))
	})

	for {
		var env SignalingEnvelope
		if err := conn.ReadJSON(&env); err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Minute))

		// Relay validates envelope structure, room match, and Ed25519 signature
		// before forwarding to other peers in the same room.
		if env.RoomID != roomID {
			continue
		}
		if err := VerifyEnvelope(env, roomID, "", nil); err != nil {
			continue
		}

		s.mu.RLock()
		roomPeers := s.rooms[roomID]
		targets := make([]*relayPeer, 0, len(roomPeers))
		for other := range roomPeers {
			if other != p {
				targets = append(targets, other)
			}
		}
		s.mu.RUnlock()

		for _, target := range targets {
			_ = target.sendJSON(env)
		}
	}
}
