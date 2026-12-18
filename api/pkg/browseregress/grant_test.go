package browseregress

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
)

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	return pub, priv
}

func grantFor(t *testing.T, priv ed25519.PrivateKey, org, project string, now time.Time) string {
	t.Helper()
	return routeGrantFor(t, priv, org, project, "uk-proxy", now)
}

func routeGrantFor(t *testing.T, priv ed25519.PrivateKey, org, project, route string, now time.Time) string {
	t.Helper()
	g, err := SignGrant(priv, GrantClaims{
		Audience: GrantAudience, OrganizationID: org, ProjectID: project, Route: route,
		IssuedAt: now.Unix(), ExpiresAt: now.Add(2 * time.Minute).Unix(),
	})
	require.NoError(t, err)
	return g
}

func TestAuthorize(t *testing.T) {
	pub, priv := newKey(t)
	_, otherPriv := newKey(t)
	now := time.Unix(1_800_000_000, 0)
	a, err := NewAuthorizer([]string{base64.StdEncoding.EncodeToString(pub)}, []string{"org_a=uk-proxy", "org_b:prj_b1=uk-proxy", "org_us=us-proxy", "org_both=uk-proxy", "org_both=us-proxy"})
	require.NoError(t, err)

	cases := []struct {
		name      string
		requested string
		grant     string
		org, prj  string
		want      string
		wantErr   error
	}{
		{"default is direct without grant", "", "", "org_a", "prj_1", types.BrowserEgressDirect, nil},
		{"explicit direct", "direct", "", "org_x", "prj_1", types.BrowserEgressDirect, nil},
		{"malformed route name", "UK-Proxy!", "", "org_a", "prj_1", types.BrowserEgressDirect, ErrUnknownRoute},
		{"route nobody is enrolled for", "vpn", routeGrantFor(t, priv, "org_a", "prj_1", "vpn", now), "org_a", "prj_1", types.BrowserEgressDirect, ErrNotEnrolled},
		{"us-proxy route for us-proxy tenant", "us-proxy", routeGrantFor(t, priv, "org_us", "prj_1", "us-proxy", now), "org_us", "prj_1", "us-proxy", nil},
		{"uk-proxy tenant cannot take us-proxy", "us-proxy", routeGrantFor(t, priv, "org_a", "prj_1", "us-proxy", now), "org_a", "prj_1", types.BrowserEgressDirect, ErrNotEnrolled},
		{"us-proxy tenant cannot take uk-proxy", "uk-proxy", routeGrantFor(t, priv, "org_us", "prj_1", "uk-proxy", now), "org_us", "prj_1", types.BrowserEgressDirect, ErrNotEnrolled},
		{"tenant enrolled for both picks us-proxy", "us-proxy", routeGrantFor(t, priv, "org_both", "prj_1", "us-proxy", now), "org_both", "prj_1", "us-proxy", nil},
		{"tenant enrolled for both picks uk-proxy", "uk-proxy", routeGrantFor(t, priv, "org_both", "prj_1", "uk-proxy", now), "org_both", "prj_1", "uk-proxy", nil},
		{"uk-proxy grant replayed for us-proxy", "us-proxy", routeGrantFor(t, priv, "org_both", "prj_1", "uk-proxy", now), "org_both", "prj_1", types.BrowserEgressDirect, ErrInvalidGrant},
		{"uk-proxy without grant", "uk-proxy", "", "org_a", "prj_1", types.BrowserEgressDirect, ErrMissingGrant},
		{"uk-proxy with valid grant, enrolled org", "uk-proxy", grantFor(t, priv, "org_a", "prj_1", now), "org_a", "prj_1", "uk-proxy", nil},
		{"uk-proxy enrolled project", "uk-proxy", grantFor(t, priv, "org_b", "prj_b1", now), "org_b", "prj_b1", "uk-proxy", nil},
		{"uk-proxy project not enrolled", "uk-proxy", grantFor(t, priv, "org_b", "prj_b2", now), "org_b", "prj_b2", types.BrowserEgressDirect, ErrNotEnrolled},
		{"another tenant reuses grant", "uk-proxy", grantFor(t, priv, "org_a", "prj_1", now), "org_c", "prj_1", types.BrowserEgressDirect, ErrInvalidGrant},
		{"grant for another project", "uk-proxy", grantFor(t, priv, "org_a", "prj_1", now), "org_a", "prj_2", types.BrowserEgressDirect, ErrInvalidGrant},
		{"untrusted signer", "uk-proxy", grantFor(t, otherPriv, "org_a", "prj_1", now), "org_a", "prj_1", types.BrowserEgressDirect, ErrInvalidGrant},
		{"expired", "uk-proxy", grantFor(t, priv, "org_a", "prj_1", now.Add(-10*time.Minute)), "org_a", "prj_1", types.BrowserEgressDirect, ErrInvalidGrant},
		{"garbage header", "uk-proxy", "proxy-please", "org_a", "prj_1", types.BrowserEgressDirect, ErrInvalidGrant},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := a.Authorize(tc.requested, tc.grant, tc.org, tc.prj, now)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.want, got)
		})
	}
}

func TestAuthorizeRejectsTamperedAndLongLivedGrants(t *testing.T) {
	pub, priv := newKey(t)
	now := time.Unix(1_800_000_000, 0)
	a, err := NewAuthorizer([]string{base64.RawURLEncoding.EncodeToString(pub)}, []string{"org_a=uk-proxy"})
	require.NoError(t, err)

	good := grantFor(t, priv, "org_a", "prj_1", now)
	payload, sig, _ := strings.Cut(good, ".")
	tampered := strings.Replace(payload, "A", "B", 1) + "." + sig
	_, err = a.Authorize("uk-proxy", tampered, "org_a", "prj_1", now)
	require.ErrorIs(t, err, ErrInvalidGrant)

	long, err := SignGrant(priv, GrantClaims{Audience: GrantAudience, OrganizationID: "org_a", ProjectID: "prj_1", Route: "uk-proxy",
		IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Hour).Unix()})
	require.NoError(t, err)
	_, err = a.Authorize("uk-proxy", long, "org_a", "prj_1", now)
	require.ErrorIs(t, err, ErrInvalidGrant)

	wrongAud, err := SignGrant(priv, GrantClaims{Audience: "other", OrganizationID: "org_a", ProjectID: "prj_1", Route: "uk-proxy",
		IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Minute).Unix()})
	require.NoError(t, err)
	_, err = a.Authorize("uk-proxy", wrongAud, "org_a", "prj_1", now)
	require.ErrorIs(t, err, ErrInvalidGrant)
}

// "*=route" lets HelixOS decide which organizations use the route, for
// tenants whose Helix organizations are created on demand. Everything else
// still holds: a valid grant bound to that org, project and route.
func TestAuthorizeAnyOrganizationEnrollment(t *testing.T) {
	pub, priv := newKey(t)
	_, otherPriv := newKey(t)
	now := time.Unix(1_800_000_000, 0)
	a := mustAuthorizer(t, []string{base64.StdEncoding.EncodeToString(pub)}, []string{"*=uk-proxy", "org_us=us-proxy"})

	cases := []struct {
		name      string
		requested string
		grant     string
		org, prj  string
		want      string
		wantErr   error
	}{
		{"any org with a grant", "uk-proxy", grantFor(t, priv, "org_new", "prj_new", now), "org_new", "prj_new", "uk-proxy", nil},
		{"still needs a grant", "uk-proxy", "", "org_new", "prj_new", types.BrowserEgressDirect, ErrMissingGrant},
		{"grant from an untrusted key", "uk-proxy", grantFor(t, otherPriv, "org_new", "prj_new", now), "org_new", "prj_new", types.BrowserEgressDirect, ErrInvalidGrant},
		{"grant for another org", "uk-proxy", grantFor(t, priv, "org_new", "prj_new", now), "org_other", "prj_new", types.BrowserEgressDirect, ErrInvalidGrant},
		{"grant for another project", "uk-proxy", grantFor(t, priv, "org_new", "prj_new", now), "org_new", "prj_other", types.BrowserEgressDirect, ErrInvalidGrant},
		{"wildcard does not extend to other routes", "us-proxy", routeGrantFor(t, priv, "org_new", "prj_new", "us-proxy", now), "org_new", "prj_new", types.BrowserEgressDirect, ErrNotEnrolled},
		{"listed org keeps its own route", "us-proxy", routeGrantFor(t, priv, "org_us", "prj_1", "us-proxy", now), "org_us", "prj_1", "us-proxy", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := a.Authorize(tc.requested, tc.grant, tc.org, tc.prj, now)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.want, got)
		})
	}
}

func TestUnconfiguredAuthorizesNothing(t *testing.T) {
	_, priv := newKey(t)
	now := time.Unix(1_800_000_000, 0)
	for _, a := range []*Authorizer{nil, mustAuthorizer(t, nil, []string{"org_a=uk-proxy"})} {
		got, err := a.Authorize("uk-proxy", grantFor(t, priv, "org_a", "prj_1", now), "org_a", "prj_1", now)
		require.ErrorIs(t, err, ErrNotConfigured)
		require.Equal(t, types.BrowserEgressDirect, got)
	}
}

func TestNewAuthorizerRejectsBadConfig(t *testing.T) {
	_, err := NewAuthorizer([]string{"not-a-key"}, nil)
	require.Error(t, err)
	for _, bad := range []string{
		"org_a",                        // no route
		"org_a=",                       // empty route
		"org_a=direct",                 // direct is not an enrollable route
		"org_a=US",                     // uppercase
		"org_a=a-very-long-route-name", // over 16 characters
		"org:=uk-proxy", ":prj=uk-proxy", "org:prj:x=uk-proxy",
		"*:prj=uk-proxy", "org_*=uk-proxy", "**=uk-proxy", // "*" only on its own
	} {
		_, err = NewAuthorizer(nil, []string{bad})
		require.Error(t, err, bad)
	}
}

func TestParseEnrollments(t *testing.T) {
	got, err := ParseEnrollments([]string{" org_a=uk-proxy ", "org_a=us-proxy", "org_b:prj_1=us-proxy", "", "*=uk-proxy"})
	require.NoError(t, err)
	require.Equal(t, map[string]map[string]bool{
		"org_a":       {"uk-proxy": true, "us-proxy": true},
		"org_b:prj_1": {"us-proxy": true},
		"*":           {"uk-proxy": true},
	}, got)
}

func mustAuthorizer(t *testing.T, keys, enrollments []string) *Authorizer {
	t.Helper()
	a, err := NewAuthorizer(keys, enrollments)
	require.NoError(t, err)
	return a
}

// goldenGrant is produced by HelixOS's signer (internal/helix/dispatch_grant.go):
// seed bytes 0..31, org_golden/prj_golden, route uk-proxy, iat 1800000000, exp +120s. Both
// repos check it, so a wire-format change on either side fails a test.
const goldenGrant = "eyJhdWQiOiJoZWxpeC1icm93c2VyLWVncmVzcyIsIm9yZ19pZCI6Im9yZ19nb2xkZW4iLCJwcm9qZWN0X2lkIjoicHJqX2dvbGRlbiIsInJvdXRlIjoidWstcHJveHkiLCJpYXQiOjE4MDAwMDAwMDAsImV4cCI6MTgwMDAwMDEyMH0.yMUHV3c_nLcQemL73eUNdDUPVFBZ3l7t66oTRaFBT9uITobi4Jj7-qnriq_IYNOVydsnyD024xLTINduTHxkCw"

func TestAuthorizeAcceptsHelixOSGoldenGrant(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i)
	}
	pub := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	a := mustAuthorizer(t, []string{base64.StdEncoding.EncodeToString(pub)}, []string{"org_golden=uk-proxy"})
	got, err := a.Authorize("uk-proxy", goldenGrant, "org_golden", "prj_golden", time.Unix(1800000060, 0))
	require.NoError(t, err)
	require.Equal(t, "uk-proxy", got)
}
