//go:build linux

package shellint

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestLinuxInstallStatusAndUninstall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	exe := filepath.Join(home, "bin", "flitnix")

	st, err := Install(exe, []byte("fake-png"))
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if !st.Supported || !st.OpenWithInstalled || !st.ContextMenuInstalled {
		t.Fatalf("unexpected status after Install: %+v", st)
	}

	dataHome := filepath.Join(home, ".local", "share")
	configHome := filepath.Join(home, ".config")

	if bin, err := exec.LookPath("desktop-file-validate"); err == nil {
		for _, rel := range []string{linuxDesktopRel, linuxThunarRel} {
			p := filepath.Join(dataHome, filepath.FromSlash(rel))
			out, verr := exec.Command(bin, p).CombinedOutput()
			if verr != nil {
				t.Fatalf("desktop-file-validate %s failed: %v\n%s", rel, verr, string(out))
			}
		}
	}

	expectedFiles := []string{
		filepath.Join(dataHome, filepath.FromSlash(linuxDesktopRel)),
		filepath.Join(dataHome, filepath.FromSlash(linuxKDE6Rel)),
		filepath.Join(dataHome, filepath.FromSlash(linuxKDE5Rel)),
		filepath.Join(dataHome, filepath.FromSlash(linuxNemoRel)),
		filepath.Join(dataHome, filepath.FromSlash(linuxThunarRel)),
		filepath.Join(dataHome, filepath.FromSlash(linuxNautilusRel)),
		filepath.Join(configHome, filepath.FromSlash(linuxCajaRel)),
	}
	for _, p := range expectedFiles {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("expected %s to exist: %v", p, err)
		}
	}

	if _, err := Uninstall(exe); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	expectedRemoved := append(expectedFiles, filepath.Join(dataHome, filepath.FromSlash(linuxIconRel)))
	for _, p := range expectedRemoved {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("expected %s to be removed after Uninstall", p)
		}
	}
}

func TestLinuxCustomXDGDirs(t *testing.T) {
	home := t.TempDir()
	customData := filepath.Join(home, "custom-data")
	customConfig := filepath.Join(home, "custom-config")
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", customData)
	t.Setenv("XDG_CONFIG_HOME", customConfig)

	exe := filepath.Join(home, "bin", "flitnix")
	if _, err := Install(exe, nil); err != nil {
		t.Fatalf("Install: %v", err)
	}

	for _, p := range []string{
		filepath.Join(customData, filepath.FromSlash(linuxDesktopRel)),
		filepath.Join(customData, filepath.FromSlash(linuxThunarRel)),
		filepath.Join(customData, filepath.FromSlash(linuxKDE5Rel)),
		filepath.Join(customData, filepath.FromSlash(linuxKDE6Rel)),
		filepath.Join(customConfig, filepath.FromSlash(linuxCajaRel)),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("expected custom XDG file %s to exist: %v", p, err)
		}
	}

	if _, err := Uninstall(exe); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if _, err := os.Stat(filepath.Join(customConfig, filepath.FromSlash(linuxCajaRel))); !os.IsNotExist(err) {
		t.Errorf("expected custom XDG Caja script to be removed after Uninstall")
	}
}
