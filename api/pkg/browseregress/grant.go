// Package browseregress authorizes the managed-browser shed egress route.
//
// A task gets the shed route only when three independent checks pass:
//
//  1. the caller is normally authorized to create a task in the project
//     (done by the HTTP handler before calling Authorize);
//  2. the request carries a dispatch grant signed by HelixOS's Ed25519 key,
//     bound to the target organization and project, with a short lifetime;
//  3. the organization (or organization:project) is enrolled by an admin.
//
// HelixOS dispatches with the run owner's own API key, so the user, project,
// a plain header, a hostname or a free-text source alone never authorize the
// route: only a valid signature from a key Helix is configured to trust does.
package browseregress

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/helixml/helix/api/pkg/types"
)

// GrantHeader carries the HelixOS-signed dispatch grant.
const GrantHeader = "X-Helix-Dispatch-Grant"

// GrantAudience is the only audience a browser-egress grant may carry, so a
// grant minted for any other purpose cannot be replayed here.
const GrantAudience = "helix-browser-egress"

// MaxGrantLifetime bounds exp-iat; HelixOS mints a fresh grant per dispatch.
const MaxGrantLifetime = 5 * time.Minute

// clockSkew tolerates small clock differences between HelixOS and Helix.
const clockSkew = 30 * time.Second

var (
	ErrNotConfigured = errors.New("shed browser egress is not configured on this server")
	ErrMissingGrant  = errors.New("shed browser egress requires a HelixOS dispatch grant")
	ErrInvalidGrant  = errors.New("invalid dispatch grant")
	ErrNotEnrolled   = errors.New("organization or project is not enrolled for shed browser egress")
	ErrUnknownRoute  = errors.New("browser_egress must be empty, \"direct\" or \"shed\"")
)

// GrantClaims is the signed payload of a dispatch grant.
type GrantClaims struct {
	Audience       string `json:"aud"`
	OrganizationID string `json:"org_id"`
	ProjectID      string `json:"project_id"`
	Route          string `json:"route"`
	IssuedAt       int64  `json:"iat"`
	ExpiresAt      int64  `json:"exp"`
}

// Authorizer holds the trusted keys and enrollments.
type Authorizer struct {
	keys        []ed25519.PublicKey
	enrollments map[string]bool // "org" or "org:project"
}

// NewAuthorizer parses the configured public keys and enrollments. An empty
// configuration is valid and authorizes nothing.
func NewAuthorizer(publicKeys, enrollments []string) (*Authorizer, error) {
	a := &Authorizer{enrollments: map[string]bool{}}
	for _, raw := range publicKeys {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		key, err := decodeB64(raw)
		if err != nil || len(key) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("dispatch grant public key is not a base64 Ed25519 key")
		}
		a.keys = append(a.keys, ed25519.PublicKey(key))
	}
	for _, e := range enrollments {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		org, project, hasProject := strings.Cut(e, ":")
		if org == "" || (hasProject && project == "") || strings.Contains(project, ":") {
			return nil, fmt.Errorf("invalid shed browser egress enrollment %q", e)
		}
		a.enrollments[e] = true
	}
	return a, nil
}

// Configured reports whether any task could ever be granted the route.
func (a *Authorizer) Configured() bool {
	return a != nil && len(a.keys) > 0 && len(a.enrollments) > 0
}

// Authorize returns the route to persist for a task. A request for anything
// other than direct must carry a valid grant for an enrolled tenant; failure
// is an error rather than a silent downgrade, so HelixOS sees it.
func (a *Authorizer) Authorize(requested types.BrowserEgressRoute, grant, orgID, projectID string, now time.Time) (types.BrowserEgressRoute, error) {
	switch requested {
	case "", types.BrowserEgressDirect:
		return types.BrowserEgressDirect, nil
	case types.BrowserEgressShed:
	default:
		return types.BrowserEgressDirect, ErrUnknownRoute
	}
	if !a.Configured() {
		return types.BrowserEgressDirect, ErrNotConfigured
	}
	if strings.TrimSpace(grant) == "" {
		return types.BrowserEgressDirect, ErrMissingGrant
	}
	claims, err := a.verify(grant, now)
	if err != nil {
		return types.BrowserEgressDirect, err
	}
	if orgID == "" || claims.OrganizationID != orgID || claims.ProjectID != projectID || claims.Route != string(types.BrowserEgressShed) {
		return types.BrowserEgressDirect, fmt.Errorf("%w: grant is not for this organization, project and route", ErrInvalidGrant)
	}
	if !a.enrollments[orgID] && !a.enrollments[orgID+":"+projectID] {
		return types.BrowserEgressDirect, ErrNotEnrolled
	}
	return types.BrowserEgressShed, nil
}

// verify checks the signature, audience and lifetime of a grant of the form
// base64url(claims JSON) "." base64url(Ed25519 signature over the first part).
func (a *Authorizer) verify(grant string, now time.Time) (*GrantClaims, error) {
	payloadB64, sigB64, ok := strings.Cut(strings.TrimSpace(grant), ".")
	if !ok || payloadB64 == "" || sigB64 == "" {
		return nil, fmt.Errorf("%w: malformed", ErrInvalidGrant)
	}
	sig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil {
		return nil, fmt.Errorf("%w: malformed signature", ErrInvalidGrant)
	}
	verified := false
	for _, key := range a.keys {
		if ed25519.Verify(key, []byte(payloadB64), sig) {
			verified = true
			break
		}
	}
	if !verified {
		return nil, fmt.Errorf("%w: signature not trusted", ErrInvalidGrant)
	}
	payload, err := base64.RawURLEncoding.DecodeString(payloadB64)
	if err != nil {
		return nil, fmt.Errorf("%w: malformed payload", ErrInvalidGrant)
	}
	var claims GrantClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, fmt.Errorf("%w: malformed claims", ErrInvalidGrant)
	}
	if claims.Audience != GrantAudience {
		return nil, fmt.Errorf("%w: wrong audience", ErrInvalidGrant)
	}
	iat := time.Unix(claims.IssuedAt, 0)
	exp := time.Unix(claims.ExpiresAt, 0)
	if claims.IssuedAt <= 0 || claims.ExpiresAt <= claims.IssuedAt || exp.Sub(iat) > MaxGrantLifetime {
		return nil, fmt.Errorf("%w: lifetime must be at most %s", ErrInvalidGrant, MaxGrantLifetime)
	}
	if now.Add(clockSkew).Before(iat) || !now.Before(exp.Add(clockSkew)) {
		return nil, fmt.Errorf("%w: expired or not yet valid", ErrInvalidGrant)
	}
	return &claims, nil
}

// SignGrant mints a grant. HelixOS owns the production signer; this exists for
// tests and for operators validating a deployment.
func SignGrant(key ed25519.PrivateKey, claims GrantClaims) (string, error) {
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(payload)
	sig := ed25519.Sign(key, []byte(payloadB64))
	return payloadB64 + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func decodeB64(s string) ([]byte, error) {
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("not base64")
}
