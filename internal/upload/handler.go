package upload

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/aetherai/video-service/internal/auth"
	"github.com/aetherai/video-service/internal/config"
	"github.com/aetherai/video-service/internal/worker"
)

type Handler struct {
	cfg   *config.Config
	pool  *worker.Pool
	store *Store
}

func NewHandler(cfg *config.Config, pool *worker.Pool) *Handler {
	return &Handler{cfg: cfg, pool: pool, store: NewStore()}
}

func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("/upload/initiate", h.initiate)
	mux.HandleFunc("/upload/", h.route)
}

func (h *Handler) route(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/upload/")
	parts := strings.Split(path, "/")
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}
	id, op := parts[0], parts[1]
	switch op {
	case "chunk":
		h.chunk(w, r, id)
	case "complete":
		h.complete(w, r, id)
	case "abort":
		h.abort(w, r, id)
	default:
		http.NotFound(w, r)
	}
}

func (h *Handler) initiate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	claims, err := h.verifyRequest(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}

	var body struct {
		UploadID    string `json:"upload_id"`
		FileName    string `json:"file_name"`
		FileSize    int64  `json:"file_size"`
		MimeType    string `json:"mime_type"`
		ChunkSize   int64  `json:"chunk_size"`
		TotalChunks int    `json:"total_chunks"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}

	if body.UploadID != claims.UploadID {
		writeErr(w, http.StatusForbidden, "upload_id mismatch")
		return
	}
	if body.FileSize > claims.MaxSize {
		writeErr(w, http.StatusBadRequest, "file size exceeds token")
		return
	}
	if body.TotalChunks <= 0 {
		writeErr(w, http.StatusBadRequest, "total_chunks must be > 0")
		return
	}

	scratchDir := filepath.Join(h.cfg.ScratchDir, body.UploadID)
	if err := os.MkdirAll(scratchDir, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, "scratch dir: "+err.Error())
		return
	}

	sess := &Session{
		ID:             body.UploadID,
		UserUUID:       claims.UserUUID,
		Context:        claims.Context,
		FileName:       body.FileName,
		FileSize:       body.FileSize,
		MimeType:       body.MimeType,
		TotalChunks:    body.TotalChunks,
		ChunkSize:      body.ChunkSize,
		ReceivedChunks: make(map[int]bool),
		ScratchDir:     scratchDir,
	}
	h.store.Create(sess)

	writeJSON(w, http.StatusOK, map[string]any{
		"upload_id":    sess.ID,
		"total_chunks": sess.TotalChunks,
	})
}

func (h *Handler) chunk(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	claims, err := h.verifyRequest(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	if claims.UploadID != id {
		writeErr(w, http.StatusForbidden, "upload_id mismatch")
		return
	}

	sess := h.store.Get(id)
	if sess == nil {
		writeErr(w, http.StatusNotFound, "unknown upload session")
		return
	}

	if err := r.ParseMultipartForm(h.cfg.MaxChunkBytes + 1024); err != nil {
		writeErr(w, http.StatusBadRequest, "parse: "+err.Error())
		return
	}

	chunkNum, err := strconv.Atoi(r.FormValue("chunk_number"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "chunk_number")
		return
	}
	if chunkNum < 0 || chunkNum >= sess.TotalChunks {
		writeErr(w, http.StatusBadRequest, "chunk_number out of range")
		return
	}

	file, _, err := r.FormFile("chunk")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "chunk file missing")
		return
	}
	defer file.Close()

	chunkPath := filepath.Join(sess.ScratchDir, fmt.Sprintf("chunk_%d", chunkNum))
	out, err := os.Create(chunkPath)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "chunk create: "+err.Error())
		return
	}
	if _, err := io.Copy(out, file); err != nil {
		out.Close()
		writeErr(w, http.StatusInternalServerError, "chunk write: "+err.Error())
		return
	}
	out.Close()

	received := sess.MarkReceived(chunkNum)

	writeJSON(w, http.StatusOK, map[string]any{
		"chunk_number":    chunkNum,
		"received_chunks": received,
		"total_chunks":    sess.TotalChunks,
	})
}

func (h *Handler) complete(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	claims, err := h.verifyRequest(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	if claims.UploadID != id {
		writeErr(w, http.StatusForbidden, "upload_id mismatch")
		return
	}

	sess := h.store.Get(id)
	if sess == nil {
		writeErr(w, http.StatusNotFound, "unknown upload session")
		return
	}

	received := sess.Received()
	if received != sess.TotalChunks {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("got %d/%d chunks", received, sess.TotalChunks))
		return
	}

	job := worker.Job{
		UploadID:    sess.ID,
		Context:     sess.Context,
		FileName:    sess.FileName,
		MimeType:    sess.MimeType,
		FileSize:    sess.FileSize,
		TotalChunks: sess.TotalChunks,
		ScratchDir:  sess.ScratchDir,
	}

	if err := h.pool.Enqueue(job); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "queue full")
		return
	}

	// Session moves to the worker; handler forgets it.
	h.store.Delete(id)

	writeJSON(w, http.StatusAccepted, map[string]any{
		"upload_id": sess.ID,
		"status":    "queued",
	})
}

func (h *Handler) abort(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	claims, err := h.verifyRequest(r)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	if claims.UploadID != id {
		writeErr(w, http.StatusForbidden, "upload_id mismatch")
		return
	}

	sess := h.store.Get(id)
	if sess != nil {
		_ = os.RemoveAll(sess.ScratchDir)
		h.store.Delete(id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true})
}

func (h *Handler) verifyRequest(r *http.Request) (*auth.Claims, error) {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		return nil, errors.New("missing bearer token")
	}
	token := strings.TrimPrefix(header, "Bearer ")
	return auth.VerifyToken(token, h.cfg.TokenSecret)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeErr(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{
		"success": false,
		"message": message,
	})
}
