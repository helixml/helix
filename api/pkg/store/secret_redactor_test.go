package store

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEphemeralSecretRedactorHandlesDoubleEncodedJSONAndPreservesJSONB(t *testing.T) {
	ClearEphemeralSecretsForTesting()
	t.Cleanup(ClearEphemeralSecretsForTesting)

	cases := []string{
		"plainpass1",
		"pa&ss1234",
		"pa<ss1234",
		"pa>ss1234",
		`pa"ss1234`,
		`pa\ss1234`,
		"pa\nss1234",
	}
	for _, c := range cases {
		RegisterEphemeralSecret("ses_parent", " "+c+" ")
	}
	// Short (<4 char) secret + 4-digit numeric PIN that appears as prefix of max_tokens
	RegisterEphemeralSecret("ses_parent", "99")
	RegisterEphemeralSecret("ses_parent", "4821")

	// Simulate actual handleConsumeSecret JSON output embedded as a string inside an
	// Anthropic/OpenAI LLM request body (double-encoded JSON!), plus numeric max_tokens=48210.
	valuesMap := map[string]string{
		"email": "karolis@helix.ml",
		"pin":   "99",
		"code":  "4821",
	}
	for i, c := range cases {
		valuesMap["pw_"+string(rune('a'+i))] = c
	}
	toolResultText, err := json.MarshalIndent(map[string]any{
		"request_id": "ssr_123",
		"status":     "consumed",
		"values":     valuesMap,
	}, "", "  ")
	require.NoError(t, err)

	llmRequestBody, err := json.Marshal(map[string]any{
		"model":      "claude-sonnet",
		"max_tokens": 48210,
		"messages": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{
						"type":        "tool_result",
						"tool_use_id": "toolu_1",
						"content":     string(toolResultText),
					},
				},
			},
		},
	})
	require.NoError(t, err)

	scrubbed := RedactEphemeralSecretsBytes("ses_parent", llmRequestBody)
	require.True(t, json.Valid(scrubbed), "redacted LLM payload must remain valid JSONB")

	var decoded map[string]any
	require.NoError(t, json.Unmarshal(scrubbed, &decoded))
	// Numeric field max_tokens=48210 must NOT be corrupted by PIN 4821
	require.Equal(t, float64(48210), decoded["max_tokens"])

	scrubbedStr := string(scrubbed)
	for _, c := range cases {
		require.NotContains(t, scrubbedStr, "ss1234", "leaked password variant %q in %s", c, scrubbedStr)
		require.NotContains(t, scrubbedStr, "plainpass1")
	}
	require.NotContains(t, scrubbedStr, `"99"`)
	require.NotContains(t, scrubbedStr, `"4821"`)
	require.Contains(t, scrubbedStr, "karolis@helix.ml")
	require.Contains(t, scrubbedStr, "<redacted>")

	// Child thread sharing parent sandbox is covered by RedactEphemeralSecretsForSessions
	childMsg := RedactEphemeralSecretsForSessions("echo pa&ss1234", "ses_child_thread", "ses_parent")
	require.Equal(t, "echo <redacted>", childMsg)

	// Unrelated session is not affected
	require.Equal(t, "echo pa&ss1234", RedactEphemeralSecretsForSessions("echo pa&ss1234", "ses_unrelated"))

	// Global fallback (sessionID == "") scrubs LLM calls without session_id
	globalScrubbed := RedactEphemeralSecretsBytes("", llmRequestBody)
	require.True(t, json.Valid(globalScrubbed))
	require.NotContains(t, string(globalScrubbed), "ss1234")
	require.NotContains(t, string(globalScrubbed), `"99"`)

	// Leading JSON followed by trailing text or JSONL must NOT truncate trailing content
	// and must still scrub secrets on subsequent lines.
	mixed := `{"p":"pa&ss1234"}` + "\nIMPORTANT trailing"
	redactedMixed := RedactEphemeralSecrets("ses_parent", mixed)
	require.Contains(t, redactedMixed, "IMPORTANT trailing")
	require.NotContains(t, redactedMixed, "ss1234")
	require.Contains(t, redactedMixed, "<redacted>")

	jsonl := `{"a":1}` + "\n" + `{"p":"pa&ss1234"}`
	redactedJSONL := string(RedactEphemeralSecretsBytes("ses_parent", []byte(jsonl)))
	require.Contains(t, redactedJSONL, `{"a":1}`)
	require.NotContains(t, redactedJSONL, "ss1234")
	require.Contains(t, redactedJSONL, "<redacted>")
}
