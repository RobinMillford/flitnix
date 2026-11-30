package transfer

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"
)

func TestBandwidthControllerUnlimitedBypassZeroOverhead(t *testing.T) {
	bc := NewBandwidthController(0, 0)
	if bc.UploadLimitBps() != 0 || bc.DownloadLimitBps() != 0 {
		t.Fatalf("expected unlimited limits by default")
	}
	rawR := io.NopCloser(bytes.NewReader([]byte("hello")))
	if wrapped := bc.WrapUploadReader(context.Background(), rawR); wrapped != rawR {
		t.Fatal("expected WrapUploadReader to return raw reader unmodified when unlimited")
	}
	var rawW bytes.Buffer
	if wrapped := bc.WrapDownloadWriter(context.Background(), &rawW); wrapped != io.Writer(&rawW) {
		t.Fatal("expected WrapDownloadWriter to return raw writer unmodified when unlimited")
	}
	if err := bc.WaitDownload(context.Background(), 1<<20); err != nil {
		t.Fatalf("WaitDownload when unlimited: %v", err)
	}
}

func TestBandwidthControllerThrottlesNearConfiguredRate(t *testing.T) {
	// 512 KB/s cap: initial burst (128 KB) + remaining 256 KB should pace roughly >= 350ms.
	const limit = 512 * 1024
	bc := NewBandwidthController(limit, limit)

	payload := bytes.Repeat([]byte("Z"), 384*1024)
	r := bc.WrapUploadReader(context.Background(), io.NopCloser(bytes.NewReader(payload)))
	start := time.Now()
	n, err := io.Copy(io.Discard, r)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("throttled read copy: %v", err)
	}
	if n != int64(len(payload)) {
		t.Fatalf("read %d bytes, want %d", n, len(payload))
	}
	// After 128 KB burst, remaining 256 KB at 512 KB/s takes ~500ms; allow generous CI margin.
	if elapsed < 300*time.Millisecond {
		t.Fatalf("expected throttled transfer to pace >=300ms, got %s", elapsed)
	}

	// Verify dynamic update back to unlimited removes wrapper on next call.
	bc.SetLimits(0, 0)
	rawR := io.NopCloser(bytes.NewReader([]byte("fast")))
	if bc.WrapUploadReader(context.Background(), rawR) != rawR {
		t.Fatal("expected reader pass-through after restoring unlimited")
	}
}

func TestEffectiveStallTimeoutScalesForLowSpeed(t *testing.T) {
	base := 30 * time.Second
	if got := EffectiveStallTimeout(base, 0); got != base {
		t.Fatalf("unlimited stall = %s, want %s", got, base)
	}
	// At 512 KB/s, 4 MiB + 15s = 23s (< 30s) -> keeps at least 30s.
	if got := EffectiveStallTimeout(base, 512*1024); got < base {
		t.Fatalf("512KB/s stall = %s, want >= %s", got, base)
	}
	// At 128 KB/s, 4 MiB / 128 KB/s = 32s + 15s = 47s (> 30s).
	if got := EffectiveStallTimeout(base, 128*1024); got < 40*time.Second {
		t.Fatalf("128KB/s stall = %s, want >= 40s", got)
	}
}
