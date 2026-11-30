package media

import (
	"context"
	"crypto/sha256"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func createTestPNG(t *testing.T, path string, w, h int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x * 7) & 0xff),
				G: uint8((y * 11) & 0xff),
				B: uint8(((x + y) * 3) & 0xff),
				A: 255,
			})
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func fileSHA(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func TestOriginalQualityIsDefaultAndByteIdentical(t *testing.T) {
	if NormalizePreset("") != PresetOriginal || NormalizePreset("unknown") != PresetOriginal {
		t.Fatalf("expected NormalizePreset default to be original")
	}

	tmp := t.TempDir()
	src := filepath.Join(tmp, "photo.png")
	createTestPNG(t, src, 400, 300)
	origSum := fileSHA(t, src)

	mgr := NewManager(filepath.Join(tmp, "media_tmp"))
	defer mgr.Cleanup()

	res, err := mgr.PrepareFile(context.Background(), src, PresetOriginal)
	if err != nil {
		t.Fatal(err)
	}
	if res.OutputPath != src || !res.RetainedOriginal || res.IsTempCopy {
		t.Fatalf("Original Quality must return original path directly with zero temp copy: %+v", res)
	}
	if mgr.TempUsageBytes() != 0 {
		t.Fatalf("expected 0 temp bytes for Original Quality, got %d", mgr.TempUsageBytes())
	}
	if got := fileSHA(t, res.OutputPath); got != origSum {
		t.Fatalf("original file bytes modified")
	}
}

func TestImageConversionResizeAndCleanup(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "large.png")
	createTestPNG(t, src, 2400, 1200)
	origSum := fileSHA(t, src)

	mgr := NewManager(filepath.Join(tmp, "media_tmp"))

	est := mgr.EstimateFiles([]string{src}, PresetResize1920)
	if len(est.Items) != 1 || est.Items[0].OutputFormat != "JPEG" || est.Items[0].OutputResolution != "1920x960" {
		t.Fatalf("unexpected image estimate: %+v", est)
	}
	if est.QualityWarning == "" || est.MetadataWarning == "" {
		t.Fatalf("expected quality and metadata warnings on estimate: %+v", est)
	}

	res, err := mgr.PrepareFile(context.Background(), src, PresetResize1920)
	if err != nil {
		t.Fatal(err)
	}
	if res.RetainedOriginal || !res.IsTempCopy || res.OutputPath == src {
		t.Fatalf("expected temporary converted JPEG copy, got %+v", res)
	}
	if res.OutputResolution != "1920x960" || res.OutputFormat != "JPEG" {
		t.Fatalf("unexpected converted metadata: %+v", res)
	}

	// Verify converted file is valid JPEG of exact dimensions 1920x960.
	f, err := os.Open(res.OutputPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jpeg.DecodeConfig(f)
	_ = f.Close()
	if err != nil {
		t.Fatalf("converted output is not valid JPEG: %v", err)
	}
	if cfg.Width != 1920 || cfg.Height != 960 {
		t.Fatalf("expected 1920x960 JPEG, got %dx%d", cfg.Width, cfg.Height)
	}

	// Verify original untouched.
	if fileSHA(t, src) != origSum {
		t.Fatalf("original file was modified")
	}

	// Cleanup must delete temp file and reclaim temp usage.
	if mgr.TempUsageBytes() == 0 {
		t.Fatalf("expected non-zero temp usage before cleanup")
	}
	mgr.Cleanup()
	if mgr.TempUsageBytes() != 0 {
		t.Fatalf("expected 0 temp usage after cleanup")
	}
	if _, err := os.Stat(res.OutputPath); !os.IsNotExist(err) {
		t.Fatalf("expected temp file %s to be deleted on cleanup", res.OutputPath)
	}
}

func TestUnsupportedHEICRetainsOriginalWithExplanation(t *testing.T) {
	tmp := t.TempDir()
	heicPath := filepath.Join(tmp, "IMG_001.heic")
	if err := os.WriteFile(heicPath, []byte("not-real-heic"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(filepath.Join(tmp, "media_tmp"))
	mgr.SetCapabilities(Capabilities{
		SupportsImageCompression: true,
		SupportsHEIC:             false,
		HEICLimitationReason:     "HEIC conversion unavailable on test host",
	})

	est := mgr.EstimateFiles([]string{heicPath}, PresetHEICToJPEG)
	if len(est.Items) != 1 || est.Items[0].Supported || est.Items[0].LimitationReason == "" {
		t.Fatalf("expected unsupported HEIC estimate with limitation explanation, got %+v", est)
	}

	res, err := mgr.PrepareFile(context.Background(), heicPath, PresetHEICToJPEG)
	if err != nil {
		t.Fatal(err)
	}
	if !res.RetainedOriginal || res.OutputPath != heicPath || res.LimitationReason == "" {
		t.Fatalf("expected original retained with explanation, got %+v", res)
	}
}

func TestVideoConversionAndCancellation(t *testing.T) {
	tmp := t.TempDir()
	fakeVid := filepath.Join(tmp, "clip.mp4")

	// First test unsupported video capability retains original safely.
	_ = os.WriteFile(fakeVid, []byte("dummy-video"), 0o644)
	mgrNoFF := NewManager(filepath.Join(tmp, "media_tmp_no"))
	mgrNoFF.SetCapabilities(Capabilities{
		SupportsImageCompression:  true,
		SupportsVideoOptimization: false,
		VideoLimitationReason:     "FFmpeg missing",
	})
	estNo := mgrNoFF.EstimateFiles([]string{fakeVid}, PresetVideo1080p)
	if len(estNo.Items) != 1 || estNo.Items[0].Supported || estNo.Items[0].LimitationReason == "" {
		t.Fatalf("expected unsupported video estimate, got %+v", estNo)
	}
	resNo, err := mgrNoFF.PrepareFile(context.Background(), fakeVid, PresetVideo1080p)
	if err != nil || !resNo.RetainedOriginal || resNo.OutputPath != fakeVid {
		t.Fatalf("expected original video retained when ffmpeg absent: %+v err=%v", resNo, err)
	}

	// If real ffmpeg is installed on host, test real video transcoding + cancellation + cleanup.
	ffPath, err := exec.LookPath("ffmpeg")
	if err != nil || ffPath == "" {
		t.Skip("ffmpeg not installed; skipping real video transcode test")
	}

	realVid := filepath.Join(tmp, "sample_1080p.mp4")
	genCmd := exec.Command(ffPath, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=duration=1:size=1920x1080:rate=15",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", realVid)
	if out, gerr := genCmd.CombinedOutput(); gerr != nil {
		t.Skipf("ffmpeg testsrc unavailable (%v: %s)", gerr, string(out))
	}
	origSum := fileSHA(t, realVid)

	mgr := NewManager(filepath.Join(tmp, "media_tmp"))
	defer mgr.Cleanup()

	res, err := mgr.PrepareFile(context.Background(), realVid, PresetVideo720p)
	if err != nil {
		t.Fatal(err)
	}
	if res.RetainedOriginal || !res.IsTempCopy || res.OutputPath == realVid {
		t.Fatalf("expected converted 720p video copy, got %+v", res)
	}
	if fileSHA(t, realVid) != origSum {
		t.Fatalf("original video file was modified")
	}

	// Verify canceled context cleans up cleanly and retains original.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	resCanceled, err := mgr.PrepareFile(cctx, realVid, PresetVideo1080p)
	if err != nil || !resCanceled.RetainedOriginal {
		t.Fatalf("expected canceled video conversion to retain original safely, got %+v err=%v", resCanceled, err)
	}
}
