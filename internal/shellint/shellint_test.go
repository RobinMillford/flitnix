package shellint

import (
	"strings"
	"testing"
)

func TestQuoteDesktopExec(t *testing.T) {
	if got := QuoteDesktopExec("/usr/bin/flitnix"); got != "/usr/bin/flitnix" {
		t.Fatalf("plain path changed: %q", got)
	}
	if got := QuoteDesktopExec("/home/user/My Apps/flitnix"); got != `"/home/user/My Apps/flitnix"` {
		t.Fatalf("spaced path = %q", got)
	}
	if got := QuoteDesktopExec(`/opt/a$b"c`); got != `"/opt/a\$b\"c"` {
		t.Fatalf("special path = %q", got)
	}
}

func TestContentGeneratorsIncludeAllFilesAndFolders(t *testing.T) {
	exe := "/home/alice/My Apps/flitnix"
	desktop := DesktopEntryContent(exe)
	for _, want := range []string{
		`Exec="/home/alice/My Apps/flitnix" %F`,
		"Categories=Network;FileTransfer;",
		"inode/directory;",
		"application/zip;",
		"application/json;",
		"application/x-zstd;",
		"image/jpeg;",
		"image/svg+xml;",
		"video/mp4;",
		"application/pdf;",
		"application/octet-stream;",
		"Name=Share with Flitnix",
	} {
		if !strings.Contains(desktop, want) {
			t.Errorf("DesktopEntryContent missing %q:\n%s", want, desktop)
		}
	}

	kde := KDEServiceMenuContent(exe)
	if !strings.Contains(kde, "all/allfiles;inode/directory;") || !strings.Contains(kde, "ShareWithFlitnix") {
		t.Errorf("unexpected KDEServiceMenuContent:\n%s", kde)
	}

	nemo := NemoActionContent(exe)
	if !strings.Contains(nemo, "[Nemo Action]") || !strings.Contains(nemo, "Extensions=any;") {
		t.Errorf("unexpected NemoActionContent:\n%s", nemo)
	}

	thunar := ThunarSendToContent(exe)
	for _, want := range []string{
		"Type=Application",
		`Exec="/home/alice/My Apps/flitnix" %F`,
		"Name=Flitnix",
		"Terminal=false",
	} {
		if !strings.Contains(thunar, want) {
			t.Errorf("ThunarSendToContent missing %q:\n%s", want, thunar)
		}
	}

	nautilus := NautilusScriptContent("/home/alice/it's/flitnix")
	if !strings.Contains(nautilus, `'/home/alice/it'\''s/flitnix' "$@"`) ||
		!strings.Contains(nautilus, "NAUTILUS_SCRIPT_SELECTED_FILE_PATHS") ||
		!strings.Contains(nautilus, "NAUTILUS_SCRIPT_CURRENT_URI") {
		t.Errorf("unexpected NautilusScriptContent:\n%s", nautilus)
	}

	caja := CajaScriptContent("/home/alice/it's/flitnix")
	if !strings.Contains(caja, `'/home/alice/it'\''s/flitnix' "$@"`) ||
		!strings.Contains(caja, "CAJA_SCRIPT_SELECTED_FILE_PATHS") ||
		!strings.Contains(caja, "CAJA_SCRIPT_CURRENT_URI") {
		t.Errorf("unexpected CajaScriptContent:\n%s", caja)
	}
}
