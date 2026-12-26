package store

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEphemeralSecretRedactorHandlesJSONEscapingAndIsolation(t *testing.T) {
	ClearEphemeralSecretsForTesting()
	t.Cleanup(ClearEphemeralSecretsForTesting)

	// Value with HTML-sensitive and JSON-escaped characters (&, <, >, ", \, newline)
	tricky := "test" + "&<1>\"\\" + "aaaa\nbbbb"
	RegisterEphemeralSecret("ses_a", " "+tricky+" ")
	RegisterEphemeralSecret("ses_a", "99") // short (<4) secret

	// Standard json.Marshal (Go HTML-escaped)
	marshaled, err := json.Marshal(map[string]string{"password": tricky, "pin": "99"})
	require.NoError(t, err)
	redactedA := RedactEphemeralSecrets("ses_a", string(marshaled))
	require.NotContains(t, redactedA, "aaaa")
	require.NotContains(t, redactedA, "bbbb")
	require.NotContains(t, redactedA, `"99"`)
	require.Contains(t, redactedA, "<redacted>")

	// Unescaped raw / trimmed form
	require.Equal(t, "logged in with <redacted>", RedactEphemeralSecrets("ses_a", "logged in with "+tricky))

	// Session isolation when sessionID is specified
	require.Contains(t, RedactEphemeralSecrets("ses_b", "value "+tricky), "aaaa")

	// Global LLM call fallback when sessionID is empty
	redactedGlobal := string(RedactEphemeralSecretsBytes("", marshaled))
	require.NotContains(t, redactedGlobal, "aaaa")
	require.NotContains(t, redactedGlobal, `"99"`)
}
