package main

import (
	"fmt"
	"os"

	"github.com/itsyamin/flitnix/internal/shellint"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// GetFileManagerIntegrationStatus reports whether Flitnix is registered in the
// OS "Open With" dialog and file-manager right-click Share menus.
func (a *App) GetFileManagerIntegrationStatus() shellint.Status {
	exe, _ := os.Executable()
	return shellint.GetStatus(exe)
}

// InstallFileManagerIntegration registers user-scoped "Open With Flitnix" and
// "Share with Flitnix" entries for files and folders (no root/admin required).
func (a *App) InstallFileManagerIntegration() (shellint.Status, error) {
	exe, _ := os.Executable()
	return shellint.Install(exe, a.trayIcon)
}

// RemoveFileManagerIntegration removes user-scoped file-manager integration
// entries installed by InstallFileManagerIntegration.
func (a *App) RemoveFileManagerIntegration() (shellint.Status, error) {
	exe, _ := os.Executable()
	return shellint.Uninstall(exe)
}

// handleExternalShareAdded notifies the UI, focuses the Personal Transfer tab,
// brings the window forward, and ensures a sharing session is active so files
// opened from the OS file manager are immediately ready to share via QR.
func (a *App) handleExternalShareAdded(views []SharedSourceView, err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "flitnix: OS share integration partial error: %v\n", err)
	}
	a.startupMu.Lock()
	ctx := a.ctx
	a.startupMu.Unlock()

	hasGUI := ctx != nil && ctx.Value("frontend") != nil
	if len(views) > 0 && hasGUI {
		names := make([]string, 0, len(views))
		for _, v := range views {
			if v.Name != "" {
				names = append(names, v.Name)
			}
		}
		runtime.EventsEmit(ctx, "shares:added", map[string]any{
			"count":    len(views),
			"names":    names,
			"focusTab": "personal",
		})
	}
	a.bringToFront()

	if len(views) > 0 && hasGUI && a.sessions != nil && a.sessions.Len() == 0 {
		a.bgWg.Add(1)
		go func() {
			defer a.bgWg.Done()
			a.autoStartSessionIfIdle()
		}()
	}
}

// autoStartSessionIfIdle starts a single default sharing session when no
// session is active and no other auto-start attempt is already in flight.
func (a *App) autoStartSessionIfIdle() {
	if a.sessions == nil || a.sessions.Len() > 0 {
		return
	}
	if !a.autoStartBusy.CompareAndSwap(false, true) {
		return
	}
	defer a.autoStartBusy.Store(false)
	if a.sessions.Len() > 0 {
		return
	}
	if _, sErr := a.StartSession(""); sErr != nil {
		fmt.Fprintf(os.Stderr, "flitnix: auto-start share session failed: %v\n", sErr)
	}
}
