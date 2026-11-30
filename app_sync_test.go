package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/itsyamin/flitnix/internal/devices"
	flitsync "github.com/itsyamin/flitnix/internal/sync"
)

func TestAppWatchFolderManagementAndPolicyEnforcement(t *testing.T) {
	app := newIsolatedApp(t)
	t.Cleanup(func() { app.shutdown(context.Background()) })
	app.startup(context.Background())

	watchDir := filepath.Join(t.TempDir(), "ProjectSync")
	if err := os.MkdirAll(watchDir, 0o755); err != nil {
		t.Fatal(err)
	}

	pub, _, _ := devices.GenerateKeyPair()
	dev, err := app.devicesStore.Add("PeerDesktop", pub, false) // AutoApprove=false initially
	if err != nil {
		t.Fatal(err)
	}

	// Must reject adding watch folder for peer without AutoApprove=true.
	if _, err := app.AddWatchFolder(WatchFolderConfigRequest{
		Name:         "ProjectSync",
		LocalPath:    watchDir,
		PeerDeviceID: dev.ID,
		PeerAddress:  "192.168.1.99:43821",
		Direction:    flitsync.DirectionOneWaySend,
		Enabled:      true,
	}); err == nil {
		t.Fatalf("expected error adding watch folder when peer lacks AutoApprove")
	}

	// Enable AutoApprove and register watch folder.
	if err := app.devicesStore.SetAutoApprove(dev.ID, true); err != nil {
		t.Fatal(err)
	}
	wf, err := app.AddWatchFolder(WatchFolderConfigRequest{
		Name:         "ProjectSync",
		LocalPath:    watchDir,
		PeerDeviceID: dev.ID,
		PeerAddress:  "192.168.1.99:43821",
		Direction:    flitsync.DirectionOneWaySend,
		Enabled:      true,
	})
	if err != nil {
		t.Fatalf("AddWatchFolder failed: %v", err)
	}
	if wf.TwoWayDeleteAuthorized {
		t.Fatalf("twoWayDeleteAuthorized must default to false")
	}

	// Authorizing two-way delete on one-way folder must fail.
	if _, err := app.SetWatchFolderTwoWayDelete(wf.ID, true); err == nil {
		t.Fatalf("expected error authorizing two-way delete on one-way folder")
	}

	// Pause, resume, disable, and remove controls.
	paused, err := app.PauseWatchFolder(wf.ID)
	if err != nil || !paused.Paused || paused.State != flitsync.StatePaused {
		t.Fatalf("PauseWatchFolder unexpected: %+v err=%v", paused, err)
	}
	resumed, err := app.ResumeWatchFolder(wf.ID)
	if err != nil || resumed.Paused || resumed.State != flitsync.StateIdle {
		t.Fatalf("ResumeWatchFolder unexpected: %+v err=%v", resumed, err)
	}
	disabled, err := app.SetWatchFolderEnabled(wf.ID, false)
	if err != nil || disabled.Enabled || disabled.State != flitsync.StateDisabled {
		t.Fatalf("SetWatchFolderEnabled unexpected: %+v err=%v", disabled, err)
	}
	if err := app.RemoveWatchFolder(wf.ID); err != nil {
		t.Fatalf("RemoveWatchFolder: %v", err)
	}
	if len(app.ListWatchFolders()) != 0 {
		t.Fatalf("expected 0 watch folders after removal")
	}
}
