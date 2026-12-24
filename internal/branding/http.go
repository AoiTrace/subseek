package branding

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
)

const maxBodyBytes = 512 * 1024

// RegisterRoutes registers public branding/CSS endpoints and admin customization routes.
func (s *Service) RegisterRoutes(mux *http.ServeMux, requireAdmin func(http.Handler) http.Handler) {
	if mux == nil {
		panic("branding.RegisterRoutes requires mux")
	}
	if requireAdmin == nil {
		requireAdmin = func(h http.Handler) http.Handler { return h }
	}

	mux.HandleFunc("/api/public/branding", s.handlePublicBranding)
	mux.HandleFunc("/api/public/custom.css", s.handlePublicCustomCSS)

	mux.Handle("/api/admin/branding", requireAdmin(http.HandlerFunc(s.handleAdminBranding)))
	mux.Handle("/api/admin/branding/css-profiles", requireAdmin(http.HandlerFunc(s.handleAdminProfiles)))
	mux.Handle("/api/admin/branding/css-profiles/", requireAdmin(http.HandlerFunc(s.handleAdminProfileItem)))
}

func (s *Service) handlePublicBranding(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	cfg, err := s.GetConfig(r.Context())
	if err != nil {
		writeBrandingError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cfg)
}

func (s *Service) handlePublicCustomCSS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	css, err := s.BuildCombinedCSS(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, css)
}

func (s *Service) handleAdminBranding(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg, err := s.GetConfig(r.Context())
		if err != nil {
			writeBrandingError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, cfg)
	case http.MethodPut:
		var req UpdateBrandConfigRequest
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		cfg, err := s.UpdateConfig(r.Context(), req)
		if err != nil {
			writeBrandingError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, cfg)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Service) handleAdminProfiles(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		list, err := s.ListCSSProfiles(r.Context())
		if err != nil {
			writeBrandingError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"profiles": list})
	case http.MethodPost:
		var req UpsertCSSProfileRequest
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		p, err := s.CreateCSSProfile(r.Context(), req)
		if err != nil {
			writeBrandingError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, p)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Service) handleAdminProfileItem(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/admin/branding/css-profiles/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid profile id"})
		return
	}
	if len(parts) == 2 && parts[1] == "sync" {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		p, err := s.SyncRemoteCSSProfile(r.Context(), id)
		if err != nil {
			writeBrandingError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, p)
		return
	}
	switch r.Method {
	case http.MethodGet:
		p, err := s.GetCSSProfile(r.Context(), id)
		if err != nil {
			writeBrandingError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, p)
	case http.MethodPut:
		var req UpsertCSSProfileRequest
		if err := decodeJSON(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		p, err := s.UpdateCSSProfile(r.Context(), id, req)
		if err != nil {
			writeBrandingError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, p)
	case http.MethodDelete:
		if err := s.DeleteCSSProfile(r.Context(), id); err != nil {
			writeBrandingError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func writeBrandingError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, ErrInvalidTheme), errors.Is(err, ErrInvalidAssetURL),
		errors.Is(err, ErrInvalidSourceType), errors.Is(err, ErrCSSTooLarge),
		errors.Is(err, ErrCSSContentType):
		code = http.StatusBadRequest
	case errors.Is(err, ErrSSRFBlocked):
		code = http.StatusForbidden
	case errors.Is(err, ErrCSSFetchFailed):
		code = http.StatusBadGateway
	case errors.Is(err, ErrNotFound):
		code = http.StatusNotFound
	}
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func decodeJSON(r *http.Request, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
