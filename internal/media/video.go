package media

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func mp4OutputName(origPath string) string {
	base := filepath.Base(origPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		stem = "video"
	}
	return stem + "-share.mp4"
}

func convertVideoWithFFmpeg(ctx context.Context, caps Capabilities, srcPath, dstPath, preset string) (resolution string, err error) {
	if !caps.SupportsVideoOptimization || caps.FFmpegPath == "" {
		return "", ErrUnsupportedFormat
	}

	maxW, maxH := 1920, 1080
	crf := "23"
	resolution = "Up to 1080p (H.264/AAC)"
	if preset == PresetVideo720p {
		maxW, maxH = 1280, 720
		crf = "26"
		resolution = "Up to 720p (H.264/AAC)"
	}

	// Scale down only if larger than target, keeping aspect ratio and forcing even dimensions for yuv420p.
	scaleFilter := fmt.Sprintf(
		"scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease,scale=trunc(iw/2)*2:trunc(ih/2)*2",
		maxW, maxH,
	)

	args := []string{
		"-y",
		"-hide_banner",
		"-loglevel", "error",
		"-i", srcPath,
		"-map_metadata", "-1",
		"-vf", scaleFilter,
		"-c:v", "libx264",
		"-preset", "fast",
		"-crf", crf,
		"-pix_fmt", "yuv420p",
		"-c:a", "aac",
		"-b:a", "128k",
		"-movflags", "+faststart",
		dstPath,
	}

	cmd := exec.CommandContext(ctx, caps.FFmpegPath, args...)
	if out, runErr := cmd.CombinedOutput(); runErr != nil {
		_ = os.Remove(dstPath)
		return "", fmt.Errorf("media: ffmpeg video conversion failed: %w (%s)", runErr, strings.TrimSpace(string(out)))
	}
	return resolution, nil
}
