package transfer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestConflictPoliciesKeepBothSkipAndOverwrite(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(StoreConfig{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}

	payloadA := []byte("alpha-content-123")
	hashA := sha256HexBytes(payloadA)
	payloadB := []byte("beta-content-4567")
	hashB := sha256HexBytes(payloadB)

	// 1. Initial write -> transferred
	p1, err := store.OpenPart("photo.jpg")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = p1.Write(payloadA)
	final1, res1, err := p1.CommitWithPolicy(ConflictKeepBoth, hashA)
	if err != nil {
		t.Fatalf("first commit failed: %v", err)
	}
	if res1 != ResolutionTransferred || filepath.Base(final1) != "photo.jpg" {
		t.Fatalf("unexpected first commit: path=%s res=%s", final1, res1)
	}

	// 2. KeepBoth collision -> renamed
	p2, err := store.OpenPart("photo.jpg")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = p2.Write(payloadA)
	final2, res2, err := p2.CommitWithPolicy(ConflictKeepBoth, hashA)
	if err != nil {
		t.Fatalf("keep_both commit failed: %v", err)
	}
	if res2 != ResolutionRenamed || filepath.Base(final2) != "photo (1).jpg" {
		t.Fatalf("unexpected keep_both commit: path=%s res=%s", final2, res2)
	}

	// 3. SkipIdentical with identical payload -> skipped
	p3, err := store.OpenPart("photo.jpg")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = p3.Write(payloadA)
	final3, res3, err := p3.CommitWithPolicy(ConflictSkipIdentical, hashA)
	if err != nil {
		t.Fatalf("skip_identical commit failed: %v", err)
	}
	if res3 != ResolutionSkipped || final3 != final1 {
		t.Fatalf("expected skipped resolution pointing to %s, got path=%s res=%s", final1, final3, res3)
	}

	// 4. SkipIdentical with different payload -> safely falls back to KeepBoth (photo (2).jpg)
	p4, err := store.OpenPart("photo.jpg")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = p4.Write(payloadB)
	final4, res4, err := p4.CommitWithPolicy(ConflictSkipIdentical, hashB)
	if err != nil {
		t.Fatalf("skip_identical non-identical commit failed: %v", err)
	}
	if res4 != ResolutionRenamed || filepath.Base(final4) != "photo (2).jpg" {
		t.Fatalf("expected renamed fallback, got path=%s res=%s", final4, res4)
	}

	// 5. Overwrite -> replaces photo.jpg atomically
	p5, err := store.OpenPart("photo.jpg")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = p5.Write(payloadB)
	final5, res5, err := p5.CommitWithPolicy(ConflictOverwrite, hashB)
	if err != nil {
		t.Fatalf("overwrite commit failed: %v", err)
	}
	if res5 != ResolutionReplaced || final5 != final1 {
		t.Fatalf("expected replaced outcome, got path=%s res=%s", final5, res5)
	}
	gotBytes, err := os.ReadFile(final1)
	if err != nil || !bytes.Equal(gotBytes, payloadB) {
		t.Fatalf("expected overwritten content %q, got %q (err=%v)", payloadB, gotBytes, err)
	}
}

func TestOverwriteRefusesSymlinkAndDirectory(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(StoreConfig{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}

	// Directory collision
	if err := os.Mkdir(filepath.Join(dir, "folder_target"), 0o700); err != nil {
		t.Fatal(err)
	}
	pDir, err := store.OpenPart("folder_target")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = pDir.Write([]byte("abc"))
	if _, _, err := pDir.CommitWithPolicy(ConflictOverwrite, ""); !errors.Is(err, ErrUnsafeOverwriteTarget) {
		t.Fatalf("expected ErrUnsafeOverwriteTarget for directory, got %v", err)
	}

	// Symlink collision
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}
	sym := filepath.Join(dir, "evil_link.txt")
	if err := os.Symlink(outside, sym); err == nil {
		pSym, err := store.OpenPart("evil_link.txt")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = pSym.Write([]byte("pwned"))
		if _, _, err := pSym.CommitWithPolicy(ConflictOverwrite, ""); !errors.Is(err, ErrUnsafeOverwriteTarget) {
			t.Fatalf("expected ErrUnsafeOverwriteTarget for symlink, got %v", err)
		}
		orig, _ := os.ReadFile(outside)
		if string(orig) != "keep-me" {
			t.Fatalf("outside symlink target was modified: %q", orig)
		}
	}
}

func TestCheckDuplicateMatchesHashAndSize(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(StoreConfig{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("duplicate-check-payload")
	if err := os.WriteFile(filepath.Join(dir, "doc.pdf"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	resSame, err := store.CheckDuplicate("", "", "doc.pdf", sha256HexBytes(data), int64(len(data)))
	if err != nil || !resSame.Exists || !resSame.Identical || resSame.UnsafeTarget {
		t.Fatalf("expected identical duplicate match, got %+v (err=%v)", resSame, err)
	}

	resDiff, err := store.CheckDuplicate("", "", "doc.pdf", sha256HexBytes([]byte("other")), int64(len(data)))
	if err != nil || !resDiff.Exists || resDiff.Identical {
		t.Fatalf("expected non-identical match, got %+v (err=%v)", resDiff, err)
	}

	resMissing, err := store.CheckDuplicate("", "", "missing.pdf", sha256HexBytes(data), int64(len(data)))
	if err != nil || resMissing.Exists || resMissing.Identical {
		t.Fatalf("expected missing file, got %+v (err=%v)", resMissing, err)
	}
}
