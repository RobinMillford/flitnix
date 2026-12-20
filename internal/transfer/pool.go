package transfer

import (
	"bufio"
	"io"
	"sync"
)

// CopyBufferSize is the standard buffer size for sequential file streaming.
// 512 KiB hits peak sequential throughput while keeping double-buffered
// pipelined memory strictly bounded (1 MiB per large stream).
const CopyBufferSize = 512 * 1024

var copyBufferPool = sync.Pool{
	New: func() any {
		b := make([]byte, CopyBufferSize)
		return &b
	},
}

var bufioWriterPool = sync.Pool{
	New: func() any {
		return bufio.NewWriterSize(io.Discard, CopyBufferSize)
	},
}

// GetCopyBuffer acquires a 256 KiB buffer from the pool.
func GetCopyBuffer() *[]byte {
	return copyBufferPool.Get().(*[]byte)
}

// PutCopyBuffer returns a 256 KiB buffer to the pool if it has the standard capacity.
// It resets the slice length to CopyBufferSize before recycling.
func PutCopyBuffer(b *[]byte) {
	if b != nil && cap(*b) == CopyBufferSize {
		*b = (*b)[:CopyBufferSize]
		copyBufferPool.Put(b)
	}
}

// GetBufioWriter acquires a 256 KiB buffered writer bound to w for write coalescing.
func GetBufioWriter(w io.Writer) *bufio.Writer {
	bw := bufioWriterPool.Get().(*bufio.Writer)
	bw.Reset(w)
	return bw
}

// PutBufioWriter detaches w and returns bw to the pool without retaining file references.
func PutBufioWriter(bw *bufio.Writer) {
	if bw == nil {
		return
	}
	bw.Reset(io.Discard)
	bufioWriterPool.Put(bw)
}
