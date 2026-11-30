package main

import (
	"context"
	"crypto/sha256"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/itsyamin/flitnix/internal/media"
)

func TestAppMediaOptimizationConsentAndCleanup(t *testing.T) {
	app := newIsolatedApp(t)
	t.Cleanup(func() { app.shutdown(context.Background()) })
	app.startup(context.Background())

	imgPath := filepath.Join(t.TempDir(), "sample.png")
	img := image.NewRGBA(image.Rect(0, 0, 640, 480))
	for y := 0; y < 480; y++ {
		for x := 0; x < 640; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 120, A: 255})
		}
	}
	f, err := os.Create(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = png.Encode(f, img)
	_ = f.Close()
	origBytes, _ := os.ReadFile(imgPath)
	origSum := sha256.Sum256(origBytes)

	// 1. Original Quality must share the exact original path with zero temp copies.
	origViews, err := app.ShareFilesWithOptimization([]string{imgPath}, media.PresetOriginal)
	if err != nil || len(origViews) != 1 {
		t.Fatalf("ShareFilesWithOptimization(original) failed: %+v err=%v", origViews, err)
	}
	if app.mediaMgr.TempUsageBytes() != 0 {
		t.Fatalf("expected 0 temp storage bytes when PresetOriginal is used")
	}
	_ = app.RevokeSharedSource(origViews[0].ID)

	// 2. Opt-in Smaller JPEG creates temp copy, preserves original, and cleans up on revoke.
	est := app.EstimateMediaOptimization([]string{imgPath}, media.PresetSmallerJPEG)
	if len(est.Items) != 1 || est.Items[0].OutputFormat != "JPEG" {
		t.Fatalf("unexpected estimate: %+v", est)
	}
	optViews, err := app.ShareFilesWithOptimization([]string{imgPath}, media.PresetSmallerJPEG)
	if err != nil || len(optViews) != 1 {
		t.Fatalf("ShareFilesWithOptimization(smaller_jpeg) failed: %+v err=%v", optViews, err)
	}
	if app.mediaMgr.TempUsageBytes() == 0 {
		t.Fatalf("expected temp storage tracked for converted JPEG")
	}

	// Revoking source must clean up the temporary file immediately.
	if err := app.RevokeSharedSource(optViews[0].ID); err != nil {
		t.Fatalf("RevokeSharedSource: %v", err)
	}
	if app.mediaMgr.TempUsageBytes() != 0 {
		t.Fatalf("expected temp storage cleaned up after RevokeSharedSource, got %d", app.mediaMgr.TempUsageBytes())
	}

	// Original file remains byte-identical.
	afterBytes, _ := os.ReadFile(imgPath)
	if sha256.Sum256(afterBytes) != origSum {
		t.Fatalf("original file was modified")
	}
}
