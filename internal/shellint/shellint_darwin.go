//go:build darwin

package shellint

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	darwinWorkflowName = "Share with Flitnix.workflow"
	darwinLSRegister   = "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"
	darwinPBS          = "/System/Library/CoreServices/pbs"
)

func appBundlePath(execPath string) string {
	idx := strings.Index(execPath, ".app/")
	if idx > 0 {
		return execPath[:idx+4]
	}
	return ""
}

func userWorkflowPath(home string) string {
	return filepath.Join(home, "Library", "Services", darwinWorkflowName)
}

// GetStatus reports the current macOS Finder Open With & Quick Action status.
func GetStatus(execPath string) Status {
	exe, _ := ResolveExecutable(execPath)
	st := Status{
		Supported:  true,
		Platform:   "darwin",
		Executable: exe,
	}
	bundle := appBundlePath(exe)
	if bundle != "" {
		st.OpenWithInstalled = true
		st.Paths = append(st.Paths, bundle)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		wf := userWorkflowPath(home)
		if info, err := os.Stat(wf); err == nil && info.IsDir() {
			st.ContextMenuInstalled = true
			st.Paths = append(st.Paths, wf)
		}
	}
	if bundle != "" {
		bundledWF := filepath.Join(bundle, "Contents", "Library", "Services", darwinWorkflowName)
		if info, err := os.Stat(bundledWF); err == nil && info.IsDir() {
			st.ContextMenuInstalled = true
			st.Paths = append(st.Paths, bundledWF)
		}
	}
	if st.OpenWithInstalled && st.ContextMenuInstalled {
		st.Details = "Flitnix is registered in Finder Open With and Quick Actions."
	} else {
		st.Details = "Click Enable to refresh Finder Open With registration and install the Quick Action in ~/Library/Services."
	}
	return st
}

// Install registers the macOS app bundle with Launch Services for Finder
// "Open With" and copies the bundled Finder Quick Action into ~/Library/Services.
func Install(execPath string, _ []byte) (Status, error) {
	exe, err := ResolveExecutable(execPath)
	if err != nil {
		return Status{Supported: true, Platform: "darwin"}, err
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return Status{Supported: true, Platform: "darwin"}, fmt.Errorf("shellint: cannot resolve home directory")
	}
	bundle := appBundlePath(exe)
	if bundle != "" {
		if _, err := os.Stat(darwinLSRegister); err == nil {
			_ = exec.Command(darwinLSRegister, "-f", bundle).Run()
		}
		srcWF := filepath.Join(bundle, "Contents", "Library", "Services", darwinWorkflowName)
		if info, err := os.Stat(srcWF); err == nil && info.IsDir() {
			dstWF := userWorkflowPath(home)
			_ = os.RemoveAll(dstWF)
			if err := copyDir(srcWF, dstWF); err != nil {
				return GetStatus(exe), fmt.Errorf("shellint: install quick action: %w", err)
			}
		}
	}
	refreshDarwinServices()
	return GetStatus(exe), nil
}

// Uninstall removes the user-scoped Quick Action from ~/Library/Services.
func Uninstall(execPath string) (Status, error) {
	exe, _ := ResolveExecutable(execPath)
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return Status{Supported: true, Platform: "darwin"}, fmt.Errorf("shellint: cannot resolve home directory")
	}
	if err := os.RemoveAll(userWorkflowPath(home)); err != nil {
		return GetStatus(exe), err
	}
	refreshDarwinServices()
	return GetStatus(exe), nil
}

// refreshDarwinServices asks macOS Pasteboard Services to re-index Finder
// Quick Actions immediately so users do not need to log out and back in.
func refreshDarwinServices() {
	if _, err := os.Stat(darwinPBS); err == nil {
		_ = exec.Command(darwinPBS, "-update").Run()
	}
}

// EnsureNautilusScript is a no-op on macOS.
func EnsureNautilusScript(_ string) {}

func copyDir(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	})
}
