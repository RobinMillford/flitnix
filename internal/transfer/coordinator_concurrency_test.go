package transfer

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

func createSizedApprovedBatch(t *testing.T, c *Coordinator, sessionKey string, sizes ...int64) BatchView {
	t.Helper()
	items := make([]ManifestItem, 0, len(sizes))
	for i, sz := range sizes {
		items = append(items, ManifestItem{
			DisplayName: fmt.Sprintf("file-%02d.bin", i),
			Size:        sz,
		})
	}
	b, err := c.CreateBatch(sessionKey, BatchManifest{
		Direction: DirectionPhoneToDesktop,
		Kind:      BatchKindFiles,
		Items:     items,
	})
	if err != nil {
		t.Fatalf("CreateBatch: %v", err)
	}
	if _, err := c.ApproveBatch(sessionKey, b.ID); err != nil {
		t.Fatalf("ApproveBatch: %v", err)
	}
	return b
}

func TestCoordinatorAdaptiveConcurrencyPolicies(t *testing.T) {
	t.Run("AutoSmallFilesUpTo4", func(t *testing.T) {
		c := NewCoordinator(CoordinatorConfig{})
		b := createSizedApprovedBatch(t, c, "s", 1024, 1024, 1024, 1024, 1024)

		var leases []TransferLease
		for i := 0; i < 4; i++ {
			l, err := c.ClaimNext("s")
			if err != nil {
				t.Fatalf("claim %d: %v", i, err)
			}
			leases = append(leases, l)
		}
		if _, err := c.ClaimNext("s"); !errors.Is(err, ErrNoEligibleItem) {
			t.Fatalf("5th concurrent claim = %v, want ErrNoEligibleItem", err)
		}
		snap, err := c.QueueStatus("s")
		if err != nil || snap.ActiveCount != 4 || len(snap.ActiveLeaseIDs) != 4 {
			t.Fatalf("QueueStatus = %+v, err=%v", snap, err)
		}
		if err := c.UpdateItemProgress("s", leases[0], b.Items[0].DeclaredSize); err != nil {
			t.Fatal(err)
		}
		if _, err := c.CompleteItem("s", leases[0], "sha"); err != nil {
			t.Fatal(err)
		}
		l5, err := c.ClaimNext("s")
		if err != nil || l5.ItemID != b.Items[4].ID {
			t.Fatalf("5th item after completion = %+v, err=%v", l5, err)
		}
	})

	t.Run("AutoMediumAndLargeSerialization", func(t *testing.T) {
		c := NewCoordinator(CoordinatorConfig{})
		_ = createSizedApprovedBatch(t, c, "s",
			SmallFileThresholdBytes+1, // medium 0
			SmallFileThresholdBytes+1, // medium 1
			SmallFileThresholdBytes+1, // medium 2
			LargeFileThresholdBytes,   // large 3
			1024,                      // small 4
		)

		l0, err := c.ClaimNext("s")
		if err != nil {
			t.Fatalf("medium 0 claim: %v", err)
		}
		l1, err := c.ClaimNext("s")
		if err != nil {
			t.Fatalf("medium 1 claim: %v", err)
		}
		// 3rd medium item must be throttled at medium concurrency cap (2).
		if _, err := c.ClaimNext("s"); !errors.Is(err, ErrNoEligibleItem) {
			t.Fatalf("3rd medium claim = %v, want ErrNoEligibleItem", err)
		}
		for _, l := range []TransferLease{l0, l1} {
			if err := c.UpdateItemProgress("s", l, l.DeclaredSize); err != nil {
				t.Fatal(err)
			}
			if _, err := c.CompleteItem("s", l, "sha"); err != nil {
				t.Fatal(err)
			}
		}

		// Claim 3rd medium item, then verify large item is blocked until medium finishes.
		l2, err := c.ClaimNext("s")
		if err != nil {
			t.Fatalf("medium 2 claim: %v", err)
		}
		if _, err := c.ClaimNext("s"); !errors.Is(err, ErrNoEligibleItem) {
			t.Fatalf("large while medium active = %v, want ErrNoEligibleItem", err)
		}
		_ = c.UpdateItemProgress("s", l2, l2.DeclaredSize)
		_, _ = c.CompleteItem("s", l2, "sha")

		// Now claim the large item; small trailing item must stay serialized behind it.
		l3, err := c.ClaimNext("s")
		if err != nil {
			t.Fatalf("large claim: %v", err)
		}
		if _, err := c.ClaimNext("s"); !errors.Is(err, ErrNoEligibleItem) {
			t.Fatalf("small while large active = %v, want ErrNoEligibleItem", err)
		}
		_ = c.UpdateItemProgress("s", l3, l3.DeclaredSize)
		_, _ = c.CompleteItem("s", l3, "sha")

		if l4, err := c.ClaimNext("s"); err != nil || l4.DeclaredSize != 1024 {
			t.Fatalf("trailing small claim = %+v, err=%v", l4, err)
		}
	})

	t.Run("ManualLimitClamped", func(t *testing.T) {
		c := NewCoordinator(CoordinatorConfig{ConcurrencyMode: ConcurrencyManual, MaxConcurrentStreams: 2})
		_ = createSizedApprovedBatch(t, c, "s", 10, 10, 10)
		if _, err := c.ClaimNext("s"); err != nil {
			t.Fatal(err)
		}
		if _, err := c.ClaimNext("s"); err != nil {
			t.Fatal(err)
		}
		if _, err := c.ClaimNext("s"); !errors.Is(err, ErrNoEligibleItem) {
			t.Fatalf("3rd claim under manual=2: %v, want ErrNoEligibleItem", err)
		}
		c.SetConcurrency(ConcurrencyManual, 99)
		mode, capStreams := c.ConcurrencyConfig()
		if mode != ConcurrencyManual || capStreams != MaxConcurrentStreamsCap {
			t.Fatalf("clamped config = (%s, %d)", mode, capStreams)
		}
	})
}

func TestCoordinatorQueueControlsPauseReorderPrioritize(t *testing.T) {
	c := NewCoordinator(CoordinatorConfig{ConcurrencyMode: ConcurrencyManual, MaxConcurrentStreams: 1})
	b1 := createSizedApprovedBatch(t, c, "s", 10, 20, 30)
	b2 := createSizedApprovedBatch(t, c, "s", 40)

	// Session pause/resume blocks and unblocks ClaimNext.
	if err := c.PauseSession("s"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ClaimNext("s"); !errors.Is(err, ErrQueuePaused) {
		t.Fatalf("ClaimNext while paused = %v, want ErrQueuePaused", err)
	}
	if err := c.ResumeSession("s"); err != nil {
		t.Fatal(err)
	}

	// Pause item 0 individually: item 1 should immediately become next eligible.
	if _, _, err := c.PauseItem("s", b1.ID, b1.Items[0].ID); err != nil {
		t.Fatal(err)
	}
	peek, err := c.PeekNext("s")
	if err != nil || peek.ID != b1.Items[1].ID {
		t.Fatalf("PeekNext after pausing item 0 = %q, err=%v, want %q", peek.ID, err, b1.Items[1].ID)
	}

	// Prioritize item 2 ahead of item 1 (after paused item 0).
	view, err := c.PrioritizeItemNext("s", b1.ID, b1.Items[2].ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Items[1].ID != b1.Items[2].ID {
		t.Fatalf("item order after PrioritizeItemNext index 1=%q, want %q", view.Items[1].ID, b1.Items[2].ID)
	}
	if nextAfterPrio, err := c.PeekNext("s"); err != nil || nextAfterPrio.ID != b1.Items[2].ID {
		t.Fatalf("PeekNext after PrioritizeItemNext = %q, err=%v, want %q", nextAfterPrio.ID, err, b1.Items[2].ID)
	}

	// Reorder rejects invalid ID lists and applies valid permutation.
	if _, err := c.ReorderBatchItems("s", b1.ID, []string{"missing"}); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("invalid reorder len = %v", err)
	}
	reordered, err := c.ReorderBatchItems("s", b1.ID, []string{b1.Items[1].ID, b1.Items[0].ID, b1.Items[2].ID})
	if err != nil {
		t.Fatal(err)
	}
	if reordered.Items[0].ID != b1.Items[1].ID || reordered.Items[1].ID != b1.Items[0].ID {
		t.Fatalf("unexpected reordered items: %+v", reordered.Items)
	}

	// Prioritize b2 ahead of b1; Resume item 0 later.
	if _, err := c.PrioritizeBatchNext("s", b2.ID); err != nil {
		t.Fatal(err)
	}
	nextLease, err := c.ClaimNext("s")
	if err != nil || nextLease.BatchID != b2.ID {
		t.Fatalf("ClaimNext after PrioritizeBatchNext = %+v, err=%v", nextLease, err)
	}
	_ = c.UpdateItemProgress("s", nextLease, nextLease.DeclaredSize)
	_, _ = c.CompleteItem("s", nextLease, "sha")

	if _, _, err := c.ResumeItem("s", b1.ID, b1.Items[0].ID); err != nil {
		t.Fatal(err)
	}
}

func TestCoordinatorConcurrentStressRaceSafe(t *testing.T) {
	c := NewCoordinator(CoordinatorConfig{ConcurrencyMode: ConcurrencyAuto, MaxConcurrentStreams: 4})
	const numItems = 60
	sizes := make([]int64, numItems)
	for i := range sizes {
		sizes[i] = 1024
	}
	b := createSizedApprovedBatch(t, c, "stress", sizes...)

	// Cancel a couple of items mid-flight and pause/resume another concurrently.
	var completed atomic.Int32
	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for {
				snap, err := c.QueueStatus("stress")
				if err != nil {
					return
				}
				if snap.ActiveCount > 4 {
					t.Errorf("active lease count exceeded cap 4: %d", snap.ActiveCount)
				}
				l, err := c.ClaimNext("stress")
				if errors.Is(err, ErrQueuePaused) {
					continue
				}
				if errors.Is(err, ErrNoEligibleItem) {
					bv, gErr := c.GetBatch("stress", b.ID)
					if gErr == nil && (bv.State == BatchStateCompleted || bv.State == BatchStateCanceled || bv.State == BatchStateFailed) {
						return
					}
					continue
				}
				if err != nil {
					return
				}
				ctx, cancel := context.WithCancel(context.Background())
				if rErr := c.RegisterCancellation("stress", l, cancel); rErr != nil {
					cancel()
					continue
				}
				if ctx.Err() != nil {
					continue
				}
				if err := c.UpdateItemProgress("stress", l, l.DeclaredSize); err != nil {
					continue
				}
				if err := c.MarkItemPublishing("stress", l); err != nil {
					continue
				}
				if _, err := c.CompleteItemCompact("stress", l, "ok"); err == nil {
					completed.Add(1)
				}
			}
		}(w)
	}

	// Concurrently exercise CancelItem + QueueStatus on tail items.
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = c.CancelItem("stress", b.ID, b.Items[numItems-1].ID)
		_, _ = c.QueueStatus("stress")
	}()

	wg.Wait()
	bv, err := c.GetBatch("stress", b.ID)
	if err != nil {
		t.Fatalf("final GetBatch: %v", err)
	}
	if bv.State != BatchStateCompleted && bv.State != BatchStateCanceled {
		t.Fatalf("unexpected final batch state = %s, completed=%d", bv.State, completed.Load())
	}
	snap, err := c.QueueStatus("stress")
	if err != nil || snap.ActiveCount != 0 {
		t.Fatalf("leaked active leases: %+v", snap)
	}
}
