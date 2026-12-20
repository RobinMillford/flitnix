//go:build windows

package shellint

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows/registry"
)

const (
	winFilesShellKey   = `Software\Classes\*\shell\Flitnix`
	winDirShellKey     = `Software\Classes\Directory\shell\Flitnix`
	winDirBgShellKey   = `Software\Classes\Directory\Background\shell\Flitnix`
	winDriveShellKey   = `Software\Classes\Drive\shell\Flitnix`
	winOpenWithListKey = `Software\Classes\*\OpenWithList`
	winAppsBaseKey     = `Software\Classes\Applications`

	// SHCNE_ASSOCCHANGED notifies Windows Explorer to refresh file-type and
	// Open With associations immediately without restarting explorer.exe.
	shcneAssocChanged = 0x08000000
	shcnfIDList       = 0x0000
)

var (
	shell32DLL         = syscall.NewLazyDLL("shell32.dll")
	procSHChangeNotify = shell32DLL.NewProc("SHChangeNotify")
)

func winAppKey(exe string) string {
	return winAppsBaseKey + `\` + filepath.Base(exe)
}

func winOpenWithKey(exe string) string {
	return winOpenWithListKey + `\` + filepath.Base(exe)
}

func winSendToShortcutPath() string {
	appData := os.Getenv("APPDATA")
	if appData == "" {
		cfgDir, err := os.UserConfigDir()
		if err != nil {
			return ""
		}
		appData = cfgDir
	}
	return filepath.Join(appData, "Microsoft", "Windows", "SendTo", "Flitnix.lnk")
}

func keyExists(path string) bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	_ = k.Close()
	return true
}

func fileExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func notifyShellAssocChanged() {
	if procSHChangeNotify.Find() == nil {
		_, _, _ = procSHChangeNotify.Call(
			uintptr(shcneAssocChanged),
			uintptr(shcnfIDList),
			0,
			0,
		)
	}
}

// createSendToShortcut creates %APPDATA%\Microsoft\Windows\SendTo\Flitnix.lnk
// without interpolating paths into PowerShell source (passed via env vars).
func createSendToShortcut(exe, lnkPath string) error {
	if lnkPath == "" {
		return fmt.Errorf("shellint: cannot resolve Windows SendTo directory")
	}
	if err := os.MkdirAll(filepath.Dir(lnkPath), 0o755); err != nil {
		return fmt.Errorf("shellint: mkdir SendTo: %w", err)
	}
	script := `$ws = New-Object -ComObject WScript.Shell; ` +
		`$sc = $ws.CreateShortcut($env:FLITNIX_LNK); ` +
		`$sc.TargetPath = $env:FLITNIX_EXE; ` +
		`$sc.WorkingDirectory = [System.IO.Path]::GetDirectoryName($env:FLITNIX_EXE); ` +
		`$sc.IconLocation = "$($env:FLITNIX_EXE),0"; ` +
		`$sc.Description = "Share files or folders with Flitnix"; ` +
		`$sc.Save()`
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", script)
	cmd.Env = append(os.Environ(), "FLITNIX_EXE="+exe, "FLITNIX_LNK="+lnkPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("shellint: create SendTo shortcut: %w (%s)", err, string(out))
	}
	return nil
}

// GetStatus reports the current per-user Windows Explorer integration status.
func GetStatus(execPath string) Status {
	exe, _ := ResolveExecutable(execPath)
	st := Status{
		Supported:  true,
		Platform:   "windows",
		Executable: exe,
	}
	appKey := winAppKey(exe)
	openWithKey := winOpenWithKey(exe)
	if keyExists(appKey+`\shell\open\command`) || keyExists(openWithKey) {
		st.OpenWithInstalled = true
		st.Paths = append(st.Paths, `HKCU\`+appKey, `HKCU\`+openWithKey)
	}
	for _, k := range []string{winFilesShellKey, winDirShellKey, winDirBgShellKey, winDriveShellKey} {
		if keyExists(k) {
			st.ContextMenuInstalled = true
			st.Paths = append(st.Paths, `HKCU\`+k)
		}
	}
	if lnk := winSendToShortcutPath(); fileExists(lnk) {
		st.ContextMenuInstalled = true
		st.Paths = append(st.Paths, lnk)
	}
	if st.OpenWithInstalled && st.ContextMenuInstalled {
		st.Details = "Flitnix is registered in Windows Open With, Explorer Share menus, drives, and Send To (supports >15 files in one batch)."
	} else {
		st.Details = "Click Enable to register Flitnix in Windows Open With, right-click Share menus, and Send To (no admin required)."
	}
	return st
}

func setDefaultAndValues(path, defaultVal string, values map[string]string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, path, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("shellint: create registry key %s: %w", path, err)
	}
	defer k.Close()
	if defaultVal != "" {
		if err := k.SetStringValue("", defaultVal); err != nil {
			return err
		}
	}
	for name, val := range values {
		if err := k.SetStringValue(name, val); err != nil {
			return err
		}
	}
	return nil
}

// Install registers per-user HKCU Explorer "Open With", "Share with Flitnix"
// context menu entries (files, folders, folder backgrounds, drives), and a
// Send To shortcut (for >15-file multi-select batches) without elevation.
func Install(execPath string, _ []byte) (Status, error) {
	exe, err := ResolveExecutable(execPath)
	if err != nil {
		return Status{Supported: true, Platform: "windows"}, err
	}
	iconVal := fmt.Sprintf(`"%s",0`, exe)
	cmdFile := fmt.Sprintf(`"%s" "%%1"`, exe)
	// Trailing \. avoids Win32 quote-escaping when %V or %1 is a drive root (e.g. D:\).
	cmdBg := fmt.Sprintf(`"%s" "%%V\."`, exe)
	cmdDrive := fmt.Sprintf(`"%s" "%%1\."`, exe)
	appKey := winAppKey(exe)

	if err := setDefaultAndValues(appKey, "", map[string]string{
		"FriendlyAppName":  "Flitnix",
		"MultiSelectModel": "Player",
	}); err != nil {
		return GetStatus(exe), err
	}
	if err := setDefaultAndValues(appKey+`\SupportedTypes`, "", map[string]string{"*": ""}); err != nil {
		return GetStatus(exe), err
	}
	if err := setDefaultAndValues(appKey+`\shell\open`, "Share with Flitnix", map[string]string{
		"Icon": iconVal,
	}); err != nil {
		return GetStatus(exe), err
	}
	if err := setDefaultAndValues(appKey+`\shell\open\command`, cmdFile, nil); err != nil {
		return GetStatus(exe), err
	}
	if err := setDefaultAndValues(winOpenWithKey(exe), "", nil); err != nil {
		return GetStatus(exe), err
	}

	if err := setDefaultAndValues(winFilesShellKey, "Share with Flitnix", map[string]string{
		"Icon":             iconVal,
		"MultiSelectModel": "Player",
	}); err != nil {
		return GetStatus(exe), err
	}
	if err := setDefaultAndValues(winFilesShellKey+`\command`, cmdFile, nil); err != nil {
		return GetStatus(exe), err
	}

	if err := setDefaultAndValues(winDirShellKey, "Share with Flitnix", map[string]string{
		"Icon":             iconVal,
		"MultiSelectModel": "Player",
	}); err != nil {
		return GetStatus(exe), err
	}
	if err := setDefaultAndValues(winDirShellKey+`\command`, cmdFile, nil); err != nil {
		return GetStatus(exe), err
	}

	if err := setDefaultAndValues(winDirBgShellKey, "Share with Flitnix", map[string]string{
		"Icon": iconVal,
	}); err != nil {
		return GetStatus(exe), err
	}
	if err := setDefaultAndValues(winDirBgShellKey+`\command`, cmdBg, nil); err != nil {
		return GetStatus(exe), err
	}

	if err := setDefaultAndValues(winDriveShellKey, "Share with Flitnix", map[string]string{
		"Icon": iconVal,
	}); err != nil {
		return GetStatus(exe), err
	}
	if err := setDefaultAndValues(winDriveShellKey+`\command`, cmdDrive, nil); err != nil {
		return GetStatus(exe), err
	}

	// Best-effort Send To shortcut so portable users can share >15 items in one batch.
	if lnk := winSendToShortcutPath(); lnk != "" {
		_ = createSendToShortcut(exe, lnk)
	}

	notifyShellAssocChanged()
	return GetStatus(exe), nil
}

func deleteKeyRecursive(root registry.Key, path string) {
	k, err := registry.OpenKey(root, path, registry.READ)
	if err != nil {
		return
	}
	subkeys, _ := k.ReadSubKeyNames(-1)
	_ = k.Close()
	for _, sub := range subkeys {
		deleteKeyRecursive(root, path+`\`+sub)
	}
	_ = registry.DeleteKey(root, path)
}

// Uninstall removes per-user HKCU Explorer entries and Send To shortcut created by Install.
func Uninstall(execPath string) (Status, error) {
	exe, _ := ResolveExecutable(execPath)
	deleteKeyRecursive(registry.CURRENT_USER, winFilesShellKey)
	deleteKeyRecursive(registry.CURRENT_USER, winDirShellKey)
	deleteKeyRecursive(registry.CURRENT_USER, winDirBgShellKey)
	deleteKeyRecursive(registry.CURRENT_USER, winDriveShellKey)
	deleteKeyRecursive(registry.CURRENT_USER, winOpenWithKey(exe))
	deleteKeyRecursive(registry.CURRENT_USER, winAppKey(exe))
	if lnk := winSendToShortcutPath(); lnk != "" {
		_ = os.Remove(lnk)
	}
	notifyShellAssocChanged()
	return GetStatus(exe), nil
}

// EnsureNautilusScript is a no-op on Windows.
func EnsureNautilusScript(_ string) {}
