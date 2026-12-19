package transfer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

var (
	ErrCoordinatorClosed = errors.New("transfer: batch coordinator is closed")
	ErrSessionClosed     = errors.New("transfer: session is closed")
	ErrBatchNotFound     = errors.New("transfer: batch not found")
	ErrItemNotFound      = errors.New("transfer: item not found")
	ErrQueuePaused       = errors.New("transfer: session queue is paused")
	ErrNoEligibleItem    = errors.New("transfer: no eligible item")
	ErrLeaseInvalid      = errors.New("transfer: invalid or stale item lease")
	ErrInvalidTransition = errors.New("transfer: invalid batch transition")
	ErrProgressInvalid   = errors.New("transfer: invalid item progress")

	// ErrDurableState means a lifecycle transition could not be committed to
	// the durable coordinator journal. The operation that needed durability
	// must not be reported as successful, and every later mutating operation
	// fails the same way until the process is restarted from durable state.
	ErrDurableState = errors.New("transfer: durable lifecycle state unavailable")
)

// LifecycleEventKind names one durable coordinator transition.
type LifecycleEventKind string

const (
	LifecycleBatchDeclared    LifecycleEventKind = "BatchDeclared"
	LifecycleApprovalChanged  LifecycleEventKind = "BatchApprovalChanged"
	LifecycleItemTransition   LifecycleEventKind = "ItemTransition"
	LifecycleUploadAllocated  LifecycleEventKind = "UploadAllocated"
	LifecycleBatchStateChange LifecycleEventKind = "BatchStateChanged"
	LifecycleSessionClosed    LifecycleEventKind = "SessionClosed"
)

// LifecycleEvent is one coordinator transition handed to the configured
// persist hook. Payloads are deliberately bounded: a batch record is carried
// only once, at declaration, and item transitions carry only the item.
// Runtime-only state (leases, cancellation callbacks, mutexes) is never part
// of an event.
type LifecycleEvent struct {
	Kind LifecycleEventKind

	// Batch is the complete record, set only for LifecycleBatchDeclared.
	Batch *TransferBatch

	BatchID string

	// Item is the transitioned item, set for LifecycleItemTransition.
	Item *TransferItem

	// ItemID and ContentID are set for LifecycleUploadAllocated.
	ItemID    string
	ContentID string

	// ApprovalState is set for LifecycleApprovalChanged.
	ApprovalState ApprovalState

	// BatchState, Error, CompletedAt and Transferred describe a batch-level
	// transition and are set for LifecycleApprovalChanged, for an item
	// transition that also changed the batch, and for
	// LifecycleBatchStateChange.
	BatchState  BatchState
	Error       string
	CompletedAt time.Time
	Transferred int64

	// Batches carries the affected batch records for LifecycleSessionClosed.
	Batches []TransferBatch
}

const (
	ConcurrencyAuto   = "auto"
	ConcurrencyManual = "manual"

	SmallFileThresholdBytes  int64 = 10 << 20  // 10 MiB
	LargeFileThresholdBytes  int64 = 100 << 20 // 100 MiB
	DefaultConcurrentStreams int   = 4
	MaxConcurrentStreamsCap  int   = 4
)

// CoordinatorConfig configures the in-memory batch coordinator.
type CoordinatorConfig struct {
	// Now is injectable so lifecycle timestamps can be deterministic in tests.
	// A nil clock uses time.Now.
	Now func() time.Time

	OnChange func(CoordinatorState)

	// ConcurrencyMode controls adaptive transfer parallelism ("auto" default or "manual").
	ConcurrencyMode string

	// MaxConcurrentStreams sets the upper stream limit (1..4; defaults to 4).
	MaxConcurrentStreams int
}

type CoordinatorState struct {
	Batches []TransferBatch
}

// TransferLease identifies one exclusive ownership claim for an item.
// LeaseID changes for every retry, so an obsolete stream cannot complete a
// later attempt of the same item.
type TransferLease struct {
	LeaseID      string
	BatchID      string
	ItemID       string
	Sequence     int
	DeclaredSize int64
	Item         ItemView
}

// QueueSnapshot is an immutable session-scoped queue projection.
type QueueSnapshot struct {
	Closed          bool
	Paused          bool
	ActiveLeaseID   string
	ActiveLeaseIDs  []string
	ActiveCount     int
	ConcurrencyMode string
	MaxConcurrency  int
	Batches         []BatchView
}

type coordinatorSession struct {
	closed  bool
	paused  bool
	active  map[string]*activeLease
	batches []string
}

type activeLease struct {
	TransferLease
	cancel     context.CancelFunc
	publishing bool
}

type coordinatorBatch struct {
	batch TransferBatch
}

// Coordinator owns in-memory batch state. It does not perform file or network
// I/O and is independent of Wails, HTTP, the frontend, and the OS.
type Coordinator struct {
	mu                   sync.Mutex
	now                  func() time.Time
	onChange             func(CoordinatorState)
	persist              func(LifecycleEvent) error
	closed               bool
	batches              map[string]*coordinatorBatch
	sessions             map[string]*coordinatorSession
	concurrencyMode      string
	maxConcurrentStreams int

	// durableErr latches the first failed durable transition so no later
	// mutation can be acknowledged as durable when the journal is suspect.
	durableErr error

	onProgressHook func(sessionKey string, lease TransferLease, transferred int64)
}

func normalizeCoordinatorConcurrency(mode string, streams int) (string, int) {
	switch mode {
	case ConcurrencyManual:
	default:
		mode = ConcurrencyAuto
	}
	if streams <= 0 {
		streams = DefaultConcurrentStreams
	} else if streams > MaxConcurrentStreamsCap {
		streams = MaxConcurrentStreamsCap
	}
	return mode, streams
}

// SetProgressHook registers an optional hook invoked upon every valid UpdateItemProgress call.
func (c *Coordinator) SetProgressHook(fn func(sessionKey string, lease TransferLease, transferred int64)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onProgressHook = fn
}

// NewCoordinator creates an empty in-memory coordinator.
func NewCoordinator(cfg CoordinatorConfig) *Coordinator {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	mode, streams := normalizeCoordinatorConcurrency(cfg.ConcurrencyMode, cfg.MaxConcurrentStreams)

	return &Coordinator{
		now:                  now,
		onChange:             cfg.OnChange,
		batches:              make(map[string]*coordinatorBatch),
		sessions:             make(map[string]*coordinatorSession),
		concurrencyMode:      mode,
		maxConcurrentStreams: streams,
	}
}

// SetConcurrency updates the adaptive concurrency mode and stream cap (1..4).
func (c *Coordinator) SetConcurrency(mode string, streams int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.concurrencyMode, c.maxConcurrentStreams = normalizeCoordinatorConcurrency(mode, streams)
	c.notifyLocked()
}

// ConcurrencyConfig returns the active concurrency mode and stream cap.
func (c *Coordinator) ConcurrencyConfig() (string, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.concurrencyMode, c.maxConcurrentStreams
}

func (c *Coordinator) SetChangeHook(hook func(CoordinatorState)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onChange = hook
}

// SetPersistHook installs the durable lifecycle sink. It must commit the
// event before returning nil; an error is propagated to the operation that
// required durability and permanently latches the coordinator's durable state
// as unavailable. The hook runs under the coordinator mutex, so it must not
// call back into the coordinator.
func (c *Coordinator) SetPersistHook(hook func(LifecycleEvent) error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.persist = hook
}

// DurableError reports the latched durable-transition failure, if any.
func (c *Coordinator) DurableError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.durableErr
}

// commitLocked durably records one transition. Callers must hold c.mu.
//
// A failed commit leaves the in-memory transition applied but the subsystem
// latched: the failed operation returns an error (so it is never acknowledged)
// and every later mutating operation fails the same way, while reads keep
// working. A restart replays the last durable state, which is a valid
// recoverable state.
func (c *Coordinator) commitLocked(ev LifecycleEvent) error {
	if c.durableErr != nil {
		return c.durableErr
	}
	if c.persist == nil {
		return nil
	}
	if err := c.persist(ev); err != nil {
		c.durableErr = fmt.Errorf("%w: %v", ErrDurableState, err)
		return c.durableErr
	}
	return nil
}

// commitBatchLocked records the current batch state.
func (c *Coordinator) commitBatchLocked(batch *coordinatorBatch) error {
	return c.commitLocked(LifecycleEvent{
		Kind: LifecycleBatchStateChange, BatchID: batch.batch.ID,
		BatchState: batch.batch.State, Error: batch.batch.Error,
		CompletedAt: batch.batch.CompletedAt, Transferred: batch.batch.TransferredBytes,
	})
}

func (c *Coordinator) Snapshot() CoordinatorState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapshotLocked()
}

func (c *Coordinator) snapshotLocked() CoordinatorState {
	out := CoordinatorState{Batches: make([]TransferBatch, 0, len(c.batches))}
	for _, batch := range c.batches {
		copyBatch := batch.batch
		copyBatch.Items = append([]TransferItem(nil), batch.batch.Items...)
		out.Batches = append(out.Batches, copyBatch)
	}
	return out
}

func (c *Coordinator) notifyLocked() {
	if c.onChange != nil {
		c.onChange(c.snapshotLocked())
	}
}

// RestoreBatch inserts an already-authorized batch with stable IDs. It is
// used only during trusted startup replay.
func (c *Coordinator) RestoreBatch(batch TransferBatch) error {
	if batch.ID == "" || batch.SessionKey == "" || len(batch.Items) == 0 {
		return ErrInvalidBatch
	}
	if _, err := ValidateManifest(BatchManifest{Direction: batch.Direction, Kind: batch.Kind, RootName: batch.RootName, Items: manifestItems(batch.Items)}); err != nil {
		return err
	}

	// Reconciliation, not resurrection: a fresh process has no live stream, so
	// any item the previous process had leased (or any item still waiting on
	// an approval that durable state proves was granted) becomes eligible
	// again. Its durable bytes are authoritative in resumable metadata, and
	// the client continues from the HEAD offset. Terminal states — canceled,
	// rejected, failed, completed, discarded — are never reopened.
	hasInterrupted := false
	for i := range batch.Items {
		switch batch.Items[i].State {
		case ItemStateTransferring:
			if batch.Items[i].Transferred > 0 {
				batch.Items[i].State = ItemStateInterrupted
				hasInterrupted = true
			} else {
				batch.Items[i].State = ItemStateQueued
			}
		case ItemStateInterrupted:
			hasInterrupted = true
		case ItemStatePending:
			if batch.ApprovalState == ApprovalApproved {
				batch.Items[i].State = ItemStateQueued
			}
		}
	}
	if batch.State == BatchStateTransferring {
		if hasInterrupted {
			batch.State = BatchStateInterrupted
		} else {
			batch.State = BatchStateQueued
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.batches[batch.ID] != nil {
		return ErrInvalidTransition
	}
	session := c.sessionLocked(batch.SessionKey)
	c.batches[batch.ID] = &coordinatorBatch{batch: batch}
	session.batches = append(session.batches, batch.ID)
	return nil
}

// HasBatch reports whether batchID is already loaded in the coordinator.
func (c *Coordinator) HasBatch(batchID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.batches[batchID]
	return ok
}

// ReconcileItemFromStaging updates a restored batch item during startup recovery
// using verified resumable staging metadata (or marks it failed if quarantined).
func (c *Coordinator) ReconcileItemFromStaging(sessionKey, batchID, itemID string, committedBytes int64, paused, quarantined bool, reason string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	batch, ok := c.batches[batchID]
	if !ok || batch.batch.SessionKey != sessionKey {
		return ErrBatchNotFound
	}
	item := findItem(&batch.batch, itemID)
	if item == nil {
		return ErrItemNotFound
	}
	switch item.State {
	case ItemStateCompleted, ItemStateSkipped, ItemStateCanceled, ItemStateRejected, ItemStateFailed, ItemStateDiscarded:
		return nil
	}
	if quarantined {
		item.Transferred = 0
		item.State = ItemStateFailed
		item.Error = "quarantined: " + reason
	} else {
		item.Transferred = committedBytes
		if paused {
			item.State = ItemStatePaused
		} else if committedBytes > 0 {
			item.State = ItemStateInterrupted
			if reason != "" {
				item.Error = reason
			}
		} else {
			item.State = ItemStateQueued
		}
	}
	var total int64
	hasInterrupted := false
	hasPaused := false
	for i := range batch.batch.Items {
		total += batch.batch.Items[i].Transferred
		switch batch.batch.Items[i].State {
		case ItemStateInterrupted:
			hasInterrupted = true
		case ItemStatePaused:
			hasPaused = true
		}
	}
	batch.batch.TransferredBytes = total
	if allItemsTerminal(batch.batch.Items) {
		c.finishBatchLocked(batch)
	} else if hasPaused && !hasInterrupted {
		batch.batch.State = BatchStatePaused
	} else if hasInterrupted {
		batch.batch.State = BatchStateInterrupted
	} else if batch.batch.ApprovalState == ApprovalApproved {
		batch.batch.State = BatchStateQueued
	}
	return nil
}

func manifestItems(items []TransferItem) []ManifestItem {
	out := make([]ManifestItem, len(items))
	for i, item := range items {
		out[i] = ManifestItem{ID: item.ID, Sequence: item.Sequence, RelativePath: item.RelativePath, DisplayName: item.DisplayName, Size: item.DeclaredSize, LastModifiedMs: item.LastModifiedMs, SHA256: item.SHA256}
	}
	return out
}

// CreateBatch validates a manifest, assigns server-owned IDs and appends the
// batch to the owning session's FIFO queue. Phone-originated batches wait for
// explicit approval; desktop-originated batches are already approved.
func (c *Coordinator) CreateBatch(sessionKey string, manifest BatchManifest) (BatchView, error) {
	if sessionKey == "" {
		return BatchView{}, ErrWrongSession
	}
	validated, err := ValidateManifest(manifest)
	if err != nil {
		return BatchView{}, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return BatchView{}, ErrCoordinatorClosed
	}
	session := c.sessionLocked(sessionKey)
	if session.closed {
		return BatchView{}, ErrSessionClosed
	}

	batchID, err := NewOpaqueID()
	if err != nil {
		return BatchView{}, err
	}
	state := BatchStatePending
	approval := ApprovalPending
	itemState := ItemStatePending
	if manifest.Direction == DirectionDesktopToPhone {
		state = BatchStateQueued
		approval = ApprovalApproved
		itemState = ItemStateQueued
	}
	now := c.now()
	batch := TransferBatch{
		ID: batchID, SessionKey: sessionKey, Direction: manifest.Direction,
		Kind: manifest.Kind, RootName: validated.RootName,
		TotalItemCount: len(validated.Items), DeclaredTotalBytes: validated.TotalBytes,
		State: state, ApprovalState: approval, CreatedAt: now,
		ConflictPolicy: NormalizeConflictPolicy(manifest.ConflictPolicy),
	}
	batch.Items = make([]TransferItem, 0, len(validated.Items))
	for sequence, item := range validated.Items {
		itemID, err := NewOpaqueID()
		if err != nil {
			return BatchView{}, err
		}
		batch.Items = append(batch.Items, TransferItem{
			ID: itemID, BatchID: batchID, Sequence: sequence,
			RelativePath: item.RelativePath, DisplayName: item.DisplayName,
			DeclaredSize: item.Size, LastModifiedMs: item.LastModifiedMs,
			State: itemState, SHA256: item.SHA256,
		})
	}
	c.batches[batchID] = &coordinatorBatch{batch: batch}
	session.batches = append(session.batches, batchID)
	c.pruneTerminalLocked(session)
	c.notifyLocked()
	if err := c.commitLocked(LifecycleEvent{Kind: LifecycleBatchDeclared, Batch: &batch}); err != nil {
		return BatchView{}, err
	}
	return batch.View(), nil
}

// terminalBatchHistory bounds how many finished batches a session retains for
// the desktop's history view.
const terminalBatchHistory = 64

// pruneTerminalLocked forgets the oldest finished batches beyond the history
// bound so a long-lived session cannot accumulate unbounded batch records.
// A failed batch that still pauses the queue is not finished and is kept.
func (c *Coordinator) pruneTerminalLocked(session *coordinatorSession) {
	finished := 0
	for _, id := range session.batches {
		if b := c.batches[id]; b != nil && batchFinished(b.batch.State, session.paused) {
			finished++
		}
	}
	if finished <= terminalBatchHistory {
		return
	}
	drop := finished - terminalBatchHistory
	kept := session.batches[:0]
	for _, id := range session.batches {
		b := c.batches[id]
		if b != nil && drop > 0 && batchFinished(b.batch.State, session.paused) {
			delete(c.batches, id)
			drop--
			continue
		}
		kept = append(kept, id)
	}
	session.batches = kept
}

func batchFinished(state BatchState, queuePaused bool) bool {
	switch state {
	case BatchStateCompleted, BatchStateCanceled, BatchStateRejected:
		return true
	case BatchStateFailed:
		return !queuePaused
	}
	return false
}

// MarkDuplicateItems flags items whose destination file already exists identically.
func (c *Coordinator) MarkDuplicateItems(sessionKey, batchID string, dupIDs map[string]bool) (BatchView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err != nil {
		return BatchView{}, err
	}
	for i := range batch.batch.Items {
		if dupIDs[batch.batch.Items[i].ID] {
			batch.batch.Items[i].DuplicateMatch = true
		}
	}
	return batch.batch.View(), nil
}

// SetBatchConflictPolicy updates the batch's conflict policy before or at approval.
func (c *Coordinator) SetBatchConflictPolicy(sessionKey, batchID string, policy ConflictPolicy) (BatchView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err != nil {
		return BatchView{}, err
	}
	batch.batch.ConflictPolicy = NormalizeConflictPolicy(string(policy))
	return batch.batch.View(), nil
}

// SkipDuplicateItems marks duplicate items as skipped without transferring bytes.
func (c *Coordinator) SkipDuplicateItems(sessionKey, batchID string, itemIDs []string) (BatchView, error) {
	if len(itemIDs) == 0 {
		return c.GetBatch(sessionKey, batchID)
	}
	skipSet := make(map[string]bool, len(itemIDs))
	for _, id := range itemIDs {
		skipSet[id] = true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err != nil {
		return BatchView{}, err
	}
	for i := range batch.batch.Items {
		it := &batch.batch.Items[i]
		if !skipSet[it.ID] {
			continue
		}
		if it.State == ItemStatePending || it.State == ItemStateQueued || it.State == ItemStateApproved {
			it.State = ItemStateSkipped
			it.DuplicateMatch = true
			it.Resolution = ResolutionSkipped
			if err := c.commitLocked(LifecycleEvent{
				Kind: LifecycleItemTransition, BatchID: batch.batch.ID, Item: it,
				BatchState: batch.batch.State, Transferred: batch.batch.TransferredBytes,
			}); err != nil {
				return BatchView{}, err
			}
		}
	}
	if allItemsTerminal(batch.batch.Items) {
		if batch.batch.ApprovalState == ApprovalPending {
			batch.batch.ApprovalState = ApprovalApproved
		}
		c.finishBatchLocked(batch)
		if err := c.commitBatchLocked(batch); err != nil {
			return BatchView{}, err
		}
	}
	c.notifyLocked()
	return batch.batch.View(), nil
}

// ApproveBatch moves a pending incoming batch into its session queue.
func (c *Coordinator) ApproveBatch(sessionKey, batchID string) (BatchView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err != nil {
		return BatchView{}, err
	}

	if batch.batch.ApprovalState != ApprovalPending || batch.batch.State != BatchStatePending {
		return BatchView{}, ErrInvalidTransition
	}
	batch.batch.ApprovalState = ApprovalApproved
	batch.batch.State = BatchStateQueued
	for i := range batch.batch.Items {
		// An item canceled before the desktop decision stays canceled; it must
		// not be resurrected by the approval of its siblings.
		if batch.batch.Items[i].State == ItemStatePending {
			batch.batch.Items[i].State = ItemStateQueued
		}
	}
	c.notifyLocked()
	if err := c.commitLocked(LifecycleEvent{
		Kind: LifecycleApprovalChanged, BatchID: batch.batch.ID,
		ApprovalState: batch.batch.ApprovalState, BatchState: batch.batch.State,
	}); err != nil {
		return BatchView{}, err
	}
	return batch.batch.View(), nil
}

// SetItemContentID associates a coordinator item with the legacy streaming
// service record that owns its bytes. The ID is internal and never appears
// in ItemView.
func (c *Coordinator) SetItemContentID(sessionKey, batchID, itemID, contentID string) error {
	if contentID == "" {
		return ErrInvalidBatchID
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err != nil {
		return err
	}
	item := findItem(&batch.batch, itemID)
	if item == nil {
		return ErrItemNotFound
	}
	if item.ContentID != "" {
		return ErrInvalidTransition
	}
	item.ContentID = contentID
	if err := c.commitLocked(LifecycleEvent{
		Kind: LifecycleUploadAllocated, BatchID: batch.batch.ID, ItemID: item.ID, ContentID: contentID,
	}); err != nil {
		return err
	}
	return nil
}

// ItemContentID returns the internal streaming-service record ID for an item.
func (c *Coordinator) ItemContentID(sessionKey, batchID, itemID string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err != nil {
		return "", err
	}
	item := findItem(&batch.batch, itemID)
	if item == nil {
		return "", ErrItemNotFound
	}
	if item.ContentID == "" {
		return "", ErrInvalidTransition
	}
	return item.ContentID, nil
}

// RejectBatch permanently rejects a batch that has not completed or already
// been canceled. Any active cancellation callback is invoked after unlocking.
func (c *Coordinator) RejectBatch(sessionKey, batchID string) (BatchView, error) {
	return c.endBatch(sessionKey, batchID, BatchStateRejected, ApprovalRejected, ItemStateRejected)
}

// PeekNext returns the next item that would be claimed without changing state.
func (c *Coordinator) PeekNext(sessionKey string) (ItemView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return ItemView{}, err
	}
	if session.paused {
		return ItemView{}, ErrQueuePaused
	}
	item, _, err := c.nextUnclaimedItemLocked(session)
	if err != nil {
		return ItemView{}, err
	}
	if !c.canClaimLocked(session, item) {
		return ItemView{}, ErrNoEligibleItem
	}
	return item.View(), nil
}

// ClaimNext exclusively leases the next eligible item in a session.
func (c *Coordinator) ClaimNext(sessionKey string) (TransferLease, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return TransferLease{}, err
	}
	if session.paused {
		return TransferLease{}, ErrQueuePaused
	}
	item, batch, err := c.nextUnclaimedItemLocked(session)
	if err != nil {
		return TransferLease{}, err
	}
	if !c.canClaimLocked(session, item) {
		return TransferLease{}, ErrNoEligibleItem
	}
	return c.claimLocked(session, item, batch)
}

// ClaimItem leases one specific item, but only if it is the next unclaimed
// eligible item in FIFO queue order and within the session's concurrency budget.
func (c *Coordinator) ClaimItem(sessionKey, batchID, itemID string) (TransferLease, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return TransferLease{}, err
	}
	if session.paused {
		return TransferLease{}, ErrQueuePaused
	}
	item, batch, err := c.nextUnclaimedItemLocked(session)
	if err != nil {
		return TransferLease{}, err
	}
	if batch.batch.ID != batchID || item.ID != itemID || item.State != ItemStateQueued {
		return TransferLease{}, ErrNoEligibleItem
	}
	if !c.canClaimLocked(session, item) {
		return TransferLease{}, ErrNoEligibleItem
	}
	return c.claimLocked(session, item, batch)
}

// ClaimItemConcurrent leases a specific queued item from the session's front-most
// active batch while obeying the adaptive concurrency budget. Used by parallel
// workers so TCP arrival skew among simultaneously dispatched items does not
// cause spurious out-of-order 409 conflicts.
func (c *Coordinator) ClaimItemConcurrent(sessionKey, batchID, itemID string) (TransferLease, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return TransferLease{}, err
	}
	if session.paused {
		return TransferLease{}, ErrQueuePaused
	}
	nextItem, nextBatch, err := c.nextUnclaimedItemLocked(session)
	if err != nil {
		return TransferLease{}, err
	}
	if nextBatch.batch.ID != batchID {
		return TransferLease{}, ErrNoEligibleItem
	}
	if nextItem.ID == itemID {
		if nextItem.State != ItemStateQueued || !c.canClaimLocked(session, nextItem) {
			return TransferLease{}, ErrNoEligibleItem
		}
		return c.claimLocked(session, nextItem, nextBatch)
	}
	target := findItem(&nextBatch.batch, itemID)
	if target == nil || target.State != ItemStateQueued || session.active[target.ID] != nil {
		return TransferLease{}, ErrNoEligibleItem
	}
	// Do not allow an item to leapfrog past an unstarted batch-head that would
	// hit the sequential large-file barrier, or exceed the active window.
	if !c.canClaimLocked(session, target) {
		return TransferLease{}, ErrNoEligibleItem
	}
	return c.claimLocked(session, target, nextBatch)
}

// ClaimChunk leases one item for a resumable PATCH chunk in strict FIFO order.
func (c *Coordinator) ClaimChunk(sessionKey, batchID, itemID string) (TransferLease, error) {
	return c.claimChunk(sessionKey, batchID, itemID, false)
}

// ClaimChunkConcurrent leases one item from the session's front-most active
// batch for a resumable PATCH chunk while obeying the adaptive concurrency
// budget and large-file barrier. Used by parallel upload workers so multiple
// small/medium files can stream resumable chunks concurrently without spurious
// 409 queue_busy rejections.
func (c *Coordinator) ClaimChunkConcurrent(sessionKey, batchID, itemID string) (TransferLease, error) {
	return c.claimChunk(sessionKey, batchID, itemID, true)
}

func (c *Coordinator) claimChunk(sessionKey, batchID, itemID string, allowParallel bool) (TransferLease, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return TransferLease{}, err
	}
	if session.paused {
		return TransferLease{}, ErrQueuePaused
	}
	if session.active[itemID] != nil {
		return TransferLease{}, ErrNoEligibleItem
	}
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err != nil {
		return TransferLease{}, err
	}
	if batch.batch.ApprovalState == ApprovalPending {
		return TransferLease{}, ErrNotApproved
	}
	target := findItem(&batch.batch, itemID)
	if target == nil {
		return TransferLease{}, ErrItemNotFound
	}
	switch target.State {
	case ItemStatePaused:
		return TransferLease{}, ErrUploadPaused
	case ItemStateDiscarded:
		return TransferLease{}, ErrUploadDiscarded
	case ItemStateQueued, ItemStateInterrupted, ItemStateTransferring:
	default:
		return TransferLease{}, ErrInvalidTransition
	}
	// Enforce front-most batch ordering; strict FIFO item order when allowParallel is false.
	nextItem, nextBatch, err := c.nextUnclaimedItemLocked(session)
	if err != nil {
		return TransferLease{}, err
	}
	if nextBatch.batch.ID != batchID {
		return TransferLease{}, ErrNoEligibleItem
	}
	if !allowParallel && nextItem.ID != itemID {
		return TransferLease{}, ErrNoEligibleItem
	}
	if !c.canClaimLocked(session, target) {
		return TransferLease{}, ErrNoEligibleItem
	}
	alreadyTransferring := target.State == ItemStateTransferring && batch.batch.State == BatchStateTransferring
	leaseID, err := NewOpaqueID()
	if err != nil {
		return TransferLease{}, err
	}
	target.State = ItemStateTransferring
	target.Error = ""
	batch.batch.State = BatchStateTransferring
	batch.batch.Error = ""
	if batch.batch.StartedAt.IsZero() {
		batch.batch.StartedAt = c.now()
	}
	lease := TransferLease{
		LeaseID: leaseID, BatchID: batch.batch.ID, ItemID: target.ID,
		Sequence: target.Sequence, DeclaredSize: target.DeclaredSize, Item: target.View(),
	}
	c.ensureActiveLocked(session)[target.ID] = &activeLease{TransferLease: lease}
	if !alreadyTransferring {
		if err := c.commitLocked(LifecycleEvent{
			Kind: LifecycleItemTransition, BatchID: batch.batch.ID, Item: target,
			BatchState: batch.batch.State, Transferred: batch.batch.TransferredBytes,
		}); err != nil {
			delete(session.active, target.ID)
			return TransferLease{}, err
		}
	}
	c.notifyLocked()
	return lease, nil
}

// ReleaseChunkLease releases the active chunk HTTP request lease after one
// intermediate chunk commits durably, updating committed byte counts while
// keeping the item eligible for the next sequential PATCH chunk.
func (c *Coordinator) ReleaseChunkLease(sessionKey string, lease TransferLease, committedBytes int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[sessionKey]
	if findLeaseLocked(session, lease) == nil {
		return ErrLeaseInvalid
	}
	item, batch, err := c.itemForLeaseLocked(lease)
	if err != nil {
		return err
	}
	if committedBytes >= 0 && committedBytes <= item.DeclaredSize && committedBytes >= item.Transferred {
		delta := committedBytes - item.Transferred
		item.Transferred = committedBytes
		batch.batch.TransferredBytes += delta
	}
	delete(session.active, lease.ItemID)
	c.notifyLocked()
	return nil
}

// InterruptItem records a transient mid-stream interruption on a resumable item
// without failing or canceling sibling items in the batch. Durable committedBytes
// are preserved so the client can resume cleanly from HEAD Upload-Offset.
func (c *Coordinator) InterruptItem(sessionKey string, lease TransferLease, committedBytes int64, cause error) (BatchView, error) {
	msg := "transfer interrupted"
	if cause != nil {
		msg = cause.Error()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[sessionKey]
	if session == nil {
		return BatchView{}, ErrWrongSession
	}
	if findLeaseLocked(session, lease) == nil {
		return BatchView{}, ErrLeaseInvalid
	}
	item, batch, err := c.itemForLeaseLocked(lease)
	if err != nil {
		return BatchView{}, err
	}
	if committedBytes >= 0 && committedBytes <= item.DeclaredSize {
		delta := committedBytes - item.Transferred
		item.Transferred = committedBytes
		batch.batch.TransferredBytes += delta
	}
	item.State = ItemStateInterrupted
	item.Error = msg
	delete(session.active, lease.ItemID)
	if !c.batchHasActiveLocked(session, batch.batch.ID) {
		batch.batch.State = BatchStateInterrupted
	}
	batch.batch.Error = msg
	c.notifyLocked()
	if err := c.commitLocked(LifecycleEvent{
		Kind: LifecycleItemTransition, BatchID: batch.batch.ID, Item: item,
		BatchState: batch.batch.State, Error: batch.batch.Error,
		CompletedAt: batch.batch.CompletedAt, Transferred: batch.batch.TransferredBytes,
	}); err != nil {
		return BatchView{}, err
	}
	return batch.batch.View(), nil
}

// PauseBatch suspends an approved/active/interrupted batch, preserving committed
// bytes on disk and invoking any active chunk cancellation callback unlocked.
// PauseBatch pauses an active or interrupted batch while preserving durable
// committed partial bytes. The in-flight stream is NOT canceled or discarded
// here; callers must invoke transfers.Pause for the returned content IDs,
// which cancels only in-flight I/O and keeps .part/.meta and committed offset.
func (c *Coordinator) PauseBatch(sessionKey, batchID string) (BatchView, []string, error) {
	var contentIDs []string
	var view BatchView
	c.mu.Lock()
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err == nil {
		switch batch.batch.State {
		case BatchStateCompleted, BatchStateRejected, BatchStateCanceled, BatchStateFailed:
			err = ErrInvalidTransition
		default:
			session := c.sessions[sessionKey]
			changed := false
			for i := range batch.batch.Items {
				item := &batch.batch.Items[i]
				if al := session.active[item.ID]; al != nil {
					if al.publishing {
						continue
					}
					// Release the lease WITHOUT invoking the cancellation
					// callback: pause must not cancel or erase the upload.
					delete(session.active, item.ID)
				}
				switch item.State {
				case ItemStateQueued, ItemStateTransferring, ItemStateInterrupted:
					item.State = ItemStatePaused
					changed = true
					if item.ContentID != "" {
						contentIDs = append(contentIDs, item.ContentID)
					}
				case ItemStatePaused:
					if item.ContentID != "" {
						contentIDs = append(contentIDs, item.ContentID)
					}
				}
			}
			if changed || batch.batch.State != BatchStatePaused {
				if batch.batch.ApprovalState == ApprovalApproved {
					batch.batch.State = BatchStatePaused
				}
				view = batch.batch.View()
				err = c.commitBatchLocked(batch)
			} else {
				view = batch.batch.View()
			}
			if err == nil {
				c.notifyLocked()
			}
		}
	}
	c.mu.Unlock()
	if err != nil {
		return BatchView{}, nil, err
	}
	return view, contentIDs, nil
}

// ResumeBatch moves paused/interrupted items back into resumable queue state.
func (c *Coordinator) ResumeBatch(sessionKey, batchID string) (BatchView, []string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err != nil {
		return BatchView{}, nil, err
	}
	if batch.batch.ApprovalState != ApprovalApproved {
		return BatchView{}, nil, ErrInvalidTransition
	}
	var contentIDs []string
	hasInterrupted := false
	for i := range batch.batch.Items {
		item := &batch.batch.Items[i]
		if item.State == ItemStatePaused {
			if item.Transferred > 0 {
				item.State = ItemStateInterrupted
				hasInterrupted = true
			} else {
				item.State = ItemStateQueued
			}
			item.Error = ""
			if item.ContentID != "" {
				contentIDs = append(contentIDs, item.ContentID)
			}
		} else if item.State == ItemStateInterrupted {
			hasInterrupted = true
			item.Error = ""
			if item.ContentID != "" {
				contentIDs = append(contentIDs, item.ContentID)
			}
		}
	}
	if hasInterrupted {
		batch.batch.State = BatchStateInterrupted
	} else if !allItemsTerminal(batch.batch.Items) {
		batch.batch.State = BatchStateQueued
	}
	batch.batch.Error = ""
	c.notifyLocked()
	if cerr := c.commitBatchLocked(batch); cerr != nil {
		return BatchView{}, nil, cerr
	}
	return batch.batch.View(), contentIDs, nil
}

// DiscardBatch explicitly discards unfinished/paused/interrupted items in a batch,
// returning their contentIDs so staging files and quota reservations are released.
func (c *Coordinator) DiscardBatch(sessionKey, batchID string) (BatchView, []string, error) {
	var cancels []context.CancelFunc
	var contentIDs []string
	var view BatchView
	c.mu.Lock()
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err == nil {
		switch batch.batch.State {
		case BatchStateCompleted, BatchStateRejected, BatchStateCanceled:
			err = ErrInvalidTransition
		default:
			session := c.sessions[sessionKey]
			for i := range batch.batch.Items {
				item := &batch.batch.Items[i]
				if al := session.active[item.ID]; al != nil {
					if al.publishing {
						continue
					}
					if al.cancel != nil {
						cancels = append(cancels, al.cancel)
					}
					delete(session.active, item.ID)
				}
				switch item.State {
				case ItemStateCompleted, ItemStateSkipped, ItemStateRejected, ItemStateCanceled, ItemStateFailed, ItemStateDiscarded:
				default:
					if item.Transferred > 0 {
						batch.batch.TransferredBytes -= item.Transferred
						item.Transferred = 0
					}
					item.State = ItemStateDiscarded
					item.Error = "discarded by user"
					if item.ContentID != "" {
						contentIDs = append(contentIDs, item.ContentID)
					}
				}
			}
			c.recomputeBatchTerminalStateLocked(batch)
			view = batch.batch.View()
			c.notifyLocked()
			err = c.commitBatchLocked(batch)
		}
	}
	c.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	if err != nil {
		return BatchView{}, nil, err
	}
	return view, contentIDs, nil
}

func (c *Coordinator) claimLocked(session *coordinatorSession, item *TransferItem, batch *coordinatorBatch) (TransferLease, error) {
	leaseID, err := NewOpaqueID()
	if err != nil {
		return TransferLease{}, err
	}
	item.State = ItemStateTransferring
	batch.batch.State = BatchStateTransferring
	if batch.batch.StartedAt.IsZero() {
		batch.batch.StartedAt = c.now()
	}
	lease := TransferLease{
		LeaseID: leaseID, BatchID: batch.batch.ID, ItemID: item.ID,
		Sequence: item.Sequence, DeclaredSize: item.DeclaredSize, Item: item.View(),
	}
	c.ensureActiveLocked(session)[item.ID] = &activeLease{TransferLease: lease}
	if err := c.commitLocked(LifecycleEvent{
		Kind: LifecycleItemTransition, BatchID: batch.batch.ID, Item: item,
		BatchState: batch.batch.State, Transferred: batch.batch.TransferredBytes,
	}); err != nil {
		delete(session.active, item.ID)
		return TransferLease{}, err
	}
	return lease, nil
}

// RegisterCancellation attaches the future stream's cancellation function to
// a live lease. It is safe to call after ClaimNext returns.
func (c *Coordinator) RegisterCancellation(sessionKey string, lease TransferLease, cancel context.CancelFunc) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return err
	}
	al := findLeaseLocked(session, lease)
	if al == nil {
		return ErrLeaseInvalid
	}
	al.cancel = cancel
	return nil
}

// UpdateItemProgress records an absolute byte count. Repeating the same count
// is idempotent; regressions and counts beyond the declaration are rejected.
func (c *Coordinator) UpdateItemProgress(sessionKey string, lease TransferLease, transferred int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return err
	}
	if findLeaseLocked(session, lease) == nil {
		return ErrLeaseInvalid
	}
	item, batch, err := c.itemForLeaseLocked(lease)
	if err != nil {
		return err
	}
	if transferred < item.Transferred || transferred < 0 || transferred > item.DeclaredSize {
		return ErrProgressInvalid
	}
	delta := transferred - item.Transferred
	item.Transferred = transferred
	batch.batch.TransferredBytes += delta
	if c.onProgressHook != nil {
		c.onProgressHook(sessionKey, lease, transferred)
	}
	return nil
}

// MarkItemPublishing records that an active item has reserved its publication
// decision. Publication is irreversible from this point on: a cancel request
// that arrives afterwards cannot claim it can prevent publication, and the
// in-flight stream owns settling the terminal state.
func (c *Coordinator) MarkItemPublishing(sessionKey string, lease TransferLease) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return err
	}
	al := findLeaseLocked(session, lease)
	if al == nil {
		return ErrLeaseInvalid
	}
	al.publishing = true
	return nil
}

// CompleteItem finalizes a successful lease. A stream must have reported the
// complete declared size first.
func (c *Coordinator) CompleteItem(sessionKey string, lease TransferLease, sha256 string) (BatchView, error) {
	return c.completeItem(sessionKey, lease, sha256, "", false)
}

// CompleteItemCompact finalizes a successful lease and returns a compact BatchView
// omitting the full item slice to avoid O(N^2) copying on large multi-file batches.
func (c *Coordinator) CompleteItemCompact(sessionKey string, lease TransferLease, sha256 string) (BatchView, error) {
	return c.completeItem(sessionKey, lease, sha256, "", true)
}

// CompleteItemWithResolution finalizes a successful lease and records the conflict resolution outcome.
func (c *Coordinator) CompleteItemWithResolution(sessionKey string, lease TransferLease, sha256, resolution string, compact bool) (BatchView, error) {
	return c.completeItem(sessionKey, lease, sha256, resolution, compact)
}

func (c *Coordinator) completeItem(sessionKey string, lease TransferLease, sha256, resolution string, compact bool) (BatchView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[sessionKey]
	if session == nil {
		return BatchView{}, ErrWrongSession
	}
	al := findLeaseLocked(session, lease)
	if session.closed || c.closed {
		if al == nil || !al.publishing {
			if c.closed {
				return BatchView{}, ErrCoordinatorClosed
			}
			return BatchView{}, ErrSessionClosed
		}
	}
	if al == nil {
		return BatchView{}, ErrLeaseInvalid
	}
	item, batch, err := c.itemForLeaseLocked(lease)
	if err != nil {
		return BatchView{}, err
	}
	if item.Transferred != item.DeclaredSize {
		return BatchView{}, ErrProgressInvalid
	}
	if resolution == ResolutionSkipped {
		item.State = ItemStateSkipped
		item.Resolution = ResolutionSkipped
	} else {
		item.State = ItemStateCompleted
		if resolution != "" {
			item.Resolution = resolution
		} else {
			item.Resolution = ResolutionTransferred
		}
	}
	item.SHA256 = sha256
	delete(session.active, lease.ItemID)
	if allItemsTerminal(batch.batch.Items) {
		c.finishBatchLocked(batch)
	} else if c.batchHasActiveLocked(session, batch.batch.ID) {
		batch.batch.State = BatchStateTransferring
	} else {
		batch.batch.State = BatchStateQueued
	}
	c.notifyLocked()
	if err := c.commitLocked(LifecycleEvent{
		Kind: LifecycleItemTransition, BatchID: batch.batch.ID, Item: item,
		BatchState: batch.batch.State, Error: batch.batch.Error,
		CompletedAt: batch.batch.CompletedAt, Transferred: batch.batch.TransferredBytes,
	}); err != nil {
		return BatchView{}, err
	}
	if compact {
		return batch.batch.CompactView(), nil
	}
	return batch.batch.View(), nil
}

// FailItem records a failed active attempt and pauses the entire session.
func (c *Coordinator) FailItem(sessionKey string, lease TransferLease, transferErr error) (BatchView, error) {
	if transferErr == nil {
		transferErr = errors.New("transfer: item failed")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[sessionKey]
	if session == nil {
		return BatchView{}, ErrWrongSession
	}
	al := findLeaseLocked(session, lease)
	if session.closed || c.closed {
		if al == nil || !al.publishing {
			if c.closed {
				return BatchView{}, ErrCoordinatorClosed
			}
			return BatchView{}, ErrSessionClosed
		}
	}
	if al == nil {
		return BatchView{}, ErrLeaseInvalid
	}
	item, batch, err := c.itemForLeaseLocked(lease)
	if err != nil {
		return BatchView{}, err
	}
	item.State = ItemStateFailed
	item.Error = transferErr.Error()
	delete(session.active, lease.ItemID)
	if session.closed || c.closed {
		if allItemsTerminal(batch.batch.Items) {
			c.finishBatchLocked(batch)
		}
		return batch.batch.View(), nil
	}
	session.paused = true
	batch.batch.State = BatchStateFailed
	batch.batch.Error = item.Error
	if commitErr := c.commitLocked(LifecycleEvent{
		Kind: LifecycleItemTransition, BatchID: batch.batch.ID, Item: item,
		BatchState: batch.batch.State, Error: batch.batch.Error,
		CompletedAt: batch.batch.CompletedAt, Transferred: batch.batch.TransferredBytes,
	}); commitErr != nil {
		return BatchView{}, commitErr
	}
	return batch.batch.View(), nil
}

// FailBatch ends a batch whose active item failed. The failed item keeps its
// error, every other unfinished item is canceled (the partial bytes of the
// failed attempt were already discarded, so none are reported) and the batch
// becomes failed. Unlike FailItem the session queue is not paused: a phone
// recovers by declaring a fresh batch, and an abandoned batch must not block
// it. A repeated or stale call fails with ErrLeaseInvalid and changes nothing.
func (c *Coordinator) FailBatch(sessionKey string, lease TransferLease, transferErr error) (BatchView, error) {
	if transferErr == nil {
		transferErr = errors.New("transfer: item failed")
	}
	var cancels []context.CancelFunc
	c.mu.Lock()
	session := c.sessions[sessionKey]
	if session == nil {
		c.mu.Unlock()
		return BatchView{}, ErrWrongSession
	}
	al := findLeaseLocked(session, lease)
	if session.closed || c.closed {
		if al == nil || !al.publishing {
			c.mu.Unlock()
			if c.closed {
				return BatchView{}, ErrCoordinatorClosed
			}
			return BatchView{}, ErrSessionClosed
		}
	}
	if al == nil {
		c.mu.Unlock()
		return BatchView{}, ErrLeaseInvalid
	}
	failed, batch, err := c.itemForLeaseLocked(lease)
	if err != nil {
		c.mu.Unlock()
		return BatchView{}, err
	}
	delete(session.active, lease.ItemID)
	hasPublishing := false
	for i := range batch.batch.Items {
		item := &batch.batch.Items[i]
		if item.State == ItemStateCompleted || item.State == ItemStateSkipped {
			continue
		}
		if other := session.active[item.ID]; other != nil {
			if other.publishing {
				hasPublishing = true
				continue
			}
			if other.cancel != nil {
				cancels = append(cancels, other.cancel)
			}
			delete(session.active, item.ID)
		}
		if item.Transferred > 0 {
			batch.batch.TransferredBytes -= item.Transferred
			item.Transferred = 0
		}
		if item == failed {
			item.State = ItemStateFailed
			item.Error = transferErr.Error()
		} else {
			item.State = ItemStateCanceled
			item.Error = "batch stopped after a failed item"
		}
	}
	if !hasPublishing {
		if session.closed || c.closed {
			c.finishBatchLocked(batch)
		} else {
			batch.batch.State = BatchStateFailed
			batch.batch.Error = failed.Error
			if batch.batch.CompletedAt.IsZero() {
				batch.batch.CompletedAt = c.now()
			}
		}
	}
	commitErr := c.commitBatchLocked(batch)
	view := batch.batch.View()
	c.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	if commitErr != nil {
		return BatchView{}, commitErr
	}
	return view, nil
}

// CancelItem cancels a queued or active item. The active cancellation callback
// is deliberately invoked after releasing the coordinator mutex.
func (c *Coordinator) CancelItem(sessionKey, batchID, itemID string) error {
	var cancel context.CancelFunc
	c.mu.Lock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err == nil {
		batch, batchErr := c.ownedBatchLocked(sessionKey, batchID)
		switch {
		case batchErr != nil:
			err = batchErr
		default:
			item := findItem(&batch.batch, itemID)
			switch {
			case item == nil:
				err = ErrItemNotFound
			case item.State == ItemStateCanceled:
				// Already canceled: a repeated or concurrent cancel is a no-op.
			case item.State == ItemStateCompleted || item.State == ItemStateSkipped || item.State == ItemStateRejected || item.State == ItemStateFailed || item.State == ItemStateDiscarded:
				err = ErrInvalidTransition
			case batch.batch.State == BatchStateCompleted || batch.batch.State == BatchStateRejected ||
				batch.batch.State == BatchStateCanceled || batch.batch.State == BatchStateFailed:
				err = ErrInvalidTransition
			default:
				if al := session.active[itemID]; al != nil {
					if al.publishing {
						err = ErrInvalidTransition
						break
					}
					cancel = al.cancel
					delete(session.active, itemID)
				}
				if item.Transferred > 0 {
					batch.batch.TransferredBytes -= item.Transferred
					item.Transferred = 0
				}
				item.State = ItemStateCanceled
				item.Error = "canceled"
				if session.paused {
					session.paused = false
				}
				c.recomputeBatchTerminalStateLocked(batch)
				if commitErr := c.commitLocked(LifecycleEvent{
					Kind: LifecycleItemTransition, BatchID: batch.batch.ID, Item: item,
					BatchState: batch.batch.State, Error: batch.batch.Error,
					CompletedAt: batch.batch.CompletedAt, Transferred: batch.batch.TransferredBytes,
				}); commitErr != nil {
					err = commitErr
				}
			}
		}
	}
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return err
}

// CancelBatch cancels all unfinished items in a batch.
func (c *Coordinator) CancelBatch(sessionKey, batchID string) (BatchView, error) {
	return c.endBatch(sessionKey, batchID, BatchStateCanceled, "", ItemStateCanceled)
}

// RetryItem resets a failed item and places it ahead of all later work in its
// batch. Retrying is the explicit action that resumes a paused session queue.
func (c *Coordinator) RetryItem(sessionKey, batchID, itemID string) (BatchView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return BatchView{}, err
	}
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err != nil {
		return BatchView{}, err
	}
	item := findItem(&batch.batch, itemID)
	if item == nil {
		return BatchView{}, ErrItemNotFound
	}
	if item.State != ItemStateFailed || len(session.active) > 0 {
		return BatchView{}, ErrInvalidTransition
	}
	batch.batch.TransferredBytes -= item.Transferred
	item.Transferred = 0
	item.State = ItemStateQueued
	item.Error = ""
	batch.batch.Error = ""
	batch.batch.State = BatchStateQueued
	session.paused = false
	if err := c.commitLocked(LifecycleEvent{
		Kind: LifecycleItemTransition, BatchID: batch.batch.ID, Item: item,
		BatchState: batch.batch.State, Transferred: batch.batch.TransferredBytes,
	}); err != nil {
		return BatchView{}, err
	}
	return batch.batch.View(), nil
}

// GetBatch returns a deep, phone-safe snapshot for the owning session.
func (c *Coordinator) GetBatch(sessionKey, batchID string) (BatchView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err != nil {
		return BatchView{}, err
	}
	return batch.batch.View(), nil
}

// ListBatches returns snapshots in registration order for one session.
func (c *Coordinator) ListBatches(sessionKey string) ([]BatchView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return nil, err
	}
	out := make([]BatchView, 0, len(session.batches))
	for _, id := range session.batches {
		if batch, ok := c.batches[id]; ok {
			out = append(out, batch.batch.View())
		}
	}
	return out, nil
}

// SessionHistory returns immutable batch snapshots for one session in
// registration order, tolerating sessions that CloseSession already ended:
// terminal history must outlive the session that owned it so the desktop
// can keep projecting completed, failed and canceled batches after "the
// session ended" and so the phone's own view of its history stays
// answerable for the same key.
//
// This is a read-only accessor for projections. Decisions keep failing
// closed: ClosedSession's batches can no longer be approved, progressed or
// canceled, because every decision path resolves through
// sessionForOperationLocked.
//
// ok reports whether the key is known to this coordinator and the
// coordinator is not itself closed; a nil-list result is a real absence,
// never a partial read.
func (c *Coordinator) SessionHistory(sessionKey string) ([]BatchView, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, false
	}
	session, ok := c.sessions[sessionKey]
	if !ok {
		return nil, false
	}
	out := make([]BatchView, 0, len(session.batches))
	for _, id := range session.batches {
		if batch, ok := c.batches[id]; ok {
			out = append(out, batch.batch.View())
		}
	}
	return out, true
}

// SessionKeys lists the non-secret keys of every session this coordinator
// has ever tracked, including sessions already ended by CloseSession, so a
// projection can enumerate batch history that outlives its session.
//
// Map iteration order is unspecified by design: the caller orders the
// merged output via batch timestamps, and per-session records are always
// delivered in registration order by both ListBatches and SessionHistory.
// This is read-only: a closed session's records can be projected but never
// re-decided.
func (c *Coordinator) SessionKeys() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	out := make([]string, 0, len(c.sessions))
	for key := range c.sessions {
		out = append(out, key)
	}
	return out
}

// PauseSession suspends claiming any further items in the session queue without
// canceling already-active item leases.
func (c *Coordinator) PauseSession(sessionKey string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return err
	}
	session.paused = true
	c.notifyLocked()
	return nil
}

// ResumeSession clears the session-level queue pause flag so queued items
// become eligible to claim again.
func (c *Coordinator) ResumeSession(sessionKey string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return err
	}
	session.paused = false
	c.notifyLocked()
	return nil
}

// PauseItem pauses one item inside a batch without stalling sibling queued items.
// Returns the item's ContentID (if any) so the caller can pause the underlying upload.
func (c *Coordinator) PauseItem(sessionKey, batchID, itemID string) (BatchView, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err != nil {
		return BatchView{}, "", err
	}
	item := findItem(&batch.batch, itemID)
	if item == nil {
		return BatchView{}, "", ErrItemNotFound
	}
	session := c.sessions[sessionKey]
	if al := session.active[item.ID]; al != nil {
		if al.publishing {
			return BatchView{}, "", ErrInvalidTransition
		}
		delete(session.active, item.ID)
	}
	switch item.State {
	case ItemStateQueued, ItemStateTransferring, ItemStateInterrupted:
		item.State = ItemStatePaused
	case ItemStatePaused:
		return batch.batch.View(), item.ContentID, nil
	default:
		return BatchView{}, "", ErrInvalidTransition
	}
	allPausedOrTerminal := true
	hasActive := c.batchHasActiveLocked(session, batch.batch.ID)
	for _, it := range batch.batch.Items {
		if it.State == ItemStateQueued || it.State == ItemStateInterrupted || it.State == ItemStateTransferring {
			allPausedOrTerminal = false
			break
		}
	}
	if allPausedOrTerminal && !hasActive && batch.batch.ApprovalState == ApprovalApproved {
		batch.batch.State = BatchStatePaused
	} else if hasActive {
		batch.batch.State = BatchStateTransferring
	} else if batch.batch.ApprovalState == ApprovalApproved && !allItemsTerminal(batch.batch.Items) {
		batch.batch.State = BatchStateQueued
	}
	c.notifyLocked()
	if err := c.commitLocked(LifecycleEvent{
		Kind: LifecycleItemTransition, BatchID: batch.batch.ID, Item: item,
		BatchState: batch.batch.State, Transferred: batch.batch.TransferredBytes,
	}); err != nil {
		return BatchView{}, "", err
	}
	return batch.batch.View(), item.ContentID, nil
}

// ResumeItem resumes a single paused item back into queued/interrupted state.
func (c *Coordinator) ResumeItem(sessionKey, batchID, itemID string) (BatchView, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err != nil {
		return BatchView{}, "", err
	}
	if batch.batch.ApprovalState != ApprovalApproved {
		return BatchView{}, "", ErrInvalidTransition
	}
	item := findItem(&batch.batch, itemID)
	if item == nil {
		return BatchView{}, "", ErrItemNotFound
	}
	if item.State != ItemStatePaused {
		return BatchView{}, "", ErrInvalidTransition
	}
	if item.Transferred > 0 {
		item.State = ItemStateInterrupted
		if batch.batch.State == BatchStatePaused {
			batch.batch.State = BatchStateInterrupted
		}
	} else {
		item.State = ItemStateQueued
		if batch.batch.State == BatchStatePaused {
			batch.batch.State = BatchStateQueued
		}
	}
	item.Error = ""
	batch.batch.Error = ""
	c.notifyLocked()
	if err := c.commitLocked(LifecycleEvent{
		Kind: LifecycleItemTransition, BatchID: batch.batch.ID, Item: item,
		BatchState: batch.batch.State, Transferred: batch.batch.TransferredBytes,
	}); err != nil {
		return BatchView{}, "", err
	}
	return batch.batch.View(), item.ContentID, nil
}

// ReorderBatchItems reorders the items of a batch according to itemIDs.
// Every existing item ID must appear exactly once.
func (c *Coordinator) ReorderBatchItems(sessionKey, batchID string, itemIDs []string) (BatchView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err != nil {
		return BatchView{}, err
	}
	if len(itemIDs) != len(batch.batch.Items) {
		return BatchView{}, ErrInvalidTransition
	}
	byID := make(map[string]TransferItem, len(batch.batch.Items))
	for _, it := range batch.batch.Items {
		byID[it.ID] = it
	}
	reordered := make([]TransferItem, 0, len(batch.batch.Items))
	seen := make(map[string]bool, len(batch.batch.Items))
	for i, id := range itemIDs {
		it, ok := byID[id]
		if !ok || seen[id] {
			return BatchView{}, ErrItemNotFound
		}
		seen[id] = true
		it.Sequence = i
		reordered = append(reordered, it)
	}
	batch.batch.Items = reordered
	c.notifyLocked()
	if err := c.commitBatchLocked(batch); err != nil {
		return BatchView{}, err
	}
	return batch.batch.View(), nil
}

// PrioritizeItemNext moves an unclaimed eligible item immediately ahead of all
// other unclaimed items in its batch and moves that batch to the head of
// unstarted work in the session queue.
func (c *Coordinator) PrioritizeItemNext(sessionKey, batchID, itemID string) (BatchView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return BatchView{}, err
	}
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err != nil {
		return BatchView{}, err
	}
	idx := -1
	for i := range batch.batch.Items {
		if batch.batch.Items[i].ID == itemID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return BatchView{}, ErrItemNotFound
	}
	target := batch.batch.Items[idx]
	switch target.State {
	case ItemStateQueued, ItemStateInterrupted:
		if session.active[target.ID] != nil {
			return BatchView{}, ErrInvalidTransition
		}
	default:
		return BatchView{}, ErrInvalidTransition
	}
	// Place target right at index 0 (or after any already-completed/active items
	// doesn't hurt, placing ahead of any other queued/interrupted items ensures
	// nextUnclaimedItemLocked finds it first inside this batch).
	insertAt := 0
	for i := 0; i < len(batch.batch.Items); i++ {
		st := batch.batch.Items[i].State
		if st == ItemStateQueued || st == ItemStateInterrupted {
			insertAt = i
			break
		}
		insertAt = i + 1
	}
	if idx != insertAt {
		without := make([]TransferItem, 0, len(batch.batch.Items))
		without = append(without, batch.batch.Items[:idx]...)
		without = append(without, batch.batch.Items[idx+1:]...)
		if insertAt > idx {
			insertAt--
		}
		updated := make([]TransferItem, 0, len(batch.batch.Items))
		updated = append(updated, without[:insertAt]...)
		updated = append(updated, target)
		updated = append(updated, without[insertAt:]...)
		for i := range updated {
			updated[i].Sequence = i
		}
		batch.batch.Items = updated
	}
	c.moveBatchFrontLocked(session, batchID)
	c.notifyLocked()
	if err := c.commitBatchLocked(batch); err != nil {
		return BatchView{}, err
	}
	return batch.batch.View(), nil
}

// PrioritizeBatchNext moves batchID ahead of other queued batches in the session.
func (c *Coordinator) PrioritizeBatchNext(sessionKey, batchID string) (BatchView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return BatchView{}, err
	}
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err != nil {
		return BatchView{}, err
	}
	c.moveBatchFrontLocked(session, batchID)
	c.notifyLocked()
	return batch.batch.View(), nil
}

func (c *Coordinator) moveBatchFrontLocked(session *coordinatorSession, batchID string) {
	pos := -1
	for i, id := range session.batches {
		if id == batchID {
			pos = i
			break
		}
	}
	if pos <= 0 {
		return
	}
	without := make([]string, 0, len(session.batches))
	without = append(without, session.batches[:pos]...)
	without = append(without, session.batches[pos+1:]...)
	// Move directly ahead of batches without currently active leases, or position 0.
	insertAt := len(without)
	for i, id := range without {
		b := c.batches[id]
		if b == nil {
			continue
		}
		if !c.batchHasActiveLocked(session, id) {
			insertAt = i
			break
		}
	}
	reordered := make([]string, 0, len(session.batches))
	reordered = append(reordered, without[:insertAt]...)
	reordered = append(reordered, batchID)
	reordered = append(reordered, without[insertAt:]...)
	session.batches = reordered
}

// QueueStatus returns queue state and immutable batch snapshots.
func (c *Coordinator) QueueStatus(sessionKey string) (QueueSnapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return QueueSnapshot{}, err
	}
	out := QueueSnapshot{
		Closed:          session.closed,
		Paused:          session.paused,
		ActiveCount:     len(session.active),
		ConcurrencyMode: c.concurrencyMode,
		MaxConcurrency:  c.maxConcurrentStreams,
	}
	for _, id := range session.batches {
		if batch, ok := c.batches[id]; ok {
			out.Batches = append(out.Batches, batch.batch.View())
			for _, it := range batch.batch.Items {
				if al := session.active[it.ID]; al != nil && al.BatchID == id {
					out.ActiveLeaseIDs = append(out.ActiveLeaseIDs, al.LeaseID)
					if out.ActiveLeaseID == "" {
						out.ActiveLeaseID = al.LeaseID
					}
				}
			}
		}
	}
	return out, nil
}

// ActiveLeaseFor returns the active lease for a session if it matches batchID and itemID.
func (c *Coordinator) ActiveLeaseFor(sessionKey, batchID, itemID string) (TransferLease, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	session := c.sessions[sessionKey]
	if session == nil || len(session.active) == 0 {
		return TransferLease{}, false
	}
	if al := session.active[itemID]; al != nil && al.BatchID == batchID {
		return al.TransferLease, true
	}
	return TransferLease{}, false
}

// CloseSession cancels and closes a session. It is idempotent and prevents
// later claims or retries. Active non-publishing cancellation callbacks run unlocked.
func (c *Coordinator) CloseSession(sessionKey string) error {
	var cancels []context.CancelFunc
	c.mu.Lock()
	session, ok := c.sessions[sessionKey]
	if !ok {
		c.mu.Unlock()
		return ErrSessionClosed
	}
	if session.closed {
		c.mu.Unlock()
		return nil
	}
	session.closed = true
	for itemID, al := range session.active {
		if al.publishing {
			continue
		}
		if al.cancel != nil {
			cancels = append(cancels, al.cancel)
		}
		delete(session.active, itemID)
	}
	for _, id := range session.batches {
		if batch := c.batches[id]; batch != nil {
			var batchHasPublishing bool
			for i := range batch.batch.Items {
				item := &batch.batch.Items[i]
				if al := session.active[item.ID]; al != nil && al.publishing && al.BatchID == id {
					batchHasPublishing = true
					continue
				}
				if item.State != ItemStateCompleted && item.State != ItemStateSkipped && item.State != ItemStateRejected && item.State != ItemStateCanceled && item.State != ItemStateDiscarded {
					if item.Transferred > 0 {
						batch.batch.TransferredBytes -= item.Transferred
						item.Transferred = 0
					}
					item.State = ItemStateCanceled
					item.Error = "session closed"
				}
			}
			if !batchHasPublishing {
				if batch.batch.State != BatchStateCompleted && batch.batch.State != BatchStateRejected {
					batch.batch.State = BatchStateCanceled
					batch.batch.Error = "session closed"
					if batch.batch.CompletedAt.IsZero() {
						batch.batch.CompletedAt = c.now()
					}
				}
			}
		}
	}
	closed := make([]TransferBatch, 0, len(session.batches))
	for _, id := range session.batches {
		if batch := c.batches[id]; batch != nil {
			closed = append(closed, batch.batch)
		}
	}
	commitErr := c.commitLocked(LifecycleEvent{
		Kind: LifecycleSessionClosed, BatchID: "", Batches: closed,
	})
	c.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	if commitErr != nil {
		return commitErr
	}
	return nil
}

// Close stops the coordinator and closes every active session.
func (c *Coordinator) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	var cancels []context.CancelFunc
	for _, session := range c.sessions {
		if session.closed {
			continue
		}
		session.closed = true
		for itemID, al := range session.active {
			if al.publishing {
				continue
			}
			if al.cancel != nil {
				cancels = append(cancels, al.cancel)
			}
			delete(session.active, itemID)
		}
		for _, id := range session.batches {
			if batch := c.batches[id]; batch != nil {
				var batchHasPublishing bool
				for i := range batch.batch.Items {
					item := &batch.batch.Items[i]
					if al := session.active[item.ID]; al != nil && al.publishing && al.BatchID == id {
						batchHasPublishing = true
						continue
					}
					if item.State != ItemStateCompleted && item.State != ItemStateRejected && item.State != ItemStateCanceled && item.State != ItemStateDiscarded {
						if item.Transferred > 0 {
							batch.batch.TransferredBytes -= item.Transferred
							item.Transferred = 0
						}
						item.State = ItemStateCanceled
						item.Error = "coordinator closed"
					}
				}
				if !batchHasPublishing {
					if batch.batch.State != BatchStateCompleted && batch.batch.State != BatchStateRejected {
						batch.batch.State = BatchStateCanceled
						batch.batch.Error = "coordinator closed"
						if batch.batch.CompletedAt.IsZero() {
							batch.batch.CompletedAt = c.now()
						}
					}
				}
			}
		}
	}
	c.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (c *Coordinator) endBatch(sessionKey, batchID string, state BatchState, approval ApprovalState, itemState ItemState) (BatchView, error) {
	var cancels []context.CancelFunc
	var view BatchView
	c.mu.Lock()
	batch, err := c.ownedBatchLocked(sessionKey, batchID)
	if err == nil {
		if batch.batch.State == BatchStateCompleted || batch.batch.State == BatchStateRejected || batch.batch.State == BatchStateCanceled {
			err = ErrInvalidTransition
		} else {
			session := c.sessions[sessionKey]
			hasPublishing := false
			for i := range batch.batch.Items {
				item := &batch.batch.Items[i]
				if al := session.active[item.ID]; al != nil && al.BatchID == batchID {
					if al.publishing {
						hasPublishing = true
						continue
					}
					if al.cancel != nil {
						cancels = append(cancels, al.cancel)
					}
					delete(session.active, item.ID)
				}
				if item.State != ItemStateCompleted && item.State != ItemStateSkipped && item.State != ItemStateRejected && item.State != ItemStateCanceled && item.State != ItemStateFailed && item.State != ItemStateDiscarded {
					if item.Transferred > 0 {
						batch.batch.TransferredBytes -= item.Transferred
						item.Transferred = 0
					}
					item.State = itemState
					item.Error = string(state)
				}
			}
			if approval != "" {
				batch.batch.ApprovalState = approval
			}
			if session.paused {
				session.paused = false
			}
			if !hasPublishing {
				batch.batch.State = state
				batch.batch.Error = string(state)
				if batch.batch.CompletedAt.IsZero() {
					batch.batch.CompletedAt = c.now()
				}
			}
			view = batch.batch.View()
			if commitErr := c.commitBatchLocked(batch); commitErr != nil {
				err = commitErr
			}
		}
	}
	c.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	if err != nil {
		return BatchView{}, err
	}
	return view, nil
}

func (c *Coordinator) sessionLocked(sessionKey string) *coordinatorSession {
	session := c.sessions[sessionKey]
	if session == nil {
		session = &coordinatorSession{active: make(map[string]*activeLease)}
		c.sessions[sessionKey] = session
	}
	return session
}

func (c *Coordinator) ensureActiveLocked(session *coordinatorSession) map[string]*activeLease {
	if session.active == nil {
		session.active = make(map[string]*activeLease)
	}
	return session.active
}

func findLeaseLocked(session *coordinatorSession, lease TransferLease) *activeLease {
	if session == nil || session.active == nil {
		return nil
	}
	al := session.active[lease.ItemID]
	if sameLease(al, lease) {
		return al
	}
	return nil
}

func (c *Coordinator) batchHasActiveLocked(session *coordinatorSession, batchID string) bool {
	if session == nil || len(session.active) == 0 {
		return false
	}
	for _, al := range session.active {
		if al.BatchID == batchID {
			return true
		}
	}
	return false
}

func (c *Coordinator) effectiveConcurrencyLimitLocked(session *coordinatorSession, candidate *TransferItem) int {
	limit := c.maxConcurrentStreams
	if limit <= 0 {
		limit = DefaultConcurrentStreams
	} else if limit > MaxConcurrentStreamsCap {
		limit = MaxConcurrentStreamsCap
	}
	if c.concurrencyMode == ConcurrencyManual {
		return limit
	}
	// Auto mode: keep large files (>= 100 MiB) sequential by default, allow conservative
	// medium-file concurrency (<= 2), and full bounded parallelism (up to maxStreams)
	// for small files (< 10 MiB).
	if candidate != nil && candidate.DeclaredSize >= LargeFileThresholdBytes {
		return 1
	}
	for _, al := range session.active {
		if al.DeclaredSize >= LargeFileThresholdBytes {
			return 1
		}
	}
	isMedium := candidate != nil && candidate.DeclaredSize >= SmallFileThresholdBytes
	if !isMedium {
		for _, al := range session.active {
			if al.DeclaredSize >= SmallFileThresholdBytes {
				isMedium = true
				break
			}
		}
	}
	if isMedium && limit > 2 {
		return 2
	}
	return limit
}

func (c *Coordinator) canClaimLocked(session *coordinatorSession, candidate *TransferItem) bool {
	if candidate != nil && session.active[candidate.ID] != nil {
		return false
	}
	return len(session.active) < c.effectiveConcurrencyLimitLocked(session, candidate)
}

func (c *Coordinator) sessionForOperationLocked(sessionKey string) (*coordinatorSession, error) {
	if c.closed {
		return nil, ErrCoordinatorClosed
	}
	session := c.sessions[sessionKey]
	if session == nil {
		return nil, ErrWrongSession
	}
	if session.closed {
		return nil, ErrSessionClosed
	}
	return session, nil
}

func (c *Coordinator) ownedBatchLocked(sessionKey, batchID string) (*coordinatorBatch, error) {
	session, err := c.sessionForOperationLocked(sessionKey)
	if err != nil {
		return nil, err
	}
	batch, ok := c.batches[batchID]
	if !ok {
		return nil, ErrBatchNotFound
	}
	if batch.batch.SessionKey != sessionKey {
		return nil, ErrBatchNotFound
	}
	if session == nil {
		return nil, ErrWrongSession
	}
	return batch, nil
}

func (c *Coordinator) nextUnclaimedItemLocked(session *coordinatorSession) (*TransferItem, *coordinatorBatch, error) {
	for _, batchID := range session.batches {
		batch := c.batches[batchID]
		if batch == nil {
			continue
		}
		if batch.batch.State == BatchStatePending || batch.batch.State == BatchStateRejected || batch.batch.State == BatchStateCanceled || batch.batch.State == BatchStateCompleted || batch.batch.State == BatchStatePaused {
			continue
		}
		if batch.batch.State == BatchStateFailed && !session.paused {
			// Ended by FailBatch: terminal, and it must not block later batches.
			continue
		}
		for i := range batch.batch.Items {
			item := &batch.batch.Items[i]
			switch item.State {
			case ItemStateQueued, ItemStateInterrupted, ItemStateTransferring:
				if session.active[item.ID] != nil {
					continue
				}
				return item, batch, nil
			case ItemStateFailed:
				if !session.paused && strings.HasPrefix(item.Error, "quarantined:") {
					continue
				}
				return nil, nil, ErrQueuePaused
			case ItemStatePaused:
				// Individual paused items do not block later eligible items in the batch.
				continue
			case ItemStatePending, ItemStateApproved:
				return nil, nil, ErrNoEligibleItem
			}
		}
	}
	return nil, nil, ErrNoEligibleItem
}

func (c *Coordinator) itemForLeaseLocked(lease TransferLease) (*TransferItem, *coordinatorBatch, error) {
	batch := c.batches[lease.BatchID]
	if batch == nil || batch.batch.SessionKey == "" {
		return nil, nil, ErrLeaseInvalid
	}
	item := findItem(&batch.batch, lease.ItemID)
	if item == nil {
		return nil, nil, ErrLeaseInvalid
	}
	if item.State != ItemStateTransferring {
		return nil, nil, ErrLeaseInvalid
	}
	return item, batch, nil
}

func findItem(batch *TransferBatch, itemID string) *TransferItem {
	for i := range batch.Items {
		if batch.Items[i].ID == itemID {
			return &batch.Items[i]
		}
	}
	return nil
}

func sameLease(active *activeLease, lease TransferLease) bool {
	return active != nil && active.LeaseID == lease.LeaseID &&
		active.BatchID == lease.BatchID && active.ItemID == lease.ItemID
}

func allItemsCompleted(items []TransferItem) bool {
	for _, item := range items {
		if item.State != ItemStateCompleted && item.State != ItemStateSkipped {
			return false
		}
	}
	return true
}

// allItemsTerminal reports whether no item still has work to do. Canceled,
// rejected, skipped and failed items are terminal too: an intentional
// cancellation or duplicate skip must not keep a batch alive forever.
func allItemsTerminal(items []TransferItem) bool {
	for _, item := range items {
		switch item.State {
		case ItemStateCompleted, ItemStateSkipped, ItemStateCanceled, ItemStateRejected, ItemStateFailed, ItemStateDiscarded:
		default:
			return false
		}
	}
	return true
}

func hasFailedItem(items []TransferItem) bool {
	for _, item := range items {
		if item.State == ItemStateFailed {
			return true
		}
	}
	return false
}

// finishBatchLocked moves a batch to its terminal state once every item is
// terminal. A batch with any intentionally canceled item is "canceled" (not
// "failed"), preserving the completed items and their byte counts. Callers
// must hold the coordinator mutex.
func (c *Coordinator) finishBatchLocked(batch *coordinatorBatch) {
	if allItemsCompleted(batch.batch.Items) {
		batch.batch.State = BatchStateCompleted
	} else if hasFailedItem(batch.batch.Items) {
		batch.batch.State = BatchStateFailed
	} else {
		batch.batch.State = BatchStateCanceled
	}
	if batch.batch.CompletedAt.IsZero() {
		batch.batch.CompletedAt = c.now()
	}
}

func (c *Coordinator) recomputeBatchTerminalStateLocked(batch *coordinatorBatch) {
	if allItemsTerminal(batch.batch.Items) {
		c.finishBatchLocked(batch)
		return
	}
	// An unapproved batch stays pending: canceling one of its items must not
	// release the rest to the phone before the desktop decision. A failed
	// batch keeps its terminal state (FailBatch already decided it).
	switch batch.batch.State {
	case BatchStatePending, BatchStateFailed:
		return
	}
	if batch.batch.ApprovalState == ApprovalPending {
		batch.batch.State = BatchStatePending
		return
	}
	for _, it := range batch.batch.Items {
		if it.State == ItemStateTransferring {
			batch.batch.State = BatchStateTransferring
			return
		}
	}
	batch.batch.State = BatchStateQueued
}
