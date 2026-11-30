// Flitnix desktop application: the composition root.
//
// This file is the thin Wails adapter around the standalone Flitnix core.
// The core packages (session, transfer, server) know nothing about Wails;
// the desktop layer only wires them together, keeps the receive store
// alive, drives the HTTP server's lifecycle and projects records into
// views safe for the UI.
//
// Privacy rules carried into every view type:
//
//   - Session tokens are surfaced only by StartSession (the desktop needs
//     them for the QR flow) and never by any list view.
//   - Receive-directory paths of received files are never exposed; the UI
//     works with opaque upload IDs and states only.
//   - Shared-file local paths are never exposed to the UI; listings carry
//     opaque IDs.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	stdlibRuntime "runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itsyamin/flitnix/internal/audit"
	"github.com/itsyamin/flitnix/internal/autostart"
	"github.com/itsyamin/flitnix/internal/client"
	"github.com/itsyamin/flitnix/internal/clipboard"
	"github.com/itsyamin/flitnix/internal/devices"
	"github.com/itsyamin/flitnix/internal/discovery"
	"github.com/itsyamin/flitnix/internal/doctor"
	"github.com/itsyamin/flitnix/internal/events"
	"github.com/itsyamin/flitnix/internal/guest"
	"github.com/itsyamin/flitnix/internal/history"
	"github.com/itsyamin/flitnix/internal/media"
	"github.com/itsyamin/flitnix/internal/netenv"
	"github.com/itsyamin/flitnix/internal/notify"
	"github.com/itsyamin/flitnix/internal/power"
	"github.com/itsyamin/flitnix/internal/preview"
	"github.com/itsyamin/flitnix/internal/qr"
	"github.com/itsyamin/flitnix/internal/remote"
	"github.com/itsyamin/flitnix/internal/schedule"
	"github.com/itsyamin/flitnix/internal/server"
	"github.com/itsyamin/flitnix/internal/session"
	"github.com/itsyamin/flitnix/internal/settings"
	flitsync "github.com/itsyamin/flitnix/internal/sync"
	"github.com/itsyamin/flitnix/internal/textmsg"
	"github.com/itsyamin/flitnix/internal/transfer"
	"github.com/itsyamin/flitnix/internal/tray"
	"github.com/itsyamin/flitnix/internal/update"
	"github.com/itsyamin/flitnix/internal/version"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// SessionView is the UI projection of a pairing session. Token is populated
// only when the session has just been created (StartSession); every other
// producer leaves it empty so the raw secret is available exactly once, to
// the one code path that needs it.
type SessionView struct {
	Key                string    `json:"key"`
	Created            time.Time `json:"created"`
	ExpiresAt          time.Time `json:"expiresAt"`
	HardExpiresAt      time.Time `json:"hardExpiresAt,omitempty"`
	PinnedTransfers    int32     `json:"pinnedTransfers"`
	PinRequired        bool      `json:"pinRequired"`
	MaxDownloads       int       `json:"maxDownloads"`
	CompletedDownloads int       `json:"completedDownloads"`
	RemainingDownloads int       `json:"remainingDownloads"`
	Token              string    `json:"token,omitempty"`

	// InterfaceName and Address are populated by StartSession: the chosen
	// network interface and the machine's own IPv4 address used for the
	// session's URL (never a gateway address). Listings leave both empty.
	InterfaceName string `json:"interfaceName,omitempty"`
	Address       string `json:"address,omitempty"`
}

type SessionConfigView struct {
	IP              string `json:"ip"`
	PinCode         string `json:"pinCode,omitempty"`
	MaxDownloads    int    `json:"maxDownloads,omitempty"`
	DurationMinutes int    `json:"durationMinutes,omitempty"`
	OneTimeAutoEnd  bool   `json:"oneTimeAutoEnd,omitempty"`
}

type GuestRoomView struct {
	ID                  string                      `json:"id"`
	Date                string                      `json:"date"`
	DestinationRoot     string                      `json:"destinationRoot"`
	RoomFolder          string                      `json:"roomFolder"`
	Mode                string                      `json:"mode"`
	AllowsUpload        bool                        `json:"allowsUpload"`
	AllowsDownload      bool                        `json:"allowsDownload"`
	RequireJoinApproval bool                        `json:"requireJoinApproval"`
	PinRequired         bool                        `json:"pinRequired"`
	MaxDownloads        int                         `json:"maxDownloads"`
	RemainingDownloads  int                         `json:"remainingDownloads"`
	DownloadCount       int                         `json:"downloadCount"`
	ActiveDownloads     int                         `json:"activeDownloads"`
	Title               string                      `json:"title"`
	Description         string                      `json:"description,omitempty"`
	Deadline            *time.Time                  `json:"deadline,omitempty"`
	CollisionPolicy     string                      `json:"collisionPolicy"`
	State               string                      `json:"state"`
	DurationSeconds     int                         `json:"durationSeconds"`
	CreatedAt           time.Time                   `json:"createdAt"`
	ExpiresAt           time.Time                   `json:"expiresAt"`
	InviteSecret        string                      `json:"inviteSecret,omitempty"`
	InviteURL           string                      `json:"inviteUrl,omitempty"`
	QRDataURL           string                      `json:"qrDataUrl,omitempty"`
	FormSchema          []guest.FormField           `json:"formSchema,omitempty"`
	Roster              []guest.ExpectedParticipant `json:"roster,omitempty"`
	HasRoster           bool                        `json:"hasRoster"`
	SharedSources       []SharedSourceView          `json:"sharedSources,omitempty"`
}

type GuestRoomConfigView struct {
	DestinationDir       string                      `json:"destinationDir"`
	DurationMinutes      int                         `json:"durationMinutes"`
	Mode                 string                      `json:"mode,omitempty"`
	AutoApproveGuests    bool                        `json:"autoApproveGuests,omitempty"`
	PinCode              string                      `json:"pinCode,omitempty"`
	MaxDownloads         int                         `json:"maxDownloads,omitempty"`
	SharedPaths          []string                    `json:"sharedPaths,omitempty"`
	Title                string                      `json:"title"`
	Description          string                      `json:"description,omitempty"`
	DeadlineRFC3339      string                      `json:"deadlineRFC3339,omitempty"`
	CollisionPolicy      string                      `json:"collisionPolicy"` // "preserve_both" or "reject"
	FormSchema           []guest.FormField           `json:"formSchema,omitempty"`
	ExpectedParticipants []guest.ExpectedParticipant `json:"expectedParticipants,omitempty"`
}

type GuestView struct {
	ID            string    `json:"id"`
	Nickname      string    `json:"nickname"`
	ParticipantID string    `json:"participantId,omitempty"`
	State         string    `json:"state"`
	CreatedAt     time.Time `json:"createdAt"`
}

type GuestUploadView struct {
	ID          string            `json:"id"`
	GuestID     string            `json:"guestId"`
	GuestName   string            `json:"guestName"`
	FileName    string            `json:"fileName"`
	Size        int64             `json:"size"`
	State       string            `json:"state"`
	Transferred int64             `json:"transferred"`
	Speed       float64           `json:"speed"`
	CreatedAt   time.Time         `json:"createdAt"`
	CompletedAt time.Time         `json:"completedAt,omitempty"`
	SHA256      string            `json:"sha256,omitempty"`
	Error       string            `json:"error,omitempty"`
	FormValues  map[string]string `json:"formValues,omitempty"`
}

type GuestRoomStateView struct {
	Room             *GuestRoomView              `json:"room"`
	PendingGuests    []GuestView                 `json:"pendingGuests"`
	ApprovedGuests   []GuestView                 `json:"approvedGuests"`
	PendingUploads   []GuestUploadView           `json:"pendingUploads"`
	CompletedUploads []GuestUploadView           `json:"completedUploads"`
	RecentUploads    []GuestUploadView           `json:"recentUploads"`
	Roster           []guest.ExpectedParticipant `json:"roster,omitempty"`
}

type AuditListResult struct {
	Entries []audit.Entry `json:"entries"`
	Total   int           `json:"total"`
}

type TextMessageView struct {
	ID        string    `json:"id"`
	Sender    string    `json:"sender"`
	Content   string    `json:"content"`
	IsLink    bool      `json:"isLink"`
	URL       string    `json:"url,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// UploadView is the UI projection of an incoming upload (pending approval,
// in flight or finished). Received file paths are deliberately not part of
// the projection: the UI names uploads by their opaque ID and state.
type UploadView struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	Size             int64     `json:"size"`
	Created          time.Time `json:"created"`
	State            string    `json:"state"`
	Uploaded         int64     `json:"uploaded"`
	Speed            float64   `json:"speed"`
	SHA256           string    `json:"sha256,omitempty"`
	Reason           string    `json:"reason,omitempty"`
	Resumable        bool      `json:"resumable,omitempty"`
	CommittedOffset  int64     `json:"committedOffset,omitempty"`
	StorageFits      bool      `json:"storageFits"`
	StorageWarning   string    `json:"storageWarning,omitempty"`
	DeviceID         string    `json:"deviceId,omitempty"`
	DeviceName       string    `json:"deviceName,omitempty"`
	TrustedDevice    bool      `json:"trustedDevice,omitempty"`
	ApprovalReason   string    `json:"approvalReason,omitempty"`
	Category         string    `json:"category,omitempty"`
	ThumbSupported   bool      `json:"thumbSupported,omitempty"`
	PreviewSupported bool      `json:"previewSupported,omitempty"`
	Resolution       string    `json:"resolution,omitempty"`
}

type DownloadView struct {
	ID       string    `json:"id"`
	FileID   string    `json:"fileId"`
	Name     string    `json:"name"`
	Kind     string    `json:"kind"`
	Size     int64     `json:"size"`
	Created  time.Time `json:"created"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitempty"`
	State    string    `json:"state"`
	Written  int64     `json:"written"`
	Speed    float64   `json:"speed"`
	SHA256   string    `json:"sha256,omitempty"`
	Reason   string    `json:"reason,omitempty"`
}

// SharedFileView is the UI projection of one file currently shared with
// phones. The local filesystem path is deliberately not exposed.
type SharedFileView struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	Size             int64     `json:"size"`
	Created          time.Time `json:"created"`
	Category         string    `json:"category,omitempty"`
	ThumbSupported   bool      `json:"thumbSupported,omitempty"`
	PreviewSupported bool      `json:"previewSupported,omitempty"`
}

// SharedSourceView describes a desktop selection without exposing its local
// path. Folder sources are prepared for a later archive-transfer phase and
// are not yet listed as downloadable phone files.
type SharedSourceView struct {
	ID               string    `json:"id"`
	Kind             string    `json:"kind"`
	Name             string    `json:"name"`
	RootName         string    `json:"rootName,omitempty"`
	ItemCount        int       `json:"itemCount"`
	TotalBytes       int64     `json:"totalBytes"`
	Created          time.Time `json:"created"`
	Category         string    `json:"category,omitempty"`
	ThumbSupported   bool      `json:"thumbSupported,omitempty"`
	PreviewSupported bool      `json:"previewSupported,omitempty"`
}

type BatchItemView struct {
	ID               string `json:"id"`
	BatchID          string `json:"batchId"`
	Sequence         int    `json:"sequence"`
	RelativePath     string `json:"relativePath,omitempty"`
	DisplayName      string `json:"displayName"`
	DeclaredSize     int64  `json:"declaredSize"`
	LastModifiedMs   int64  `json:"lastModifiedMs,omitempty"`
	Transferred      int64  `json:"transferred"`
	State            string `json:"state"`
	Resumable        bool   `json:"resumable,omitempty"`
	SHA256           string `json:"sha256,omitempty"`
	Error            string `json:"error,omitempty"`
	Category         string `json:"category,omitempty"`
	ThumbSupported   bool   `json:"thumbSupported,omitempty"`
	PreviewSupported bool   `json:"previewSupported,omitempty"`
	DuplicateMatch   bool   `json:"duplicateMatch,omitempty"`
	Resolution       string `json:"resolution,omitempty"`
}

type BatchView struct {
	ID                 string          `json:"id"`
	Direction          string          `json:"direction"`
	Kind               string          `json:"kind"`
	RootName           string          `json:"rootName,omitempty"`
	Items              []BatchItemView `json:"items"`
	TotalItemCount     int             `json:"totalItemCount"`
	DeclaredTotalBytes int64           `json:"declaredTotalBytes"`
	TransferredBytes   int64           `json:"transferredBytes"`
	State              string          `json:"state"`
	ApprovalState      string          `json:"approvalState"`
	CreatedAt          time.Time       `json:"createdAt"`
	StartedAt          time.Time       `json:"startedAt,omitempty"`
	CompletedAt        time.Time       `json:"completedAt,omitempty"`
	Error              string          `json:"error,omitempty"`
	StorageFits        bool            `json:"storageFits"`
	StorageWarning     string          `json:"storageWarning,omitempty"`
	DeviceID           string          `json:"deviceId,omitempty"`
	DeviceName         string          `json:"deviceName,omitempty"`
	TrustedDevice      bool            `json:"trustedDevice,omitempty"`
	ApprovalReason     string          `json:"approvalReason,omitempty"`
	ConflictPolicy     string          `json:"conflictPolicy,omitempty"`
	DuplicateCount     int             `json:"duplicateCount,omitempty"`
	SkippedCount       int             `json:"skippedCount,omitempty"`
}

// SettingsView is the UI projection of persistent user settings.
type SettingsView struct {
	Version                    int                           `json:"version"`
	Theme                      string                        `json:"theme"`
	Locale                     string                        `json:"locale"`
	DownloadDir                string                        `json:"downloadDir"`
	EffectiveDir               string                        `json:"effectiveDir"`
	AutoStartSession           bool                          `json:"autoStartSession"`
	PreserveModTimes           bool                          `json:"preserveModTimes"`
	PreferredInterface         string                        `json:"preferredInterface"`
	VisibilityMode             string                        `json:"visibilityMode,omitempty"`
	VisibilityPreviousMode     string                        `json:"visibilityPreviousMode,omitempty"`
	VisibilityExpiresAt        string                        `json:"visibilityExpiresAt,omitempty"`
	QRSharingPaused            bool                          `json:"qrSharingPaused,omitempty"`
	MinimizeToTray             bool                          `json:"minimizeToTray"`
	LaunchOnLogin              bool                          `json:"launchOnLogin"`
	TraySupported              bool                          `json:"traySupported,omitempty"`
	AutostartSupported         bool                          `json:"autostartSupported,omitempty"`
	NotificationsEnabled       bool                          `json:"notificationsEnabled"`
	QuietMode                  bool                          `json:"quietMode"`
	HideNotificationFilenames  bool                          `json:"hideNotificationFilenames"`
	NotifyIncomingTransfers    bool                          `json:"notifyIncomingTransfers"`
	NotifyCompletedTransfers   bool                          `json:"notifyCompletedTransfers"`
	NotifyFailedTransfers      bool                          `json:"notifyFailedTransfers"`
	NotifyQuickText            bool                          `json:"notifyQuickText"`
	NotifyPairingRequests      bool                          `json:"notifyPairingRequests"`
	NotifyGuestRequests        bool                          `json:"notifyGuestRequests"`
	NotificationsSupported     bool                          `json:"notificationsSupported,omitempty"`
	HistoryRetentionDays       int                           `json:"historyRetentionDays"`
	HistoryMaxRecords          int                           `json:"historyMaxRecords"`
	RequireEncryptedTransport  bool                          `json:"requireEncryptedTransport"`
	LocalHTTPSEnabled          bool                          `json:"localHttpsEnabled"`
	AutoClipboardSync          bool                          `json:"autoClipboardSync"`
	ConflictPolicy             string                        `json:"conflictPolicy"`
	TransferConcurrencyMode    string                        `json:"transferConcurrencyMode"`
	TransferConcurrency        int                           `json:"transferConcurrency"`
	OrganizationRule           string                        `json:"organizationRule"`
	DestinationProfiles        []settings.DestinationProfile `json:"destinationProfiles,omitempty"`
	ActiveDestinationProfileID string                        `json:"activeDestinationProfileId,omitempty"`
	UploadBandwidthLimitBps    int64                         `json:"uploadBandwidthLimitBps"`
	DownloadBandwidthLimitBps  int64                         `json:"downloadBandwidthLimitBps"`
	RemoteModeEnabled          bool                          `json:"remoteModeEnabled"`
	SignalingURL               string                        `json:"signalingUrl"`
	SignalingAuthToken         string                        `json:"signalingAuthToken,omitempty"`
	STUNURLs                   []string                      `json:"stunUrls,omitempty"`
	TURNURLs                   []string                      `json:"turnUrls,omitempty"`
	TURNUsername               string                        `json:"turnUsername,omitempty"`
	TURNCredential             string                        `json:"turnCredential,omitempty"`
}

// LocalHTTPSStatus describes the opt-in Local CA HTTPS state for browser & PWA sharing.
type LocalHTTPSStatus struct {
	Enabled      bool     `json:"enabled"`
	Active       bool     `json:"active"`
	HasCA        bool     `json:"hasCa"`
	CASHA256     string   `json:"caSha256,omitempty"`
	CACertPath   string   `json:"caCertPath,omitempty"`
	CADownload   string   `json:"caDownloadUrl,omitempty"`
	MDNSHostname string   `json:"mdnsHostname,omitempty"`
	HTTPSURL     string   `json:"httpsUrl,omitempty"`
	MDNSHTTPSURL string   `json:"mdnsHttpsUrl,omitempty"`
	SANs         []string `json:"sans,omitempty"`
}

// App owns the Flitnix core instances and the desktop lifecycle.
type App struct {
	ctx context.Context

	store          *transfer.Store
	quota          *transfer.QuotaManager
	dataDir        string
	recoveryDir    string
	settingsStore  *settings.Store
	autostart      *autostart.Manager
	tray           *tray.Service
	notify         *notify.Manager
	trayIcon       []byte
	startHidden    bool
	windowHidden   atomic.Bool
	quitRequested  atomic.Bool
	sessions       *session.Manager
	shortCodes     *session.ShortCodeManager
	transfers      *transfer.Service
	coordinator    *transfer.Coordinator
	registry       *transfer.Registry
	downloads      *transfer.DownloadRegistry
	guestMgr       *guest.Manager
	textStore      *textmsg.Store
	clipboardMgr   *clipboard.Coordinator
	auditStore     *audit.Store
	historyStore   *history.Store
	templateStore  *guest.TemplateStore
	devicesStore   *devices.Store
	hostIdentity   *devices.HostIdentity
	localHTTPS     *server.LocalHTTPSManager
	pairing        *devices.PairingCoordinator
	visibility     *devices.VisibilityManager
	discovery      *discovery.Service
	peerMgr        *peerTransferManager
	remoteMgr      *remote.Manager
	remoteSASMu    sync.Mutex
	remoteSASChs   map[string]chan bool
	syncStore      *flitsync.FolderStore
	syncMgr        *flitsync.Manager
	mediaMgr       *media.Manager
	mediaTempMu    sync.Mutex
	mediaTempMap   map[string]string
	compactMgr     *compactManager
	pingLimiter    *server.PingRateLimiter
	pingAlertsMuted atomic.Bool
	bandwidth      *transfer.BandwidthController
	scheduler      *schedule.Store
	scheduleWake   chan struct{}
	shareCoalescer *shareBatchCoalescer
	events         *events.Hub
	thumbCache     *preview.ThumbCache
	inhibitor      power.Inhibitor
	updater        *update.Service
	startupMu      sync.Mutex
	startupDone    bool
	initialShares  []string

	phoneContactMu   sync.Mutex
	lastPhoneContact *time.Time

	// source supplies live network-interface state for the session
	// address decisions; tests inject synthetic interfaces.
	source netenv.Provider

	netMonitor *netenv.Monitor

	// batchMu serializes batch decisions (approve, reject, cancel) so the
	// coordinator and the upload service always move together and a repeated
	// or concurrent decision observes a settled state.
	batchMu sync.Mutex

	srvMu       sync.Mutex
	srv         *server.Server
	srvListen   string
	serveCancel context.CancelFunc
	serveDone   chan error

	bgCancel     context.CancelFunc
	bgWg         sync.WaitGroup
	shutdownOnce sync.Once
}

func resolveDataDir() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return filepath.Join(os.TempDir(), "flitnix")
		}
		return filepath.Join(home, ".config", "flitnix")
	}
	return filepath.Join(dir, "flitnix")
}

// NewApp constructs the application: receive store configured from persistent
// settings (or default ~/Downloads/Flitnix), a fresh session manager, transfer
// service and shared-file registry. The HTTP server is not started here; it starts
// lazily when the first session is created and stops again when the last
// session ends.
func NewApp() (*App, error) {
	dataDir := resolveDataDir()
	settingsStore, err := settings.NewStore(filepath.Join(dataDir, "settings.json"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "flitnix: settings store initialization warning: %v\n", err)
		settingsStore, _ = settings.NewStore("")
	}
	initialDir := ""
	if settingsStore != nil {
		initialDir = settingsStore.Get().DownloadDir
	}
	store, err := transfer.NewStore(transfer.StoreConfig{Dir: initialDir})
	if err != nil {
		return nil, err
	}
	if settingsStore != nil {
		store.SetPreserveModTimes(settingsStore.Get().PreserveModTimes)
	}
	auditStore, err := audit.NewStore(filepath.Join(dataDir, "audit.jsonl"), 10000)
	if err != nil {
		fmt.Fprintf(os.Stderr, "flitnix: audit store initialization warning: %v\n", err)
	}
	historyStore, err := history.NewStore(filepath.Join(dataDir, "history.jsonl"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "flitnix: history store initialization warning: %v\n", err)
	}
	templateStore, err := guest.NewTemplateStore(filepath.Join(dataDir, "templates.json"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "flitnix: template store initialization warning: %v\n", err)
	}
	devicesStore, err := devices.NewStore(filepath.Join(dataDir, "devices.json"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "flitnix: devices store initialization warning: %v\n", err)
	}
	hostIdentity, err := devices.LoadOrCreateHostIdentity(filepath.Join(dataDir, "host_identity.json"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "flitnix: host identity initialization warning: %v\n", err)
	}
	pairingCoord := devices.NewPairingCoordinator(hostIdentity, devicesStore)
	// F-05: make the pairing failure counter and lockout survive restarts. A
	// corrupt or unwritable record fails closed inside the coordinator; here we
	// only surface the startup problem the same way the other stores do.
	if err := pairingCoord.EnableDurableLockout(filepath.Join(dataDir, "pairing_security.json")); err != nil {
		fmt.Fprintf(os.Stderr, "flitnix: pairing lockout persistence warning: %v\n", err)
	}

	quota := transfer.NewQuotaManager(transfer.QuotaConfig{DefaultDir: store.Dir()})
	guestMgr := guest.NewManager()
	guestMgr.SetQuotaManager(quota)

	initialVis := devices.VisibilityState{
		Mode:                    devices.VisibilityTrustedOnly,
		PreviousRestrictiveMode: devices.VisibilityTrustedOnly,
	}
	if settingsStore != nil {
		cur := settingsStore.Get()
		if cur.VisibilityMode != "" {
			initialVis.Mode = devices.VisibilityMode(cur.VisibilityMode)
		}
		if cur.VisibilityPreviousMode != "" {
			initialVis.PreviousRestrictiveMode = devices.VisibilityMode(cur.VisibilityPreviousMode)
		}
		initialVis.TemporaryExpiresAt = cur.VisibilityExpiresAt
	}
	visMgr := devices.NewVisibilityManager(initialVis, time.Now)
	schedStore, err := schedule.NewStore(dataDir, time.Now)
	if err != nil {
		fmt.Fprintf(os.Stderr, "flitnix: schedule store initialization warning: %v\n", err)
	}
	var upBps, downBps int64
	if settingsStore != nil {
		cfg := settingsStore.Get()
		upBps, downBps = cfg.UploadBandwidthLimitBps, cfg.DownloadBandwidthLimitBps
	}

	a := &App{
		store:         store,
		quota:         quota,
		dataDir:       dataDir,
		recoveryDir:   filepath.Join(dataDir, "recovery"),
		settingsStore: settingsStore,
		autostart:     autostart.NewManager(autostart.Config{Args: []string{"--background"}}),
		shortCodes:    session.NewShortCodeManager(session.ShortCodeConfig{}),
		transfers:     transfer.NewService(transfer.Config{Store: store, Quota: quota}),
		coordinator:   transfer.NewCoordinator(transfer.CoordinatorConfig{}),
		registry:      transfer.NewRegistry(),
		downloads:     transfer.NewDownloadRegistry(),
		guestMgr:      guestMgr,
		textStore:     textmsg.NewStore(),
		auditStore:    auditStore,
		historyStore:  historyStore,
		templateStore: templateStore,
		devicesStore:  devicesStore,
		hostIdentity:  hostIdentity,
		localHTTPS:    server.NewLocalHTTPSManager(filepath.Join(dataDir, "local_ca")),
		pairing:       pairingCoord,
		visibility:    visMgr,
		bandwidth:     transfer.NewBandwidthController(upBps, downBps),
		scheduler:     schedStore,
		scheduleWake:  make(chan struct{}, 1),
		events:        events.NewHub(),
		thumbCache:    preview.NewThumbCache(0, 0),
		inhibitor:     power.New(),
		source:        netenv.DefaultSource(),
		updater:       update.New(update.Config{RepoOwner: "RobinMillford", RepoName: "flitnix"}),
	}
	a.shareCoalescer = newShareBatchCoalescer(defaultShareCoalesceWindow, func(paths []string) {
		// Add all OS-provided paths as one batch only after the debounce, so a
		// multi-select from Explorer/Finder produces a single shared folder root
		// and a single notification rather than one per file.
		views, err := a.AddDroppedSources(paths)
		if err != nil {
			fmt.Fprintf(os.Stderr, "flitnix: OS share integration partial error: %v\n", err)
		}
		if len(views) > 0 && a.ctx != nil && a.ctx.Value("frontend") != nil {
			runtime.EventsEmit(a.ctx, "shares:added", map[string]any{"count": len(views)})
		}
		a.bringToFront()
	})
	hostIDForClip := ""
	if hostIdentity != nil {
		hostIDForClip = hostIdentity.HostID
	}
	hostNameForClip, _ := os.Hostname()
	if strings.TrimSpace(hostNameForClip) == "" {
		hostNameForClip = "Desktop"
	}
	a.clipboardMgr = clipboard.NewCoordinator(clipboard.Config{
		HostDeviceID: hostIDForClip,
		HostName:     hostNameForClip,
		OnLocalSync: func(item clipboard.SyncItem) {
			a.publishClipboardItem("", item)
		},
		OnRemoteSync: func(item clipboard.SyncItem) {
			a.publishClipboardItem(item.OriginDeviceID, item)
		},
		OnState: func(st clipboard.StatusView) {
			if a.events != nil {
				a.events.PublishDesktop(events.TypeClipboardState, st)
			}
		},
	})
	if settingsStore != nil {
		cfg := settingsStore.Get()
		a.clipboardMgr.SetEnabled(cfg.AutoClipboardSync)
		a.transfers.SetConflictPolicy(transfer.NormalizeConflictPolicy(cfg.ConflictPolicy))
		a.transfers.SetOrganizationRule(transfer.NormalizeOrganizationRule(cfg.OrganizationRule))
		a.coordinator.SetConcurrency(cfg.TransferConcurrencyMode, cfg.TransferConcurrency)
	}
	a.initRemoteManager()
	a.initSyncManager()
	a.initMediaManager()
	a.initCompactAndPing()
	a.downloads.SetEventHook(func(d transfer.Download, isProgress bool) {
		if a.events == nil {
			return
		}
		dv := downloadView(d)
		if isProgress {
			if a.events.AllowProgress("dl:"+d.ID, events.DefaultProgressInterval) {
				a.events.PublishPersonal(d.Session, events.TypeDownloadProgress, dv)
			}
			return
		}
		a.events.PublishPersonal(d.Session, events.TypeDownloadUpdated, dv)
	})
	if a.pairing != nil {
		a.pairing.OnPromptChanged = func(st devices.PairingStatusView) {
			if a.events != nil {
				a.events.PublishDesktop(events.TypePairingPrompt, st)
			}
		}
	}
	if settingsStore != nil {
		// If a stale temporary_everyone expired while the app was closed,
		// normalize and persist the reverted restrictive state right away.
		normalized := visMgr.Evaluate()
		cur := settingsStore.Get()
		if cur.VisibilityMode != string(normalized.Mode) ||
			cur.VisibilityPreviousMode != string(normalized.PreviousRestrictiveMode) ||
			!cur.VisibilityExpiresAt.Equal(normalized.TemporaryExpiresAt) {
			cur.VisibilityMode = string(normalized.Mode)
			cur.VisibilityPreviousMode = string(normalized.PreviousRestrictiveMode)
			cur.VisibilityExpiresAt = normalized.TemporaryExpiresAt
			_ = settingsStore.Save(cur)
		}
	}
	visMgr.SetHooks(
		func(st devices.VisibilityState) {
			if a.discovery != nil {
				a.discovery.NotifyEndpointChanged()
			}
			a.startupMu.Lock()
			ctx := a.ctx
			a.startupMu.Unlock()
			if ctx != nil && ctx.Value("frontend") != nil {
				runtime.EventsEmit(ctx, "visibility:changed", st)
			}
			a.updateTrayState()
		},
		func(st devices.VisibilityState) error {
			if a.settingsStore == nil {
				return nil
			}
			cur := a.settingsStore.Get()
			cur.VisibilityMode = string(st.Mode)
			cur.VisibilityPreviousMode = string(st.PreviousRestrictiveMode)
			cur.VisibilityExpiresAt = st.TemporaryExpiresAt
			return a.settingsStore.Save(cur)
		},
	)
	a.netMonitor = netenv.NewMonitor(appSourceProxy{app: a},
		netenv.WithPreferredInterface(func() string {
			if a.settingsStore != nil {
				return a.settingsStore.Get().PreferredInterface
			}
			return ""
		}),
		netenv.WithServerAddress(func() string {
			return a.ServerAddress()
		}),
	)
	a.netMonitor.OnChange(func(state netenv.NetworkState) {
		a.handleNetworkChange(state)
	})
	a.peerMgr = newPeerTransferManager(a, dataDir)
	a.discovery = discovery.NewService(discovery.Config{
		HostIdentity: a.hostIdentity,
		TrustedDevices: func() []devices.Device {
			return a.ListTrustedDevices()
		},
		VisibilityMode: func() devices.VisibilityMode {
			return a.GetVisibilityState().Mode
		},
		LocalEndpoint: a.discoveryLocalEndpoint,
		OnPeersChanged: func(peers []discovery.Peer) {
			a.startupMu.Lock()
			ctx := a.ctx
			a.startupMu.Unlock()
			if ctx != nil && ctx.Value("frontend") != nil {
				runtime.EventsEmit(ctx, "discovery:peers", peers)
			}
		},
	})
	a.sessions = session.NewManager(session.Config{OnExpire: a.releaseSession, OnEnd: a.logSessionEnd})
	return a, nil
}

// releaseSession frees everything a session owned once it can no longer be
// used. EndSession does the same for explicit endings; this covers idle
// expiry, which previously left the session's pending and approved uploads
// and its batches behind. A session with a live transfer stream is pinned and
// never expires, so this can never fail a transfer that is making progress.
//
// It deliberately does not take batchMu: it runs from inside session-manager
// calls that batch decisions themselves make (finding a batch's session), and
// every step here is idempotent and safe against a concurrent decision, which
// fails closed and withdraws its own approvals.
func (a *App) releaseSession(key string) {
	a.transfers.CancelSession(key)
	_ = a.coordinator.CloseSession(key)
	a.discardEmptyRoots(key)
	a.downloads.CancelSession(key)
	for _, sf := range a.registry.ListSession(key) {
		a.registry.Remove(sf.ID)
	}
	for _, source := range a.registry.ListSourceSession(key) {
		a.registry.RemoveSource(source.ID)
	}
	if a.shortCodes != nil {
		for _, childKey := range a.shortCodes.RevokeForSession(key) {
			for _, cs := range a.sessions.ActiveSessions() {
				if cs.Key() == childKey {
					a.transfers.CancelSession(childKey)
					_ = a.coordinator.CloseSession(childKey)
					a.discardEmptyRoots(childKey)
					a.downloads.CancelSession(childKey)
					a.sessions.RevokeSession(cs)
				}
			}
		}
	}
	a.textStore.Clear(key)
	if a.events != nil {
		a.events.CloseSession(key, "session_expired")
	}
}

// startup records the Wails runtime context so bound methods can call the
// runtime (native file dialogs).
func (a *App) startup(ctx context.Context) {
	a.startupMu.Lock()
	a.ctx = ctx
	initial := a.initialShares
	a.startupDone = true
	a.windowHidden.Store(a.startHidden)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	a.bgCancel = bgCancel
	a.startupMu.Unlock()

	if ctx != nil && ctx.Value("frontend") != nil {
		a.initNotify()
		a.initTray()
	}
	ensureLinuxNautilusScript()

	if a.netMonitor != nil {
		a.netMonitor.Start(bgCtx)
	}
	if a.discovery != nil {
		a.discovery.Start(bgCtx)
	}
	if a.scheduler != nil {
		a.bgWg.Add(1)
		go func() {
			defer a.bgWg.Done()
			a.runSchedulerLoop(bgCtx)
		}()
	}
	if a.events != nil {
		a.bgWg.Add(1)
		go func() {
			defer a.bgWg.Done()
			a.runEventsBridge(bgCtx)
		}()
	}
	if a.syncMgr != nil {
		_ = a.syncMgr.Start(bgCtx)
	}

	if a.visibility != nil {
		a.bgWg.Add(1)
		go func() {
			defer a.bgWg.Done()
			ticker := time.NewTicker(1 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-bgCtx.Done():
					return
				case <-ticker.C:
					a.visibility.Evaluate()
				}
			}
		}()
	}

	if a.historyStore != nil {
		a.bgWg.Add(1)
		go func() {
			defer a.bgWg.Done()
			// Non-blocking startup prune + periodic 6-hour background retention cleanup.
			_, _ = a.ApplyHistoryRetentionNow()
			ticker := time.NewTicker(6 * time.Hour)
			defer ticker.Stop()
			for {
				select {
				case <-bgCtx.Done():
					return
				case <-ticker.C:
					_, _ = a.ApplyHistoryRetentionNow()
				}
			}
		}()
	}

	if len(initial) > 0 {
		_, _ = a.AddDroppedSources(initial)
	}

	if a.settingsStore != nil && a.settingsStore.Get().AutoStartSession {
		a.bgWg.Add(1)
		go func() {
			defer a.bgWg.Done()
			select {
			case <-bgCtx.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
			if a.sessions.Len() == 0 {
				_, _ = a.StartSession("")
			}
		}()
	}
}

// ensureLinuxNautilusScript ensures the "Share with Flitnix" Nautilus script
// is installed in ~/.local/share/nautilus/scripts if GNOME/Nautilus is present.
func ensureLinuxNautilusScript() {
	if stdlibRuntime.GOOS != "linux" {
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	scriptsDir := filepath.Join(home, ".local", "share", "nautilus", "scripts")
	nautilusDir := filepath.Join(home, ".local", "share", "nautilus")
	desktopEnv := strings.ToLower(os.Getenv("XDG_CURRENT_DESKTOP"))
	// Only auto-provision if Nautilus data directory exists or user is in a GNOME desktop session
	if _, err := os.Stat(nautilusDir); os.IsNotExist(err) && !strings.Contains(desktopEnv, "gnome") {
		return
	}
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		return
	}
	scriptPath := filepath.Join(scriptsDir, "Share with Flitnix")
	if _, err := os.Stat(scriptPath); err == nil {
		return // already present
	}
	content := `#!/usr/bin/env bash
# Share with Flitnix - GNOME Files (Nautilus) script
# Passes selected files and folders, or current folder if none selected.

if [ "$#" -gt 0 ]; then
    exec flitnix "$@"
elif [ -n "${NAUTILUS_SCRIPT_SELECTED_FILE_PATHS:-}" ]; then
    mapfile -t paths <<< "${NAUTILUS_SCRIPT_SELECTED_FILE_PATHS}"
    exec flitnix "${paths[@]}"
elif [ -n "${NAUTILUS_SCRIPT_CURRENT_URI:-}" ]; then
    exec flitnix "${NAUTILUS_SCRIPT_CURRENT_URI}"
else
    exec flitnix
fi
`
	_ = os.WriteFile(scriptPath, []byte(content), 0o755)
}

func (a *App) enqueueExternalSharePaths(normPaths []string) {
	a.enqueueExternalSharePathsMode(normPaths, false)
}

// enqueueExternalSharePathsMode adds OS-provided paths to the shared registry.
// Debounced mode is used for real per-file OS launches; explicit mode adds the
// paths immediately for single-launch multi-file arguments (CLI/second-instance
// delivery with a full batch in one call).
func (a *App) enqueueExternalSharePathsMode(normPaths []string, immediate bool) {
	if len(normPaths) == 0 {
		a.bringToFront()
		return
	}
	a.startupMu.Lock()
	if !a.startupDone {
		existing := make(map[string]bool, len(a.initialShares))
		for _, p := range a.initialShares {
			existing[p] = true
		}
		for _, p := range normPaths {
			if !existing[p] {
				existing[p] = true
				a.initialShares = append(a.initialShares, p)
			}
		}
		a.startupMu.Unlock()
		a.bringToFront()
		return
	}
	a.startupMu.Unlock()

	// Let the coalescer own the actual insertion for per-file OS launches:
	// Explorer/Finder commonly starts one instance per selected file, and
	// adding each invocation separately would split one selection into many
	// batches. A single launch carrying several paths is already one batch.
	if a.shareCoalescer != nil && !immediate {
		a.shareCoalescer.Enqueue(normPaths)
		return
	}
	views, err := a.AddDroppedSources(normPaths)
	if err != nil {
		fmt.Fprintf(os.Stderr, "flitnix: OS share integration partial error: %v\n", err)
	}
	if len(views) > 0 && a.ctx != nil && a.ctx.Value("frontend") != nil {
		runtime.EventsEmit(a.ctx, "shares:added", map[string]any{"count": len(views)})
	}
	a.bringToFront()
}

// onSecondInstanceLaunch is invoked when a second instance of Flitnix launches.
// It extracts file and folder arguments from the second instance, normalizes them
// relative to the second instance's working directory, coalesces rapid invocations
// into one share batch, and restores/shows the application window.
func (a *App) onSecondInstanceLaunch(data options.SecondInstanceData) {
	cleanedArgs, _ := stripBackgroundFlag(data.Args)
	normPaths := ExtractSharePaths(cleanedArgs, data.WorkingDirectory, func(raw string, err error) {
		fmt.Fprintf(os.Stderr, "flitnix: second-instance invalid path %q: %v\n", raw, err)
	})
	// Multiple arguments in one second-instance invocation are already a
	// batch, even when they normalize to one unique path (duplicates). Do not
	// wait for the per-file debounce in that case.
	a.enqueueExternalSharePathsMode(normPaths, len(cleanedArgs) > 1)
}

// onMacFileOpen is invoked when macOS opens files with the running application.
func (a *App) onMacFileOpen(filePath string) {
	normPaths := ExtractSharePaths([]string{filePath}, "", func(raw string, err error) {
		fmt.Fprintf(os.Stderr, "flitnix: mac open-file invalid path %q: %v\n", raw, err)
	})
	a.enqueueExternalSharePaths(normPaths)
}

// bringToFront restores a minimized window and brings it to the foreground.
func (a *App) bringToFront() {
	a.startupMu.Lock()
	ctx := a.ctx
	a.startupMu.Unlock()

	if ctx != nil && ctx.Value("frontend") != nil {
		runtime.WindowUnminimise(ctx)
		runtime.WindowShow(ctx)
	}
}

func (a *App) initTray() {
	a.startupMu.Lock()
	if a.tray != nil {
		a.startupMu.Unlock()
		return
	}
	t := tray.NewService(a.trayIcon, tray.Callbacks{
		OnOpen:         func() { a.RestoreWindow() },
		OnHide:         func() { a.HideWindow() },
		OnToggleWindow: func() { a.ToggleWindow() },
		OnSetVisibility: func(mode string) {
			if _, err := a.SetVisibilityMode(mode); err == nil {
				a.updateTrayState()
			}
		},
		OnToggleQuietMode: func() {
			a.ToggleQuietMode()
		},
		OnOpenSettings: func() {
			a.RestoreWindow()
			a.emitFrontendEvent("flitnix:navigate", map[string]string{"tab": "settings"})
		},
		OnQuit: func() { a.QuitApp() },
	})
	a.tray = t
	a.startupMu.Unlock()

	t.Start(a.buildTrayState())
}

// ToggleQuietMode toggles notification Do-Not-Disturb mode from the tray or UI.
func (a *App) ToggleQuietMode() bool {
	if a.settingsStore == nil {
		return false
	}
	cur := a.settingsStore.Get()
	cur.QuietMode = !cur.QuietMode
	if err := a.settingsStore.Save(cur); err != nil {
		return !cur.QuietMode
	}
	if a.notify != nil {
		a.notify.SetPolicy(a.notifyPolicyFromSettings())
	}
	a.updateTrayState()
	a.emitFrontendEvent("settings:changed", a.GetSettings())
	return cur.QuietMode
}

func (a *App) buildTrayState() tray.State {
	vis := a.GetVisibilityState()
	sessCount := 0
	if a.sessions != nil {
		sessCount = a.sessions.Len()
	}
	pendingCount := 0
	if a.transfers != nil {
		pendingCount += a.transfers.Counts().Pending
	}
	if a.guestMgr != nil {
		if gr := a.guestMgr.ActiveRoom(); gr != nil {
			for _, g := range gr.ListGuests() {
				if g.State == guest.GuestPending {
					pendingCount++
				}
			}
			for _, u := range gr.ListUploads() {
				if u.State == guest.UploadPendingApproval {
					pendingCount++
				}
			}
		}
	}

	visLabel := "Trusted Devices"
	switch vis.Mode {
	case devices.VisibilityHidden:
		visLabel = "Hidden (Offline)"
	case devices.VisibilityTemporaryEveryone:
		visLabel = "Open (10 min)"
	case devices.VisibilityEveryone:
		visLabel = "Everyone on LAN"
	}

	status := "Flitnix Ready · " + visLabel
	if pendingCount > 0 {
		status = fmt.Sprintf("Flitnix · %d pending approval", pendingCount)
	} else if sessCount > 0 {
		status = fmt.Sprintf("Flitnix Active (%d session) · %s", sessCount, visLabel)
	}

	quiet := a.settingsStore != nil && a.settingsStore.Get().QuietMode
	return tray.State{
		Tooltip:          status,
		StatusLabel:      status,
		Attention:        pendingCount > 0,
		WindowVisible:    !a.windowHidden.Load(),
		VisibilityMode:   string(vis.Mode),
		QuietMode:        quiet,
		HasActiveSession: sessCount > 0,
		PendingCount:     pendingCount,
	}
}

func (a *App) updateTrayState() {
	a.startupMu.Lock()
	t := a.tray
	a.startupMu.Unlock()
	if t != nil && t.Supported() {
		t.Update(a.buildTrayState())
	}
}

func (a *App) shouldMinimizeToTray() bool {
	if a.tray == nil || !a.tray.Supported() {
		return false
	}
	if a.settingsStore != nil && !a.settingsStore.Get().MinimizeToTray {
		return false
	}
	return true
}

// beforeClose hides the window to tray when close-to-tray is active and tray is
// available, unless an explicit Quit was requested. Returning true prevents exit.
func (a *App) beforeClose(ctx context.Context) bool {
	if a.quitRequested.Load() {
		return false
	}
	if a.shouldMinimizeToTray() {
		a.HideWindow()
		return true
	}
	return false
}

// RestoreWindow unminimizes, shows, and brings the main Flitnix window to focus.
func (a *App) RestoreWindow() {
	a.windowHidden.Store(false)
	a.bringToFront()
	a.updateTrayState()
}

// HideWindow hides the main window to the background tray while keeping the
// HTTP server, discovery, and active transfers running.
func (a *App) HideWindow() {
	a.windowHidden.Store(true)
	a.startupMu.Lock()
	ctx := a.ctx
	a.startupMu.Unlock()
	if ctx != nil && ctx.Value("frontend") != nil {
		runtime.WindowHide(ctx)
	}
	a.updateTrayState()
}

// ToggleWindow alternates between showing and hiding the main desktop window.
func (a *App) ToggleWindow() {
	if a.windowHidden.Load() {
		a.RestoreWindow()
		return
	}
	a.HideWindow()
}

// QuitApp triggers a clean explicit shutdown bypassing close-to-tray interception.
func (a *App) QuitApp() {
	a.quitRequested.Store(true)
	a.startupMu.Lock()
	ctx := a.ctx
	a.startupMu.Unlock()
	if ctx != nil && ctx.Value("frontend") != nil {
		runtime.Quit(ctx)
		return
	}
	a.shutdown(context.Background())
}

// shortKey returns a bounded prefix of a session's non-secret key for log
// lines. Full keys are 64 hex characters; eight identify which session a
// line is about without resembling any secret (tokens are unrelated
// values), and nothing longer than the prefix is ever logged.
func shortKey(key string) string {
	if len(key) > 8 {
		return key[:8]
	}
	return key
}

// logSessionEnd records why a pairing session ended — idle expiry, revocation
// or shutdown — using the manager's OnEnd diagnostics. Unknown end reasons
// used to be reported only as "Session ended" on the phone; this line is the
// desktop-side counterpart that names the cause. Log contents stay within
// the privacy rules: a non-secret key prefix and a reason category, never
// tokens, pairing URLs, cookies or paths.
func (a *App) logSessionEnd(ev session.EndEvent) {
	fmt.Fprintf(os.Stderr, "flitnix: session %s ended: %s\n", shortKey(ev.Key), ev.Reason)
	if a.events != nil {
		reason := "session_revoked"
		if ev.Reason == session.EndIdleExpiry {
			reason = "session_expired"
		}
		a.events.CloseSession(ev.Key, reason)
		a.events.PublishDesktop(events.TypeSessionEnded, map[string]string{
			"key":    shortKey(ev.Key),
			"reason": string(ev.Reason),
		})
	}
}

func (a *App) runEventsBridge(ctx context.Context) {
	if a.events == nil {
		return
	}
	sub, err := a.events.SubscribeDesktop()
	if err != nil {
		return
	}
	defer sub.Close()

	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.Done():
			return
		case <-sub.Resync():
			a.emitFrontendEvent("flitnix:event", map[string]any{
				"type": "resync",
			})
		case ev := <-sub.C():
			a.emitFrontendEvent("flitnix:event", map[string]any{
				"id":      ev.ID,
				"type":    ev.Type,
				"ts":      ev.Timestamp,
				"scope":   ev.Scope,
				"payload": ev.RawPayload,
			})
			a.handleDesktopEvent(ev)
		}
	}
}

func (a *App) initNotify() {
	a.startupMu.Lock()
	if a.notify != nil {
		a.startupMu.Unlock()
		return
	}
	pol := a.notifyPolicyFromSettings()
	mgr := notify.NewManager(pol, a.handleNotificationAction)
	a.notify = mgr
	a.startupMu.Unlock()
}

func (a *App) notifyPolicyFromSettings() notify.Policy {
	if a.settingsStore == nil {
		return notify.DefaultPolicy()
	}
	s := a.settingsStore.Get()
	return notify.Policy{
		Enabled:         s.NotificationsEnabled,
		QuietMode:       s.QuietMode,
		HideFilenames:   s.HideNotificationFilenames,
		Incoming:        s.NotifyIncomingTransfers,
		Completed:       s.NotifyCompletedTransfers,
		Failed:          s.NotifyFailedTransfers,
		QuickText:       s.NotifyQuickText,
		PairingRequests: s.NotifyPairingRequests,
		GuestRequests:   s.NotifyGuestRequests,
	}
}

func decodeEventPayload[T any](raw any) (T, bool) {
	var zero T
	if raw == nil {
		return zero, false
	}
	if direct, ok := raw.(T); ok {
		return direct, true
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return zero, false
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		return zero, false
	}
	return out, true
}

func (a *App) handleDesktopEvent(ev events.DesktopEvent) {
	if ev.Type != events.TypeHistoryUpdated && !strings.HasSuffix(ev.Type, ".progress") && ev.Type != events.TypePeerTransfer {
		a.updateTrayState()
	}
	if ev.Type != events.TypeHistoryUpdated {
		a.recordHistoryFromEvent(ev)
	}
	a.startupMu.Lock()
	n := a.notify
	a.startupMu.Unlock()
	if n == nil {
		return
	}
	pol := n.Policy()

	switch ev.Type {
	case events.TypeBatchPending:
		bv, ok := decodeEventPayload[BatchView](ev.RawPayload)
		if !ok || bv.ApprovalState != string(transfer.ApprovalPending) {
			return
		}
		name := bv.RootName
		if name == "" && len(bv.Items) > 0 {
			name = bv.Items[0].DisplayName
		}
		sender := bv.DeviceName
		if sender == "" {
			sender = "Connected mobile device"
		}
		title, body := notify.FormatIncomingSummary(pol.HideFilenames, sender, name, bv.TotalItemCount, client.FormatBytes(bv.DeclaredTotalBytes))
		n.Notify(notify.Notification{
			Key:           "batch:pending:" + bv.ID,
			Category:      notify.CatIncomingTransfer,
			Title:         title,
			Body:          body,
			DefaultAction: notify.Action{Kind: notify.ActionOpenWindow},
			Actions: []notify.Action{
				{Kind: notify.ActionApproveBatch, TargetID: bv.ID, Label: "Approve"},
				{Kind: notify.ActionDeclineBatch, TargetID: bv.ID, Label: "Decline"},
				{Kind: notify.ActionOpenWindow, Label: "Open"},
			},
		})

	case events.TypeBatchUpdated:
		bv, ok := decodeEventPayload[BatchView](ev.RawPayload)
		if !ok {
			return
		}
		name := bv.RootName
		if name == "" && len(bv.Items) > 0 {
			name = bv.Items[0].DisplayName
		}
		switch bv.State {
		case string(transfer.BatchStateCompleted):
			title, body := notify.FormatCompletedSummary(pol.HideFilenames, "upload", name, bv.TotalItemCount)
			n.Notify(notify.Notification{
				Key:           "batch:done:" + bv.ID,
				Category:      notify.CatTransferCompleted,
				Title:         title,
				Body:          body,
				DefaultAction: notify.Action{Kind: notify.ActionRevealTransfer, TargetID: bv.ID},
				Actions: []notify.Action{
					{Kind: notify.ActionRevealTransfer, TargetID: bv.ID, Label: "Open Folder"},
				},
			})
		case string(transfer.BatchStateFailed):
			body := "Transfer failed"
			if !pol.HideFilenames && name != "" {
				body = fmt.Sprintf("%s did not finish", notify.SanitizeText(name, 64))
			}
			n.Notify(notify.Notification{
				Key:           "batch:fail:" + bv.ID,
				Category:      notify.CatTransferFailed,
				Title:         "Transfer failed",
				Body:          body,
				DefaultAction: notify.Action{Kind: notify.ActionOpenWindow},
			})
		}

	case events.TypeUploadPending, events.TypeUploadUpdated:
		uv, ok := decodeEventPayload[UploadView](ev.RawPayload)
		if !ok || a.requireStandalone(uv.ID) != nil {
			// Batch items are already summarized at the batch level to avoid notification flooding.
			return
		}
		switch uv.State {
		case string(transfer.StatePending):
			title, body := notify.FormatIncomingSummary(pol.HideFilenames, uv.DeviceName, uv.Name, 1, client.FormatBytes(uv.Size))
			n.Notify(notify.Notification{
				Key:           "upload:pending:" + uv.ID,
				Category:      notify.CatIncomingTransfer,
				Title:         title,
				Body:          body,
				DefaultAction: notify.Action{Kind: notify.ActionOpenWindow},
				Actions: []notify.Action{
					{Kind: notify.ActionApproveUpload, TargetID: uv.ID, Label: "Approve"},
					{Kind: notify.ActionDeclineUpload, TargetID: uv.ID, Label: "Decline"},
				},
			})
		case string(transfer.StateCompleted):
			title, body := notify.FormatCompletedSummary(pol.HideFilenames, "upload", uv.Name, 1)
			n.Notify(notify.Notification{
				Key:           "upload:done:" + uv.ID,
				Category:      notify.CatTransferCompleted,
				Title:         title,
				Body:          body,
				DefaultAction: notify.Action{Kind: notify.ActionRevealTransfer, TargetID: uv.ID},
				Actions: []notify.Action{
					{Kind: notify.ActionRevealTransfer, TargetID: uv.ID, Label: "Open Folder"},
				},
			})
		case string(transfer.StateFailed):
			body := "Incoming file transfer failed"
			if !pol.HideFilenames && uv.Name != "" {
				body = fmt.Sprintf("%s failed", notify.SanitizeText(uv.Name, 64))
			}
			n.Notify(notify.Notification{
				Key:           "upload:fail:" + uv.ID,
				Category:      notify.CatTransferFailed,
				Title:         "Transfer failed",
				Body:          body,
				DefaultAction: notify.Action{Kind: notify.ActionOpenWindow},
			})
		}

	case events.TypeDownloadUpdated:
		dv, ok := decodeEventPayload[DownloadView](ev.RawPayload)
		if !ok {
			return
		}
		if dv.State == string(transfer.DownloadSent) {
			title, body := notify.FormatCompletedSummary(pol.HideFilenames, "download", dv.Name, 1)
			n.Notify(notify.Notification{
				Key:           "download:done:" + dv.ID,
				Category:      notify.CatTransferCompleted,
				Title:         title,
				Body:          body,
				DefaultAction: notify.Action{Kind: notify.ActionOpenWindow},
			})
		} else if dv.State == string(transfer.DownloadFailed) {
			body := "Phone download did not complete"
			if !pol.HideFilenames && dv.Name != "" {
				body = fmt.Sprintf("%s did not complete", notify.SanitizeText(dv.Name, 64))
			}
			n.Notify(notify.Notification{
				Key:           "download:fail:" + dv.ID,
				Category:      notify.CatTransferFailed,
				Title:         "Download failed",
				Body:          body,
				DefaultAction: notify.Action{Kind: notify.ActionOpenWindow},
			})
		}

	case events.TypePairingPrompt:
		ps, ok := decodeEventPayload[devices.PairingStatusView](ev.RawPayload)
		if !ok || !ps.Active || !ps.RequiresApproval {
			return
		}
		body := "Verify the security code in Flitnix before approving"
		if !pol.HideFilenames && ps.DeviceName != "" {
			body = fmt.Sprintf("%s wants to pair — open Flitnix to verify code %s", notify.SanitizeText(ps.DeviceName, 40), notify.SanitizeText(ps.SAS, 16))
		}
		n.Notify(notify.Notification{
			Key:           "pairing:" + ps.RequestID,
			Category:      notify.CatPairingRequest,
			Title:         "Device pairing request",
			Body:          body,
			DefaultAction: notify.Action{Kind: notify.ActionReviewPairing, TargetID: ps.RequestID},
			Actions: []notify.Action{
				{Kind: notify.ActionReviewPairing, TargetID: ps.RequestID, Label: "Review Pairing"},
			},
		})

	case events.TypeTextMessage:
		msg, ok := decodeEventPayload[TextMessageView](ev.RawPayload)
		if !ok || msg.Sender != "phone" {
			return
		}
		if !a.windowHidden.Load() {
			return
		}
		body := "New Quick Text note from connected device"
		if !pol.HideFilenames && msg.Content != "" {
			body = msg.Content
		}
		n.Notify(notify.Notification{
			Key:           "text:" + msg.ID,
			Category:      notify.CatQuickText,
			Title:         "Quick Text received",
			Body:          body,
			DefaultAction: notify.Action{Kind: notify.ActionOpenWindow},
			Actions: []notify.Action{
				{Kind: notify.ActionOpenWindow, Label: "Open"},
			},
		})

	case events.TypeGuestRoomUpdated:
		m, ok := decodeEventPayload[map[string]any](ev.RawPayload)
		if !ok || m["action"] != "guest_joined" || m["state"] != string(guest.GuestPending) {
			return
		}
		gid, _ := m["guestId"].(string)
		nick, _ := m["nickname"].(string)
		body := "A guest asked to join your Drop Box"
		if !pol.HideFilenames && nick != "" {
			body = fmt.Sprintf("%s wants to join your Guest Drop Box", notify.SanitizeText(nick, 40))
		}
		n.Notify(notify.Notification{
			Key:           "guest:join:" + gid,
			Category:      notify.CatGuestRequest,
			Title:         "Guest join request",
			Body:          body,
			DefaultAction: notify.Action{Kind: notify.ActionOpenWindow},
			Actions: []notify.Action{
				{Kind: notify.ActionApproveGuest, TargetID: gid, Label: "Approve"},
				{Kind: notify.ActionDeclineGuest, TargetID: gid, Label: "Decline"},
			},
		})

	case events.TypeGuestUploadUpdated:
		m, ok := decodeEventPayload[map[string]any](ev.RawPayload)
		if !ok {
			return
		}
		state, _ := m["state"].(string)
		uid, _ := m["id"].(string)
		name, _ := m["name"].(string)
		if state == string(guest.UploadPendingApproval) && uid != "" {
			body := "1 guest upload waiting for approval"
			if !pol.HideFilenames && name != "" {
				body = fmt.Sprintf("%s waiting in Guest Drop Box", notify.SanitizeText(name, 64))
			}
			n.Notify(notify.Notification{
				Key:           "guest:up:" + uid,
				Category:      notify.CatGuestRequest,
				Title:         "Guest upload request",
				Body:          body,
				DefaultAction: notify.Action{Kind: notify.ActionOpenWindow},
				Actions: []notify.Action{
					{Kind: notify.ActionApproveGuestUpload, TargetID: uid, Label: "Approve"},
					{Kind: notify.ActionDeclineGuestUpload, TargetID: uid, Label: "Decline"},
				},
			})
		}
		if state == string(guest.UploadCompleted) && uid != "" {
			title, body := notify.FormatCompletedSummary(pol.HideFilenames, "upload", name, 1)
			n.Notify(notify.Notification{
				Key:           "guest:done:" + uid,
				Category:      notify.CatTransferCompleted,
				Title:         title,
				Body:          body,
				DefaultAction: notify.Action{Kind: notify.ActionOpenWindow},
			})
		}
	}
}

func (a *App) handleNotificationAction(inv notify.ActionInvocation) {
	switch inv.Kind {
	case notify.ActionOpenWindow:
		a.RestoreWindow()
	case notify.ActionReviewPairing:
		// Never approve pairing from a notification without explicit SAS verification.
		a.RestoreWindow()
		a.emitFrontendEvent("flitnix:navigate", map[string]string{"tab": "devices"})
	case notify.ActionRevealTransfer:
		if err := a.revealTransferByTargetID(inv.TargetID); err != nil {
			a.RestoreWindow()
		}
	case notify.ActionApproveBatch:
		if a.GetVisibilityState().Mode == devices.VisibilityHidden {
			a.RestoreWindow()
			return
		}
		if _, err := a.ApproveBatch(inv.TargetID); err != nil {
			a.RestoreWindow()
		}
	case notify.ActionDeclineBatch:
		_, _ = a.RejectBatch(inv.TargetID)
	case notify.ActionApproveUpload:
		if a.GetVisibilityState().Mode == devices.VisibilityHidden {
			a.RestoreWindow()
			return
		}
		if _, err := a.ApproveUpload(inv.TargetID); err != nil {
			a.RestoreWindow()
		}
	case notify.ActionDeclineUpload:
		_, _ = a.RejectUpload(inv.TargetID)
	case notify.ActionApproveGuest:
		if err := a.ApproveGuest(inv.TargetID); err != nil {
			a.RestoreWindow()
		}
	case notify.ActionDeclineGuest:
		_ = a.RejectGuest(inv.TargetID)
	case notify.ActionApproveGuestUpload:
		if err := a.ApproveGuestUpload(inv.TargetID); err != nil {
			a.RestoreWindow()
		}
	case notify.ActionDeclineGuestUpload:
		_ = a.RejectGuestUpload(inv.TargetID)
	}
}

func (a *App) emitFrontendEvent(name string, data any) {
	a.startupMu.Lock()
	ctx := a.ctx
	a.startupMu.Unlock()
	if ctx != nil && ctx.Value("frontend") != nil {
		runtime.EventsEmit(ctx, name, data)
	}
}

// logTransferDiagnostics is the server's Diagnose sink: the low-volume
// transfer-lifecycle lines (item claim, quarter marks, stream ending with
// its classified reason) go to stderr. The server guarantees opaque short
// identifiers; the format here only adds the stderr prefix.
func (a *App) logTransferDiagnostics(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "flitnix: "+format+"\n", args...)
}

// shutdown tears everything down in a safe order: cancel each session's
// in-flight or approved-but-unstreamed uploads, revoke every session,
// forget shared files and stop the HTTP server. Any upload streamed at that
// moment ends canceled (never half-published), matching the core's
// shutdown contract.
func (a *App) shutdown(ctx context.Context) {
	a.shutdownOnce.Do(func() {
		fmt.Fprintf(os.Stderr, "flitnix: the desktop is shutting down; ending every session: shutdown\n")
		a.startupMu.Lock()
		if a.bgCancel != nil {
			a.bgCancel()
		}
		a.startupMu.Unlock()
		a.bgWg.Wait()
		if a.shareCoalescer != nil {
			a.shareCoalescer.Close()
		}

		if a.netMonitor != nil {
			a.netMonitor.Stop()
		}
		if a.discovery != nil {
			a.discovery.Stop()
		}
		if a.remoteMgr != nil {
			a.remoteMgr.Stop()
		}
		if a.syncMgr != nil {
			a.syncMgr.Stop()
		}
		a.cleanupAllMediaTemp()

		for _, s := range a.sessions.ActiveSessions() {
			a.transfers.CancelSession(s.Key())
			_ = a.coordinator.CloseSession(s.Key())
			a.discardEmptyRoots(s.Key())
			a.downloads.CancelSession(s.Key())
		}
		a.sessions.Shutdown()
		a.registry.Clear()
		a.guestMgr.Close()
		if a.events != nil {
			a.events.Close()
		}
		if a.clipboardMgr != nil {
			a.clipboardMgr.Close()
		}
		if a.notify != nil {
			a.notify.Close()
		}
		if a.auditStore != nil {
			a.auditStore.Close()
		}
		if a.historyStore != nil {
			_ = a.historyStore.Close()
		}
		if a.inhibitor != nil {
			_ = a.inhibitor.Close()
		}
		if a.tray != nil {
			a.tray.Stop()
		}
		a.stopServer()
	})
}

// ---- HTTP server lifecycle (lazy start, address-aware reuse) ----

// ensureServer makes the phone-facing server reachable on listen (an
// explicit ip:port address; never 0.0.0.0). A running server bound to
// exactly the requested address is reused, so an unchanged network never
// interrupts live transfers. Any other request — including a different
// address, which means the user's network changed since the server was
// bound — ends every active session first (their URLs pointed at the old
// network's address and can no longer be reached), stops the old server
// and binds the new one. A busy port fails the call with an actionable
// error; no random port is ever substituted.
func (a *App) ensureServer(listen string) error {
	a.srvMu.Lock()
	defer a.srvMu.Unlock()

	if a.srv != nil {
		if a.srvListen == listen || (a.srv.Addr() != nil && sameListenAddr(a.srv.Addr().String(), listen)) {
			return nil
		}
		fmt.Fprintf(os.Stderr, "flitnix: the listen address changed; the existing sessions cannot stay reachable: pairing_replacement\n")
		a.endAllSessions()
		a.stopServerLocked()
	}
	return a.startServerLocked(listen)
}

// sameListenAddr reports whether two host:port listen addresses are equivalent,
// tolerating IPv6 bracketing and non-canonical IP spellings so that
// a.srv.Addr().String() can be compared to a computed listen address without
// false mismatches (which would trigger spurious endAllSessions/pairing
// replacement). Platform-independent.
func sameListenAddr(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == b {
		return true
	}
	ha, pa, aErr := net.SplitHostPort(a)
	hb, pb, bErr := net.SplitHostPort(b)
	if aErr != nil || bErr != nil {
		return false
	}
	if pa != pb {
		return false
	}
	ha = strings.Trim(ha, "[]")
	hb = strings.Trim(hb, "[]")
	if ha == hb {
		return true
	}
	ipa, errA := netip.ParseAddr(ha)
	ipb, errB := netip.ParseAddr(hb)
	if errA == nil && errB == nil && ipa == ipb {
		return true
	}
	return false
}

func (a *App) isLocalHTTPSEnabled() bool {
	return a.settingsStore != nil && a.settingsStore.Get().LocalHTTPSEnabled
}

// startServerLocked constructs and serves a new server on listen and
// waits (bounded) for the listener to bind, so StartSession never hands
// out a token before the server is reachable. Callers must hold srvMu.
func (a *App) startServerLocked(listen string) error {
	srv := server.New(server.Config{
		ListenAddr:        listen,
		RecoveryDir:       a.recoveryDir,
		LocalHTTPSEnabled: a.isLocalHTTPSEnabled(),
		Services: &server.Services{
			Sessions:       a.sessions,
			ShortCodes:     a.shortCodes,
			Transfers:      a.transfers,
			Coordinator:    a.coordinator,
			Registry:       a.registry,
			Downloads:      a.downloads,
			GuestManager:   a.guestMgr,
			TextMessages:   a.textStore,
			Clipboard:      a.clipboardMgr,
			Audit:          a.auditStore,
			Devices:        a.devicesStore,
			HostIdentity:   a.hostIdentity,
			LocalHTTPS:     a.localHTTPS,
			Pairing:        a.pairing,
			Visibility:     a.visibility,
			Inhibitor:      a.inhibitor,
			Events:         a.events,
			Thumbs:         a.thumbCache,
			Bandwidth:      a.bandwidth,
			Sync:           a.syncMgr,
			PingLimiter:    a.pingLimiter,
			IsPingMuted:    a.IsPingAlertsMuted,
			OnPhoneContact: a.recordPhoneContact,
			Diagnose:       a.logTransferDiagnostics,
			SessionHints:   a.sessionHints,
		},
	})
	serveCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(serveCtx) }()

	select {
	case err := <-done:
		cancel()
		return fmt.Errorf("flitnix: the local server could not start on %s: %w", listen, err)
	case <-srv.Ready():
		a.srv, a.serveCancel, a.serveDone = srv, cancel, done
		a.srvListen = listen
		return nil
	case <-time.After(3 * time.Second):
		cancel()
		<-done // bounded by the server's own drain window
		return errors.New("flitnix: the local server did not bind its address in time")
	}
}

// stopServer cancels Serve and waits (bounded) for it to return. Safe to
// call repeatedly and before any session ever existed.
func (a *App) stopServer() {
	a.srvMu.Lock()
	defer a.srvMu.Unlock()
	a.stopServerLocked()
}

// stopServerLocked is stopServer's body. Callers must hold srvMu.
func (a *App) stopServerLocked() {
	if a.serveCancel == nil {
		return
	}
	a.serveCancel()
	select {
	case <-a.serveDone:
	case <-time.After(5 * time.Second):
		// Bounded only by the server's drain window; a longer wait would
		// mean an already-stranded Serve, which nothing here can fix.
	}
	a.srv, a.serveCancel, a.serveDone = nil, nil, nil
	a.srvListen = ""
}

// endAllSessions ends every active session, mirroring EndSession for all
// sessions at once: in-flight or approved-but-unstreamed uploads are
// canceled, per-session shared files are unlisted and the tokens die.
// It is used when the network the server was bound to can no longer serve
// the old sessions, so nothing can reach them anyway. Callers must hold
// srvMu (it runs between stopServerLocked and startServerLocked).
func (a *App) endAllSessions() {
	for _, s := range a.sessions.ActiveSessions() {
		key := s.Key()
		a.transfers.CancelSession(key)
		_ = a.coordinator.CloseSession(key)
		a.downloads.CancelSession(key)
		for _, sf := range a.registry.ListSession(key) {
			a.registry.Remove(sf.ID)
		}
		for _, source := range a.registry.ListSourceSession(key) {
			a.registry.RemoveSource(source.ID)
		}
		a.sessions.RevokeSession(s)
	}
	if a.sessions.Len() == 0 {
		a.registry.Clear()
	}
}

// ---- Bound methods: sessions ----

// StartSession creates a new pairing session reachable on the requested
// interface and starts (or reuses) the HTTP server as needed.
//
// The ip argument must be the machine's own IPv4 address on the network
// the phone will connect through (as offered by ListNetworkInterfaces);
// an empty ip auto-selects when exactly one usable interface exists and
// fails with a choose-one error when several do. The selection is
// revalidated against live interface state, so a hotspot disconnect or a
// DHCP address change stops a stale address from starting a session the
// phone could never reach. The returned view carries the raw token for
// the QR flow plus the interface and address the QR encodes; nothing else
// ever sees the token.
func (a *App) StartSession(ip string) (SessionView, error) {
	return a.StartSessionWithConfig(SessionConfigView{IP: ip})
}

func (a *App) StartSessionWithConfig(cfg SessionConfigView) (SessionView, error) {
	if a.ctx == nil {
		return SessionView{}, errors.New("flitnix: the app is still starting")
	}
	view, err := a.resolveInterface(cfg.IP)
	if err != nil {
		return SessionView{}, err
	}
	listen, err := netenv.ListenAddr(view.IP, server.DefaultPort)
	if err != nil {
		return SessionView{}, fmt.Errorf("flitnix: cannot form the session address: %w", err)
	}
	if err := a.ensureServer(listen); err != nil {
		return SessionView{}, err
	}
	var expiresIn time.Duration
	if cfg.DurationMinutes > 0 {
		expiresIn = time.Duration(cfg.DurationMinutes) * time.Minute
	}
	s, err := a.sessions.CreateWithPolicy(session.PolicyOptions{
		PinCode:        cfg.PinCode,
		MaxDownloads:   cfg.MaxDownloads,
		ExpiresIn:      expiresIn,
		OneTimeAutoEnd: cfg.OneTimeAutoEnd,
	})
	if err != nil {
		// No session was created: keep the no-session-without-server
		// invariant unless another session is still active.
		if a.sessions.Len() == 0 {
			if a.tray != nil {
				a.tray.Stop()
			}
			a.stopServer()
		}
		return SessionView{}, err
	}
	if a.shortCodes != nil {
		_, _ = a.shortCodes.GetOrCreate(s.Key())
	}
	out := sessionView(s, s.Token())
	out.InterfaceName = view.Name
	out.Address = view.IP
	if a.events != nil {
		a.events.PublishDesktop(events.TypeSessionCreated, sessionView(s, ""))
	}
	a.refreshClipboardAuthorizedPeers()
	a.syncRemoteRoomForActiveSessions()
	return out, nil
}

// resolveInterface turns the user's (possibly empty) selection into a
// revalidated interface view. The call must happen immediately before the
// server binds: a network change between choosing and starting must fail
// loudly instead of producing an unreachable QR.
func (a *App) resolveInterface(ip string) (netenv.View, error) {
	views, err := netenv.Enumerate(a.source)
	if err != nil {
		return netenv.View{}, fmt.Errorf("flitnix: could not read the network interfaces: %w", err)
	}
	if ip == "" {
		if a.settingsStore != nil {
			pref := a.settingsStore.Get().PreferredInterface
			if pref != "" {
				var match *netenv.View
				for _, v := range views {
					if v.Name == pref {
						if v.Family == "IPv4" || match == nil {
							vCopy := v
							match = &vCopy
						}
					}
				}
				if match != nil {
					return *match, nil
				}
				// If preferred interface is not currently available, fall back
				// safely to PickDefault below without hardcoded addresses or interfaces.
			}
		}
		view, pickErr := netenv.PickDefault(views)
		switch {
		case errors.Is(pickErr, netenv.ErrAmbiguous):
			return netenv.View{}, fmt.Errorf("flitnix: choose which network interface connects to the phone: %w", pickErr)
		case pickErr != nil:
			return netenv.View{}, fmt.Errorf("flitnix: %w", pickErr)
		}
		return view, nil
	}
	view, pickErr := netenv.InterfaceFor(a.source, ip)
	if pickErr != nil {
		// If caller passed an interface name instead of an IP literal, match by name.
		for _, v := range views {
			if v.Name == ip {
				return v, nil
			}
		}
	}
	switch {
	case errors.Is(pickErr, netenv.ErrGone):
		return netenv.View{}, fmt.Errorf("flitnix: the selected network is no longer reachable: %w", pickErr)
	case pickErr != nil:
		return netenv.View{}, fmt.Errorf("flitnix: %w", pickErr)
	}
	return view, nil
}

// ListNetworkInterfaces returns the interface addresses a session may
// bind: real IPv4 on running non-loopback, non-point-to-point interfaces.
// Read-only: nothing touches firewall configuration or system state.
func (a *App) ListNetworkInterfaces() ([]netenv.View, error) {
	views, err := netenv.Enumerate(a.source)
	if err != nil {
		return nil, fmt.Errorf("flitnix: could not read the network interfaces: %w", err)
	}
	return views, nil
}

type appSourceProxy struct {
	app *App
}

func (p appSourceProxy) InterfacesFor() ([]net.Interface, error) {
	if p.app != nil && p.app.source != nil {
		return p.app.source.InterfacesFor()
	}
	return netenv.DefaultSource().InterfacesFor()
}

func (p appSourceProxy) AddressesFor(iface net.Interface) ([]net.Addr, error) {
	if p.app != nil && p.app.source != nil {
		return p.app.source.AddressesFor(iface)
	}
	return netenv.DefaultSource().AddressesFor(iface)
}

func (p appSourceProxy) MetadataFor(iface net.Interface) netenv.Metadata {
	if p.app != nil && p.app.source != nil {
		return p.app.source.MetadataFor(iface)
	}
	return netenv.DefaultSource().MetadataFor(iface)
}

func (a *App) handleNetworkChange(state netenv.NetworkState) {
	a.srvMu.Lock()
	sessionsCount := a.sessions.Len()
	var currentListen string
	if a.srv != nil && a.srv.Addr() != nil {
		currentListen = a.srv.Addr().String()
	}

	if sessionsCount > 0 {
		if state.Status == netenv.StatusNoNetwork || state.IP == "" {
			a.transfers.AbortActiveUploads()
			a.stopServerLocked()
			state.ServerAddress = ""
			state.AdvertisedURL = ""
		} else {
			newListen, err := netenv.ListenAddr(state.IP, server.DefaultPort)
			if err == nil {
				if a.srv == nil {
					if err := a.startServerLocked(newListen); err == nil && a.srv != nil && a.srv.Addr() != nil {
						state.ServerAddress = a.srv.Addr().String()
						state.AdvertisedURL = "http://" + state.ServerAddress
					}
				} else if currentListen != newListen {
					a.transfers.AbortActiveUploads()
					a.stopServerLocked()
					if err := a.startServerLocked(newListen); err == nil && a.srv != nil && a.srv.Addr() != nil {
						state.ServerAddress = a.srv.Addr().String()
						state.AdvertisedURL = "http://" + state.ServerAddress
					}
				}
			}
		}
	} else if a.isGuestRoomActive() {
		if state.Status == netenv.StatusNoNetwork || state.IP == "" {
			a.stopServerLocked()
			state.ServerAddress = ""
			state.AdvertisedURL = ""
		} else {
			newListen, err := netenv.ListenAddr(state.IP, server.DefaultPort)
			if err == nil && (a.srv == nil || currentListen != newListen) {
				a.stopServerLocked()
				if err := a.startServerLocked(newListen); err == nil && a.srv != nil && a.srv.Addr() != nil {
					state.ServerAddress = a.srv.Addr().String()
					state.AdvertisedURL = "http://" + state.ServerAddress
				}
			}
		}
	}
	a.srvMu.Unlock()

	a.startupMu.Lock()
	ctx := a.ctx
	a.startupMu.Unlock()
	if a.discovery != nil {
		a.discovery.NotifyEndpointChanged()
	}
	if ctx != nil && ctx.Value("frontend") != nil {
		runtime.EventsEmit(ctx, "network:changed", state)
	}
}

func (a *App) discoveryLocalEndpoint() discovery.LocalEndpoint {
	hostname, _ := os.Hostname()
	if strings.TrimSpace(hostname) == "" {
		hostname = "Flitnix Desktop"
	}
	port := server.DefaultPort
	if addr := a.ServerAddress(); addr != "" {
		if _, pStr, err := net.SplitHostPort(addr); err == nil {
			if p, pErr := fmt.Sscanf(pStr, "%d", &port); pErr != nil || p != 1 || port <= 0 {
				port = server.DefaultPort
			}
		}
	}
	st := a.GetNetworkState()
	return discovery.LocalEndpoint{
		DeviceName:    devices.SanitizeDeviceName(hostname),
		OS:            stdlibRuntime.GOOS,
		Version:       version.Get().Version,
		Port:          port,
		InterfaceName: st.InterfaceName,
		InterfaceType: st.Type,
		LocalIP:       st.IP,
	}
}

// ListNearbyPeers returns currently visible desktop peers on the local network.
func (a *App) ListNearbyPeers() []discovery.Peer {
	if a.discovery == nil {
		return []discovery.Peer{}
	}
	return a.discovery.Peers()
}

// TriggerNearbyScan initiates an immediate LAN peer scan and returns the current list.
func (a *App) TriggerNearbyScan() []discovery.Peer {
	if a.discovery == nil {
		return []discovery.Peer{}
	}
	a.discovery.TriggerScan()
	return a.discovery.Peers()
}

// GetNetworkState returns the verified operational network state snapshot.
func (a *App) GetNetworkState() netenv.NetworkState {
	if a.netMonitor == nil {
		views, err := netenv.Enumerate(a.source)
		pref := ""
		if a.settingsStore != nil {
			pref = a.settingsStore.Get().PreferredInterface
		}
		return netenv.EvaluateState(views, pref, a.ServerAddress(), err)
	}
	return a.netMonitor.State()
}

// RefreshNetwork triggers an immediate network scan, updates cached state,
// rebinds active session listeners if the host address changed, emits the
// network:changed runtime event, and returns the newly detected state.
func (a *App) RefreshNetwork() (netenv.NetworkState, error) {
	if a.netMonitor == nil {
		views, err := netenv.Enumerate(a.source)
		pref := ""
		if a.settingsStore != nil {
			pref = a.settingsStore.Get().PreferredInterface
		}
		st := netenv.EvaluateState(views, pref, a.ServerAddress(), err)
		return st, err
	}
	st, err := a.netMonitor.Refresh()
	a.handleNetworkChange(st)
	return st, err
}

// ServerAddress returns the running server's listening address as
// "host:port", or an empty string when no server is running. It is the
// base-URL part (host:port only) the desktop shows next to the QR code;
// the session token never appears in any view but the QR itself.
func (a *App) ServerAddress() string {
	a.srvMu.Lock()
	defer a.srvMu.Unlock()
	if a.srv == nil {
		return ""
	}
	return a.srv.Addr().String()
}

// SessionQR renders the pairing QR code for the active session with the
// given key, as a PNG data URL for the desktop <img>. The payload is the
// bound server address plus the session token in its URL fragment; the
// token appears only inside this method and StartSession and is never
// logged. It must be called after the server is visibly ready: no QR is
// ever rendered for a server that cannot accept connections.
func (a *App) SessionQR(key string) (string, error) {
	a.srvMu.Lock()
	srv := a.srv
	a.srvMu.Unlock()
	if srv == nil {
		return "", errors.New("flitnix: no session is running; start one first")
	}
	var token string
	for _, s := range a.sessions.ActiveSessions() {
		if s.Key() == key {
			token = s.Token()
			break
		}
	}
	if token == "" {
		return "", errors.New("flitnix: no active session matches that identifier")
	}
	payload, err := qr.Payload(srv.URL(), token)
	if err != nil {
		return "", fmt.Errorf("flitnix: %w", err)
	}
	png, err := qr.PNG(payload, qr.DefaultSize)
	if err != nil {
		return "", fmt.Errorf("flitnix: rendering the session QR: %w", err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}

// SessionHTTPSQR renders an opt-in Local HTTPS QR code for the active session
// when Local HTTPS is enabled, using the bound IP HTTPS URL (or .local mDNS URL
// when preferMDNS is true).
func (a *App) SessionHTTPSQR(key string, preferMDNS bool) (string, error) {
	a.srvMu.Lock()
	srv := a.srv
	a.srvMu.Unlock()
	if srv == nil {
		return "", errors.New("flitnix: no session is running; start one first")
	}
	if !srv.LocalHTTPSActive() {
		return "", errors.New("flitnix: Local HTTPS is not active; enable it in Settings -> Network")
	}
	baseURL := srv.HTTPSURL()
	if preferMDNS {
		if mURL := srv.MDNSHTTPSURL(); mURL != "" {
			baseURL = mURL
		}
	}
	var token string
	for _, s := range a.sessions.ActiveSessions() {
		if s.Key() == key {
			token = s.Token()
			break
		}
	}
	if token == "" {
		return "", errors.New("flitnix: no active session matches that identifier")
	}
	payload, err := qr.Payload(baseURL, token)
	if err != nil {
		return "", fmt.Errorf("flitnix: %w", err)
	}
	png, err := qr.PNG(payload, qr.DefaultSize)
	if err != nil {
		return "", fmt.Errorf("flitnix: rendering the HTTPS session QR: %w", err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}

// GetLocalHTTPSStatus reports the opt-in Local HTTPS and CA certificate status.
func (a *App) GetLocalHTTPSStatus() LocalHTTPSStatus {
	st := LocalHTTPSStatus{
		Enabled: a.isLocalHTTPSEnabled(),
	}
	if a.hostIdentity != nil {
		st.MDNSHostname = server.LocalMDNSHost(a.hostIdentity.HostID)
	}
	if a.localHTTPS != nil {
		st.HasCA = a.localHTTPS.HasCA()
		st.CACertPath = a.localHTTPS.CACertPath()
		if st.Enabled || st.HasCA {
			if a.hostIdentity != nil {
				_, fp, err := a.localHTTPS.CACertPEM(a.hostIdentity.HostID)
				if err == nil {
					st.CASHA256 = fp
					st.HasCA = true
				}
			} else {
				st.CASHA256 = a.localHTTPS.CASHA256()
			}
		}
	}
	a.srvMu.Lock()
	srv := a.srv
	a.srvMu.Unlock()
	if srv != nil {
		st.Active = srv.LocalHTTPSActive()
		if st.Active {
			st.HTTPSURL = srv.HTTPSURL()
			st.MDNSHTTPSURL = srv.MDNSHTTPSURL()
			st.SANs = srv.LocalHTTPSSANs()
			if base := srv.URL(); base != "" {
				st.CADownload = base + "/local-ca.crt"
			}
		}
	}
	return st
}

// ExportLocalCACert saves the public Local Root CA certificate (never the private key)
// so users can optionally trust Local HTTPS on their mobile devices without certificate warnings.
func (a *App) ExportLocalCACert() (string, error) {
	if a.localHTTPS == nil || a.hostIdentity == nil {
		return "", errors.New("flitnix: local HTTPS manager unavailable")
	}
	pemBytes, _, err := a.localHTTPS.CACertPEM(a.hostIdentity.HostID)
	if err != nil {
		return "", err
	}
	dest := ""
	if a.ctx != nil && a.ctx.Value("frontend") != nil {
		chosen, dlgErr := runtime.SaveFileDialog(a.ctx, runtime.SaveDialogOptions{
			Title:           "Export Flitnix Local Root CA Certificate",
			DefaultFilename: "flitnix-local-ca.crt",
		})
		if dlgErr != nil {
			return "", dlgErr
		}
		if strings.TrimSpace(chosen) == "" {
			return "", nil
		}
		dest = chosen
	} else {
		dest = filepath.Join(a.ReceiveDirectory(), "flitnix-local-ca.crt")
		_ = os.MkdirAll(filepath.Dir(dest), 0o755)
	}
	if err := os.WriteFile(dest, pemBytes, 0o644); err != nil {
		return "", err
	}
	return dest, nil
}

// RemoveLocalCACert deletes the Local Root CA key and certificate and disables Local HTTPS.
func (a *App) RemoveLocalCACert() error {
	if a.localHTTPS != nil {
		if err := a.localHTTPS.RemoveCA(); err != nil {
			return err
		}
	}
	if a.settingsStore != nil {
		cur := a.settingsStore.Get()
		if cur.LocalHTTPSEnabled {
			cur.LocalHTTPSEnabled = false
			if err := a.settingsStore.Save(cur); err != nil {
				return err
			}
		}
	}
	a.restartServerIfRunning()
	return nil
}

func (a *App) restartServerIfRunning() {
	a.srvMu.Lock()
	defer a.srvMu.Unlock()
	if a.srv == nil || a.srvListen == "" {
		return
	}
	listen := a.srvListen
	a.stopServerLocked()
	_ = a.startServerLocked(listen)
}

// ListKnownHosts returns all pinned desktop/CLI peer host identities in known_hosts.json.
func (a *App) ListKnownHosts() ([]client.KnownHostEntry, error) {
	kh, err := client.LoadOrCreateKnownHosts(filepath.Join(a.dataDir, "known_hosts.json"))
	if err != nil {
		return nil, err
	}
	return kh.List(), nil
}

// RemoveKnownHost explicitly removes a pinned peer identity from known_hosts.json
// (authenticated key-rotation recovery; the next connection requires fresh verification).
func (a *App) RemoveKnownHost(hostID string) error {
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return errors.New("flitnix: hostId is required")
	}
	kh, err := client.LoadOrCreateKnownHosts(filepath.Join(a.dataDir, "known_hosts.json"))
	if err != nil {
		return err
	}
	if err := kh.Remove(hostID); err != nil {
		return err
	}
	if a.peerMgr != nil {
		a.peerMgr.linksMu.Lock()
		delete(a.peerMgr.links, strings.ToLower(hostID))
		a.peerMgr.linksMu.Unlock()
	}
	return nil
}

// EndSession revokes the session identified by its non-secret key: its
// uploads are canceled, its held download records are canceled with it, its
// shared files unlisted and the token dies. When the last session ends, all
// remaining shared files are forgotten and the HTTP server stops.
func (a *App) EndSession(key string) error {
	var target *session.Session
	for _, s := range a.sessions.ActiveSessions() {
		if s.Key() == key {
			target = s
			break
		}
	}
	if target == nil {
		return errors.New("flitnix: no active session matches that identifier")
	}
	fmt.Fprintf(os.Stderr, "flitnix: session %s ending at the user's request: explicit_stop\n", shortKey(key))
	a.transfers.CancelSession(key)
	_ = a.coordinator.CloseSession(key)
	a.discardEmptyRoots(key)
	a.downloads.CancelSession(key)
	for _, sf := range a.registry.ListSession(key) {
		a.registry.Remove(sf.ID)
	}
	for _, source := range a.registry.ListSourceSession(key) {
		a.registry.RemoveSource(source.ID)
	}
	a.sessions.RevokeSession(target)
	if a.shortCodes != nil {
		for _, childKey := range a.shortCodes.RevokeForSession(key) {
			for _, cs := range a.sessions.ActiveSessions() {
				if cs.Key() == childKey {
					a.transfers.CancelSession(childKey)
					_ = a.coordinator.CloseSession(childKey)
					a.discardEmptyRoots(childKey)
					a.downloads.CancelSession(childKey)
					a.sessions.RevokeSession(cs)
				}
			}
		}
	}
	if a.sessions.Len() == 0 {
		a.registry.Clear()
		if !a.isGuestRoomActive() {
			if a.tray != nil {
				a.tray.Stop()
			}
			a.stopServer()
		}
	}
	a.refreshClipboardAuthorizedPeers()
	if a.sessions.Len() == 0 && a.remoteMgr != nil {
		a.remoteMgr.Stop()
	}
	return nil
}

// GetSessionShortCode returns the current single-use 6-digit connection code for sessionKey.
func (a *App) GetSessionShortCode(sessionKey string) session.ShortCodeView {
	if a.shortCodes == nil || sessionKey == "" {
		return session.ShortCodeView{SessionKey: sessionKey}
	}
	cur := a.shortCodes.Current(sessionKey)
	if cur.Code == "" && !cur.Used && !cur.Expired {
		created, err := a.shortCodes.GetOrCreate(sessionKey)
		if err == nil {
			return created
		}
	}
	return cur
}

// RegenerateSessionShortCode invalidates any prior short code for sessionKey and issues a fresh 6-digit code.
func (a *App) RegenerateSessionShortCode(sessionKey string) (session.ShortCodeView, error) {
	if a.shortCodes == nil {
		return session.ShortCodeView{}, errors.New("flitnix: connection codes unavailable")
	}
	return a.shortCodes.Regenerate(sessionKey)
}

// ListSessions returns the active sessions. The raw token is never part of
// a listing.
func (a *App) ListSessions() []SessionView {
	actives := a.sessions.ActiveSessions()
	views := make([]SessionView, 0, len(actives))
	for _, s := range actives {
		views = append(views, sessionView(s, ""))
	}
	return views
}

// ---- Bound methods: incoming uploads ----

// ListPendingUploads returns the uploads awaiting the desktop's decision.
func (a *App) ListPendingUploads() []UploadView {
	list := a.transfers.ListPending()
	out := make([]UploadView, 0, len(list))
	for _, u := range list {
		out = append(out, a.uploadViewWithStorage(u))
	}
	return out
}

// RecentUploads returns every live and recently finished standalone upload,
// oldest first. The UI polls this to follow transfer progress. Batch items
// are intentionally absent: the batch coordinator is their only authority and
// they are shown through ListBatches, so no record is displayed twice with
// possibly diverging state.
func (a *App) RecentUploads() []UploadView {
	all := a.transfers.List()
	own := all[:0:0]
	for _, u := range all {
		if !u.BatchLinked {
			own = append(own, u)
		}
	}
	out := make([]UploadView, 0, len(own))
	for _, u := range own {
		out = append(out, a.uploadViewWithStorage(u))
	}
	return out
}

func (a *App) RecentDownloads() []DownloadView {
	return downloadViews(a.downloads.List())
}

// SleepInhibition returns the observable state of system idle sleep inhibition.
func (a *App) SleepInhibition() power.Status {
	if a.inhibitor == nil {
		return power.Status{Supported: false}
	}
	return a.inhibitor.Status()
}

// ApproveUpload accepts the pending upload with the given ID. The phone
// may then stream exactly its approved content.
func (a *App) ApproveUpload(id string) (UploadView, error) {
	if err := a.requireStandalone(id); err != nil {
		return UploadView{}, err
	}
	up, err := a.transfers.Decide(id, true)
	if err != nil {
		return UploadView{}, err
	}
	view := a.uploadViewWithStorage(up)
	if a.events != nil {
		a.events.PublishPersonal(up.Session, events.TypeUploadUpdated, view)
	}
	return view, nil
}

// RejectUpload refuses the pending upload with the given ID.
func (a *App) RejectUpload(id string) (UploadView, error) {
	if err := a.requireStandalone(id); err != nil {
		return UploadView{}, err
	}
	up, err := a.transfers.Decide(id, false)
	if err != nil {
		return UploadView{}, err
	}
	view := uploadView(up)
	if a.events != nil {
		a.events.PublishPersonal(up.Session, events.TypeUploadUpdated, view)
	}
	return view, nil
}

// CancelUpload aborts a pending, approved or streaming upload. A streaming
// receive file is closed immediately and the record ends canceled.
func (a *App) CancelUpload(id string) error {
	if err := a.requireStandalone(id); err != nil {
		return err
	}
	err := a.transfers.Cancel(id)
	if err == nil && a.events != nil {
		if up, ok := a.transfers.Get(id); ok {
			a.events.PublishPersonal(up.Session, events.TypeUploadUpdated, uploadView(up))
		}
	}
	return err
}

// errBatchLinked refuses an individual decision on a batch item.
var errBatchLinked = errors.New("flitnix: this file belongs to a batch; decide on the batch instead")

// requireStandalone refuses the legacy single-upload surface for a record the
// batch coordinator owns, so one record never has two approval authorities.
func (a *App) requireStandalone(id string) error {
	if u, ok := a.transfers.Get(id); ok && u.BatchLinked {
		return errBatchLinked
	}
	return nil
}

// ListPendingBatches returns only batches still awaiting the desktop's
// decision. A batch leaves this list the moment it is approved, rejected,
// canceled or ended with its session.
func (a *App) ListPendingBatches() []BatchView {
	views := a.listBatches(func(v transfer.BatchView) bool {
		return v.ApprovalState == transfer.ApprovalPending && v.State == transfer.BatchStatePending
	})
	for i := range views {
		views[i] = a.enrichPendingBatchStorage(views[i])
	}
	return views
}

func (a *App) ListBatches() []BatchView {
	return a.listBatches(func(transfer.BatchView) bool { return true })
}

func (a *App) GetBatch(id string) (BatchView, error) {
	key, err := a.findBatchSession(id)
	if err != nil {
		return BatchView{}, err
	}
	v, err := a.coordinator.GetBatch(key, id)
	return batchView(v), err
}

// batchContentIDs returns the upload-service record of every item.
func (a *App) batchContentIDs(key string, v transfer.BatchView) ([]string, error) {
	ids := make([]string, 0, len(v.Items))
	for _, item := range v.Items {
		id, err := a.coordinator.ItemContentID(key, v.ID, item.ID)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// batchApprovableContentIDs returns the upload records that still await the
// desktop decision. Items the phone already withdrew are skipped: a canceled
// record must not make the whole batch decision fail and strand the items that
// are still eligible.
func (a *App) batchApprovableContentIDs(key string, v transfer.BatchView) ([]string, error) {
	ids := make([]string, 0, len(v.Items))
	for _, item := range v.Items {
		if item.State != transfer.ItemStatePending {
			continue
		}
		id, err := a.coordinator.ItemContentID(key, v.ID, item.ID)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// cancelContent cancels the upload records of a batch whose fate was decided
// elsewhere. Canceling a record that already finished is a no-op.
func (a *App) cancelContent(ids []string) {
	for _, id := range ids {
		_ = a.transfers.Cancel(id)
	}
}

// discardEmptyRoot removes the receive directory a folder batch reserved for
// itself when that batch will never publish into it. AllocateFolderRoot
// creates the root with mkdir before the item records exist (that is what
// makes the reservation atomic and collision-safe), so a batch that is
// rejected, canceled or ended with its session used to leave an empty
// directory named after the sender's folder in the user's receive directory
// forever — the same abandoned-root leak that batch-creation failure already
// cleans up, one state later.
//
// os.Remove refuses a non-empty directory, so a root that received even one
// published file is left untouched; roots are reserved uniquely per batch, so
// this can never remove a directory another batch owns. A root that is
// already gone is not an error.
func (a *App) discardEmptyRoot(v transfer.BatchView) {
	if v.Kind != transfer.BatchKindFolder || v.RootName == "" {
		return
	}
	if v.State == transfer.BatchStateTransferring {
		return
	}
	_ = a.store.DiscardFolderRoot(v.RootName)
}

// discardEmptyRoots applies discardEmptyRoot to every folder batch a session
// ever owned. It is the session-ending counterpart of discardEmptyRoot and
// must run after CloseSession, because a closed session's records are only
// reachable through the read-only history projection.
func (a *App) discardEmptyRoots(key string) {
	batches, ok := a.coordinator.SessionHistory(key)
	if !ok {
		return
	}
	for _, v := range batches {
		a.discardEmptyRoot(v)
	}
}

// ApproveBatchWithPolicy approves a pending batch using an explicit conflict
// policy override ("keep_both", "skip_identical", or "overwrite").
func (a *App) ApproveBatchWithPolicy(id, policy string) (BatchView, error) {
	normPolicy := transfer.NormalizeConflictPolicy(policy)
	if normPolicy == transfer.ConflictAsk {
		normPolicy = transfer.ConflictKeepBoth
	}
	a.batchMu.Lock()
	defer a.batchMu.Unlock()
	key, err := a.findBatchSession(id)
	if err != nil {
		return BatchView{}, err
	}
	v, err := a.coordinator.GetBatch(key, id)
	if err != nil {
		return BatchView{}, err
	}
	switch {
	case v.ApprovalState == transfer.ApprovalApproved &&
		v.State != transfer.BatchStateCanceled && v.State != transfer.BatchStateRejected:
		return batchView(v), nil
	case v.ApprovalState != transfer.ApprovalPending || v.State != transfer.BatchStatePending:
		return BatchView{}, fmt.Errorf("%w: the batch is %s and can no longer be approved",
			transfer.ErrInvalidTransition, v.State)
	}
	if updated, perr := a.coordinator.SetBatchConflictPolicy(key, id, normPolicy); perr == nil {
		v = updated
	}

	var skipCoordIDs []string
	var skipContentIDs []string
	for _, item := range v.Items {
		if item.State != transfer.ItemStatePending {
			continue
		}
		cid, cerr := a.coordinator.ItemContentID(key, id, item.ID)
		if cerr != nil {
			continue
		}
		_ = a.transfers.SetUploadConflictPolicy(cid, normPolicy)
		if normPolicy == transfer.ConflictSkipIdentical && item.DuplicateMatch {
			skipCoordIDs = append(skipCoordIDs, item.ID)
			skipContentIDs = append(skipContentIDs, cid)
		}
	}
	if len(skipCoordIDs) > 0 {
		_ = a.transfers.SkipBatchItems(skipContentIDs, nil)
		if skipped, serr := a.coordinator.SkipDuplicateItems(key, id, skipCoordIDs); serr == nil {
			v = skipped
		}
		if v.State == transfer.BatchStateCompleted {
			bv := batchView(v)
			if a.events != nil {
				a.events.PublishPersonal(key, events.TypeBatchUpdated, bv)
			}
			return bv, nil
		}
	}

	ids, err := a.batchApprovableContentIDs(key, v)
	if err != nil {
		return BatchView{}, err
	}
	if len(ids) == 0 {
		return BatchView{}, fmt.Errorf("%w: the batch has no items left to approve",
			transfer.ErrInvalidTransition)
	}
	if err := a.transfers.DecideBatchItems(ids, true); err != nil {
		if errors.Is(err, transfer.ErrInsufficientStorage) {
			return BatchView{}, err
		}
		a.cancelContent(ids)
		_, _ = a.coordinator.CancelBatch(key, id)
		return BatchView{}, err
	}
	if _, err := a.coordinator.ApproveBatch(key, id); err != nil {
		a.cancelContent(ids)
		return BatchView{}, err
	}
	v, err = a.coordinator.GetBatch(key, id)
	bv := batchView(v)
	if err == nil && a.events != nil {
		a.events.PublishPersonal(key, events.TypeBatchUpdated, bv)
	}
	return bv, err
}

// ApproveBatch approves a pending batch exactly once. The batch is the only
// approval authority for its items: their upload records are decided together,
// atomically, and only then does the coordinator release the batch to the
// phone's queue. Repeating the call for a batch that is already approved is a
// no-op that returns the current state; approving a rejected or canceled
// batch is refused.
func (a *App) ApproveBatch(id string) (BatchView, error) {
	a.batchMu.Lock()
	defer a.batchMu.Unlock()
	key, err := a.findBatchSession(id)
	if err != nil {
		return BatchView{}, err
	}
	v, err := a.coordinator.GetBatch(key, id)
	if err != nil {
		return BatchView{}, err
	}
	switch {
	case v.ApprovalState == transfer.ApprovalApproved &&
		v.State != transfer.BatchStateCanceled && v.State != transfer.BatchStateRejected:
		return batchView(v), nil
	case v.ApprovalState != transfer.ApprovalPending || v.State != transfer.BatchStatePending:
		return BatchView{}, fmt.Errorf("%w: the batch is %s and can no longer be approved",
			transfer.ErrInvalidTransition, v.State)
	}
	ids, err := a.batchApprovableContentIDs(key, v)
	if err != nil {
		return BatchView{}, err
	}
	if len(ids) == 0 {
		// Every item was withdrawn before the decision; the coordinator has
		// already finished the batch, so there is nothing to approve.
		return BatchView{}, fmt.Errorf("%w: the batch has no items left to approve",
			transfer.ErrInvalidTransition)
	}
	if err := a.transfers.DecideBatchItems(ids, true); err != nil {
		if errors.Is(err, transfer.ErrInsufficientStorage) {
			return BatchView{}, err
		}
		// Some record was not pending (for example, it was canceled with its
		// session). Nothing was approved, and a batch that cannot be released
		// whole must not stay pending, so close it out in both subsystems.
		a.cancelContent(ids)
		_, _ = a.coordinator.CancelBatch(key, id)
		return BatchView{}, err
	}
	if _, err := a.coordinator.ApproveBatch(key, id); err != nil {
		// The coordinator refused (its state moved on, e.g. the session
		// closed); withdraw the upload-service approvals to match.
		a.cancelContent(ids)
		return BatchView{}, err
	}
	v, err = a.coordinator.GetBatch(key, id)
	bv := batchView(v)
	if err == nil && a.events != nil {
		a.events.PublishPersonal(key, events.TypeBatchUpdated, bv)
	}
	return bv, err
}

// RejectBatch declines a batch. Rejecting an already rejected batch returns
// its state; a completed or canceled batch cannot be rejected.
func (a *App) RejectBatch(id string) (BatchView, error) {
	a.batchMu.Lock()
	defer a.batchMu.Unlock()
	key, err := a.findBatchSession(id)
	if err != nil {
		return BatchView{}, err
	}
	before, err := a.coordinator.GetBatch(key, id)
	if err != nil {
		return BatchView{}, err
	}
	if before.State == transfer.BatchStateRejected {
		return batchView(before), nil
	}
	ids, idErr := a.batchContentIDs(key, before)
	v, err := a.coordinator.RejectBatch(key, id)
	if err != nil {
		return BatchView{}, err
	}
	if idErr == nil {
		// Pending records take the rejected state; anything already decided
		// or streaming is canceled below.
		_ = a.transfers.DecideBatchItems(ids, false)
		a.cancelContent(ids)
	}
	// The root was reserved before the desktop decided; a rejected batch
	// never publishes into it, so it must not stay on disk.
	a.discardEmptyRoot(v)
	bv := batchView(v)
	if a.events != nil {
		a.events.PublishPersonal(key, events.TypeBatchUpdated, bv)
	}
	return bv, nil
}

// CancelBatch cancels every unfinished item of a batch in both subsystems.
func (a *App) CancelBatch(id string) error {
	a.batchMu.Lock()
	defer a.batchMu.Unlock()
	key, err := a.findBatchSession(id)
	if err != nil {
		return err
	}
	if before, bErr := a.coordinator.GetBatch(key, id); bErr == nil {
		for _, item := range before.Items {
			if item.State == transfer.ItemStateCompleted || item.State == transfer.ItemStateCanceled ||
				item.State == transfer.ItemStateRejected || item.State == transfer.ItemStateFailed {
				continue
			}
			if contentID, idErr := a.coordinator.ItemContentID(key, id, item.ID); idErr == nil && contentID != "" {
				_, _ = a.transfers.ReserveCancel(contentID)
			}
		}
	}
	v, err := a.coordinator.CancelBatch(key, id)
	if err != nil {
		return err
	}
	for _, item := range v.Items {
		if item.State != transfer.ItemStateCanceled {
			continue
		}
		if contentID, idErr := a.coordinator.ItemContentID(key, v.ID, item.ID); idErr == nil && contentID != "" {
			_ = a.transfers.Cancel(contentID)
		}
	}
	// Streams are aborted above, so a folder root that received nothing is
	// now empty and can be removed; one that published a file is non-empty
	// and os.Remove refuses it.
	a.discardEmptyRoot(v)
	if a.events != nil {
		a.events.PublishPersonal(key, events.TypeBatchUpdated, batchView(v))
	}
	return nil
}

// PauseBatch suspends an active or interrupted incoming batch while preserving
// its durably committed partial bytes and staging sidecars for resumption.
func (a *App) PauseBatch(id string) (BatchView, error) {
	a.batchMu.Lock()
	defer a.batchMu.Unlock()
	key, err := a.findBatchSession(id)
	if err != nil {
		return BatchView{}, err
	}
	v, contentIDs, err := a.coordinator.PauseBatch(key, id)
	if err != nil {
		return BatchView{}, err
	}
	for _, cid := range contentIDs {
		_ = a.transfers.Pause(cid)
	}
	bv := batchView(v)
	if a.events != nil {
		a.events.PublishPersonal(key, events.TypeBatchUpdated, bv)
	}
	return bv, nil
}

// ResumeBatch re-enables a paused or interrupted batch so clients can continue
// streaming from their authoritative HEAD offsets.
func (a *App) ResumeBatch(id string) (BatchView, error) {
	a.batchMu.Lock()
	defer a.batchMu.Unlock()
	key, err := a.findBatchSession(id)
	if err != nil {
		return BatchView{}, err
	}
	v, contentIDs, err := a.coordinator.ResumeBatch(key, id)
	if err != nil {
		return BatchView{}, err
	}
	for _, cid := range contentIDs {
		_ = a.transfers.Resume(cid)
	}
	bv := batchView(v)
	if a.events != nil {
		a.events.PublishPersonal(key, events.TypeBatchUpdated, bv)
	}
	return bv, nil
}

// PauseQueue pauses new item claims across all active personal sessions without
// canceling in-flight transfers.
func (a *App) PauseQueue() error {
	keys := a.coordinator.SessionKeys()
	for _, k := range keys {
		_ = a.coordinator.PauseSession(k)
	}
	return nil
}

// ResumeQueue resumes queue claiming across all active personal sessions.
func (a *App) ResumeQueue() error {
	keys := a.coordinator.SessionKeys()
	for _, k := range keys {
		_ = a.coordinator.ResumeSession(k)
	}
	return nil
}

// IsQueuePaused reports whether any active personal session queue is paused.
func (a *App) IsQueuePaused() bool {
	for _, k := range a.coordinator.SessionKeys() {
		if snap, err := a.coordinator.QueueStatus(k); err == nil && snap.Paused {
			return true
		}
	}
	return false
}

// PauseBatchItem pauses a single item in a batch without stalling siblings.
func (a *App) PauseBatchItem(batchID, itemID string) (BatchView, error) {
	a.batchMu.Lock()
	defer a.batchMu.Unlock()
	key, err := a.findBatchSession(batchID)
	if err != nil {
		return BatchView{}, err
	}
	v, cid, err := a.coordinator.PauseItem(key, batchID, itemID)
	if err != nil {
		return BatchView{}, err
	}
	if cid != "" {
		_ = a.transfers.Pause(cid)
	}
	bv := batchView(v)
	if a.events != nil {
		a.events.PublishPersonal(key, events.TypeBatchUpdated, bv)
	}
	return bv, nil
}

// ResumeBatchItem resumes a single paused item in a batch.
func (a *App) ResumeBatchItem(batchID, itemID string) (BatchView, error) {
	a.batchMu.Lock()
	defer a.batchMu.Unlock()
	key, err := a.findBatchSession(batchID)
	if err != nil {
		return BatchView{}, err
	}
	v, cid, err := a.coordinator.ResumeItem(key, batchID, itemID)
	if err != nil {
		return BatchView{}, err
	}
	if cid != "" {
		_ = a.transfers.Resume(cid)
	}
	bv := batchView(v)
	if a.events != nil {
		a.events.PublishPersonal(key, events.TypeBatchUpdated, bv)
	}
	return bv, nil
}

// PrioritizeBatchItemNext moves an item to the front of queued work.
func (a *App) PrioritizeBatchItemNext(batchID, itemID string) (BatchView, error) {
	a.batchMu.Lock()
	defer a.batchMu.Unlock()
	key, err := a.findBatchSession(batchID)
	if err != nil {
		return BatchView{}, err
	}
	v, err := a.coordinator.PrioritizeItemNext(key, batchID, itemID)
	if err != nil {
		return BatchView{}, err
	}
	bv := batchView(v)
	if a.events != nil {
		a.events.PublishPersonal(key, events.TypeBatchUpdated, bv)
	}
	return bv, nil
}

// PrioritizeBatchNext moves an entire batch to the head of unstarted work.
func (a *App) PrioritizeBatchNext(batchID string) (BatchView, error) {
	a.batchMu.Lock()
	defer a.batchMu.Unlock()
	key, err := a.findBatchSession(batchID)
	if err != nil {
		return BatchView{}, err
	}
	v, err := a.coordinator.PrioritizeBatchNext(key, batchID)
	if err != nil {
		return BatchView{}, err
	}
	bv := batchView(v)
	if a.events != nil {
		a.events.PublishPersonal(key, events.TypeBatchUpdated, bv)
	}
	return bv, nil
}

// ReorderBatchItems updates item transfer order within a batch.
func (a *App) ReorderBatchItems(batchID string, itemIDs []string) (BatchView, error) {
	a.batchMu.Lock()
	defer a.batchMu.Unlock()
	key, err := a.findBatchSession(batchID)
	if err != nil {
		return BatchView{}, err
	}
	v, err := a.coordinator.ReorderBatchItems(key, batchID, itemIDs)
	if err != nil {
		return BatchView{}, err
	}
	bv := batchView(v)
	if a.events != nil {
		a.events.PublishPersonal(key, events.TypeBatchUpdated, bv)
	}
	return bv, nil
}

// DiscardBatch explicitly discards unfinished partial uploads in a batch,
// deleting .part/.meta files and releasing storage quota reservations.
func (a *App) DiscardBatch(id string) error {
	a.batchMu.Lock()
	defer a.batchMu.Unlock()
	key, err := a.findBatchSession(id)
	if err != nil {
		return err
	}
	v, contentIDs, err := a.coordinator.DiscardBatch(key, id)
	if err != nil {
		return err
	}
	for _, cid := range contentIDs {
		_ = a.transfers.Discard(cid)
	}
	a.discardEmptyRoot(v)
	if a.events != nil {
		a.events.PublishPersonal(key, events.TypeBatchUpdated, batchView(v))
	}
	return nil
}

// DiscardUpload explicitly discards a standalone interrupted or paused upload.
func (a *App) DiscardUpload(id string) error {
	if err := a.requireStandalone(id); err != nil {
		return err
	}
	err := a.transfers.Discard(id)
	if err == nil && a.events != nil {
		if up, ok := a.transfers.Get(id); ok {
			a.events.PublishPersonal(up.Session, events.TypeUploadUpdated, uploadView(up))
		}
	}
	return err
}

// listBatches merges the coordinator's batch records over every session
// the coordinator has ever tracked — including sessions that already
// ended — and projects the ones passing filter. A session ending used to
// hide its completed, failed and canceled batches from the desktop; their
// terminal history now stays visible through SessionHistory's closed-session
// fallback, and the merged list is ordered oldest-first (with ID breaking
// equal timestamps) once across all sessions.
//
// Closed sessions are read-only for projections. Decisions keep failing
// closed: findBatchSession walks active sessions only, so a decision can
// never attach to a batch whose session has ended.
func (a *App) listBatches(filter func(transfer.BatchView) bool) []BatchView {
	// The slice is never nil: the bound methods marshal an empty slice to JS
	// as [], while a nil one becomes null and the UI dereferences .length and
	// .filter on it, which would abort every Svelte render flush and freeze
	// the desktop panel numbers mid-transfer.
	out := make([]BatchView, 0)
	seen := make(map[string]struct{})
	for _, key := range a.coordinator.SessionKeys() {
		items, err := a.coordinator.ListBatches(key)
		switch {
		case err == nil:
		case errors.Is(err, transfer.ErrSessionClosed):
			history, ok := a.coordinator.SessionHistory(key)
			if !ok {
				continue
			}
			items = history
		default:
			continue
		}
		for _, item := range items {
			if _, dup := seen[item.ID]; dup {
				continue
			}
			seen[item.ID] = struct{}{}
			if filter(item) {
				out = append(out, a.enrichPendingBatchStorage(batchView(item)))
			}
		}
	}
	sortBatchViews(out)
	return out
}

// sortBatchViews orders batch views oldest-first, breaking equal timestamps
// by ID so repeatably-ordered projection never depends on map iteration.
func sortBatchViews(views []BatchView) {
	sort.Slice(views, func(i, j int) bool {
		if !views[i].CreatedAt.Equal(views[j].CreatedAt) {
			return views[i].CreatedAt.Before(views[j].CreatedAt)
		}
		return views[i].ID < views[j].ID
	})
}

func (a *App) findBatchSession(id string) (string, error) {
	for _, sess := range a.sessions.ActiveSessions() {
		if _, err := a.coordinator.GetBatch(sess.Key(), id); err == nil {
			return sess.Key(), nil
		}
	}
	return "", errors.New("flitnix: batch not found")
}

// ---- Bound methods: shared files ----

// PickFilesForSharing opens the native multi-file picker and registers the
// selected regular files as shareable. Cancelling the dialog returns an
// empty list with no error.
func (a *App) PickFilesForSharing() ([]SharedFileView, error) {
	paths, err := runtime.OpenMultipleFilesDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "Choose files to share",
	})
	// Some platforms report a cancelled file dialog as an error; selection
	// of nothing is not a failure of the user's intent, so both paths yield
	// an empty, successful result.
	if err != nil || len(paths) == 0 {
		return []SharedFileView{}, nil
	}
	views := make([]SharedFileView, 0, len(paths))
	for _, p := range paths {
		source, addErr := a.registry.AddFileSource(p, filepath.Base(p), "")
		if addErr != nil {
			// Keep what succeeded so far; tell the user about the file
			// that could not be registered.
			return views, fmt.Errorf("%s: %w", filepath.Base(p), addErr)
		}
		views = append(views, SharedFileView{
			ID: source.ID, Name: source.Name, Size: source.Items[0].Size,
			Created: source.Created,
		})
	}
	if len(views) > 0 && a.events != nil {
		a.events.PublishPersonal("", events.TypeFilesUpdated, map[string]any{"count": len(views)})
	}
	return views, nil
}

// PickFolderForSharing opens the native directory picker and prepares one
// folder source. The source stays desktop-private until archive downloads are
// implemented. Canceling leaves existing selections unchanged.
func (a *App) PickFolderForSharing() (SharedSourceView, error) {
	path, err := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "Choose a folder to share",
	})
	if err != nil || path == "" {
		return SharedSourceView{}, nil
	}
	source, err := a.registry.AddFolder(path, "")
	if err != nil {
		return SharedSourceView{}, err
	}
	sv := sharedSourceView(source)
	if a.events != nil {
		a.events.PublishPersonal("", events.TypeFilesUpdated, map[string]any{"sourceId": sv.ID})
	}
	return sv, nil
}

// AddDroppedSources registers native paths delivered by Wails file-drop
// integration or external launches. Each path is handled independently so one invalid drop does
// not remove or invalidate existing selections.
func (a *App) AddDroppedSources(paths []string) ([]SharedSourceView, error) {
	views := make([]SharedSourceView, 0, len(paths))
	var failures []string
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			failures = append(failures, filepath.Base(path)+": "+err.Error())
			continue
		}
		var source transfer.SharedSource
		if info.IsDir() {
			source, err = a.registry.AddFolder(path, "")
		} else {
			source, err = a.registry.AddFileSource(path, filepath.Base(path), "")
		}
		if err != nil {
			failures = append(failures, filepath.Base(path)+": "+err.Error())
			continue
		}
		views = append(views, sharedSourceView(source))
	}
	if len(views) > 0 && a.events != nil {
		a.events.PublishPersonal("", events.TypeFilesUpdated, map[string]any{"count": len(views)})
	}
	if len(failures) > 0 {
		return views, fmt.Errorf("could not add dropped source(s): %s", strings.Join(failures, "; "))
	}
	return views, nil
}

// ListSharedFiles returns the files currently shared with phones.
func (a *App) ListSharedFiles() []SharedFileView {
	sfs := a.registry.List()
	views := make([]SharedFileView, 0, len(sfs))
	for _, sf := range sfs {
		views = append(views, sharedFileView(sf))
	}
	return views
}

// ListSharedSources returns desktop-private source selections. It is
// intentionally separate from ListSharedFiles until Phase 5 adds archive
// downloads for folders and collections.
func (a *App) ListSharedSources() []SharedSourceView {
	sources := a.registry.ListSources()
	views := make([]SharedSourceView, 0, len(sources))
	for _, source := range sources {
		views = append(views, sharedSourceView(source))
	}
	return views
}

// RevokeSharedFile unlists the shared file with the given ID. The file on
// disk is never touched.
func (a *App) RevokeSharedFile(id string) error {
	if !a.registry.Remove(id) {
		return errors.New("flitnix: that file is no longer shared")
	}
	a.cleanupMediaTempForSource(id)
	if a.events != nil {
		a.events.PublishPersonal("", events.TypeFilesUpdated, map[string]any{"removed": id})
	}
	return nil
}

// RevokeSharedSource removes only the selected desktop source.
func (a *App) RevokeSharedSource(id string) error {
	if !a.registry.RemoveSource(id) {
		return errors.New("flitnix: that source is no longer selected")
	}
	a.cleanupMediaTempForSource(id)
	if a.events != nil {
		a.events.PublishPersonal("", events.TypeFilesUpdated, map[string]any{"removed": id})
	}
	return nil
}

// ReceiveDirectory returns the absolute receive directory for received
// files.
func (a *App) ReceiveDirectory() string { return a.store.Dir() }

// GetSettings returns the user settings and current effective download directory.
func (a *App) GetSettings() SettingsView {
	traySup := a.tray != nil && a.tray.Supported()
	autoSup := a.autostart != nil && a.autostart.Supported()
	notifySup := a.notify != nil && a.notify.Supported()
	if a.settingsStore == nil {
		return SettingsView{
			Version:                  settings.CurrentSchemaVersion,
			Theme:                    settings.ThemeSystem,
			Locale:                   "system",
			EffectiveDir:             a.store.Dir(),
			PreserveModTimes:         true,
			MinimizeToTray:           true,
			NotificationsEnabled:     true,
			NotifyIncomingTransfers:  true,
			NotifyCompletedTransfers: true,
			NotifyFailedTransfers:    true,
			NotifyQuickText:          true,
			NotifyPairingRequests:    true,
			NotifyGuestRequests:      true,
			HistoryRetentionDays:     settings.DefaultHistoryRetentionDays,
			HistoryMaxRecords:        settings.DefaultHistoryMaxRecords,
			ConflictPolicy:           settings.ConflictKeepBoth,
			TransferConcurrencyMode:  settings.ConcurrencyAuto,
			TransferConcurrency:      settings.DefaultStreams,
			OrganizationRule:         settings.OrgFlat,
			TraySupported:            traySup,
			AutostartSupported:       autoSup,
			NotificationsSupported:   notifySup,
		}
	}
	s := a.settingsStore.Get()
	launchEnabled := s.LaunchOnLogin
	if a.autostart != nil && a.autostart.Supported() {
		if osEnabled, err := a.autostart.IsEnabled(); err == nil {
			launchEnabled = osEnabled
		}
	}
	vis := a.GetVisibilityState()
	expStr := ""
	if !vis.TemporaryExpiresAt.IsZero() {
		expStr = vis.TemporaryExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	return SettingsView{
		Version:                    s.Version,
		Theme:                      s.Theme,
		Locale:                     s.Locale,
		DownloadDir:                s.DownloadDir,
		EffectiveDir:               a.store.Dir(),
		AutoStartSession:           s.AutoStartSession,
		PreserveModTimes:           s.PreserveModTimes,
		PreferredInterface:         s.PreferredInterface,
		VisibilityMode:             string(vis.Mode),
		VisibilityPreviousMode:     string(vis.PreviousRestrictiveMode),
		VisibilityExpiresAt:        expStr,
		QRSharingPaused:            vis.QRSharingPaused,
		MinimizeToTray:             s.MinimizeToTray,
		LaunchOnLogin:              launchEnabled,
		TraySupported:              traySup,
		AutostartSupported:         autoSup,
		NotificationsEnabled:       s.NotificationsEnabled,
		QuietMode:                  s.QuietMode,
		HideNotificationFilenames:  s.HideNotificationFilenames,
		NotifyIncomingTransfers:    s.NotifyIncomingTransfers,
		NotifyCompletedTransfers:   s.NotifyCompletedTransfers,
		NotifyFailedTransfers:      s.NotifyFailedTransfers,
		NotifyQuickText:            s.NotifyQuickText,
		NotifyPairingRequests:      s.NotifyPairingRequests,
		NotifyGuestRequests:        s.NotifyGuestRequests,
		NotificationsSupported:     notifySup,
		HistoryRetentionDays:       s.HistoryRetentionDays,
		HistoryMaxRecords:          s.HistoryMaxRecords,
		RequireEncryptedTransport:  s.RequireEncryptedTransport,
		LocalHTTPSEnabled:          s.LocalHTTPSEnabled,
		AutoClipboardSync:          s.AutoClipboardSync,
		ConflictPolicy:             s.ConflictPolicy,
		TransferConcurrencyMode:    s.TransferConcurrencyMode,
		TransferConcurrency:        s.TransferConcurrency,
		OrganizationRule:           s.OrganizationRule,
		DestinationProfiles:        s.DestinationProfiles,
		ActiveDestinationProfileID: s.ActiveDestinationProfileID,
		UploadBandwidthLimitBps:    s.UploadBandwidthLimitBps,
		DownloadBandwidthLimitBps:  s.DownloadBandwidthLimitBps,
		RemoteModeEnabled:          s.RemoteModeEnabled,
		SignalingURL:               s.SignalingURL,
		SignalingAuthToken:         s.SignalingAuthToken,
		STUNURLs:                   s.STUNURLs,
		TURNURLs:                   s.TURNURLs,
		TURNUsername:               s.TURNUsername,
		TURNCredential:             s.TURNCredential,
	}
}

func (a *App) sessionHints() server.SessionHints {
	if a.settingsStore == nil {
		return server.SessionHints{
			Theme:           settings.ThemeSystem,
			Locale:          "system",
			ConflictPolicy:  settings.ConflictKeepBoth,
			ConcurrencyMode: settings.ConcurrencyAuto,
			Concurrency:     settings.DefaultStreams,
		}
	}
	s := a.settingsStore.Get()
	return server.SessionHints{
		Theme:             s.Theme,
		Locale:            s.Locale,
		ConflictPolicy:    s.ConflictPolicy,
		ConcurrencyMode:   s.TransferConcurrencyMode,
		Concurrency:       s.TransferConcurrency,
		BandwidthLimitBps: s.UploadBandwidthLimitBps,
	}
}

// hasActiveTransfers reports whether any transfers (standalone or batches) are currently
// in progress, transferring, or pending.
func (a *App) hasActiveTransfers() bool {
	if a.transfers != nil {
		counts := a.transfers.Counts()
		if counts.Uploading > 0 {
			return true
		}
		for _, u := range a.transfers.List() {
			if u.State == transfer.StateUploading || u.State == transfer.StateApproved ||
				u.State == transfer.StateInterrupted || u.State == transfer.StatePaused {
				return true
			}
		}
	}
	if a.coordinator != nil {
		for _, key := range a.coordinator.SessionKeys() {
			batches, err := a.coordinator.ListBatches(key)
			if err == nil {
				for _, b := range batches {
					if b.State == transfer.BatchStateTransferring ||
						b.State == transfer.BatchStateQueued ||
						b.State == transfer.BatchStateApproved ||
						b.State == transfer.BatchStateInterrupted ||
						b.State == transfer.BatchStatePaused {
						return true
					}
				}
			}
		}
	}
	return false
}

// SaveSettings updates the persistent settings and applies them to active subsystems.
func (a *App) SaveSettings(view SettingsView) error {
	if a.settingsStore == nil {
		return errors.New("flitnix: settings store not available")
	}
	theme := strings.ToLower(strings.TrimSpace(view.Theme))
	if theme != "" && theme != settings.ThemeSystem && theme != settings.ThemeDark && theme != settings.ThemeLight {
		return settings.ErrInvalidTheme
	}
	if view.DownloadDir != "" {
		info, err := os.Stat(view.DownloadDir)
		if err == nil && !info.IsDir() {
			return errors.New("flitnix: download path cannot be a regular file")
		}
	}
	if a.settingsStore != nil {
		currentDir := a.settingsStore.Get().DownloadDir
		if view.DownloadDir != currentDir && a.hasActiveTransfers() {
			return errors.New("flitnix: cannot change receive directory while transfers are active")
		}
	}
	current := a.settingsStore.Get()
	if view.LaunchOnLogin != current.LaunchOnLogin && a.autostart != nil {
		if err := a.autostart.SetEnabled(view.LaunchOnLogin); err != nil {
			return err
		}
	}
	s := settings.Settings{
		Version:                    view.Version,
		Theme:                      view.Theme,
		Locale:                     view.Locale,
		DownloadDir:                view.DownloadDir,
		AutoStartSession:           view.AutoStartSession,
		PreserveModTimes:           view.PreserveModTimes,
		PreferredInterface:         view.PreferredInterface,
		VisibilityMode:             current.VisibilityMode,
		VisibilityPreviousMode:     current.VisibilityPreviousMode,
		VisibilityExpiresAt:        current.VisibilityExpiresAt,
		MinimizeToTray:             view.MinimizeToTray,
		LaunchOnLogin:              view.LaunchOnLogin,
		NotificationsEnabled:       view.NotificationsEnabled,
		QuietMode:                  view.QuietMode,
		HideNotificationFilenames:  view.HideNotificationFilenames,
		NotifyIncomingTransfers:    view.NotifyIncomingTransfers,
		NotifyCompletedTransfers:   view.NotifyCompletedTransfers,
		NotifyFailedTransfers:      view.NotifyFailedTransfers,
		NotifyQuickText:            view.NotifyQuickText,
		NotifyPairingRequests:      view.NotifyPairingRequests,
		NotifyGuestRequests:        view.NotifyGuestRequests,
		HistoryRetentionDays:       view.HistoryRetentionDays,
		HistoryMaxRecords:          view.HistoryMaxRecords,
		RequireEncryptedTransport:  view.RequireEncryptedTransport,
		LocalHTTPSEnabled:          view.LocalHTTPSEnabled,
		AutoClipboardSync:          view.AutoClipboardSync,
		ConflictPolicy:             view.ConflictPolicy,
		TransferConcurrencyMode:    view.TransferConcurrencyMode,
		TransferConcurrency:        view.TransferConcurrency,
		OrganizationRule:           view.OrganizationRule,
		DestinationProfiles:        view.DestinationProfiles,
		ActiveDestinationProfileID: view.ActiveDestinationProfileID,
		UploadBandwidthLimitBps:    view.UploadBandwidthLimitBps,
		DownloadBandwidthLimitBps:  view.DownloadBandwidthLimitBps,
		RemoteModeEnabled:          view.RemoteModeEnabled,
		SignalingURL:               view.SignalingURL,
		SignalingAuthToken:         view.SignalingAuthToken,
		STUNURLs:                   view.STUNURLs,
		TURNURLs:                   view.TURNURLs,
		TURNUsername:               view.TURNUsername,
		TURNCredential:             view.TURNCredential,
	}
	if s.RemoteModeEnabled {
		if _, err := remote.ValidateAndNormalize(remote.Config{
			Enabled:            s.RemoteModeEnabled,
			SignalingURL:       s.SignalingURL,
			SignalingAuthToken: s.SignalingAuthToken,
			STUNURLs:           s.STUNURLs,
			TURNURLs:           s.TURNURLs,
			TURNUsername:       s.TURNUsername,
			TURNCredential:     s.TURNCredential,
		}); err != nil {
			return err
		}
	}
	prevLocalHTTPS := current.LocalHTTPSEnabled
	if err := a.settingsStore.Save(s); err != nil {
		return err
	}
	savedCfg := a.settingsStore.Get()
	if a.transfers != nil {
		a.transfers.SetConflictPolicy(transfer.NormalizeConflictPolicy(savedCfg.ConflictPolicy))
		a.transfers.SetOrganizationRule(transfer.NormalizeOrganizationRule(savedCfg.OrganizationRule))
	}
	if a.coordinator != nil {
		a.coordinator.SetConcurrency(savedCfg.TransferConcurrencyMode, savedCfg.TransferConcurrency)
	}
	if a.bandwidth != nil {
		a.bandwidth.SetLimits(savedCfg.UploadBandwidthLimitBps, savedCfg.DownloadBandwidthLimitBps)
	}
	if a.clipboardMgr != nil {
		a.clipboardMgr.SetEnabled(view.AutoClipboardSync)
		a.refreshClipboardAuthorizedPeers()
	}
	if prevLocalHTTPS != view.LocalHTTPSEnabled {
		if view.LocalHTTPSEnabled && a.localHTTPS != nil && a.hostIdentity != nil {
			_ = a.localHTTPS.EnsureCA(a.hostIdentity.HostID)
		}
		a.restartServerIfRunning()
	}
	if a.notify != nil {
		a.notify.SetPolicy(a.notifyPolicyFromSettings())
	}
	_, _ = a.ApplyHistoryRetentionNow()
	a.updateTrayState()
	if a.store != nil {
		a.store.SetPreserveModTimes(a.settingsStore.Get().PreserveModTimes)
		if err := a.store.SetDir(s.DownloadDir); err != nil {
			return err
		}
		if a.quota != nil {
			a.quota.SetDefaultDir(a.store.Dir())
		}
	}
	if a.netMonitor != nil {
		_, _ = a.RefreshNetwork()
	}
	a.applyRemoteSettings(savedCfg)
	return nil
}

// ResetSettings resets settings to baseline defaults and re-applies default paths.
func (a *App) ResetSettings() (SettingsView, error) {
	if a.settingsStore == nil {
		return SettingsView{}, errors.New("flitnix: settings store not available")
	}
	if a.hasActiveTransfers() {
		if a.settingsStore != nil && a.settingsStore.Get().DownloadDir != "" {
			return SettingsView{}, errors.New("flitnix: cannot reset receive directory while transfers are active")
		}
	}
	prevLaunch := a.settingsStore.Get().LaunchOnLogin
	if _, err := a.settingsStore.Reset(); err != nil {
		return SettingsView{}, err
	}
	if prevLaunch && a.autostart != nil {
		_ = a.autostart.SetEnabled(false)
	}
	if a.transfers != nil {
		a.transfers.SetConflictPolicy(transfer.ConflictKeepBoth)
		a.transfers.SetOrganizationRule(transfer.OrgFlat)
	}
	if a.coordinator != nil {
		a.coordinator.SetConcurrency(transfer.ConcurrencyAuto, transfer.DefaultConcurrentStreams)
	}
	if a.bandwidth != nil {
		a.bandwidth.SetLimits(0, 0)
	}
	if a.notify != nil {
		a.notify.SetPolicy(a.notifyPolicyFromSettings())
	}
	a.updateTrayState()
	if a.store != nil {
		a.store.SetPreserveModTimes(a.settingsStore.Get().PreserveModTimes)
		_ = a.store.SetDir("")
		if a.quota != nil {
			a.quota.SetDefaultDir(a.store.Dir())
		}
	}
	return a.GetSettings(), nil
}

// SwitchDestinationProfile activates a saved destination profile (directory and
// media organization rule) cleanly unless active transfers prevent moving the
// receive root.
func (a *App) SwitchDestinationProfile(profileID string) (SettingsView, error) {
	if a.settingsStore == nil {
		return SettingsView{}, errors.New("flitnix: settings store not available")
	}
	current := a.settingsStore.Get()
	var chosen *settings.DestinationProfile
	for i := range current.DestinationProfiles {
		if current.DestinationProfiles[i].ID == profileID {
			p := current.DestinationProfiles[i]
			chosen = &p
			break
		}
	}
	if chosen == nil {
		return SettingsView{}, errors.New("flitnix: destination profile not found")
	}
	if chosen.Path != "" {
		if info, err := os.Stat(chosen.Path); err == nil && !info.IsDir() {
			return SettingsView{}, errors.New("flitnix: profile path cannot be a regular file")
		}
	}
	if chosen.Path != current.DownloadDir && a.hasActiveTransfers() {
		return SettingsView{}, errors.New("flitnix: cannot switch destination directory while transfers are active")
	}
	if a.store != nil && chosen.Path != current.DownloadDir {
		if err := a.store.SetDir(chosen.Path); err != nil {
			return SettingsView{}, err
		}
		if a.quota != nil {
			a.quota.SetDefaultDir(a.store.Dir())
		}
	}
	current.DownloadDir = chosen.Path
	current.OrganizationRule = settings.NormalizeOrganizationRule(chosen.OrganizationRule)
	current.ActiveDestinationProfileID = chosen.ID
	if err := a.settingsStore.Save(current); err != nil {
		return SettingsView{}, err
	}
	savedCfg := a.settingsStore.Get()
	if a.transfers != nil {
		a.transfers.SetOrganizationRule(transfer.NormalizeOrganizationRule(savedCfg.OrganizationRule))
	}
	return a.GetSettings(), nil
}

// GetStorageStatus returns free disk space, active transfer reservations,
// and available transfer headroom for the effective receive directory.
func (a *App) GetStorageStatus() transfer.StorageStatus {
	if a.quota == nil {
		return transfer.InspectStorageUnknown(a.ReceiveDirectory())
	}
	return a.quota.Status(a.ReceiveDirectory())
}

// SelectDownloadDirectory opens the native directory dialog for choosing the download directory.
func (a *App) SelectDownloadDirectory() (string, error) {
	if a.ctx == nil {
		return "", errors.New("flitnix: application context not initialized")
	}
	defaultDir := ""
	if a.store != nil {
		defaultDir = a.store.Dir()
	}
	dir, err := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{
		Title:            "Select Download Directory",
		DefaultDirectory: defaultDir,
	})
	if err != nil {
		return "", err
	}
	return dir, nil
}

// OpenDownloadFolder opens the active download directory in the native file manager.
func (a *App) OpenDownloadFolder() error {
	dir := a.store.Dir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("flitnix: cannot create download directory: %w", err)
	}
	return openFolderInOS(dir)
}

// ---- Projections ----

func sessionView(s *session.Session, token string) SessionView {
	maxDL, compDL, remDL := s.DownloadQuotaStats()
	return SessionView{
		Key:                s.Key(),
		Created:            s.Created(),
		ExpiresAt:          s.ExpiresAt(),
		HardExpiresAt:      s.HardExpiresAt(),
		PinnedTransfers:    s.PinnedTransfers(),
		PinRequired:        s.PINRequired(),
		MaxDownloads:       maxDL,
		CompletedDownloads: compDL,
		RemainingDownloads: remDL,
		Token:              token,
	}
}

func (a *App) uploadViewWithStorage(u transfer.Upload) UploadView {
	v := uploadView(u)
	v.StorageFits = true
	if u.DeviceID != "" && a.devicesStore != nil {
		if dev, ok := a.devicesStore.Get(u.DeviceID); ok {
			v.TrustedDevice = true
			v.DeviceName = dev.Name
		}
	}
	if u.State == transfer.StatePending && a.transfers != nil {
		fits, st := a.transfers.CheckStorageFit([]string{u.ID}, u.Size)
		v.StorageFits = fits
		if !fits {
			v.StorageWarning = fmt.Sprintf("Insufficient disk space (%d bytes headroom)", st.HeadroomBytes)
		}
	}
	return v
}

func (a *App) enrichPendingBatchStorage(v BatchView) BatchView {
	v.StorageFits = true
	if a.transfers != nil {
		var ids []string
		if key, err := a.findBatchSession(v.ID); err == nil {
			for _, item := range v.Items {
				if cid, cidErr := a.coordinator.ItemContentID(key, v.ID, item.ID); cidErr == nil && cid != "" {
					if v.DeviceID == "" {
						if u, ok := a.transfers.Get(cid); ok {
							if u.DeviceID != "" {
								v.DeviceID = u.DeviceID
								if a.devicesStore != nil {
									if dev, devOK := a.devicesStore.Get(u.DeviceID); devOK {
										v.TrustedDevice = true
										v.DeviceName = dev.Name
									}
								}
							}
							if v.ApprovalReason == "" && u.ApprovalReason != "" {
								v.ApprovalReason = u.ApprovalReason
							}
						}
					}
					if v.ApprovalState == string(transfer.ApprovalPending) && item.State == string(transfer.ItemStatePending) {
						ids = append(ids, cid)
					}
				}
			}
		}
		if v.ApprovalState == string(transfer.ApprovalPending) {
			fits, st := a.transfers.CheckStorageFit(ids, v.DeclaredTotalBytes)
			v.StorageFits = fits
			if !fits {
				v.StorageWarning = fmt.Sprintf("Exceeds available disk headroom (%d bytes available)", st.HeadroomBytes)
			}
		}
	}
	return v
}

func uploadView(u transfer.Upload) UploadView {
	info := preview.Classify(u.Name, nil)
	return UploadView{
		ID:               u.ID,
		Name:             u.Name,
		Size:             u.Size,
		Created:          u.Created,
		State:            string(u.State),
		Uploaded:         u.Uploaded,
		Speed:            u.Speed,
		SHA256:           u.SHA256,
		Reason:           u.Reason,
		Resumable:        u.Resumable,
		CommittedOffset:  u.CommittedOffset,
		StorageFits:      true,
		DeviceID:         u.DeviceID,
		ApprovalReason:   u.ApprovalReason,
		Category:         info.Category,
		ThumbSupported:   info.ThumbSupported,
		PreviewSupported: info.SafePreview,
		Resolution:       u.Resolution,
	}
}

func uploadViews(list []transfer.Upload) []UploadView {
	out := make([]UploadView, 0, len(list))
	for _, u := range list {
		out = append(out, uploadView(u))
	}
	return out
}

func sharedFileView(sf transfer.SharedFile) SharedFileView {
	info := preview.Classify(sf.Name, nil)
	return SharedFileView{
		ID:               sf.ID,
		Name:             sf.Name,
		Size:             sf.Size,
		Created:          sf.Created,
		Category:         info.Category,
		ThumbSupported:   info.ThumbSupported,
		PreviewSupported: info.SafePreview,
	}
}

func sharedSourceView(source transfer.SharedSource) SharedSourceView {
	var total int64
	for _, item := range source.Items {
		total += item.Size
	}
	var cat string
	var thumbSup, prevSup bool
	if source.Kind == transfer.SourceKindFile {
		info := preview.Classify(source.Name, nil)
		cat = info.Category
		thumbSup = info.ThumbSupported
		prevSup = info.SafePreview
	} else {
		cat = "folder"
	}
	return SharedSourceView{
		ID: source.ID, Kind: string(source.Kind), Name: source.Name,
		RootName: source.RootName, ItemCount: len(source.Items),
		TotalBytes: total, Created: source.Created,
		Category: cat, ThumbSupported: thumbSup, PreviewSupported: prevSup,
	}
}

func batchView(b transfer.BatchView) BatchView {
	items := make([]BatchItemView, 0, len(b.Items))
	for _, item := range b.Items {
		info := preview.Classify(item.DisplayName, nil)
		items = append(items, BatchItemView{
			ID: item.ID, BatchID: item.BatchID, Sequence: item.Sequence,
			RelativePath: item.RelativePath, DisplayName: item.DisplayName,
			DeclaredSize: item.DeclaredSize, LastModifiedMs: item.LastModifiedMs,
			Transferred: item.Transferred, State: string(item.State),
			Resumable: item.Resumable, SHA256: item.SHA256, Error: item.Error,
			Category: info.Category, ThumbSupported: info.ThumbSupported, PreviewSupported: info.SafePreview,
			DuplicateMatch: item.DuplicateMatch, Resolution: item.Resolution,
		})
	}
	return BatchView{
		ID: b.ID, Direction: string(b.Direction), Kind: string(b.Kind),
		RootName: b.RootName, Items: items, TotalItemCount: b.TotalItemCount,
		DeclaredTotalBytes: b.DeclaredTotalBytes, TransferredBytes: b.TransferredBytes,
		State: string(b.State), ApprovalState: string(b.ApprovalState),
		CreatedAt: b.CreatedAt, StartedAt: b.StartedAt, CompletedAt: b.CompletedAt,
		Error: b.Error, StorageFits: true,
		ConflictPolicy: string(b.ConflictPolicy), DuplicateCount: b.DuplicateCount, SkippedCount: b.SkippedCount,
	}
}

func downloadView(d transfer.Download) DownloadView {
	return DownloadView{
		ID: d.ID, FileID: d.FileID, Name: d.Name, Kind: d.Kind, Size: d.Size,
		Created: d.Created, Started: d.Started, Finished: d.Finished,
		State: string(d.State), Written: d.Written,
		Speed: d.Speed, SHA256: d.SHA256, Reason: d.Reason,
	}
}

func downloadViews(list []transfer.Download) []DownloadView {
	out := make([]DownloadView, 0, len(list))
	for _, d := range list {
		out = append(out, downloadView(d))
	}
	return out
}

// ---- Guest Drop Box methods ----

func (a *App) StartGuestRoom(destinationDir string, durationMinutes int) (GuestRoomView, error) {
	return a.StartGuestRoomWithConfig(GuestRoomConfigView{
		DestinationDir:  destinationDir,
		DurationMinutes: durationMinutes,
		CollisionPolicy: "preserve_both",
	})
}

func (a *App) buildGuestRoomView(room *guest.Room, srvURL string) GuestRoomView {
	var qrDataURL string
	inviteURL := ""
	if srvURL != "" {
		inviteURL = fmt.Sprintf("%s/guest#%s", srvURL, room.InviteSecret)
		if qrPNG, err := qr.PNG(inviteURL, qr.DefaultSize); err == nil {
			qrDataURL = "data:image/png;base64," + base64.StdEncoding.EncodeToString(qrPNG)
		}
	}
	v := room.View()
	sources := room.ListSharedSources()
	sharedViews := make([]SharedSourceView, 0, len(sources))
	for _, s := range sources {
		sharedViews = append(sharedViews, sharedSourceView(s))
	}
	return GuestRoomView{
		ID:                  v.ID,
		Date:                v.Date,
		DestinationRoot:     v.DestinationRoot,
		RoomFolder:          v.RoomFolder,
		Mode:                string(v.Mode),
		AllowsUpload:        v.AllowsUpload,
		AllowsDownload:      v.AllowsDownload,
		RequireJoinApproval: v.RequireJoinApproval,
		PinRequired:         v.PINRequired,
		MaxDownloads:        v.MaxDownloads,
		RemainingDownloads:  v.RemainingDownloads,
		DownloadCount:       v.DownloadCount,
		ActiveDownloads:     v.ActiveDownloads,
		Title:               v.Title,
		Description:         v.Description,
		Deadline:            v.Deadline,
		CollisionPolicy:     string(v.CollisionPolicy),
		State:               string(v.State),
		DurationSeconds:     v.DurationSeconds,
		CreatedAt:           v.CreatedAt,
		ExpiresAt:           v.ExpiresAt,
		InviteSecret:        v.InviteSecret,
		InviteURL:           inviteURL,
		QRDataURL:           qrDataURL,
		FormSchema:          v.FormSchema,
		Roster:              v.Roster,
		HasRoster:           v.HasRoster,
		SharedSources:       sharedViews,
	}
}

func (a *App) StartGuestRoomWithConfig(cfg GuestRoomConfigView) (GuestRoomView, error) {
	if cfg.DestinationDir == "" {
		cfg.DestinationDir = a.store.Dir()
	}

	a.srvMu.Lock()
	var listen string
	if a.srv != nil && a.srv.Addr() != nil {
		listen = a.srv.Addr().String()
	}
	a.srvMu.Unlock()

	if listen == "" {
		ifaces, err := a.ListNetworkInterfaces()
		if err != nil || len(ifaces) == 0 {
			return GuestRoomView{}, errors.New("flitnix: no usable network interface found; connect to a network first")
		}
		addr, err := netenv.ListenAddr(ifaces[0].IP, server.DefaultPort)
		if err != nil {
			return GuestRoomView{}, fmt.Errorf("flitnix: cannot form the guest room address: %w", err)
		}
		listen = addr
	}

	if err := a.ensureServer(listen); err != nil {
		return GuestRoomView{}, err
	}

	duration := time.Duration(cfg.DurationMinutes) * time.Minute
	if duration <= 0 {
		duration = 1 * time.Hour
	}

	policy := guest.CollisionPolicy(cfg.CollisionPolicy)
	if policy != guest.CollisionReject {
		policy = guest.CollisionPreserveBoth
	}

	var deadline *time.Time
	if cfg.DeadlineRFC3339 != "" {
		parsed, err := time.Parse(time.RFC3339, cfg.DeadlineRFC3339)
		if err == nil {
			deadline = &parsed
		}
	}

	mode := guest.NormalizeRoomMode(guest.RoomMode(cfg.Mode))
	room, err := a.guestMgr.CreateRoomWithConfig(guest.RoomConfig{
		DestinationRoot:      cfg.DestinationDir,
		Duration:             duration,
		Mode:                 mode,
		AutoApproveGuests:    cfg.AutoApproveGuests,
		PinCode:              cfg.PinCode,
		MaxDownloads:         cfg.MaxDownloads,
		SharedPaths:          cfg.SharedPaths,
		Title:                cfg.Title,
		Description:          cfg.Description,
		Deadline:             deadline,
		CollisionPolicy:      policy,
		FormSchema:           cfg.FormSchema,
		ExpectedParticipants: cfg.ExpectedParticipants,
	})
	if err != nil {
		return GuestRoomView{}, err
	}

	if a.auditStore != nil {
		a.auditStore.Record(audit.Entry{
			EventType: audit.EventRoomCreated,
			RoomID:    room.ID,
			Outcome:   audit.OutcomeSuccess,
			Details:   fmt.Sprintf("title: %s, mode: %s, policy: %s", room.Title, room.Mode, room.CollisionPolicy),
		})
	}

	a.srvMu.Lock()
	srvURL := a.srv.URL()
	a.srvMu.Unlock()

	return a.buildGuestRoomView(room, srvURL), nil
}

func (a *App) GetGuestRoomState() (GuestRoomStateView, error) {
	room := a.guestMgr.ActiveRoom()
	if room == nil {
		return GuestRoomStateView{}, nil
	}

	a.srvMu.Lock()
	var srvURL string
	if a.srv != nil {
		srvURL = a.srv.URL()
	}
	a.srvMu.Unlock()

	rv := room.View()
	roomViewValue := a.buildGuestRoomView(room, srvURL)
	roomView := &roomViewValue

	var pendingGuests []GuestView
	var approvedGuests []GuestView
	for _, g := range room.ListGuests() {
		gv := GuestView{
			ID:            g.ID,
			Nickname:      g.Nickname,
			ParticipantID: g.ParticipantID,
			State:         string(g.State),
			CreatedAt:     g.CreatedAt,
		}
		if g.State == guest.GuestPending {
			pendingGuests = append(pendingGuests, gv)
		} else if g.State == guest.GuestApproved {
			approvedGuests = append(approvedGuests, gv)
		}
	}

	var pendingUploads []GuestUploadView
	var completedUploads []GuestUploadView
	var recentUploads []GuestUploadView
	for _, u := range room.ListUploads() {
		uv := GuestUploadView{
			ID:          u.ID,
			GuestID:     u.GuestID,
			GuestName:   u.GuestName,
			FileName:    u.FileName,
			Size:        u.Size,
			State:       string(u.State),
			Transferred: u.Transferred,
			Speed:       u.Speed,
			CreatedAt:   u.CreatedAt,
			CompletedAt: u.CompletedAt,
			SHA256:      u.SHA256,
			Error:       u.Error,
			FormValues:  u.FormValues,
		}
		recentUploads = append(recentUploads, uv)
		if u.State == guest.UploadPendingApproval {
			pendingUploads = append(pendingUploads, uv)
		} else if u.State == guest.UploadCompleted {
			completedUploads = append(completedUploads, uv)
		}
	}

	sort.Slice(recentUploads, func(i, j int) bool {
		return recentUploads[i].CreatedAt.After(recentUploads[j].CreatedAt)
	})

	return GuestRoomStateView{
		Room:             roomView,
		PendingGuests:    pendingGuests,
		ApprovedGuests:   approvedGuests,
		PendingUploads:   pendingUploads,
		CompletedUploads: completedUploads,
		RecentUploads:    recentUploads,
		Roster:           rv.Roster,
	}, nil
}

func (a *App) ApproveGuest(guestID string) error {
	room := a.guestMgr.ActiveRoom()
	if room == nil {
		return errors.New("flitnix: no active guest room")
	}
	err := room.ApproveGuest(guestID)
	if err == nil {
		if a.auditStore != nil {
			a.auditStore.Record(audit.Entry{
				EventType: audit.EventGuestApproved,
				RoomID:    room.ID,
				GuestID:   guestID,
				Outcome:   audit.OutcomeSuccess,
			})
		}
		if a.events != nil {
			a.events.PublishGuest(room.ID, guestID, events.TypeGuestStatus, map[string]any{
				"guestId": guestID,
				"state":   string(guest.GuestApproved),
			})
		}
	}
	return err
}

func (a *App) RejectGuest(guestID string) error {
	room := a.guestMgr.ActiveRoom()
	if room == nil {
		return errors.New("flitnix: no active guest room")
	}
	err := room.RejectGuest(guestID)
	if err == nil {
		if a.auditStore != nil {
			a.auditStore.Record(audit.Entry{
				EventType: audit.EventGuestRejected,
				RoomID:    room.ID,
				GuestID:   guestID,
				Outcome:   audit.OutcomeRejected,
			})
		}
		if a.events != nil {
			a.events.PublishGuest(room.ID, guestID, events.TypeGuestStatus, map[string]any{
				"guestId": guestID,
				"state":   string(guest.GuestRejected),
			})
			a.events.CloseGuest(room.ID, guestID, "guest_rejected")
		}
	}
	return err
}

func (a *App) RevokeGuest(guestID string) error {
	room := a.guestMgr.ActiveRoom()
	if room == nil {
		return errors.New("flitnix: no active guest room")
	}
	err := room.RevokeGuest(guestID)
	if err == nil {
		if a.auditStore != nil {
			a.auditStore.Record(audit.Entry{
				EventType: audit.EventGuestRevoked,
				RoomID:    room.ID,
				GuestID:   guestID,
				Outcome:   audit.OutcomeCanceled,
			})
		}
		if a.events != nil {
			a.events.PublishGuest(room.ID, guestID, events.TypeGuestStatus, map[string]any{
				"guestId": guestID,
				"state":   string(guest.GuestRevoked),
			})
			a.events.CloseGuest(room.ID, guestID, "guest_revoked")
		}
	}
	return err
}

func (a *App) ApproveGuestUpload(uploadID string) error {
	room := a.guestMgr.ActiveRoom()
	if room == nil {
		return errors.New("flitnix: no active guest room")
	}
	err := room.ApproveUpload(uploadID)
	if err == nil {
		if a.auditStore != nil {
			a.auditStore.Record(audit.Entry{
				EventType: audit.EventUploadApproved,
				RoomID:    room.ID,
				Details:   fmt.Sprintf("upload_id: %s", uploadID),
				Outcome:   audit.OutcomeSuccess,
			})
		}
		if a.events != nil {
			if up, uErr := room.GetUpload(uploadID); uErr == nil {
				a.events.PublishGuest(room.ID, up.GuestID, events.TypeGuestUploadUpdated, map[string]any{
					"id":    up.ID,
					"name":  up.FileName,
					"size":  up.Size,
					"state": string(up.State),
				})
			}
		}
	}
	return err
}

func (a *App) RejectGuestUpload(uploadID string) error {
	room := a.guestMgr.ActiveRoom()
	if room == nil {
		return errors.New("flitnix: no active guest room")
	}
	err := room.RejectUpload(uploadID)
	if err == nil {
		if a.auditStore != nil {
			a.auditStore.Record(audit.Entry{
				EventType: audit.EventUploadRejected,
				RoomID:    room.ID,
				Details:   fmt.Sprintf("upload_id: %s", uploadID),
				Outcome:   audit.OutcomeRejected,
			})
		}
		if a.events != nil {
			if up, uErr := room.GetUpload(uploadID); uErr == nil {
				a.events.PublishGuest(room.ID, up.GuestID, events.TypeGuestUploadUpdated, map[string]any{
					"id":    up.ID,
					"name":  up.FileName,
					"size":  up.Size,
					"state": string(up.State),
				})
			}
		}
	}
	return err
}

func (a *App) isGuestRoomActive() bool {
	if a.guestMgr == nil {
		return false
	}
	room := a.guestMgr.ActiveRoom()
	if room == nil {
		return false
	}
	room.CheckExpiry()
	v := room.View()
	return v.State == guest.RoomActive || v.State == guest.RoomExpiring
}

func (a *App) EndGuestRoom() error {
	room := a.guestMgr.ActiveRoom()
	var roomID string
	if room != nil {
		roomID = room.ID
	}
	err := a.guestMgr.EndRoom()
	if roomID != "" {
		a.srvMu.Lock()
		if a.srv != nil {
			a.srv.RevokeRoomGrants(roomID)
		}
		a.srvMu.Unlock()
	}
	if err == nil && a.events != nil && roomID != "" {
		a.events.PublishGuest(roomID, "", events.TypeGuestStatus, map[string]any{
			"state": "ended",
			"error": "room_ended",
		})
		a.events.CloseRoom(roomID, "room_ended")
	}
	if a.sessions.Len() == 0 {
		if a.tray != nil {
			a.tray.Stop()
		}
		a.stopServer()
	}
	if a.auditStore != nil && roomID != "" {
		a.auditStore.Record(audit.Entry{
			EventType: audit.EventRoomEnded,
			RoomID:    roomID,
			Outcome:   audit.OutcomeSuccess,
		})
	}
	return err
}

// PickGuestSharePaths lets the host choose files or a folder for Guest Drop Box sharing.
func (a *App) PickGuestSharePaths(selectFolder bool) ([]string, error) {
	if a.ctx == nil {
		return []string{}, nil
	}
	if selectFolder {
		dir, err := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{
			Title: "Choose a folder to share with guests",
		})
		if err != nil || dir == "" {
			return []string{}, nil
		}
		return []string{dir}, nil
	}
	paths, err := runtime.OpenMultipleFilesDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "Choose files to share with guests",
	})
	if err != nil || len(paths) == 0 {
		return []string{}, nil
	}
	return paths, nil
}

// AddGuestSharedPaths shares files or folders strictly inside the active guest room.
func (a *App) AddGuestSharedPaths(paths []string) ([]SharedSourceView, error) {
	room := a.guestMgr.ActiveRoom()
	if room == nil {
		return nil, errors.New("flitnix: no active guest room")
	}
	if !room.AllowsDownload() {
		return nil, guest.ErrDownloadDisabled
	}
	added := make([]SharedSourceView, 0, len(paths))
	for _, p := range paths {
		source, err := room.AddSharedPath(p)
		if err != nil {
			return added, fmt.Errorf("%s: %w", filepath.Base(p), err)
		}
		added = append(added, sharedSourceView(source))
	}
	if len(added) > 0 && a.events != nil {
		a.events.PublishGuest(room.ID, "", events.TypeGuestRoomUpdated, map[string]any{
			"action": "shared_sources_updated",
			"roomId": room.ID,
			"count":  len(added),
		})
	}
	return added, nil
}

// RemoveGuestSharedSource unlists a shared source from the active guest room.
func (a *App) RemoveGuestSharedSource(id string) error {
	room := a.guestMgr.ActiveRoom()
	if room == nil {
		return errors.New("flitnix: no active guest room")
	}
	if !room.RemoveSharedSource(id) {
		return transfer.ErrNotFound
	}
	if a.events != nil {
		a.events.PublishGuest(room.ID, "", events.TypeGuestRoomUpdated, map[string]any{
			"action":   "shared_sources_updated",
			"roomId":   room.ID,
			"sourceId": id,
		})
	}
	return nil
}

func (a *App) PickGuestDestination() (string, error) {
	if a.ctx == nil {
		return a.store.Dir(), nil
	}
	dir, err := runtime.OpenDirectoryDialog(a.ctx, runtime.OpenDialogOptions{
		Title: "Choose Guest Drop Box Destination",
	})
	if err != nil {
		return "", err
	}
	if dir == "" {
		return a.store.Dir(), nil
	}
	return dir, nil
}

func openFolderInOS(folder string) error {
	var cmd *exec.Cmd
	switch stdlibRuntime.GOOS {
	case "windows":
		cmd = exec.Command("explorer.exe", folder)
	case "darwin":
		cmd = exec.Command("open", folder)
	default:
		cmd = exec.Command("xdg-open", folder)
	}
	return cmd.Start()
}

func (a *App) OpenGuestFolder() error {
	room := a.guestMgr.ActiveRoom()
	if room == nil {
		return errors.New("flitnix: no active guest room")
	}
	folder := room.RoomFolder
	_ = os.MkdirAll(folder, 0700)
	return openFolderInOS(folder)
}

// ---- Expected Participants (Roster) methods ----

func (a *App) AddExpectedParticipant(name, email, identifier string) error {
	room := a.guestMgr.ActiveRoom()
	if room == nil {
		return errors.New("flitnix: no active guest room")
	}
	idVal := identifier
	if idVal == "" {
		idVal = email
	}
	_, err := room.AddParticipant(name, idVal)
	return err
}

func (a *App) RemoveExpectedParticipant(participantID string) error {
	room := a.guestMgr.ActiveRoom()
	if room == nil {
		return errors.New("flitnix: no active guest room")
	}
	return room.RemoveParticipant(participantID)
}

func (a *App) UpdateExpectedParticipant(participant guest.ExpectedParticipant) error {
	room := a.guestMgr.ActiveRoom()
	if room == nil {
		return errors.New("flitnix: no active guest room")
	}
	return room.UpdateParticipant(participant.ID, participant.Name, participant.Identifier)
}

// ---- Guest Room Templates & Presets ----

func (a *App) ListGuestPresets() []guest.Preset {
	return guest.DefaultPresets()
}

func (a *App) ListGuestTemplates() []guest.Template {
	if a.templateStore == nil {
		return nil
	}
	return a.templateStore.List()
}

func (a *App) SaveGuestTemplate(t guest.Template) error {
	if a.templateStore == nil {
		return errors.New("flitnix: template store not initialized")
	}
	return a.templateStore.Save(t)
}

func (a *App) DeleteGuestTemplate(id string) error {
	if a.templateStore == nil {
		return errors.New("flitnix: template store not initialized")
	}
	return a.templateStore.Delete(id)
}

func (a *App) DuplicateGuestTemplate(id string, newName string) (guest.Template, error) {
	if a.templateStore == nil {
		return guest.Template{}, errors.New("flitnix: template store not initialized")
	}
	tpl, err := a.templateStore.Duplicate(id, newName)
	if err != nil {
		return guest.Template{}, err
	}
	return *tpl, nil
}

func (a *App) StartGuestRoomFromTemplate(templateID string, destinationOverride string) (GuestRoomView, error) {
	if a.templateStore == nil {
		return GuestRoomView{}, errors.New("flitnix: template store not initialized")
	}
	tpl, ok := a.templateStore.Get(templateID)
	if !ok {
		return GuestRoomView{}, errors.New("flitnix: template not found")
	}
	dest := tpl.DestinationRoot
	if destinationOverride != "" {
		dest = destinationOverride
	}
	return a.StartGuestRoomWithConfig(GuestRoomConfigView{
		DestinationDir:       dest,
		DurationMinutes:      tpl.DurationMinutes,
		Title:                tpl.Title,
		Description:          tpl.Description,
		CollisionPolicy:      string(tpl.CollisionPolicy),
		FormSchema:           tpl.FormSchema,
		ExpectedParticipants: tpl.ExpectedParticipants,
	})
}

// ---- Collection ZIP Export ----

func (a *App) PickExportDestination() (string, error) {
	room := a.guestMgr.ActiveRoom()
	defaultName := "flitnix-submissions.zip"
	if room != nil && room.Title != "" {
		clean := strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
				return r
			}
			return '_'
		}, room.Title)
		clean = strings.Trim(clean, "_")
		if clean != "" {
			defaultName = fmt.Sprintf("%s-submissions.zip", clean)
		}
	}

	if a.ctx == nil {
		return filepath.Join(a.store.Dir(), defaultName), nil
	}

	target, err := runtime.SaveFileDialog(a.ctx, runtime.SaveDialogOptions{
		Title:           "Export Collection Archive",
		DefaultFilename: defaultName,
		Filters: []runtime.FileFilter{
			{DisplayName: "ZIP Archives (*.zip)", Pattern: "*.zip"},
		},
	})
	if err != nil {
		return "", err
	}
	return target, nil
}

func (a *App) ExportGuestCollection(targetZipPath string) (guest.ExportResult, error) {
	room := a.guestMgr.ActiveRoom()
	if room == nil {
		return guest.ExportResult{}, errors.New("flitnix: no active guest room")
	}
	if targetZipPath == "" {
		return guest.ExportResult{}, errors.New("flitnix: export target path cannot be empty")
	}

	res, err := guest.ExportRoomToZip(room, targetZipPath)
	if err != nil {
		if a.auditStore != nil {
			a.auditStore.Record(audit.Entry{
				EventType: audit.EventExportFailed,
				RoomID:    room.ID,
				Outcome:   audit.OutcomeFailed,
				Details:   fmt.Sprintf("error: %s, target: %s", err.Error(), targetZipPath),
			})
		}
		return guest.ExportResult{}, err
	}

	if a.auditStore != nil {
		a.auditStore.Record(audit.Entry{
			EventType: audit.EventExportCompleted,
			RoomID:    room.ID,
			Outcome:   audit.OutcomeSuccess,
			Details:   fmt.Sprintf("target: %s, files: %d, bytes: %d", targetZipPath, res.TotalFiles, res.TotalBytes),
		})
	}

	return *res, nil
}

// ---- Searchable Local Audit History ----

func (a *App) ListAuditEvents(filter audit.Filter) (AuditListResult, error) {
	if a.auditStore == nil {
		return AuditListResult{}, nil
	}
	entries, total := a.auditStore.Query(filter)
	return AuditListResult{
		Entries: entries,
		Total:   total,
	}, nil
}

func (a *App) ClearAuditHistory() error {
	if a.auditStore == nil {
		return nil
	}
	return a.auditStore.Clear()
}

// ---- Connection Doctor methods ----

func (a *App) recordPhoneContact(source string) {
	a.phoneContactMu.Lock()
	now := time.Now()
	a.lastPhoneContact = &now
	a.phoneContactMu.Unlock()
}

func (a *App) RunConnectionDiagnostics() doctor.DiagnosticReport {
	a.srvMu.Lock()
	serverRunning := a.srv != nil
	var serverAddr string
	if a.srv != nil && a.srv.Addr() != nil {
		serverAddr = a.srv.Addr().String()
	}
	a.srvMu.Unlock()

	var activeIP string
	var activeIface string
	for _, s := range a.ListSessions() {
		if s.Address != "" {
			activeIP = s.Address
		}
		if s.InterfaceName != "" {
			activeIface = s.InterfaceName
		}
	}
	if activeIP == "" && serverAddr != "" {
		host, _, err := net.SplitHostPort(serverAddr)
		if err == nil {
			activeIP = host
		}
	}

	a.phoneContactMu.Lock()
	lastContact := a.lastPhoneContact
	a.phoneContactMu.Unlock()

	var remoteEnabled bool
	var remoteSig string
	if a.settingsStore != nil {
		sc := a.settingsStore.Get()
		remoteEnabled = sc.RemoteModeEnabled
		remoteSig = sc.SignalingURL
	}
	return doctor.RunDiagnostics(doctor.Params{
		NetSource:          a.source,
		ServerRunning:      serverRunning,
		ServerAddr:         serverAddr,
		ActiveIP:           activeIP,
		ActiveIface:        activeIface,
		LastPhoneContact:   lastContact,
		RemoteModeEnabled:  remoteEnabled,
		RemoteSignalingURL: remoteSig,
	})
}

// ---- Quick Text & Link Transfer methods ----

func (a *App) SendTextMessage(sessionKey, content string) (TextMessageView, error) {
	if sessionKey == "" {
		sessions := a.sessions.ActiveSessions()
		if len(sessions) == 0 {
			return TextMessageView{}, errors.New("flitnix: no active pairing session; start one first")
		}
		sessionKey = sessions[0].Key()
	} else {
		found := false
		for _, s := range a.sessions.ActiveSessions() {
			if s.Key() == sessionKey {
				found = true
				break
			}
		}
		if !found {
			return TextMessageView{}, errors.New("flitnix: no active pairing session matches that identifier")
		}
	}

	msg, err := a.textStore.Add(sessionKey, "desktop", content)
	if err != nil {
		return TextMessageView{}, err
	}
	if a.events != nil {
		a.events.PublishPersonal(sessionKey, events.TypeTextMessage, msg)
	}
	return TextMessageView{
		ID:        msg.ID,
		Sender:    msg.Sender,
		Content:   msg.Content,
		IsLink:    msg.IsLink,
		URL:       msg.URL,
		CreatedAt: msg.CreatedAt,
	}, nil
}

func (a *App) ListTextMessages(sessionKey string) []TextMessageView {
	if sessionKey == "" {
		sessions := a.sessions.ActiveSessions()
		if len(sessions) == 0 {
			return []TextMessageView{}
		}
		sessionKey = sessions[0].Key()
	} else {
		found := false
		for _, s := range a.sessions.ActiveSessions() {
			if s.Key() == sessionKey {
				found = true
				break
			}
		}
		if !found {
			return []TextMessageView{}
		}
	}

	msgs := a.textStore.List(sessionKey)
	res := make([]TextMessageView, len(msgs))
	for i, m := range msgs {
		res[i] = TextMessageView{
			ID:        m.ID,
			Sender:    m.Sender,
			Content:   m.Content,
			IsLink:    m.IsLink,
			URL:       m.URL,
			CreatedAt: m.CreatedAt,
		}
	}
	return res
}

func (a *App) ClearTextMessages(sessionKey string) error {
	if sessionKey == "" {
		sessions := a.sessions.ActiveSessions()
		if len(sessions) > 0 {
			sessionKey = sessions[0].Key()
		}
	}
	if sessionKey != "" {
		a.textStore.Clear(sessionKey)
		if a.events != nil {
			a.events.PublishPersonal(sessionKey, events.TypeTextCleared, map[string]any{})
		}
	}
	return nil
}

// ---- Cryptographically Trusted Devices ----

func (a *App) ListTrustedDevices() []devices.Device {
	if a.devicesStore == nil {
		return nil
	}
	return a.devicesStore.List()
}

func (a *App) RemoveTrustedDevice(id string) error {
	if a.devicesStore == nil {
		return nil
	}
	if err := a.devicesStore.Remove(id); err != nil {
		return err
	}
	if a.sessions != nil {
		for _, key := range a.sessions.RevokeByDeviceID(id) {
			a.releaseSession(key)
		}
		if a.sessions.Len() == 0 {
			a.registry.Clear()
			if !a.isGuestRoomActive() {
				if a.tray != nil {
					a.tray.Stop()
				}
				a.stopServer()
			}
		}
	}
	a.refreshClipboardAuthorizedPeers()
	if a.sessions.Len() == 0 && a.remoteMgr != nil {
		a.remoteMgr.Stop()
	}
	return nil
}

func (a *App) SetDeviceAutoApprove(id string, autoApprove bool) error {
	if a.devicesStore == nil {
		return nil
	}
	return a.devicesStore.SetAutoApprove(id, autoApprove)
}

func (a *App) publishClipboardItem(excludeDeviceID string, item clipboard.SyncItem) {
	if a.events == nil {
		return
	}
	if a.sessions != nil {
		for _, s := range a.sessions.ActiveSessions() {
			devID := s.DeviceID()
			if devID == "" || devID == excludeDeviceID {
				continue
			}
			if a.devicesStore != nil {
				if _, ok := a.devicesStore.Get(devID); !ok {
					continue
				}
			}
			a.events.PublishPersonal(s.Key(), events.TypeClipboardUpdated, item)
		}
	}
	a.events.PublishDesktop(events.TypeClipboardUpdated, item)
}

func (a *App) refreshClipboardAuthorizedPeers() {
	if a.clipboardMgr == nil {
		return
	}
	hasTrusted := false
	if a.sessions != nil {
		for _, s := range a.sessions.ActiveSessions() {
			devID := s.DeviceID()
			if devID == "" {
				continue
			}
			if a.devicesStore == nil {
				hasTrusted = true
				break
			}
			if _, ok := a.devicesStore.Get(devID); ok {
				hasTrusted = true
				break
			}
		}
	}
	a.clipboardMgr.SetActiveAuthorizedPeers(hasTrusted)
}

// GetClipboardSyncStatus returns current opt-in automatic clipboard sync status.
func (a *App) GetClipboardSyncStatus() clipboard.StatusView {
	if a.clipboardMgr == nil {
		return clipboard.StatusView{}
	}
	return a.clipboardMgr.Status()
}

// SetClipboardSyncEnabled turns opt-in automatic clipboard sync on or off and persists the setting.
func (a *App) SetClipboardSyncEnabled(enabled bool) (clipboard.StatusView, error) {
	if a.settingsStore != nil {
		cur := a.settingsStore.Get()
		cur.AutoClipboardSync = enabled
		if err := a.settingsStore.Save(cur); err != nil {
			return clipboard.StatusView{}, err
		}
	}
	if a.clipboardMgr != nil {
		a.clipboardMgr.SetEnabled(enabled)
		a.refreshClipboardAuthorizedPeers()
		return a.clipboardMgr.Status(), nil
	}
	return clipboard.StatusView{}, nil
}

// SetClipboardSyncPaused pauses or resumes clipboard sync without changing persistent settings.
func (a *App) SetClipboardSyncPaused(paused bool) clipboard.StatusView {
	if a.clipboardMgr == nil {
		return clipboard.StatusView{}
	}
	a.clipboardMgr.SetPaused(paused)
	return a.clipboardMgr.Status()
}

func (a *App) SetDevicePolicy(id string, policy devices.DevicePolicy) error {
	if a.devicesStore == nil {
		return nil
	}
	return a.devicesStore.SetDevicePolicy(id, policy)
}

func (a *App) GetVisibilityState() devices.VisibilityState {
	if a.visibility == nil {
		return devices.VisibilityState{
			Mode:                    devices.VisibilityTrustedOnly,
			PreviousRestrictiveMode: devices.VisibilityTrustedOnly,
		}
	}
	return a.visibility.Evaluate()
}

func (a *App) SetVisibilityMode(mode string) (devices.VisibilityState, error) {
	if a.visibility == nil {
		return devices.VisibilityState{}, errors.New("flitnix: visibility manager unavailable")
	}
	return a.visibility.SetMode(devices.VisibilityMode(mode), devices.DefaultTemporaryVisibilityDuration)
}

func (a *App) SetQRSharingPaused(paused bool) (devices.VisibilityState, error) {
	if a.visibility == nil {
		return devices.VisibilityState{}, errors.New("flitnix: visibility manager unavailable")
	}
	return a.visibility.SetQRSharingPaused(paused)
}

func (a *App) RevokeAllSessions() error {
	for _, s := range a.sessions.ActiveSessions() {
		if err := a.EndSession(s.Key()); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) ApprovePairing(requestID string) error {
	if a.pairing == nil {
		return errors.New("pairing coordinator unavailable")
	}
	return a.pairing.ApprovePairing(requestID)
}

func (a *App) DenyPairing(requestID string) error {
	if a.pairing == nil {
		return errors.New("pairing coordinator unavailable")
	}
	return a.pairing.DenyPairing(requestID)
}

func (a *App) ReArmPairing() {
	if a.pairing != nil {
		a.pairing.ReArmPairing()
	}
}

func (a *App) GetPairingStatus() devices.PairingStatusView {
	if a.pairing == nil {
		return devices.PairingStatusView{}
	}
	return a.pairing.GetPairingStatus()
}

// GetAppVersion returns authoritative compile-time and runtime version info.
func (a *App) GetAppVersion() version.Info {
	return version.Get()
}

// CheckForUpdates queries GitHub Releases for newer stable versions.
func (a *App) CheckForUpdates(force bool) (*update.CheckResult, error) {
	if a.updater == nil {
		return nil, errors.New("updater service unavailable")
	}
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return a.updater.Check(ctx, force)
}

// DownloadUpdate downloads and verifies the matched release asset.
func (a *App) DownloadUpdate() (*update.Progress, error) {
	if a.updater == nil {
		return nil, errors.New("updater service unavailable")
	}
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return a.updater.Download(ctx, func(p update.Progress) {
		if a.ctx != nil && a.ctx.Value("frontend") != nil {
			runtime.EventsEmit(a.ctx, "update:progress", p)
		}
	})
}

// ApplyUpdate installs or launches the verified update.
func (a *App) ApplyUpdate() error {
	if a.updater == nil {
		return errors.New("updater service unavailable")
	}
	ctx := a.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return a.updater.Apply(ctx)
}
