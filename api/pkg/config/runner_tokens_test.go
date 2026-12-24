package config

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRunnerRequirePerHostTokensDefault(t *testing.T) {
	original, wasSet := os.LookupEnv("RUNNER_REQUIRE_PER_HOST_TOKENS")
	t.Cleanup(func() {
		if wasSet {
			require.NoError(t, os.Setenv("RUNNER_REQUIRE_PER_HOST_TOKENS", original))
			return
		}
		require.NoError(t, os.Unsetenv("RUNNER_REQUIRE_PER_HOST_TOKENS"))
	})

	require.NoError(t, os.Unsetenv("RUNNER_REQUIRE_PER_HOST_TOKENS"))
	cfg, err := LoadServerConfig()
	require.NoError(t, err)
	require.True(t, cfg.WebServer.RunnerRequirePerHostTokens,
		"RUNNER_REQUIRE_PER_HOST_TOKENS must default to true so shared RUNNER_TOKEN is refused on runner identity routes")

	require.NoError(t, os.Setenv("RUNNER_REQUIRE_PER_HOST_TOKENS", "false"))
	cfg, err = LoadServerConfig()
	require.NoError(t, err)
	require.False(t, cfg.WebServer.RunnerRequirePerHostTokens)
}
