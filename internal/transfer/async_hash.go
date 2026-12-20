package transfer

import (
	"crypto/sha256"
	"hash"
)

// AsyncHashMinBytes is the minimum transfer size that enables pipelined
// background SHA-256 hashing. Smaller transfers hash inline to avoid
// goroutine spawn overhead.
const AsyncHashMinBytes = 4 * 1024 * 1024

// PipelinedSHA256 overlaps SHA-256 computation on a dedicated goroutine with
// disk/network read and write syscalls using caller-owned ping-pong buffers.
// It performs zero extra allocations/copies per chunk and preserves bit-exact
// SHA-256 digests.
//
// Caller contract (race-free by construction):
//   - Maintain two buffers (b0, b1). Never mutate a buffer after passing it to
//     Submit until the subsequent Wait call returns (Wait guarantees the
//     previous Submit has finished reading its slice).
//   - Calling Sum waits for any in-flight buffer, closes the worker goroutine,
//     and returns the final digest.
//   - Close is idempotent and must be called on early error exits to avoid
//     leaking the goroutine.
type PipelinedSHA256 struct {
	h      hash.Hash
	jobCh  chan []byte
	doneCh chan struct{}
	closed bool
	busy   bool
}

// NewPipelinedSHA256 starts a single background worker hashing into sha256.New().
func NewPipelinedSHA256() *PipelinedSHA256 {
	p := &PipelinedSHA256{
		h:      sha256.New(),
		jobCh:  make(chan []byte),
		doneCh: make(chan struct{}),
	}
	go func() {
		for chunk := range p.jobCh {
			_, _ = p.h.Write(chunk)
			p.doneCh <- struct{}{}
		}
	}()
	return p
}

// Wait blocks until any previously submitted chunk has finished hashing.
func (p *PipelinedSHA256) Wait() {
	if p.busy {
		<-p.doneCh
		p.busy = false
	}
}

// Submit waits for any prior chunk to finish, then hands chunk (read-only) to
// the background worker. The caller may immediately pass chunk to a read-only
// Writer (e.g. TCP/file write) in parallel with hashing, and switch to its
// alternate buffer for the next Read.
func (p *PipelinedSHA256) Submit(chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	p.Wait()
	p.jobCh <- chunk
	p.busy = true
}

// Sum waits for the last chunk, shuts down the worker goroutine, and appends
// the SHA-256 digest to dst.
func (p *PipelinedSHA256) Sum(dst []byte) []byte {
	p.Close()
	return p.h.Sum(dst)
}

// Close waits for any in-flight chunk and terminates the worker goroutine.
// Safe to call multiple times.
func (p *PipelinedSHA256) Close() {
	if p.closed {
		return
	}
	p.Wait()
	close(p.jobCh)
	p.closed = true
}
