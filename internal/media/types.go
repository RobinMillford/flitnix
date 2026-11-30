package media

import (
	"errors"
	"strings"
)

const (
	PresetOriginal    = "original"
	PresetSmallerJPEG = "smaller_jpeg"
	PresetResize1920  = "resize_1920"
	PresetHEICToJPEG  = "heic_to_jpeg"
	PresetVideo1080p  = "video_1080p"
	PresetVideo720p   = "video_720p"

	MaxImageDimension   = 16384
	MaxImagePixels      = 100_000_000
	MaxImageInputBytes  = 100 * 1024 * 1024
	MaxTempStorageBytes = 1024 * 1024 * 1024 // 1 GiB bounded temporary storage
)

var (
	ErrUnsupportedFormat = errors.New("media: format cannot be processed safely on this host")
	ErrTempQuotaExceeded = errors.New("media: temporary conversion storage budget exceeded")
	ErrImageTooLarge     = errors.New("media: image dimensions or file size exceed safe processing bounds")
)

// NormalizePreset validates and normalizes a media optimization preset,
// strictly defaulting to PresetOriginal.
func NormalizePreset(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case PresetSmallerJPEG:
		return PresetSmallerJPEG
	case PresetResize1920:
		return PresetResize1920
	case PresetHEICToJPEG:
		return PresetHEICToJPEG
	case PresetVideo1080p:
		return PresetVideo1080p
	case PresetVideo720p:
		return PresetVideo720p
	default:
		return PresetOriginal
	}
}

// Capabilities describes real host support for optional media conversion.
type Capabilities struct {
	HasFFmpeg                 bool   `json:"hasFfmpeg"`
	FFmpegPath                string `json:"ffmpegPath,omitempty"`
	HasImageMagick            bool   `json:"hasImageMagick"`
	HasSips                   bool   `json:"hasSips"`
	SupportsImageCompression  bool   `json:"supportsImageCompression"`
	SupportsHEIC              bool   `json:"supportsHeic"`
	HEICLimitationReason      string `json:"heicLimitationReason,omitempty"`
	SupportsVideoOptimization bool   `json:"supportsVideoOptimization"`
	VideoLimitationReason     string `json:"videoLimitationReason,omitempty"`
}

// EstimateItem describes expected output format, resolution, size savings,
// quality/metadata warnings, and host support for one selected file.
type EstimateItem struct {
	InputPath        string  `json:"inputPath"`
	FileName         string  `json:"fileName"`
	Kind             string  `json:"kind"` // "image", "video", "other"
	Preset           string  `json:"preset"`
	OriginalBytes    int64   `json:"originalBytes"`
	EstimatedBytes   int64   `json:"estimatedBytes"`
	ReductionPercent float64 `json:"reductionPercent"`
	OutputFormat     string  `json:"outputFormat"`
	OutputResolution string  `json:"outputResolution"`
	QualityWarning   string  `json:"qualityWarning,omitempty"`
	MetadataWarning  string  `json:"metadataWarning,omitempty"`
	Supported        bool    `json:"supported"`
	LimitationReason string  `json:"limitationReason,omitempty"`
}

// EstimateSummary aggregates estimates across a selection of files.
type EstimateSummary struct {
	Preset                string         `json:"preset"`
	TotalOriginalBytes    int64          `json:"totalOriginalBytes"`
	TotalEstimatedBytes   int64          `json:"totalEstimatedBytes"`
	TotalReductionPercent float64        `json:"totalReductionPercent"`
	QualityWarning        string         `json:"qualityWarning,omitempty"`
	MetadataWarning       string         `json:"metadataWarning,omitempty"`
	Items                 []EstimateItem `json:"items"`
}

// ConvertResult describes the result of preparing one file for sharing.
// When PresetOriginal is used or conversion is unsupported, OutputPath equals
// OriginalPath and RetainedOriginal is true.
type ConvertResult struct {
	OriginalPath     string  `json:"originalPath"`
	OutputPath       string  `json:"outputPath"`
	OutputName       string  `json:"outputName"`
	OriginalBytes    int64   `json:"originalBytes"`
	OutputBytes      int64   `json:"outputBytes"`
	ReductionPercent float64 `json:"reductionPercent"`
	OutputFormat     string  `json:"outputFormat"`
	OutputResolution string  `json:"outputResolution"`
	RetainedOriginal bool    `json:"retainedOriginal"`
	IsTempCopy       bool    `json:"isTempCopy"`
	LimitationReason string  `json:"limitationReason,omitempty"`
	QualityWarning   string  `json:"qualityWarning,omitempty"`
	MetadataWarning  string  `json:"metadataWarning,omitempty"`
}
