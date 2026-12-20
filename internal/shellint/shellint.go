// Package shellint manages cross-platform user-scoped OS file-manager
// integrations so users can right-click or choose "Open With" -> Flitnix
// on any file or folder without opening the app first.
package shellint

import (
	"fmt"
	"os"
	"strings"
)

// Status describes the current state of OS file-manager integration.
type Status struct {
	Supported            bool     `json:"supported"`
	Platform             string   `json:"platform"`
	OpenWithInstalled    bool     `json:"openWithInstalled"`
	ContextMenuInstalled bool     `json:"contextMenuInstalled"`
	Executable           string   `json:"executable,omitempty"`
	Paths                []string `json:"paths,omitempty"`
	Details              string   `json:"details,omitempty"`
}

// CommonShareMimeTypes lists freedesktop MIME types so Linux "Open With"
// dialogs suggest Flitnix for common files, archives, media, documents,
// generic binaries, and folders while passing desktop-file-validate.
const CommonShareMimeTypes = "application/octet-stream;inode/directory;x-scheme-handler/flitnix;" +
	"text/plain;text/csv;text/markdown;" +
	"image/jpeg;image/png;image/gif;image/webp;image/heic;image/svg+xml;" +
	"video/mp4;video/x-matroska;video/webm;video/quicktime;" +
	"audio/mpeg;audio/flac;audio/ogg;audio/wav;audio/mp4;" +
	"application/pdf;application/json;application/xml;" +
	"application/zip;application/x-tar;application/gzip;application/x-bzip2;application/x-xz;application/x-zstd;" +
	"application/x-7z-compressed;application/x-rar;application/vnd.android.package-archive;" +
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document;" +
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet;" +
	"application/vnd.openxmlformats-officedocument.presentationml.presentation;"

// ResolveExecutable returns the caller's executable path or os.Executable().
func ResolveExecutable(execPath string) (string, error) {
	if trimmed := strings.TrimSpace(execPath); trimmed != "" {
		return trimmed, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("shellint: resolve executable: %w", err)
	}
	return exe, nil
}

// QuoteDesktopExec quotes an executable path per the freedesktop Desktop Entry
// Exec specification so spaces and special characters stay safe.
func QuoteDesktopExec(execPath string) string {
	needsQuote := false
	for _, r := range execPath {
		if r == ' ' || r == '\t' || r == '\n' || r == '"' || r == '\'' ||
			r == '\\' || r == '>' || r == '<' || r == '~' || r == '|' ||
			r == '&' || r == ';' || r == '$' || r == '*' || r == '?' ||
			r == '#' || r == '(' || r == ')' || r == '`' {
			needsQuote = true
			break
		}
	}
	if !needsQuote {
		return execPath
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range execPath {
		switch r {
		case '"', '`', '$', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// QuotePOSIXSingle wraps s in single quotes for safe POSIX shell interpolation.
func QuotePOSIXSingle(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// DesktopEntryContent generates the freedesktop .desktop entry advertising
// "Open With Flitnix" and "Share with Flitnix" for files and folders.
func DesktopEntryContent(execPath string) string {
	execCmd := QuoteDesktopExec(execPath)
	return fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=Flitnix
GenericName=File Transfer
Comment=Fast, private local file transfer between desktop and phone
Exec=%s %%F
Icon=flitnix
Terminal=false
Categories=Network;FileTransfer;
Keywords=file;transfer;offline;local;network;share;
StartupWMClass=flitnix
MimeType=%s
Actions=Share;

[Desktop Action Share]
Name=Share with Flitnix
Exec=%s %%F
Icon=flitnix
`, execCmd, CommonShareMimeTypes, execCmd)
}

// KDEServiceMenuContent generates the KDE Dolphin top-level right-click menu.
func KDEServiceMenuContent(execPath string) string {
	execCmd := QuoteDesktopExec(execPath)
	return fmt.Sprintf(`[Desktop Entry]
Type=Service
Name=Share with Flitnix
ServiceTypes=KonqPopupMenu/Plugin
MimeType=all/allfiles;inode/directory;
Actions=ShareWithFlitnix;
X-KDE-Priority=TopLevel
X-KDE-Submenu=

[Desktop Action ShareWithFlitnix]
Name=Share with Flitnix
Icon=flitnix
Exec=%s %%F
`, execCmd)
}

// NemoActionContent generates the Linux Mint / Cinnamon Nemo context menu action.
func NemoActionContent(execPath string) string {
	execCmd := QuoteDesktopExec(execPath)
	return fmt.Sprintf(`[Nemo Action]
Name=Share with Flitnix
Comment=Share selected files or folders with Flitnix
Exec=%s %%F
Icon-Name=flitnix
Selection=notnone
Extensions=any;
Quote=double
`, execCmd)
}

// ThunarSendToContent generates the XFCE Thunar "Send To" menu entry.
func ThunarSendToContent(execPath string) string {
	execCmd := QuoteDesktopExec(execPath)
	return fmt.Sprintf(`[Desktop Entry]
Type=Application
Version=1.0
Name=Flitnix
Comment=Share selected files or folders with Flitnix
Exec=%s %%F
Icon=flitnix
Terminal=false
`, execCmd)
}

// NautilusScriptContent generates the GNOME Files (Nautilus) right-click script.
func NautilusScriptContent(execPath string) string {
	return fileManagerScriptContent(
		"GNOME Files (Nautilus)",
		"NAUTILUS_SCRIPT_SELECTED_FILE_PATHS",
		"NAUTILUS_SCRIPT_CURRENT_URI",
		execPath,
	)
}

// CajaScriptContent generates the MATE Caja right-click script.
func CajaScriptContent(execPath string) string {
	return fileManagerScriptContent(
		"MATE Caja",
		"CAJA_SCRIPT_SELECTED_FILE_PATHS",
		"CAJA_SCRIPT_CURRENT_URI",
		execPath,
	)
}

func fileManagerScriptContent(managerLabel, selectedEnv, currentURIEnv, execPath string) string {
	target := "flitnix"
	if strings.TrimSpace(execPath) != "" {
		target = QuotePOSIXSingle(execPath)
	}
	return fmt.Sprintf(`#!/usr/bin/env bash
# Share with Flitnix - %s script
# Passes selected files and folders, or current folder if none selected.

if [ "$#" -gt 0 ]; then
    exec %s "$@"
elif [ -n "${%s:-}" ]; then
    paths=()
    while IFS= read -r line; do
        [ -n "$line" ] && paths+=("$line")
    done <<< "${%s}"
    if [ "${#paths[@]}" -gt 0 ]; then
        exec %s "${paths[@]}"
    fi
    exec %s
elif [ -n "${%s:-}" ]; then
    exec %s "${%s}"
else
    exec %s
fi
`, managerLabel, target, selectedEnv, selectedEnv, target, target, currentURIEnv, target, currentURIEnv, target)
}
