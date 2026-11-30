package sync

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHashFileStableRefusesSymlink(t *testing.T) {
	// hashFileStable Lstats its target and must refuse a symlink before
	// reading any bytes, so a watched path swapped for a link cannot leak
	// content from outside the canonical root.
	dir := t.TempDir()
	realPath := filepath.Join(dir, "real.txt")
	if err := os.WriteFile(realPath, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "watched.txt")
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	if _, err := hashFileStable(linkPath, int64(len("outside")), 0); err == nil {
		t.Fatal("expected hashFileStable to reject a symlink")
	}
}
