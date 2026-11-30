package media

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Manager handles strictly opt-in media estimation, background conversion into
// bounded temporary storage, and cleanup. Original files are NEVER modified.
type Manager struct {
	tempDir string
	caps    Capabilities

	mu        sync.Mutex
	tempFiles map[string]int64 // absTempPath -> byteSize
	totalTemp int64
}

// NewManager initializes a media Manager with bounded temporary storage under tempDir.
func NewManager(tempDir string) *Manager {
	if tempDir != "" {
		_ = os.MkdirAll(tempDir, 0o700)
		sweepOrphanedTemps(tempDir)
	}
	return &Manager{
		tempDir:   tempDir,
		caps:      ProbeCapabilities(),
		tempFiles: make(map[string]int64),
	}
}

// sweepOrphanedTemps removes converted copies left behind by a crash or forced
// shutdown. Only the app's dedicated media_tmp directory is swept; the random
// 12-hex prefix from allocTempPath identifies our own temp files, and any
// active copy from a still-running process is never touched across app restarts.
func sweepOrphanedTemps(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := e.Name()
		if len(name) < 14 || name[12] != '-' {
			continue
		}
		if _, err := hex.DecodeString(name[:12]); err != nil {
			continue
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}

// Capabilities returns the probed host image/HEIC/video capabilities.
func (m *Manager) Capabilities() Capabilities {
	return m.caps
}

// SetCapabilities allows tests to inject deterministic capabilities.
func (m *Manager) SetCapabilities(caps Capabilities) {
	m.mu.Lock()
	m.caps = caps
	m.mu.Unlock()
}

func (m *Manager) getCaps() Capabilities {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.caps
}

// EstimateFiles computes non-destructive size/format/resolution estimates and
// explicit quality/metadata warnings before any conversion or transfer occurs.
func (m *Manager) EstimateFiles(paths []string, rawPreset string) EstimateSummary {
	preset := NormalizePreset(rawPreset)
	caps := m.getCaps()
	summary := EstimateSummary{
		Preset: preset,
		Items:  make([]EstimateItem, 0, len(paths)),
	}

	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			continue
		}
		origSize := info.Size()
		kind, ext := ClassifyMediaKind(p)
		item := EstimateItem{
			InputPath:        p,
			FileName:         filepath.Base(p),
			Kind:             kind,
			Preset:           preset,
			OriginalBytes:    origSize,
			EstimatedBytes:   origSize,
			ReductionPercent: 0,
			OutputFormat:     strings.TrimPrefix(strings.ToUpper(ext), "."),
			OutputResolution: "Original",
			Supported:        true,
		}

		if preset == PresetOriginal {
			summary.Items = append(summary.Items, item)
			summary.TotalOriginalBytes += origSize
			summary.TotalEstimatedBytes += origSize
			continue
		}

		switch kind {
		case "image":
			if IsHEICExt(ext) {
				if !caps.SupportsHEIC {
					item.Supported = false
					item.LimitationReason = caps.HEICLimitationReason
				} else {
					item.OutputFormat = "JPEG"
					item.OutputResolution = "Original"
					if preset == PresetResize1920 {
						item.OutputResolution = "Max 1920px"
						item.EstimatedBytes = max(1, origSize*55/100)
					} else {
						item.EstimatedBytes = max(1, origSize*75/100)
					}
					item.QualityWarning = "Re-encoding to JPEG applies lossy compression."
					item.MetadataWarning = "EXIF/GPS metadata may be removed during conversion."
				}
			} else if preset == PresetSmallerJPEG || preset == PresetResize1920 || preset == PresetHEICToJPEG {
				if preset == PresetHEICToJPEG {
					// Already non-HEIC image; keep original unless user picked JPEG/Resize.
					item.OutputResolution = "Original"
				} else {
					item.OutputFormat = "JPEG"
					maxEdge := 0
					ratio := int64(55)
					item.OutputResolution = "Original dimensions"
					if preset == PresetResize1920 {
						maxEdge = 1920
						ratio = 35
						item.OutputResolution = "Max 1920px"
					}
					if w, h, _, ierr := inspectImageDimensions(p); ierr == nil {
						dw, dh := computeFitDimensions(w, h, maxEdge)
						item.OutputResolution = fmt.Sprintf("%dx%d", dw, dh)
					}
					if ext == ".jpg" || ext == ".jpeg" {
						ratio += 15
					}
					item.EstimatedBytes = min(origSize, max(1, origSize*ratio/100))
					item.QualityWarning = "Converting to smaller JPEG uses lossy compression (quality ~82–85)."
					item.MetadataWarning = "EXIF camera, orientation, and GPS metadata are stripped when re-encoding."
				}
			}

		case "video":
			if preset == PresetVideo1080p || preset == PresetVideo720p {
				if !caps.SupportsVideoOptimization {
					item.Supported = false
					item.LimitationReason = caps.VideoLimitationReason
				} else {
					item.OutputFormat = "MP4 (H.264/AAC)"
					if preset == PresetVideo1080p {
						item.OutputResolution = "Up to 1920x1080"
						item.EstimatedBytes = max(1, origSize*50/100)
					} else {
						item.OutputResolution = "Up to 1280x720"
						item.EstimatedBytes = max(1, origSize*32/100)
					}
					item.QualityWarning = "Video re-encoding applies lossy H.264 compression."
					item.MetadataWarning = "Container metadata (creation tags/GPS) is stripped during conversion."
				}
			}
		}

		if origSize > 0 && item.EstimatedBytes < origSize {
			item.ReductionPercent = float64(origSize-item.EstimatedBytes) * 100.0 / float64(origSize)
		}
		if item.QualityWarning != "" && summary.QualityWarning == "" {
			summary.QualityWarning = item.QualityWarning
		}
		if item.MetadataWarning != "" && summary.MetadataWarning == "" {
			summary.MetadataWarning = item.MetadataWarning
		}
		summary.Items = append(summary.Items, item)
		summary.TotalOriginalBytes += origSize
		summary.TotalEstimatedBytes += item.EstimatedBytes
	}

	if summary.TotalOriginalBytes > 0 && summary.TotalEstimatedBytes < summary.TotalOriginalBytes {
		summary.TotalReductionPercent = float64(summary.TotalOriginalBytes-summary.TotalEstimatedBytes) * 100.0 / float64(summary.TotalOriginalBytes)
	}
	return summary
}

// PrepareFile returns the path to share for origPath under preset.
// If preset == PresetOriginal, it returns origPath immediately with zero I/O
// or processing overhead. Otherwise it writes a converted copy in tempDir,
// never modifying origPath. If conversion fails or is unsupported, it retains
// origPath and populates LimitationReason.
func (m *Manager) PrepareFile(ctx context.Context, origPath, rawPreset string) (ConvertResult, error) {
	preset := NormalizePreset(rawPreset)
	info, err := os.Stat(origPath)
	if err != nil {
		return ConvertResult{}, err
	}
	origSize := info.Size()
	kind, ext := ClassifyMediaKind(origPath)

	res := ConvertResult{
		OriginalPath:     origPath,
		OutputPath:       origPath,
		OutputName:       filepath.Base(origPath),
		OriginalBytes:    origSize,
		OutputBytes:      origSize,
		OutputFormat:     strings.TrimPrefix(strings.ToUpper(ext), "."),
		OutputResolution: "Original",
		RetainedOriginal: true,
	}

	if preset == PresetOriginal {
		return res, nil
	}

	caps := m.getCaps()
	switch kind {
	case "image":
		if IsHEICExt(ext) {
			if preset != PresetHEICToJPEG && preset != PresetSmallerJPEG && preset != PresetResize1920 {
				return res, nil
			}
			if !caps.SupportsHEIC {
				res.LimitationReason = caps.HEICLimitationReason
				return res, nil
			}
			dstPath, err := m.allocTempPath(jpegOutputName(origPath))
			if err != nil {
				res.LimitationReason = err.Error()
				return res, nil
			}
			maxEdge := 0
			quality := 85
			if preset == PresetResize1920 {
				maxEdge = 1920
			} else if preset == PresetSmallerJPEG {
				quality = 82
			}
			if err := convertHEICToJPEG(ctx, caps, origPath, dstPath, maxEdge, quality); err != nil {
				res.LimitationReason = err.Error()
				return res, nil
			}
			return m.finalizeTempResult(res, dstPath, "JPEG", "Converted from HEIC",
				"Lossy JPEG conversion may slightly reduce fine image detail.",
				"EXIF and location metadata may be removed during conversion.")
		}

		if preset != PresetSmallerJPEG && preset != PresetResize1920 {
			return res, nil
		}
		dstPath, err := m.allocTempPath(jpegOutputName(origPath))
		if err != nil {
			res.LimitationReason = err.Error()
			return res, nil
		}
		maxEdge := 0
		quality := 82
		if preset == PresetResize1920 {
			maxEdge = 1920
			quality = 85
		}
		outW, outH, err := convertStandardImageToJPEG(ctx, origPath, dstPath, maxEdge, quality)
		if err != nil {
			res.LimitationReason = err.Error()
			return res, nil
		}
		return m.finalizeTempResult(res, dstPath, "JPEG", fmt.Sprintf("%dx%d", outW, outH),
			"Lossy JPEG compression applied.",
			"EXIF camera and GPS metadata were removed during conversion.")

	case "video":
		if preset != PresetVideo1080p && preset != PresetVideo720p {
			return res, nil
		}
		if !caps.SupportsVideoOptimization {
			res.LimitationReason = caps.VideoLimitationReason
			return res, nil
		}
		dstPath, err := m.allocTempPath(mp4OutputName(origPath))
		if err != nil {
			res.LimitationReason = err.Error()
			return res, nil
		}
		resolution, err := convertVideoWithFFmpeg(ctx, caps, origPath, dstPath, preset)
		if err != nil {
			res.LimitationReason = err.Error()
			return res, nil
		}
		return m.finalizeTempResult(res, dstPath, "MP4 (H.264/AAC)", resolution,
			"Lossy H.264 video compression applied.",
			"Container tags and location metadata were stripped during conversion.")
	}

	return res, nil
}

func (m *Manager) allocTempPath(fileName string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.totalTemp >= MaxTempStorageBytes {
		return "", ErrTempQuotaExceeded
	}
	dir := m.tempDir
	if dir == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	return filepath.Join(dir, hex.EncodeToString(rnd[:])+"-"+filepath.Base(fileName)), nil
}

func (m *Manager) finalizeTempResult(res ConvertResult, dstPath, format, resolution, qWarn, mWarn string) (ConvertResult, error) {
	st, err := os.Stat(dstPath)
	if err != nil {
		_ = os.Remove(dstPath)
		return res, nil
	}
	size := st.Size()

	m.mu.Lock()
	if m.totalTemp+size > MaxTempStorageBytes {
		m.mu.Unlock()
		_ = os.Remove(dstPath)
		res.LimitationReason = ErrTempQuotaExceeded.Error()
		return res, nil
	}
	m.tempFiles[dstPath] = size
	m.totalTemp += size
	m.mu.Unlock()

	res.OutputPath = dstPath
	res.OutputName = filepath.Base(dstPath)
	res.OutputBytes = size
	res.OutputFormat = format
	res.OutputResolution = resolution
	res.RetainedOriginal = false
	res.IsTempCopy = true
	res.QualityWarning = qWarn
	res.MetadataWarning = mWarn
	if res.OriginalBytes > 0 && size < res.OriginalBytes {
		res.ReductionPercent = float64(res.OriginalBytes-size) * 100.0 / float64(res.OriginalBytes)
	}
	return res, nil
}

// RemoveTempFile deletes a tracked converted copy and reclaims temp budget.
func (m *Manager) RemoveTempFile(path string) {
	if m == nil || path == "" {
		return
	}
	m.mu.Lock()
	sz, ok := m.tempFiles[path]
	if ok {
		delete(m.tempFiles, path)
		m.totalTemp -= sz
		if m.totalTemp < 0 {
			m.totalTemp = 0
		}
	}
	m.mu.Unlock()
	if ok {
		_ = os.Remove(path)
	}
}

// Cleanup deletes all tracked temporary converted media files.
func (m *Manager) Cleanup() {
	if m == nil {
		return
	}
	m.mu.Lock()
	paths := make([]string, 0, len(m.tempFiles))
	for p := range m.tempFiles {
		paths = append(paths, p)
	}
	m.tempFiles = make(map[string]int64)
	m.totalTemp = 0
	m.mu.Unlock()
	for _, p := range paths {
		_ = os.Remove(p)
	}
}

// TempUsageBytes returns total active temporary converted storage bytes.
func (m *Manager) TempUsageBytes() int64 {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.totalTemp
}
