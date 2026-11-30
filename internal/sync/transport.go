package sync

import "context"

// UploadFileSpec describes one local confined file to push via the peer's
// resumable batch transfer engine.
type UploadFileSpec struct {
	RelativePath string
	FullPath     string
	Size         int64
	ModTimeMs    int64
	SHA256       string
}

// PulledFile describes a downloaded file stream metadata from a peer.
type PulledFile struct {
	SHA256 string
}

// PeerTransport abstracts authenticated TLS 1.3 peer communication so
// internal/sync reuses internal/client without introducing an import cycle
// through internal/server.
type PeerTransport interface {
	Connect(ctx context.Context, peerDeviceID, peerPubHex, peerAddr string) (PeerSession, error)
}

// PeerSession represents one authenticated TLS 1.3 + device-session connection
// to a trusted peer host.
type PeerSession interface {
	PostDiff(ctx context.Context, req DiffRequest) (DiffResponse, error)
	UploadFiles(ctx context.Context, folderID, folderName string, files []UploadFileSpec, yieldActive func() bool) (int, error)
	PullFile(ctx context.Context, folderID, relPath, destRoot string, modTimeMs int64, expectedSHA string, recordEcho func(sha string)) error
}
