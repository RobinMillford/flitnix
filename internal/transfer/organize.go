package transfer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/itsyamin/flitnix/internal/secfile"
)

// OrganizationRule controls optional destination subfolder placement (G25).
type OrganizationRule string

const (
	OrgFlat     OrganizationRule = "flat"
	OrgByDevice OrganizationRule = "by_device"
	OrgByType   OrganizationRule = "by_type"
	OrgByDate   OrganizationRule = "by_date"
)

// NormalizeOrganizationRule maps arbitrary strings to a valid OrganizationRule,
// defaulting to OrgFlat ("flat") for zero-overhead default transfers.
func NormalizeOrganizationRule(raw string) OrganizationRule {
	switch OrganizationRule(strings.ToLower(strings.TrimSpace(raw))) {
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

// OrganizationSubdir resolves a safe, single-component subdirectory name
// inside the receive root for rule, returning "" for OrgFlat.
func OrganizationSubdir(rule OrganizationRule, filename, deviceName string, lastModMs int64, now time.Time) string {
	switch NormalizeOrganizationRule(string(rule)) {
	case OrgFlat:
		return ""
	case OrgByDevice:
		clean := strings.TrimSpace(deviceName)
		if clean == "" {
			return "Unknown Device"
		}
		sanitized, err := SanitizeName(clean)
		if err != nil {
			return "Unknown Device"
		}
		return sanitized
	case OrgByType:
		return classifyTypeFolder(filename)
	case OrgByDate:
		t := now
		if t.IsZero() {
			t = time.Now()
		}
		// Only use sender lastModifiedMs when plausible (2000..2100 UTC).
		if lastModMs > 946684800000 && lastModMs < 4102444800000 {
			t = time.UnixMilli(lastModMs)
		}
		return t.UTC().Format("2006-01")
	default:
		return ""
	}
}

func classifyTypeFolder(filename string) string {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif", ".heic", ".heif", ".avif", ".bmp", ".tiff", ".tif", ".dng", ".raw", ".svg":
		return "Images"
	case ".mp4", ".mov", ".mkv", ".webm", ".avi", ".m4v", ".3gp", ".wmv", ".flv":
		return "Videos"
	case ".mp3", ".wav", ".flac", ".aac", ".ogg", ".m4a", ".opus", ".wma":
		return "Audio"
	case ".pdf", ".txt", ".md", ".csv", ".json", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".rtf", ".odt", ".ods", ".odp":
		return "Documents"
	case ".zip", ".tar", ".gz", ".bz2", ".xz", ".7z", ".rar", ".tgz":
		return "Archives"
	default:
		return "Other"
	}
}

// OpenPartOrganized creates a temporary part file directly inside the target
// organization subdirectory (or receive root when orgSubdir == "") so publication
// is an atomic rename/hard-link without post-transfer copying.
func (s *Store) OpenPartOrganized(orgSubdir, name string) (*PartFile, error) {
	if orgSubdir == "" {
		return s.OpenPart(name)
	}
	safeSubdir, err := SanitizeName(orgSubdir)
	if err != nil {
		return nil, err
	}
	if name == "" || filepath.Base(name) != name || name == "." || name == ".." {
		return nil, fmt.Errorf("%w: %q is not a bare base name", ErrInvalidFilename, name)
	}
	if isWindowsReservedComponent(name) {
		return nil, fmt.Errorf("%w: %q uses a reserved Windows device name", ErrInvalidFilename, name)
	}
	if strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return nil, fmt.Errorf("%w: %q ends with a space or dot", ErrInvalidFilename, name)
	}
	if err := s.ensureDir(); err != nil {
		return nil, err
	}
	dir := filepath.Join(s.Dir(), safeSubdir)
	if !s.withinDir(dir) {
		return nil, errors.New("transfer: refusing organization path outside receive directory")
	}
	if err := s.ensureNoSymlinkParents(dir); err != nil {
		return nil, err
	}
	if err := s.prepareDir(dir, dirPerm); err != nil {
		return nil, err
	}
	if err := s.ensureNoSymlinkParents(dir); err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 64; attempt++ {
		suffix, err := randHex(4)
		if err != nil {
			return nil, err
		}
		path := filepath.Join(dir, name+partSuffixMarker+suffix)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, filePerm)
		if err != nil {
			if os.IsExist(err) {
				continue
			}
			if IsNoSpaceError(err) {
				return nil, fmt.Errorf("%w: %v", ErrInsufficientStorage, err)
			}
			return nil, fmt.Errorf("transfer: cannot create temporary organized file in %s: %w", dir, err)
		}
		if err := s.protectPartFile(f, path); err != nil {
			return nil, err
		}
		return &PartFile{store: s, f: f, path: path, name: name, finalDir: dir}, nil
	}
	return nil, errors.New("transfer: could not allocate a unique temporary organized file after 64 attempts")
}

// SplitOrganizedRoot separates a durable folder root that may include one
// organization subdirectory prefix (for example "Phone/ProjectBundle") into
// its two validated components. Storage callers that receive an already
// resolved root must use this instead of sanitizing the whole value as a
// single name, which would reject the separator.
func SplitOrganizedRoot(root string) (orgSubdir, folderRoot string, err error) {
	clean := strings.Trim(filepath.ToSlash(root), "/")
	if clean == "" {
		return "", "", ErrInvalidRelativePath
	}
	parts := strings.SplitN(clean, "/", 2)
	if len(parts) == 1 {
		folderRoot, err = sanitizeRootName(parts[0])
		return "", folderRoot, err
	}
	orgSubdir, err = SanitizeName(parts[0])
	if err != nil {
		return "", "", err
	}
	folderRoot, err = sanitizeRootName(parts[1])
	if err != nil {
		return "", "", err
	}
	return orgSubdir, folderRoot, nil
}

// AllocateFolderRootOrganized reserves a collision-safe folder root inside an
// optional sanitized organization subdirectory (e.g. DeviceName/Photos).
func (s *Store) AllocateFolderRootOrganized(orgSubdir, raw string) (string, error) {
	if orgSubdir == "" {
		return s.AllocateFolderRoot(raw)
	}
	safeSubdir, err := SanitizeName(orgSubdir)
	if err != nil {
		return "", err
	}
	root, err := sanitizeRootName(raw)
	if err != nil {
		return "", err
	}
	if err := s.ensureDir(); err != nil {
		return "", err
	}
	parent := filepath.Join(s.Dir(), safeSubdir)
	if !s.withinDir(parent) {
		return "", errors.New("transfer: refusing folder organization path outside receive directory")
	}
	if err := s.ensureNoSymlinkParents(parent); err != nil {
		return "", err
	}
	if err := s.prepareDir(parent, dirPerm); err != nil {
		return "", err
	}
	if err := s.ensureNoSymlinkParents(parent); err != nil {
		return "", err
	}
	for n := 0; n < commitVariants; n++ {
		candidate := variantName(root, n)
		path := filepath.Join(parent, candidate)
		if !s.withinDir(path) {
			return "", errors.New("transfer: refusing folder root outside receive directory")
		}
		if err := os.Mkdir(path, dirPerm); err == nil {
			if perr := secfile.ProtectDir(path); perr != nil {
				_ = os.Remove(path)
				return "", fmt.Errorf("transfer: secure folder root: %w", perr)
			}
			return filepath.ToSlash(filepath.Join(safeSubdir, candidate)), nil
		} else if os.IsExist(err) {
			continue
		} else {
			return "", fmt.Errorf("transfer: creating organized folder root: %w", err)
		}
	}
	return "", fmt.Errorf("transfer: could not allocate an organized folder root for %q", root)
}

// OpenPartPathOrganized opens a part file under a root (which may include one
// optional sanitized organization subdir prefix) and relative path.
func (s *Store) OpenPartPathOrganized(root, relativePath string) (*PartFile, error) {
	cleanRoot := strings.Trim(filepath.ToSlash(root), "/")
	if !strings.Contains(cleanRoot, "/") {
		return s.OpenPartPath(root, relativePath)
	}
	parts := strings.SplitN(cleanRoot, "/", 2)
	if len(parts) != 2 {
		return nil, ErrInvalidRelativePath
	}
	safeSubdir, err := SanitizeName(parts[0])
	if err != nil {
		return nil, err
	}
	safeFolder, err := sanitizeRootName(parts[1])
	if err != nil {
		return nil, err
	}
	combinedRel := filepath.ToSlash(filepath.Join(safeFolder, filepath.FromSlash(relativePath)))
	return s.OpenPartPath(safeSubdir, combinedRel)
}
