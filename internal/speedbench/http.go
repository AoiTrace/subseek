package speedbench

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/AoiTrace/subseek/internal/auth"
)

// RegisterRoutes mounts all /api/admin/speedbench/* endpoints onto mux.
func (s *Service) RegisterRoutes(mux *http.ServeMux, tokenStore *auth.TokenStore, userRepo auth.UserRepository) {
	if mux == nil || tokenStore == nil || userRepo == nil {
		panic("speedbench.RegisterRoutes requires mux, tokenStore, and userRepo")
	}

	mux.Handle("/api/admin/speedbench/meta", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleMeta)))
	mux.Handle("/api/admin/speedbench/batches", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleBatches)))
	mux.Handle("/api/admin/speedbench/batches/", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleBatchItem)))
	mux.Handle("/api/admin/speedbench/history", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleHistory)))
	mux.Handle("/api/admin/speedbench/latest", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleLatest)))
	mux.Handle("/api/admin/speedbench/template-diff", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleTemplateDiff)))
	mux.Handle("/api/admin/speedbench/templates", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(s.handleTemplates)))
}

func (s *Service) handleMeta(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	testers, err := s.listTesters(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	nodes, err := s.listNodes(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"threads_options":     ValidThreads,
		"packet_sizes_mb":     ValidPacketSizesMB,
		"default_threads":     DefaultThreads,
		"default_packet_mb":   DefaultPacketSizeMB,
		"default_duration_s":  DefaultDurationSec,
		"cf_probe_url":        s.cfProbeURL,
		"cf_samples":          DefaultCFSamples,
		"active_workers":      s.ActiveBatchWorkers(),
		"testers":             testers,
		"nodes":               nodes,
		"supported_formats":   []string{"clash", "sing-box", "surge", "loon", "quantumult-x"},
	})
}

func (s *Service) handleBatches(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		list, err := s.ListBatches(r.Context(), limit)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"batches": list})
	case http.MethodPost:
		var req BatchCreateRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, errors.New("invalid JSON payload"))
			return
		}
		job, err := s.CreateAndStartBatch(r.Context(), req, auth.UsernameFromContext(r.Context()))
		if err != nil {
			writeJSONError(w, statusForError(err), err)
			return
		}
		writeJSON(w, http.StatusCreated, job)
	default:
		writeMethodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

func (s *Service) handleBatchItem(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/admin/speedbench/batches/"), "/")
	if rest == "" {
		writeJSONError(w, http.StatusNotFound, ErrNotFound)
		return
	}
	parts := strings.Split(rest, "/")
	batchID := parts[0]

	if len(parts) == 2 && parts[1] == "cancel" {
		if r.Method != http.MethodPost {
			writeMethodNotAllowed(w, http.MethodPost)
			return
		}
		job, err := s.CancelBatch(r.Context(), batchID)
		if err != nil {
			writeJSONError(w, statusForError(err), err)
			return
		}
		writeJSON(w, http.StatusOK, job)
		return
	}
	if len(parts) != 1 || r.Method != http.MethodGet {
		writeJSONError(w, http.StatusNotFound, ErrNotFound)
		return
	}
	job, err := s.GetBatch(r.Context(), batchID)
	if err != nil {
		writeJSONError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Service) handleHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	nodeID, _ := strconv.ParseInt(r.URL.Query().Get("node_id"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 30
	}
	points, err := s.ListHistory(r.Context(), nodeID, limit)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"history": points})
}

func (s *Service) handleLatest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	points, err := s.ListLatest(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": points})
}

func (s *Service) handleTemplateDiff(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	var req TemplateRenderRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, errors.New("invalid JSON payload"))
		return
	}
	diff, err := s.ComputeTemplateDiff(r.Context(), req)
	if err != nil {
		writeJSONError(w, statusForError(err), err)
		return
	}
	writeJSON(w, http.StatusOK, diff)
}

func (s *Service) handleTemplates(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	list, err := s.listTemplates(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": list})
}

func statusForError(err error) int {
	switch {
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrInvalidInput):
		return http.StatusBadRequest
	case errors.Is(err, ErrTesterOffline):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]any{"error": err.Error()})
}

func writeMethodNotAllowed(w http.ResponseWriter, allowed ...string) {
	w.Header().Set("Allow", strings.Join(allowed, ", "))
	writeJSONError(w, http.StatusMethodNotAllowed, errors.New("method not allowed"))
}
