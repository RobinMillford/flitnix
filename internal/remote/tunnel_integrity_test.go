package remote

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
)

type pipeSender struct {
	target *TunnelMux
}

func (p *pipeSender) SendEncrypted(_ context.Context, plaintext []byte) error {
	cp := append([]byte(nil), plaintext...)
	go p.target.HandlePlaintextFrame(cp)
	return nil
}

func TestTunnelMuxRecoversAbortAndDetectsTruncation(t *testing.T) {
	// 1. Handler panicking with http.ErrAbortHandler must reset the stream, not crash.
	var clientMux, serverMux *TunnelMux
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/abort" {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("partial"))
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(http.StatusOK)
	})
	serverMux = NewTunnelMux(nil, handler, "127.0.0.1:43821", "peer")
	clientMux = NewTunnelMux(&pipeSender{target: serverMux}, nil, "127.0.0.1:43821", "host")
	serverMux.sender = &pipeSender{target: clientMux}
	defer clientMux.Close()
	defer serverMux.Close()

	req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:43821/api/abort", nil)
	resp, err := clientMux.RoundTrip(req)
	if err != nil {
		// Reset arrived before response headers; acceptable failure mode.
		return
	}
	defer resp.Body.Close()
	_, readErr := io.ReadAll(resp.Body)
	if readErr == nil {
		t.Fatal("expected error reading aborted tunnel stream, got nil")
	}

	// 2. Direct onRespEnd truncation check with mismatched Content-Length.
	mux := NewTunnelMux(&pipeSender{target: NewTunnelMux(nil, nil, "", "")}, nil, "", "")
	defer mux.Close()
	st := &clientStreamState{respReady: make(chan struct{})}
	mux.clientResps[42] = st
	mux.onRespStart(42, []byte(`{"status":200,"headers":{"Content-Length":["20"]}}`))
	mux.onRespBody(42, []byte("short"))
	mux.onRespEnd(42)

	<-st.respReady
	_, err = io.ReadAll(st.resp.Body)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("truncated tunnel response err = %v, want io.ErrUnexpectedEOF", err)
	}
}
