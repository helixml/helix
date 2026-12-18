// Package browseregress authorizes managed-browser egress routes.
//
// A route is an operator-defined name ("uk-proxy", "us-proxy", ...) for an egress proxy
// that runners reach through a relay. Nothing in Helix is specific to a
// route: adding one is configuration (enrollments here, the relay address on
// each runner, the proxy itself). A task gets a non-direct route only when
// three independent checks pass:
//
//  1. the caller is normally authorized to create a task in the project
//     (done by the HTTP handler before calling Authorize);
//  2. the request carries a dispatch grant signed by HelixOS's Ed25519 key,
//     bound to the target organization and project, with a short lifetime;
//  3. the organization (or organization:project) is enrolled for that route
//     by an operator, or the operator enrolled "*" for the route: any
//     organization HelixOS grants it to. HelixOS decides per tenant (its
//     tenants can choose a country at setup), and its self-serve workspaces
//     get Helix organizations created on demand, which a static list cannot
//     name. The grant in check 2 is still required.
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
	"regexp"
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
	ErrNotConfigured = errors.New("browser egress routes are not configured on this server")
	ErrMissingGrant  = errors.New("a browser egress route requires a HelixOS dispatch grant")
	ErrInvalidGrant  = errors.New("invalid dispatch grant")
	ErrNotEnrolled   = errors.New("organization or project is not enrolled for this browser egress route")
	ErrUnknownRoute  = errors.New("browser_egress must be empty, \"direct\" or a route name of lowercase letters, digits and dashes")
)

// routeNamePattern bounds route names: they become a Docker label value, a
// container env value, a metrics label and a 16-character DB column.
var routeNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,15}$`)

// ValidRouteName reports whether name can name a non-direct route.
func ValidRouteName(name string) bool {
	return name != types.BrowserEgressDirect && routeNamePattern.MatchString(name)
}

// AnyOrganization as the tenant of an enrollment ("*=route") accepts any
// organization presenting a valid grant for that route.
const AnyOrganization = "*"

// ParseEnrollments parses "org=route", "org:project=route" and "*=route"
// entries into tenant ("org", "org:project" or "*") -> set of routes.
// HelixOS uses the same org and org:project format.
func ParseEnrollments(entries []string) (map[string]map[string]bool, error) {
	out := map[string]map[string]bool{}
	for _, e := range entries {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		tenant, route, ok := strings.Cut(e, "=")
		tenant, route = strings.TrimSpace(tenant), strings.TrimSpace(route)
		org, project, hasProject := strings.Cut(tenant, ":")
		if !ok || org == "" || (hasProject && project == "") || strings.Contains(project, ":") || !ValidRouteName(route) ||
			(strings.Contains(tenant, AnyOrganization) && tenant != AnyOrganization) {
			return nil, fmt.Errorf("invalid browser egress enrollment %q: want org=route, org:project=route or *=route", e)
		}
		if out[tenant] == nil {
			out[tenant] = map[string]bool{}
		}
		out[tenant][route] = true
	}
	return out, nil
}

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
	enrollments map[string]map[string]bool // "org" or "org:project" -> routes
}

// NewAuthorizer parses the configured public keys and enrollments. An empty
// configuration is valid and authorizes nothing.
func NewAuthorizer(publicKeys, enrollments []string) (*Authorizer, error) {
	a := &Authorizer{}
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
	parsed, err := ParseEnrollments(enrollments)
	if err != nil {
		return nil, err
	}
	a.enrollments = parsed
	return a, nil
}

// Configured reports whether any task could ever be granted the route.
func (a *Authorizer) Configured() bool {
	return a != nil && len(a.keys) > 0 && len(a.enrollments) > 0
}

// Authorize returns the route to persist for a task. A request for anything
// other than direct must carry a valid grant for an enrolled tenant; failure
// is an error rather than a silent downgrade, so HelixOS sees it.
func (a *Authorizer) Authorize(requested, grant, orgID, projectID string, now time.Time) (string, error) {
	if requested == "" || requested == types.BrowserEgressDirect {
		return types.BrowserEgressDirect, nil
	}
	if !ValidRouteName(requested) {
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
	if orgID == "" || claims.OrganizationID != orgID || claims.ProjectID != projectID || claims.Route != requested {
		return types.BrowserEgressDirect, fmt.Errorf("%w: grant is not for this organization, project and route", ErrInvalidGrant)
	}
	if !a.enrollments[AnyOrganization][requested] && !a.enrollments[orgID][requested] && !a.enrollments[orgID+":"+projectID][requested] {
		return types.BrowserEgressDirect, ErrNotEnrolled
	}
	return requested, nil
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
