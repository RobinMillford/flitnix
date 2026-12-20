//go:build !linux && !windows && !darwin

package shellint

import "runtime"

// GetStatus reports unsupported on non-desktop targets.
func GetStatus(execPath string) Status {
	exe, _ := ResolveExecutable(execPath)
	return Status{
		Supported:  false,
		Platform:   runtime.GOOS,
		Executable: exe,
		Details:    "File-manager integration is not supported on this platform.",
	}
}

// Install is a no-op on unsupported platforms.
func Install(execPath string, _ []byte) (Status, error) {
	return GetStatus(execPath), nil
}

// Uninstall is a no-op on unsupported platforms.
func Uninstall(execPath string) (Status, error) {
	return GetStatus(execPath), nil
}

// EnsureNautilusScript is a no-op on unsupported platforms.
func EnsureNautilusScript(_ string) {}
