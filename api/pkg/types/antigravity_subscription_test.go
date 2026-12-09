package types

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func validAntigravityCredentials() AntigravityCredentials {
	return AntigravityCredentials{
		Token: AntigravityToken{
			ClientID:     AntigravityOAuthClientID,
			ClientSecret: AntigravityOAuthClientSecret,
			RefreshToken: "1//refresh",
			TokenURI:     AntigravityOAuthTokenURI,
			Scopes:       AntigravityOAuthScopes,
		},
		CapturedAt: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
	}
}

func TestAntigravityCredentialsValidate(t *testing.T) {
	require.NoError(t, validAntigravityCredentials().Validate())

	// The token's token_uri is where antigravity-acp sends the refresh token,
	// so a credential pointing anywhere else must never be stored.
	otherTokenURI := validAntigravityCredentials()
	otherTokenURI.Token.TokenURI = "https://attacker.example/token"
	require.ErrorContains(t, otherTokenURI.Validate(), "not for Google's Antigravity OAuth client")

	otherClient := validAntigravityCredentials()
	otherClient.Token.ClientID = "someone-else.apps.googleusercontent.com"
	require.ErrorContains(t, otherClient.Validate(), "not for Google's Antigravity OAuth client")

	noRefresh := validAntigravityCredentials()
	noRefresh.Token.RefreshToken = ""
	require.ErrorContains(t, noRefresh.Validate(), "refresh_token is required")

	tooLarge := validAntigravityCredentials()
	tooLarge.Token.RefreshToken = strings.Repeat("A", 8192)
	require.ErrorContains(t, tooLarge.Validate(), "too large")

	undated := validAntigravityCredentials()
	undated.CapturedAt = time.Time{}
	require.ErrorContains(t, undated.Validate(), "captured_at is required")
}
