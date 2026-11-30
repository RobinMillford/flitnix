package media

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// ProbeCapabilities inspects real host tools without shelling out or mocking support.
func ProbeCapabilities() Capabilities {
	caps := Capabilities{
		SupportsImageCompression: true, // pure Go image/jpeg, png, gif, webp, bmp, tiff
	}

	if ff, err := exec.LookPath("ffmpeg"); err == nil && ff != "" {
		caps.HasFFmpeg = true
		caps.FFmpegPath = ff
		caps.SupportsVideoOptimization = true
	} else {
		caps.VideoLimitationReason = "FFmpeg is not installed on PATH; video files will be shared in Original Quality."
	}

	if mg, err := exec.LookPath("magick"); err == nil && mg != "" {
		caps.HasImageMagick = true
	} else if conv, err := exec.LookPath("convert"); err == nil && conv != "" {
		caps.HasImageMagick = true
	}

	if runtime.GOOS == "darwin" {
		if sp, err := exec.LookPath("sips"); err == nil && sp != "" {
			caps.HasSips = true
		}
	}

	if caps.HasSips || caps.HasImageMagick || caps.HasFFmpeg {
		caps.SupportsHEIC = true
	} else {
		caps.HEICLimitationReason = "HEIC conversion requires macOS sips, ImageMagick, or FFmpeg; original HEIC files will be retained."
	}

	return caps
}

// ClassifyMediaKind categorizes a file path by extension as "image", "video", or "other".
func ClassifyMediaKind(path string) (kind string, ext string) {
	ext = strings.ToLower(filepath.Ext(strings.TrimSpace(path)))
	switch ext {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".tif", ".tiff", ".heic", ".heif":
		return "image", ext
	case ".mp4", ".mov", ".m4v", ".mkv", ".avi", ".webm", ".3gp":
		return "video", ext
	default:
		return "other", ext
	}
}

func IsHEICExt(ext string) bool {
	ext = strings.ToLower(ext)
	return ext == ".heic" || ext == ".heif"
}
