package remote

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"
)

// orderedPipeSender preserves frame ordering just like a WebRTC DataChannel
// configured with { ordered: true }, while delivering asynchronously so
// handlers writing headers and bodies never deadlock on the reader.
type orderedPipeSender struct {
	ch   chan []byte
	done chan struct{}
}

func newOrderedPipeSender(target *TunnelMux) *orderedPipeSender {
	s := &orderedPipeSender{
		ch:   make(chan []byte, 64),
		done: make(chan struct{}),
	}
	go func() {
		defer close(s.done)
		for frame := range s.ch {
			target.HandlePlaintextFrame(frame)
		}
	}()
	return s
}

func (p *orderedPipeSender) SendEncrypted(_ context.Context, plaintext []byte) error {
	cp := append([]byte(nil), plaintext...)
	p.ch <- cp
	return nil
}

func (p *orderedPipeSender) Close() {
	close(p.ch)
	<-p.done
}

func TestTunnelMuxRecoversAbortAndDetectsTruncation(t *testing.T) {
	// 1. Handler panicking with http.ErrAbortHandler after sending headers and
	// partial body must reset the stream (closing the pipe reader with an error)
	// instead of crashing the process or hanging readers forever.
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
	toServer := newOrderedPipeSender(serverMux)
	clientMux = NewTunnelMux(toServer, nil, "127.0.0.1:43821", "host")
	toClient := newOrderedPipeSender(clientMux)
	serverMux.sender = toClient
	defer func() {
		clientMux.Close()
		serverMux.Close()
		toServer.Close()
		toClient.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:43821/api/abort", nil)
	resp, err := clientMux.RoundTrip(req)
	if err != nil {
		t.Fatalf("expected response headers before mid-stream abort, got error: %v", err)
	}
	defer resp.Body.Close()

	bodyErrCh := make(chan error, 1)
	go func() {
		_, rerr := io.ReadAll(resp.Body)
		bodyErrCh <- rerr
	}()
	select {
	case readErr := <-bodyErrCh:
		if readErr == nil {
			t.Fatal("expected error reading aborted tunnel stream, got nil")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for aborted tunnel stream body to fail")
	}

	// 2. Direct onRespEnd truncation check with mismatched Content-Length.
	mux := NewTunnelMux(nil, nil, "", "")
	defer mux.Close()
	st := &clientStreamState{respReady: make(chan struct{})}
	mux.clientResps[42] = st
	mux.onRespStart(42, []byte(`{"status":200,"headers":{"Content-Length":["20"]}}`))
	<-st.respReady
	truncErrCh := make(chan error, 1)
	go func() {
		_, rerr := io.ReadAll(st.resp.Body)
		truncErrCh <- rerr
	}()
	mux.onRespBody(42, []byte("short"))
	mux.onRespEnd(42)

	select {
	case err = <-truncErrCh:
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("truncated tunnel response err = %v, want io.ErrUnexpectedEOF", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for truncated tunnel response error")
	}

	// 3. Closing TunnelMux after headers arrived must unblock body readers with ErrClosed.
	closeMux := NewTunnelMux(nil, nil, "", "")
	cst := &clientStreamState{respReady: make(chan struct{})}
	closeMux.clientResps[7] = cst
	closeMux.onRespStart(7, []byte(`{"status":200,"headers":{"Content-Length":["100"]}}`))
	<-cst.respReady

	closedErrCh := make(chan error, 1)
	go func() {
		_, rerr := io.ReadAll(cst.resp.Body)
		closedErrCh <- rerr
	}()
	closeMux.Close()
	select {
	case rerr := <-closedErrCh:
		if !errors.Is(rerr, ErrClosed) {
			t.Fatalf("closed tunnel body err = %v, want ErrClosed", rerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for closed tunnel stream body to fail")
	}
}
