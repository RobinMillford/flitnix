package server

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/itsyamin/flitnix/internal/events"
)

func handleQueueStatus(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		snap, err := svcs.Coordinator.QueueStatus(sess.Key())
		if err != nil {
			writeBatchError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, snap)
	}
}

func handleQueuePause(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if err := svcs.Coordinator.PauseSession(sess.Key()); err != nil {
			writeBatchError(w, err)
			return
		}
		snap, err := svcs.Coordinator.QueueStatus(sess.Key())
		if err != nil {
			writeBatchError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, snap)
	}
}

func handleQueueResume(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if err := svcs.Coordinator.ResumeSession(sess.Key()); err != nil {
			writeBatchError(w, err)
			return
		}
		snap, err := svcs.Coordinator.QueueStatus(sess.Key())
		if err != nil {
			writeBatchError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, snap)
	}
}

func handleBatchPause(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		batchID := r.PathValue("id")
		view, contentIDs, err := svcs.Coordinator.PauseBatch(sess.Key(), batchID)
		if err != nil {
			writeBatchError(w, err)
			return
		}
		if svcs.Transfers != nil {
			for _, cid := range contentIDs {
				_ = svcs.Transfers.Pause(cid)
			}
		}
		svcs.EmitPersonal(sess.Key(), events.TypeBatchUpdated, view)
		writeJSON(w, http.StatusOK, view)
	}
}

func handleBatchResume(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		batchID := r.PathValue("id")
		view, contentIDs, err := svcs.Coordinator.ResumeBatch(sess.Key(), batchID)
		if err != nil {
			writeBatchError(w, err)
			return
		}
		if svcs.Transfers != nil {
			for _, cid := range contentIDs {
				_ = svcs.Transfers.Resume(cid)
			}
		}
		svcs.EmitPersonal(sess.Key(), events.TypeBatchUpdated, view)
		writeJSON(w, http.StatusOK, view)
	}
}

func handleBatchPrioritize(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		batchID := r.PathValue("id")
		view, err := svcs.Coordinator.PrioritizeBatchNext(sess.Key(), batchID)
		if err != nil {
			writeBatchError(w, err)
			return
		}
		svcs.EmitPersonal(sess.Key(), events.TypeBatchUpdated, view)
		writeJSON(w, http.StatusOK, view)
	}
}

func handleBatchReorder(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256*1024))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		var req struct {
			ItemIDs []string `json:"itemIds"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid json payload")
			return
		}
		view, err := svcs.Coordinator.ReorderBatchItems(sess.Key(), r.PathValue("id"), req.ItemIDs)
		if err != nil {
			writeBatchError(w, err)
			return
		}
		svcs.EmitPersonal(sess.Key(), events.TypeBatchUpdated, view)
		writeJSON(w, http.StatusOK, view)
	}
}

func handleBatchItemPause(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		batchID, itemID := r.PathValue("id"), r.PathValue("itemID")
		view, contentID, err := svcs.Coordinator.PauseItem(sess.Key(), batchID, itemID)
		if err != nil {
			writeBatchError(w, err)
			return
		}
		if contentID != "" && svcs.Transfers != nil {
			_ = svcs.Transfers.Pause(contentID)
		}
		svcs.EmitPersonal(sess.Key(), events.TypeBatchUpdated, view)
		writeJSON(w, http.StatusOK, view)
	}
}

func handleBatchItemResume(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		batchID, itemID := r.PathValue("id"), r.PathValue("itemID")
		view, contentID, err := svcs.Coordinator.ResumeItem(sess.Key(), batchID, itemID)
		if err != nil {
			writeBatchError(w, err)
			return
		}
		if contentID != "" && svcs.Transfers != nil {
			_ = svcs.Transfers.Resume(contentID)
		}
		svcs.EmitPersonal(sess.Key(), events.TypeBatchUpdated, view)
		writeJSON(w, http.StatusOK, view)
	}
}

func handleBatchItemPrioritize(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		batchID, itemID := r.PathValue("id"), r.PathValue("itemID")
		view, err := svcs.Coordinator.PrioritizeItemNext(sess.Key(), batchID, itemID)
		if err != nil {
			writeBatchError(w, err)
			return
		}
		svcs.EmitPersonal(sess.Key(), events.TypeBatchUpdated, view)
		writeJSON(w, http.StatusOK, view)
	}
}
