package types

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestIsAntigravityCredentialPath(t *testing.T) {
	for _, path := range []string{
		".gemini/antigravity-oauth-token",
		".gemini/antigravity-cli/jetski-standalone-oauth-token",
		".config/antigravity/oauth-token",
	} {
		require.True(t, IsAntigravityCredentialPath(path), path)
	}
	for _, path := range []string{
		"",
		"oauth-token",
		"/home/retro/.gemini/oauth-token",
		"../.gemini/oauth-token",
		".gemini/../.bashrc-oauth-token",
		".gemini/antigravity-cli/../../.ssh/oauth-token",
		".gemini/settings.json",
		".gemini/antigravity-cli/log/oauth-token",
		".ssh/oauth-token",
		".gemini/oauth token",
	} {
		require.False(t, IsAntigravityCredentialPath(path), path)
	}
}

func TestAntigravityCredentialsValidate(t *testing.T) {
	valid := AntigravityCredentials{
		Files:      map[string]string{".gemini/antigravity-cli/antigravity-oauth-token": "dG9rZW4="},
		CapturedAt: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
	}
	require.NoError(t, valid.Validate())

	require.ErrorContains(t, AntigravityCredentials{CapturedAt: valid.CapturedAt}.Validate(), "no Antigravity token files")

	traversal := valid
	traversal.Files = map[string]string{".gemini/../.bashrc": "eA=="}
	require.ErrorContains(t, traversal.Validate(), "unexpected Antigravity credential path")

	tooLarge := valid
	tooLarge.Files = map[string]string{".gemini/oauth-token": strings.Repeat("A", MaxAntigravityCredentialFileBytes*2)}
	require.ErrorContains(t, tooLarge.Validate(), "too large")

	undated := valid
	undated.CapturedAt = time.Time{}
	require.ErrorContains(t, undated.Validate(), "captured_at is required")
}
