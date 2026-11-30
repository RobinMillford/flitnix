package sync

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	stdsync "sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/itsyamin/flitnix/internal/devices"
	"github.com/itsyamin/flitnix/internal/transfer"
)

const (
	echoSuppressionTTL  = 30 * time.Second
	maxEchoEntries      = 4096
	maxDebounceQueue    = 1024
	partialWriteWait    = 120 * time.Millisecond
	syncProgressYieldMs = 25 * time.Millisecond
)

// EchoGuard prevents infinite synchronization loops by recording SHA-256 digests
// of recently received files so local fsnotify events caused by incoming sync
// commits are suppressed.
type EchoGuard struct {
	mu      stdsync.Mutex
	entries map[string]echoEntry
}

type echoEntry struct {
	sha256    string
	expiresAt time.Time
}

func NewEchoGuard() *EchoGuard {
	return &EchoGuard{
		entries: make(map[string]echoEntry),
	}
}

func echoKey(folderID, relPath string) string {
	return folderID + ":" + relPath
}

// Record marks (folderID, relPath, sha256) as just received via sync.
func (g *EchoGuard) Record(folderID, relPath, sha256Hex string) {
	if g == nil || folderID == "" || relPath == "" {
		return
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.entries) >= maxEchoEntries {
		for k, v := range g.entries {
			if now.After(v.expiresAt) {
				delete(g.entries, k)
			}
		}
	}
	g.entries[echoKey(folderID, relPath)] = echoEntry{
		sha256:    strings.ToLower(sha256Hex),
		expiresAt: now.Add(echoSuppressionTTL),
	}
}

// ShouldSuppress reports whether a local file event matches a recent remote
// sync write with identical SHA-256 digest.
func (g *EchoGuard) ShouldSuppress(folderID, relPath, sha256Hex string) bool {
	if g == nil {
		return false
	}
	now := time.Now()
	k := echoKey(folderID, relPath)
	g.mu.Lock()
	defer g.mu.Unlock()
	ent, ok := g.entries[k]
	if !ok {
		return false
	}
	if now.After(ent.expiresAt) {
		delete(g.entries, k)
		return false
	}
	if sha256Hex == "" {
		// Delete detection passes an empty digest. Only a recent remote delete
		// should suppress it; a re-created file with any digest must propagate.
		return ent.sha256 == ""
	}
	// File entries must match the digest recorded by the remote write. An
	// empty record (a delete) must not wildcard-suppress a local re-creation.
	return ent.sha256 != "" && strings.EqualFold(ent.sha256, sha256Hex)
}

// ManagerDependencies injects Flitnix's existing security and transfer primitives.
type ManagerDependencies struct {
	Store                 *FolderStore
	Devices               *devices.Store
	HostIdentity          *devices.HostIdentity
	Transport             PeerTransport
	ResolvePeerAddress    func(deviceID string) string
	ActiveManualTransfers func() int
	OnUpdated             func([]WatchFolder)
	DebounceWindow        time.Duration
}

// Manager coordinates fsnotify filesystem watchers, debouncing, manifest diffing,
// echo suppression, and incremental synchronization using internal/client & TLS 1.3.
type Manager struct {
	deps      ManagerDependencies
	echo      *EchoGuard
	hashCache *HashCache

	mu            stdsync.Mutex
	running       bool
	cancel        context.CancelFunc
	watcher       *fsnotify.Watcher
	watchDirs     map[string]string // absDir -> folderID
	syncSem       chan struct{}
	debounce      map[string]*time.Timer
	debounceStart map[string]time.Time // first event in the current debounce window
	pending       map[string]struct{}
	baselines     map[string]map[string]ManifestEntry // folderID -> relPath -> ManifestEntry
	wg            stdsync.WaitGroup
}

// NewManager creates a watch-folder Manager. It does not spawn watchers until Start.
func NewManager(deps ManagerDependencies) *Manager {
	if deps.DebounceWindow <= 0 {
		deps.DebounceWindow = DefaultDebounceWindow
	}
	return &Manager{
		deps:          deps,
		echo:          NewEchoGuard(),
		hashCache:     NewHashCache(),
		watchDirs:     make(map[string]string),
		syncSem:       make(chan struct{}, 1), // bounded single background worker so manual transfers are never starved
		debounce:      make(map[string]*time.Timer),
		debounceStart: make(map[string]time.Time),
		pending:       make(map[string]struct{}),
		baselines:     make(map[string]map[string]ManifestEntry),
	}
}

// Start initializes fsnotify watching for all enabled, unpaused watch folders.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return nil
	}
	if m.deps.Store == nil {
		m.mu.Unlock()
		return nil
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		m.mu.Unlock()
		return err
	}
	runCtx, cancel := context.WithCancel(ctx)
	m.watcher = w
	m.cancel = cancel
	m.running = true
	m.mu.Unlock()

	m.ReloadWatchers()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.eventLoop(runCtx, w)
	}()
	return nil
}

// Stop shuts down watchers and pending debounce timers cleanly.
func (m *Manager) Stop() {
	m.mu.Lock()
	if !m.running {
		m.mu.Unlock()
		return
	}
	m.running = false
	cancel := m.cancel
	w := m.watcher
	for k, t := range m.debounce {
		t.Stop()
		delete(m.debounce, k)
	}
	m.debounceStart = make(map[string]time.Time)
	m.pending = make(map[string]struct{})
	m.watchDirs = make(map[string]string)
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if w != nil {
		_ = w.Close()
	}
	m.wg.Wait()
}

// ReloadWatchers reconciles fsnotify watches against the FolderStore without
// touching files or adding watches for disabled/paused folders.
func (m *Manager) ReloadWatchers() {
	m.mu.Lock()
	w := m.watcher
	running := m.running
	m.mu.Unlock()
	if !running || w == nil || m.deps.Store == nil {
		return
	}

	desired := make(map[string]string)
	for _, wf := range m.deps.Store.List() {
		if !wf.Enabled || wf.Paused {
			continue
		}
		root, err := CanonicalizeRoot(wf.LocalPath)
		if err != nil {
			continue
		}
		count := 0
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || !d.IsDir() {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 || IsIgnoredSyncName(d.Name()) {
				return filepath.SkipDir
			}
			if count >= MaxWatchedDirsPerFolder {
				return filepath.SkipDir
			}
			desired[p] = wf.ID
			count++
			return nil
		})
	}

	m.mu.Lock()
	for dir := range m.watchDirs {
		if _, keep := desired[dir]; !keep {
			_ = w.Remove(dir)
			delete(m.watchDirs, dir)
		}
	}
	for dir, fid := range desired {
		if _, exists := m.watchDirs[dir]; !exists {
			if err := w.Add(dir); err == nil {
				m.watchDirs[dir] = fid
			}
		}
	}
	m.mu.Unlock()
}

func (m *Manager) eventLoop(ctx context.Context, w *fsnotify.Watcher) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-w.Events:
			if !ok {
				return
			}
			m.handleFSEvent(ctx, ev)
		case _, ok := <-w.Errors:
			if !ok {
				return
			}
		}
	}
}

func (m *Manager) handleFSEvent(ctx context.Context, ev fsnotify.Event) {
	base := filepath.Base(ev.Name)
	if IsIgnoredSyncName(base) {
		return
	}
	folderID := m.folderIDForPath(ev.Name)
	if folderID == "" {
		return
	}
	wf, ok := m.deps.Store.Get(folderID)
	if !ok || !wf.Enabled || wf.Paused {
		return
	}

	// Watch newly created subdirectories inside confined root (non-symlink).
	if ev.Has(fsnotify.Create) {
		if info, err := os.Lstat(ev.Name); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			m.ReloadWatchers()
		}
	}

	m.mu.Lock()
	if len(m.pending) >= maxDebounceQueue {
		m.mu.Unlock()
		return
	}
	m.pending[folderID] = struct{}{}
	now := time.Now()
	delay := m.deps.DebounceWindow
	// A folder under continuous writes must still sync eventually. Bound the
	// total debounce window from the first event instead of restarting the
	// full timer on every event.
	if start, exists := m.debounceStart[folderID]; exists {
		elapsed := now.Sub(start)
		maxWait := m.deps.DebounceWindow * 4
		if elapsed >= maxWait {
			delay = time.Millisecond
		} else {
			delay = maxWait - elapsed
		}
	} else {
		m.debounceStart[folderID] = now
	}
	if t, exists := m.debounce[folderID]; exists {
		t.Stop()
	}
	m.debounce[folderID] = time.AfterFunc(delay, func() {
		m.mu.Lock()
		delete(m.debounce, folderID)
		delete(m.debounceStart, folderID)
		delete(m.pending, folderID)
		m.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		_, _ = m.SyncFolderNow(ctx, folderID)
	})
	m.mu.Unlock()
}

func (m *Manager) folderIDForPath(targetPath string) string {
	abs, err := filepath.Abs(targetPath)
	if err != nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cur := filepath.Clean(abs)
	for {
		if fid, ok := m.watchDirs[cur]; ok {
			return fid
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

// EchoGuard returns the Manager's loop-prevention echo cache.
func (m *Manager) EchoGuard() *EchoGuard {
	return m.echo
}

// RecordIncomingSync registers a file written via incoming sync so the local
// fsnotify watcher suppresses echo sync back to the sender.
func (m *Manager) RecordIncomingSync(folderID, relPath, sha256Hex string) {
	m.echo.Record(folderID, relPath, sha256Hex)
}

// ValidateTrustedSyncPeer ensures the remote peer is enrolled in devices.Store
// and explicitly configured with AutoApprove == true.
func (m *Manager) ValidateTrustedSyncPeer(peerDeviceID string) (devices.Device, error) {
	if m.deps.Devices == nil {
		return devices.Device{}, ErrUntrustedPeer
	}
	dev, ok := m.deps.Devices.Get(strings.TrimSpace(peerDeviceID))
	if !ok || !dev.AutoApprove {
		return devices.Device{}, ErrUntrustedPeer
	}
	return dev, nil
}

// HandleIncomingDiff serves POST /api/sync/diff on the receiving desktop host.
// It enforces trusted-device + AutoApprove authorization, watch-folder matching,
// strict root confinement, SHA-256 comparison, and deletion protection.
func (m *Manager) HandleIncomingDiff(ctx context.Context, peerDeviceID string, req DiffRequest) (DiffResponse, error) {
	if m.deps.Store == nil {
		return DiffResponse{}, ErrFolderNotFound
	}
	if _, err := m.ValidateTrustedSyncPeer(peerDeviceID); err != nil {
		return DiffResponse{}, err
	}

	wf, ok := m.findFolderForPeer(req.FolderID, req.FolderName, peerDeviceID)
	if !ok {
		return DiffResponse{}, ErrFolderNotFound
	}
	if !wf.Enabled || wf.Paused {
		return DiffResponse{}, ErrFolderPaused
	}

	localManifest, err := BuildManifest(ctx, wf.ID, wf.LocalPath, m.hashCache)
	if err != nil {
		return DiffResponse{}, err
	}

	// Enforce local authorization on deletions: never honor remote delete unless
	// BOTH the local folder policy AND the request explicitly authorize two-way deletes.
	effectiveReq := req
	effectiveReq.Direction = wf.Direction
	effectiveReq.TwoWayDeleteAuthorized = wf.Direction == DirectionTwoWay && wf.TwoWayDeleteAuthorized && req.TwoWayDeleteAuthorized

	policy := transfer.NormalizeConflictPolicy(wf.ConflictPolicy)
	diff := ComputeDiff(localManifest, effectiveReq, policy)

	if effectiveReq.TwoWayDeleteAuthorized {
		root, rerr := CanonicalizeRoot(wf.LocalPath)
		if rerr == nil {
			for _, it := range diff.Items {
				if it.Action == ActionDelete {
					if target, cerr := ConfinePath(root, it.RelativePath); cerr == nil {
						if info, lerr := os.Lstat(target); lerr == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
							_ = os.Remove(target)
							m.echo.Record(wf.ID, it.RelativePath, "")
						}
					}
				}
			}
		}
	}

	return diff, nil
}

// ResolveAuthorizedFolderForPeer validates that peerDeviceID is a trusted
// auto-approve device and owns an active watch folder matching folderID.
func (m *Manager) ResolveAuthorizedFolderForPeer(folderID, peerDeviceID string) (WatchFolder, error) {
	if m.deps.Store == nil {
		return WatchFolder{}, ErrFolderNotFound
	}
	if _, err := m.ValidateTrustedSyncPeer(peerDeviceID); err != nil {
		return WatchFolder{}, err
	}
	wf, ok := m.deps.Store.Get(folderID)
	if !ok || !strings.EqualFold(wf.PeerDeviceID, peerDeviceID) {
		return WatchFolder{}, ErrFolderNotFound
	}
	if !wf.Enabled || wf.Paused {
		return WatchFolder{}, ErrFolderPaused
	}
	return wf, nil
}

func (m *Manager) findFolderForPeer(folderID, folderName, peerDeviceID string) (WatchFolder, bool) {
	if folderID != "" {
		if wf, ok := m.deps.Store.Get(folderID); ok && strings.EqualFold(wf.PeerDeviceID, peerDeviceID) {
			return wf, true
		}
	}
	for _, wf := range m.deps.Store.List() {
		if !strings.EqualFold(wf.PeerDeviceID, peerDeviceID) {
			continue
		}
		if folderName != "" && strings.EqualFold(wf.Name, folderName) {
			return wf, true
		}
	}
	return WatchFolder{}, false
}

// SyncFolderNow runs one bounded incremental synchronization pass for folderID
// using the existing TLS 1.3 + Ed25519 + resumable client transfer engine.
func (m *Manager) SyncFolderNow(ctx context.Context, folderID string) (WatchFolder, error) {
	if m.deps.Store == nil {
		return WatchFolder{}, ErrFolderNotFound
	}
	wf, ok := m.deps.Store.Get(folderID)
	if !ok {
		return WatchFolder{}, ErrFolderNotFound
	}
	if !wf.Enabled || wf.Paused {
		return wf, ErrFolderPaused
	}
	dev, err := m.ValidateTrustedSyncPeer(wf.PeerDeviceID)
	if err != nil {
		_, _ = m.deps.Store.Update(folderID, func(w *WatchFolder) error {
			w.State = StateError
			w.LastError = err.Error()
			return nil
		})
		m.notifyUpdated()
		return wf, err
	}

	// Acquire bounded single sync slot; yield if manual transfers are active.
	select {
	case m.syncSem <- struct{}{}:
	case <-ctx.Done():
		return wf, ctx.Err()
	}
	defer func() { <-m.syncSem }()

	if m.deps.ActiveManualTransfers != nil && m.deps.ActiveManualTransfers() > 0 {
		select {
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
			return wf, ctx.Err()
		}
	}

	// Brief partial-write settle delay.
	select {
	case <-time.After(partialWriteWait):
	case <-ctx.Done():
		return wf, ctx.Err()
	}

	_, _ = m.deps.Store.Update(folderID, func(w *WatchFolder) error {
		w.State = StateScanning
		w.LastError = ""
		return nil
	})
	m.notifyUpdated()

	manifest, err := BuildManifest(ctx, wf.ID, wf.LocalPath, m.hashCache)
	if err != nil {
		_, _ = m.deps.Store.Update(folderID, func(w *WatchFolder) error {
			w.State = StateError
			w.LastError = err.Error()
			return nil
		})
		m.notifyUpdated()
		return wf, err
	}

	// Filter out entries suppressed by EchoGuard and detect local deletions vs prior baseline.
	currentMap := make(map[string]ManifestEntry, len(manifest.Entries))
	filteredEntries := make([]ManifestEntry, 0, len(manifest.Entries))
	for _, e := range manifest.Entries {
		currentMap[e.RelativePath] = e
		if m.echo.ShouldSuppress(wf.ID, e.RelativePath, e.SHA256) {
			continue
		}
		filteredEntries = append(filteredEntries, e)
	}

	if wf.Direction == DirectionTwoWay && wf.TwoWayDeleteAuthorized {
		m.mu.Lock()
		prevBase := m.baselines[wf.ID]
		m.mu.Unlock()
		for rel := range prevBase {
			if _, exists := currentMap[rel]; !exists && !m.echo.ShouldSuppress(wf.ID, rel, "") {
				filteredEntries = append(filteredEntries, ManifestEntry{
					RelativePath: rel,
					Deleted:      true,
				})
			}
		}
	}

	peerAddr := wf.PeerAddress
	if peerAddr == "" && m.deps.ResolvePeerAddress != nil {
		peerAddr = m.deps.ResolvePeerAddress(wf.PeerDeviceID)
	}
	if peerAddr == "" {
		err := errors.New("sync: peer address unavailable")
		_, _ = m.deps.Store.Update(folderID, func(w *WatchFolder) error {
			w.State = StateError
			w.LastError = err.Error()
			return nil
		})
		m.notifyUpdated()
		return wf, err
	}
	if m.deps.Transport == nil {
		return wf, errors.New("sync: peer transport unavailable")
	}
	peerSess, err := m.deps.Transport.Connect(ctx, dev.ID, dev.PublicKey, peerAddr)
	if err != nil {
		_, _ = m.deps.Store.Update(folderID, func(w *WatchFolder) error {
			w.State = StateError
			w.LastError = err.Error()
			return nil
		})
		m.notifyUpdated()
		return wf, err
	}

	diffReq := DiffRequest{
		FolderID:               wf.ID,
		FolderName:             wf.Name,
		Direction:              wf.Direction,
		TwoWayDeleteAuthorized: wf.TwoWayDeleteAuthorized,
		Entries:                filteredEntries,
	}
	diffResp, err := peerSess.PostDiff(ctx, diffReq)
	if err != nil {
		_, _ = m.deps.Store.Update(folderID, func(w *WatchFolder) error {
			w.State = StateError
			w.LastError = err.Error()
			return nil
		})
		m.notifyUpdated()
		return wf, err
	}

	_, _ = m.deps.Store.Update(folderID, func(w *WatchFolder) error {
		w.State = StateSyncing
		return nil
	})
	m.notifyUpdated()

	syncedCount := 0
	var uploadItems []DiffItem
	var pullItems []DiffItem
	for _, it := range diffResp.Items {
		switch it.Action {
		case ActionUpload, ActionConflict:
			uploadItems = append(uploadItems, it)
		case ActionPull:
			pullItems = append(pullItems, it)
		}
	}

	if len(uploadItems) > 0 && wf.Direction != DirectionOneWayReceive {
		n, uerr := m.uploadDiffItems(ctx, peerSess, wf, currentMap, uploadItems)
		syncedCount += n
		if uerr != nil {
			_, _ = m.deps.Store.Update(folderID, func(w *WatchFolder) error {
				w.State = StateError
				w.LastError = uerr.Error()
				w.FilesSynced += syncedCount
				return nil
			})
			m.notifyUpdated()
			return wf, uerr
		}
	}

	if len(pullItems) > 0 && (wf.Direction == DirectionTwoWay || wf.Direction == DirectionOneWayReceive) {
		n, perr := m.pullDiffItems(ctx, peerSess, wf, pullItems)
		syncedCount += n
		if perr != nil {
			_, _ = m.deps.Store.Update(folderID, func(w *WatchFolder) error {
				w.State = StateError
				w.LastError = perr.Error()
				w.FilesSynced += syncedCount
				return nil
			})
			m.notifyUpdated()
			return wf, perr
		}
	}

	m.mu.Lock()
	m.baselines[wf.ID] = currentMap
	m.mu.Unlock()

	updated, err := m.deps.Store.Update(folderID, func(w *WatchFolder) error {
		if !w.Enabled {
			w.State = StateDisabled
		} else if w.Paused {
			w.State = StatePaused
		} else {
			w.State = StateIdle
		}
		w.LastError = ""
		w.LastSyncAt = time.Now().UTC()
		w.FilesSynced += syncedCount
		return nil
	})
	m.notifyUpdated()
	return updated, err
}

func (m *Manager) uploadDiffItems(
	ctx context.Context,
	peerSess PeerSession,
	wf WatchFolder,
	currentMap map[string]ManifestEntry,
	items []DiffItem,
) (int, error) {
	root, err := CanonicalizeRoot(wf.LocalPath)
	if err != nil {
		return 0, err
	}

	files := make([]UploadFileSpec, 0, len(items))
	for _, it := range items {
		ent, ok := currentMap[it.RelativePath]
		if !ok {
			continue
		}
		fullPath, cerr := ConfinePath(root, it.RelativePath)
		if cerr != nil {
			continue
		}
		files = append(files, UploadFileSpec{
			RelativePath: it.RelativePath,
			FullPath:     fullPath,
			Size:         ent.Size,
			ModTimeMs:    ent.ModTimeMs,
			SHA256:       ent.SHA256,
		})
	}
	if len(files) == 0 {
		return 0, nil
	}
	return peerSess.UploadFiles(ctx, wf.ID, wf.Name, files, func() bool {
		return m.deps.ActiveManualTransfers != nil && m.deps.ActiveManualTransfers() > 0
	})
}

func (m *Manager) pullDiffItems(
	ctx context.Context,
	peerSess PeerSession,
	wf WatchFolder,
	items []DiffItem,
) (int, error) {
	root, err := CanonicalizeRoot(wf.LocalPath)
	if err != nil {
		return 0, err
	}
	pulled := 0
	for _, it := range items {
		if _, cerr := ConfinePath(root, it.RelativePath); cerr != nil {
			continue
		}
		err := peerSess.PullFile(ctx, wf.ID, it.RelativePath, root, it.LocalModTimeMs, it.LocalSHA256, func(sha string) {
			m.echo.Record(wf.ID, it.RelativePath, sha)
		})
		if err != nil {
			return pulled, err
		}
		pulled++
	}
	return pulled, nil
}

func (m *Manager) notifyUpdated() {
	if m.deps.OnUpdated != nil && m.deps.Store != nil {
		m.deps.OnUpdated(m.deps.Store.List())
	}
}
