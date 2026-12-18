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
	g, err := SignGrant(priv, GrantClaims{
		Audience: GrantAudience, OrganizationID: org, ProjectID: project, Route: "shed",
		IssuedAt: now.Unix(), ExpiresAt: now.Add(2 * time.Minute).Unix(),
	})
	require.NoError(t, err)
	return g
}

func TestAuthorize(t *testing.T) {
	pub, priv := newKey(t)
	_, otherPriv := newKey(t)
	now := time.Unix(1_800_000_000, 0)
	a, err := NewAuthorizer([]string{base64.StdEncoding.EncodeToString(pub)}, []string{"org_a", "org_b:prj_b1"})
	require.NoError(t, err)

	cases := []struct {
		name      string
		requested types.BrowserEgressRoute
		grant     string
		org, prj  string
		want      types.BrowserEgressRoute
		wantErr   error
	}{
		{"default is direct without grant", "", "", "org_a", "prj_1", types.BrowserEgressDirect, nil},
		{"explicit direct", "direct", "", "org_x", "prj_1", types.BrowserEgressDirect, nil},
		{"unknown route", "vpn", "", "org_a", "prj_1", types.BrowserEgressDirect, ErrUnknownRoute},
		{"shed without grant", "shed", "", "org_a", "prj_1", types.BrowserEgressDirect, ErrMissingGrant},
		{"shed with valid grant, enrolled org", "shed", grantFor(t, priv, "org_a", "prj_1", now), "org_a", "prj_1", types.BrowserEgressShed, nil},
		{"shed enrolled project", "shed", grantFor(t, priv, "org_b", "prj_b1", now), "org_b", "prj_b1", types.BrowserEgressShed, nil},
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
	a, err := NewAuthorizer([]string{base64.RawURLEncoding.EncodeToString(pub)}, []string{"org_a"})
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
	for _, a := range []*Authorizer{nil, mustAuthorizer(t, nil, []string{"org_a"})} {
		got, err := a.Authorize("shed", grantFor(t, priv, "org_a", "prj_1", now), "org_a", "prj_1", now)
		require.ErrorIs(t, err, ErrNotConfigured)
		require.Equal(t, types.BrowserEgressDirect, got)
	}
}

func TestNewAuthorizerRejectsBadConfig(t *testing.T) {
	_, err := NewAuthorizer([]string{"not-a-key"}, nil)
	require.Error(t, err)
	_, err = NewAuthorizer(nil, []string{"org:"})
	require.Error(t, err)
	_, err = NewAuthorizer(nil, []string{":prj"})
	require.Error(t, err)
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
	a := mustAuthorizer(t, []string{base64.StdEncoding.EncodeToString(pub)}, []string{"org_golden"})
	got, err := a.Authorize("shed", goldenGrant, "org_golden", "prj_golden", time.Unix(1800000060, 0))
	require.NoError(t, err)
	require.Equal(t, types.BrowserEgressShed, got)
}
