package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/crypto"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
	"golang.org/x/oauth2"
)

const maxAntigravityCredentialsBytes = 32 << 10

// A sign-in attempt must finish within this window.
const antigravityLoginTTL = 15 * time.Minute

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

func decryptAntigravityCredentials(encrypted string) (*types.AntigravityCredentials, error) {
	key, err := crypto.GetEncryptionKey()
	if err != nil {
		return nil, fmt.Errorf("get encryption key: %w", err)
	}
	plaintext, err := crypto.DecryptAES256GCM(encrypted, key)
	if err != nil {
		return nil, fmt.Errorf("decrypt credentials: %w", err)
	}
	var credentials types.AntigravityCredentials
	if err := json.Unmarshal(plaintext, &credentials); err != nil {
		return nil, fmt.Errorf("parse credentials: %w", err)
	}
	return &credentials, nil
}

// @Summary List Antigravity subscriptions
// @Description List the caller's Google (Antigravity) subscriptions and those of their organizations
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
	credentials, err := decryptAntigravityCredentials(sub.EncryptedCredentials)
	if err != nil {
		log.Error().Err(err).Str("subscription_id", sub.ID).Msg("failed to read Antigravity credentials")
		return nil, system.NewHTTPError500("failed to read credentials")
	}
	// A revoked token would make antigravity-acp open a browser sign-in inside
	// the desktop and wait there for minutes; refuse it here instead, and mark
	// the subscription so the next session fails its preflight with a clear
	// "reconnect" message.
	if apiServer.antigravityTokenRevoked(req.Context(), sub.ID, credentials.Token.RefreshToken) {
		if err := apiServer.Store.SetAntigravitySubscriptionStatus(req.Context(), sub.ID, "error"); err != nil {
			log.Error().Err(err).Str("subscription_id", sub.ID).Msg("failed to mark Antigravity subscription as needing re-authentication")
		}
		return nil, system.NewHTTPError409("Google no longer accepts this account's Antigravity sign-in; reconnect Google in Account settings")
	}
	return credentials, nil
}

// @Summary Update Antigravity credentials for a session
// @Description Persist the token file antigravity-acp rewrote (e.g. after resolving its project). Older captures are ignored.
// @Tags Antigravity
// @Accept json
// @Produce json
// @Param id path string true "Session ID"
// @Param body body types.AntigravityCredentials true "Captured token file"
// @Success 200 {object} map[string]string
// @Failure 409 {object} system.HTTPError "The token belongs to a sign-in that has since been replaced"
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
	// A desktop still running on a sign-in the user has since replaced must
	// not overwrite the new one, however recent its capture.
	stored, err := decryptAntigravityCredentials(sub.EncryptedCredentials)
	if err != nil {
		log.Error().Err(err).Str("subscription_id", sub.ID).Msg("failed to read Antigravity credentials")
		return nil, system.NewHTTPError500("failed to read credentials")
	}
	if stored.Token.RefreshToken != credentials.Token.RefreshToken {
		return nil, system.NewHTTPError409("a newer Google sign-in replaced this one")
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

// antigravityLoginState is sealed into the login_id handed to the browser, so
// a sign-in needs no server-side state. AES-GCM authenticates it: the client
// can neither read the PKCE verifier nor change whose login it is.
type antigravityLoginState struct {
	UserID         string    `json:"user_id"`
	OrganizationID string    `json:"organization_id,omitempty"`
	Verifier       string    `json:"verifier"`
	State          string    `json:"state"`
	Expires        time.Time `json:"expires"`
}

func antigravityOAuthConfig() *oauth2.Config {
	return &oauth2.Config{
		ClientID:     types.AntigravityOAuthClientID,
		ClientSecret: types.AntigravityOAuthClientSecret,
		RedirectURL:  types.AntigravityOAuthRedirectURI,
		Scopes:       types.AntigravityOAuthScopes,
		Endpoint: oauth2.Endpoint{
			AuthURL:   "https://accounts.google.com/o/oauth2/v2/auth",
			TokenURL:  types.AntigravityOAuthTokenURI,
			AuthStyle: oauth2.AuthStyleInParams,
		},
	}
}

func sealAntigravityLoginState(state antigravityLoginState) (string, error) {
	plaintext, err := json.Marshal(state)
	if err != nil {
		return "", err
	}
	key, err := crypto.GetEncryptionKey()
	if err != nil {
		return "", fmt.Errorf("get encryption key: %w", err)
	}
	return crypto.EncryptAES256GCM(plaintext, key)
}

func openAntigravityLoginState(loginID string) (*antigravityLoginState, error) {
	key, err := crypto.GetEncryptionKey()
	if err != nil {
		return nil, fmt.Errorf("get encryption key: %w", err)
	}
	plaintext, err := crypto.DecryptAES256GCM(loginID, key)
	if err != nil {
		return nil, err
	}
	var state antigravityLoginState
	if err := json.Unmarshal(plaintext, &state); err != nil {
		return nil, err
	}
	return &state, nil
}

// antigravityAuthorizationCode accepts what the user pasted: the bare code
// Google's callback page shows, or the callback URL itself. A URL must carry
// the state this sign-in started with.
func antigravityAuthorizationCode(pasted, expectedState string) (string, error) {
	pasted = strings.TrimSpace(pasted)
	if pasted == "" || len(pasted) > maxAntigravityLoginCodeLength || strings.ContainsAny(pasted, " \t\r\n") {
		return "", errors.New("paste the authorization code Google showed you")
	}
	if !strings.HasPrefix(pasted, "https://") {
		return pasted, nil
	}
	callback, err := url.Parse(pasted)
	if err != nil {
		return "", errors.New("could not read the pasted address")
	}
	query := callback.Query()
	if reason := query.Get("error"); reason != "" {
		return "", fmt.Errorf("Google sign-in was not completed: %s", reason)
	}
	if query.Get("state") != expectedState {
		return "", errors.New("this address belongs to a different sign-in attempt; start again")
	}
	code := query.Get("code")
	if code == "" {
		return "", errors.New("the pasted address has no authorization code")
	}
	return code, nil
}

// @Summary Start a Google sign-in for Antigravity
// @Description Return the Google sign-in URL and an opaque login_id to pass to oauth/complete
// @Tags Antigravity
// @Accept json
// @Produce json
// @Param body body types.StartAntigravityLoginRequest false "Optional organization whose Antigravity runtime should be enabled"
// @Success 200 {object} types.StartAntigravityLoginResponse
// @Security BearerAuth
// @Router /api/v1/antigravity-subscriptions/oauth/start [post]
func (apiServer *HelixAPIServer) startAntigravityLogin(_ http.ResponseWriter, req *http.Request) (*types.StartAntigravityLoginResponse, *system.HTTPError) {
	user := getRequestUser(req)
	if user == nil {
		return nil, system.NewHTTPError401("authentication required")
	}
	var startReq types.StartAntigravityLoginRequest
	if req.Body != nil {
		decoder := json.NewDecoder(io.LimitReader(req.Body, 8<<10))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&startReq); err != nil && !errors.Is(err, io.EOF) {
			return nil, system.NewHTTPError400("invalid request body: " + err.Error())
		}
	}
	orgID, httpErr := apiServer.authorizeAntigravityLoginOrg(req, user, startReq.OrganizationID)
	if httpErr != nil {
		return nil, httpErr
	}
	state := antigravityLoginState{
		UserID:         user.ID,
		OrganizationID: orgID,
		Verifier:       oauth2.GenerateVerifier(),
		State:          oauth2.GenerateVerifier(),
		Expires:        time.Now().Add(antigravityLoginTTL),
	}
	loginID, err := sealAntigravityLoginState(state)
	if err != nil {
		return nil, system.NewHTTPError500("failed to start Google sign-in")
	}
	signInURL := antigravityOAuthConfig().AuthCodeURL(state.State,
		oauth2.AccessTypeOffline,
		oauth2.SetAuthURLParam("prompt", "consent"),
		oauth2.S256ChallengeOption(state.Verifier),
	)
	return &types.StartAntigravityLoginResponse{LoginID: loginID, URL: signInURL}, nil
}

func (apiServer *HelixAPIServer) authorizeAntigravityLoginOrg(req *http.Request, user *types.User, orgRef string) (string, *system.HTTPError) {
	if orgRef == "" {
		return "", nil
	}
	org, err := apiServer.lookupOrg(req.Context(), orgRef)
	if err != nil {
		return "", system.NewHTTPError404("organization not found")
	}
	if _, err := apiServer.authorizeOrgOwner(req.Context(), user, org.ID); err != nil {
		return "", system.NewHTTPError403("not authorized to enable organization runtime")
	}
	return org.ID, nil
}

// @Summary Complete a Google sign-in for Antigravity
// @Description Exchange the authorization code Google showed (or the callback URL) for a refresh token and save it as the caller's Antigravity subscription
// @Tags Antigravity
// @Accept json
// @Produce json
// @Param body body types.CompleteAntigravityLoginRequest true "Login ID and authorization code"
// @Success 200 {object} types.AntigravitySubscription
// @Security BearerAuth
// @Router /api/v1/antigravity-subscriptions/oauth/complete [post]
func (apiServer *HelixAPIServer) completeAntigravityLogin(_ http.ResponseWriter, req *http.Request) (*types.AntigravitySubscription, *system.HTTPError) {
	user := getRequestUser(req)
	if user == nil {
		return nil, system.NewHTTPError401("authentication required")
	}
	var completeReq types.CompleteAntigravityLoginRequest
	decoder := json.NewDecoder(io.LimitReader(req.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&completeReq); err != nil {
		return nil, system.NewHTTPError400("invalid request body")
	}
	state, err := openAntigravityLoginState(completeReq.LoginID)
	if err != nil || state.UserID != user.ID {
		return nil, system.NewHTTPError400("this sign-in is not valid; start again")
	}
	if time.Now().After(state.Expires) {
		return nil, system.NewHTTPError400("this sign-in expired; start again")
	}
	// Org ownership may have changed since the sign-in started.
	if _, httpErr := apiServer.authorizeAntigravityLoginOrg(req, user, state.OrganizationID); httpErr != nil {
		return nil, httpErr
	}
	code, err := antigravityAuthorizationCode(completeReq.Code, state.State)
	if err != nil {
		return nil, system.NewHTTPError400(err.Error())
	}
	token, err := apiServer.exchangeAntigravityCode(req.Context(), code, state.Verifier)
	if err != nil {
		log.Warn().Err(err).Str("user_id", user.ID).Msg("Google rejected an Antigravity authorization code")
		return nil, system.NewHTTPError400("Google rejected the authorization code; start again and paste the newest code")
	}
	if token.RefreshToken == "" {
		return nil, system.NewHTTPError400("Google did not return a refresh token; start again")
	}
	credentials := types.AntigravityCredentials{
		Token: types.AntigravityToken{
			ClientID:     types.AntigravityOAuthClientID,
			ClientSecret: types.AntigravityOAuthClientSecret,
			RefreshToken: token.RefreshToken,
			TokenURI:     types.AntigravityOAuthTokenURI,
			Scopes:       types.AntigravityOAuthScopes,
		},
		CapturedAt: time.Now().UTC(),
	}
	subscription, err := apiServer.createAntigravitySubscriptionFromCredentials(req.Context(), user.ID, state.OrganizationID, credentials)
	if err != nil {
		log.Error().Err(err).Str("user_id", user.ID).Msg("failed to save Antigravity subscription")
		return nil, system.NewHTTPError500("failed to save Google subscription")
	}
	return subscription, nil
}

// antigravityGoogle is the part of Google's OAuth API Helix calls. Tests
// replace it; nothing else does.
type antigravityGoogle interface {
	Exchange(ctx context.Context, code, verifier string) (*oauth2.Token, error)
	// Refresh reports whether Google still honours a refresh token.
	Refresh(ctx context.Context, refreshToken string) error
}

type googleAntigravityOAuth struct{}

func (googleAntigravityOAuth) Exchange(ctx context.Context, code, verifier string) (*oauth2.Token, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return antigravityOAuthConfig().Exchange(ctx, code, oauth2.VerifierOption(verifier))
}

func (googleAntigravityOAuth) Refresh(ctx context.Context, refreshToken string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err := antigravityOAuthConfig().TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken}).Token()
	return err
}

func (apiServer *HelixAPIServer) antigravityGoogleOAuth() antigravityGoogle {
	if apiServer.antigravityGoogle != nil {
		return apiServer.antigravityGoogle
	}
	return googleAntigravityOAuth{}
}

func (apiServer *HelixAPIServer) exchangeAntigravityCode(ctx context.Context, code, verifier string) (*oauth2.Token, error) {
	return apiServer.antigravityGoogleOAuth().Exchange(ctx, code, verifier)
}

// Desktops re-read their credentials every 30s; Google is asked about a
// token at most this often.
const antigravityTokenProbeInterval = 15 * time.Minute

var antigravityTokenProbes sync.Map // subscription ID → time.Time of last probe

// antigravityTokenRevoked asks Google whether the stored refresh token still
// works. Only an explicit invalid_grant counts: a network failure or any
// other error is inconclusive and never marks a subscription broken.
func (apiServer *HelixAPIServer) antigravityTokenRevoked(ctx context.Context, subscriptionID, refreshToken string) bool {
	if last, ok := antigravityTokenProbes.Load(subscriptionID); ok && time.Since(last.(time.Time)) < antigravityTokenProbeInterval {
		return false
	}
	err := apiServer.antigravityGoogleOAuth().Refresh(ctx, refreshToken)
	var retrieveErr *oauth2.RetrieveError
	if errors.As(err, &retrieveErr) && retrieveErr.ErrorCode == "invalid_grant" {
		antigravityTokenProbes.Delete(subscriptionID)
		return true
	}
	if err != nil {
		log.Warn().Err(err).Str("subscription_id", subscriptionID).Msg("could not check Antigravity token with Google")
	}
	antigravityTokenProbes.Store(subscriptionID, time.Now())
	return false
}

func (apiServer *HelixAPIServer) createAntigravitySubscriptionFromCredentials(ctx context.Context, userID, orgID string, credentials types.AntigravityCredentials) (*types.AntigravitySubscription, error) {
	encrypted, err := encryptAntigravityCredentials(credentials)
	if err != nil {
		return nil, err
	}
	// Enable the harness first: it doesn't need the subscription, and a
	// failure then leaves the user's previous sign-in untouched.
	if err := apiServer.enableSubscriptionCodeAgentHarness(ctx, orgID, userID, types.CodeAgentRuntimeAntigravityCLI); err != nil {
		return nil, err
	}
	// Signing in again replaces the previous Google account. The swap runs in
	// one transaction on a detached context, so a client that disconnects
	// mid-request can't leave the old subscription behind.
	subscription, err := apiServer.Store.ReplaceAntigravitySubscription(context.WithoutCancel(ctx), &types.AntigravitySubscription{
		OwnerID: userID, OwnerType: types.OwnerTypeUser, Name: "My Google Subscription",
		EncryptedCredentials: encrypted, Status: "active", LastRefreshedAt: &credentials.CapturedAt, CreatedBy: userID,
	})
	if err != nil {
		return nil, err
	}
	return subscription, nil
}
