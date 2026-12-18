package hydra

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBrowserEgressProbeWritesSuccessAndFailure(t *testing.T) {
	healthy := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !healthy {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		fmt.Fprint(w, "fl=1\nip=149.241.192.7\nts=1\n")
	}))
	defer srv.Close()

	dir := t.TempDir()
	p := &browserEgressProbe{client: srv.Client(), url: srv.URL, runner: "code", dir: dir}
	read := func() string {
		raw, err := os.ReadFile(filepath.Join(dir, browserEgressMetricsFile))
		require.NoError(t, err)
		return string(raw)
	}

	require.NoError(t, p.runOnce(context.Background()))
	require.Contains(t, read(), `helix_shed_browser_egress_probe_success{runner="code"} 1`)
	require.Contains(t, read(), `helix_shed_browser_egress_probe_timestamp_seconds{runner="code"} `)

	healthy = false
	require.NoError(t, p.runOnce(context.Background()))
	require.Contains(t, read(), `helix_shed_browser_egress_probe_success{runner="code"} 0`)

	srv.Close()
	require.NoError(t, p.runOnce(context.Background()))
	require.Contains(t, read(), `helix_shed_browser_egress_probe_success{runner="code"} 0`)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "temp files must not be left for node-exporter")
}

func TestStartBrowserEgressProbeRequiresRunnerLabel(t *testing.T) {
	t.Setenv("HYDRA_BROWSER_EGRESS_METRICS_DIR", t.TempDir())
	t.Setenv("HYDRA_BROWSER_EGRESS_RUNNER", "")
	require.Error(t, StartBrowserEgressProbe(context.Background(), BrowserEgressConfig{RelayAddr: "127.0.0.1:1"}))
	require.NoError(t, StartBrowserEgressProbe(context.Background(), BrowserEgressConfig{}))
}
