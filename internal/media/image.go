package media

import (
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	_ "golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

func inspectImageDimensions(path string) (w, h int, format string, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0, "", err
	}
	if info.Size() > MaxImageInputBytes {
		return 0, 0, "", ErrImageTooLarge
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, "", err
	}
	defer f.Close()

	cfg, fmtName, err := image.DecodeConfig(f)
	if err != nil {
		return 0, 0, "", err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > MaxImageDimension || cfg.Height > MaxImageDimension {
		return 0, 0, "", ErrImageTooLarge
	}
	if int64(cfg.Width)*int64(cfg.Height) > MaxImagePixels {
		return 0, 0, "", ErrImageTooLarge
	}
	return cfg.Width, cfg.Height, fmtName, nil
}

func computeFitDimensions(srcW, srcH, maxEdge int) (dstW, dstH int) {
	if maxEdge <= 0 || (srcW <= maxEdge && srcH <= maxEdge) {
		return srcW, srcH
	}
	if srcW >= srcH {
		dstW = maxEdge
		dstH = max(1, (srcH*maxEdge)/srcW)
		return dstW, dstH
	}
	dstH = maxEdge
	dstW = max(1, (srcW*maxEdge)/srcH)
	return dstW, dstH
}

func convertStandardImageToJPEG(ctx context.Context, srcPath, dstPath string, maxEdge, quality int) (outW, outH int, err error) {
	if ctx.Err() != nil {
		return 0, 0, ctx.Err()
	}
	srcW, srcH, _, err := inspectImageDimensions(srcPath)
	if err != nil {
		return 0, 0, err
	}

	f, err := os.Open(srcPath)
	if err != nil {
		return 0, 0, err
	}
	srcImg, _, err := image.Decode(f)
	_ = f.Close()
	if err != nil {
		return 0, 0, err
	}
	if ctx.Err() != nil {
		return 0, 0, ctx.Err()
	}

	dstW, dstH := computeFitDimensions(srcW, srcH, maxEdge)
	var outImg image.Image = srcImg
	if dstW != srcW || dstH != srcH {
		dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
		draw.CatmullRom.Scale(dst, dst.Bounds(), srcImg, srcImg.Bounds(), draw.Over, nil)
		outImg = dst
	}

	if quality <= 0 || quality > 100 {
		quality = 82
	}
	outFile, err := os.OpenFile(dstPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, 0, err
	}
	encErr := jpeg.Encode(outFile, outImg, &jpeg.Options{Quality: quality})
	closeErr := outFile.Close()
	if encErr != nil {
		_ = os.Remove(dstPath)
		return 0, 0, encErr
	}
	if closeErr != nil {
		_ = os.Remove(dstPath)
		return 0, 0, closeErr
	}
	return dstW, dstH, nil
}

func convertHEICToJPEG(ctx context.Context, caps Capabilities, srcPath, dstPath string, maxEdge, quality int) error {
	if !caps.SupportsHEIC {
		return ErrUnsupportedFormat
	}
	if quality <= 0 || quality > 100 {
		quality = 85
	}

	if caps.HasSips && runtime.GOOS == "darwin" {
		args := []string{"-s", "format", "jpeg", "-s", "formatOptions", fmt.Sprintf("%d", quality)}
		if maxEdge > 0 {
			args = append(args, "-Z", fmt.Sprintf("%d", maxEdge))
		}
		args = append(args, srcPath, "--out", dstPath)
		cmd := exec.CommandContext(ctx, "sips", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			_ = os.Remove(dstPath)
			return fmt.Errorf("media: sips HEIC conversion failed: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	}

	if caps.HasImageMagick {
		bin := "magick"
		if _, err := exec.LookPath(bin); err != nil {
			bin = "convert"
		}
		args := []string{srcPath, "-auto-orient", "-strip", "-quality", fmt.Sprintf("%d", quality)}
		if maxEdge > 0 {
			args = append(args, "-resize", fmt.Sprintf("%dx%d>", maxEdge, maxEdge))
		}
		args = append(args, dstPath)
		cmd := exec.CommandContext(ctx, bin, args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			_ = os.Remove(dstPath)
			return fmt.Errorf("media: ImageMagick HEIC conversion failed: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	}

	if caps.HasFFmpeg && caps.FFmpegPath != "" {
		args := []string{"-y", "-i", srcPath, "-frames:v", "1"}
		if maxEdge > 0 {
			args = append(args, "-vf", fmt.Sprintf("scale='min(%d,iw)':'min(%d,ih)':force_original_aspect_ratio=decrease", maxEdge, maxEdge))
		}
		args = append(args, "-q:v", "3", dstPath)
		cmd := exec.CommandContext(ctx, caps.FFmpegPath, args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			_ = os.Remove(dstPath)
			return fmt.Errorf("media: ffmpeg HEIC conversion failed: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	}

	return errors.New("media: no HEIC converter available")
}

func jpegOutputName(origPath string) string {
	base := filepath.Base(origPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		stem = "image"
	}
	return stem + ".jpg"
}
