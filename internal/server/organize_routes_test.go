package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/itsyamin/flitnix/internal/transfer"
)

func TestMediaOrganizationDirectRouting(t *testing.T) {
	env := newTestEnv(t)
	env.trans.SetOrganizationRule(transfer.OrgByType)
	tok := env.token()

	manifestBody, _ := json.Marshal(transfer.BatchManifest{
		Direction: transfer.DirectionPhoneToDesktop,
		Kind:      transfer.BatchKindFiles,
		Items: []transfer.ManifestItem{
			{DisplayName: "pic.jpg", Size: 4},
			{DisplayName: "notes.pdf", Size: 4},
		},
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

	for _, it := range batch.Items {
		r := env.do(http.MethodPut, "/api/batches/"+batch.ID+"/items/"+it.ID+"/content", tok, bytes.Repeat([]byte("X"), 4))
		if r.Code != http.StatusOK {
			t.Fatalf("upload %s = %d %s", it.DisplayName, r.Code, r.Body.String())
		}
	}

	if _, err := os.Stat(filepath.Join(env.store.Dir(), "Images", "pic.jpg")); err != nil {
		t.Fatalf("expected Images/pic.jpg: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.store.Dir(), "Documents", "notes.pdf")); err != nil {
		t.Fatalf("expected Documents/notes.pdf: %v", err)
	}
	// Ensure no leftover copies at root.
	if _, err := os.Stat(filepath.Join(env.store.Dir(), "pic.jpg")); !os.IsNotExist(err) {
		t.Fatalf("unexpected file copy at root: err=%v", err)
	}
}
