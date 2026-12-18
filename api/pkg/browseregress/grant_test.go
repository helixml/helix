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
	return routeGrantFor(t, priv, org, project, "shed", now)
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
	a, err := NewAuthorizer([]string{base64.StdEncoding.EncodeToString(pub)}, []string{"org_a=shed", "org_b:prj_b1=shed", "org_us=us", "org_both=shed", "org_both=us"})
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
		{"malformed route name", "Shed!", "", "org_a", "prj_1", types.BrowserEgressDirect, ErrUnknownRoute},
		{"route nobody is enrolled for", "vpn", routeGrantFor(t, priv, "org_a", "prj_1", "vpn", now), "org_a", "prj_1", types.BrowserEgressDirect, ErrNotEnrolled},
		{"us route for us tenant", "us", routeGrantFor(t, priv, "org_us", "prj_1", "us", now), "org_us", "prj_1", "us", nil},
		{"shed tenant cannot take us", "us", routeGrantFor(t, priv, "org_a", "prj_1", "us", now), "org_a", "prj_1", types.BrowserEgressDirect, ErrNotEnrolled},
		{"us tenant cannot take shed", "shed", routeGrantFor(t, priv, "org_us", "prj_1", "shed", now), "org_us", "prj_1", types.BrowserEgressDirect, ErrNotEnrolled},
		{"tenant enrolled for both picks us", "us", routeGrantFor(t, priv, "org_both", "prj_1", "us", now), "org_both", "prj_1", "us", nil},
		{"tenant enrolled for both picks shed", "shed", routeGrantFor(t, priv, "org_both", "prj_1", "shed", now), "org_both", "prj_1", "shed", nil},
		{"shed grant replayed for us", "us", routeGrantFor(t, priv, "org_both", "prj_1", "shed", now), "org_both", "prj_1", types.BrowserEgressDirect, ErrInvalidGrant},
		{"shed without grant", "shed", "", "org_a", "prj_1", types.BrowserEgressDirect, ErrMissingGrant},
		{"shed with valid grant, enrolled org", "shed", grantFor(t, priv, "org_a", "prj_1", now), "org_a", "prj_1", "shed", nil},
		{"shed enrolled project", "shed", grantFor(t, priv, "org_b", "prj_b1", now), "org_b", "prj_b1", "shed", nil},
		{"shed project not enrolled", "shed", grantFor(t, priv, "org_b", "prj_b2", now), "org_b", "prj_b2", types.BrowserEgressDirect, ErrNotEnrolled},
		{"another tenant reuses grant", "shed", grantFor(t, priv, "org_a", "prj_1", now), "org_c", "prj_1", types.BrowserEgressDirect, ErrInvalidGrant},
		{"grant for another project", "shed", grantFor(t, priv, "org_a", "prj_1", now), "org_a", "prj_2", types.BrowserEgressDirect, ErrInvalidGrant},
		{"untrusted signer", "shed", grantFor(t, otherPriv, "org_a", "prj_1", now), "org_a", "prj_1", types.BrowserEgressDirect, ErrInvalidGrant},
		{"expired", "shed", grantFor(t, priv, "org_a", "prj_1", now.Add(-10*time.Minute)), "org_a", "prj_1", types.BrowserEgressDirect, ErrInvalidGrant},
		{"garbage header", "shed", "shed-please", "org_a", "prj_1", types.BrowserEgressDirect, ErrInvalidGrant},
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
	a, err := NewAuthorizer([]string{base64.RawURLEncoding.EncodeToString(pub)}, []string{"org_a=shed"})
	require.NoError(t, err)

	good := grantFor(t, priv, "org_a", "prj_1", now)
	payload, sig, _ := strings.Cut(good, ".")
	tampered := strings.Replace(payload, "A", "B", 1) + "." + sig
	_, err = a.Authorize("shed", tampered, "org_a", "prj_1", now)
	require.ErrorIs(t, err, ErrInvalidGrant)

	long, err := SignGrant(priv, GrantClaims{Audience: GrantAudience, OrganizationID: "org_a", ProjectID: "prj_1", Route: "shed",
		IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Hour).Unix()})
	require.NoError(t, err)
	_, err = a.Authorize("shed", long, "org_a", "prj_1", now)
	require.ErrorIs(t, err, ErrInvalidGrant)

	wrongAud, err := SignGrant(priv, GrantClaims{Audience: "other", OrganizationID: "org_a", ProjectID: "prj_1", Route: "shed",
		IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Minute).Unix()})
	require.NoError(t, err)
	_, err = a.Authorize("shed", wrongAud, "org_a", "prj_1", now)
	require.ErrorIs(t, err, ErrInvalidGrant)
}

func TestUnconfiguredAuthorizesNothing(t *testing.T) {
	_, priv := newKey(t)
	now := time.Unix(1_800_000_000, 0)
	for _, a := range []*Authorizer{nil, mustAuthorizer(t, nil, []string{"org_a=shed"})} {
		got, err := a.Authorize("shed", grantFor(t, priv, "org_a", "prj_1", now), "org_a", "prj_1", now)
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
		"org:=shed", ":prj=shed", "org:prj:x=shed",
	} {
		_, err = NewAuthorizer(nil, []string{bad})
		require.Error(t, err, bad)
	}
}

func TestParseEnrollments(t *testing.T) {
	got, err := ParseEnrollments([]string{" org_a=shed ", "org_a=us", "org_b:prj_1=us", ""})
	require.NoError(t, err)
	require.Equal(t, map[string]map[string]bool{
		"org_a":       {"shed": true, "us": true},
		"org_b:prj_1": {"us": true},
	}, got)
}

func mustAuthorizer(t *testing.T, keys, enrollments []string) *Authorizer {
	t.Helper()
	a, err := NewAuthorizer(keys, enrollments)
	require.NoError(t, err)
	return a
}

// goldenGrant is produced by HelixOS's signer (internal/helix/dispatch_grant.go):
// seed bytes 0..31, org_golden/prj_golden, iat 1800000000, exp +120s. Both
// repos check it, so a wire-format change on either side fails a test.
const goldenGrant = "eyJhdWQiOiJoZWxpeC1icm93c2VyLWVncmVzcyIsIm9yZ19pZCI6Im9yZ19nb2xkZW4iLCJwcm9qZWN0X2lkIjoicHJqX2dvbGRlbiIsInJvdXRlIjoic2hlZCIsImlhdCI6MTgwMDAwMDAwMCwiZXhwIjoxODAwMDAwMTIwfQ.LmzjddCHw2_iM-l-EkCiXG9RazMpwbFn0X-5ReXKxQbjfe6qYM5ZL91hTre7OghTgG9_JZaa_yTAGCP6U6nzDA"

func TestAuthorizeAcceptsHelixOSGoldenGrant(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i)
	}
	pub := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	a := mustAuthorizer(t, []string{base64.StdEncoding.EncodeToString(pub)}, []string{"org_golden=shed"})
	got, err := a.Authorize("shed", goldenGrant, "org_golden", "prj_golden", time.Unix(1800000060, 0))
	require.NoError(t, err)
	require.Equal(t, "shed", got)
}
