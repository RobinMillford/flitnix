package schedule

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestSchedulerPersistenceRescheduleCancelAndDueClaim(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	cur := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}

	st, err := NewStore(dir, clock)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	if _, err := st.Schedule(ScheduledTransfer{Address: "", Paths: []string{"/tmp/a"}}); !errors.Is(err, ErrInvalidScheduleReq) {
		t.Fatalf("expected invalid schedule error, got %v", err)
	}

	job1, err := st.Schedule(ScheduledTransfer{
		PeerName:    "Workstation",
		Address:     "192.168.1.25",
		Port:        43821,
		Paths:       []string{"/tmp/report.pdf"},
		ScheduledAt: cur.Add(10 * time.Minute),
	})
	if err != nil {
		t.Fatalf("Schedule job1: %v", err)
	}

	job2, err := st.Schedule(ScheduledTransfer{
		PeerName:    "Backup Box",
		Address:     "192.168.1.30",
		Port:        43821,
		Paths:       []string{"/tmp/photos.zip"},
		ScheduledAt: cur.Add(20 * time.Minute),
	})
	if err != nil {
		t.Fatalf("Schedule job2: %v", err)
	}

	// Simulate application restart before due time: jobs must persist cleanly.
	restarted, err := NewStore(dir, clock)
	if err != nil {
		t.Fatalf("NewStore after restart: %v", err)
	}
	if list := restarted.List(); len(list) != 2 {
		t.Fatalf("persisted list len = %d, want 2", len(list))
	}

	// Reschedule job2 earlier and cancel job1.
	resched, err := restarted.Reschedule(job2.ID, cur.Add(5*time.Minute))
	if err != nil || !resched.ScheduledAt.Equal(cur.Add(5*time.Minute)) {
		t.Fatalf("Reschedule: %+v, err=%v", resched, err)
	}
	if _, err := restarted.Cancel(job1.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	// Not due yet at +4m.
	mu.Lock()
	cur = cur.Add(4 * time.Minute)
	mu.Unlock()
	if due := restarted.ClaimDue(4); len(due) != 0 {
		t.Fatalf("expected 0 due at +4m, got %d", len(due))
	}

	// Due at +5m -> ClaimDue returns job2 once and moves it to StateRunning.
	mu.Lock()
	cur = cur.Add(1 * time.Minute)
	mu.Unlock()
	due := restarted.ClaimDue(4)
	if len(due) != 1 || due[0].ID != job2.ID || due[0].State != StateRunning {
		t.Fatalf("ClaimDue at +5m = %+v, want %q running", due, job2.ID)
	}
	if again := restarted.ClaimDue(4); len(again) != 0 {
		t.Fatalf("expected second ClaimDue to return empty, got %d", len(again))
	}

	restarted.MarkOutcome(job2.ID, "peer-job-123", "")
	got, ok := restarted.Get(job2.ID)
	if !ok || got.State != StateCompleted || got.TransferJobID != "peer-job-123" {
		t.Fatalf("final job2 state = %+v, ok=%v", got, ok)
	}
}

func TestMarkDispatchedKeepsJobRunningUntilOutcome(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	st, err := NewStore(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	job, err := st.Schedule(ScheduledTransfer{
		Address:     "192.168.1.50",
		Paths:       []string{"/tmp/report.pdf"},
		ScheduledAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if due := st.ClaimDue(1); len(due) != 1 || due[0].ID != job.ID {
		t.Fatalf("ClaimDue = %+v", due)
	}
	if err := st.MarkDispatched(job.ID, "peer-dispatch-1"); err != nil {
		t.Fatalf("MarkDispatched: %v", err)
	}
	got, ok := st.Get(job.ID)
	if !ok || got.State != StateRunning || got.TransferJobID != "peer-dispatch-1" {
		t.Fatalf("state after dispatch = %+v, ok=%v; want running with transfer ID", got, ok)
	}

	// A restart must still treat an interrupted dispatch as failed, not completed.
	restarted, err := NewStore(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	got, ok = restarted.Get(job.ID)
	if !ok || got.State != StateFailed {
		t.Fatalf("state after restart = %+v, ok=%v; want failed", got, ok)
	}

	// Explicit outcomes still finalize the job.
	if err := restarted.MarkOutcome(job.ID, "peer-dispatch-1", "transfer failed"); err != nil {
		t.Fatalf("MarkOutcome: %v", err)
	}
	got, _ = restarted.Get(job.ID)
	if got.State != StateFailed || got.Error != "transfer failed" {
		t.Fatalf("final state = %+v", got)
	}
}
