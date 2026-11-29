package transfer

import (
	"context"
	"io"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"
)

const (
	// MinBandwidthLimitBps is the floor when bandwidth throttling is enabled.
	MinBandwidthLimitBps int64 = 128 * 1024

	// MaxBandwidthLimitBps is a sanity cap (10 GiB/s).
	MaxBandwidthLimitBps int64 = 10 * 1024 * 1024 * 1024
)

// BandwidthController manages optional upload and download byte-rate limits.
// When a direction limit is <= 0 (Unlimited, default), Wait/Wrap bypass
// throttling completely with zero allocations or wrapper overhead.
type BandwidthController struct {
	uploadBps       atomic.Int64
	downloadBps     atomic.Int64
	uploadLimiter   atomic.Pointer[rate.Limiter]
	downloadLimiter atomic.Pointer[rate.Limiter]
}

// NewBandwidthController constructs a controller initialized with optional
// upload and download limits in bytes/sec (0 = Unlimited).
func NewBandwidthController(uploadBps, downloadBps int64) *BandwidthController {
	bc := &BandwidthController{}
	bc.SetLimits(uploadBps, downloadBps)
	return bc
}

func normalizeBandwidthBps(bps int64) int64 {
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

func buildRateLimiter(bps int64) *rate.Limiter {
	if bps <= 0 {
		return nil
	}
	// Burst between 32 KiB and CopyBufferSize (256 KiB) for smooth pacing
	// without stalling short reads/writes.
	burst := int(bps / 4)
	if burst < 32*1024 {
		burst = 32 * 1024
	}
	if burst > CopyBufferSize {
		burst = CopyBufferSize
	}
	return rate.NewLimiter(rate.Limit(bps), burst)
}

// SetLimits updates upload and download bandwidth limits atomically.
func (c *BandwidthController) SetLimits(uploadBps, downloadBps int64) {
	if c == nil {
		return
	}
	up := normalizeBandwidthBps(uploadBps)
	down := normalizeBandwidthBps(downloadBps)
	c.uploadBps.Store(up)
	c.downloadBps.Store(down)
	c.uploadLimiter.Store(buildRateLimiter(up))
	c.downloadLimiter.Store(buildRateLimiter(down))
}

// UploadLimitBps returns the configured upload cap (0 = Unlimited).
func (c *BandwidthController) UploadLimitBps() int64 {
	if c == nil {
		return 0
	}
	return c.uploadBps.Load()
}

// DownloadLimitBps returns the configured download cap (0 = Unlimited).
func (c *BandwidthController) DownloadLimitBps() int64 {
	if c == nil {
		return 0
	}
	return c.downloadBps.Load()
}

// WrapUploadReader wraps r when upload throttling is active. When Unlimited (<= 0),
// it returns r unchanged with zero allocation or indirection overhead.
func (c *BandwidthController) WrapUploadReader(ctx context.Context, r io.ReadCloser) io.ReadCloser {
	if c == nil {
		return r
	}
	if c.uploadLimiter.Load() == nil {
		return r
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return &throttledReadCloser{
		ReadCloser: r,
		ctx:        ctx,
		ctrl:       c,
	}
}

// WaitDownload paces outgoing download bytes when download throttling is active.
// When Unlimited (<= 0), it returns nil immediately after a single atomic load.
func (c *BandwidthController) WaitDownload(ctx context.Context, n int) error {
	if c == nil || n <= 0 {
		return nil
	}
	lim := c.downloadLimiter.Load()
	if lim == nil {
		return nil
	}
	return waitTokens(ctx, lim, n)
}

// WrapDownloadWriter returns a throttled writer when download limiting is active,
// or w directly with zero overhead when Unlimited.
func (c *BandwidthController) WrapDownloadWriter(ctx context.Context, w io.Writer) io.Writer {
	if c == nil || c.downloadLimiter.Load() == nil {
		return w
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return &throttledWriter{
		w:    w,
		ctx:  ctx,
		ctrl: c,
	}
}

// EffectiveStallTimeout scales a stall timeout window upward so intentional low-speed
// bandwidth limits (such as 512 KB/s or 128 KB/s) never trigger false stall disconnects.
func EffectiveStallTimeout(base time.Duration, limitBps int64) time.Duration {
	if base <= 0 || limitBps <= 0 {
		return base
	}
	// Allow time for up to 4 MiB of burst/buffered socket drainage at limitBps + 15s slack.
	needed := time.Duration((float64(4<<20)/float64(limitBps))*float64(time.Second)) + 15*time.Second
	if needed > base {
		base = needed
	}
	if base > 5*time.Minute {
		base = 5 * time.Minute
	}
	return base
}

func waitTokens(ctx context.Context, lim *rate.Limiter, total int) error {
	if ctx == nil {
		ctx = context.Background()
	}
	burst := lim.Burst()
	if burst < 1 {
		burst = 1
	}
	for total > 0 {
		chunk := total
		if chunk > burst {
			chunk = burst
		}
		if err := lim.WaitN(ctx, chunk); err != nil {
			return err
		}
		total -= chunk
	}
	return nil
}

type throttledReadCloser struct {
	io.ReadCloser
	ctx  context.Context
	ctrl *BandwidthController
}

func (t *throttledReadCloser) Read(p []byte) (int, error) {
	lim := t.ctrl.uploadLimiter.Load()
	if lim == nil {
		return t.ReadCloser.Read(p)
	}
	// Bound each read slice so WaitN returns quickly (<0.25s) and upstream
	// rolling stall deadlines stay refreshed cleanly even at 128-512 KB/s.
	maxSlice := lim.Burst()
	if maxSlice > 0 && len(p) > maxSlice {
		p = p[:maxSlice]
	}
	n, err := t.ReadCloser.Read(p)
	if n > 0 {
		if werr := waitTokens(t.ctx, lim, n); werr != nil {
			return n, werr
		}
	}
	return n, err
}

type throttledWriter struct {
	w    io.Writer
	ctx  context.Context
	ctrl *BandwidthController
}

func (t *throttledWriter) Write(p []byte) (int, error) {
	lim := t.ctrl.downloadLimiter.Load()
	if lim == nil {
		return t.w.Write(p)
	}
	written := 0
	burst := lim.Burst()
	if burst < 1 {
		burst = len(p)
	}
	for len(p) > 0 {
		chunk := len(p)
		if chunk > burst {
			chunk = burst
		}
		if err := waitTokens(t.ctx, lim, chunk); err != nil {
			return written, err
		}
		wn, err := t.w.Write(p[:chunk])
		written += wn
		if err != nil {
			return written, err
		}
		if wn == 0 {
			return written, io.ErrShortWrite
		}
		// Advance by the bytes the underlying writer actually accepted; a
		// short write is legal for io.Writer and must not drop the remainder.
		p = p[wn:]
	}
	return written, nil
}
