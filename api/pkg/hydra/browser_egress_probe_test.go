package hydra

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBrowserEgressProbeWritesSuccessAndFailurePerRoute(t *testing.T) {
	healthy := map[string]bool{"shed": true, "us": true}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !healthy[r.URL.Query().Get("route")] {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		fmt.Fprint(w, "fl=1\nip=149.241.192.7\nloc=GB\nts=1\n")
	}))
	defer srv.Close()

	// Each route's client is tagged so the fake origin can fail one route.
	tagged := func(route string) *http.Client {
		return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			r = r.Clone(r.Context())
			q := r.URL.Query()
			q.Set("route", route)
			r.URL.RawQuery = q.Encode()
			return srv.Client().Transport.RoundTrip(r)
		})}
	}
	dir := t.TempDir()
	p := &browserEgressProbe{clients: map[string]*http.Client{"shed": tagged("shed"), "us": tagged("us")}, url: srv.URL, runner: "code", dir: dir}
	read := func() string {
		raw, err := os.ReadFile(filepath.Join(dir, browserEgressMetricsFile))
		require.NoError(t, err)
		return string(raw)
	}

	require.NoError(t, p.runOnce(context.Background()))
	require.Contains(t, read(), `helix_browser_egress_probe_success{runner="code",route="shed"} 1`)
	require.Contains(t, read(), `helix_browser_egress_probe_success{runner="code",route="us"} 1`)
	require.Contains(t, read(), `helix_browser_egress_probe_timestamp_seconds{runner="code",route="us"} `)
	require.Equal(t, 1, strings.Count(read(), "# TYPE helix_browser_egress_probe_success gauge"))

	healthy["us"] = false
	require.NoError(t, p.runOnce(context.Background()))
	require.Contains(t, read(), `helix_browser_egress_probe_success{runner="code",route="shed"} 1`)
	require.Contains(t, read(), `helix_browser_egress_probe_success{runner="code",route="us"} 0`)

	srv.Close()
	require.NoError(t, p.runOnce(context.Background()))
	require.Contains(t, read(), `helix_browser_egress_probe_success{runner="code",route="shed"} 0`)

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "temp files must not be left for node-exporter")
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestStartBrowserEgressProbeRequiresRunnerLabel(t *testing.T) {
	t.Setenv("HYDRA_BROWSER_EGRESS_METRICS_DIR", t.TempDir())
	t.Setenv("HYDRA_BROWSER_EGRESS_RUNNER", "")
	require.Error(t, StartBrowserEgressProbe(context.Background(), BrowserEgressConfig{Routes: shedRoute("127.0.0.1:1", "")}))
	require.NoError(t, StartBrowserEgressProbe(context.Background(), BrowserEgressConfig{}))
}
