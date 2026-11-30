package sync

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHashFileStableRefusesSymlinkSwappedAfterLstat(t *testing.T) {
	// This test cannot deterministically win a race, but it pins the guard
	// that makes a swap detectable: a regular file replaced by a symlink to
	// a different file must fail the inode-identity check.
	dir := t.TempDir()
	realPath := filepath.Join(dir, "real.txt")
	if err := os.WriteFile(realPath, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "watched.txt")
	if err := os.WriteFile(path, []byte("watched"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realPath, path); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	after, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Fatal("test setup failed: swap was not detectable")
	}
	// hashFileStable must reject the symlink itself before reading any bytes.
	if _, err := hashFileStable(path, int64(len("watched")), 0); err == nil {
		t.Fatal("expected hashFileStable to reject a symlink")
	}
}
