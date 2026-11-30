package transfer

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOrganizationSubdirAndSafeConfinement(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

	if sub := OrganizationSubdir(OrgFlat, "photo.jpg", "Pixel 9", 0, now); sub != "" {
		t.Fatalf("OrgFlat subdir = %q, want empty", sub)
	}
	if sub := OrganizationSubdir(OrgByType, "holiday.heic", "Pixel", 0, now); sub != "Images" {
		t.Fatalf("OrgByType image = %q, want Images", sub)
	}
	if sub := OrganizationSubdir(OrgByType, "clip.mov", "Pixel", 0, now); sub != "Videos" {
		t.Fatalf("OrgByType video = %q, want Videos", sub)
	}
	if sub := OrganizationSubdir(OrgByType, "report.pdf", "Pixel", 0, now); sub != "Documents" {
		t.Fatalf("OrgByType doc = %q, want Documents", sub)
	}
	if sub := OrganizationSubdir(OrgByDevice, "doc.txt", "My Phone", 0, now); sub != "My Phone" {
		t.Fatalf("OrgByDevice valid = %q", sub)
	}
	if sub := OrganizationSubdir(OrgByDevice, "doc.txt", "../evil/path", 0, now); sub != "Unknown Device" {
		t.Fatalf("OrgByDevice traversal = %q, want Unknown Device", sub)
	}
	if sub := OrganizationSubdir(OrgByDate, "a.jpg", "", 0, now); sub != "2026-11" {
		t.Fatalf("OrgByDate fallback = %q, want 2026-11", sub)
	}
	dec2024 := time.Date(2024, 12, 5, 8, 0, 0, 0, time.UTC).UnixMilli()
	if sub := OrganizationSubdir(OrgByDate, "a.jpg", "", dec2024, now); sub != "2024-12" {
		t.Fatalf("OrgByDate mtime = %q, want 2024-12", sub)
	}
}

func TestDiscardOrganizedFolderRoot(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(StoreConfig{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	root, err := st.AllocateFolderRootOrganized("Phone", "ProjectBundle")
	if err != nil {
		t.Fatal(err)
	}
	if root != "Phone/ProjectBundle" {
		t.Fatalf("allocated root = %q", root)
	}
	if err := st.DiscardFolderRoot(root); err != nil {
		t.Fatalf("DiscardFolderRoot(%q): %v", root, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Phone", "ProjectBundle")); !os.IsNotExist(err) {
		t.Fatalf("organized folder root still exists: %v", err)
	}
}

func TestStoreOpenPartOrganizedDirectWriteAndSymlinkRefusal(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(StoreConfig{Dir: dir})
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	// Direct atomic write to Images/photo.jpg without copying from root.
	pf, err := st.OpenPartOrganized("Images", "photo.jpg")
	if err != nil {
		t.Fatalf("OpenPartOrganized: %v", err)
	}
	wantDir := filepath.Join(dir, "Images")
	if pf.FinalDir() != wantDir {
		t.Fatalf("FinalDir = %q, want %q", pf.FinalDir(), wantDir)
	}
	if _, err := pf.Write([]byte("pixeldata")); err != nil {
		t.Fatal(err)
	}
	published, err := pf.Commit()
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if published != filepath.Join(wantDir, "photo.jpg") {
		t.Fatalf("published = %q, want inside Images/", published)
	}

	// Refuse symlink subdirectory escape.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "Videos")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	if _, err := st.OpenPartOrganized("Videos", "evil.mp4"); err == nil {
		t.Fatal("expected OpenPartOrganized to refuse symlink destination directory")
	}

	// Refuse traversal in subdir parameter.
	if _, err := st.OpenPartOrganized("../outside", "x.txt"); err == nil {
		t.Fatal("expected traversal subdir to fail")
	}
}
