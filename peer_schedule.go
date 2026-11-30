package main

import (
	"context"
	"errors"
	"time"

	"github.com/itsyamin/flitnix/internal/schedule"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// SchedulePeerTransferRequest describes a scheduled future desktop-to-desktop transfer.
type SchedulePeerTransferRequest struct {
	Address        string   `json:"address"`
	Port           int      `json:"port,omitempty"`
	ExpectedHostID string   `json:"expectedHostId,omitempty"`
	ExpectedPubKey string   `json:"expectedPubKey,omitempty"`
	PeerName       string   `json:"peerName,omitempty"`
	ShortCode      string   `json:"shortCode,omitempty"`
	PairingToken   string   `json:"pairingToken,omitempty"`
	Paths          []string `json:"paths"`
	ScheduledAtISO string   `json:"scheduledAtIso"`
}

func (a *App) emitScheduleUpdated() {
	if a.ctx != nil && a.ctx.Value("frontend") != nil {
		runtime.EventsEmit(a.ctx, "schedule:updated", a.ListScheduledTransfers())
	}
}

func (a *App) wakeScheduler() {
	if a.scheduleWake == nil {
		return
	}
	select {
	case a.scheduleWake <- struct{}{}:
	default:
	}
}

// SchedulePeerTransfer validates and persists a scheduled desktop-to-desktop transfer.
func (a *App) SchedulePeerTransfer(req SchedulePeerTransferRequest) (schedule.ScheduledTransfer, error) {
	if a.scheduler == nil {
		return schedule.ScheduledTransfer{}, errors.New("scheduled transfer store unavailable")
	}
	at, err := time.Parse(time.RFC3339, req.ScheduledAtISO)
	if err != nil {
		return schedule.ScheduledTransfer{}, errors.New("invalid scheduled time format (expected RFC3339 timestamp)")
	}
	job, err := a.scheduler.Schedule(schedule.ScheduledTransfer{
		PeerHostID:     req.ExpectedHostID,
		PeerName:       req.PeerName,
		Address:        req.Address,
		Port:           req.Port,
		ExpectedPubKey: req.ExpectedPubKey,
		ShortCode:      req.ShortCode,
		PairingToken:   req.PairingToken,
		Paths:          req.Paths,
		ScheduledAt:    at,
	})
	if err != nil {
		return schedule.ScheduledTransfer{}, err
	}
	a.wakeScheduler()
	a.emitScheduleUpdated()
	return job, nil
}

// ListScheduledTransfers returns all local scheduled peer transfers sorted by execution time.
func (a *App) ListScheduledTransfers() []schedule.ScheduledTransfer {
	if a.scheduler == nil {
		return []schedule.ScheduledTransfer{}
	}
	list := a.scheduler.List()
	if list == nil {
		return []schedule.ScheduledTransfer{}
	}
	return list
}

// RescheduleTransfer moves a scheduled, failed, or canceled job to a new timestamp.
func (a *App) RescheduleTransfer(id, scheduledAtISO string) (schedule.ScheduledTransfer, error) {
	if a.scheduler == nil {
		return schedule.ScheduledTransfer{}, errors.New("scheduled transfer store unavailable")
	}
	at, err := time.Parse(time.RFC3339, scheduledAtISO)
	if err != nil {
		return schedule.ScheduledTransfer{}, errors.New("invalid scheduled time format (expected RFC3339 timestamp)")
	}
	job, err := a.scheduler.Reschedule(id, at)
	if err != nil {
		return schedule.ScheduledTransfer{}, err
	}
	a.wakeScheduler()
	a.emitScheduleUpdated()
	return job, nil
}

// CancelScheduledTransfer cancels a scheduled transfer before it begins running.
func (a *App) CancelScheduledTransfer(id string) (schedule.ScheduledTransfer, error) {
	if a.scheduler == nil {
		return schedule.ScheduledTransfer{}, errors.New("scheduled transfer store unavailable")
	}
	job, err := a.scheduler.Cancel(id)
	if err != nil {
		return schedule.ScheduledTransfer{}, err
	}
	a.emitScheduleUpdated()
	return job, nil
}

// DeleteScheduledTransfer removes a finished or canceled scheduled entry.
func (a *App) DeleteScheduledTransfer(id string) error {
	if a.scheduler == nil {
		return errors.New("scheduled transfer store unavailable")
	}
	if err := a.scheduler.Delete(id); err != nil {
		return err
	}
	a.emitScheduleUpdated()
	return nil
}

func (a *App) runSchedulerLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	// Process any due jobs shortly after startup without blocking Wails init.
	a.dispatchDueScheduledTransfers(ctx)

	for {
		select {
		case <-ctx.Done():
			return
		case <-a.scheduleWake:
			a.dispatchDueScheduledTransfers(ctx)
		case <-ticker.C:
			a.dispatchDueScheduledTransfers(ctx)
		}
	}
}

func (a *App) dispatchDueScheduledTransfers(ctx context.Context) {
	if a.scheduler == nil {
		return
	}
	due := a.scheduler.ClaimDue(2)
	if len(due) == 0 {
		return
	}
	a.emitScheduleUpdated()
	for _, sjob := range due {
		jobCopy := sjob
		go a.executeScheduledPeerTransfer(ctx, jobCopy)
	}
}

func (a *App) executeScheduledPeerTransfer(ctx context.Context, sjob schedule.ScheduledTransfer) {
	if a.scheduler == nil {
		return
	}
	peerJob, err := a.ConnectAndSendToPeer(PeerSendRequest{
		Address:        sjob.Address,
		Port:           sjob.Port,
		ExpectedHostID: sjob.PeerHostID,
		ExpectedPubKey: sjob.ExpectedPubKey,
		PeerName:       sjob.PeerName,
		ShortCode:      sjob.ShortCode,
		PairingToken:   sjob.PairingToken,
		Paths:          sjob.Paths,
	})
	if err != nil {
		_ = a.scheduler.MarkOutcome(sjob.ID, "", err.Error())
		a.emitScheduleUpdated()
		return
	}
	// Dispatch is not completion: record the peer job ID but keep the scheduled
	// job running until the transfer reaches a terminal state.
	if err := a.scheduler.MarkDispatched(sjob.ID, peerJob.ID); err != nil {
		_ = a.scheduler.MarkOutcome(sjob.ID, peerJob.ID, "could not record dispatched transfer: "+err.Error())
		a.emitScheduleUpdated()
		return
	}
	a.emitScheduleUpdated()

	// Also monitor peer transfer completion to reflect failures accurately if offline/rejected.
	t := time.NewTicker(1 * time.Second)
	defer t.Stop()
	deadline := time.NewTimer(6 * time.Minute)
	defer deadline.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = a.scheduler.MarkOutcome(sjob.ID, peerJob.ID, "interrupted by application shutdown")
			a.emitScheduleUpdated()
			return
		case <-deadline.C:
			_ = a.scheduler.MarkOutcome(sjob.ID, peerJob.ID, "timed out waiting for peer transfer completion")
			a.emitScheduleUpdated()
			return
		case <-t.C:
			if a.peerMgr == nil {
				return
			}
			a.peerMgr.jobsMu.Lock()
			pj := a.peerMgr.jobs[peerJob.ID]
			var st, perr string
			if pj != nil {
				st = pj.State
				perr = pj.Error
			}
			a.peerMgr.jobsMu.Unlock()
			switch st {
			case "completed":
				_ = a.scheduler.MarkOutcome(sjob.ID, peerJob.ID, "")
				a.emitScheduleUpdated()
				return
			case "failed", "canceled":
				if perr == "" {
					perr = "peer transfer " + st
				}
				_ = a.scheduler.MarkOutcome(sjob.ID, peerJob.ID, perr)
				a.emitScheduleUpdated()
				return
			}
		}
	}
}
