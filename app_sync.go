package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/itsyamin/flitnix/internal/client"
	"github.com/itsyamin/flitnix/internal/devices"
	"github.com/itsyamin/flitnix/internal/events"
	flitsync "github.com/itsyamin/flitnix/internal/sync"
	"github.com/itsyamin/flitnix/internal/transfer"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// WatchFolderConfigRequest describes a desktop user request to register a watch folder.
type WatchFolderConfigRequest struct {
	Name                   string `json:"name"`
	LocalPath              string `json:"localPath"`
	PeerDeviceID           string `json:"peerDeviceId"`
	PeerAddress            string `json:"peerAddress"`
	Direction              string `json:"direction"`
	Enabled                bool   `json:"enabled"`
	TwoWayDeleteAuthorized bool   `json:"twoWayDeleteAuthorized"`
	ConflictPolicy         string `json:"conflictPolicy,omitempty"`
}

type appPeerSyncTransport struct {
	app *App
}

type appPeerSyncSession struct {
	httpClient *http.Client
	target     *client.Target
}

func (t *appPeerSyncTransport) Connect(ctx context.Context, peerDeviceID, peerPubHex, peerAddr string) (flitsync.PeerSession, error) {
	if t.app.hostIdentity == nil {
		return nil, errors.New("sync: host identity unavailable")
	}
	privBytes, err := hex.DecodeString(t.app.hostIdentity.PrivateKey)
	if err != nil || len(privBytes) != ed25519.PrivateKeySize {
		return nil, devices.ErrInvalidKey
	}
	privKey := ed25519.PrivateKey(privBytes)
	hc := client.NewPeerHTTPClient(peerDeviceID, peerPubHex, nil)
	baseURL := "https://" + peerAddr
	target, err := client.ConnectAsTrustedPeer(ctx, hc, baseURL, peerAddr, t.app.hostIdentity.HostID, privKey)
	if err != nil {
		return nil, err
	}
	return &appPeerSyncSession{
		httpClient: hc,
		target:     target,
	}, nil
}

func (s *appPeerSyncSession) PostDiff(ctx context.Context, reqPayload flitsync.DiffRequest) (flitsync.DiffResponse, error) {
	raw, err := json.Marshal(reqPayload)
	if err != nil {
		return flitsync.DiffResponse{}, err
	}
	u := strings.TrimRight(s.target.BaseURL, "/") + "/api/sync/diff"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(raw))
	if err != nil {
		return flitsync.DiffResponse{}, err
	}
	req.Header.Set("Host", s.target.Host)
	req.Header.Set("Authorization", "Bearer "+s.target.Token())
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return flitsync.DiffResponse{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if resp.StatusCode != http.StatusOK {
		return flitsync.DiffResponse{}, fmt.Errorf("sync: POST /api/sync/diff returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out flitsync.DiffResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return flitsync.DiffResponse{}, err
	}
	return out, nil
}

func (s *appPeerSyncSession) UploadFiles(ctx context.Context, folderID, folderName string, files []flitsync.UploadFileSpec, yieldActive func() bool) (int, error) {
	manifest := transfer.BatchManifest{
		Direction: transfer.DirectionPhoneToDesktop,
		Kind:      transfer.BatchKindFolder,
		RootName:  folderName,
		Items:     make([]transfer.ManifestItem, 0, len(files)),
	}
	for _, f := range files {
		manifest.Items = append(manifest.Items, transfer.ManifestItem{
			DisplayName:    filepath.Base(f.FullPath),
			RelativePath:   f.RelativePath,
			Size:           f.Size,
			LastModifiedMs: f.ModTimeMs,
			SHA256:         f.SHA256,
		})
	}
	c := client.NewClientWithHTTPClient(s.target, s.httpClient)
	c.SetSyncFolderID(folderID)
	bv, err := c.DeclareBatch(ctx, manifest)
	if err != nil {
		return 0, err
	}
	if bv.State == transfer.BatchStatePending {
		bv, err = c.WaitForApproval(ctx, bv.ID, 400*time.Millisecond)
		if err != nil {
			return 0, err
		}
	}
	synced := 0
	for i, item := range bv.Items {
		if i >= len(files) {
			break
		}
		if item.State == transfer.ItemStateSkipped || item.State == transfer.ItemStateCompleted {
			continue
		}
		if _, err := c.StreamItem(ctx, bv.ID, item.ID, files[i].FullPath, nil); err != nil {
			return synced, err
		}
		synced++
		if yieldActive != nil && yieldActive() {
			time.Sleep(25 * time.Millisecond)
		}
	}
	return synced, nil
}

func (s *appPeerSyncSession) PullFile(ctx context.Context, folderID, relPath, destRoot string, modTimeMs int64, expectedSHA string, recordEcho func(sha string)) error {
	recvStore, err := transfer.NewStore(transfer.StoreConfig{Dir: destRoot})
	if err != nil {
		return err
	}
	recvStore.SetPreserveModTimes(true)

	u := fmt.Sprintf("%s/api/sync/file?folderId=%s&path=%s",
		strings.TrimRight(s.target.BaseURL, "/"),
		url.QueryEscape(folderID),
		url.QueryEscape(relPath),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Host", s.target.Host)
	req.Header.Set("Authorization", "Bearer "+s.target.Token())
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("sync: pull %s returned HTTP %d", relPath, resp.StatusCode)
	}

	hdrSHA := strings.TrimSpace(resp.Header.Get("X-Flitnix-SHA256"))
	if hdrSHA != "" {
		expectedSHA = hdrSHA
	}
	if recordEcho != nil {
		recordEcho(expectedSHA)
	}

	part, err := recvStore.OpenPartDirectRelative(relPath)
	if err != nil {
		return err
	}
	h := sha256.New()
	buf := make([]byte, 64*1024)
	if _, err := io.CopyBuffer(io.MultiWriter(part, h), resp.Body, buf); err != nil {
		_ = part.Abort()
		return err
	}
	actualSHA := hex.EncodeToString(h.Sum(nil))
	if expectedSHA != "" && !strings.EqualFold(actualSHA, expectedSHA) {
		_ = part.Abort()
		return fmt.Errorf("sync: pulled file %s SHA-256 mismatch", relPath)
	}
	if modTimeMs > 0 {
		part.SetModTimeMs(modTimeMs)
	}
	if _, err := part.Commit(); err != nil {
		return err
	}
	if recordEcho != nil {
		recordEcho(actualSHA)
	}
	return nil
}

func (a *App) initSyncManager() {
	var storePath string
	if a.dataDir != "" {
		storePath = filepath.Join(a.dataDir, "watch_folders.json")
	}
	fsStore, err := flitsync.NewFolderStore(storePath)
	if err != nil {
		fsStore, _ = flitsync.NewFolderStore("")
	}
	a.syncStore = fsStore
	a.syncMgr = flitsync.NewManager(flitsync.ManagerDependencies{
		Store:        fsStore,
		Devices:      a.devicesStore,
		HostIdentity: a.hostIdentity,
		Transport:    &appPeerSyncTransport{app: a},
		ResolvePeerAddress: func(deviceID string) string {
			if a.discovery != nil {
				for _, p := range a.discovery.Peers() {
					if strings.EqualFold(p.HostID, deviceID) && p.Address != "" {
						return fmt.Sprintf("%s:%d", p.Address, p.Port)
					}
				}
			}
			return ""
		},
		ActiveManualTransfers: func() int {
			if a.transfers == nil {
				return 0
			}
			return a.transfers.Counts().Uploading
		},
		OnUpdated: func(list []flitsync.WatchFolder) {
			if a.events != nil {
				a.events.PublishDesktop(events.TypeWatchFoldersUpdated, list)
			}
		},
	})
}

// ListWatchFolders returns all configured watch folders.
func (a *App) ListWatchFolders() []flitsync.WatchFolder {
	if a.syncStore == nil {
		return nil
	}
	return a.syncStore.List()
}

// PickWatchFolderDirectory opens a native directory chooser for Watch Folders.
func (a *App) PickWatchFolderDirectory() (string, error) {
	if a.ctx == nil {
		return "", errors.New("flitnix: application context unavailable")
	}
	return runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "Select Folder to Watch & Sync",
	})
}

// AddWatchFolder registers an explicitly selected local folder for sync with a trusted peer.
func (a *App) AddWatchFolder(req WatchFolderConfigRequest) (flitsync.WatchFolder, error) {
	if a.syncStore == nil || a.syncMgr == nil {
		return flitsync.WatchFolder{}, errors.New("flitnix: watch folder sync unavailable")
	}
	if _, err := a.syncMgr.ValidateTrustedSyncPeer(req.PeerDeviceID); err != nil {
		return flitsync.WatchFolder{}, err
	}
	wf, err := a.syncStore.Add(flitsync.WatchFolder{
		Name:                   req.Name,
		LocalPath:              req.LocalPath,
		PeerDeviceID:           req.PeerDeviceID,
		PeerAddress:            req.PeerAddress,
		Direction:              req.Direction,
		Enabled:                req.Enabled,
		TwoWayDeleteAuthorized: req.TwoWayDeleteAuthorized,
		ConflictPolicy:         req.ConflictPolicy,
	})
	if err != nil {
		return flitsync.WatchFolder{}, err
	}
	a.syncMgr.ReloadWatchers()
	if a.events != nil {
		a.events.PublishDesktop(events.TypeWatchFoldersUpdated, a.syncStore.List())
	}
	return wf, nil
}

// PauseWatchFolder pauses monitoring and syncing for id.
func (a *App) PauseWatchFolder(id string) (flitsync.WatchFolder, error) {
	if a.syncStore == nil {
		return flitsync.WatchFolder{}, errors.New("flitnix: watch folder store unavailable")
	}
	wf, err := a.syncStore.Update(id, func(w *flitsync.WatchFolder) error {
		w.Paused = true
		return nil
	})
	if err != nil {
		return flitsync.WatchFolder{}, err
	}
	if a.syncMgr != nil {
		a.syncMgr.ReloadWatchers()
	}
	return wf, nil
}

// ResumeWatchFolder resumes monitoring and syncing for id.
func (a *App) ResumeWatchFolder(id string) (flitsync.WatchFolder, error) {
	if a.syncStore == nil {
		return flitsync.WatchFolder{}, errors.New("flitnix: watch folder store unavailable")
	}
	wf, err := a.syncStore.Update(id, func(w *flitsync.WatchFolder) error {
		w.Paused = false
		return nil
	})
	if err != nil {
		return flitsync.WatchFolder{}, err
	}
	if a.syncMgr != nil {
		a.syncMgr.ReloadWatchers()
	}
	return wf, nil
}

// SetWatchFolderEnabled enables or disables a watch folder.
func (a *App) SetWatchFolderEnabled(id string, enabled bool) (flitsync.WatchFolder, error) {
	if a.syncStore == nil {
		return flitsync.WatchFolder{}, errors.New("flitnix: watch folder store unavailable")
	}
	wf, err := a.syncStore.Update(id, func(w *flitsync.WatchFolder) error {
		w.Enabled = enabled
		return nil
	})
	if err != nil {
		return flitsync.WatchFolder{}, err
	}
	if a.syncMgr != nil {
		a.syncMgr.ReloadWatchers()
	}
	return wf, nil
}

// SetWatchFolderTwoWayDelete updates explicit two-way deletion authorization.
func (a *App) SetWatchFolderTwoWayDelete(id string, authorized bool) (flitsync.WatchFolder, error) {
	if a.syncStore == nil {
		return flitsync.WatchFolder{}, errors.New("flitnix: watch folder store unavailable")
	}
	return a.syncStore.Update(id, func(w *flitsync.WatchFolder) error {
		if authorized && w.Direction != flitsync.DirectionTwoWay {
			return flitsync.ErrUnauthorizedDelete
		}
		w.TwoWayDeleteAuthorized = authorized
		return nil
	})
}

// RemoveWatchFolder deletes a watch folder entry without deleting user files.
func (a *App) RemoveWatchFolder(id string) error {
	if a.syncStore == nil {
		return errors.New("flitnix: watch folder store unavailable")
	}
	if err := a.syncStore.Remove(id); err != nil {
		return err
	}
	if a.syncMgr != nil {
		a.syncMgr.ReloadWatchers()
	}
	if a.events != nil {
		a.events.PublishDesktop(events.TypeWatchFoldersUpdated, a.syncStore.List())
	}
	return nil
}

// SyncWatchFolderNow triggers an immediate incremental sync pass for id.
func (a *App) SyncWatchFolderNow(id string) (flitsync.WatchFolder, error) {
	if a.syncMgr == nil {
		return flitsync.WatchFolder{}, errors.New("flitnix: watch folder sync unavailable")
	}
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return a.syncMgr.SyncFolderNow(ctx, id)
}
