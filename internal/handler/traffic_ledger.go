package handler

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/AoiTrace/subseek/internal/auth"
	"github.com/AoiTrace/subseek/internal/ledger"
)

// RegisterTrafficLedgerRoutes mounts the 4 traffic dashboard views, 8-dimension ledger query API,
// safe streaming CSV export, and IDOR-protected user ledger endpoints onto mux.
func RegisterTrafficLedgerRoutes(mux *http.ServeMux, tokenStore *auth.TokenStore, userRepo auth.UserRepository, svc *ledger.Service) {
	if mux == nil || tokenStore == nil || userRepo == nil || svc == nil {
		panic("RegisterTrafficLedgerRoutes requires mux, tokenStore, userRepo, and ledger service")
	}

	// Admin 8-dimension ledger & CSV export
	mux.Handle("/api/traffic-ledger", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		f := parseLedgerFilter(r, true)
		page, err := svc.QueryLedger(r.Context(), f)
		if err != nil {
			writeLedgerError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, page)
	})))
	mux.Handle("/api/traffic-ledger/export.csv", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		f := parseLedgerFilter(r, true)
		serveLedgerCSV(w, r, svc, f)
	})))

	// Admin 4 dashboard views
	mux.Handle("/api/traffic-dashboard/overview", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		view, err := svc.GetOverview(r.Context(), parseLedgerFilter(r, true))
		if err != nil {
			writeLedgerError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, view)
	})))
	mux.Handle("/api/traffic-dashboard/quota-forecast", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		lookback, _ := strconv.Atoi(r.URL.Query().Get("lookback_days"))
		view, err := svc.GetServerQuotaForecast(r.Context(), lookback)
		if err != nil {
			writeLedgerError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, view)
	})))
	mux.Handle("/api/traffic-dashboard/renewal-calendar", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		days, _ := strconv.Atoi(r.URL.Query().Get("days"))
		view, err := svc.GetRenewalCalendar(r.Context(), days)
		if err != nil {
			writeLedgerError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, view)
	})))
	mux.Handle("/api/traffic-dashboard/node-treemap", auth.RequireAdmin(tokenStore, userRepo, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		view, err := svc.GetNodeTreemap(r.Context(), parseLedgerFilter(r, true))
		if err != nil {
			writeLedgerError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, view)
	})))

	// User self-service ledger endpoints (strict IDOR protection!)
	mux.Handle("/api/user/traffic-ledger", auth.RequireToken(tokenStore, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		f, ok := parseUserScopedLedgerFilter(w, r, svc)
		if !ok {
			return
		}
		page, err := svc.QueryLedger(r.Context(), f)
		if err != nil {
			writeLedgerError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, page)
	})))
	mux.Handle("/api/user/traffic-ledger/export.csv", auth.RequireToken(tokenStore, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			methodNotAllowed(w, http.MethodGet)
			return
		}
		f, ok := parseUserScopedLedgerFilter(w, r, svc)
		if !ok {
			return
		}
		serveLedgerCSV(w, r, svc, f)
	})))
}

func parseLedgerFilter(r *http.Request, allowUsernameParam bool) ledger.Filter {
	q := r.URL.Query()
	srvID, _ := strconv.ParseInt(q.Get("server_id"), 10, 64)
	upID, _ := strconv.ParseInt(q.Get("user_package_id"), 10, 64)
	inID, _ := strconv.ParseInt(q.Get("inbound_id"), 10, 64)
	page, _ := strconv.Atoi(q.Get("page"))
	pageSize, _ := strconv.Atoi(q.Get("page_size"))

	f := ledger.Filter{
		Dimension:     strings.ToLower(strings.TrimSpace(q.Get("dimension"))),
		StartDate:     strings.TrimSpace(q.Get("start_date")),
		EndDate:       strings.TrimSpace(q.Get("end_date")),
		ServerID:      srvID,
		UserPackageID: upID,
		InboundID:     inID,
		SortBy:        strings.TrimSpace(q.Get("sort_by")),
		SortDir:       strings.TrimSpace(q.Get("sort_dir")),
		Page:          page,
		PageSize:      pageSize,
	}
	if allowUsernameParam {
		f.Username = strings.TrimSpace(q.Get("username"))
	}
	return f
}

func parseUserScopedLedgerFilter(w http.ResponseWriter, r *http.Request, svc *ledger.Service) (ledger.Filter, bool) {
	username := auth.UsernameFromContext(r.Context())
	if username == "" {
		auth.WriteUnauthorizedResponse(w)
		return ledger.Filter{}, false
	}
	f := parseLedgerFilter(r, false)
	// Always force authenticated username; ignore any query param username.
	f.Username = username

	if f.Dimension == "" {
		f.Dimension = ledger.DimUser
	}
	// Host-level NIC reconciliation is admin-only.
	if f.Dimension == ledger.DimUnattributed {
		writeError(w, http.StatusForbidden, errors.New("forbidden dimension"))
		return ledger.Filter{}, false
	}
	if f.UserPackageID > 0 {
		owns, err := svc.VerifyUserPackageOwner(r.Context(), f.UserPackageID, username)
		if err != nil {
			writeLedgerError(w, err)
			return ledger.Filter{}, false
		}
		if !owns {
			writeError(w, http.StatusForbidden, errors.New("forbidden"))
			return ledger.Filter{}, false
		}
	}
	return f, true
}

func serveLedgerCSV(w http.ResponseWriter, r *http.Request, svc *ledger.Service, f ledger.Filter) {
	dim := f.Dimension
	if dim == "" {
		dim = ledger.DimServer
	}
	// Validate dimension before sending 200 CSV headers.
	if _, err := svc.QueryLedger(r.Context(), ledger.Filter{Dimension: dim, Page: 1, PageSize: 1}); err != nil {
		writeLedgerError(w, err)
		return
	}
	includeBOM := true
	if raw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("bom"))); raw == "0" || raw == "false" {
		includeBOM = false
	}
	safeDim := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, dim)
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="traffic-ledger-%s.csv"`, safeDim))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = svc.WriteLedgerCSV(r.Context(), w, f, includeBOM)
}

func writeLedgerError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ledger.ErrInvalidDimension), errors.Is(err, ledger.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, err)
	case errors.Is(err, ledger.ErrForbidden):
		writeError(w, http.StatusForbidden, err)
	default:
		writeError(w, http.StatusInternalServerError, err)
	}
}
