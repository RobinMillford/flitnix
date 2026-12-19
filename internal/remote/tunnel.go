package remote

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	frameHTTPReqStart  byte = 1
	frameHTTPReqBody   byte = 2
	frameHTTPReqEnd    byte = 3
	frameHTTPRespStart byte = 4
	frameHTTPRespBody  byte = 5
	frameHTTPRespEnd   byte = 6
	frameStreamReset   byte = 7

	// Keep WebRTC SCTP DataChannel chunks <= 32 KiB for broad browser compatibility
	// and bounded per-stream memory usage.
	maxTunnelChunkSize   = 32 * 1024
	maxConcurrentStreams = 16
)

type tunnelReqStart struct {
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Headers map[string][]string `json:"headers,omitempty"`
	HasBody bool                `json:"hasBody"`
}

type tunnelRespStart struct {
	Status  int                 `json:"status"`
	Headers map[string][]string `json:"headers,omitempty"`
}

// frameSender abstracts sending encrypted DataChannel frames with backpressure.
type frameSender interface {
	SendEncrypted(ctx context.Context, plaintext []byte) error
}

// TunnelMux multiplexes streaming HTTP requests and responses over an E2E
// encrypted WebRTC DataChannel with bounded memory and zero buffering of
// multi-megabyte payloads.
type TunnelMux struct {
	sender      frameSender
	handler     http.Handler
	localHost   string
	remoteLabel string

	nextStreamID atomic.Uint32

	mu          sync.Mutex
	clientResps map[uint32]*clientStreamState
	serverReqs  map[uint32]*serverStreamState
	closed      bool
	closedCh    chan struct{}
}

type clientStreamState struct {
	respReady     chan struct{}
	mu            sync.Mutex
	readyClosed   bool
	resp          *http.Response
	err           error
	pw            *io.PipeWriter
	expectedBytes int64
	receivedBytes int64
}

func (c *clientStreamState) fail(err error) {
	c.mu.Lock()
	pw := c.pw
	closeReady := !c.readyClosed
	if closeReady {
		c.err = err
		c.readyClosed = true
	}
	c.mu.Unlock()
	if pw != nil {
		_ = pw.CloseWithError(err)
	}
	if closeReady {
		close(c.respReady)
	}
}

type serverStreamState struct {
	pw     *io.PipeWriter
	cancel context.CancelFunc
	closed atomic.Bool
}

// NewTunnelMux creates a bidirectional HTTP-over-DataChannel multiplexer.
// If handler != nil, incoming requests from the remote peer are dispatched to handler.
func NewTunnelMux(sender frameSender, handler http.Handler, localHost, remoteLabel string) *TunnelMux {
	if localHost == "" {
		localHost = "127.0.0.1:43821"
	}
	if remoteLabel == "" {
		remoteLabel = "webrtc:remote"
	}
	return &TunnelMux{
		sender:      sender,
		handler:     handler,
		localHost:   localHost,
		remoteLabel: remoteLabel,
		clientResps: make(map[uint32]*clientStreamState),
		serverReqs:  make(map[uint32]*serverStreamState),
		closedCh:    make(chan struct{}),
	}
}

func encodeFrame(ftype byte, streamID uint32, payload []byte) []byte {
	buf := make([]byte, 5+len(payload))
	buf[0] = ftype
	binary.BigEndian.PutUint32(buf[1:5], streamID)
	copy(buf[5:], payload)
	return buf
}

// HandlePlaintextFrame processes a decrypted DataChannel frame.
func (m *TunnelMux) HandlePlaintextFrame(frame []byte) {
	if len(frame) < 5 {
		return
	}
	ftype := frame[0]
	streamID := binary.BigEndian.Uint32(frame[1:5])
	payload := frame[5:]

	switch ftype {
	case frameHTTPReqStart:
		m.onReqStart(streamID, payload)
	case frameHTTPReqBody:
		m.onReqBody(streamID, payload)
	case frameHTTPReqEnd:
		m.onReqEnd(streamID)
	case frameHTTPRespStart:
		m.onRespStart(streamID, payload)
	case frameHTTPRespBody:
		m.onRespBody(streamID, payload)
	case frameHTTPRespEnd:
		m.onRespEnd(streamID)
	case frameStreamReset:
		m.onReset(streamID, string(payload))
	}
}

func isAllowedTunnelPath(rawPath string) bool {
	if rawPath == "" || !strings.HasPrefix(rawPath, "/") {
		return false
	}
	return rawPath == "/ping" ||
		rawPath == "/healthz" ||
		strings.HasPrefix(rawPath, "/api/") ||
		strings.HasPrefix(rawPath, "/guest-api/")
}

func (m *TunnelMux) onReqStart(streamID uint32, payload []byte) {
	if m.handler == nil {
		_ = m.sender.SendEncrypted(context.Background(), encodeFrame(frameStreamReset, streamID, []byte("remote server handler unavailable")))
		return
	}
	var start tunnelReqStart
	if err := json.Unmarshal(payload, &start); err != nil || !isAllowedTunnelPath(start.Path) {
		_ = m.sender.SendEncrypted(context.Background(), encodeFrame(frameStreamReset, streamID, []byte("forbidden or invalid tunnel path")))
		return
	}

	u, err := url.ParseRequestURI(start.Path)
	if err != nil {
		_ = m.sender.SendEncrypted(context.Background(), encodeFrame(frameStreamReset, streamID, []byte("invalid request URI")))
		return
	}

	m.mu.Lock()
	if m.closed || len(m.serverReqs) >= maxConcurrentStreams {
		m.mu.Unlock()
		_ = m.sender.SendEncrypted(context.Background(), encodeFrame(frameStreamReset, streamID, []byte("too many concurrent remote streams")))
		return
	}

	var body io.ReadCloser = http.NoBody
	var pw *io.PipeWriter
	if start.HasBody {
		var pr *io.PipeReader
		pr, pw = io.Pipe()
		body = pr
	}

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, start.Method, u.String(), body)
	if err != nil {
		m.mu.Unlock()
		cancel()
		if pw != nil {
			_ = pw.Close()
		}
		_ = m.sender.SendEncrypted(context.Background(), encodeFrame(frameStreamReset, streamID, []byte(err.Error())))
		return
	}
	req.Host = m.localHost
	req.RemoteAddr = m.remoteLabel
	for k, vals := range start.Headers {
		lower := strings.ToLower(k)
		if lower == "host" || lower == "origin" || lower == "referer" || lower == "connection" {
			continue
		}
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	if clStr := req.Header.Get("Content-Length"); clStr != "" {
		if cl, err := strconv.ParseInt(clStr, 10, 64); err == nil && cl >= 0 {
			req.ContentLength = cl
		}
	}

	st := &serverStreamState{pw: pw, cancel: cancel}
	m.serverReqs[streamID] = st
	m.mu.Unlock()

	go func() {
		defer func() {
			cancel()
			if pw != nil {
				_ = pw.Close()
			}
			m.mu.Lock()
			delete(m.serverReqs, streamID)
			m.mu.Unlock()
		}()

		rw := &tunnelResponseWriter{
			ctx:      ctx,
			streamID: streamID,
			sender:   m.sender,
			header:   make(http.Header),
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					rw.failed = true
					msg := "stream aborted"
					if r != http.ErrAbortHandler {
						msg = fmt.Sprintf("handler error: %v", r)
					}
					_ = m.sender.SendEncrypted(context.Background(), encodeFrame(frameStreamReset, streamID, []byte(msg)))
				}
			}()
			m.handler.ServeHTTP(rw, req)
		}()
		rw.finish()
	}()
}

func (m *TunnelMux) onReqBody(streamID uint32, payload []byte) {
	m.mu.Lock()
	st := m.serverReqs[streamID]
	m.mu.Unlock()
	if st == nil || st.pw == nil || st.closed.Load() {
		return
	}
	if len(payload) > 0 {
		if _, err := st.pw.Write(payload); err != nil {
			st.closed.Store(true)
			st.cancel()
		}
	}
}

func (m *TunnelMux) onReqEnd(streamID uint32) {
	m.mu.Lock()
	st := m.serverReqs[streamID]
	m.mu.Unlock()
	if st != nil && st.pw != nil {
		_ = st.pw.Close()
	}
}

func (m *TunnelMux) onRespStart(streamID uint32, payload []byte) {
	var start tunnelRespStart
	if err := json.Unmarshal(payload, &start); err != nil {
		return
	}
	m.mu.Lock()
	st := m.clientResps[streamID]
	m.mu.Unlock()
	if st == nil {
		return
	}
	hdr := make(http.Header)
	for k, vals := range start.Headers {
		for _, v := range vals {
			hdr.Add(k, v)
		}
	}
	pr, pw := io.Pipe()
	cl := int64(-1)
	if clStr := hdr.Get("Content-Length"); clStr != "" {
		if parsed, err := strconv.ParseInt(clStr, 10, 64); err == nil && parsed >= 0 {
			cl = parsed
		}
	}
	st.mu.Lock()
	if st.readyClosed {
		st.mu.Unlock()
		_ = pw.Close()
		_ = pr.Close()
		return
	}
	st.pw = pw
	st.expectedBytes = cl
	st.resp = &http.Response{
		StatusCode:    start.Status,
		Status:        fmt.Sprintf("%d %s", start.Status, http.StatusText(start.Status)),
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        hdr,
		ContentLength: cl,
		Body:          pr,
	}
	st.readyClosed = true
	st.mu.Unlock()
	close(st.respReady)
}

func (m *TunnelMux) onRespBody(streamID uint32, payload []byte) {
	m.mu.Lock()
	st := m.clientResps[streamID]
	m.mu.Unlock()
	if st == nil {
		return
	}
	st.mu.Lock()
	pw := st.pw
	st.mu.Unlock()
	if pw == nil {
		return
	}
	if len(payload) > 0 {
		if _, err := pw.Write(payload); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		st.mu.Lock()
		st.receivedBytes += int64(len(payload))
		st.mu.Unlock()
	}
}

func (m *TunnelMux) onRespEnd(streamID uint32) {
	m.mu.Lock()
	st := m.clientResps[streamID]
	delete(m.clientResps, streamID)
	m.mu.Unlock()
	if st == nil {
		return
	}
	st.mu.Lock()
	pw := st.pw
	expected := st.expectedBytes
	received := st.receivedBytes
	st.mu.Unlock()
	if pw != nil {
		if expected >= 0 && received != expected {
			_ = pw.CloseWithError(fmt.Errorf("%w: received %d of %d bytes", io.ErrUnexpectedEOF, received, expected))
			return
		}
		_ = pw.Close()
	}
}

func (m *TunnelMux) onReset(streamID uint32, msg string) {
	err := errors.New("remote stream reset: " + msg)
	m.mu.Lock()
	cs := m.clientResps[streamID]
	delete(m.clientResps, streamID)
	ss := m.serverReqs[streamID]
	delete(m.serverReqs, streamID)
	m.mu.Unlock()
	if cs != nil {
		cs.fail(err)
	}
	if ss != nil {
		ss.closed.Store(true)
		if ss.pw != nil {
			_ = ss.pw.CloseWithError(err)
		}
		ss.cancel()
	}
}

// RoundTrip implements http.RoundTripper over the WebRTC E2E tunnel.
func (m *TunnelMux) RoundTrip(req *http.Request) (*http.Response, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	streamID := m.nextStreamID.Add(1)
	st := &clientStreamState{
		respReady: make(chan struct{}),
	}
	m.clientResps[streamID] = st
	m.mu.Unlock()

	cleanup := func() {
		m.mu.Lock()
		delete(m.clientResps, streamID)
		m.mu.Unlock()
	}

	hdrs := make(map[string][]string, len(req.Header))
	for k, vals := range req.Header {
		hdrs[k] = append([]string(nil), vals...)
	}
	if req.ContentLength >= 0 && req.Header.Get("Content-Length") == "" {
		hdrs["Content-Length"] = []string{strconv.FormatInt(req.ContentLength, 10)}
	}
	reqPath := req.URL.RequestURI()
	hasBody := req.Body != nil && req.Body != http.NoBody

	startBytes, err := json.Marshal(tunnelReqStart{
		Method:  req.Method,
		Path:    reqPath,
		Headers: hdrs,
		HasBody: hasBody,
	})
	if err != nil {
		cleanup()
		return nil, err
	}

	ctx := req.Context()
	if err := m.sender.SendEncrypted(ctx, encodeFrame(frameHTTPReqStart, streamID, startBytes)); err != nil {
		cleanup()
		return nil, err
	}

	if hasBody {
		go func() {
			defer req.Body.Close()
			buf := make([]byte, maxTunnelChunkSize)
			for {
				n, rerr := req.Body.Read(buf)
				if n > 0 {
					if serr := m.sender.SendEncrypted(ctx, encodeFrame(frameHTTPReqBody, streamID, buf[:n])); serr != nil {
						return
					}
				}
				if rerr != nil {
					if errors.Is(rerr, io.EOF) {
						_ = m.sender.SendEncrypted(ctx, encodeFrame(frameHTTPReqEnd, streamID, nil))
					} else {
						_ = m.sender.SendEncrypted(context.Background(), encodeFrame(frameStreamReset, streamID, []byte(rerr.Error())))
					}
					return
				}
			}
		}()
	}

	select {
	case <-ctx.Done():
		cleanup()
		_ = m.sender.SendEncrypted(context.Background(), encodeFrame(frameStreamReset, streamID, []byte("request canceled")))
		return nil, ctx.Err()
	case <-m.closedCh:
		cleanup()
		return nil, ErrClosed
	case <-st.respReady:
		if st.err != nil {
			return nil, st.err
		}
		if st.resp != nil {
			st.resp.Request = req
		}
		return st.resp, nil
	}
}

// Close tears down all active tunnel streams cleanly.
func (m *TunnelMux) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	close(m.closedCh)
	for id, cs := range m.clientResps {
		cs.fail(ErrClosed)
		delete(m.clientResps, id)
	}
	for id, ss := range m.serverReqs {
		ss.closed.Store(true)
		if ss.pw != nil {
			_ = ss.pw.CloseWithError(ErrClosed)
		}
		ss.cancel()
		delete(m.serverReqs, id)
	}
	m.mu.Unlock()
}

type tunnelResponseWriter struct {
	ctx         context.Context
	streamID    uint32
	sender      frameSender
	header      http.Header
	wroteHeader bool
	failed      bool
}

func (w *tunnelResponseWriter) Header() http.Header {
	return w.header
}

func (w *tunnelResponseWriter) WriteHeader(statusCode int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	hdrs := make(map[string][]string, len(w.header))
	for k, vals := range w.header {
		hdrs[k] = append([]string(nil), vals...)
	}
	payload, err := json.Marshal(tunnelRespStart{
		Status:  statusCode,
		Headers: hdrs,
	})
	if err != nil {
		w.failed = true
		return
	}
	if err := w.sender.SendEncrypted(w.ctx, encodeFrame(frameHTTPRespStart, w.streamID, payload)); err != nil {
		w.failed = true
	}
}

func (w *tunnelResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.failed {
		return 0, ErrClosed
	}
	written := 0
	for written < len(p) {
		end := written + maxTunnelChunkSize
		if end > len(p) {
			end = len(p)
		}
		if err := w.sender.SendEncrypted(w.ctx, encodeFrame(frameHTTPRespBody, w.streamID, p[written:end])); err != nil {
			w.failed = true
			return written, err
		}
		written = end
	}
	return written, nil
}

func (w *tunnelResponseWriter) Flush() {}

func (w *tunnelResponseWriter) finish() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if !w.failed {
		_ = w.sender.SendEncrypted(w.ctx, encodeFrame(frameHTTPRespEnd, w.streamID, nil))
	}
}

// Keep unused imports silent if future helpers use bytes/bufio.
var _ = bytes.NewReader
var _ = bufio.NewReader
