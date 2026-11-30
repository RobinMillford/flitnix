package sync

import (
	"errors"
	"strings"
	"time"
)

const (
	DirectionOneWaySend    = "one_way_send"
	DirectionOneWayReceive = "one_way_receive"
	DirectionTwoWay        = "two_way"

	StateDisabled = "disabled"
	StateIdle     = "idle"
	StateScanning = "scanning"
	StateSyncing  = "syncing"
	StatePaused   = "paused"
	StateError    = "error"

	ActionUpload   = "upload"
	ActionPull     = "pull"
	ActionConflict = "conflict"
	ActionDelete   = "delete"
	ActionSkip     = "skip"

	MaxWatchFolders         = 16
	MaxWatchedDirsPerFolder = 4096
	MaxManifestFiles        = 20000
	DefaultDebounceWindow   = 750 * time.Millisecond
)

var (
	ErrTooManyWatchFolders = errors.New("sync: maximum number of watch folders reached")
	ErrFolderNotFound      = errors.New("sync: watch folder not found")
	ErrInvalidFolderRoot   = errors.New("sync: invalid or unsafe watch folder root")
	ErrSymlinkEscape       = errors.New("sync: symlink escape outside watch root rejected")
	ErrPathTraversal       = errors.New("sync: path traversal rejected")
	ErrUntrustedPeer       = errors.New("sync: synchronization requires a mutually trusted device with auto-approve enabled")
	ErrFolderPaused        = errors.New("sync: watch folder is paused or disabled")
	ErrUnauthorizedDelete  = errors.New("sync: two-way deletion propagation is not authorized")
)

// WatchFolder configures an explicitly approved desktop folder for synchronization
// with a specific trusted desktop peer.
type WatchFolder struct {
	ID                     string    `json:"id"`
	Name                   string    `json:"name"`
	LocalPath              string    `json:"localPath"`
	PeerDeviceID           string    `json:"peerDeviceId"`
	PeerAddress            string    `json:"peerAddress"`
	Direction              string    `json:"direction"`
	Enabled                bool      `json:"enabled"`
	Paused                 bool      `json:"paused"`
	TwoWayDeleteAuthorized bool      `json:"twoWayDeleteAuthorized"`
	ConflictPolicy         string    `json:"conflictPolicy,omitempty"`
	CreatedAt              time.Time `json:"createdAt"`
	LastSyncAt             time.Time `json:"lastSyncAt,omitempty"`
	FilesSynced            int       `json:"filesSynced"`
	State                  string    `json:"state"`
	LastError              string    `json:"lastError,omitempty"`
}

// NormalizeDirection validates and normalizes a sync direction string.
func NormalizeDirection(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case DirectionOneWayReceive:
		return DirectionOneWayReceive
	case DirectionTwoWay:
		return DirectionTwoWay
	default:
		return DirectionOneWaySend
	}
}

// ManifestEntry describes one regular file inside a confined watch folder.
type ManifestEntry struct {
	RelativePath string `json:"relativePath"`
	Size         int64  `json:"size"`
	ModTimeMs    int64  `json:"modTimeMs"`
	SHA256       string `json:"sha256"`
	Deleted      bool   `json:"deleted,omitempty"`
}

// Manifest is a deterministic file inventory for a watch folder.
type Manifest struct {
	FolderID    string          `json:"folderId"`
	GeneratedAt time.Time       `json:"generatedAt"`
	Entries     []ManifestEntry `json:"entries"`
}

// DiffRequest is sent by a trusted peer to POST /api/sync/diff.
type DiffRequest struct {
	FolderID               string          `json:"folderId"`
	FolderName             string          `json:"folderName,omitempty"`
	Direction              string          `json:"direction"`
	TwoWayDeleteAuthorized bool            `json:"twoWayDeleteAuthorized,omitempty"`
	Entries                []ManifestEntry `json:"entries"`
}

// DiffItem describes the synchronization decision for one relative path.
type DiffItem struct {
	RelativePath    string `json:"relativePath"`
	Action          string `json:"action"`
	Reason          string `json:"reason,omitempty"`
	RemoteSize      int64  `json:"remoteSize,omitempty"`
	RemoteModTimeMs int64  `json:"remoteModTimeMs,omitempty"`
	RemoteSHA256    string `json:"remoteSha256,omitempty"`
	LocalSize       int64  `json:"localSize,omitempty"`
	LocalModTimeMs  int64  `json:"localModTimeMs,omitempty"`
	LocalSHA256     string `json:"localSha256,omitempty"`
}

// DiffResponse is returned by POST /api/sync/diff.
type DiffResponse struct {
	FolderID      string          `json:"folderId"`
	Direction     string          `json:"direction"`
	Items         []DiffItem      `json:"items"`
	ServerEntries []ManifestEntry `json:"serverEntries,omitempty"`
}
