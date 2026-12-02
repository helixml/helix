package server

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/gorilla/mux"
	helixcrypto "github.com/helixml/helix/api/pkg/crypto"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

const secretIntakeCookie = "helix_secret_intake_flow"
const secretIntakeCSRFCookie = "helix_secret_intake_csrf"
const secretIntakeValuesTTL = time.Hour

var secretIntakeFieldName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
var secretIntakeAutocomplete = map[string]bool{"off": true, "username": true, "current-password": true, "new-password": true, "one-time-code": true}

type secretIntakeInput = types.SecretIntakeCreateRequest

type SecretIntakeView struct {
	ID              string                    `json:"id"`
	ProjectID       string                    `json:"project_id"`
	CustomerID      string                    `json:"customer_id"`
	ConversationID  string                    `json:"conversation_id"`
	Status          string                    `json:"status"`
	Fields          []types.SecretIntakeField `json:"fields"`
	ExpiresAt       time.Time                 `json:"expires_at"`
	ValuesExpiresAt *time.Time                `json:"values_expires_at,omitempty"`
}

type SecretIntakeCreateResponse struct {
	Intake    SecretIntakeView `json:"intake"`
	InviteURL string           `json:"invite_url"`
}

type SecretIntakeSubmissionRequest struct {
	Values map[string]string `json:"values"`
}

// SecretIntakeConsumption is the one-time response of the consume endpoint.
// It exists only for trusted bearer-key integrations; the model never sees it.
type SecretIntakeConsumption struct {
	Values map[string]string `json:"values"`
}

func (s *HelixAPIServer) secretIntakeEnabled() bool {
	if !s.Cfg.ConnectPortal.SecretIntakeEnabled || os.Getenv("HELIX_ENCRYPTION_KEY") == "" || strings.TrimSpace(s.Cfg.WebServer.URL) == "" {
		return false
	}
	if _, err := s.getEncryptionKey(); err != nil {
		return false
	}
	return true
}

func secretIntakeStatus(item *types.SecretIntake) string {
	now := time.Now().UTC()
	if item.Status == "submitted" && !item.ValuesExpiresAt.After(now) {
		return "expired"
	}
	if item.Status == "pending" && ((!item.FlowExpiresAt.IsZero() && !item.FlowExpiresAt.After(now)) || (item.FlowExpiresAt.IsZero() && !item.InvitationExpiresAt.After(now))) {
		return "expired"
	}
	return item.Status
}

func secretIntakeResponse(item *types.SecretIntake) SecretIntakeView {
	view := SecretIntakeView{ID: item.ID, ProjectID: item.ProjectID, CustomerID: item.CustomerID, ConversationID: item.ConversationID, Status: secretIntakeStatus(item), Fields: item.Fields, ExpiresAt: item.InvitationExpiresAt}
	if !item.ValuesExpiresAt.IsZero() {
		view.ValuesExpiresAt = &item.ValuesExpiresAt
	}
	return view
}

func validateSecretIntakeInput(input *secretIntakeInput) error {
	input.CustomerID = strings.TrimSpace(input.CustomerID)
	input.ConversationID = strings.TrimSpace(input.ConversationID)
	input.Title = strings.TrimSpace(input.Title)
	input.Description = strings.TrimSpace(input.Description)
	input.BrandName = strings.TrimSpace(input.BrandName)
	if input.CustomerID == "" || len(input.CustomerID) > 128 || input.ConversationID == "" || len(input.ConversationID) > 128 {
		return errors.New("customer_id and conversation_id are required (max 128 characters)")
	}
	if input.Title == "" || len(input.Title) > 100 || len(input.Description) > 300 {
		return errors.New("invalid title or description")
	}
	if input.BrandName == "" {
		input.BrandName = "Helix Connect"
	}
	if len(input.BrandName) > 80 {
		return errors.New("brand_name is too long")
	}
	if input.AccentColor == "" {
		input.AccentColor = "#00b8d4"
	}
	if !secretIntakeAccentPattern.MatchString(input.AccentColor) {
		return errors.New("accent_color must be a six-digit hex color")
	}
	input.LogoURL = strings.TrimSpace(input.LogoURL)
	if input.LogoURL != "" {
		if len(input.LogoURL) > 512 {
			return errors.New("logo_url is too long")
		}
		logo, err := url.Parse(input.LogoURL)
		if err != nil || logo.Scheme != "https" || logo.Host == "" {
			return errors.New("logo_url must be an absolute https URL")
		}
	}
	if len(input.Fields) == 0 || len(input.Fields) > 8 {
		return errors.New("fields must contain 1 to 8 entries")
	}
	seen := map[string]bool{}
	for i := range input.Fields {
		field := &input.Fields[i]
		field.Name = strings.TrimSpace(field.Name)
		field.Label = strings.TrimSpace(field.Label)
		if !secretIntakeFieldName.MatchString(field.Name) || field.Name == "csrf" || seen[field.Name] {
			return errors.New("invalid or duplicate field name")
		}
		seen[field.Name] = true
		if field.Label == "" || len(field.Label) > 80 {
			return errors.New("invalid field label")
		}
		if field.Type != "text" && field.Type != "password" {
			return errors.New("field type must be text or password")
		}
		if field.Autocomplete == "" {
			field.Autocomplete = "off"
		}
		if !secretIntakeAutocomplete[field.Autocomplete] {
			return errors.New("invalid autocomplete value")
		}
	}
	return nil
}

func (s *HelixAPIServer) createSecretIntake(ctx context.Context, projectID string, input secretIntakeInput, sessionID string) (SecretIntakeView, string, error) {
	if !s.secretIntakeEnabled() {
		return SecretIntakeView{}, "", errors.New("secret intake is disabled")
	}
	if err := validateSecretIntakeInput(&input); err != nil {
		return SecretIntakeView{}, "", err
	}
	baseURL, err := url.Parse(s.Cfg.WebServer.URL)
	if err != nil || baseURL.Host == "" || (baseURL.Scheme != "https" && !(baseURL.Scheme == "http" && (baseURL.Hostname() == "localhost" || baseURL.Hostname() == "127.0.0.1" || baseURL.Hostname() == "::1"))) {
		return SecretIntakeView{}, "", errors.New("server URL must use HTTPS")
	}
	var artifactBefore, artifactAfter string
	if input.ArtifactID != "" {
		artifactBefore, artifactAfter, err = s.loadSecretIntakeArtifact(ctx, projectID, input.ArtifactID)
		if err != nil {
			return SecretIntakeView{}, "", err
		}
	}
	token, err := secretIntakeRandomToken()
	if err != nil {
		return SecretIntakeView{}, "", err
	}
	now := time.Now().UTC()
	item := &types.SecretIntake{ID: "sci_" + system.GenerateUUID(), ProjectID: projectID, CustomerID: input.CustomerID, ConversationID: input.ConversationID, SessionID: sessionID, Title: input.Title, Description: input.Description, BrandName: input.BrandName, AccentColor: input.AccentColor, LogoURL: input.LogoURL, Fields: input.Fields, ArtifactID: input.ArtifactID, ArtifactBefore: artifactBefore, ArtifactAfter: artifactAfter, Status: "pending", InvitationHash: secretIntakeHash(token), InvitationExpiresAt: now.Add(secretIntakeInvitationTTL), CreatedAt: now, UpdatedAt: now}
	if err := s.Store.CreateSecretIntake(ctx, item); err != nil {
		return SecretIntakeView{}, "", err
	}
	return secretIntakeResponse(item), strings.TrimRight(s.Cfg.WebServer.URL, "/") + "/connect/intake/" + item.ID + "#" + token, nil
}

func (s *HelixAPIServer) registerSecretIntakeRoutes(router, authRouter *mux.Router) {
	router.HandleFunc("/connect/intake", s.serveSecretIntake).Methods(http.MethodGet)
	router.HandleFunc("/connect/intake/boot.js", s.secretIntakeBoot).Methods(http.MethodGet)
	router.HandleFunc("/connect/intake/{intake_id:sci_[A-Za-z0-9_-]+}", s.serveSecretIntake).Methods(http.MethodGet)
	router.HandleFunc("/connect/intake/redeem", s.redeemSecretIntake).Methods(http.MethodPost)
	router.HandleFunc("/connect/intake/submit", s.submitSecretIntakeForm).Methods(http.MethodPost)
	authRouter.HandleFunc("/projects/{id}/secret-intakes", s.createSecretIntakeHTTP).Methods(http.MethodPost)
	authRouter.HandleFunc("/projects/{id}/secret-intakes/{intake_id}", s.getSecretIntake).Methods(http.MethodGet)
	authRouter.HandleFunc("/projects/{id}/secret-intakes/{intake_id}", s.revokeSecretIntake).Methods(http.MethodDelete)
	authRouter.HandleFunc("/projects/{id}/secret-intakes/{intake_id}/submissions", s.submitSecretIntakeAPI).Methods(http.MethodPost)
	authRouter.HandleFunc("/projects/{id}/secret-intakes/{intake_id}/consume", s.consumeSecretIntakeAPI).Methods(http.MethodPost)
}

// @Summary Create a secret intake
// @Description Creates a short-lived, one-time link for collecting requested fields outside chat. The response never contains submitted values.
// @Tags Secret Intakes
// @Accept json
// @Produce json
// @Param id path string true "Project ID"
// @Param request body types.SecretIntakeCreateRequest true "Field schema and branding"
// @Success 201 {object} SecretIntakeCreateResponse
// @Failure 400 {object} types.APIError
// @Failure 403 {object} types.APIError
// @Router /api/v1/projects/{id}/secret-intakes [post]
// @Security BearerAuth
func (s *HelixAPIServer) createSecretIntakeHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.secretIntakeEnabled() {
		http.Error(w, "secret intake is disabled", http.StatusNotImplemented)
		return
	}
	project, herr := s.requireProjectAccess(r, types.ActionCreate)
	if herr != nil {
		http.Error(w, herr.Message, herr.StatusCode)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	var input secretIntakeInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	view, link, err := s.createSecretIntake(r.Context(), project.ID, input, "")
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeResponse(w, SecretIntakeCreateResponse{Intake: view, InviteURL: link}, http.StatusCreated)
}

func (s *HelixAPIServer) secretIntakeForProject(w http.ResponseWriter, r *http.Request, action types.Action) (*types.SecretIntake, bool) {
	if !s.secretIntakeEnabled() {
		http.Error(w, "secret intake is disabled", http.StatusNotImplemented)
		return nil, false
	}
	project, herr := s.requireProjectAccess(r, action)
	if herr != nil {
		http.Error(w, herr.Message, herr.StatusCode)
		return nil, false
	}
	item, err := s.Store.GetSecretIntake(r.Context(), project.ID, mux.Vars(r)["intake_id"])
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			http.Error(w, "unable to load intake", http.StatusInternalServerError)
			return nil, false
		}
		http.Error(w, "intake not found", http.StatusNotFound)
		return nil, false
	}
	return item, true
}

// @Summary Get secret intake status
// @Description Returns metadata and status only; submitted values remain inaccessible through this endpoint.
// @Tags Secret Intakes
// @Produce json
// @Param id path string true "Project ID"
// @Param intake_id path string true "Intake ID"
// @Success 200 {object} SecretIntakeView
// @Failure 404 {object} types.APIError
// @Router /api/v1/projects/{id}/secret-intakes/{intake_id} [get]
// @Security BearerAuth
func (s *HelixAPIServer) getSecretIntake(w http.ResponseWriter, r *http.Request) {
	item, ok := s.secretIntakeForProject(w, r, types.ActionGet)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeResponse(w, secretIntakeResponse(item), http.StatusOK)
}

// @Summary Revoke a secret intake
// @Description Invalidates its link and clears any submitted ciphertext.
// @Tags Secret Intakes
// @Param id path string true "Project ID"
// @Param intake_id path string true "Intake ID"
// @Success 204
// @Failure 404 {object} types.APIError
// @Router /api/v1/projects/{id}/secret-intakes/{intake_id} [delete]
// @Security BearerAuth
func (s *HelixAPIServer) revokeSecretIntake(w http.ResponseWriter, r *http.Request) {
	item, ok := s.secretIntakeForProject(w, r, types.ActionUpdate)
	if !ok {
		return
	}
	if err := s.Store.RevokeSecretIntake(r.Context(), item.ProjectID, item.ID); err != nil {
		http.Error(w, "unable to revoke intake", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func secretIntakeValues(fields []types.SecretIntakeField, values map[string]string) (map[string]string, error) {
	if len(values) > len(fields) {
		return nil, errors.New("unexpected field")
	}
	valid := make(map[string]string, len(fields))
	for _, field := range fields {
		value, ok := values[field.Name]
		if field.Required && (!ok || strings.TrimSpace(value) == "") {
			return nil, errors.New("required field missing")
		}
		if len(value) > 4096 {
			return nil, errors.New("field value too long")
		}
		if ok {
			valid[field.Name] = value
		}
	}
	if len(valid) != len(values) {
		return nil, errors.New("unexpected field")
	}
	return valid, nil
}

func (s *HelixAPIServer) saveSecretIntake(ctx context.Context, item *types.SecretIntake, values map[string]string) error {
	valid, err := secretIntakeValues(item.Fields, values)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(valid)
	if err != nil {
		return err
	}
	key, err := s.getEncryptionKey()
	if err != nil {
		return err
	}
	cipher, err := helixcrypto.EncryptAES256GCM(raw, key)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	saved, err := s.Store.SubmitSecretIntake(ctx, item.ProjectID, item.ID, cipher, now, now.Add(secretIntakeValuesTTL))
	if err != nil {
		return err
	}
	if !saved {
		return errors.New("intake already submitted or revoked")
	}
	return nil
}

// @Summary Submit secret intake values
// @Description Write-only project API for trusted integrations. Values are encrypted and cannot be read through the API.
// @Tags Secret Intakes
// @Accept json
// @Param id path string true "Project ID"
// @Param intake_id path string true "Intake ID"
// @Param request body SecretIntakeSubmissionRequest true "Submitted field values"
// @Success 204
// @Failure 400 {object} types.APIError
// @Failure 409 {object} types.APIError
// @Router /api/v1/projects/{id}/secret-intakes/{intake_id}/submissions [post]
// @Security BearerAuth
func (s *HelixAPIServer) submitSecretIntakeAPI(w http.ResponseWriter, r *http.Request) {
	item, ok := s.secretIntakeForProject(w, r, types.ActionUpdate)
	if !ok {
		return
	}
	if secretIntakeStatus(item) != "pending" {
		http.Error(w, "intake unavailable", http.StatusConflict)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	var input SecretIntakeSubmissionRequest
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if err := s.saveSecretIntake(r.Context(), item, input.Values); err != nil {
		http.Error(w, "invalid or unavailable submission", http.StatusBadRequest)
		return
	}
	s.notifySecretIntakeSubmitted(r.Context(), item)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// notifySecretIntakeSubmitted wakes the bot session that requested the intake
// so the agent can continue its runbook without the customer reporting back.
// Delivery goes through the session prompt queue, which busy-defers while the
// agent is mid-turn and delivers on idle. Fire-and-forget: a missed wake only
// costs the customer one "submitted" reply.
func (s *HelixAPIServer) notifySecretIntakeSubmitted(ctx context.Context, item *types.SecretIntake) {
	if item.SessionID == "" {
		return
	}
	session, err := s.Store.GetSession(ctx, item.SessionID)
	if err != nil || session == nil || session.ProjectID != item.ProjectID {
		log.Warn().Str("intake_id", item.ID).Str("session_id", item.SessionID).Msg("intake submitted: requesting session missing or project mismatch, skipping wake")
		return
	}
	message := fmt.Sprintf("[helix connect] The customer just submitted the credentials you requested (intake %s, status: submitted). Continue with your sign-in step now — do not ask them to confirm again.", item.ID)
	if _, err := s.enqueueAgentMessage(ctx, session.ID, message, types.PromptDeliverySteer, "", "", types.SystemTurn(types.SystemTurnSecretIntakeSubmitted)); err != nil {
		log.Warn().Err(err).Str("session_id", session.ID).Str("intake_id", item.ID).Msg("intake submitted: wake dispatch failed")
	}
}

// @Summary Consume secret intake values
// @Description One-time read for trusted integrations: returns the submitted values and clears the stored ciphertext atomically. A failed or repeated call cannot read them again.
// @Tags Secret Intakes
// @Param id path string true "Project ID"
// @Param intake_id path string true "Intake ID"
// @Success 200 {object} SecretIntakeConsumption
// @Failure 404 {object} types.APIError
// @Failure 409 {object} types.APIError
// @Router /api/v1/projects/{id}/secret-intakes/{intake_id}/consume [post]
// @Security BearerAuth
func (s *HelixAPIServer) consumeSecretIntakeAPI(w http.ResponseWriter, r *http.Request) {
	item, ok := s.secretIntakeForProject(w, r, types.ActionUpdate)
	if !ok {
		return
	}
	var values map[string]string
	consumed := false
	err := s.ConsumeSecretIntake(r.Context(), item.ProjectID, item.ID, func(v map[string]string) error {
		values = v
		consumed = true
		return nil
	})
	if err != nil || !consumed {
		if errors.Is(err, store.ErrNotFound) {
			http.Error(w, "intake not found", http.StatusNotFound)
			return
		}
		http.Error(w, "intake unavailable", http.StatusConflict)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeResponse(w, SecretIntakeConsumption{Values: values}, http.StatusOK)
}

func (s *HelixAPIServer) secretIntakeFlow(r *http.Request) (*types.SecretIntake, error) {
	cookie, err := r.Cookie(secretIntakeCookie)
	if err != nil || len(cookie.Value) != 43 {
		return nil, store.ErrNotFound
	}
	return s.Store.GetSecretIntakeByFlow(r.Context(), secretIntakeHash(cookie.Value), time.Now().UTC())
}

// @Summary Redeem a secret intake invitation
// @Description Exchanges a one-time invitation token for a short-lived browser flow cookie.
// @Tags Secret Intakes
// @Accept json
// @Param request body SecretIntakeRedeemRequest true "Invitation token"
// @Success 204
// @Failure 410 {object} types.APIError
// @Router /connect/intake/redeem [post]
func (s *HelixAPIServer) redeemSecretIntake(w http.ResponseWriter, r *http.Request) {
	secretIntakePageHeaders(w)
	if !s.secretIntakeEnabled() {
		http.Error(w, "secret intake is disabled", http.StatusNotImplemented)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256)
	var input SecretIntakeRedeemRequest
	if json.NewDecoder(r.Body).Decode(&input) != nil || !strings.HasPrefix(input.IntakeID, "sci_") || len(input.Token) != 43 {
		http.Error(w, "invalid invitation", http.StatusBadRequest)
		return
	}
	flow, err := secretIntakeRandomToken()
	if err != nil {
		http.Error(w, "unable to open intake", http.StatusInternalServerError)
		return
	}
	csrf, err := secretIntakeRandomToken()
	if err != nil {
		http.Error(w, "unable to open intake", http.StatusInternalServerError)
		return
	}
	now := time.Now().UTC()
	redeemed, err := s.Store.RedeemSecretIntakeInvitation(r.Context(), input.IntakeID, secretIntakeHash(input.Token), secretIntakeHash(flow), secretIntakeHash(csrf), now, now.Add(secretIntakeFlowTTL))
	if err != nil {
		http.Error(w, "unable to open intake", http.StatusInternalServerError)
		return
	}
	if !redeemed {
		http.Error(w, "invitation is expired or already used", http.StatusGone)
		return
	}
	secure := strings.HasPrefix(s.Cfg.WebServer.URL, "https://")
	http.SetCookie(w, &http.Cookie{Name: secretIntakeCookie, Value: flow, Path: "/connect/intake", HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode, MaxAge: int(secretIntakeFlowTTL.Seconds())})
	http.SetCookie(w, &http.Cookie{Name: secretIntakeCSRFCookie, Value: csrf, Path: "/connect/intake", HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode, MaxAge: int(secretIntakeFlowTTL.Seconds())})
	w.WriteHeader(http.StatusNoContent)
}

func (s *HelixAPIServer) submitSecretIntakeForm(w http.ResponseWriter, r *http.Request) {
	secretIntakePageHeaders(w)
	if !s.secretIntakeEnabled() {
		http.Error(w, "secret intake is disabled", http.StatusNotImplemented)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	item, err := s.secretIntakeFlow(r)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		http.Error(w, "unable to load intake", http.StatusInternalServerError)
		return
	}
	if err != nil || secretIntakeStatus(item) != "pending" {
		http.Error(w, "intake unavailable", http.StatusGone)
		return
	}
	csrf, err := r.Cookie(secretIntakeCSRFCookie)
	if err != nil || secretIntakeHash(csrf.Value) != item.CSRFHash || r.PostFormValue("csrf") != csrf.Value {
		http.Error(w, "invalid form", http.StatusForbidden)
		return
	}
	values := map[string]string{}
	for name, list := range r.PostForm {
		if name == "csrf" {
			continue
		}
		if len(list) != 1 {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		values[name] = list[0]
	}
	if err := s.saveSecretIntake(r.Context(), item, values); err != nil {
		http.Error(w, "invalid or unavailable submission", http.StatusBadRequest)
		return
	}
	s.notifySecretIntakeSubmitted(r.Context(), item)
	http.Redirect(w, r, "/connect/intake/"+item.ID, http.StatusSeeOther)
}

type secretIntakePageData struct {
	Stage, Brand, Accent, Bg, Card, Ink, Logo, Title, Description, CSRF string
	Fields                                                              []types.SecretIntakeField
	ArtifactBefore, ArtifactAfter                                       template.HTML
	HasArtifact                                                         bool
	// DefaultLogo is the embedded Helix mark rendered when neither the intake
	// nor a URL override supplies a logo. Typed template.URL so the data URI
	// survives the page's img-src CSP sanitization.
	DefaultLogo template.URL
}

// Cosmetic defaults for the hosted intake page. Stored intake branding and
// per-request URL overrides layer on top of these.
const (
	secretIntakeDefaultAccent = "#00b8d4"
	secretIntakeDefaultBg     = "#eef3f5"
	secretIntakeDefaultCard   = "#ffffff"
	secretIntakeDefaultInk    = "#0f1b22"
)

// applySecretIntakeQuery layers cosmetic overrides supplied on the page URL on
// top of the stored branding. Only bounded, non-executable values are accepted
// (hex colors, a short brand string, an https logo); anything invalid is
// ignored so a malformed link still renders the stored defaults. Colors are
// purely presentational; the logo can load an external image, so it is held to
// the same https rule as the stored logo_url.
func applySecretIntakeQuery(data *secretIntakePageData, q url.Values) {
	for _, o := range []struct {
		key string
		dst *string
	}{{"accent", &data.Accent}, {"bg", &data.Bg}, {"card", &data.Card}, {"ink", &data.Ink}} {
		if v := q.Get(o.key); secretIntakeAccentPattern.MatchString(v) {
			*o.dst = v
		}
	}
	if v := strings.TrimSpace(q.Get("brand")); v != "" && len(v) <= 80 {
		data.Brand = v
	}
	if v := strings.TrimSpace(q.Get("logo")); v != "" && len(v) <= 512 {
		if u, err := url.Parse(v); err == nil && u.Scheme == "https" && u.Host != "" {
			data.Logo = v
		}
	}
}

//go:embed templates/secret_intake.html
var secretIntakeTemplateText string

// The Helix mark shown when an intake has no logo of its own. Inlined as a data
// URI so the page stays self-contained under its img-src CSP.
//
//go:embed templates/helix_logo.png
var secretIntakeHelixLogo []byte

var secretIntakeHelixLogoURI = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(secretIntakeHelixLogo))

var secretIntakePage = template.Must(template.New("secret-intake").Parse(secretIntakeTemplateText))

func (s *HelixAPIServer) serveSecretIntake(w http.ResponseWriter, r *http.Request) {
	secretIntakePageHeaders(w)
	if !s.secretIntakeEnabled() {
		http.Error(w, "secret intake is disabled", http.StatusNotImplemented)
		return
	}
	data := secretIntakePageData{Stage: "landing", Brand: "Helix Connect", Accent: secretIntakeDefaultAccent, Bg: secretIntakeDefaultBg, Card: secretIntakeDefaultCard, Ink: secretIntakeDefaultInk, Title: "Secure connection", DefaultLogo: secretIntakeHelixLogoURI}
	item, err := s.secretIntakeFlow(r)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		http.Error(w, "unable to load intake", http.StatusInternalServerError)
		return
	}
	if err == nil && item.ID == mux.Vars(r)["intake_id"] {
		data.Brand, data.Accent, data.Title, data.Description, data.Fields = item.BrandName, item.AccentColor, item.Title, item.Description, item.Fields
		data.Logo = item.LogoURL
		data.ArtifactBefore, data.ArtifactAfter = template.HTML(item.ArtifactBefore), template.HTML(item.ArtifactAfter)
		data.HasArtifact = item.ArtifactID != ""
		data.Stage = secretIntakeStatus(item)
		if data.Stage == "pending" {
			csrf, err := r.Cookie(secretIntakeCSRFCookie)
			if err == nil && secretIntakeHash(csrf.Value) == item.CSRFHash {
				data.CSRF = csrf.Value
			}
			if data.CSRF == "" {
				data.Stage = "expired"
			}
		}
	}
	applySecretIntakeQuery(&data, r.URL.Query())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = secretIntakePage.Execute(w, data)
}

func (s *HelixAPIServer) secretIntakeBoot(w http.ResponseWriter, r *http.Request) {
	secretIntakePageHeaders(w)
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	_, _ = w.Write([]byte(`(() => {
  const state = document.getElementById("state");
  const token = location.hash.slice(1);
  const intake_id = location.pathname.split("/").pop();
  if (!token || !/^sci_[A-Za-z0-9_-]+$/.test(intake_id)) {
    if (state) state.textContent = "Open the secure link you received to view the form.";
    return;
  }
  history.replaceState(null, "", location.pathname + location.search);
  fetch("/connect/intake/redeem", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ intake_id, token }),
    credentials: "same-origin"
  }).then(response => {
    if (!response.ok) throw new Error("redeem failed");
    location.reload();
  }).catch(() => {
    if (state) state.textContent = "This link is expired or already used.";
  });
})();`))
}

func (s *HelixAPIServer) runSecretIntakeReaper(ctx context.Context) {
	if !s.secretIntakeEnabled() {
		return
	}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if err := s.Store.ReapExpiredSecretIntakes(ctx, time.Now().UTC()); err != nil {
			log.Error().Err(err).Msg("reap expired secret intakes")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// ConsumeSecretIntake clears the ciphertext atomically, then passes the values to trusted backend code once.
// Callbacks must not serialize values into tool results, chat messages, or logs.
func (s *HelixAPIServer) ConsumeSecretIntake(ctx context.Context, projectID, intakeID string, consume func(map[string]string) error) error {
	if !s.secretIntakeEnabled() {
		return errors.New("secret intake is disabled")
	}
	key, err := s.getEncryptionKey()
	if err != nil {
		return err
	}
	cipher, err := s.Store.TakeSecretIntake(ctx, projectID, intakeID, time.Now().UTC())
	if err != nil {
		return err
	}
	raw, err := helixcrypto.DecryptAES256GCM(cipher, key)
	if err != nil {
		return err
	}
	var values map[string]string
	if err := json.Unmarshal(raw, &values); err != nil {
		return err
	}
	if err := consume(values); err != nil {
		return fmt.Errorf("consume intake: %w", err)
	}
	return nil
}
