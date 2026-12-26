package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/mux"
	helixcrypto "github.com/helixml/helix/api/pkg/crypto"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

const (
	sessionSecretPendingTTL   = 30 * time.Minute
	sessionSecretValuesTTL    = 15 * time.Minute
	sessionSecretMinValuesTTL = 1 * time.Minute
	sessionSecretMaxValuesTTL = 24 * time.Hour
	sessionSecretMaxBody      = 262144 // 256 KiB: covers up to 8 x 4 KiB fields plus JSON escaping overhead.
)

// sessionSecretAutocomplete deliberately excludes "current-password" so
// password managers do not auto-fill the user's Helix login password into a
// third-party credential card hosted on the Helix origin.
var sessionSecretAutocomplete = map[string]bool{
	"off":           true,
	"username":      true,
	"new-password":  true,
	"one-time-code": true,
}

// SessionSecretRequestView is the metadata-only view returned to the session UI.
// Encrypted or plaintext secret values are never included in this struct.
type SessionSecretRequestView struct {
	ID              string                     `json:"id"`
	SessionID       string                     `json:"session_id"`
	Title           string                     `json:"title"`
	Reason          string                     `json:"reason,omitempty"`
	URL             string                     `json:"url,omitempty"`
	Fields          []types.SessionSecretField `json:"fields"`
	Status          string                     `json:"status"`
	ExpiresAt       time.Time                  `json:"expires_at"`
	ValuesExpiresAt *time.Time                 `json:"values_expires_at,omitempty"`
	SubmittedAt     *time.Time                 `json:"submitted_at,omitempty"`
	ConsumedAt      *time.Time                 `json:"consumed_at,omitempty"`
	CreatedAt       time.Time                  `json:"created_at"`
}

// SessionSecretRequestListResponse wraps session secret requests for OpenAPI.
type SessionSecretRequestListResponse struct {
	Requests []SessionSecretRequestView `json:"requests"`
}

// SessionSecretSubmitRequest carries the user's submitted field values.
// This route is on the auditlog sensitive-body denylist.
type SessionSecretSubmitRequest struct {
	Values map[string]string `json:"values"`
	// TTLSeconds optionally overrides how long submitted values remain
	// consumable before automatic expiry (60..86400 seconds; default 900 = 15m).
	TTLSeconds int `json:"ttl_seconds,omitempty"`
}

func resolveSessionSecretValuesTTL(ttlSeconds int) (time.Duration, error) {
	if ttlSeconds == 0 {
		return sessionSecretValuesTTL, nil
	}
	d := time.Duration(ttlSeconds) * time.Second
	if d < sessionSecretMinValuesTTL || d > sessionSecretMaxValuesTTL {
		return 0, errors.New("ttl_seconds must be between 60 and 86400")
	}
	return d, nil
}

func effectiveSessionSecretStatus(item *types.SessionSecretRequest, now time.Time) string {
	if item.Status == "submitted" && !item.ValuesExpiresAt.IsZero() && !item.ValuesExpiresAt.After(now) {
		return "expired"
	}
	if item.Status == "pending" && !item.ExpiresAt.After(now) {
		return "expired"
	}
	return item.Status
}

func sessionSecretView(item *types.SessionSecretRequest, now time.Time) SessionSecretRequestView {
	v := SessionSecretRequestView{
		ID:          item.ID,
		SessionID:   item.SessionID,
		Title:       item.Title,
		Reason:      item.Reason,
		URL:         item.URL,
		Fields:      item.Fields,
		Status:      effectiveSessionSecretStatus(item, now),
		ExpiresAt:   item.ExpiresAt,
		SubmittedAt: item.SubmittedAt,
		ConsumedAt:  item.ConsumedAt,
		CreatedAt:   item.CreatedAt,
	}
	if !item.ValuesExpiresAt.IsZero() {
		ts := item.ValuesExpiresAt
		v.ValuesExpiresAt = &ts
	}
	return v
}

func validateSessionSecretRequest(title, reason, rawURL string, fields []types.SessionSecretField) (string, string, string, []types.SessionSecretField, error) {
	title = strings.TrimSpace(title)
	reason = strings.TrimSpace(reason)
	rawURL = strings.TrimSpace(rawURL)
	if title == "" || len(title) > 100 {
		return "", "", "", nil, errors.New("label/title is required (max 100 characters)")
	}
	if len(reason) > 400 {
		return "", "", "", nil, errors.New("reason must be at most 400 characters")
	}
	if rawURL != "" {
		if len(rawURL) > 512 {
			return "", "", "", nil, errors.New("url is too long")
		}
		parsed, err := url.Parse(rawURL)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
			return "", "", "", nil, errors.New("url must be an absolute https URL without embedded credentials")
		}
	}
	if len(fields) == 0 || len(fields) > 8 {
		return "", "", "", nil, errors.New("fields must contain 1 to 8 entries")
	}
	seen := make(map[string]bool, len(fields))
	cleaned := make([]types.SessionSecretField, 0, len(fields))
	for _, f := range fields {
		f.Name = strings.TrimSpace(f.Name)
		f.Label = strings.TrimSpace(f.Label)
		f.Placeholder = strings.TrimSpace(f.Placeholder)
		f.Autocomplete = strings.TrimSpace(f.Autocomplete)
		if !secretIntakeFieldName.MatchString(f.Name) || seen[f.Name] {
			return "", "", "", nil, fmt.Errorf("invalid or duplicate field name %q (use lowercase snake_case)", f.Name)
		}
		seen[f.Name] = true
		if f.Label == "" || len(f.Label) > 80 {
			return "", "", "", nil, fmt.Errorf("invalid label for field %q", f.Name)
		}
		if len(f.Placeholder) > 120 {
			f.Placeholder = f.Placeholder[:120]
		}
		if f.Autocomplete == "" {
			f.Autocomplete = "off"
		}
		if !sessionSecretAutocomplete[f.Autocomplete] {
			return "", "", "", nil, fmt.Errorf("invalid autocomplete %q for field %q", f.Autocomplete, f.Name)
		}
		cleaned = append(cleaned, f)
	}
	return title, reason, rawURL, cleaned, nil
}

func validateSessionSecretSubmission(fields []types.SessionSecretField, values map[string]string) (map[string]string, error) {
	if len(values) > len(fields) {
		return nil, errors.New("unexpected field")
	}
	valid := make(map[string]string, len(fields))
	for _, field := range fields {
		val, ok := values[field.Name]
		if !field.Optional && (!ok || strings.TrimSpace(val) == "") {
			return nil, fmt.Errorf("required field %q is missing", field.Label)
		}
		if len(val) > 4096 {
			return nil, fmt.Errorf("field %q is too long", field.Label)
		}
		if ok && (!field.Optional || val != "") {
			valid[field.Name] = val
		}
	}
	for k := range values {
		if _, ok := valid[k]; !ok {
			// Check whether it was an optional empty field vs unknown field.
			known := false
			for _, f := range fields {
				if f.Name == k {
					known = true
					break
				}
			}
			if !known {
				return nil, errors.New("unexpected field")
			}
		}
	}
	return valid, nil
}

func (s *HelixAPIServer) sessionSecretEncryptionKey() ([]byte, error) {
	if helixcrypto.UsingDefaultEncryptionKey() {
		return nil, errors.New("secure secret collection requires a non-default HELIX_ENCRYPTION_KEY on the server")
	}
	return s.getEncryptionKey()
}

func (s *HelixAPIServer) createSessionSecretRequest(
	ctx context.Context,
	session *types.Session,
	title, reason, rawURL string,
	fields []types.SessionSecretField,
) (*types.SessionSecretRequest, error) {
	if _, err := s.sessionSecretEncryptionKey(); err != nil {
		return nil, err
	}
	title, reason, rawURL, cleaned, err := validateSessionSecretRequest(title, reason, rawURL, fields)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	item := &types.SessionSecretRequest{
		ID:             "ssr_" + system.GenerateUUID(),
		SessionID:      session.ID,
		OrganizationID: session.OrganizationID,
		Title:          title,
		Reason:         reason,
		URL:            rawURL,
		Fields:         cleaned,
		Status:         "pending",
		ExpiresAt:      now.Add(sessionSecretPendingTTL),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := s.Store.CreateSessionSecretRequest(ctx, item); err != nil {
		return nil, err
	}
	return item, nil
}

// consumeSessionSecretRequest atomically decrypts and burns a submitted secret
// request for the owning session, registering secret-flagged values in the
// server's redaction filter so they are never leaked into stored chat logs.
func (s *HelixAPIServer) consumeSessionSecretRequest(ctx context.Context, session *types.Session, requestID string) (*types.SessionSecretRequest, map[string]string, error) {
	key, err := s.sessionSecretEncryptionKey()
	if err != nil {
		return nil, nil, err
	}
	var values map[string]string
	item, _, err := s.Store.TakeSessionSecretRequest(ctx, session.ID, requestID, time.Now().UTC(), func(cipher string) error {
		raw, derr := helixcrypto.DecryptAES256GCM(cipher, key)
		if derr != nil {
			return fmt.Errorf("decrypt secret request: %w", derr)
		}
		var decoded map[string]string
		if uerr := json.Unmarshal(raw, &decoded); uerr != nil {
			return fmt.Errorf("decode secret request: %w", uerr)
		}
		values = decoded
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	// Register secret-flagged values in the bounded session-scoped ephemeral
	// redactor so any accidental echo in chat transcripts or LLM proxy call logs
	// (including personal sessions and JSON-escaped variants) is scrubbed.
	secretByName := make(map[string]bool, len(item.Fields))
	for _, f := range item.Fields {
		secretByName[f.Name] = f.Secret
	}
	for name, val := range values {
		if secretByName[name] && strings.TrimSpace(val) != "" {
			store.RegisterEphemeralSecret(session.ID, val)
		}
	}
	return item, values, nil
}

func (s *HelixAPIServer) registerSessionSecretRequestRoutes(authRouter *mux.Router) {
	authRouter.HandleFunc("/sessions/{id}/secret-requests", s.listSessionSecretRequestsHTTP).Methods(http.MethodGet)
	authRouter.HandleFunc("/sessions/{id}/secret-requests/{request_id}/submit", s.submitSessionSecretRequestHTTP).Methods(http.MethodPost)
	authRouter.HandleFunc("/sessions/{id}/secret-requests/{request_id}/cancel", s.cancelSessionSecretRequestHTTP).Methods(http.MethodPost)
}

// @Summary List session secret requests
// @Description Lists pending and recent secure credential requests for a session (metadata only; values are never returned).
// @Tags Sessions
// @Produce json
// @Param id path string true "Session ID"
// @Success 200 {object} SessionSecretRequestListResponse
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Router /api/v1/sessions/{id}/secret-requests [get]
// @Security ApiKeyAuth
func (s *HelixAPIServer) listSessionSecretRequestsHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := getRequestUser(r)
	if user == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	sessionID := mux.Vars(r)["id"]
	session, err := s.Store.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to load session", http.StatusInternalServerError)
		return
	}
	if err := s.authorizeUserToSession(ctx, user, session, types.ActionGet); err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	items, err := s.Store.ListSessionSecretRequests(ctx, session.ID)
	if err != nil {
		http.Error(w, "failed to list secret requests", http.StatusInternalServerError)
		return
	}
	now := time.Now().UTC()
	out := make([]SessionSecretRequestView, 0, len(items))
	for _, it := range items {
		out = append(out, sessionSecretView(it, now))
	}
	w.Header().Set("Cache-Control", "no-store")
	writeResponse(w, SessionSecretRequestListResponse{Requests: out}, http.StatusOK)
}

// @Summary Submit session secret request values
// @Description Encrypts and stores submitted credential values for one-time retrieval by the session's agent, then wakes the agent. Values are never written to chat history or audit logs.
// @Tags Sessions
// @Accept json
// @Param id path string true "Session ID"
// @Param request_id path string true "Secret Request ID"
// @Param request body SessionSecretSubmitRequest true "Submitted field values"
// @Success 204
// @Failure 400 {object} system.HTTPError
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 409 {object} system.HTTPError
// @Router /api/v1/sessions/{id}/secret-requests/{request_id}/submit [post]
// @Security ApiKeyAuth
func (s *HelixAPIServer) submitSessionSecretRequestHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := getRequestUser(r)
	if user == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	vars := mux.Vars(r)
	session, err := s.Store.GetSession(ctx, vars["id"])
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to load session", http.StatusInternalServerError)
		return
	}
	if err := s.authorizeUserToSession(ctx, user, session, types.ActionUpdate); err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	item, err := s.Store.GetSessionSecretRequest(ctx, session.ID, vars["request_id"])
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "secret request not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to load secret request", http.StatusInternalServerError)
		return
	}
	now := time.Now().UTC()
	if effectiveSessionSecretStatus(item, now) != "pending" {
		http.Error(w, "secret request is no longer pending", http.StatusConflict)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, sessionSecretMaxBody)
	var body SessionSecretSubmitRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	valid, err := validateSessionSecretSubmission(item.Fields, body.Values)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	valuesTTL, err := resolveSessionSecretValuesTTL(body.TTLSeconds)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	key, err := s.sessionSecretEncryptionKey()
	if err != nil {
		http.Error(w, "server encryption key unavailable", http.StatusServiceUnavailable)
		return
	}
	raw, err := json.Marshal(valid)
	if err != nil {
		http.Error(w, "failed to encode submission", http.StatusInternalServerError)
		return
	}
	cipher, err := helixcrypto.EncryptAES256GCM(raw, key)
	if err != nil {
		http.Error(w, "failed to encrypt submission", http.StatusInternalServerError)
		return
	}
	saved, err := s.Store.SubmitSessionSecretRequest(ctx, session.ID, item.ID, cipher, now, now.Add(valuesTTL))
	if err != nil {
		http.Error(w, "failed to save submission", http.StatusInternalServerError)
		return
	}
	if !saved {
		http.Error(w, "secret request is no longer pending", http.StatusConflict)
		return
	}
	if err := s.notifySessionSecretRequestSubmitted(ctx, session, item, valid); err != nil {
		// Never strand submitted credentials when the agent cannot be woken:
		// roll the row back to pending (wiping ciphertext) so the user can retry.
		revertCtx, cancelRevert := detachContext(ctx, 5*time.Second)
		defer cancelRevert()
		if revertErr := s.Store.RevertSessionSecretRequestSubmission(revertCtx, session.ID, item.ID, time.Now().UTC()); revertErr != nil {
			log.Error().Err(revertErr).Str("session_id", session.ID).Str("request_id", item.ID).Msg("failed to revert secret submission after wake failure")
		}
		http.Error(w, "failed to notify agent; please try again", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// @Summary Cancel session secret request
// @Description Cancels a pending secret request and notifies the session's agent.
// @Tags Sessions
// @Param id path string true "Session ID"
// @Param request_id path string true "Secret Request ID"
// @Success 204
// @Failure 403 {object} system.HTTPError
// @Failure 404 {object} system.HTTPError
// @Failure 409 {object} system.HTTPError
// @Router /api/v1/sessions/{id}/secret-requests/{request_id}/cancel [post]
// @Security ApiKeyAuth
func (s *HelixAPIServer) cancelSessionSecretRequestHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := getRequestUser(r)
	if user == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	vars := mux.Vars(r)
	session, err := s.Store.GetSession(ctx, vars["id"])
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to load session", http.StatusInternalServerError)
		return
	}
	if err := s.authorizeUserToSession(ctx, user, session, types.ActionUpdate); err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	item, err := s.Store.GetSessionSecretRequest(ctx, session.ID, vars["request_id"])
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "secret request not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to load secret request", http.StatusInternalServerError)
		return
	}
	cancelled, err := s.Store.CancelSessionSecretRequest(ctx, session.ID, item.ID, time.Now().UTC())
	if err != nil {
		http.Error(w, "failed to cancel secret request", http.StatusInternalServerError)
		return
	}
	if !cancelled {
		http.Error(w, "secret request is no longer active", http.StatusConflict)
		return
	}
	s.notifySessionSecretRequestCancelled(ctx, session, item)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func (s *HelixAPIServer) notifySessionSecretRequestSubmitted(ctx context.Context, session *types.Session, item *types.SessionSecretRequest, submitted map[string]string) error {
	fieldNames := make([]string, 0, len(item.Fields))
	for _, f := range item.Fields {
		if _, ok := submitted[f.Name]; ok {
			fieldNames = append(fieldNames, f.Name)
		}
	}
	msg := fmt.Sprintf(
		"[helix secret] The user securely submitted %q (request_id: %s, fields: %s). Call consume_secret(request_id=%q) once to retrieve the values and continue. Never print or echo secret values in chat.",
		item.Title, item.ID, strings.Join(fieldNames, ", "), item.ID,
	)
	wakeCtx, cancel := detachContext(ctx, 10*time.Second)
	defer cancel()
	if _, err := s.enqueueAgentMessage(wakeCtx, session.ID, msg, "", "", types.SystemTurn(types.SystemTurnSecretRequestSubmitted)); err != nil {
		log.Warn().Err(err).Str("session_id", session.ID).Str("request_id", item.ID).Msg("session secret request submitted: wake dispatch failed")
		return err
	}
	return nil
}

func (s *HelixAPIServer) notifySessionSecretRequestCancelled(ctx context.Context, session *types.Session, item *types.SessionSecretRequest) {
	msg := fmt.Sprintf(
		"[helix secret] The user cancelled the secure credential request %q (request_id: %s). Do not re-prompt unless asked.",
		item.Title, item.ID,
	)
	wakeCtx, cancel := detachContext(ctx, 10*time.Second)
	defer cancel()
	if _, err := s.enqueueAgentMessage(wakeCtx, session.ID, msg, "", "", types.SystemTurn(types.SystemTurnSecretRequestCancelled)); err != nil {
		log.Warn().Err(err).Str("session_id", session.ID).Str("request_id", item.ID).Msg("session secret request cancelled: wake dispatch failed")
	}
}

func (s *HelixAPIServer) runSessionSecretRequestReaper(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if err := s.Store.ReapExpiredSessionSecretRequests(ctx, time.Now().UTC()); err != nil {
			log.Error().Err(err).Msg("reap expired session secret requests")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
