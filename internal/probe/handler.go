package probe

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/AoiTrace/subseek/internal/auth"
)

const maxAdminBodyBytes = 1 << 20 // 1 MiB

// RegisterRoutes mounts all public probe/disguise APIs and admin probe center APIs onto mux.
func RegisterRoutes(mux *http.ServeMux, tokenStore *auth.TokenStore, userRepo auth.UserRepository, svc *Service) {
	if mux == nil {
		panic("probe.RegisterRoutes requires non-nil ServeMux")
	}
	if tokenStore == nil || userRepo == nil {
		panic("probe.RegisterRoutes requires non-nil auth dependencies")
	}
	if svc == nil {
		panic("probe.RegisterRoutes requires non-nil probe.Service")
	}

	// --- Public / External Probe Endpoints ---
	mux.HandleFunc("GET /api/public/probe-mode", svc.handlePublicMode)
	mux.HandleFunc("GET /api/public/probe-servers", svc.handlePublicServers)
	mux.HandleFunc("GET /api/public/probe-ws", svc.handlePublicWS)
	mux.HandleFunc("GET /api/public/probe-series", svc.handlePublicSeries)

	// --- Admin Probe Center Endpoints ---
	admin := func(h http.HandlerFunc) http.Handler {
		return auth.RequireAdmin(tokenStore, userRepo, h)
	}
	mux.Handle("GET /api/admin/probe-center/settings", admin(svc.handleAdminGetSettings))
	mux.Handle("PUT /api/admin/probe-center/settings", admin(svc.handleAdminUpdateSettings))
	mux.Handle("POST /api/admin/probe-center/token/rotate", admin(svc.handleAdminRotateToken))
	mux.Handle("GET /api/admin/probe-center/overview", admin(svc.handleAdminOverview))
	mux.Handle("GET /api/admin/probe-center/insights", admin(svc.handleAdminInsights))
	mux.Handle("GET /api/admin/probe-center/series", admin(svc.handleAdminSeries))
	mux.Handle("POST /api/admin/probe-center/netcheck", admin(svc.handleAdminNetcheck))
	mux.Handle("POST /api/admin/probe-center/netcheck/ingest", admin(svc.handleAdminIngestNetcheck))
	mux.Handle("GET /api/admin/probe-center/alerts", admin(svc.handleAdminAlerts))
	mux.Handle("POST /api/admin/probe-center/alerts/{id}/ack", admin(svc.handleAdminAckAlert))
	mux.Handle("GET /api/admin/probe-center/gfw", admin(svc.handleAdminGFW))
	mux.Handle("GET /api/admin/probe-center/unlock-catalog", admin(svc.handleAdminUnlockCatalog))
}

func (s *Service) handlePublicMode(w http.ResponseWriter, r *http.Request) {
	mode, err := s.GetPublicMode(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, mode)
}

func (s *Service) authorizePublic(w http.ResponseWriter, r *http.Request, allowSubproto bool) (string, bool) {
	st, err := s.store.GetSettings(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return "", false
	}
	tok, subproto := ExtractProbeToken(r, allowSubproto)
	code, msg := AuthorizePublicAccess(st, tok)
	if code != http.StatusOK {
		writeJSONError(w, code, msg)
		return "", false
	}
	return subproto, true
}

func (s *Service) handlePublicServers(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authorizePublic(w, r, false); !ok {
		return
	}
	servers, err := s.ListPublicServers(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"servers":    servers,
		"updated_at": s.now().Format(time.RFC3339),
	})
}

func seriesWindowFromQuery(r *http.Request) string {
	if w := strings.TrimSpace(r.URL.Query().Get("window")); w != "" {
		return w
	}
	return strings.TrimSpace(r.URL.Query().Get("range"))
}

func (s *Service) handlePublicSeries(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.authorizePublic(w, r, false); !ok {
		return
	}
	serverID, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("server_id")), 10, 64)
	if err != nil || serverID <= 0 {
		writeJSONError(w, http.StatusBadRequest, "valid server_id is required")
		return
	}
	series, err := s.GetSeries(r.Context(), serverID, seriesWindowFromQuery(r))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, series)
}

func (s *Service) handlePublicWS(w http.ResponseWriter, r *http.Request) {
	subproto, ok := s.authorizePublic(w, r, true)
	if !ok {
		return
	}
	if !s.wsHub.reserve() {
		writeJSONError(w, http.StatusServiceUnavailable, "probe websocket connection limit reached")
		return
	}

	checkOrigin := s.wsCheckOrigin
	if checkOrigin == nil {
		checkOrigin = func(req *http.Request) bool { return true }
	}
	upgrader := websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 4096,
		CheckOrigin:     checkOrigin,
	}
	var respHeader http.Header
	if subproto != "" {
		respHeader = http.Header{}
		respHeader.Set("Sec-WebSocket-Protocol", subproto)
	}
	conn, err := upgrader.Upgrade(w, r, respHeader)
	if err != nil {
		s.wsHub.releaseReservation()
		return
	}

	conn.SetReadLimit(1024)
	_ = conn.SetReadDeadline(time.Now().Add(65 * time.Second))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(65 * time.Second))
	})

	client := s.wsHub.attachReserved(conn)
	if client == nil {
		_ = conn.Close()
		return
	}
	defer s.wsHub.remove(client)

	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
	}
}

func (s *Service) handleAdminGetSettings(w http.ResponseWriter, r *http.Request) {
	st, err := s.GetSettings(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"settings":          st,
		"scheduler_running": s.SchedulerRunning(),
		"ws_clients":        s.WSClientCount(),
	})
}

func (s *Service) handleAdminUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var patch PortalSettingsUpdate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAdminBodyBytes)).Decode(&patch); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	st, err := s.UpdateSettings(r.Context(), patch)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"settings":          st,
		"scheduler_running": s.SchedulerRunning(),
		"ws_clients":        s.WSClientCount(),
	})
}

func (s *Service) handleAdminRotateToken(w http.ResponseWriter, r *http.Request) {
	raw, prefix, err := s.RotateToken(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":              raw,
		"probe_token_prefix": prefix,
		"header":             HeaderProbeToken,
	})
}

func (s *Service) handleAdminOverview(w http.ResponseWriter, r *http.Request) {
	ov, err := s.GetOverview(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

func (s *Service) handleAdminInsights(w http.ResponseWriter, r *http.Request) {
	insights, err := s.ComputeInsights(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, insights)
}

func (s *Service) handleAdminSeries(w http.ResponseWriter, r *http.Request) {
	serverID, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("server_id")), 10, 64)
	if err != nil || serverID <= 0 {
		writeJSONError(w, http.StatusBadRequest, "valid server_id is required")
		return
	}
	series, err := s.GetSeries(r.Context(), serverID, seriesWindowFromQuery(r))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, series)
}

func (s *Service) handleAdminNetcheck(w http.ResponseWriter, r *http.Request) {
	var req NetcheckRunRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAdminBodyBytes)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
	}
	summary, err := s.RunNetcheckNow(r.Context(), req)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (s *Service) handleAdminIngestNetcheck(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		ServerID   int64          `json:"server_id"`
		ServerName string         `json:"server_name"`
		SourceID   string         `json:"source_id"`
		Result     NetcheckResult `json:"result"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAdminBodyBytes)).Decode(&payload); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	alerts, gfwEvts, err := s.IngestNetcheckResult(r.Context(), payload.ServerID, payload.ServerName, payload.SourceID, payload.Result)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"new_alerts": alerts,
		"gfw_events": gfwEvts,
	})
}

func (s *Service) handleAdminAlerts(w http.ResponseWriter, r *http.Request) {
	onlyUnacked := r.URL.Query().Get("unacked") == "1" || strings.EqualFold(r.URL.Query().Get("unacked"), "true")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	alerts, err := s.ListAlerts(r.Context(), onlyUnacked, limit)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if alerts == nil {
		alerts = []AlertRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"alerts": alerts})
}

func (s *Service) handleAdminAckAlert(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSONError(w, http.StatusBadRequest, "invalid alert id")
		return
	}
	ok, err := s.AcknowledgeAlert(r.Context(), id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeJSONError(w, http.StatusNotFound, "alert not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleAdminGFW(w http.ResponseWriter, r *http.Request) {
	states, events, err := s.ListGFW(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if states == nil {
		states = []GFWStateRecord{}
	}
	if events == nil {
		events = []GFWEventRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"states": states,
		"events": events,
	})
}

func (s *Service) handleAdminUnlockCatalog(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": CanonicalUnlockItems})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}
