package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/itsyamin/flitnix/internal/transfer"
)

func TestQueueControlAndParallelSmallBatchUpload(t *testing.T) {
	env := newTestEnv(t)
	tok := env.token()

	// Declare 8 small files to test parallel claims + queue controls.
	var items []transfer.ManifestItem
	for i := 0; i < 8; i++ {
		items = append(items, transfer.ManifestItem{
			DisplayName: fmt.Sprintf("small-%02d.txt", i),
			Size:        2048,
		})
	}
	manifestBody, _ := json.Marshal(transfer.BatchManifest{
		Direction: transfer.DirectionPhoneToDesktop,
		Kind:      transfer.BatchKindFiles,
		Items:     items,
	})
	rec := env.do(http.MethodPost, "/api/batches", tok, manifestBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create batch = %d %s", rec.Code, rec.Body.String())
	}
	var batch transfer.BatchView
	if err := json.Unmarshal(rec.Body.Bytes(), &batch); err != nil {
		t.Fatal(err)
	}
	env.approveBatch(env.tokenKey(tok), batch)

	// Reorder and prioritize via API before streaming.
	rec = env.do(http.MethodPost, "/api/batches/"+batch.ID+"/items/"+batch.Items[2].ID+"/prioritize", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("prioritize item = %d %s", rec.Code, rec.Body.String())
	}

	// Pause individual item 5 and pause/resume session queue.
	rec = env.do(http.MethodPost, "/api/batches/"+batch.ID+"/items/"+batch.Items[5].ID+"/pause", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("pause item = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.do(http.MethodPost, "/api/queue/pause", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("queue pause = %d %s", rec.Code, rec.Body.String())
	}
	rec = env.do(http.MethodGet, "/api/queue", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("queue status = %d", rec.Code)
	}
	var qSnap transfer.QueueSnapshot
	_ = json.Unmarshal(rec.Body.Bytes(), &qSnap)
	if !qSnap.Paused {
		t.Fatalf("expected paused queue snapshot")
	}

	// Resume queue and paused item.
	rec = env.do(http.MethodPost, "/api/queue/resume", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("queue resume = %d", rec.Code)
	}
	rec = env.do(http.MethodPost, "/api/batches/"+batch.ID+"/items/"+batch.Items[5].ID+"/resume", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("resume item = %d", rec.Code)
	}

	// Concurrent PUT uploads of 4 items at once with X-Flitnix-Stream: parallel + compact ack.
	statusRec := env.do(http.MethodGet, "/api/batches/"+batch.ID, tok, nil)
	_ = json.Unmarshal(statusRec.Body.Bytes(), &batch)

	payload := bytes.Repeat([]byte("A"), 2048)
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, it := range batch.Items {
		item := it
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			req := httptest.NewRequest(http.MethodPut,
				"/api/batches/"+batch.ID+"/items/"+item.ID+"/content",
				bytes.NewReader(payload))
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("X-Flitnix-Stream", "parallel")
			req.Header.Set("X-Flitnix-Compact-Ack", "1")
			r := httptest.NewRecorder()
			env.srv.Handler().ServeHTTP(r, req)
			if r.Code != http.StatusOK {
				t.Errorf("parallel upload %s = %d %s", item.ID, r.Code, r.Body.String())
			}
		}()
	}
	wg.Wait()

	finalRec := env.do(http.MethodGet, "/api/batches/"+batch.ID, tok, nil)
	if finalRec.Code != http.StatusOK {
		t.Fatalf("final batch status = %d", finalRec.Code)
	}
	var finalBatch transfer.BatchView
	_ = json.Unmarshal(finalRec.Body.Bytes(), &finalBatch)
	if finalBatch.State != transfer.BatchStateCompleted {
		t.Fatalf("final batch state = %q, want completed", finalBatch.State)
	}
}
