package sync

import (
	"testing"
	"time"
)

func TestEchoGuardDeleteRecordDoesNotSuppressReCreation(t *testing.T) {
	g := NewEchoGuard()
	g.Record("folder", "photo.jpg", "")
	// Delete detection (empty digest) is still suppressed.
	if !g.ShouldSuppress("folder", "photo.jpg", "") {
		t.Fatal("recent remote delete should suppress delete detection")
	}
	// A local re-creation with a real digest must not be wildcard-suppressed.
	if g.ShouldSuppress("folder", "photo.jpg", "new-sha") {
		t.Fatal("delete record must not suppress a re-created file")
	}
}

func TestEchoGuardMatchingDigestStillSuppresses(t *testing.T) {
	g := NewEchoGuard()
	g.Record("folder", "doc.txt", "ABC123")
	if !g.ShouldSuppress("folder", "doc.txt", "abc123") {
		t.Fatal("matching digest should be suppressed")
	}
	if g.ShouldSuppress("folder", "doc.txt", "different") {
		t.Fatal("different digest must not be suppressed")
	}
	if g.ShouldSuppress("folder", "doc.txt", "") {
		t.Fatal("file-write record must not suppress delete detection")
	}
}

func TestEchoGuardExpires(t *testing.T) {
	g := NewEchoGuard()
	g.entries["folder:file"] = echoEntry{sha256: "x", expiresAt: time.Now().Add(-time.Second)}
	if g.ShouldSuppress("folder", "file", "x") {
		t.Fatal("expired echo entry must not suppress")
	}
}
