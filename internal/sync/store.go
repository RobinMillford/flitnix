package sync

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	stdsync "sync"
	"time"

	"github.com/itsyamin/flitnix/internal/transfer"
)

// FolderStore manages thread-safe atomic persistence of approved WatchFolders.
type FolderStore struct {
	mu       stdsync.RWMutex
	filePath string
	folders  map[string]*WatchFolder
}

// NewFolderStore loads watch folders from filePath or initializes an empty store.
func NewFolderStore(filePath string) (*FolderStore, error) {
	s := &FolderStore{
		filePath: filePath,
		folders:  make(map[string]*WatchFolder),
	}
	if filePath != "" {
		if err := os.MkdirAll(filepath.Dir(filePath), 0o700); err != nil {
			return nil, fmt.Errorf("sync: create store dir: %w", err)
		}
		if data, err := os.ReadFile(filePath); err == nil && len(data) > 0 {
			var list []WatchFolder
			if err := json.Unmarshal(data, &list); err == nil {
				for _, wf := range list {
					cp := wf
					cp.Direction = NormalizeDirection(cp.Direction)
					cp.ConflictPolicy = string(transfer.NormalizeConflictPolicy(cp.ConflictPolicy))
					if !cp.Enabled {
						cp.State = StateDisabled
					} else if cp.Paused {
						cp.State = StatePaused
					} else {
						cp.State = StateIdle
					}
					s.folders[cp.ID] = &cp
				}
			}
		}
	}
	return s, nil
}

func newFolderID() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return "wf-" + hex.EncodeToString(raw[:])
}

// Add validates and registers an explicit WatchFolder root.
func (s *FolderStore) Add(wf WatchFolder) (WatchFolder, error) {
	canonical, err := CanonicalizeRoot(wf.LocalPath)
	if err != nil {
		return WatchFolder{}, err
	}
	peerID := strings.TrimSpace(wf.PeerDeviceID)
	if peerID == "" {
		return WatchFolder{}, ErrUntrustedPeer
	}

	name := strings.TrimSpace(wf.Name)
	if name == "" {
		name = filepath.Base(canonical)
	}
	if len(name) > 80 {
		name = name[:80]
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.folders) >= MaxWatchFolders {
		return WatchFolder{}, ErrTooManyWatchFolders
	}
	for _, existing := range s.folders {
		if existing.LocalPath == canonical && strings.EqualFold(existing.PeerDeviceID, peerID) {
			return WatchFolder{}, fmt.Errorf("sync: watch folder %q already configured for this peer", canonical)
		}
	}

	if wf.ID == "" {
		wf.ID = newFolderID()
	}
	wf.Name = name
	wf.LocalPath = canonical
	wf.PeerDeviceID = peerID
	wf.PeerAddress = strings.TrimSpace(wf.PeerAddress)
	wf.Direction = NormalizeDirection(wf.Direction)
	wf.ConflictPolicy = string(transfer.NormalizeConflictPolicy(wf.ConflictPolicy))
	if wf.Direction != DirectionTwoWay {
		wf.TwoWayDeleteAuthorized = false
	}
	if wf.CreatedAt.IsZero() {
		wf.CreatedAt = time.Now().UTC()
	}
	if !wf.Enabled {
		wf.State = StateDisabled
	} else if wf.Paused {
		wf.State = StatePaused
	} else {
		wf.State = StateIdle
	}

	cp := wf
	s.folders[cp.ID] = &cp
	if err := s.saveLocked(); err != nil {
		delete(s.folders, cp.ID)
		return WatchFolder{}, err
	}
	return cp, nil
}

// Get returns a copy of the WatchFolder matching id.
func (s *FolderStore) Get(id string) (WatchFolder, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	wf, ok := s.folders[id]
	if !ok {
		return WatchFolder{}, false
	}
	return *wf, true
}

// List returns all configured watch folders sorted by creation time.
func (s *FolderStore) List() []WatchFolder {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]WatchFolder, 0, len(s.folders))
	for _, wf := range s.folders {
		out = append(out, *wf)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// Update applies a mutation function atomically and persists to disk.
func (s *FolderStore) Update(id string, fn func(*WatchFolder) error) (WatchFolder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wf, ok := s.folders[id]
	if !ok {
		return WatchFolder{}, ErrFolderNotFound
	}
	prev := *wf
	if err := fn(wf); err != nil {
		*wf = prev
		return WatchFolder{}, err
	}
	wf.Direction = NormalizeDirection(wf.Direction)
	if wf.Direction != DirectionTwoWay {
		wf.TwoWayDeleteAuthorized = false
	}
	if !wf.Enabled {
		wf.State = StateDisabled
	} else if wf.Paused {
		wf.State = StatePaused
	} else if wf.State == StateDisabled || wf.State == StatePaused || wf.State == "" {
		wf.State = StateIdle
	}
	if err := s.saveLocked(); err != nil {
		*wf = prev
		return WatchFolder{}, err
	}
	return *wf, nil
}

// Remove deletes a watch folder configuration without touching files on disk.
func (s *FolderStore) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.folders[id]
	if !ok {
		return ErrFolderNotFound
	}
	delete(s.folders, id)
	if err := s.saveLocked(); err != nil {
		s.folders[id] = prev
		return err
	}
	return nil
}

func (s *FolderStore) saveLocked() error {
	if s.filePath == "" {
		return nil
	}
	list := make([]WatchFolder, 0, len(s.folders))
	for _, wf := range s.folders {
		list = append(list, *wf)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.filePath)
}
