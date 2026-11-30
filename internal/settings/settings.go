package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// CurrentSchemaVersion is the current version of the settings file schema.
	CurrentSchemaVersion = 13

	DefaultHistoryRetentionDays = 90
	DefaultHistoryMaxRecords    = 5000
	MaxHistoryRetentionDays     = 3650
	MaxHistoryMaxRecords        = 100000

	// Allowed themes
	ThemeSystem = "system"
	ThemeDark   = "dark"
	ThemeLight  = "light"

	// Allowed conflict resolution policies (G18)
	ConflictKeepBoth      = "keep_both"
	ConflictSkipIdentical = "skip_identical"
	ConflictOverwrite     = "overwrite"
	ConflictAsk           = "ask"

	// Allowed transfer concurrency modes (G16)
	ConcurrencyAuto   = "auto"
	ConcurrencyManual = "manual"
	DefaultStreams    = 4
	MaxStreams        = 4

	// Allowed automatic media organization rules (G25)
	OrgFlat     = "flat"
	OrgByDevice = "by_device"
	OrgByType   = "by_type"
	OrgByDate   = "by_date"

	// Allowed bandwidth defaults and floors (G21)
	DefaultBandwidthLimitBps int64 = 0
	MinBandwidthLimitBps     int64 = 128 * 1024
	MaxBandwidthLimitBps     int64 = 10 * 1024 * 1024 * 1024

	// Allowed visibility modes (matching devices.VisibilityMode)
	VisibilityHidden            = "hidden"
	VisibilityTrustedOnly       = "trusted"
	VisibilityTemporaryEveryone = "temporary_everyone"
	VisibilityEveryone          = "everyone"
)

// DestinationProfile saves a reusable receive folder + organization preset (G25).
type DestinationProfile struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Path             string `json:"path"`
	OrganizationRule string `json:"organizationRule"`
}

var (
	ErrInvalidTheme = errors.New("settings: invalid theme; must be 'system', 'dark', or 'light'")
)

// Settings represents persistent user preferences.
type Settings struct {
	Version                    int                  `json:"version"`
	Theme                      string               `json:"theme"`
	Locale                     string               `json:"locale"`
	DownloadDir                string               `json:"downloadDir"`
	AutoStartSession           bool                 `json:"autoStartSession"`
	PreserveModTimes           bool                 `json:"preserveModTimes"`
	PreferredInterface         string               `json:"preferredInterface"`
	VisibilityMode             string               `json:"visibilityMode"`
	VisibilityPreviousMode     string               `json:"visibilityPreviousMode"`
	VisibilityExpiresAt        time.Time            `json:"visibilityExpiresAt,omitempty"`
	MinimizeToTray             bool                 `json:"minimizeToTray"`
	LaunchOnLogin              bool                 `json:"launchOnLogin"`
	NotificationsEnabled       bool                 `json:"notificationsEnabled"`
	QuietMode                  bool                 `json:"quietMode"`
	HideNotificationFilenames  bool                 `json:"hideNotificationFilenames"`
	NotifyIncomingTransfers    bool                 `json:"notifyIncomingTransfers"`
	NotifyCompletedTransfers   bool                 `json:"notifyCompletedTransfers"`
	NotifyFailedTransfers      bool                 `json:"notifyFailedTransfers"`
	NotifyQuickText            bool                 `json:"notifyQuickText"`
	NotifyPairingRequests      bool                 `json:"notifyPairingRequests"`
	NotifyGuestRequests        bool                 `json:"notifyGuestRequests"`
	HistoryRetentionDays       int                  `json:"historyRetentionDays"`
	HistoryMaxRecords          int                  `json:"historyMaxRecords"`
	RequireEncryptedTransport  bool                 `json:"requireEncryptedTransport"`
	LocalHTTPSEnabled          bool                 `json:"localHttpsEnabled"`
	AutoClipboardSync          bool                 `json:"autoClipboardSync"`
	ConflictPolicy             string               `json:"conflictPolicy"`
	TransferConcurrencyMode    string               `json:"transferConcurrencyMode"`
	TransferConcurrency        int                  `json:"transferConcurrency"`
	OrganizationRule           string               `json:"organizationRule"`
	DestinationProfiles        []DestinationProfile `json:"destinationProfiles,omitempty"`
	ActiveDestinationProfileID string               `json:"activeDestinationProfileId,omitempty"`
	UploadBandwidthLimitBps    int64                `json:"uploadBandwidthLimitBps"`
	DownloadBandwidthLimitBps  int64                `json:"downloadBandwidthLimitBps"`
	RemoteModeEnabled          bool                 `json:"remoteModeEnabled"`
	SignalingURL               string               `json:"signalingUrl"`
	SignalingAuthToken         string               `json:"signalingAuthToken,omitempty"`
	STUNURLs                   []string             `json:"stunUrls,omitempty"`
	TURNURLs                   []string             `json:"turnUrls,omitempty"`
	TURNUsername               string               `json:"turnUsername,omitempty"`
	TURNCredential             string               `json:"turnCredential,omitempty"`
	UpdatedAt                  time.Time            `json:"updatedAt"`
}

// DefaultSettings returns the baseline configuration for Flitnix.
func DefaultSettings() Settings {
	return Settings{
		Version:                    CurrentSchemaVersion,
		Theme:                      ThemeSystem,
		Locale:                     "system",
		DownloadDir:                "", // empty indicates default (~/Downloads/Flitnix)
		AutoStartSession:           false,
		PreserveModTimes:           true,
		PreferredInterface:         "",
		VisibilityMode:             VisibilityTrustedOnly,
		VisibilityPreviousMode:     VisibilityTrustedOnly,
		MinimizeToTray:             true,
		LaunchOnLogin:              false,
		NotificationsEnabled:       true,
		QuietMode:                  false,
		HideNotificationFilenames:  false,
		NotifyIncomingTransfers:    true,
		NotifyCompletedTransfers:   true,
		NotifyFailedTransfers:      true,
		NotifyQuickText:            true,
		NotifyPairingRequests:      true,
		NotifyGuestRequests:        true,
		HistoryRetentionDays:       DefaultHistoryRetentionDays,
		HistoryMaxRecords:          DefaultHistoryMaxRecords,
		ConflictPolicy:             ConflictKeepBoth,
		TransferConcurrencyMode:    ConcurrencyAuto,
		TransferConcurrency:        DefaultStreams,
		OrganizationRule:           OrgFlat,
		DestinationProfiles:        nil,
		ActiveDestinationProfileID: "",
		UpdatedAt:                  time.Now().UTC(),
	}
}

// Store manages thread-safe, atomic persistence of settings.
type Store struct {
	mu       sync.RWMutex
	filePath string
	current  Settings
}

// NewStore loads settings from filePath, or initializes defaults if missing or corrupted.
func NewStore(filePath string) (*Store, error) {
	s := &Store{
		filePath: filePath,
		current:  DefaultSettings(),
	}

	if filePath == "" {
		return s, nil
	}

	if err := os.MkdirAll(filepath.Dir(filePath), 0o700); err != nil {
		return nil, fmt.Errorf("settings: failed to create directory: %w", err)
	}

	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			// Clean initial state: not created yet
			return s, nil
		}
		return nil, fmt.Errorf("settings: failed to read file: %w", err)
	}

	if len(data) == 0 {
		return s, nil
	}

	loaded := DefaultSettings()
	if err := json.Unmarshal(data, &loaded); err != nil {
		// Corrupted file recovery: back up corrupted file and fallback to defaults
		corruptBackup := fmt.Sprintf("%s.corrupt.%s", filePath, time.Now().UTC().Format("20060102150405"))
		_ = os.Rename(filePath, corruptBackup)
		fmt.Fprintf(os.Stderr, "flitnix: settings corrupted, backed up to %s; restored defaults\n", corruptBackup)
		return s, nil
	}

	// Schema migration hook for future versions
	if loaded.Version < CurrentSchemaVersion {
		loaded = migrateSettings(loaded)
	}

	loaded = ValidateAndNormalize(loaded)
	s.current = loaded
	return s, nil
}

// ValidateAndNormalize cleans and checks settings fields.
func ValidateAndNormalize(s Settings) Settings {
	s.Version = CurrentSchemaVersion

	theme := strings.ToLower(strings.TrimSpace(s.Theme))
	switch theme {
	case ThemeDark, ThemeLight:
		s.Theme = theme
	default:
		s.Theme = ThemeSystem
	}

	s.Locale = strings.TrimSpace(s.Locale)
	if s.Locale == "" {
		s.Locale = "system"
	}

	s.DownloadDir = strings.TrimSpace(s.DownloadDir)
	if s.DownloadDir != "" {
		s.DownloadDir = filepath.Clean(s.DownloadDir)
	}

	s.PreferredInterface = strings.TrimSpace(s.PreferredInterface)

	prevVis := strings.ToLower(strings.TrimSpace(s.VisibilityPreviousMode))
	switch prevVis {
	case VisibilityHidden, VisibilityTrustedOnly:
		s.VisibilityPreviousMode = prevVis
	default:
		s.VisibilityPreviousMode = VisibilityTrustedOnly
	}

	vis := strings.ToLower(strings.TrimSpace(s.VisibilityMode))
	switch vis {
	case VisibilityHidden, VisibilityTrustedOnly:
		s.VisibilityMode = vis
		s.VisibilityPreviousMode = vis
		s.VisibilityExpiresAt = time.Time{}
	case VisibilityEveryone:
		s.VisibilityMode = vis
		s.VisibilityExpiresAt = time.Time{}
	case VisibilityTemporaryEveryone:
		if s.VisibilityExpiresAt.IsZero() || !s.VisibilityExpiresAt.After(time.Now().UTC()) {
			// Expired temporary open session must never become active again after restart.
			s.VisibilityMode = s.VisibilityPreviousMode
			s.VisibilityExpiresAt = time.Time{}
		} else {
			s.VisibilityMode = vis
		}
	default:
		s.VisibilityMode = VisibilityTrustedOnly
		s.VisibilityExpiresAt = time.Time{}
	}

	if s.HistoryRetentionDays < 0 {
		s.HistoryRetentionDays = 0
	} else if s.HistoryRetentionDays > MaxHistoryRetentionDays {
		s.HistoryRetentionDays = MaxHistoryRetentionDays
	}
	if s.HistoryMaxRecords < 0 {
		s.HistoryMaxRecords = 0
	} else if s.HistoryMaxRecords > MaxHistoryMaxRecords {
		s.HistoryMaxRecords = MaxHistoryMaxRecords
	}

	cp := strings.ToLower(strings.TrimSpace(s.ConflictPolicy))
	switch cp {
	case ConflictSkipIdentical, ConflictOverwrite, ConflictAsk:
		s.ConflictPolicy = cp
	default:
		s.ConflictPolicy = ConflictKeepBoth
	}

	cm := strings.ToLower(strings.TrimSpace(s.TransferConcurrencyMode))
	if cm == ConcurrencyManual {
		s.TransferConcurrencyMode = ConcurrencyManual
	} else {
		s.TransferConcurrencyMode = ConcurrencyAuto
	}
	if s.TransferConcurrency <= 0 {
		s.TransferConcurrency = DefaultStreams
	} else if s.TransferConcurrency > MaxStreams {
		s.TransferConcurrency = MaxStreams
	}

	s.OrganizationRule = NormalizeOrganizationRule(s.OrganizationRule)
	s.UploadBandwidthLimitBps = normalizeBandwidthLimitBps(s.UploadBandwidthLimitBps)
	s.DownloadBandwidthLimitBps = normalizeBandwidthLimitBps(s.DownloadBandwidthLimitBps)

	s.SignalingURL = normalizeSignalingURL(s.SignalingURL)
	s.SignalingAuthToken = strings.TrimSpace(s.SignalingAuthToken)
	s.STUNURLs = normalizeICEList(s.STUNURLs, "stun:", "stuns:")
	s.TURNURLs = normalizeICEList(s.TURNURLs, "turn:", "turns:")
	s.TURNUsername = strings.TrimSpace(s.TURNUsername)
	s.TURNCredential = strings.TrimSpace(s.TURNCredential)
	if s.SignalingURL == "" {
		s.RemoteModeEnabled = false
	}

	if len(s.DestinationProfiles) > 0 {
		seenIDs := make(map[string]bool, len(s.DestinationProfiles))
		normalized := make([]DestinationProfile, 0, len(s.DestinationProfiles))
		for _, p := range s.DestinationProfiles {
			id := strings.TrimSpace(p.ID)
			name := strings.TrimSpace(p.Name)
			if id == "" || name == "" || seenIDs[id] {
				continue
			}
			if len(name) > 64 {
				name = name[:64]
			}
			cleanPath := strings.TrimSpace(p.Path)
			if cleanPath != "" {
				cleanPath = filepath.Clean(cleanPath)
			}
			seenIDs[id] = true
			normalized = append(normalized, DestinationProfile{
				ID:               id,
				Name:             name,
				Path:             cleanPath,
				OrganizationRule: NormalizeOrganizationRule(p.OrganizationRule),
			})
		}
		s.DestinationProfiles = normalized
	}
	s.ActiveDestinationProfileID = strings.TrimSpace(s.ActiveDestinationProfileID)
	if s.ActiveDestinationProfileID != "" {
		found := false
		for _, p := range s.DestinationProfiles {
			if p.ID == s.ActiveDestinationProfileID {
				found = true
				break
			}
		}
		if !found {
			s.ActiveDestinationProfileID = ""
		}
	}

	return s
}

// NormalizeOrganizationRule validates a destination organization rule string,
// defaulting to OrgFlat ("flat").
func NormalizeOrganizationRule(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case OrgByDevice:
		return OrgByDevice
	case OrgByType:
		return OrgByType
	case OrgByDate:
		return OrgByDate
	default:
		return OrgFlat
	}
}

func normalizeBandwidthLimitBps(bps int64) int64 {
	if bps <= 0 {
		return 0
	}
	if bps < MinBandwidthLimitBps {
		return MinBandwidthLimitBps
	}
	if bps > MaxBandwidthLimitBps {
		return MaxBandwidthLimitBps
	}
	return bps
}

func normalizeSignalingURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "ws", "wss", "http", "https":
		return s
	default:
		return ""
	}
}

func normalizeICEList(urls []string, allowedSchemes ...string) []string {
	if len(urls) == 0 {
		return nil
	}
	out := make([]string, 0, len(urls))
	seen := make(map[string]bool, len(urls))
	for _, raw := range urls {
		s := strings.TrimSpace(raw)
		if s == "" || seen[s] {
			continue
		}
		lower := strings.ToLower(s)
		valid := false
		for _, sch := range allowedSchemes {
			if strings.HasPrefix(lower, sch) {
				valid = true
				break
			}
		}
		if !valid {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// migrateSettings migrates older configuration schemas to current schema.
func migrateSettings(old Settings) Settings {
	migrated := old
	if old.Version < 3 {
		if migrated.VisibilityMode == "" {
			migrated.VisibilityMode = VisibilityTrustedOnly
		}
		if migrated.VisibilityPreviousMode == "" {
			migrated.VisibilityPreviousMode = VisibilityTrustedOnly
		}
	}
	if old.Version < 4 {
		// NewStore seeds loaded from DefaultSettings(), so MinimizeToTray defaults to true
		// when upgrading from v3 unless explicitly saved false.
		if old.Version < 3 {
			migrated.MinimizeToTray = true
		}
	}
	if old.Version < 5 {
		if old.Version < 4 {
			migrated.NotificationsEnabled = true
			migrated.NotifyIncomingTransfers = true
			migrated.NotifyCompletedTransfers = true
			migrated.NotifyFailedTransfers = true
			migrated.NotifyQuickText = true
			migrated.NotifyPairingRequests = true
			migrated.NotifyGuestRequests = true
		}
	}
	if old.Version < 6 {
		if migrated.HistoryRetentionDays < 0 {
			migrated.HistoryRetentionDays = DefaultHistoryRetentionDays
		}
		if migrated.HistoryMaxRecords < 0 {
			migrated.HistoryMaxRecords = DefaultHistoryMaxRecords
		}
	}
	if old.Version < 9 && strings.TrimSpace(migrated.ConflictPolicy) == "" {
		migrated.ConflictPolicy = ConflictKeepBoth
	}
	if old.Version < 10 {
		if strings.TrimSpace(migrated.TransferConcurrencyMode) == "" {
			migrated.TransferConcurrencyMode = ConcurrencyAuto
		}
		if migrated.TransferConcurrency <= 0 {
			migrated.TransferConcurrency = DefaultStreams
		}
	}
	if old.Version < 11 && strings.TrimSpace(migrated.OrganizationRule) == "" {
		migrated.OrganizationRule = OrgFlat
	}
	migrated.Version = CurrentSchemaVersion
	return migrated
}

// Get returns a copy of the current settings.
func (s *Store) Get() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.current
}

// Save validates and atomically writes settings to disk.
func (s *Store) Save(settings Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	valid := ValidateAndNormalize(settings)
	valid.UpdatedAt = time.Now().UTC()

	if s.filePath != "" {
		data, err := json.MarshalIndent(valid, "", "  ")
		if err != nil {
			return fmt.Errorf("settings: failed to marshal: %w", err)
		}

		tmpPath := s.filePath + ".tmp"
		if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
			return fmt.Errorf("settings: failed to write temporary file: %w", err)
		}
		if err := os.Rename(tmpPath, s.filePath); err != nil {
			return fmt.Errorf("settings: failed to commit file: %w", err)
		}
	}

	s.current = valid
	return nil
}

// Reset restores settings to default values and commits to disk.
func (s *Store) Reset() (Settings, error) {
	defaults := DefaultSettings()
	if err := s.Save(defaults); err != nil {
		return Settings{}, err
	}
	return defaults, nil
}
