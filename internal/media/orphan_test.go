package media

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNewManagerSweepsOnlyOwnOrphanedTemps(t *testing.T) {
	dir := t.TempDir()
	orphan := filepath.Join(dir, "001122334455-photo.jpg")
	if err := os.WriteFile(orphan, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	NewManager(dir)

	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphaned temp still exists: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatalf("unrelated file was removed: %v", err)
	}
}
