//go:build linux

package shellint

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	linuxDesktopRel  = "applications/flitnix.desktop"
	linuxKDE6Rel     = "kio/servicemenus/flitnix.desktop"
	linuxKDE5Rel     = "kservices5/ServiceMenus/flitnix.desktop"
	linuxNemoRel     = "nemo/actions/flitnix.nemo_action"
	linuxThunarRel   = "Thunar/sendto/flitnix.desktop"
	linuxNautilusRel = "nautilus/scripts/Share with Flitnix"
	linuxCajaRel     = "caja/scripts/Share with Flitnix"
	linuxIconRel     = "icons/hicolor/256x256/apps/flitnix.png"
)

type linuxIntegrationPaths struct {
	desktop  string
	kde6     string
	kde5     string
	nemo     string
	thunar   string
	nautilus string
	caja     string
	icon     string
}

func xdgDataHome(home string) string {
	if v := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); v != "" && filepath.IsAbs(v) {
		return v
	}
	return filepath.Join(home, ".local", "share")
}

func xdgConfigHome(home string) string {
	if v := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); v != "" && filepath.IsAbs(v) {
		return v
	}
	return filepath.Join(home, ".config")
}

func resolveLinuxPaths(home string) linuxIntegrationPaths {
	dataHome := xdgDataHome(home)
	configHome := xdgConfigHome(home)
	return linuxIntegrationPaths{
		desktop:  filepath.Join(dataHome, filepath.FromSlash(linuxDesktopRel)),
		kde6:     filepath.Join(dataHome, filepath.FromSlash(linuxKDE6Rel)),
		kde5:     filepath.Join(dataHome, filepath.FromSlash(linuxKDE5Rel)),
		nemo:     filepath.Join(dataHome, filepath.FromSlash(linuxNemoRel)),
		thunar:   filepath.Join(dataHome, filepath.FromSlash(linuxThunarRel)),
		nautilus: filepath.Join(dataHome, filepath.FromSlash(linuxNautilusRel)),
		caja:     filepath.Join(configHome, filepath.FromSlash(linuxCajaRel)),
		icon:     filepath.Join(dataHome, filepath.FromSlash(linuxIconRel)),
	}
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// GetStatus reports the current Linux file-manager integration status.
func GetStatus(execPath string) Status {
	exe, _ := ResolveExecutable(execPath)
	st := Status{
		Supported:  true,
		Platform:   "linux",
		Executable: exe,
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		st.Details = "Could not determine home directory."
		return st
	}
	p := resolveLinuxPaths(home)
	if fileExists(p.desktop) || fileExists("/usr/share/applications/flitnix.desktop") {
		st.OpenWithInstalled = true
		if fileExists(p.desktop) {
			st.Paths = append(st.Paths, p.desktop)
		} else {
			st.Paths = append(st.Paths, "/usr/share/applications/flitnix.desktop")
		}
	}
	for _, path := range []string{
		p.kde6,
		p.kde5,
		p.nemo,
		p.thunar,
		p.nautilus,
		p.caja,
		"/usr/share/kio/servicemenus/flitnix.desktop",
		"/usr/share/kservices5/ServiceMenus/flitnix.desktop",
		"/usr/share/nemo/actions/flitnix.nemo_action",
		"/usr/share/Thunar/sendto/flitnix.desktop",
		"/usr/share/nautilus-scripts/Share with Flitnix",
	} {
		if fileExists(path) {
			st.ContextMenuInstalled = true
			st.Paths = append(st.Paths, path)
		}
	}
	if st.OpenWithInstalled && st.ContextMenuInstalled {
		st.Details = "Flitnix is registered in Open With and file-manager Share/Send To menus (Nautilus, Dolphin, Nemo, Thunar, Caja)."
	} else if st.OpenWithInstalled {
		st.Details = "Flitnix is registered in Open With; click Enable to add file-manager Share/Send To menus."
	} else {
		st.Details = "Click Enable to register Flitnix in Open With and right-click Share/Send To menus (no root required)."
	}
	return st
}

// Install registers user-scoped XDG Open With, Dolphin (Plasma 5 & 6), Nemo,
// Thunar (Send To), Nautilus, and Caja integrations for the given executable
// path (and optional PNG icon bytes).
func Install(execPath string, iconPNG []byte) (Status, error) {
	exe, err := ResolveExecutable(execPath)
	if err != nil {
		return Status{Supported: true, Platform: "linux"}, err
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return Status{Supported: true, Platform: "linux"}, fmt.Errorf("shellint: cannot resolve home directory")
	}
	p := resolveLinuxPaths(home)

	writeFile := func(path, content string, perm os.FileMode) error {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("shellint: mkdir %s: %w", filepath.Dir(path), err)
		}
		return os.WriteFile(path, []byte(content), perm)
	}

	kdeMenu := KDEServiceMenuContent(exe)
	entries := []struct {
		path    string
		content string
		perm    os.FileMode
	}{
		{p.desktop, DesktopEntryContent(exe), 0o644},
		{p.kde6, kdeMenu, 0o644},
		{p.kde5, kdeMenu, 0o644},
		{p.nemo, NemoActionContent(exe), 0o644},
		{p.thunar, ThunarSendToContent(exe), 0o644},
		{p.nautilus, NautilusScriptContent(exe), 0o755},
		{p.caja, CajaScriptContent(exe), 0o755},
	}
	for _, entry := range entries {
		if err := writeFile(entry.path, entry.content, entry.perm); err != nil {
			return GetStatus(exe), err
		}
	}

	if len(iconPNG) > 0 && !fileExists("/usr/share/icons/hicolor/256x256/apps/flitnix.png") {
		if err := os.MkdirAll(filepath.Dir(p.icon), 0o755); err == nil {
			_ = os.WriteFile(p.icon, iconPNG, 0o644)
		}
	}

	refreshLinuxDesktopDB(filepath.Dir(p.desktop))
	return GetStatus(exe), nil
}

// Uninstall removes user-scoped Linux integrations created by Install.
func Uninstall(execPath string) (Status, error) {
	exe, _ := ResolveExecutable(execPath)
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return Status{Supported: true, Platform: "linux"}, fmt.Errorf("shellint: cannot resolve home directory")
	}
	p := resolveLinuxPaths(home)
	for _, path := range []string{p.desktop, p.kde6, p.kde5, p.nemo, p.thunar, p.nautilus, p.caja, p.icon} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return GetStatus(exe), fmt.Errorf("shellint: remove %s: %w", path, err)
		}
	}
	refreshLinuxDesktopDB(filepath.Dir(p.desktop))
	return GetStatus(exe), nil
}

// EnsureNautilusScript preserves lightweight automatic Nautilus provisioning
// when running inside a GNOME session or when ~/.local/share/nautilus exists.
func EnsureNautilusScript(execPath string) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return
	}
	p := resolveLinuxPaths(home)
	nautilusDir := filepath.Dir(filepath.Dir(p.nautilus))
	desktopEnv := strings.ToLower(os.Getenv("XDG_CURRENT_DESKTOP"))
	if _, err := os.Stat(nautilusDir); os.IsNotExist(err) && !strings.Contains(desktopEnv, "gnome") {
		return
	}
	if fileExists(p.nautilus) {
		return
	}
	if err := os.MkdirAll(filepath.Dir(p.nautilus), 0o755); err != nil {
		return
	}
	_ = os.WriteFile(p.nautilus, []byte(NautilusScriptContent(execPath)), 0o755)
}

func refreshLinuxDesktopDB(appsDir string) {
	if bin, err := exec.LookPath("update-desktop-database"); err == nil {
		_ = exec.Command(bin, appsDir).Run()
	}
}
