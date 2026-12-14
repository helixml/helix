package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	authpkg "github.com/helixml/helix/api/pkg/auth"
	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/services"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

var (
	ErrNotFound = errors.New("not found")
	ErrMultiple = errors.New("multiple found")
)

func userResponse(user *types.User, token string) types.UserResponse {
	return types.UserResponse{
		ID:                  user.ID,
		Email:               user.Email,
		Token:               token,
		Name:                user.FullName,
		GitCommitName:       user.GitCommitName,
		GitCommitEmail:      user.GitCommitEmail,
		PRFooterTemplate:    user.PRFooterTemplate,
		DefaultPRFooter:     services.DefaultPRFooterTemplate,
		Admin:               user.Admin,
		OnboardingCompleted: user.OnboardingCompleted,
		Waitlisted:          user.Waitlisted,
		EmailVerified:       user.EmailVerified,
		AlphaFeatures:       []string(user.AlphaFeatures),
	}
}

// passwordAuthEnabled reports whether Helix-managed passwords may be used to
// sign in or to set, reset or change a password. Only the regular provider
// owns credentials: under OIDC the identity provider does, and the SSO email
// domain allow list and waitlist are enforced on SSO sign-in alone, so any
// password path would sidestep them. Unknown providers allow neither mode.
func (s *HelixAPIServer) passwordAuthEnabled() bool {
	return s.Cfg.Auth.Provider == types.AuthProviderRegular
}

// oidcAuthEnabled reports whether the OIDC login and callback flows may run.
func (s *HelixAPIServer) oidcAuthEnabled() bool {
	return s.Cfg.Auth.Provider == types.AuthProviderOIDC && s.oidcClient != nil
}

// refusePasswordAuth writes a 403 and returns true when password flows are
// disabled for the configured provider.
func (s *HelixAPIServer) refusePasswordAuth(w http.ResponseWriter) bool {
	if s.passwordAuthEnabled() {
		return false
	}
	http.Error(w, "Password authentication is disabled: sign in with SSO", http.StatusForbidden)
	return true
}

// isDelegatedAPIKey reports whether a key type is handed to someone other
// than its owner: embed keys are given to visitors of an embedded page, bot
// instance keys to org bot sandboxes that serve other people, and app keys
// to the users of an app.
func isDelegatedAPIKey(keyType types.APIKeyType) bool {
	switch keyType {
	case types.APIkeytypeEmbed, types.APIkeytypeBotInstance, types.APIkeytypeApp:
		return true
	}
	return false
}

// delegatedKeyUserResponse is what /auth/user returns for a delegated key:
// the owner's ID, which callers use to address the owner, and none of the
// owner's profile (email, name, admin flag, commit identity). Onboarding is
// reported complete so the frontend never redirects the visitor into the
// owner's account flows.
func delegatedKeyUserResponse(user *types.User) types.UserResponse {
	return types.UserResponse{
		ID:                  user.ID,
		OnboardingCompleted: true,
		DefaultPRFooter:     services.DefaultPRFooterTemplate,
	}
}

// Cookies are set, used and deleted at different points in the lifecycle of the request.
// If found it hard to line these up correctly, especially the paths, so we'll use a struct to
// represent each cookie.
type Cookie struct {
	Name string
	Path string
}

var (
	accessTokenCookie = Cookie{
		Name: "access_token",
		Path: "/",
	}
	refreshTokenCookie = Cookie{
		Name: "refresh_token",
		Path: "/",
	}
	stateCookie = Cookie{
		Name: "state",
		Path: "",
	}
	nonceCookie = Cookie{
		Name: "nonce",
		Path: "",
	}
	redirectURICookie = Cookie{
		Name: "redirect_uri",
		Path: "",
	}
)

// CookieManager is a helper for setting, getting and deleting cookies.
type CookieManager struct {
	SecureCookies bool
	MaxAge        int // Max age in seconds, 0 = session cookie
}

func NewCookieManager(config *config.ServerConfig) *CookieManager {
	var secureCookies bool

	if config.Auth.OIDC.SecureCookies {
		// Explicit override: OIDC_SECURE_COOKIES=true forces secure cookies
		// regardless of SERVER_URL protocol (e.g., behind HTTPS proxy)
		secureCookies = true
		log.Debug().Msg("OIDC_SECURE_COOKIES=true - forcing secure cookies")
	} else {
		// Auto-detect secure cookies based on SERVER_URL protocol
		// - HTTPS: use Secure cookies (standard secure behavior)
		// - HTTP: use non-Secure cookies (Safari strictly rejects Secure cookies over HTTP)
		secureCookies = strings.HasPrefix(config.WebServer.URL, "https://")
	}

	return &CookieManager{
		SecureCookies: secureCookies,
		MaxAge:        config.Auth.OIDC.CookieMaxAge,
	}
}

func (cm *CookieManager) Set(w http.ResponseWriter, c Cookie, value string) {
	cookie := &http.Cookie{
		Name:     c.Name,
		Path:     c.Path,
		Value:    value,
		MaxAge:   cm.MaxAge, // 0 = session cookie, >0 = persistent cookie (seconds)
		Secure:   cm.SecureCookies,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
	http.SetCookie(w, cookie)
}

func (cm *CookieManager) Get(r *http.Request, c Cookie) (string, error) {
	// Check that there's only one cookie with this name, had issues before where there were
	// multiple cookies with this name
	cookies := r.CookiesNamed(c.Name)
	numNamedCookies := 0
	for _, cookie := range cookies {
		if cookie.Name == c.Name {
			numNamedCookies++
		}
	}
	if numNamedCookies == 0 {
		return "", fmt.Errorf("%w: %s", ErrNotFound, c.Name)
	}
	if numNamedCookies > 1 {
		return "", fmt.Errorf("%w: %s", ErrMultiple, c.Name)
	}
	return cookies[0].Value, nil
}

func (cm *CookieManager) DeleteAllCookies(w http.ResponseWriter) {
	cm.delete(w, accessTokenCookie)
	cm.delete(w, refreshTokenCookie)
	cm.delete(w, stateCookie)
	cm.delete(w, nonceCookie)
	cm.delete(w, redirectURICookie)
}

func (cm *CookieManager) delete(w http.ResponseWriter, c Cookie) {
	cookie := &http.Cookie{
		Name:     c.Name,
		Path:     c.Path,
		Value:    "",
		MaxAge:   -1,
		Secure:   cm.SecureCookies,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
	http.SetCookie(w, cookie)
}

func randString(nByte int) (string, error) {
	b := make([]byte, nByte)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// isSameOriginRedirect returns true if candidate is a relative path or shares
// the scheme+host with serverURL. Empty input is rejected so the caller falls
// back to the configured WebServer.URL rather than 302-ing to an empty
// Location. Used to keep the logout redirect_uri query parameter from being
// weaponized as an open-redirect/phishing primitive.
func isSameOriginRedirect(candidate, serverURL string) bool {
	if candidate == "" {
		return false
	}
	// Browsers (notably Chrome) normalize backslashes to forward slashes when
	// parsing authority components, so `/\evil.com/foo` is treated as host
	// `evil.com`. Go's net/url does not, which would otherwise let a
	// backslash-prefixed value slip through the relative-path branch.
	if strings.ContainsAny(candidate, "\\") {
		return false
	}
	cu, err := url.Parse(candidate)
	if err != nil {
		return false
	}
	// Relative URLs (no scheme, no host) stay on this origin.
	if cu.Scheme == "" && cu.Host == "" {
		return true
	}
	su, err := url.Parse(serverURL)
	if err != nil || su.Host == "" {
		return false
	}
	// Host is case-insensitive per RFC 3986; scheme is case-insensitive too.
	return strings.EqualFold(cu.Scheme, su.Scheme) && strings.EqualFold(cu.Host, su.Host)
}

// register godoc
// @Summary Register
// @Description Register a new user
// @Tags    auth
// @Success 200
// @Param request    body types.RegisterRequest true "Request body with email and password.")
// @Router /api/v1/auth/register [post]
func (s *HelixAPIServer) register(w http.ResponseWriter, r *http.Request) {
	if !s.Cfg.Auth.RegistrationEnabled {
		http.Error(w, "Registration is disabled", http.StatusForbidden)
		return
	}
	// With OIDC, accounts are created on first SSO sign-in, which is where the
	// email-domain allow list and the waitlist are enforced. A password signup
	// would skip both and produce an active, unverified account.
	if !s.passwordAuthEnabled() {
		http.Error(w, "Registration is disabled: sign in with SSO", http.StatusForbidden)
		return
	}

	ctx := r.Context()

	var registerRequest types.RegisterRequest
	if err := json.NewDecoder(r.Body).Decode(&registerRequest); err != nil {
		log.Error().Err(err).Msg("Failed to decode register request")
		http.Error(w, "Failed to decode register request", http.StatusBadRequest)
		return
	}

	if registerRequest.Email == "" {
		http.Error(w, "Email is required", http.StatusBadRequest)
		return
	}

	if registerRequest.Password == "" {
		http.Error(w, "Password is required", http.StatusBadRequest)
		return
	}

	if registerRequest.Password != registerRequest.PasswordConfirm {
		http.Error(w, "Password and password confirmation do not match", http.StatusBadRequest)
		return
	}

	// One canonical form for the address everywhere it is matched
	// (accounts, invitations).
	registerRequest.Email = store.NormalizeEmail(registerRequest.Email)

	existingUser, err := s.Store.GetUser(ctx, &store.GetUserQuery{
		Email: registerRequest.Email,
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		log.Error().Err(err).Msg("Failed to check if user exists")
		http.Error(w, "Failed to check if user exists", http.StatusInternalServerError)
		return
	}
	if existingUser != nil {
		http.Error(w, "Email is already taken", http.StatusConflict)
		return
	}

	userID := system.GenerateUserID()
	user := &types.User{
		ID:           userID,
		Email:        registerRequest.Email,
		FullName:     registerRequest.FullName,
		Username:     registerRequest.Email,
		Password:     registerRequest.Password,
		Type:         types.OwnerTypeUser,
		AuthProvider: types.AuthProviderRegular,
		CreatedAt:    time.Now(),
	}

	createdUser, err := s.authenticator.CreateUser(ctx, user)
	if err != nil {
		log.Error().Err(err).Msg("Failed to create user")
		http.Error(w, "Failed to create user", http.StatusInternalServerError)
		return
	}

	// Accept the organization invitation from the invite link, if any.
	// Password sign-up does not prove ownership of the email address, so
	// pending invitations are never accepted by email alone (anyone could
	// register an invited address and take the invited role). The proof is
	// the invitation's secret token, sent only to that address; the ID
	// alone is visible to org members and is not enough. Best-effort — a
	// failure here shouldn't prevent the user from signing in; they can
	// accept from the link later.
	if registerRequest.InvitationID != "" {
		if _, err := s.acceptInvitation(ctx, createdUser, registerRequest.InvitationID, registerRequest.InvitationToken); err != nil {
			log.Warn().Err(err).Str("user_id", createdUser.ID).Msg("failed to accept invitation on registration")
		}
	}

	// Notify admins about new waitlisted signup
	if createdUser.Waitlisted && s.adminAlerter != nil {
		s.adminAlerter.SendWaitlistSignupAlert(createdUser)
	}

	// Sign the new account in the way a password login does.
	if !s.startRegularSession(w, r, createdUser) {
		return
	}
	writeResponse(w, userResponse(createdUser, ""), http.StatusOK)
}

// startRegularSession signs user in with a server-side session and its
// cookies, as a password login does, and reports whether it did. Password
// sign-ups and resets used to set a bare JWT cookie instead: that cookie
// bypassed the CSRF check, which only knew the session cookie, and could not
// be revoked by logout or by a later password change.
func (s *HelixAPIServer) startRegularSession(w http.ResponseWriter, r *http.Request, user *types.User) bool {
	if s.sessionManager == nil {
		log.Error().Msg("session manager is not configured")
		http.Error(w, "Failed to create session", http.StatusInternalServerError)
		return false
	}
	_, err := s.sessionManager.CreateSession(r.Context(), w, r, user.ID, types.AuthProviderRegular, "", "", "", time.Time{})
	if err != nil {
		log.Error().Err(err).Msg("Failed to create session")
		http.Error(w, "Failed to create session", http.StatusInternalServerError)
		return false
	}
	return true
}

// adoptLegacyJWTCookie moves a browser that is still signed in with a legacy
// JWT cookie (set by sign-up and reset before they issued sessions) onto a
// server-side session: the session cookies are set and the JWT cookies
// cleared. The JWT itself stays accepted until it expires but is never
// renewed, so nobody is signed out and no new JWT cookie is issued.
func (s *HelixAPIServer) adoptLegacyJWTCookie(w http.ResponseWriter, r *http.Request, user *types.User) {
	if s.sessionManager == nil || user == nil || user.ID == "" || !s.passwordAuthEnabled() {
		return
	}
	if _, err := s.sessionManager.CreateSession(r.Context(), w, r, user.ID, types.AuthProviderRegular, "", "", "", time.Time{}); err != nil {
		log.Warn().Err(err).Str("user_id", user.ID).Msg("Failed to move legacy JWT cookie to a session")
		return
	}
	NewCookieManager(s.Cfg).DeleteAllCookies(w)
	log.Info().Str("user_id", user.ID).Msg("Moved legacy JWT cookie to a server-side session")
}

// refuseScopedKeyAccountChange writes a 403 and returns true when the caller
// authenticated with a scoped API key. Such a key (org, project, session, app
// or embed; minted for sandboxes and agents) grants less than the account it
// belongs to, so it must not be able to change that account's password or
// profile and then sign in as its owner with everything the scope withheld.
func refuseScopedKeyAccountChange(w http.ResponseWriter, user *types.User) bool {
	if !isScopedAPIKeyCaller(user) {
		return false
	}
	http.Error(w, "a scoped API key cannot change the account; use a personal API key or sign in", http.StatusForbidden)
	return true
}

// currentSessionID returns the ID of the session cookie that authenticated r,
// or "" when it was authenticated some other way.
func (s *HelixAPIServer) currentSessionID(r *http.Request) string {
	if s.sessionManager == nil {
		return ""
	}
	session, err := s.sessionManager.GetSessionFromRequest(r.Context(), r)
	if err != nil || session == nil {
		return ""
	}
	return session.ID
}

// accountUpdate godoc
// @Summary Update Account
// @Description Update the account information for the authenticated user
// @Tags    auth
// @Success 200 {object} types.UserResponse
// @Param request body types.AccountUpdateRequest true "Account settings"
// @Router /api/v1/auth/update [post]
// @Security BearerAuth
func (s *HelixAPIServer) accountUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		return
	}

	ctx := r.Context()

	user := getRequestUser(r)
	if user == nil || user.ID == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if refuseScopedKeyAccountChange(w, user) {
		return
	}

	var accountUpdateRequest types.AccountUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&accountUpdateRequest); err != nil {
		log.Error().Err(err).Msg("Failed to decode account update request")
		http.Error(w, "Failed to decode account update request", http.StatusBadRequest)
		return
	}

	existingUser, err := s.Store.GetUser(ctx, &store.GetUserQuery{
		ID: user.ID,
	})
	if err != nil {
		log.Error().Err(err).Str("user_id", user.ID).Msg("Failed to get user")
		http.Error(w, "Failed to get user", http.StatusInternalServerError)
		return
	}

	if existingUser == nil {
		http.Error(w, "User not found", http.StatusNotFound)
		return
	}

	if accountUpdateRequest.FullName != nil {
		fullName := strings.TrimSpace(*accountUpdateRequest.FullName)
		if fullName == "" {
			http.Error(w, "Full name cannot be empty", http.StatusBadRequest)
			return
		}
		existingUser.FullName = fullName
	}
	if accountUpdateRequest.GitCommitName != nil {
		gitCommitName := strings.TrimSpace(*accountUpdateRequest.GitCommitName)
		if strings.ContainsAny(gitCommitName, "\r\n") {
			http.Error(w, "Commit username cannot contain line breaks", http.StatusBadRequest)
			return
		}
		existingUser.GitCommitName = gitCommitName
	}
	if accountUpdateRequest.GitCommitEmail != nil {
		gitCommitEmail := strings.TrimSpace(*accountUpdateRequest.GitCommitEmail)
		if gitCommitEmail != "" {
			parsed, err := mail.ParseAddress(gitCommitEmail)
			if err != nil || parsed.Address != gitCommitEmail {
				http.Error(w, "Commit email must be a valid email address", http.StatusBadRequest)
				return
			}
		}
		existingUser.GitCommitEmail = gitCommitEmail
	}
	if accountUpdateRequest.ResetPRFooter {
		existingUser.PRFooterTemplate = nil
	} else if accountUpdateRequest.PRFooterTemplate != nil {
		if err := services.ValidatePRFooterTemplate(*accountUpdateRequest.PRFooterTemplate); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		existingUser.PRFooterTemplate = accountUpdateRequest.PRFooterTemplate
	}

	updatedUser, err := s.Store.UpdateUser(ctx, existingUser)
	if err != nil {
		log.Error().Err(err).Str("user_id", user.ID).Msg("Failed to update user")
		http.Error(w, "Failed to update user", http.StatusInternalServerError)
		return
	}

	cm := NewCookieManager(s.Cfg)
	accessToken, err := cm.Get(r, accessTokenCookie)
	if err != nil {
		log.Debug().Err(err).Str("cookie", accessTokenCookie.Name).Msg("failed to get cookie")
		accessToken = ""
	}

	response := userResponse(updatedUser, accessToken)
	writeResponse(w, response, http.StatusOK)
}

// passwordReset godoc
// @Summary Password Reset
// @Description Reset the password for a user
// @Tags    auth
// @Success 200
// @Param request    body types.PasswordResetRequest true "Request body with email.")
// @Router /api/v1/auth/password-reset [post]
func (s *HelixAPIServer) passwordReset(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		return
	}
	if s.refusePasswordAuth(w) {
		return
	}

	var passwordResetRequest types.PasswordResetRequest
	if err := json.NewDecoder(r.Body).Decode(&passwordResetRequest); err != nil {
		log.Error().Err(err).Msg("Failed to decode password reset request")
		http.Error(w, "Failed to decode password reset request", http.StatusBadRequest)
		return
	}

	if passwordResetRequest.Email == "" {
		http.Error(w, "Email is required", http.StatusBadRequest)
		return
	}

	user, err := s.Store.GetUser(r.Context(), &store.GetUserQuery{
		Email: passwordResetRequest.Email,
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		log.Error().Err(err).Msg("Failed to get user")
		http.Error(w, "Failed to get user", http.StatusInternalServerError)
		return
	}
	if user == nil {
		// Answer as for a known address: this endpoint is unauthenticated,
		// and a different answer would tell anyone which addresses have an
		// account. The mail simply is not sent.
		log.Debug().Msg("password reset requested for an unknown email")
		w.WriteHeader(http.StatusOK)
		return
	}

	// The mail is sent after the response, and a delivery failure is logged
	// rather than reported: the answer is the same whatever happened, so it
	// says nothing about the address. Detached from the request so a client
	// going away does not cancel the send.
	email, userID := user.Email, user.ID
	s.passwordResetSends.Add(1)
	go func() {
		defer s.passwordResetSends.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := s.authenticator.RequestPasswordReset(ctx, email); err != nil {
			log.Error().Err(err).Str("user_id", userID).Msg("Failed to send password reset email")
		}
	}()

	w.WriteHeader(http.StatusOK)
}

// passwordResetComplete godoc
// @Summary Complete Password Reset
// @Description Complete the password reset process using the access token from the reset email
// @Tags    auth
// @Success 200
// @Param request    body types.PasswordResetCompleteRequest true "Request body with access token and new password."
// @Router /api/v1/auth/password-reset-complete [post]
func (s *HelixAPIServer) passwordResetComplete(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		return
	}
	if s.refusePasswordAuth(w) {
		return
	}

	ctx := r.Context()

	var passwordResetCompleteRequest types.PasswordResetCompleteRequest
	if err := json.NewDecoder(r.Body).Decode(&passwordResetCompleteRequest); err != nil {
		log.Error().Err(err).Msg("Failed to decode password reset complete request")
		http.Error(w, "Failed to decode password reset complete request", http.StatusBadRequest)
		return
	}

	if passwordResetCompleteRequest.AccessToken == "" {
		http.Error(w, "Access token is required", http.StatusBadRequest)
		return
	}

	if passwordResetCompleteRequest.NewPassword == "" {
		http.Error(w, "New password is required", http.StatusBadRequest)
		return
	}

	user, err := s.authenticator.PasswordResetComplete(ctx, passwordResetCompleteRequest.AccessToken, passwordResetCompleteRequest.NewPassword)
	if err != nil {
		log.Error().Err(err).Msg("Failed to complete password reset")
		http.Error(w, "Failed to complete password reset: "+err.Error(), http.StatusBadRequest)
		return
	}
	// Failures against the old password no longer lock the account.
	if s.loginThrottle != nil {
		s.loginThrottle.clearAccount(user.Email)
	}

	// A reset is how an account is recovered from whoever holds the old
	// password, so every session that password opened is closed, and any
	// legacy JWT cookie this browser holds goes with them.
	NewCookieManager(s.Cfg).DeleteAllCookies(w)
	if s.sessionManager != nil {
		if err := s.sessionManager.RevokeUserSessions(ctx, user.ID, ""); err != nil {
			log.Error().Err(err).Str("user_id", user.ID).Msg("Failed to revoke sessions after password reset")
			http.Error(w, "Password changed, but failed to sign out existing sessions", http.StatusInternalServerError)
			return
		}
	}

	// The password is changed, but an inactive account does not get a session.
	if accessErr := user.AccountAccessError(); accessErr != nil {
		http.Error(w, accessErr.Error(), http.StatusForbidden)
		return
	}

	// The reset token is not a session; sign in as a password login does.
	if !s.startRegularSession(w, r, user) {
		return
	}
	writeResponse(w, userResponse(user, ""), http.StatusOK)
}

// passwordUpdate godoc
// @Summary Update Password
// @Description Update the password for the authenticated user
// @Tags    auth
// @Success 200
// @Param request    body types.PasswordUpdateRequest true "Request body with new password."
// @Router /api/v1/auth/password-update [post]
// @Security BearerAuth
func (s *HelixAPIServer) passwordUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		return
	}
	if s.refusePasswordAuth(w) {
		return
	}

	ctx := r.Context()

	user := getRequestUser(r)
	if user == nil || user.ID == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if refuseScopedKeyAccountChange(w, user) {
		return
	}

	var passwordUpdateRequest types.PasswordUpdateRequest
	if err := json.NewDecoder(r.Body).Decode(&passwordUpdateRequest); err != nil {
		log.Error().Err(err).Msg("Failed to decode password update request")
		http.Error(w, "Failed to decode password update request", http.StatusBadRequest)
		return
	}

	if passwordUpdateRequest.NewPassword == "" {
		http.Error(w, "New password is required", http.StatusBadRequest)
		return
	}

	err := s.authenticator.UpdatePassword(ctx, user.ID, passwordUpdateRequest.NewPassword)
	if err != nil {
		log.Error().Err(err).Str("user_id", user.ID).Msg("Failed to update password")
		http.Error(w, "Failed to update password: "+err.Error(), http.StatusBadRequest)
		return
	}

	// A new password signs out every other session: the browser that set it
	// keeps its own, anything else (a stolen cookie, a shared machine) has
	// to present the new password.
	if s.sessionManager != nil {
		if err := s.sessionManager.RevokeUserSessions(ctx, user.ID, s.currentSessionID(r)); err != nil {
			log.Error().Err(err).Str("user_id", user.ID).Msg("Failed to revoke other sessions after password update")
			http.Error(w, "Password changed, but failed to sign out other sessions", http.StatusInternalServerError)
			return
		}
	}

	w.WriteHeader(http.StatusOK)
}

// login godoc
// @Summary Login
// @Description Login to the application
// @Tags    auth
// @Success 200
// @Param request    body types.LoginRequest true "Request body with redirect URI.")
// @Router /api/v1/auth/login [post]
func (s *HelixAPIServer) login(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		return
	}

	var loginRequest types.LoginRequest
	if err := json.NewDecoder(r.Body).Decode(&loginRequest); err != nil {
		log.Error().Err(err).Msg("Failed to decode login request")
		http.Error(w, "Failed to decode login request", http.StatusBadRequest)
		return
	}

	state, err := randString(64)
	if err != nil {
		log.Error().Err(err).Msg("Failed to generate state")
		http.Error(w, "Internal error", http.StatusInternalServerError)
		return
	}
	nonce, err := randString(64)
	if err != nil {
		log.Error().Err(err).Msg("Failed to generate nonce")
		http.Error(w, "Internal error", http.StatusInternalServerError)
		return
	}
	cookieManager := NewCookieManager(s.Cfg)
	cookieManager.Set(w, stateCookie, state)
	cookieManager.Set(w, nonceCookie, nonce)
	// Store the original URL if provided in the "redirect_uri" query parameter
	if loginRequest.RedirectURI != "" {
		// Validate the redirect URI - must be same origin as the request
		// This prevents open redirect attacks while allowing multiple hostnames
		parsedRedirect, err := url.Parse(loginRequest.RedirectURI)
		if err != nil {
			log.Debug().Err(err).Str("redirect_uri", loginRequest.RedirectURI).Msg("Invalid redirect URI format")
			http.Error(w, "invalid redirect URI format", http.StatusBadRequest)
			return
		}
		// Get the request's origin from the Host header
		requestHost := r.Host
		if parsedRedirect.Host != requestHost {
			log.Debug().Str("request_host", requestHost).Str("redirect_host", parsedRedirect.Host).Msg("Invalid redirect URI - host mismatch")
			http.Error(w, fmt.Sprintf("invalid redirect URI: host %s does not match request host %s", parsedRedirect.Host, requestHost), http.StatusBadRequest)
			return
		}
		cookieManager.Set(w, redirectURICookie, loginRequest.RedirectURI)
	}

	if loginRequest.Email != "" && loginRequest.Password != "" {
		if s.refusePasswordAuth(w) {
			return
		}
		// An unknown address and a wrong password get the same answer, so
		// the login form cannot be used to find out which addresses have an
		// account.
		const invalidCredentials = "Invalid email or password"
		// Repeated failures for an account or from one client are refused
		// before any lookup, the same way for known and unknown addresses.
		// The attempt is reserved before any lookup, the same way for known
		// and unknown addresses, so parallel requests cannot exceed the limit.
		var attempt *loginAttempt
		if s.loginThrottle != nil {
			var wait time.Duration
			attempt, wait = s.loginThrottle.reserve(loginRequest.Email, loginClientKey(r, s.loginTrustedProxies))
			if attempt == nil {
				writeLoginThrottled(w, wait)
				return
			}
		}
		user, err := s.Store.GetUser(r.Context(), &store.GetUserQuery{
			Email: loginRequest.Email,
		})
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			log.Error().Err(err).Msg("Failed to get user")
			http.Error(w, "Failed to get user", http.StatusInternalServerError)
			return
		}
		if user == nil {
			// Spend the bcrypt work a real attempt would, so the response
			// time does not say whether the address has an account.
			_ = s.authenticator.ValidatePassword(r.Context(), authpkg.PasswordTimingDecoy(), loginRequest.Password)
			log.Debug().Msg("login attempt for an unknown email")
			http.Error(w, invalidCredentials, http.StatusUnauthorized)
			return
		}

		err = s.authenticator.ValidatePassword(r.Context(), user, loginRequest.Password)
		if err != nil {
			log.Debug().Err(err).Str("user_id", user.ID).Msg("Failed to validate password")
			http.Error(w, invalidCredentials, http.StatusUnauthorized)
			return
		}
		if attempt != nil {
			attempt.Succeeded()
		}

		// Create a BFF session for this user
		// For regular auth, we don't have OIDC tokens
		_, err = s.sessionManager.CreateSession(
			r.Context(),
			w,
			r,
			user.ID,
			types.AuthProviderRegular,
			"",          // no OIDC access token
			"",          // no OIDC refresh token
			"",          // no OIDC ID token
			time.Time{}, // no OIDC token expiry
		)
		if err != nil {
			log.Error().Err(err).Msg("Failed to create session")
			http.Error(w, "Failed to create session", http.StatusInternalServerError)
			return
		}

		// Return user info without token (frontend doesn't need it with BFF)
		response := userResponse(user, "")
		writeResponse(w, response, http.StatusOK)

		return
	}
	if s.oidcAuthEnabled() {
		redirectURL := s.oidcClient.GetAuthURL(state, nonce)
		if redirectURL == "" {
			log.Error().Msg("empty redirect URL")
			http.Error(w, "empty redirect URL", http.StatusBadGateway)
			return
		}
		log.Trace().Str("auth_url", redirectURL).Msg("Redirecting to auth URL")

		// If get_url=true query param is set, return the URL as JSON instead of redirecting
		// This is needed because browsers can't follow cross-origin redirects from fetch()
		if r.URL.Query().Get("get_url") == "true" {
			writeResponse(w, map[string]string{"url": redirectURL}, http.StatusOK)
			return
		}

		http.Redirect(w, r, redirectURL, http.StatusFound)
		return
	}
	// Regular auth provider - email and password are required
	log.Error().Msg("Email and password are required for regular authentication")
	http.Error(w, "Email and password are required", http.StatusBadRequest)
}

// callback godoc
// @Summary Callback from OIDC provider
// @Description The callback receiver from the OIDC provider
// @Tags    auth
// @Success 200
// @Param code query string true "The code from the OIDC provider"
// @Param state query string true "The state from the OIDC provider"
// @Router /api/v1/auth/callback [get]
func (s *HelixAPIServer) callback(w http.ResponseWriter, r *http.Request) {
	if !s.oidcAuthEnabled() {
		http.Error(w, "OIDC not turned on", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	cm := NewCookieManager(s.Cfg)
	state, err := cm.Get(r, stateCookie)
	if err != nil {
		log.Error().Err(err).Msg("Failed to get state")
		cm.DeleteAllCookies(w)
		// Redirect to the homepage
		http.Redirect(w, r, s.Cfg.WebServer.URL, http.StatusFound)
		return
	}
	if state == "" || r.URL.Query().Get("state") != state {
		log.Debug().Str("state", r.URL.Query().Get("state")).Str("cookie", state).Msg("state did not match")
		// Remove the cookies and start again
		cm.DeleteAllCookies(w)
		// Redirect to the homepage
		http.Redirect(w, r, s.Cfg.WebServer.URL, http.StatusFound)
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		log.Debug().Msg("No code found in callback")
		cm.DeleteAllCookies(w)
		http.Redirect(w, r, s.Cfg.WebServer.URL, http.StatusFound)
		return
	}

	oauth2Token, err := s.oidcClient.Exchange(ctx, code)
	if err != nil {
		log.Error().
			Err(err).
			Str("provider_url", s.Cfg.Auth.OIDC.URL).
			Str("callback_url", fmt.Sprintf("%s/api/v1/auth/callback", s.Cfg.WebServer.URL)).
			Msg("Failed to exchange token")
		http.Error(w, "Failed to exchange token", http.StatusInternalServerError)
		return
	}

	idToken, err := s.oidcClient.VerifyIDToken(ctx, oauth2Token)
	if err != nil {
		log.Error().Err(err).Msg("Failed to verify ID Token")
		http.Error(w, "Failed to verify ID Token", http.StatusInternalServerError)
		return
	}
	rawIDToken, _ := oauth2Token.Extra("id_token").(string)

	nonce, err := cm.Get(r, nonceCookie)
	if err != nil {
		log.Debug().Err(err).Msg("Failed to get nonce")
		http.Error(w, "nonce not found", http.StatusBadRequest)
		return
	}
	if idToken.Nonce != nonce {
		log.Debug().Str("nonce", idToken.Nonce).Str("cookie", nonce).Msg("nonce did not match")
		http.Error(w, "nonce did not match", http.StatusBadRequest)
		return
	}

	// Validate access token is present
	if oauth2Token.AccessToken == "" {
		log.Debug().Msg("access_token is empty")
		http.Error(w, "access_token is empty", http.StatusBadRequest)
		return
	}

	// Get or create user from OIDC claims via ValidateUserToken
	// This handles user lookup/creation in the database
	user, err := s.oidcClient.ValidateUserToken(ctx, oauth2Token.AccessToken)
	if errors.Is(err, authpkg.ErrOIDCEmailCollision) {
		log.Warn().Err(err).Msg("OIDC sign-in refused")
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		log.Error().Err(err).Msg("Failed to validate user token and get/create user")
		http.Error(w, "Failed to get user info", http.StatusInternalServerError)
		return
	}

	// Log if no refresh token received
	if oauth2Token.RefreshToken == "" {
		log.Warn().Msg("No refresh token received from OIDC provider. Set OIDC_OFFLINE_ACCESS=true for Google to enable token refresh.")
	}

	// Create a BFF session with OIDC tokens stored on the backend
	_, err = s.sessionManager.CreateSession(
		ctx,
		w,
		r,
		user.ID,
		types.AuthProviderOIDC,
		oauth2Token.AccessToken,
		oauth2Token.RefreshToken,
		rawIDToken,
		oauth2Token.Expiry,
	)
	if err != nil {
		log.Error().Err(err).Msg("Failed to create session")
		http.Error(w, "Failed to create session", http.StatusInternalServerError)
		return
	}

	log.Info().
		Str("user_id", user.ID).
		Bool("has_refresh_token", oauth2Token.RefreshToken != "").
		Time("token_expiry", oauth2Token.Expiry).
		Msg("Created BFF session for OIDC user")

	// Check if we have a stored redirect URI
	redirectURI := s.Cfg.WebServer.URL // default redirect
	if cookie, err := cm.Get(r, redirectURICookie); err == nil {
		redirectURI = cookie
	}

	http.Redirect(w, r, redirectURI, http.StatusFound)
}

// user godoc
// @Summary User information
// @Description Get the current user's information
// @Tags    auth
// @Success 200 {object} types.UserResponse
// @Router /api/v1/auth/user [get]
func (s *HelixAPIServer) user(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if r.Method == http.MethodOptions {
		return
	}

	// Bearer / API key / access_token query param. Same reason as in
	// authenticated() above — this endpoint isn't behind extractMiddleware,
	// so we resolve the token ourselves to support embed pages. A credential
	// the browser sends by itself (the legacy access_token cookie) is left to
	// the cookie paths below, which move it onto a session.
	if s.authMiddleware != nil {
		if token, source := getRequestTokenWithSource(r); token != "" && source != "cookie" {
			user, err := s.authMiddleware.getUserFromToken(ctx, token)
			if err == nil && hasUser(user) {
				// A desktop key outside a project is held by code in the
				// container, not by its owner: like a delegated key it gets
				// the owner's id only.
				if isDelegatedAPIKey(user.APIKeyType) || s.authMiddleware.confinedDesktopKey(ctx, user) != nil {
					writeResponse(w, delegatedKeyUserResponse(user), http.StatusOK)
					return
				}
				dbUser, err := s.Store.GetUser(ctx, &store.GetUserQuery{ID: user.ID})
				if err == nil && dbUser != nil {
					responseUser := *dbUser
					responseUser.Admin = user.Admin
					response := userResponse(&responseUser, "")
					writeResponse(w, response, http.StatusOK)
					return
				}
			}
		}
	}

	// BFF pattern: Check for session cookie first
	if s.sessionManager != nil {
		session, err := s.sessionManager.GetSessionFromRequest(ctx, r)
		if err == nil && session != nil {
			// Get user info from database using session
			user, err := s.Store.GetUser(ctx, &store.GetUserQuery{ID: session.UserID})
			if err != nil {
				log.Error().Err(err).Str("user_id", session.UserID).Msg("Failed to get user for BFF session")
				http.Error(w, "Failed to get user info", http.StatusInternalServerError)
				return
			}
			responseUser := *user
			if s.authMiddleware != nil {
				responseUser.Admin = s.authMiddleware.isAdminWithContext(ctx, user.ID)
			}

			log.Debug().
				Str("session_id", session.ID).
				Str("user_id", session.UserID).
				Msg("User info retrieved via BFF session")

			response := userResponse(&responseUser, "")
			writeResponse(w, response, http.StatusOK)
			return
		}
	}

	// Fallback: Check for legacy access_token cookie (for backwards compatibility)
	cm := NewCookieManager(s.Cfg)
	accessToken, err := cm.Get(r, accessTokenCookie)
	if err != nil {
		log.Debug().Err(err).Str("cookie", accessTokenCookie.Name).Msg("failed to get cookie")
		http.Error(w, "Not authenticated", http.StatusUnauthorized)
		return
	}

	var user *types.User

	switch s.Cfg.Auth.Provider {
	case types.AuthProviderRegular:
		user, err = s.authenticator.ValidateUserToken(ctx, accessToken)
		if err != nil {
			// An expired or forged legacy cookie is a sign-in, not a fault.
			log.Debug().Err(err).Msg("Failed to validate user token")
			http.Error(w, "Not authenticated", http.StatusUnauthorized)
			return
		}
		s.adoptLegacyJWTCookie(w, r, user)
		accessToken = ""

	default:
		// OIDC-based auth (keycloak, oidc, or any future OIDC provider)
		// First check for stale Helix JWTs - this can happen when AUTH_PROVIDER
		// was changed from "regular" to "oidc" and user still has old cookies
		if looksLikeHelixJWT(accessToken) {
			log.Warn().Msg("detected Helix JWT while OIDC is configured - clearing cookies")
			cm.DeleteAllCookies(w)
			http.Error(w, "Token format mismatch: please log in again", http.StatusUnauthorized)
			return
		}
		// Uses ValidateUserToken which properly computes admin status from ADMIN_USER_IDS
		refreshToken, _ := cm.Get(r, refreshTokenCookie)
		var tokenExpiry time.Time
		user, err = s.oidcClient.ValidateUserToken(ctx, accessToken)
		if err != nil {
			log.Debug().Err(err).Msg("Failed to validate access token in /user, attempting refresh")

			// Try to refresh the token if we have a refresh token
			if refreshToken != "" && !looksLikeHelixJWT(refreshToken) {
				newToken, refreshErr := s.oidcClient.RefreshAccessToken(ctx, refreshToken)
				if refreshErr == nil && newToken.AccessToken != "" {
					// Retry validation with new token
					user, err = s.oidcClient.ValidateUserToken(ctx, newToken.AccessToken)
					if err == nil {
						log.Debug().Msg("Token refreshed and validated successfully in /user")
						accessToken = newToken.AccessToken
						if newToken.RefreshToken != "" {
							refreshToken = newToken.RefreshToken
						}
						tokenExpiry = newToken.Expiry
					}
				}
			}

			// If still failing after refresh attempt, return error
			if errors.Is(err, authpkg.ErrOIDCEmailCollision) {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			if err != nil {
				log.Error().Err(err).Msg("Failed to validate user token after refresh attempt")
				errStr := strings.ToLower(err.Error())
				if strings.Contains(errStr, "401") || strings.Contains(errStr, "unauthorized") {
					http.Error(w, "Unauthorized", http.StatusUnauthorized)
				} else {
					http.Error(w, "Failed to validate user token", http.StatusInternalServerError)
				}
				return
			}
		}
		// The browser signed in before sessions existed: move it onto one,
		// as the callback does, so its state-changing requests carry the CSRF
		// cookie. The IdP tokens live in the session from here on.
		s.adoptLegacyOIDCCookies(w, r, user, accessToken, refreshToken, tokenExpiry)
		accessToken = ""
	}

	response := userResponse(user, accessToken)
	writeResponse(w, response, http.StatusOK)
}

// adoptLegacyOIDCCookies moves a browser holding pre-session OIDC token
// cookies onto a server-side session (as the OIDC callback creates) and
// clears the legacy cookies.
func (s *HelixAPIServer) adoptLegacyOIDCCookies(w http.ResponseWriter, r *http.Request, user *types.User, accessToken, refreshToken string, expiry time.Time) {
	if s.sessionManager == nil || user == nil || user.ID == "" || !s.oidcAuthEnabled() {
		return
	}
	if _, err := s.sessionManager.CreateSession(r.Context(), w, r, user.ID, types.AuthProviderOIDC, accessToken, refreshToken, "", expiry); err != nil {
		log.Warn().Err(err).Str("user_id", user.ID).Msg("Failed to move legacy OIDC cookies to a session")
		return
	}
	NewCookieManager(s.Cfg).DeleteAllCookies(w)
	log.Info().Str("user_id", user.ID).Msg("Moved legacy OIDC cookies to a server-side session")
}

// session godoc
// @Summary Get current session info
// @Description Returns session info for BFF authentication. The frontend uses this to check if the user is logged in.
// @Tags    auth
// @Success 200 {object} types.SessionInfo
// @Failure 401 {string} string "Not authenticated"
// @Router /api/v1/auth/session [get]
func (s *HelixAPIServer) session(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// Try to get user from BFF session
	session, err := s.sessionManager.GetSessionFromRequest(ctx, r)
	if err != nil {
		// No valid session
		http.Error(w, "Not authenticated", http.StatusUnauthorized)
		return
	}

	// Get user info from database
	user, err := s.Store.GetUser(ctx, &store.GetUserQuery{ID: session.UserID})
	if err != nil {
		log.Error().Err(err).Str("user_id", session.UserID).Msg("Failed to get user for session")
		http.Error(w, "Failed to get user info", http.StatusInternalServerError)
		return
	}

	// Return user info without tokens
	response := userResponse(user, "")
	response.Admin = s.authMiddleware.isAdminWithContext(ctx, user.ID)
	writeResponse(w, response, http.StatusOK)
}

// user godoc
// @Summary Logout
// @Description Logout the user
// @Tags    auth
// @Param get_url query bool false "Return the logout URL instead of redirecting"
// @Param redirect_uri query string false "Post-logout redirect URI"
// @Success 200 {object} map[string]string
// @Router /api/v1/auth/logout [post]
func (s *HelixAPIServer) logout(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		return
	}

	var oidcIDToken string
	// Delete BFF session if one exists
	if session, err := s.sessionManager.GetSessionFromRequest(r.Context(), r); err == nil && session != nil {
		oidcIDToken = session.OIDCIDToken
		if err := s.sessionManager.DeleteSession(r.Context(), w, session.ID); err != nil {
			log.Warn().Err(err).Str("session_id", session.ID).Msg("Failed to delete session during logout")
		}
	}

	// Remove legacy cookies (for backward compatibility during migration)
	NewCookieManager(s.Cfg).DeleteAllCookies(w)

	// redirect_uri is set by the frontend from window.location.origin so the
	// post-logout redirect works regardless of which hostname the user hit.
	// Reject cross-origin values: this endpoint is on insecureRouter and
	// CSRF-exempt, so without validation any visitor can craft a logout link
	// that 302s the victim to a phishing site from the trusted Helix origin.
	postLogoutRedirect := r.URL.Query().Get("redirect_uri")
	if !isSameOriginRedirect(postLogoutRedirect, s.Cfg.WebServer.URL) {
		if postLogoutRedirect != "" {
			log.Warn().Str("rejected_redirect_uri", postLogoutRedirect).Msg("Cross-origin logout redirect rejected; falling back to configured WebServer.URL")
		}
		postLogoutRedirect = s.Cfg.WebServer.URL
	}

	if s.Cfg.Auth.Provider == types.AuthProviderRegular {
		// If get_url=true query param is set, return the URL as JSON instead of redirecting
		if r.URL.Query().Get("get_url") == "true" {
			writeResponse(w, map[string]string{"url": postLogoutRedirect}, http.StatusOK)
			return
		}
		http.Redirect(w, r, postLogoutRedirect, http.StatusFound)
		return
	}

	logoutURL, err := s.oidcClient.GetLogoutURL()
	if err != nil || logoutURL == "" {
		// Some OIDC providers (like Google) don't have an end_session_endpoint
		// In this case, just clear cookies and redirect back - the user is logged out of Helix
		// but remains logged into the OIDC provider
		log.Debug().Err(err).Msg("No OIDC logout URL available, redirecting to post-logout URL")
		if r.URL.Query().Get("get_url") == "true" {
			writeResponse(w, map[string]string{"url": postLogoutRedirect}, http.StatusOK)
			return
		}
		http.Redirect(w, r, postLogoutRedirect, http.StatusFound)
		return
	}

	// Add post_logout_redirect_uri to redirect back to Helix after OIDC logout
	// This is part of OIDC RP-Initiated Logout spec and works with most providers
	// Also add client_id which some providers require
	redirectURI := url.QueryEscape(postLogoutRedirect)
	clientID := url.QueryEscape(s.Cfg.Auth.OIDC.ClientID)
	if strings.Contains(logoutURL, "?") {
		logoutURL = logoutURL + "&post_logout_redirect_uri=" + redirectURI + "&client_id=" + clientID
	} else {
		logoutURL = logoutURL + "?post_logout_redirect_uri=" + redirectURI + "&client_id=" + clientID
	}
	if oidcIDToken != "" {
		logoutURL += "&id_token_hint=" + url.QueryEscape(oidcIDToken)
	}
	log.Debug().Msg("Redirecting to OIDC logout endpoint")

	// If get_url=true query param is set, return the URL as JSON instead of redirecting
	// This is needed because browsers can't follow cross-origin redirects from fetch()
	if r.URL.Query().Get("get_url") == "true" {
		writeResponse(w, map[string]string{"url": logoutURL}, http.StatusOK)
		return
	}

	http.Redirect(w, r, logoutURL, http.StatusFound)

}

// user godoc
// @Summary Authenticated
// @Description Check if the user is authenticated
// @Tags    auth
// @Success 200 {object} types.AuthenticatedResponse
// @Router /api/v1/auth/authenticated [get]
func (s *HelixAPIServer) authenticated(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if r.Method == http.MethodOptions {
		return
	}

	// Bearer / API key / access_token query param. This endpoint lives on
	// the insecureRouter (no extractMiddleware), so we have to validate
	// the token ourselves. Lets embed pages authenticate via
	// ?access_token=... in the URL when no session cookie is present. The
	// legacy access_token cookie is not taken here: the cookie path below
	// moves it onto a session.
	if s.authMiddleware != nil {
		if token, source := getRequestTokenWithSource(r); token != "" && source != "cookie" {
			user, err := s.authMiddleware.getUserFromToken(ctx, token)
			if err == nil && hasUser(user) {
				writeResponse(w, types.AuthenticatedResponse{
					Authenticated: true,
				}, http.StatusOK)
				return
			}
		}
	}

	// BFF pattern: Check for session cookie first
	if s.sessionManager != nil {
		session, err := s.sessionManager.GetSessionFromRequest(ctx, r)
		if err != nil {
			log.Debug().Err(err).Msg("BFF session lookup failed in authenticated endpoint")
			if authpkg.IsSessionDiscarded(err) {
				s.sessionManager.ClearSessionCookie(w)
			}
		}
		if session != nil {
			log.Debug().
				Str("session_id", session.ID).
				Str("user_id", session.UserID).
				Msg("User authenticated via BFF session in authenticated endpoint")
			writeResponse(w, types.AuthenticatedResponse{
				Authenticated: true,
			}, http.StatusOK)
			return
		}
	} else {
		log.Debug().Msg("sessionManager is nil in authenticated endpoint")
	}

	// Fallback: Check for legacy access_token cookie (for backwards compatibility)
	cm := NewCookieManager(s.Cfg)
	accessToken, err := cm.Get(r, accessTokenCookie)
	if err != nil {
		log.Debug().Err(err).Str("cookie", accessTokenCookie.Name).Msg("failed to get cookie")

		writeResponse(w, types.AuthenticatedResponse{
			Authenticated: false,
		}, http.StatusOK)
		return
	}

	var user *types.User
	switch s.Cfg.Auth.Provider {
	case types.AuthProviderRegular:
		user, err = s.authenticator.ValidateUserToken(ctx, accessToken)
		if err == nil {
			s.adoptLegacyJWTCookie(w, r, user)
		}
	default:
		// OIDC-based auth - first check for stale Helix JWTs
		// This can happen when AUTH_PROVIDER was changed from "regular" to "oidc"
		// and the user still has old cookies from regular auth
		if looksLikeHelixJWT(accessToken) {
			log.Warn().Msg("detected Helix JWT while OIDC is configured - clearing cookies")
			cm.DeleteAllCookies(w)
			writeResponse(w, types.AuthenticatedResponse{
				Authenticated: false,
			}, http.StatusOK)
			return
		}
		user, err = s.oidcClient.ValidateUserToken(ctx, accessToken)
		if err == nil {
			refreshToken, _ := cm.Get(r, refreshTokenCookie)
			s.adoptLegacyOIDCCookies(w, r, user, accessToken, refreshToken, time.Time{})
		}
	}
	if err != nil {
		log.Debug().Err(err).Msg("Failed to validate access token, attempting refresh")

		// Try to refresh the token if we have a refresh token
		refreshToken, refreshErr := cm.Get(r, refreshTokenCookie)
		if refreshErr == nil && refreshToken != "" && !looksLikeHelixJWT(refreshToken) {
			// Attempt to refresh the access token
			switch s.Cfg.Auth.Provider {
			case types.AuthProviderRegular:
				// A legacy JWT is accepted until it expires but never
				// renewed (the refresh cookie holds the same JWT): a valid
				// one was moved to a session above, an expired one is a
				// sign-in.
			default:
				// OIDC - use the refresh token to get new access token, and
				// move the browser onto a session rather than renewing the
				// legacy cookies.
				newToken, refreshErr := s.oidcClient.RefreshAccessToken(ctx, refreshToken)
				if refreshErr == nil && newToken.AccessToken != "" {
					refreshed, validateErr := s.oidcClient.ValidateUserToken(ctx, newToken.AccessToken)
					if validateErr != nil {
						log.Debug().Err(validateErr).Msg("Refreshed token did not validate during authenticated check")
						break
					}
					newRefresh := refreshToken
					if newToken.RefreshToken != "" {
						newRefresh = newToken.RefreshToken
					}
					s.adoptLegacyOIDCCookies(w, r, refreshed, newToken.AccessToken, newRefresh, newToken.Expiry)
					log.Debug().Msg("Token refreshed successfully during authenticated check")
					writeResponse(w, types.AuthenticatedResponse{
						Authenticated: true,
					}, http.StatusOK)
					return
				}
				log.Debug().Err(refreshErr).Msg("Token refresh failed during authenticated check")
			}
		}

		writeResponse(w, types.AuthenticatedResponse{
			Authenticated: false,
		}, http.StatusOK)
		return
	}

	// Authenticated and verified

	writeResponse(w, types.AuthenticatedResponse{
		Authenticated: true,
	}, http.StatusOK)
}

// user godoc
// @Summary Refresh the access token
// @Description Refresh the access token
// @Tags    auth
// @Success 204
// @Router /api/v1/auth/refresh [post]
func (s *HelixAPIServer) refresh(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if r.Method == http.MethodOptions {
		return
	}

	cm := NewCookieManager(s.Cfg)
	// Without a refresh credential there is nothing to refresh: answer as
	// for any unauthenticated call rather than with an empty success.
	refreshToken, err := cm.Get(r, refreshTokenCookie)
	if err != nil || refreshToken == "" {
		log.Debug().Err(err).Msg("refresh called without a refresh_token cookie")
		http.Error(w, "Not authenticated", http.StatusUnauthorized)
		return
	}

	var (
		newAccessToken  string
		newRefreshToken string
	)

	switch s.Cfg.Auth.Provider {
	case types.AuthProviderRegular:
		// Legacy JWT cookies are not renewed: a still-valid one moves the
		// browser onto a server-side session instead, an expired one means
		// signing in again.
		user, err := s.authenticator.ValidateUserToken(ctx, refreshToken)
		if err != nil {
			log.Debug().Err(err).Msg("Legacy refresh token is no longer valid")
			http.Error(w, "Session expired: please log in again", http.StatusUnauthorized)
			return
		}
		s.adoptLegacyJWTCookie(w, r, user)
		w.WriteHeader(http.StatusNoContent)
		return
	default:
		// OIDC-based auth (keycloak, oidc, or any future OIDC provider)
		// First check for stale Helix JWTs - this can happen when AUTH_PROVIDER
		// was changed from "regular" to "oidc" and user still has old cookies
		if looksLikeHelixJWT(refreshToken) {
			log.Warn().Msg("detected Helix JWT as refresh token while OIDC is configured - clearing cookies")
			cm.DeleteAllCookies(w)
			http.Error(w, "Token format mismatch: please log in again", http.StatusUnauthorized)
			return
		}
		token, err := s.oidcClient.RefreshAccessToken(ctx, refreshToken)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to refresh access_token")
			http.Error(w, "Session expired: please log in again", http.StatusUnauthorized)
			return
		}

		newAccessToken = token.AccessToken
		newRefreshToken = token.RefreshToken
	}

	cm.Set(w, accessTokenCookie, newAccessToken)
	cm.Set(w, refreshTokenCookie, newRefreshToken)

	w.WriteHeader(http.StatusNoContent)
}

// desktopCallback handles automatic admin login for the Helix Desktop app.
// It validates a shared secret, signs in the desktop account (see
// desktopIdentity; created on first use), establishes a BFF session, and
// redirects to the root URL. The iframe in the Desktop app
// navigates here first so the user is transparently logged in.
//
// GET /api/v1/auth/desktop-callback?token=<DESKTOP_AUTO_LOGIN_SECRET>
func (s *HelixAPIServer) desktopCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// The desktop admin is a regular-provider account with a regular session;
	// under any other provider it would be a sign-in that skips the IdP.
	secret := s.Cfg.Auth.DesktopAutoLoginSecret
	if secret == "" || !s.passwordAuthEnabled() {
		http.Error(w, "Desktop auto-login is not configured", http.StatusNotFound)
		return
	}

	token := r.URL.Query().Get("token")
	if token == "" {
		http.Error(w, "Missing token parameter", http.StatusBadRequest)
		return
	}

	// Constant-time comparison to prevent timing attacks
	if subtle.ConstantTimeCompare([]byte(token), []byte(secret)) != 1 {
		http.Error(w, "Invalid token", http.StatusUnauthorized)
		return
	}

	// The desktop admin's email defaults to a local placeholder; the desktop
	// app passes the licensee's email when a license key carries one.
	desktopEmail := defaultDesktopEmail
	if emailParam := r.URL.Query().Get("email"); emailParam != "" {
		desktopEmail = emailParam
	}
	displayName := r.URL.Query().Get("name")
	if displayName == "" {
		displayName = "Desktop Admin"
	}

	user, err := s.desktopIdentity(ctx, desktopEmail, displayName)
	if errors.Is(err, errNotDesktopIdentity) {
		http.Error(w, "Desktop auto-login can only sign in the desktop account", http.StatusForbidden)
		return
	}
	if err != nil {
		log.Error().Err(err).Msg("Failed to resolve desktop admin user")
		http.Error(w, "Internal error", http.StatusInternalServerError)
		return
	}

	// Create a long-lived BFF session — sets HttpOnly cookies on the response.
	// Desktop sessions use a 10-year expiry so the user is never prompted
	// to re-authenticate inside the embedded WKWebView.
	session, err := s.sessionManager.CreateDesktopSession(ctx, w, r, user.ID)
	if err != nil {
		log.Error().Err(err).Msg("Failed to create desktop session")
		http.Error(w, "Failed to create session", http.StatusInternalServerError)
		return
	}

	log.Info().Str("user_id", user.ID).Str("session_id", session.ID).Msg("Desktop auto-login successful")

	// Redirect to the root — the HttpOnly session cookie is already set.
	http.Redirect(w, r, "/", http.StatusFound)
}

const defaultDesktopEmail = "admin@helix-desktop.local"

var errNotDesktopIdentity = errors.New("account is not the desktop identity")

// desktopIdentity returns the single account Helix Desktop auto-login signs
// in as, creating it on first use. The shared secret authorizes signing in as
// that account only: an email naming any other existing account is refused,
// and no other account is ever promoted to admin.
//
// Accounts created by the desktop flow before the DesktopIdentity marker
// existed are adopted once, while no account carries the marker: an admin
// with the requested email that has no password, uses regular auth and has
// its email as username, which is how the desktop flow created them.
func (s *HelixAPIServer) desktopIdentity(ctx context.Context, email, displayName string) (*types.User, error) {
	user, err := s.Store.GetUser(ctx, &store.GetUserQuery{DesktopIdentity: true})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("look up desktop identity: %w", err)
	}

	if user == nil {
		existing, err := s.Store.GetUser(ctx, &store.GetUserQuery{Email: email})
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("look up desktop email: %w", err)
		}
		if existing != nil {
			if !isLegacyDesktopAccount(existing) {
				log.Warn().Str("user_id", existing.ID).Msg("desktop auto-login refused: email belongs to another account")
				return nil, errNotDesktopIdentity
			}
			existing.DesktopIdentity = true
			if _, err := s.Store.UpdateUser(ctx, existing); err != nil {
				return nil, fmt.Errorf("mark desktop identity: %w", err)
			}
			log.Info().Str("user_id", existing.ID).Msg("Adopted existing desktop admin account as the desktop identity")
			user = existing
		} else {
			created, err := s.authenticator.CreateUser(ctx, &types.User{
				ID:              system.GenerateUserID(),
				Email:           email,
				FullName:        displayName,
				Username:        email,
				Admin:           true,
				DesktopIdentity: true,
				Type:            types.OwnerTypeUser,
				AuthProvider:    types.AuthProviderRegular,
				CreatedAt:       time.Now(),
			})
			if err != nil {
				return nil, fmt.Errorf("create desktop admin user: %w", err)
			}
			log.Info().Str("user_id", created.ID).Str("name", displayName).Msg("Created desktop admin user")
			return created, nil
		}
	}

	// Keep the desktop account's details current: the macOS user may be
	// renamed, or a license key may add the licensee's email. The email is
	// only changed to one no other account uses.
	needsUpdate := false
	if !user.Admin {
		user.Admin = true
		needsUpdate = true
	}
	if user.FullName != displayName {
		user.FullName = displayName
		needsUpdate = true
	}
	if !strings.EqualFold(user.Email, email) {
		if s.desktopEmailAvailable(ctx, email) {
			user.Email = email
			user.Username = email
			needsUpdate = true
		}
	}
	if needsUpdate {
		if _, err := s.Store.UpdateUser(ctx, user); err != nil {
			log.Warn().Err(err).Msg("Failed to update desktop user")
		}
	}
	return user, nil
}

// isLegacyDesktopAccount reports whether u looks like an account the desktop
// flow created before accounts were marked: an admin on regular auth that
// has no password (so cannot otherwise be signed in to).
func isLegacyDesktopAccount(u *types.User) bool {
	return u.Admin && u.Type == types.OwnerTypeUser && u.AuthProvider == types.AuthProviderRegular &&
		len(u.PasswordHash) == 0 && !u.Deactivated && !u.DeletedAt.Valid &&
		// The desktop flow set the username to the email; accounts created
		// elsewhere (admin API, OIDC, bots) do not match all of the above.
		u.Username == u.Email
}

// desktopEmailAvailable reports whether the desktop account may take email:
// no other account uses it and no organization invitation is pending for it
// (an invitation is addressed to whoever owns that mailbox, not to the
// holder of the desktop secret).
func (s *HelixAPIServer) desktopEmailAvailable(ctx context.Context, email string) bool {
	other, err := s.Store.GetUser(ctx, &store.GetUserQuery{Email: email})
	switch {
	case err == nil:
		log.Warn().Str("user_id", other.ID).Msg("desktop email belongs to another account; keeping the desktop account's email")
		return false
	case !errors.Is(err, store.ErrNotFound):
		log.Warn().Err(err).Msg("Failed to check desktop email availability")
		return false
	}
	pending, err := s.Store.ListOrganizationInvitations(ctx, &store.ListOrganizationInvitationsQuery{Email: email})
	if err != nil || len(pending) > 0 {
		log.Warn().Err(err).Int("pending_invitations", len(pending)).Msg("desktop email has pending invitations; keeping the desktop account's email")
		return false
	}
	return true
}
