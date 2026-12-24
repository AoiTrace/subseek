package federation

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// RegisterRoutes registers both admin federation endpoints and the /api/child/* ECDH gateway.
func (s *Service) RegisterRoutes(mux *http.ServeMux, requireAdmin func(http.Handler) http.Handler) {
	if mux == nil {
		panic("federation.RegisterRoutes requires mux")
	}
	if requireAdmin == nil {
		requireAdmin = func(h http.Handler) http.Handler { return h }
	}

	// Owner-side admin API
	mux.Handle("/api/admin/federation/identity", requireAdmin(http.HandlerFunc(s.handleAdminIdentity)))
	mux.Handle("/api/admin/federation/shares", requireAdmin(http.HandlerFunc(s.handleAdminShares)))
	mux.Handle("/api/admin/federation/shares/", requireAdmin(http.HandlerFunc(s.handleAdminShareItem)))

	// Consumer-side admin API
	mux.Handle("/api/admin/federation/peers", requireAdmin(http.HandlerFunc(s.handleAdminPeers)))
	mux.Handle("/api/admin/federation/peers/", requireAdmin(http.HandlerFunc(s.handleAdminPeerItem)))

	// Cross-master whitelisted encrypted gateway (/api/child/*)
	mux.HandleFunc("/api/child/", s.handleChildGateway)
}

func (s *Service) handleAdminIdentity(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	_, info, err := s.EnsureIdentity(r.Context())
	if err != nil {
		writeFedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Service) handleAdminShares(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		shares, err := s.ListShares(r.Context())
		if err != nil {
			writeFedError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"shares": shares})
	case http.MethodPost:
		var req CreateShareRequest
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		res, err := s.CreateShare(r.Context(), req)
		if err != nil {
			writeFedError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, res)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Service) handleAdminShareItem(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/admin/federation/shares/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid share id"})
		return
	}
	sub := ""
	if len(parts) > 1 {
		sub = parts[1]
	}
	switch sub {
	case "":
		switch r.Method {
		case http.MethodGet:
			sh, err := s.GetShare(r.Context(), id)
			if err != nil {
				writeFedError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, sh)
		case http.MethodPut:
			var req UpdateShareRequest
			if err := decodeJSONBody(r, &req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			sh, err := s.UpdateShare(r.Context(), id, req)
			if err != nil {
				writeFedError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, sh)
		case http.MethodDelete:
			if err := s.DeleteShare(r.Context(), id); err != nil {
				writeFedError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		}
	case "revoke":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		var req struct {
			CleanupInbounds bool `json:"cleanup_inbounds"`
		}
		_ = decodeJSONBody(r, &req)
		deleted, err := s.RevokeShare(r.Context(), id, req.CleanupInbounds)
		if err != nil {
			writeFedError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": true, "cleaned_inbounds": deleted})
	case "cleanup":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		deleted, err := s.CleanupShareInbounds(r.Context(), id)
		if err != nil {
			writeFedError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cleaned_inbounds": deleted})
	case "inbounds":
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		list, err := s.ListShareInbounds(r.Context(), id)
		if err != nil {
			writeFedError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"inbounds": list})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

func (s *Service) handleAdminPeers(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		peers, err := s.ListPeers(r.Context())
		if err != nil {
			writeFedError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"peers": peers})
	case http.MethodPost:
		var req CreatePeerRequest
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		peer, err := s.CreatePeer(r.Context(), req)
		if err != nil {
			writeFedError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, peer)
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Service) handleAdminPeerItem(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/api/admin/federation/peers/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid peer id"})
		return
	}
	sub := ""
	if len(parts) > 1 {
		sub = parts[1]
	}
	switch sub {
	case "":
		switch r.Method {
		case http.MethodGet:
			p, err := s.GetPeer(r.Context(), id)
			if err != nil {
				writeFedError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, p)
		case http.MethodPut:
			var req UpdatePeerRequest
			if err := decodeJSONBody(r, &req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			p, err := s.UpdatePeer(r.Context(), id, req)
			if err != nil {
				writeFedError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, p)
		case http.MethodDelete:
			if err := s.DeletePeer(r.Context(), id); err != nil {
				writeFedError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		}
	case "sync":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		p, err := s.SyncPeer(r.Context(), id)
		if err != nil {
			writeFedError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, p)
	case "traffic":
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		t, err := s.PeerGetTraffic(r.Context(), id)
		if err != nil {
			writeFedError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, t)
	case "inbounds":
		switch r.Method {
		case http.MethodGet:
			list, err := s.PeerListInbounds(r.Context(), id)
			if err != nil {
				writeFedError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"inbounds": list})
		case http.MethodPost, http.MethodPut:
			var req Inbound
			if err := decodeJSONBody(r, &req); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			out, err := s.PeerUpsertInbound(r.Context(), id, r.Method, req)
			if err != nil {
				writeFedError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, out)
		case http.MethodDelete:
			tag := strings.TrimSpace(r.URL.Query().Get("tag"))
			if err := s.PeerDeleteInbound(r.Context(), id, tag); err != nil {
				writeFedError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		default:
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		}
	case "users":
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		var req struct {
			Users []UserCredential `json:"users"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := s.PeerSyncUsers(r.Context(), id, req.Users); err != nil {
			writeFedError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

// handleChildGateway enforces strict path whitelisting, SHA-256 token verification,
// ±300s timestamp + nonce anti-replay, and X25519 ECDH + HKDF-SHA256 + AES-256-GCM encryption.
func (s *Service) handleChildGateway(w http.ResponseWriter, r *http.Request) {
	if s.deps.RequireHTTPS && r.TLS == nil && !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": ErrInsecureTransport.Error()})
		return
	}

	path := r.URL.Path
	switch path {
	case "/api/child/handshake", "/api/child/status", "/api/child/inbounds", "/api/child/users", "/api/child/traffic":
	default:
		writeJSON(w, http.StatusForbidden, map[string]string{"error": ErrForbiddenPath.Error()})
		return
	}

	now := s.nowFn().UTC()
	tsStr := strings.TrimSpace(r.Header.Get(HeaderFedTimestamp))
	if err := validateTimestamp(tsStr, now, DefaultTimestampWindow); err != nil {
		writeFedError(w, err)
		return
	}
	nonceHex := strings.ToLower(strings.TrimSpace(r.Header.Get(HeaderFedNonce)))
	nonceBytes, err := decodeNonceHex(nonceHex)
	if err != nil {
		writeFedError(w, err)
		return
	}
	rawToken := strings.TrimSpace(r.Header.Get(HeaderFedToken))
	sh, err := s.AuthenticateShareToken(r.Context(), rawToken)
	if err != nil {
		writeFedError(w, err)
		return
	}
	if err := s.nonces.CheckAndRecord(HashToken(rawToken)+":"+nonceHex, now); err != nil {
		writeFedError(w, err)
		return
	}

	priv, idInfo, err := s.EnsureIdentity(r.Context())
	if err != nil {
		writeFedError(w, err)
		return
	}

	if path == "/api/child/handshake" {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		var req HandshakeRequest
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if _, err := DecodePublicKey(req.ConsumerPub); err != nil {
			writeFedError(w, err)
			return
		}
		if strings.TrimSpace(req.Prefix) != "" && strings.TrimSpace(req.Prefix) != sh.FixedInboundPrefix {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": ErrPrefixViolation.Error()})
			return
		}
		_, _ = s.db.ExecContext(r.Context(), `UPDATE federation_shares SET consumer_pub_key = ?, updated_at = ? WHERE id = ?`,
			strings.TrimSpace(req.ConsumerPub), now, sh.ID)
		writeJSON(w, http.StatusOK, HandshakeResponse{
			Protocol:           ProtocolVersion,
			OwnerPub:           idInfo.PublicKey,
			FixedInboundPrefix: sh.FixedInboundPrefix,
			Limits:             s.BuildTrafficSummary(r.Context(), sh),
		})
		return
	}

	// All post-handshake endpoints require X25519 ECDH + HKDF-SHA256 + AES-256-GCM.
	clientPubB64 := strings.TrimSpace(r.Header.Get(HeaderFedClientPub))
	if clientPubB64 == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": ErrMissingHeader.Error()})
		return
	}
	clientPub, err := DecodePublicKey(clientPubB64)
	if err != nil {
		writeFedError(w, err)
		return
	}
	reqKey, respKey, err := DeriveSessionKeys(priv, clientPub, nonceBytes)
	if err != nil {
		writeFedError(w, err)
		return
	}

	reqURI := r.URL.RequestURI()
	authMAC := strings.TrimSpace(r.Header.Get(HeaderFedAuth))
	if authMAC == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": ErrMissingHeader.Error()})
		return
	}
	if !VerifyRequestMAC(reqKey, requestAAD(r.Method, reqURI, tsStr, nonceHex), authMAC) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": ErrDecryptFailed.Error()})
		return
	}
	var decryptedBody []byte
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		rawBody, err := io.ReadAll(io.LimitReader(r.Body, MaxRequestBodyBytes))
		if err != nil {
			writeEncryptedJSON(w, http.StatusBadRequest, respKey, reqURI, tsStr, nonceHex, map[string]string{"error": err.Error()})
			return
		}
		var env EncryptedEnvelope
		if err := json.Unmarshal(rawBody, &env); err != nil || env.Ciphertext == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": ErrDecryptFailed.Error()})
			return
		}
		decryptedBody, err = OpenEnvelope(reqKey, env, requestAAD(r.Method, reqURI, tsStr, nonceHex))
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
			return
		}
	}

	switch path {
	case "/api/child/status", "/api/child/traffic":
		if r.Method != http.MethodGet {
			writeEncryptedJSON(w, http.StatusMethodNotAllowed, respKey, reqURI, tsStr, nonceHex, map[string]string{"error": "method not allowed"})
			return
		}
		summary := s.BuildTrafficSummary(r.Context(), sh)
		writeEncryptedJSON(w, http.StatusOK, respKey, reqURI, tsStr, nonceHex, summary)

	case "/api/child/inbounds":
		switch r.Method {
		case http.MethodGet:
			list, err := s.ListShareInbounds(r.Context(), sh.ID)
			if err != nil {
				writeEncryptedError(w, respKey, reqURI, tsStr, nonceHex, err)
				return
			}
			writeEncryptedJSON(w, http.StatusOK, respKey, reqURI, tsStr, nonceHex, map[string]any{"inbounds": list})
		case http.MethodPost:
			var req Inbound
			if err := json.Unmarshal(decryptedBody, &req); err != nil {
				writeEncryptedJSON(w, http.StatusBadRequest, respKey, reqURI, tsStr, nonceHex, map[string]string{"error": "invalid inbound json"})
				return
			}
			out, err := s.UpsertChildInbound(r.Context(), sh, req, true)
			if err != nil {
				writeEncryptedError(w, respKey, reqURI, tsStr, nonceHex, err)
				return
			}
			writeEncryptedJSON(w, http.StatusCreated, respKey, reqURI, tsStr, nonceHex, out)
		case http.MethodPut:
			var req Inbound
			if err := json.Unmarshal(decryptedBody, &req); err != nil {
				writeEncryptedJSON(w, http.StatusBadRequest, respKey, reqURI, tsStr, nonceHex, map[string]string{"error": "invalid inbound json"})
				return
			}
			out, err := s.UpsertChildInbound(r.Context(), sh, req, false)
			if err != nil {
				writeEncryptedError(w, respKey, reqURI, tsStr, nonceHex, err)
				return
			}
			writeEncryptedJSON(w, http.StatusOK, respKey, reqURI, tsStr, nonceHex, out)
		case http.MethodDelete:
			tag := strings.TrimSpace(r.URL.Query().Get("tag"))
			if err := s.DeleteChildInbound(r.Context(), sh, tag); err != nil {
				writeEncryptedError(w, respKey, reqURI, tsStr, nonceHex, err)
				return
			}
			writeEncryptedJSON(w, http.StatusOK, respKey, reqURI, tsStr, nonceHex, map[string]any{"ok": true})
		default:
			writeEncryptedJSON(w, http.StatusMethodNotAllowed, respKey, reqURI, tsStr, nonceHex, map[string]string{"error": "method not allowed"})
		}

	case "/api/child/users":
		switch r.Method {
		case http.MethodGet:
			users, err := s.ListChildUsers(r.Context(), sh)
			if err != nil {
				writeEncryptedError(w, respKey, reqURI, tsStr, nonceHex, err)
				return
			}
			writeEncryptedJSON(w, http.StatusOK, respKey, reqURI, tsStr, nonceHex, map[string]any{"users": users})
		case http.MethodPost:
			var req struct {
				Users []UserCredential `json:"users"`
			}
			if err := json.Unmarshal(decryptedBody, &req); err != nil {
				writeEncryptedJSON(w, http.StatusBadRequest, respKey, reqURI, tsStr, nonceHex, map[string]string{"error": "invalid users json"})
				return
			}
			if err := s.SyncChildUsers(r.Context(), sh, req.Users); err != nil {
				writeEncryptedError(w, respKey, reqURI, tsStr, nonceHex, err)
				return
			}
			writeEncryptedJSON(w, http.StatusOK, respKey, reqURI, tsStr, nonceHex, map[string]any{"ok": true, "synced": len(req.Users)})
		case http.MethodDelete:
			tag := strings.TrimSpace(r.URL.Query().Get("inbound_tag"))
			email := strings.TrimSpace(r.URL.Query().Get("email"))
			if err := s.DeleteChildUser(r.Context(), sh, tag, email); err != nil {
				writeEncryptedError(w, respKey, reqURI, tsStr, nonceHex, err)
				return
			}
			writeEncryptedJSON(w, http.StatusOK, respKey, reqURI, tsStr, nonceHex, map[string]any{"ok": true})
		default:
			writeEncryptedJSON(w, http.StatusMethodNotAllowed, respKey, reqURI, tsStr, nonceHex, map[string]string{"error": "method not allowed"})
		}
	}
}

func errorStatusCode(err error) int {
	switch {
	case errors.Is(err, ErrTokenInvalid), errors.Is(err, ErrMissingHeader),
		errors.Is(err, ErrInvalidTimestamp), errors.Is(err, ErrInvalidNonce),
		errors.Is(err, ErrReplayNonce), errors.Is(err, ErrDecryptFailed):
		return http.StatusUnauthorized
	case errors.Is(err, ErrTokenRevoked), errors.Is(err, ErrPrefixViolation),
		errors.Is(err, ErrReshareForbidden), errors.Is(err, ErrForbiddenPath),
		errors.Is(err, ErrPortOutOfRange), errors.Is(err, ErrInvalidProtocol),
		errors.Is(err, ErrMaxInboundsReached), errors.Is(err, ErrQuotaExhausted),
		errors.Is(err, ErrInsecureTransport), errors.Is(err, ErrSSRFBlocked):
		return http.StatusForbidden
	case errors.Is(err, ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrConflict):
		return http.StatusConflict
	case errors.Is(err, ErrInvalidPrefix), errors.Is(err, ErrInvalidShareType),
		errors.Is(err, ErrInvalidPortRange), errors.Is(err, ErrInvalidPublicKey):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

func writeFedError(w http.ResponseWriter, err error) {
	writeJSON(w, errorStatusCode(err), map[string]string{"error": err.Error()})
}

func writeEncryptedError(w http.ResponseWriter, respKey []byte, reqURI, ts, nonceHex string, err error) {
	writeEncryptedJSON(w, errorStatusCode(err), respKey, reqURI, ts, nonceHex, map[string]string{"error": err.Error()})
}

func writeEncryptedJSON(w http.ResponseWriter, status int, respKey []byte, reqURI, ts, nonceHex string, payload any) {
	plain, err := json.Marshal(payload)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "encode error"})
		return
	}
	env, err := SealEnvelope(respKey, plain, responseAAD(status, reqURI, ts, nonceHex), nonceHex, "")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "encrypt error"})
		return
	}
	writeJSON(w, status, env)
}

func decodeJSONBody(r *http.Request, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxRequestBodyBytes))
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
