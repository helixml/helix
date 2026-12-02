package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
	"golang.org/x/oauth2"
)

var (
	ErrInvalidConfig    = errors.New("invalid config")
	ErrProviderNotReady = errors.New("OIDC provider not ready")
)

// OIDCEventHandler receives lifecycle events from the OIDC client
type OIDCEventHandler interface {
	OnNewUser(user *types.User)
}

type OIDCClient struct {
	cfg          OIDCConfig
	provider     *oidc.Provider
	oauth2Config *oauth2.Config
	adminConfig  *AdminConfig
	store        store.Store
	eventHandler OIDCEventHandler
}

var _ OIDC = &OIDCClient{}

type OIDCConfig struct {
	ProviderURL  string
	ClientID     string
	ClientSecret string
	RedirectURL  string
	AdminUserIDs []string // List of admin user IDs, or contains "all" for dev mode
	Audience     string
	Scopes       []string
	Store        store.Store
	// ExpectedIssuer allows the OIDC provider to return a different issuer than the ProviderURL.
	// This is useful when the API connects to Keycloak via an internal URL (e.g., keycloak:8080)
	// but Keycloak is configured with an external URL (e.g., localhost:8180) for browser access.
	// If set, the OIDC client will accept tokens with this issuer even though discovery
	// was done via ProviderURL.
	ExpectedIssuer string
	// TokenURL overrides the token endpoint from OIDC discovery.
	// Useful when the API needs an internal URL for token exchange while discovery
	// returns browser-accessible URLs.
	TokenURL string
	// OfflineAccess requests offline access for refresh tokens (access_type=offline).
	// Required for Google OIDC to return refresh tokens.
	OfflineAccess bool
	// Waitlist makes all new users waitlisted until they are approved by an admin
	Waitlist bool
	// EventHandler receives lifecycle events (e.g., new user created). Optional.
	EventHandler OIDCEventHandler
	// AllowedEmailDomains restricts login/registration to these email domains
	// (lowercased, e.g. "helix.ml"). Empty means no restriction.
	AllowedEmailDomains []string
	// WaitlistOutsideAllowedDomains changes how AllowedEmailDomains is enforced.
	// When false (default), verified emails outside the allowed domains are
	// rejected outright. When true (and AllowedEmailDomains is non-empty), they
	// may sign in but new accounts are created waitlisted until an admin approves
	// them; allowed-domain users are never waitlisted (AUTH_WAITLIST_ENABLED is
	// ignored for OIDC sign-ups in this mode). Unverified emails are always rejected.
	WaitlistOutsideAllowedDomains bool
}

func NewOIDCClient(ctx context.Context, cfg OIDCConfig) (*OIDCClient, error) {
	// Validate the other fields
	if cfg.ClientID == "" {
		return nil, fmt.Errorf("%w: client ID is required", ErrInvalidConfig)
	}
	if cfg.ClientSecret == "" {
		return nil, fmt.Errorf("%w: client secret is required", ErrInvalidConfig)
	}
	if cfg.RedirectURL == "" {
		return nil, fmt.Errorf("%w: redirect URL is required", ErrInvalidConfig)
	}
	if cfg.ProviderURL == "" {
		return nil, fmt.Errorf("%w: provider URL is required", ErrInvalidConfig)
	}

	client := &OIDCClient{
		cfg: cfg,
		adminConfig: &AdminConfig{
			AdminUserIDs: cfg.AdminUserIDs,
		},
		store:        cfg.Store,
		eventHandler: cfg.EventHandler,
	}

	// Start a go routine to periodically check if the provider is available
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(1 * time.Second):
				_, err := client.getProvider()
				if err != nil {
					log.Warn().Err(err).Msg("Failed to communicate with OIDC provider, retrying in 1s...")
					continue
				}
				_, err = client.getOauth2Config()
				if err != nil {
					log.Warn().Err(err).Msg("Failed to prepare oauth2 config, retrying in 1s...")
					continue
				}
				log.Info().Msg("Successfully connected to OIDC provider")
				return
			}
		}
	}()

	return client, nil
}

func (c *OIDCClient) getProvider() (*oidc.Provider, error) {
	if c.provider == nil {
		log.Trace().Str("provider_url", c.cfg.ProviderURL).Msg("Getting provider")

		// If ExpectedIssuer is set, use InsecureIssuerURLContext to allow the provider
		// to return a different issuer than the discovery URL. This is needed when
		// the API connects to Keycloak via an internal URL but Keycloak is configured
		// with an external URL for browser access.
		ctx := context.Background()
		if c.cfg.ExpectedIssuer != "" {
			log.Info().
				Str("discovery_url", c.cfg.ProviderURL).
				Str("expected_issuer", c.cfg.ExpectedIssuer).
				Msg("Using InsecureIssuerURLContext to allow different issuer")
			ctx = oidc.InsecureIssuerURLContext(ctx, c.cfg.ExpectedIssuer)
		}

		provider, err := oidc.NewProvider(ctx, c.cfg.ProviderURL)
		if err != nil {
			// Wrap error to indicate provider not ready (used to return 503 instead of 401)
			return nil, fmt.Errorf("%w: %v", ErrProviderNotReady, err)
		}
		c.provider = provider
	}
	return c.provider, nil
}

func (c *OIDCClient) getOauth2Config() (*oauth2.Config, error) {
	if c.oauth2Config == nil {
		provider, err := c.getProvider()
		if err != nil {
			log.Error().Err(err).Msg("Failed to get provider")
			return nil, err
		}
		endpoint := provider.Endpoint()

		// Override token URL for internal API access
		// If TokenURL is set explicitly, use it (useful when discovery returns browser URLs
		// but API needs internal URLs, e.g., Keycloak behind a proxy)
		// IMPORTANT: Do NOT auto-derive Keycloak-style URLs - this breaks Google and other
		// standard OIDC providers. Only override if explicitly configured.
		if c.cfg.TokenURL != "" && c.cfg.TokenURL != endpoint.TokenURL {
			log.Info().
				Str("original_token_url", endpoint.TokenURL).
				Str("override_token_url", c.cfg.TokenURL).
				Msg("Overriding token endpoint URL with explicit OIDC_TOKEN_URL")
			endpoint.TokenURL = c.cfg.TokenURL
		}

		log.Trace().Str("client_id", c.cfg.ClientID).Str("redirect_url", c.cfg.RedirectURL).Interface("endpoints", endpoint).Msg("Getting oauth2 config")
		c.oauth2Config = &oauth2.Config{
			ClientID:     c.cfg.ClientID,
			ClientSecret: c.cfg.ClientSecret,
			RedirectURL:  c.cfg.RedirectURL,
			Scopes:       c.cfg.Scopes,
			Endpoint:     endpoint,
		}
	}
	return c.oauth2Config, nil
}

// GetAuthURL returns the authorization URL for the OIDC login flow
func (c *OIDCClient) GetAuthURL(state, nonce string) string {
	oauth2Config, err := c.getOauth2Config()
	if err != nil {
		log.Error().Err(err).Msg("Failed to get oauth2 config")
		return ""
	}
	opts := []oauth2.AuthCodeOption{
		oidc.Nonce(nonce),
	}

	// Add access_type=offline for Google OIDC to get refresh tokens
	// Without this, Google only returns access tokens that expire in 1 hour
	// and users get logged out when the token expires
	if c.cfg.OfflineAccess {
		opts = append(opts, oauth2.AccessTypeOffline)
		// IMPORTANT: For Google OIDC, we must use prompt=consent to get refresh tokens
		// for returning users. prompt=select_account only shows the account picker but
		// Google won't issue refresh tokens unless consent is explicitly requested.
		// Using "consent select_account" shows both consent AND account picker.
		opts = append(opts, oauth2.SetAuthURLParam("prompt", "consent select_account"))
		log.Debug().Msg("Requesting offline access with consent prompt for refresh token")
	} else {
		// When not requesting offline access, just show the account picker
		opts = append(opts, oauth2.SetAuthURLParam("prompt", "select_account"))
	}

	return oauth2Config.AuthCodeURL(state, opts...)
}

// Exchange converts an authorization code into tokens
func (c *OIDCClient) Exchange(ctx context.Context, code string) (*oauth2.Token, error) {
	// Log truncated code for debugging (avoid logging full code for security)
	codePreview := code
	if len(code) > 20 {
		codePreview = code[:20] + "..."
	}
	log.Info().Str("code", codePreview).Msg("Exchanging code for token")
	oauth2Config, err := c.getOauth2Config()
	if err != nil {
		return nil, err
	}
	log.Info().
		Str("redirect_url", oauth2Config.RedirectURL).
		Str("client_id", oauth2Config.ClientID).
		Str("token_endpoint", oauth2Config.Endpoint.TokenURL).
		Msg("Token exchange config")
	token, err := oauth2Config.Exchange(ctx, code)
	if err != nil {
		log.Error().Err(err).Str("redirect_url", oauth2Config.RedirectURL).Msg("Token exchange failed")
		return nil, err
	}
	log.Info().Msg("Token exchange successful")
	return token, nil
}

// VerifyIDToken verifies the ID token and returns the claims
func (c *OIDCClient) VerifyIDToken(ctx context.Context, token *oauth2.Token) (*oidc.IDToken, error) {
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok {
		return nil, errors.New("no id_token field in oauth2 token")
	}
	provider, err := c.getProvider()
	if err != nil {
		return nil, err
	}
	verifier := provider.Verifier(&oidc.Config{
		ClientID: c.cfg.ClientID,
	})
	return verifier.Verify(ctx, rawIDToken)
}

func (c *OIDCClient) VerifyAccessToken(ctx context.Context, accessToken string) error {
	provider, err := c.getProvider()
	if err != nil {
		return err
	}
	verifier := provider.Verifier(&oidc.Config{
		ClientID: c.cfg.Audience,
	})
	_, err = verifier.Verify(ctx, accessToken)
	if err != nil {
		return err
	}
	return nil
}

func (c *OIDCClient) RefreshAccessToken(ctx context.Context, refreshToken string) (*oauth2.Token, error) {
	oauth2Config, err := c.getOauth2Config()
	if err != nil {
		return nil, err
	}

	return oauth2Config.TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken}).Token()
}

// GetUserInfo retrieves user information using the access token
func (c *OIDCClient) GetUserInfo(ctx context.Context, accessToken string) (*UserInfo, error) {
	provider, err := c.getProvider()
	if err != nil {
		return nil, err
	}
	userInfo, err := provider.UserInfo(ctx, oauth2.StaticTokenSource(&oauth2.Token{
		AccessToken: accessToken,
	}))
	if err != nil {
		return nil, err
	}

	var claims UserInfo
	if err := userInfo.Claims(&claims); err != nil {
		return nil, err
	}

	return &claims, nil
}

// GetLogoutURL returns the URL to log out from the OIDC provider
func (c *OIDCClient) GetLogoutURL() (string, error) {
	provider, err := c.getProvider()
	if err != nil {
		return "", err
	}
	// Get the provider's OpenID configuration
	oidcConfig := &struct {
		EndSessionEndpoint string `json:"end_session_endpoint"`
	}{}
	err = provider.Claims(oidcConfig)
	if err != nil {
		log.Error().Err(err).Msg("Failed to get provider end session endpoint")
		return "", fmt.Errorf("failed to get provider end session endpoint: %w", err)
	}

	return oidcConfig.EndSessionEndpoint, nil
}

func (c *OIDCClient) ValidateUserToken(ctx context.Context, accessToken string) (*types.User, error) {
	// Note: We intentionally don't verify the access token as a JWT here.
	// The go-oidc Verifier is designed for ID tokens, not access tokens.
	// Keycloak access tokens have different claims (aud="account" vs client_id).
	// Instead, we validate the token by calling the userinfo endpoint - if the
	// token is invalid or expired, that call will fail.
	userInfo, err := c.GetUserInfo(ctx, accessToken)
	if err != nil {
		return nil, fmt.Errorf("invalid access token (could not get user info): %w", err)
	}

	// Enforce the allowed email-domain restriction (if configured) BEFORE creating
	// any user or granting access. Without this gate, any verified OIDC account is
	// accepted even on deployments that intend to restrict sign-in to a specific
	// domain. Empty AllowedEmailDomains means no restriction (default).
	domainAccess := classifyEmailDomain(userInfo.Email, userInfo.EmailVerified, c.cfg.AllowedEmailDomains, c.cfg.WaitlistOutsideAllowedDomains)
	if domainAccess == domainAccessRejected {
		log.Warn().Str("email", userInfo.Email).Msg("OIDC login rejected: email domain not allowed")
		return nil, fmt.Errorf("access restricted: email domain not permitted")
	}
	outsideAllowedDomains := domainAccess == domainAccessWaitlist

	// Try to get the user from the database by their OIDC subject ID
	user, err := c.store.GetUser(ctx, &store.GetUserQuery{
		ID: userInfo.Subject,
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("invalid access token (database error): %w", err)
	}

	// Extract full name from userinfo
	fullName := userInfo.Name
	if fullName == "" && userInfo.GivenName != "" && userInfo.FamilyName != "" {
		fullName = userInfo.GivenName + " " + userInfo.FamilyName
	}
	if fullName == "" {
		fullName = userInfo.Email
	}

	// A first sign-in with this subject may belong to an account that already
	// exists under the same address (created with a password before the
	// deployment moved to SSO, or by an admin). It is linked, never
	// duplicated, and only on the IdP's word that the address is verified: an
	// IdP that lets users type any email must not sign them in as its owner.
	if user == nil {
		linked, err := c.store.GetUser(ctx, &store.GetUserQuery{OIDCSubject: userInfo.Subject})
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("invalid access token (database error): %w", err)
		}
		user = linked
	}
	if user == nil && userInfo.Email != "" {
		existing, err := c.store.GetUser(ctx, &store.GetUserQuery{Email: userInfo.Email})
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("invalid access token (database error): %w", err)
		}
		if existing != nil {
			if !userInfo.EmailVerified {
				log.Warn().Str("subject", userInfo.Subject).Str("existing_user_id", existing.ID).
					Msg("OIDC login refused: unverified email belongs to an existing account")
				return nil, ErrOIDCEmailCollision
			}
			log.Info().Str("subject", userInfo.Subject).Str("user_id", existing.ID).
				Msg("Linking OIDC sign-in to the existing account with its verified email")
			if err := c.store.UpdateUserEmailVerification(ctx, existing.ID, true, userInfo.Subject); err != nil {
				return nil, fmt.Errorf("failed to update user: %w", err)
			}
			existing.EmailVerified = true
			existing.OIDCSubject = userInfo.Subject
			user = existing
		}
	}

	// A fresh assertion from the IdP verifies an account created before the
	// flag existed.
	if user != nil && !user.EmailVerified && userInfo.EmailVerified {
		if err := c.store.UpdateUserEmailVerification(ctx, user.ID, true, ""); err != nil {
			return nil, fmt.Errorf("failed to update user: %w", err)
		}
		user.EmailVerified = true
	}

	// If user doesn't exist, create them (first login after OIDC registration)
	isNewUser := user == nil
	if isNewUser {
		log.Info().
			Str("subject", userInfo.Subject).
			Str("email", userInfo.Email).
			Msg("Creating new user from OIDC token")

		user, err = c.store.CreateUser(ctx, &types.User{
			ID:            userInfo.Subject,
			Username:      userInfo.Subject,
			OIDCSubject:   userInfo.Subject,
			Type:          types.OwnerTypeUser,
			Email:         userInfo.Email,
			EmailVerified: userInfo.EmailVerified,
			FullName:      fullName,
			CreatedAt:     time.Now(),
			Waitlisted:    c.newUserWaitlisted(userInfo.Subject, outsideAllowedDomains),
		})
		if err != nil {
			return nil, fmt.Errorf("failed to create user: %w", err)
		}

		// Auto-accept pending org invitations for this email. Best-effort.
		// If any were accepted, skip the onboarding wizard AND bypass the
		// waitlist — an invitation is an implicit vouch from an org owner.
		// Only for a verified email: the invitation was addressed to the
		// owner of that mailbox, and an IdP that lets users set an arbitrary
		// unverified email must not let them claim someone else's invitation.
		if !userInfo.EmailVerified {
			log.Info().Str("user_id", user.ID).Msg("OIDC email not verified - not auto-accepting pending invitations")
		} else if consumed, invErr := c.store.ConsumePendingInvitations(ctx, user); invErr != nil {
			log.Warn().Err(invErr).Str("user_id", user.ID).Msg("failed to consume pending invitations for OIDC user")
		} else if len(consumed) > 0 {
			user.OnboardingCompleted = true
			user.OnboardingCompletedAt = time.Now()
			user.Waitlisted = false
			if err := c.store.MarkUserOnboarded(ctx, user.ID); err != nil {
				log.Warn().Err(err).Str("user_id", user.ID).Msg("failed to mark OIDC-invited user as onboarded")
			}
		}

		if user.Waitlisted && c.eventHandler != nil {
			c.eventHandler.OnNewUser(user)
		}
	}

	// Auto-join organization by email domain (OIDC only, with verified email).
	// Never for users outside the allowed domains: their domain was not vouched
	// for, so they only get org access via an explicit invitation.
	if userInfo.EmailVerified && userInfo.Email != "" && !outsideAllowedDomains {
		c.tryAutoJoinOrganization(ctx, user.ID, userInfo.Email)
	}

	// Determine admin status:
	// - If user ID is in ADMIN_USER_IDS list (or "all" is set): admin
	// - Otherwise use the database admin field
	// ADMIN_USER_IDS may name the account by its ID or, for an account linked
	// by email, by the IdP subject it signs in with.
	isAdmin := c.adminConfig.IsUserInAdminList(user.ID) || c.adminConfig.IsUserInAdminList(userInfo.Subject) || user.Admin

	// user.ID is the subject, except for an account linked by email above.
	username := user.Username
	if username == "" {
		username = userInfo.Subject
	}
	return &types.User{
		ID:            user.ID,
		Username:      username,
		Email:         userInfo.Email,
		EmailVerified: user.EmailVerified || userInfo.EmailVerified,
		FullName:      fullName,
		Token:         accessToken,
		TokenType:     types.TokenTypeOIDC,
		Type:          types.OwnerTypeUser,
		Admin:         isAdmin,
		SB:            user.SB,
		Deactivated:   user.Deactivated,
		Waitlisted:    user.Waitlisted,
		AlphaFeatures: user.AlphaFeatures,
	}, nil
}

// ErrOIDCEmailCollision is returned when a first SSO sign-in presents an
// unverified email that an existing account already uses.
var ErrOIDCEmailCollision = errors.New("an account with this email address already exists and the identity provider has not verified the address; verify the email with the identity provider or sign in to the existing account")

// tryAutoJoinOrganization attempts to add the user to an organization based on their email domain
func (c *OIDCClient) tryAutoJoinOrganization(ctx context.Context, userID, email string) {
	// Extract domain from email
	parts := strings.Split(email, "@")
	if len(parts) != 2 {
		return
	}
	domain := strings.ToLower(parts[1])

	// Look up organization by domain
	org, err := c.store.GetOrganizationByDomain(ctx, domain)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			log.Warn().Err(err).Str("domain", domain).Msg("error looking up organization by domain")
		}
		return // No org with this domain or error
	}

	// Check if user is already a member
	_, err = c.store.GetOrganizationMembership(ctx, &store.GetOrganizationMembershipQuery{
		OrganizationID: org.ID,
		UserID:         userID,
	})
	if err == nil {
		return // Already a member
	}
	if !errors.Is(err, store.ErrNotFound) {
		log.Warn().Err(err).Str("org_id", org.ID).Str("user_id", userID).Msg("error checking organization membership")
		return
	}

	// Create membership with member role
	_, err = c.store.CreateOrganizationMembership(ctx, &types.OrganizationMembership{
		OrganizationID: org.ID,
		UserID:         userID,
		Role:           types.OrganizationRoleMember,
	})
	if err != nil {
		log.Error().Err(err).Str("org_id", org.ID).Str("user_id", userID).Str("domain", domain).Msg("failed to auto-join user to organization")
		return
	}

	log.Info().
		Str("org_id", org.ID).
		Str("org_name", org.Name).
		Str("user_id", userID).
		Str("email", email).
		Str("domain", domain).
		Msg("user auto-joined organization via email domain")
}

// ParseEmailDomains parses a comma-separated list of email domains into a
// normalised (trimmed, lowercased, non-empty) slice. Empty input yields nil,
// meaning "no restriction".
func ParseEmailDomains(s string) []string {
	var domains []string
	for _, d := range strings.Split(s, ",") {
		if trimmed := strings.ToLower(strings.TrimSpace(d)); trimmed != "" {
			domains = append(domains, trimmed)
		}
	}
	return domains
}

type domainAccess int

const (
	// domainAccessAllowed: no restriction configured, or verified email in an allowed domain.
	domainAccessAllowed domainAccess = iota
	// domainAccessWaitlist: verified email outside the allowed domains, and
	// WaitlistOutsideAllowedDomains is on — sign-in allowed, new users waitlisted.
	domainAccessWaitlist
	// domainAccessRejected: sign-in refused.
	domainAccessRejected
)

// classifyEmailDomain decides how an OIDC login is treated based on its email
// domain. With waitlistOutside false this is exactly emailDomainAllowed.
func classifyEmailDomain(email string, verified bool, allowed []string, waitlistOutside bool) domainAccess {
	if emailDomainAllowed(email, verified, allowed) {
		return domainAccessAllowed
	}
	// Only reachable with a non-empty allowed list. Unverified emails are never
	// waitlisted — the domain claim can't be trusted.
	if waitlistOutside && verified {
		return domainAccessWaitlist
	}
	return domainAccessRejected
}

// newUserWaitlisted decides the initial Waitlisted flag for a user created on
// first OIDC login. A user named in ADMIN_USER_IDS is never waitlisted (as for
// password signups in HelixAuthenticator.CreateUser): the waitlist blocks the
// whole API, so it would lock the configured admin out. In
// waitlist-outside-domains mode the domain list is the waitlist policy:
// outside → waitlisted, allowed → not. Otherwise the global
// AUTH_WAITLIST_ENABLED setting applies.
func (c *OIDCClient) newUserWaitlisted(userID string, outsideAllowedDomains bool) bool {
	if c.adminConfig != nil && c.adminConfig.IsUserInAdminList(userID) {
		return false
	}
	if c.cfg.WaitlistOutsideAllowedDomains && len(c.cfg.AllowedEmailDomains) > 0 {
		return outsideAllowedDomains
	}
	return c.cfg.Waitlist
}

// emailDomainAllowed reports whether an OIDC login should be permitted based on
// the user's email domain. If allowed is empty there is no restriction. Otherwise
// the email must be verified and its domain (the part after the last "@") must
// match one of the allowed domains exactly (case-insensitive). Exact matching —
// not suffix matching — prevents spoofing like "helix.ml.evil.com".
func emailDomainAllowed(email string, verified bool, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	if !verified {
		return false
	}
	at := strings.LastIndex(email, "@")
	if at < 0 || at == len(email)-1 {
		return false
	}
	domain := strings.ToLower(email[at+1:])
	for _, d := range allowed {
		if domain == d {
			return true
		}
	}
	return false
}

type TokenResponse struct {
	AccessToken  string    `json:"access_token"`
	TokenType    string    `json:"token_type"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Expiry       time.Time `json:"expiry"`
}

type UserInfo struct {
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Name          string `json:"name"`
	Subject       string `json:"sub"`
	Admin         bool   `json:"admin"`
	GivenName     string `json:"given_name"`
	FamilyName    string `json:"family_name"`
}
