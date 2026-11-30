package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/itsyamin/flitnix/internal/events"
	"github.com/itsyamin/flitnix/internal/server"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

const (
	compactWindowWidth  = 340
	compactWindowHeight = 360
	compactMinWidth     = 300
	compactMinHeight    = 300
	fullMinWidth        = 640
	fullMinHeight       = 500
	defaultFullWidth    = 1024
	defaultFullHeight   = 768
)

// CompactModeState tracks the Mini Drop Mode window geometry and always-on-top preference.
type CompactModeState struct {
	Active      bool `json:"active"`
	AlwaysOnTop bool `json:"alwaysOnTop"`
	SavedWidth  int  `json:"savedWidth"`
	SavedHeight int  `json:"savedHeight"`
	SavedX      int  `json:"savedX"`
	SavedY      int  `json:"savedY"`
	HasSavedPos bool `json:"hasSavedPos"`
}

// PingAlertResult reports the outcome of a Find My Device ping action.
type PingAlertResult struct {
	Delivered      bool   `json:"delivered"`
	Muted          bool   `json:"muted"`
	RateLimited    bool   `json:"rateLimited"`
	RetryAfterSec  int    `json:"retryAfterSec,omitempty"`
	ActiveSessions int    `json:"activeSessions"`
	Message        string `json:"message"`
}

type windowOps interface {
	GetSize() (int, int)
	SetSize(w, h int)
	SetMinSize(w, h int)
	GetPosition() (int, int)
	SetPosition(x, y int)
	SetAlwaysOnTop(onTop bool)
}

type wailsWindowOps struct {
	app *App
}

func (w wailsWindowOps) ready() bool {
	return w.app != nil && w.app.ctx != nil && w.app.ctx.Value("frontend") != nil
}

func (w wailsWindowOps) GetSize() (int, int) {
	if !w.ready() {
		return 0, 0
	}
	return runtime.WindowGetSize(w.app.ctx)
}

func (w wailsWindowOps) SetSize(width, height int) {
	if w.ready() {
		runtime.WindowSetSize(w.app.ctx, width, height)
	}
}

func (w wailsWindowOps) SetMinSize(width, height int) {
	if w.ready() {
		runtime.WindowSetMinSize(w.app.ctx, width, height)
	}
}

func (w wailsWindowOps) GetPosition() (int, int) {
	if !w.ready() {
		return 0, 0
	}
	return runtime.WindowGetPosition(w.app.ctx)
}

func (w wailsWindowOps) SetPosition(x, y int) {
	if w.ready() {
		runtime.WindowSetPosition(w.app.ctx, x, y)
	}
}

func (w wailsWindowOps) SetAlwaysOnTop(onTop bool) {
	if w.ready() {
		runtime.WindowSetAlwaysOnTop(w.app.ctx, onTop)
	}
}

type compactManager struct {
	mu    sync.Mutex
	state CompactModeState
	ops   windowOps
}

func (a *App) initCompactAndPing() {
	a.compactMgr = &compactManager{
		ops: wailsWindowOps{app: a},
	}
	a.pingLimiter = server.NewPingRateLimiter(server.DefaultPingCooldown, time.Now)
}

// GetCompactModeState returns the current Mini Drop Mode state.
func (a *App) GetCompactModeState() CompactModeState {
	if a.compactMgr == nil {
		return CompactModeState{}
	}
	a.compactMgr.mu.Lock()
	defer a.compactMgr.mu.Unlock()
	return a.compactMgr.state
}

// EnterCompactMode shrinks the main desktop window into a floating Mini Drop Mode
// while preserving the previous window size and multi-monitor position.
func (a *App) EnterCompactMode(alwaysOnTop bool) CompactModeState {
	if a.compactMgr == nil {
		a.initCompactAndPing()
	}
	m := a.compactMgr
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.state.Active {
		w, h := m.ops.GetSize()
		if w <= 0 || h <= 0 {
			w, h = defaultFullWidth, defaultFullHeight
		}
		x, y := m.ops.GetPosition()
		m.state.SavedWidth = w
		m.state.SavedHeight = h
		m.state.SavedX = x
		m.state.SavedY = y
		m.state.HasSavedPos = true
	}

	m.state.Active = true
	m.state.AlwaysOnTop = alwaysOnTop
	m.ops.SetMinSize(compactMinWidth, compactMinHeight)
	m.ops.SetSize(compactWindowWidth, compactWindowHeight)
	m.ops.SetAlwaysOnTop(alwaysOnTop)
	return m.state
}

// ExitCompactMode restores the desktop window to its pre-compact size and position.
func (a *App) ExitCompactMode() CompactModeState {
	if a.compactMgr == nil {
		return CompactModeState{}
	}
	m := a.compactMgr
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.state.Active {
		return m.state
	}
	// Restore the exact geometry captured on entry. Clamping small windows to
	// fullMinWidth/Height or forcing that permanent minimum here would make the
	// original size impossible to recover (and prevents shrinking it again).
	restoreW := m.state.SavedWidth
	restoreH := m.state.SavedHeight
	if restoreW <= 0 || restoreH <= 0 {
		restoreW, restoreH = defaultFullWidth, defaultFullHeight
	}
	m.state.Active = false
	m.state.AlwaysOnTop = false

	m.ops.SetAlwaysOnTop(false)
	m.ops.SetMinSize(compactMinWidth, compactMinHeight)
	m.ops.SetSize(restoreW, restoreH)
	if m.state.HasSavedPos {
		m.ops.SetPosition(m.state.SavedX, m.state.SavedY)
	}
	return m.state
}

// SetCompactAlwaysOnTop updates always-on-top while in Mini Drop Mode.
func (a *App) SetCompactAlwaysOnTop(alwaysOnTop bool) CompactModeState {
	if a.compactMgr == nil {
		return CompactModeState{}
	}
	m := a.compactMgr
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.state.Active {
		return m.state
	}
	m.state.AlwaysOnTop = alwaysOnTop
	m.ops.SetAlwaysOnTop(alwaysOnTop)
	return m.state
}

// ToggleCompactMode switches between Mini Drop Mode and Full Window Mode.
func (a *App) ToggleCompactMode(alwaysOnTop bool) CompactModeState {
	if a.GetCompactModeState().Active {
		return a.ExitCompactMode()
	}
	return a.EnterCompactMode(alwaysOnTop)
}

// IsPingAlertsMuted reports whether incoming Find My Device alerts are muted.
func (a *App) IsPingAlertsMuted() bool {
	return a.pingAlertsMuted.Load()
}

// SetPingAlertsMuted enables or disables incoming Find My Device alerts on this host.
func (a *App) SetPingAlertsMuted(muted bool) bool {
	a.pingAlertsMuted.Store(muted)
	return muted
}

// PingConnectedDevices emits a rate-limited Find My Device alert over the existing
// SSE real-time stream to connected personal sessions (and optional specific targetDeviceID).
func (a *App) PingConnectedDevices(targetDeviceID string) (PingAlertResult, error) {
	targetID := strings.TrimSpace(targetDeviceID)
	if targetID != "" && a.devicesStore != nil {
		if _, ok := a.devicesStore.Get(targetID); !ok {
			return PingAlertResult{}, errors.New("flitnix: target device is not paired or has been revoked")
		}
	}

	active := a.sessions.ActiveSessions()
	if len(active) == 0 {
		return PingAlertResult{
			Delivered:      false,
			ActiveSessions: 0,
			Message:        "No connected session is active right now.",
		}, nil
	}

	// One cooldown for the desktop sender: alternating target IDs must not
	// bypass the rate limit.
	rateKey := "desktop-ping"
	if a.pingLimiter != nil {
		if ok, retry := a.pingLimiter.Allow(rateKey); !ok {
			secs := int(math.Ceil(retry.Seconds()))
			if secs < 1 {
				secs = 1
			}
			return PingAlertResult{
				Delivered:      false,
				RateLimited:    true,
				RetryAfterSec:  secs,
				ActiveSessions: len(active),
				Message:        fmt.Sprintf("Ping cooldown active; try again in %ds.", secs),
			}, nil
		}
	}

	hostName, _ := os.Hostname()
	if strings.TrimSpace(hostName) == "" {
		hostName = "Flitnix Desktop"
	}

	payload := map[string]any{
		"senderName":     hostName,
		"targetDeviceId": targetID,
		"message":        fmt.Sprintf("Find My Device ping from %s", hostName),
		"ts":             time.Now().UTC().UnixMilli(),
	}
	if a.events != nil {
		a.events.PublishPersonal("", events.TypeDevicePingAlert, payload)
	}

	return PingAlertResult{
		Delivered:      true,
		Muted:          a.IsPingAlertsMuted(),
		ActiveSessions: len(active),
		Message:        fmt.Sprintf("Ping sent to %d active session(s).", len(active)),
	}, nil
}
