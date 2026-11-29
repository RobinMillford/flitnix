package schedule

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/itsyamin/flitnix/internal/secfile"
)

const (
	StateScheduled = "scheduled"
	StateRunning   = "running"
	StateCompleted = "completed"
	StateFailed    = "failed"
	StateCanceled  = "canceled"
)

var (
	ErrJobNotFound        = errors.New("schedule: job not found")
	ErrInvalidScheduleReq = errors.New("schedule: invalid scheduled transfer request")
	ErrInvalidState       = errors.New("schedule: job cannot transition from current state")
)

// ScheduledTransfer persists one future desktop-to-desktop transfer job.
type ScheduledTransfer struct {
	ID             string    `json:"id"`
	PeerHostID     string    `json:"peerHostId,omitempty"`
	PeerName       string    `json:"peerName"`
	Address        string    `json:"address"`
	Port           int       `json:"port,omitempty"`
	ExpectedPubKey string    `json:"expectedPubKey,omitempty"`
	ShortCode      string    `json:"shortCode,omitempty"`
	PairingToken   string    `json:"pairingToken,omitempty"`
	Paths          []string  `json:"paths"`
	ScheduledAt    time.Time `json:"scheduledAt"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
	State          string    `json:"state"`
	Error          string    `json:"error,omitempty"`
	TransferJobID  string    `json:"transferJobId,omitempty"`
}

// Store persists scheduled transfer jobs locally under dataDir without cloud
// dependencies. All mutations serialize under mu and save atomically.
type Store struct {
	mu       sync.Mutex
	filePath string
	now      func() time.Time
	jobs     map[string]*ScheduledTransfer
}

func newOpaqueID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "sched_" + hex.EncodeToString(b[:]), nil
}

// NewStore opens or initializes scheduled_transfers.json inside dataDir.
// Any jobs left "running" when the app closed are reset to "scheduled" if still
// valid or "failed" cleanly so restarts stay consistent.
func NewStore(dataDir string, now func() time.Time) (*Store, error) {
	if now == nil {
		now = time.Now
	}
	var fp string
	if strings.TrimSpace(dataDir) != "" {
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			return nil, fmt.Errorf("schedule: create dir: %w", err)
		}
		_ = secfile.ProtectDir(dataDir)
		fp = filepath.Join(dataDir, "scheduled_transfers.json")
	}
	s := &Store{
		filePath: fp,
		now:      now,
		jobs:     make(map[string]*ScheduledTransfer),
	}
	if err := s.loadLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) loadLocked() error {
	if s.filePath == "" {
		return nil
	}
	data, err := os.ReadFile(s.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("schedule: read state: %w", err)
	}
	if len(data) == 0 {
		return nil
	}
	var list []ScheduledTransfer
	if err := json.Unmarshal(data, &list); err != nil {
		return fmt.Errorf("schedule: decode state: %w", err)
	}
	for _, j := range list {
		copyJob := j
		if copyJob.State == StateRunning {
			copyJob.State = StateFailed
			copyJob.Error = "interrupted by application restart before completion"
			copyJob.UpdatedAt = s.now().UTC()
		}
		s.jobs[copyJob.ID] = &copyJob
	}
	return nil
}

func (s *Store) persistLocked() error {
	if s.filePath == "" {
		return nil
	}
	list := s.sortedCopyLocked()
	payload, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, payload, 0o600); err != nil {
		return fmt.Errorf("schedule: write temp state: %w", err)
	}
	_ = secfile.ProtectFile(tmp)
	if err := os.Rename(tmp, s.filePath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("schedule: commit state: %w", err)
	}
	return nil
}

func (s *Store) sortedCopyLocked() []ScheduledTransfer {
	out := make([]ScheduledTransfer, 0, len(s.jobs))
	for _, j := range s.jobs {
		cp := *j
		cp.Paths = append([]string(nil), j.Paths...)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ScheduledAt.Equal(out[j].ScheduledAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ScheduledAt.Before(out[j].ScheduledAt)
	})
	return out
}

// Schedule adds a new scheduled desktop-to-desktop transfer and persists it.
func (s *Store) Schedule(req ScheduledTransfer) (ScheduledTransfer, error) {
	addr := strings.TrimSpace(req.Address)
	if addr == "" || len(req.Paths) == 0 || req.ScheduledAt.IsZero() {
		return ScheduledTransfer{}, ErrInvalidScheduleReq
	}
	cleanedPaths := make([]string, 0, len(req.Paths))
	for _, p := range req.Paths {
		cp := strings.TrimSpace(p)
		if cp != "" {
			cleanedPaths = append(cleanedPaths, filepath.Clean(cp))
		}
	}
	if len(cleanedPaths) == 0 {
		return ScheduledTransfer{}, ErrInvalidScheduleReq
	}
	id, err := newOpaqueID()
	if err != nil {
		return ScheduledTransfer{}, err
	}
	now := s.now().UTC()
	peerName := strings.TrimSpace(req.PeerName)
	if peerName == "" {
		peerName = addr
	}
	job := ScheduledTransfer{
		ID:             id,
		PeerHostID:     strings.TrimSpace(req.PeerHostID),
		PeerName:       peerName,
		Address:        addr,
		Port:           req.Port,
		ExpectedPubKey: strings.TrimSpace(req.ExpectedPubKey),
		ShortCode:      strings.TrimSpace(req.ShortCode),
		PairingToken:   strings.TrimSpace(req.PairingToken),
		Paths:          cleanedPaths,
		ScheduledAt:    req.ScheduledAt.UTC(),
		CreatedAt:      now,
		UpdatedAt:      now,
		State:          StateScheduled,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs[id] = &job
	if err := s.persistLocked(); err != nil {
		delete(s.jobs, id)
		return ScheduledTransfer{}, err
	}
	cp := job
	cp.Paths = append([]string(nil), job.Paths...)
	return cp, nil
}

// List returns all persisted scheduled transfer jobs sorted by ScheduledAt.
func (s *Store) List() []ScheduledTransfer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sortedCopyLocked()
}

// Get returns a single scheduled transfer job by ID.
func (s *Store) Get(id string) (ScheduledTransfer, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return ScheduledTransfer{}, false
	}
	cp := *j
	cp.Paths = append([]string(nil), j.Paths...)
	return cp, true
}

// Reschedule updates the execution timestamp of a scheduled or failed job.
func (s *Store) Reschedule(id string, nextAt time.Time) (ScheduledTransfer, error) {
	if nextAt.IsZero() {
		return ScheduledTransfer{}, ErrInvalidScheduleReq
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return ScheduledTransfer{}, ErrJobNotFound
	}
	if j.State != StateScheduled && j.State != StateFailed && j.State != StateCanceled {
		return ScheduledTransfer{}, ErrInvalidState
	}
	prevTime := j.ScheduledAt
	prevState := j.State
	prevErr := j.Error
	j.ScheduledAt = nextAt.UTC()
	j.State = StateScheduled
	j.Error = ""
	j.UpdatedAt = s.now().UTC()
	if err := s.persistLocked(); err != nil {
		j.ScheduledAt = prevTime
		j.State = prevState
		j.Error = prevErr
		return ScheduledTransfer{}, err
	}
	cp := *j
	cp.Paths = append([]string(nil), j.Paths...)
	return cp, nil
}

// Cancel marks a scheduled job canceled without deleting history immediately.
func (s *Store) Cancel(id string) (ScheduledTransfer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return ScheduledTransfer{}, ErrJobNotFound
	}
	if j.State != StateScheduled {
		return ScheduledTransfer{}, ErrInvalidState
	}
	prevState := j.State
	j.State = StateCanceled
	j.UpdatedAt = s.now().UTC()
	if err := s.persistLocked(); err != nil {
		j.State = prevState
		return ScheduledTransfer{}, err
	}
	cp := *j
	cp.Paths = append([]string(nil), j.Paths...)
	return cp, nil
}

// Delete removes a non-running job from the persistent schedule list.
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return ErrJobNotFound
	}
	if j.State == StateRunning {
		return ErrInvalidState
	}
	backup := *j
	delete(s.jobs, id)
	if err := s.persistLocked(); err != nil {
		s.jobs[id] = &backup
		return err
	}
	return nil
}

// ClaimDue atomically transitions scheduled jobs whose ScheduledAt <= now to StateRunning.
func (s *Store) ClaimDue(limit int) []ScheduledTransfer {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now().UTC()
	var due []*ScheduledTransfer
	for _, j := range s.jobs {
		if j.State == StateScheduled && !j.ScheduledAt.After(now) {
			due = append(due, j)
		}
	}
	if len(due) == 0 {
		return nil
	}
	sort.Slice(due, func(i, k int) bool {
		return due[i].ScheduledAt.Before(due[k].ScheduledAt)
	})
	if limit > 0 && len(due) > limit {
		due = due[:limit]
	}
	claimed := make([]ScheduledTransfer, 0, len(due))
	for _, j := range due {
		j.State = StateRunning
		j.UpdatedAt = now
		cp := *j
		cp.Paths = append([]string(nil), j.Paths...)
		claimed = append(claimed, cp)
	}
	_ = s.persistLocked()
	return claimed
}

// MarkDispatched records the peer transfer job ID for a running scheduled job.
// The job stays running until the transfer itself reaches a terminal state.
func (s *Store) MarkDispatched(id, transferJobID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return ErrJobNotFound
	}
	if j.State != StateRunning {
		return ErrInvalidState
	}
	j.TransferJobID = transferJobID
	j.UpdatedAt = s.now().UTC()
	return s.persistLocked()
}

// MarkOutcome records final completion or failure for a running scheduled job.
func (s *Store) MarkOutcome(id, transferJobID, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	j, ok := s.jobs[id]
	if !ok {
		return ErrJobNotFound
	}
	j.UpdatedAt = s.now().UTC()
	if transferJobID != "" {
		j.TransferJobID = transferJobID
	}
	if errMsg != "" {
		j.State = StateFailed
		j.Error = errMsg
	} else {
		j.State = StateCompleted
		j.Error = ""
	}
	return s.persistLocked()
}
