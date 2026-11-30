package main

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/itsyamin/flitnix/internal/events"
	"github.com/itsyamin/flitnix/internal/qr"
	"github.com/itsyamin/flitnix/internal/remote"
	"github.com/itsyamin/flitnix/internal/settings"
)

// RemoteSASPromptView notifies the desktop UI when an unpaired remote peer
// requests WebRTC tunnel access and requires visual SAS verification.
type RemoteSASPromptView struct {
	PeerID   string `json:"peerId"`
	PeerName string `json:"peerName"`
	SASCode  string `json:"sasCode"`
}

func (a *App) initRemoteManager() {
	hostName, _ := os.Hostname()
	if strings.TrimSpace(hostName) == "" {
		hostName = "Flitnix Desktop"
	}
	a.remoteSASChs = make(map[string]chan bool)
	a.remoteMgr = remote.NewManager(remote.ManagerDependencies{
		HostIdentity: a.hostIdentity,
		Devices:      a.devicesStore,
		Visibility:   a.visibility,
		Sessions:     a.sessions,
		DeviceName:   hostName,
		HTTPHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			a.srvMu.Lock()
			srv := a.srv
			a.srvMu.Unlock()
			if srv == nil || srv.Handler() == nil {
				http.Error(w, "server unavailable", http.StatusServiceUnavailable)
				return
			}
			srv.Handler().ServeHTTP(w, r)
		}),
		OnSASPrompt: func(peerID, peerName, sasCode string) bool {
			ch := make(chan bool, 1)
			a.remoteSASMu.Lock()
			a.remoteSASChs[peerID] = ch
			a.remoteSASMu.Unlock()
			defer func() {
				a.remoteSASMu.Lock()
				delete(a.remoteSASChs, peerID)
				a.remoteSASMu.Unlock()
			}()

			if a.events != nil {
				a.events.PublishDesktop(events.TypeRemoteSASPrompt, RemoteSASPromptView{
					PeerID:   peerID,
					PeerName: peerName,
					SASCode:  sasCode,
				})
			}

			// The SAS prompt blocks the WebRTC handshake. Returning after the
			// handshake deadline would approve a connection the peer already
			// abandoned, so leave a safety margin.
			promptDeadline := remote.HandshakeTimeout() - 2*time.Second
			if promptDeadline <= 0 {
				promptDeadline = time.Second
			}
			select {
			case ok := <-ch:
				return ok
			case <-time.After(promptDeadline):
				return false
			}
		},
		OnStatus: func(st remote.StatusSnapshot) {
			if a.events != nil {
				a.events.PublishDesktop(events.TypeRemoteStatus, st)
			}
		},
	})
	if a.settingsStore != nil {
		a.applyRemoteSettings(a.settingsStore.Get())
	}
}

func remoteConfigFromSettings(s settings.Settings) remote.Config {
	return remote.Config{
		Enabled:            s.RemoteModeEnabled,
		SignalingURL:       s.SignalingURL,
		SignalingAuthToken: s.SignalingAuthToken,
		STUNURLs:           s.STUNURLs,
		TURNURLs:           s.TURNURLs,
		TURNUsername:       s.TURNUsername,
		TURNCredential:     s.TURNCredential,
	}
}

func (a *App) applyRemoteSettings(s settings.Settings) {
	if a.remoteMgr == nil {
		return
	}
	_ = a.remoteMgr.Configure(remoteConfigFromSettings(s))
	if !s.RemoteModeEnabled {
		return
	}
	a.syncRemoteRoomForActiveSessions()
}

func (a *App) syncRemoteRoomForActiveSessions() {
	if a.remoteMgr == nil || a.settingsStore == nil {
		return
	}
	s := a.settingsStore.Get()
	if !s.RemoteModeEnabled || s.SignalingURL == "" {
		return
	}
	active := a.sessions.ActiveSessions()
	if len(active) == 0 {
		return
	}
	st := a.remoteMgr.Status()
	if st.Active {
		return
	}
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	_, _ = a.remoteMgr.StartHostRoom(ctx, active[0].Token())
}

// GetRemoteStatus returns the current WebRTC / self-hosted relay status snapshot.
func (a *App) GetRemoteStatus() remote.StatusSnapshot {
	if a.remoteMgr == nil {
		return remote.StatusSnapshot{
			MetadataWarning: remote.MetadataDisclosureText,
		}
	}
	return a.remoteMgr.Status()
}

// ResolveRemoteSAS approves or denies a pending remote WebRTC SAS prompt.
func (a *App) ResolveRemoteSAS(peerID string, approved bool) error {
	a.remoteSASMu.Lock()
	ch := a.remoteSASChs[peerID]
	a.remoteSASMu.Unlock()
	if ch == nil {
		return errors.New("flitnix: no pending remote SAS verification for that peer")
	}
	select {
	case ch <- approved:
	default:
	}
	return nil
}

// StartRemoteRoom activates the signaling room for sessionKey when Remote Mode is enabled.
func (a *App) StartRemoteRoom(sessionKey string) (remote.StatusSnapshot, error) {
	if a.remoteMgr == nil || a.settingsStore == nil {
		return remote.StatusSnapshot{}, errors.New("flitnix: remote manager unavailable")
	}
	s := a.settingsStore.Get()
	if !s.RemoteModeEnabled {
		return a.remoteMgr.Status(), remote.ErrRemoteDisabled
	}
	var token string
	for _, sess := range a.sessions.ActiveSessions() {
		if sessionKey == "" || sess.Key() == sessionKey {
			token = sess.Token()
			break
		}
	}
	if token == "" {
		return a.remoteMgr.Status(), errors.New("flitnix: no active session found for remote room")
	}
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := a.remoteMgr.StartHostRoom(ctx, token); err != nil {
		return a.remoteMgr.Status(), err
	}
	return a.remoteMgr.Status(), nil
}

// StopRemoteRoom disconnects the active signaling room and remote WebRTC peers.
func (a *App) StopRemoteRoom() remote.StatusSnapshot {
	if a.remoteMgr != nil {
		a.remoteMgr.Stop()
	}
	return a.GetRemoteStatus()
}

// GetRemoteFallbackLink builds a URL carrying the session token and remote WebRTC
// signaling metadata strictly inside the URL fragment (#) so browsers can fall back
// to WebRTC when AP/Client Isolation blocks direct LAN HTTP.
func (a *App) GetRemoteFallbackLink(sessionKey string) (string, error) {
	if a.settingsStore == nil || !a.settingsStore.Get().RemoteModeEnabled {
		return "", remote.ErrRemoteDisabled
	}
	a.srvMu.Lock()
	srv := a.srv
	a.srvMu.Unlock()
	if srv == nil {
		return "", errors.New("flitnix: no session is running; start one first")
	}
	var token string
	for _, sess := range a.sessions.ActiveSessions() {
		if sessionKey == "" || sess.Key() == sessionKey {
			token = sess.Token()
			break
		}
	}
	if token == "" {
		return "", errors.New("flitnix: no active session matches that identifier")
	}
	cfg := a.settingsStore.Get()
	st := a.GetRemoteStatus()
	roomID := st.RoomID
	if roomID == "" {
		roomID = remote.DeriveRoomID(token)
	}
	q := url.Values{}
	q.Set("r", roomID)
	q.Set("sig", cfg.SignalingURL)
	if a.hostIdentity != nil {
		q.Set("hp", a.hostIdentity.PublicKey)
		q.Set("hi", a.hostIdentity.HostID)
	}
	// The relay auth token is placed in the URL fragment, which browsers never
	// send to the server; the mobile client forwards it as a WebSocket
	// subprotocol instead of a query parameter.
	if cfg.SignalingAuthToken != "" {
		q.Set("sat", cfg.SignalingAuthToken)
	}
	if len(cfg.STUNURLs) > 0 {
		q.Set("stun", strings.Join(cfg.STUNURLs, ","))
	}
	base := strings.TrimRight(srv.URL(), "/")
	return base + "/#" + token + "&" + q.Encode(), nil
}

// RemoteSessionQR renders a PNG QR data URL for GetRemoteFallbackLink.
func (a *App) RemoteSessionQR(sessionKey string) (string, error) {
	link, err := a.GetRemoteFallbackLink(sessionKey)
	if err != nil {
		return "", err
	}
	png, err := qr.PNG(link, qr.DefaultSize)
	if err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}
