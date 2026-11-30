package server

import (
	"crypto/rand"
	"encoding/hex"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itsyamin/flitnix/internal/events"
	"github.com/itsyamin/flitnix/internal/session"
)

const DefaultPingCooldown = 5 * time.Second

// PingRateLimiter enforces per-key cooldowns on device ping alerts.
type PingRateLimiter struct {
	mu       sync.Mutex
	cooldown time.Duration
	now      func() time.Time
	lastSent map[string]time.Time
}

// NewPingRateLimiter creates a bounded rate limiter for Find My Device pings.
func NewPingRateLimiter(cooldown time.Duration, now func() time.Time) *PingRateLimiter {
	if cooldown <= 0 {
		cooldown = DefaultPingCooldown
	}
	if now == nil {
		now = time.Now
	}
	return &PingRateLimiter{
		cooldown: cooldown,
		now:      now,
		lastSent: make(map[string]time.Time),
	}
}

// Allow checks and updates the cooldown bucket for key.
func (l *PingRateLimiter) Allow(key string) (bool, time.Duration) {
	if l == nil {
		return true, 0
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.lastSent) > 1024 {
		cutoff := now.Add(-l.cooldown * 2)
		for k, ts := range l.lastSent {
			if ts.Before(cutoff) {
				delete(l.lastSent, k)
			}
		}
	}
	if prev, ok := l.lastSent[key]; ok {
		elapsed := now.Sub(prev)
		if elapsed < l.cooldown {
			return false, l.cooldown - elapsed
		}
	}
	l.lastSent[key] = now
	return true, 0
}

func newPingAlertID() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return "ping-" + hex.EncodeToString(raw[:])
}

func handlePingAlert(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		// Pinging the desktop is a trusted-device capability: a valid QR
		// session is not enough. Cooldown is keyed by the enrolled device so
		// minting a fresh session cannot bypass it.
		if sess.DeviceID() == "" || sess.Kind() != session.KindDevice {
			writeErrorCode(w, http.StatusForbidden, "ping requires a trusted device", "untrusted_ping_peer")
			return
		}
		if svcs.Devices != nil {
			if _, ok := svcs.Devices.Get(sess.DeviceID()); !ok {
				writeErrorCode(w, http.StatusForbidden, "device is no longer trusted", "untrusted_ping_peer")
				return
			}
		}
		if svcs.PingLimiter != nil {
			if ok, retry := svcs.PingLimiter.Allow("device:" + sess.DeviceID()); !ok {
				secs := int(math.Ceil(retry.Seconds()))
				if secs < 1 {
					secs = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(secs))
				writeErrorCode(w, http.StatusTooManyRequests, "Ping cooldown active; wait a few seconds before pinging again.", "ping_rate_limited")
				return
			}
		}

		var req struct {
			TargetDeviceID string `json:"targetDeviceId,omitempty"`
			Message        string `json:"message,omitempty"`
		}
		if r.ContentLength > 0 {
			if !decodeControlJSON(w, r, &req, "invalid ping alert payload", rejectUnknownFields) {
				return
			}
		}

		if req.TargetDeviceID != "" && svcs.Devices != nil {
			if _, ok := svcs.Devices.Get(strings.TrimSpace(req.TargetDeviceID)); !ok {
				writeError(w, http.StatusForbidden, "unknown or revoked target device")
				return
			}
		}

		if svcs.IsPingMuted != nil && svcs.IsPingMuted() {
			writeJSON(w, http.StatusOK, map[string]any{
				"delivered": false,
				"muted":     true,
				"message":   "Ping alerts are currently muted by the user.",
			})
			return
		}

		senderName := sessionDeviceDisplayName(svcs, sess, sess.DeviceID())
		if senderName == "" {
			senderName = "Connected Device"
		}
		msg := strings.TrimSpace(req.Message)
		if len(msg) > 120 {
			msg = msg[:120]
		}
		if msg == "" {
			msg = "Find My Device ping from " + senderName
		}

		payload := map[string]any{
			"id":             newPingAlertID(),
			"senderName":     senderName,
			"targetDeviceId": strings.TrimSpace(req.TargetDeviceID),
			"message":        msg,
			"ts":             time.Now().UTC().UnixMilli(),
		}
		svcs.EmitDesktop(events.TypeDevicePingAlert, payload)

		writeJSON(w, http.StatusOK, map[string]any{
			"delivered": true,
			"muted":     false,
			"alert":     payload,
		})
	}
}
