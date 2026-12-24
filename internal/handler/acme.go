package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/AoiTrace/subseek/internal/acme"
	"github.com/AoiTrace/subseek/internal/auth"
)

// ACMEHandler exposes certificate lifecycle management, issuance, deployment, and fingerprint scans.
type ACMEHandler struct {
	svc *acme.Service
}

// RegisterACMERoutes mounts all ACME certificate APIs (Admin only).
func RegisterACMERoutes(
	mux *http.ServeMux,
	tokenStore *auth.TokenStore,
	userRepo auth.UserRepository,
	svc *acme.Service,
) {
	if svc == nil || tokenStore == nil || userRepo == nil {
		panic("RegisterACMERoutes requires non-nil svc, tokenStore, and userRepo")
	}
	h := &ACMEHandler{svc: svc}
	admin := func(fn http.HandlerFunc) http.Handler {
		return auth.RequireAdmin(tokenStore, userRepo, fn)
	}

	mux.Handle("GET /api/acme/certificates", admin(h.listCerts))
	mux.Handle("POST /api/acme/certificates", admin(h.createCert))
	mux.Handle("GET /api/acme/certificates/{id}", admin(h.getCert))
	mux.Handle("PUT /api/acme/certificates/{id}", admin(h.updateCert))
	mux.Handle("DELETE /api/acme/certificates/{id}", admin(h.deleteCert))
	mux.Handle("POST /api/acme/certificates/{id}/issue", admin(h.issueCert))
	mux.Handle("POST /api/acme/certificates/{id}/renew", admin(h.issueCert))
	mux.Handle("POST /api/acme/certificates/{id}/deploy", admin(h.deployCert))
	mux.Handle("POST /api/acme/fingerprints/scan", admin(h.scanFingerprints))
}

func (h *ACMEHandler) listCerts(w http.ResponseWriter, r *http.Request) {
	list, err := h.svc.Store().ListCertificates(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"certificates": list})
}

func (h *ACMEHandler) getCert(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid certificate id")
		return
	}
	rec, err := h.svc.Store().GetCertificate(r.Context(), id)
	if err != nil {
		if errors.Is(err, acme.ErrCertificateNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, rec)
}

type acmeCertRequest struct {
	Domain          string              `json:"domain"`
	SANDomains      []string            `json:"san_domains"`
	Provider        string              `json:"provider"`
	KeyType         string              `json:"key_type"`
	ChallengeType   string              `json:"challenge_type"`
	DNSProvider     string              `json:"dns_provider"`
	DNSCredentials  map[string]string   `json:"dns_credentials,omitempty"`
	WebrootPath     string              `json:"webroot_path"`
	AutoRenew       *bool               `json:"auto_renew"`
	RenewBeforeDays int                 `json:"renew_before_days"`
	DeployTargets   []acme.DeployTarget `json:"deploy_targets"`
}

func validateACMEReq(req *acmeCertRequest) error {
	req.Domain = strings.ToLower(strings.TrimSpace(req.Domain))
	if req.Domain == "" {
		return errors.New("domain is required")
	}
	if req.Provider == "" {
		req.Provider = acme.ProviderLetsEncrypt
	}
	if req.Provider != acme.ProviderLetsEncrypt && req.Provider != acme.ProviderZeroSSL {
		return errors.New("provider must be letsencrypt or zerossl")
	}
	if req.KeyType == "" {
		req.KeyType = acme.KeyEC256
	}
	switch req.KeyType {
	case acme.KeyEC256, acme.KeyEC384, acme.KeyRSA2048, acme.KeyRSA4096:
	default:
		return errors.New("invalid key_type")
	}
	if req.ChallengeType == "" {
		req.ChallengeType = acme.ChallengeDNS01
	}
	switch req.ChallengeType {
	case acme.ChallengeDNS01, acme.ChallengeStandalone, acme.ChallengeWebroot:
	default:
		return errors.New("invalid challenge_type")
	}
	if strings.HasPrefix(req.Domain, "*.") && req.ChallengeType != acme.ChallengeDNS01 {
		return errors.New("wildcard domains require dns01 challenge")
	}
	return nil
}

func (h *ACMEHandler) createCert(w http.ResponseWriter, r *http.Request) {
	var req acmeCertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	if err := validateACMEReq(&req); err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	autoRenew := true
	if req.AutoRenew != nil {
		autoRenew = *req.AutoRenew
	}
	credsJSON := ""
	if len(req.DNSCredentials) > 0 {
		b, _ := json.Marshal(req.DNSCredentials)
		credsJSON = string(b)
	}
	rec := &acme.CertificateRecord{
		Domain:          req.Domain,
		SANDomains:      req.SANDomains,
		Provider:        req.Provider,
		KeyType:         req.KeyType,
		ChallengeType:   req.ChallengeType,
		DNSProvider:     req.DNSProvider,
		WebrootPath:     req.WebrootPath,
		AutoRenew:       autoRenew,
		RenewBeforeDays: req.RenewBeforeDays,
		DeployTargets:   req.DeployTargets,
	}
	if err := h.svc.Store().CreateCertificate(r.Context(), rec, credsJSON); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusCreated, rec)
}

func (h *ACMEHandler) updateCert(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid certificate id")
		return
	}
	existing, err := h.svc.Store().GetCertificate(r.Context(), id)
	if err != nil {
		if errors.Is(err, acme.ErrCertificateNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	var req acmeCertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	if err := validateACMEReq(&req); err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	existing.Domain = req.Domain
	existing.SANDomains = req.SANDomains
	existing.Provider = req.Provider
	existing.KeyType = req.KeyType
	existing.ChallengeType = req.ChallengeType
	existing.DNSProvider = req.DNSProvider
	existing.WebrootPath = req.WebrootPath
	if req.AutoRenew != nil {
		existing.AutoRenew = *req.AutoRenew
	}
	if req.RenewBeforeDays > 0 {
		existing.RenewBeforeDays = req.RenewBeforeDays
	}
	existing.DeployTargets = req.DeployTargets
	var credsPtr *string
	if req.DNSCredentials != nil {
		b, _ := json.Marshal(req.DNSCredentials)
		s := string(b)
		credsPtr = &s
	}
	if err := h.svc.Store().UpdateCertificate(r.Context(), existing, credsPtr); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, existing)
}

func (h *ACMEHandler) deleteCert(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid certificate id")
		return
	}
	if err := h.svc.Store().DeleteCertificate(r.Context(), id); err != nil {
		if errors.Is(err, acme.ErrCertificateNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

func (h *ACMEHandler) issueCert(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid certificate id")
		return
	}
	rec, err := h.svc.Issue(r.Context(), id)
	if err != nil {
		if errors.Is(err, acme.ErrCertificateNotFound) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusBadGateway, err)
		return
	}
	respondJSON(w, http.StatusOK, rec)
}

func (h *ACMEHandler) deployCert(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeBadRequest(w, "invalid certificate id")
		return
	}
	n, err := h.svc.DeployCertificate(r.Context(), id)
	if err != nil {
		writeBadRequest(w, err.Error())
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"deployed": n})
}

func (h *ACMEHandler) scanFingerprints(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Targets []acme.FingerprintCheckTarget `json:"targets"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeBadRequest(w, "invalid request body")
		return
	}
	results := h.svc.ScanAndRepairFingerprints(r.Context(), req.Targets)
	respondJSON(w, http.StatusOK, map[string]any{"results": results})
}
