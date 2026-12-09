package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/crypto"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// A bundle is at most a handful of token files, each bounded by
// types.MaxAntigravityCredentialFileBytes once base64-encoded.
const maxAntigravityCredentialsBytes = 256 << 10

const (
	antigravityLoginStdoutPath = "/tmp/agy-auth-stdout.txt"
	antigravityLoginErrorPath  = "/tmp/agy-auth-error.txt"
	antigravityLoginCodePath   = "/tmp/agy-auth-code"
	antigravityLoginBundlePath = "/tmp/agy-auth-bundle.json"
)

var antigravitySignInURLPattern = regexp.MustCompile(`https://accounts\.google\.com/\S+`)

// The pasted value is written as one line to agy's stdin, so it must be a
// single printable token: Google's code, or the callback URL it landed on.
var antigravityLoginCodePattern = regexp.MustCompile(`^[\x21-\x7e]+$`)

const maxAntigravityLoginCodeLength = 4096

func decodeAntigravityCredentials(body io.Reader) (types.AntigravityCredentials, error) {
	var credentials types.AntigravityCredentials
	decoder := json.NewDecoder(io.LimitReader(body, maxAntigravityCredentialsBytes+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&credentials); err != nil {
		return credentials, fmt.Errorf("decode credentials: %w", err)
	}
	if err := credentials.Validate(); err != nil {
		return credentials, err
	}
	return credentials, nil
}

func encryptAntigravityCredentials(credentials types.AntigravityCredentials) (string, error) {
	plaintext, err := json.Marshal(credentials)
	if err != nil {
		return "", fmt.Errorf("marshal credentials: %w", err)
	}
	key, err := crypto.GetEncryptionKey()
	if err != nil {
		return "", fmt.Errorf("get encryption key: %w", err)
	}
	return crypto.EncryptAES256GCM(plaintext, key)
}

// @Summary List Antigravity subscriptions
// @Description List the caller's Google (Antigravity CLI) subscriptions and those of their organizations
// @Tags Antigravity
// @Produce json
// @Success 200 {array} types.AntigravitySubscription
// @Security BearerAuth
// @Router /api/v1/antigravity-subscriptions [get]
func (apiServer *HelixAPIServer) listAntigravitySubscriptions(_ http.ResponseWriter, req *http.Request) ([]*types.AntigravitySubscription, *system.HTTPError) {
	user := getRequestUser(req)
	if user == nil {
		return nil, system.NewHTTPError401("authentication required")
	}
	subs, err := apiServer.Store.ListAntigravitySubscriptions(req.Context(), user.ID)
	if err != nil {
		return nil, system.NewHTTPError500("failed to list subscriptions")
	}
	memberships, err := apiServer.Store.ListOrganizationMemberships(req.Context(), &store.ListOrganizationMembershipsQuery{UserID: user.ID})
	if err != nil {
		return nil, system.NewHTTPError500("failed to list organization memberships")
	}
	for _, membership := range memberships {
		orgSubs, err := apiServer.Store.ListAntigravitySubscriptions(req.Context(), membership.OrganizationID)
		if err != nil {
			return nil, system.NewHTTPError500("failed to list organization subscriptions")
		}
		subs = append(subs, orgSubs...)
	}
	return subs, nil
}

func (apiServer *HelixAPIServer) authorizeAntigravitySubscription(req *http.Request, id string) (*types.AntigravitySubscription, *system.HTTPError) {
	user := getRequestUser(req)
	if user == nil {
		return nil, system.NewHTTPError401("authentication required")
	}
	sub, err := apiServer.Store.GetAntigravitySubscription(req.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404("subscription not found")
		}
		return nil, system.NewHTTPError500("failed to get subscription")
	}
	if sub.OwnerType == types.OwnerTypeUser && sub.OwnerID != user.ID {
		return nil, system.NewHTTPError404("subscription not found")
	}
	if sub.OwnerType == types.OwnerTypeOrg {
		if _, err := apiServer.authorizeOrgOwner(req.Context(), user, sub.OwnerID); err != nil {
			return nil, system.NewHTTPError404("subscription not found")
		}
	}
	return sub, nil
}

// @Summary Get an Antigravity subscription
// @Tags Antigravity
// @Produce json
// @Param id path string true "Subscription ID"
// @Success 200 {object} types.AntigravitySubscription
// @Security BearerAuth
// @Router /api/v1/antigravity-subscriptions/{id} [get]
func (apiServer *HelixAPIServer) getAntigravitySubscription(_ http.ResponseWriter, req *http.Request) (*types.AntigravitySubscription, *system.HTTPError) {
	return apiServer.authorizeAntigravitySubscription(req, mux.Vars(req)["id"])
}

// @Summary Delete an Antigravity subscription
// @Tags Antigravity
// @Param id path string true "Subscription ID"
// @Success 200 {object} map[string]string
// @Security BearerAuth
// @Router /api/v1/antigravity-subscriptions/{id} [delete]
func (apiServer *HelixAPIServer) deleteAntigravitySubscription(_ http.ResponseWriter, req *http.Request) (map[string]string, *system.HTTPError) {
	id := mux.Vars(req)["id"]
	if _, httpErr := apiServer.authorizeAntigravitySubscription(req, id); httpErr != nil {
		return nil, httpErr
	}
	if err := apiServer.Store.DeleteAntigravitySubscription(req.Context(), id); err != nil {
		return nil, system.NewHTTPError500("failed to delete subscription")
	}
	return map[string]string{"status": "ok"}, nil
}

// loadSessionAntigravitySubscription resolves the subscription a desktop
// session may use: the caller must be the session owner, the session's own
// key, or a runner token, and the subscription's owner must be one the
// session may borrow credentials from.
func (apiServer *HelixAPIServer) loadSessionAntigravitySubscription(req *http.Request) (*types.AntigravitySubscription, *system.HTTPError) {
	session, err := apiServer.Store.GetSession(req.Context(), mux.Vars(req)["id"])
	if err != nil {
		return nil, system.NewHTTPError404("session not found")
	}
	user := getRequestUser(req)
	if user == nil || (user.TokenType != types.TokenTypeRunner && !ownsSessionInKeyScope(user, session) && user.SessionID != session.ID) {
		return nil, system.NewHTTPError403("access denied")
	}
	sub, err := apiServer.Store.GetEffectiveAntigravitySubscription(req.Context(), session.Owner, session.OrganizationID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, system.NewHTTPError404("no Antigravity subscription found for session owner")
		}
		return nil, system.NewHTTPError500("failed to get Antigravity subscription")
	}
	if !canUseSessionAgentCredential(user, session, sub.OwnerID, sub.OwnerType) {
		return nil, system.NewHTTPError403("access denied")
	}
	return sub, nil
}

// @Summary Get Antigravity credentials for a session
// @Tags Antigravity
// @Produce json
// @Param id path string true "Session ID"
// @Success 200 {object} types.AntigravityCredentials
// @Security ApiKeyAuth
// @Router /api/v1/sessions/{id}/antigravity-credentials [get]
func (apiServer *HelixAPIServer) getSessionAntigravityCredentials(_ http.ResponseWriter, req *http.Request) (*types.AntigravityCredentials, *system.HTTPError) {
	sub, httpErr := apiServer.loadSessionAntigravitySubscription(req)
	if httpErr != nil {
		return nil, httpErr
	}
	key, err := crypto.GetEncryptionKey()
	if err != nil {
		return nil, system.NewHTTPError500("failed to get encryption key")
	}
	plaintext, err := crypto.DecryptAES256GCM(sub.EncryptedCredentials, key)
	if err != nil {
		return nil, system.NewHTTPError500("failed to decrypt credentials")
	}
	var credentials types.AntigravityCredentials
	if err := json.Unmarshal(plaintext, &credentials); err != nil {
		return nil, system.NewHTTPError500("failed to parse credentials")
	}
	return &credentials, nil
}

// @Summary Update Antigravity credentials for a session
// @Description Persist token files agy rewrote after refreshing. Older captures are ignored.
// @Tags Antigravity
// @Accept json
// @Produce json
// @Param id path string true "Session ID"
// @Param body body types.AntigravityCredentials true "Captured token files"
// @Success 200 {object} map[string]string
// @Security ApiKeyAuth
// @Router /api/v1/sessions/{id}/antigravity-credentials [put]
func (apiServer *HelixAPIServer) updateSessionAntigravityCredentials(_ http.ResponseWriter, req *http.Request) (map[string]string, *system.HTTPError) {
	sub, httpErr := apiServer.loadSessionAntigravitySubscription(req)
	if httpErr != nil {
		return nil, httpErr
	}
	credentials, err := decodeAntigravityCredentials(req.Body)
	if err != nil {
		return nil, system.NewHTTPError400(err.Error())
	}
	encrypted, err := encryptAntigravityCredentials(credentials)
	if err != nil {
		return nil, system.NewHTTPError500("failed to encrypt credentials")
	}
	updated, err := apiServer.Store.UpdateAntigravitySubscriptionCredentialsIfNewer(req.Context(), sub.ID, encrypted, credentials.CapturedAt)
	if err != nil {
		return nil, system.NewHTTPError500("failed to update subscription")
	}
	if !updated {
		return map[string]string{"status": "stale"}, nil
	}
	return map[string]string{"status": "ok"}, nil
}

type AntigravityLoginSessionResponse struct {
	SessionID string `json:"session_id"`
}

type AntigravityPollLoginResponse struct {
	// Found is true once the login completed and the subscription was saved.
	Found bool `json:"found"`
	// URL is the Google sign-in page the user must open.
	URL   string `json:"url,omitempty"`
	Error string `json:"error,omitempty"`
}

// @Summary Start an Antigravity login session
// @Description Launch a temporary headless desktop that runs Antigravity CLI's Google sign-in
// @Tags Antigravity
// @Accept json
// @Produce json
// @Param body body types.StartAntigravityLoginRequest false "Optional organization whose Antigravity runtime should be enabled"
// @Success 200 {object} AntigravityLoginSessionResponse
// @Security BearerAuth
// @Router /api/v1/antigravity-subscriptions/start-login [post]
func (apiServer *HelixAPIServer) startAntigravityLogin(_ http.ResponseWriter, req *http.Request) (*AntigravityLoginSessionResponse, *system.HTTPError) {
	user := getRequestUser(req)
	if user == nil {
		return nil, system.NewHTTPError401("authentication required")
	}
	var startReq types.StartAntigravityLoginRequest
	if req.Body != nil {
		decoder := json.NewDecoder(req.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&startReq); err != nil && !errors.Is(err, io.EOF) {
			return nil, system.NewHTTPError400("invalid request body: " + err.Error())
		}
	}
	orgID := ""
	if startReq.OrganizationID != "" {
		org, err := apiServer.lookupOrg(req.Context(), startReq.OrganizationID)
		if err != nil {
			return nil, system.NewHTTPError404("organization not found")
		}
		if _, err := apiServer.authorizeOrgOwner(req.Context(), user, org.ID); err != nil {
			return nil, system.NewHTTPError403("not authorized to enable organization runtime")
		}
		orgID = org.ID
	}
	if err := apiServer.cleanupSubscriptionLoginSessionsForOwner(req.Context(), user.ID, antigravityLoginSessionName, antigravityLoginSessionProvider); err != nil {
		return nil, system.NewHTTPError500("failed to clean up previous Antigravity login session")
	}
	session, err := apiServer.Store.CreateSession(req.Context(), types.Session{
		ID: system.GenerateSessionID(), Name: antigravityLoginSessionName, Created: time.Now(), Updated: time.Now(),
		Mode: types.SessionModeInference, Type: types.SessionTypeText, Provider: antigravityLoginSessionProvider, ModelName: "external_agent",
		Owner: user.ID, OwnerType: types.OwnerTypeUser, OrganizationID: orgID,
		Metadata: types.SessionMetadata{AgentType: "zed_external", SessionRole: "exploratory"},
	})
	if err != nil {
		return nil, system.NewHTTPError500("failed to create login session")
	}
	agent := newAntigravityLoginAgent(orgID, session.ID, user.ID)
	agent.OnBeforeCreate = func(ctx context.Context, desktopAgent *types.DesktopAgent) error {
		return apiServer.addUserAPITokenToAgent(ctx, desktopAgent, user.ID)
	}
	if _, err := apiServer.externalAgentExecutor.StartDesktop(req.Context(), agent); err != nil {
		log.Error().Err(err).Str("session_id", session.ID).Msg("failed to start Antigravity login sandbox")
		if cleanupErr := apiServer.cleanupSubscriptionLoginSession(req.Context(), session.ID); cleanupErr != nil {
			log.Error().Err(cleanupErr).Str("session_id", session.ID).Msg("failed to clean up Antigravity login session after sandbox start failure")
		}
		return nil, system.NewHTTPError500("failed to start login sandbox")
	}
	go apiServer.startAntigravityLoginCommand(session.ID)
	return &AntigravityLoginSessionResponse{SessionID: session.ID}, nil
}

func newAntigravityLoginAgent(orgID, sessionID, userID string) *types.DesktopAgent {
	return &types.DesktopAgent{
		OrganizationID: orgID,
		SessionID:      sessionID,
		UserID:         userID,
		Input:          "Antigravity subscription setup",
		ProjectPath:    "workspace",
		DesktopType:    "headless",
		VCPUs:          1,
		MemoryMB:       2048,
		Env:            []string{"HELIX_SERVER_SETUP=1"},
	}
}

func (apiServer *HelixAPIServer) startAntigravityLoginCommand(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	runnerID := "desktop-" + sessionID
	var lastErr error
	for ctx.Err() == nil {
		lastErr = apiServer.execBackgroundInContainer(ctx, runnerID, []string{"helix-antigravity-auth-wrapper"})
		if lastErr == nil {
			return
		}
		if _, err := apiServer.Store.GetSession(ctx, sessionID); err != nil {
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
	log.Error().Err(lastErr).Str("session_id", sessionID).Msg("timed out starting Antigravity login command")
}

func (apiServer *HelixAPIServer) loadAntigravityLoginSession(req *http.Request) (*types.User, *types.Session, *system.HTTPError) {
	user := getRequestUser(req)
	if user == nil {
		return nil, nil, system.NewHTTPError401("authentication required")
	}
	session, err := apiServer.Store.GetSession(req.Context(), mux.Vars(req)["sessionId"])
	if err != nil || session.Owner != user.ID || !isTemporarySubscriptionLoginSession(session, antigravityLoginSessionName, antigravityLoginSessionProvider) {
		return nil, nil, system.NewHTTPError404("login session not found")
	}
	return user, session, nil
}

// @Summary Poll an Antigravity login
// @Description Return the Google sign-in URL, or persist the credentials once sign-in completed
// @Tags Antigravity
// @Produce json
// @Param sessionId path string true "Session ID"
// @Success 200 {object} AntigravityPollLoginResponse
// @Security BearerAuth
// @Router /api/v1/antigravity-subscriptions/poll-login/{sessionId} [get]
func (apiServer *HelixAPIServer) pollAntigravityLogin(_ http.ResponseWriter, req *http.Request) (*AntigravityPollLoginResponse, *system.HTTPError) {
	user, session, httpErr := apiServer.loadAntigravityLoginSession(req)
	if httpErr != nil {
		return nil, httpErr
	}
	runnerID := "desktop-" + session.ID
	bundle, err := apiServer.execInContainer(req.Context(), runnerID, []string{"cat", antigravityLoginBundlePath})
	if err == nil && bundle != "" {
		credentials, err := decodeAntigravityCredentials(strings.NewReader(bundle))
		if err != nil {
			return &AntigravityPollLoginResponse{Error: err.Error()}, nil
		}
		if _, err := apiServer.createAntigravitySubscriptionFromCredentials(req.Context(), user.ID, session.OrganizationID, credentials); err != nil {
			log.Error().Err(err).Str("user_id", user.ID).Msg("failed to persist Antigravity credentials")
			return nil, system.NewHTTPError500("failed to persist Antigravity credentials")
		}
		if err := apiServer.cleanupSubscriptionLoginSessionsForOwner(req.Context(), user.ID, antigravityLoginSessionName, antigravityLoginSessionProvider); err != nil {
			log.Warn().Err(err).Str("user_id", user.ID).Msg("failed to clean up completed Antigravity login sessions")
		}
		return &AntigravityPollLoginResponse{Found: true}, nil
	}
	response := &AntigravityPollLoginResponse{}
	if output, err := apiServer.execInContainer(req.Context(), runnerID, []string{"cat", antigravityLoginStdoutPath}); err == nil {
		response.URL = antigravitySignInURL(output)
	}
	if errorOutput, err := apiServer.execInContainer(req.Context(), runnerID, []string{"cat", antigravityLoginErrorPath}); err == nil {
		response.Error = strings.TrimSpace(errorOutput)
	}
	return response, nil
}

func antigravitySignInURL(output string) string {
	clean := ansiEscapePattern.ReplaceAllString(strings.ReplaceAll(output, "\r", ""), "")
	return antigravitySignInURLPattern.FindString(clean)
}

// @Summary Submit an Antigravity authorization code
// @Description Pass the code Google showed after sign-in (or the URL the browser landed on) to the waiting Antigravity CLI
// @Tags Antigravity
// @Accept json
// @Produce json
// @Param sessionId path string true "Session ID"
// @Param body body types.SubmitAntigravityLoginCodeRequest true "Authorization code"
// @Success 200 {object} map[string]string
// @Security BearerAuth
// @Router /api/v1/antigravity-subscriptions/login/{sessionId}/code [post]
func (apiServer *HelixAPIServer) submitAntigravityLoginCode(_ http.ResponseWriter, req *http.Request) (map[string]string, *system.HTTPError) {
	_, session, httpErr := apiServer.loadAntigravityLoginSession(req)
	if httpErr != nil {
		return nil, httpErr
	}
	var codeReq types.SubmitAntigravityLoginCodeRequest
	decoder := json.NewDecoder(io.LimitReader(req.Body, 8<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&codeReq); err != nil {
		return nil, system.NewHTTPError400("invalid request body")
	}
	code := strings.TrimSpace(codeReq.Code)
	if len(code) > maxAntigravityLoginCodeLength || !antigravityLoginCodePattern.MatchString(code) {
		return nil, system.NewHTTPError400("authorization code must be a single line without spaces")
	}
	// The code travels as an argument, never through the shell's parser.
	command := []string{"sh", "-c", `printf '%s\n' "$1" > "$2"`, "sh", code, antigravityLoginCodePath}
	if _, err := apiServer.execInContainer(req.Context(), "desktop-"+session.ID, command); err != nil {
		return nil, system.NewHTTPError500("failed to pass the code to Antigravity")
	}
	return map[string]string{"status": "ok"}, nil
}

// @Summary Cancel an Antigravity login session
// @Description Stop and remove the temporary desktop used for Antigravity sign-in
// @Tags Antigravity
// @Produce json
// @Param sessionId path string true "Session ID"
// @Success 200 {object} map[string]string
// @Security BearerAuth
// @Router /api/v1/antigravity-subscriptions/login/{sessionId} [delete]
func (apiServer *HelixAPIServer) cancelAntigravityLogin(_ http.ResponseWriter, req *http.Request) (map[string]string, *system.HTTPError) {
	_, session, httpErr := apiServer.loadAntigravityLoginSession(req)
	if httpErr != nil {
		return nil, httpErr
	}
	if err := apiServer.cleanupSubscriptionLoginSession(req.Context(), session.ID); err != nil {
		return nil, system.NewHTTPError500("failed to cancel login session")
	}
	return map[string]string{"status": "ok"}, nil
}

func (apiServer *HelixAPIServer) createAntigravitySubscriptionFromCredentials(ctx context.Context, userID, orgID string, credentials types.AntigravityCredentials) (*types.AntigravitySubscription, error) {
	encrypted, err := encryptAntigravityCredentials(credentials)
	if err != nil {
		return nil, err
	}
	subscription, err := apiServer.Store.CreateAntigravitySubscription(ctx, &types.AntigravitySubscription{
		OwnerID: userID, OwnerType: types.OwnerTypeUser, Name: "My Google Subscription",
		EncryptedCredentials: encrypted, Status: "active", LastRefreshedAt: &credentials.CapturedAt, CreatedBy: userID,
	})
	if err != nil {
		return nil, err
	}
	if err := apiServer.enableSubscriptionCodeAgentHarness(ctx, orgID, userID, types.CodeAgentRuntimeAntigravityCLI); err != nil {
		if deleteErr := apiServer.Store.DeleteAntigravitySubscription(context.WithoutCancel(ctx), subscription.ID); deleteErr != nil {
			log.Error().Err(deleteErr).Str("subscription_id", subscription.ID).Msg("failed to roll back Antigravity subscription")
		}
		return nil, err
	}
	return subscription, nil
}
