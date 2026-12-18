package hydra

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

// The probe exercises the real browser path on this runner: Hydra's listener
// (as the reserved gateway identity), the runner relay, the node01 proxy and
// the shed uplink. It writes node-exporter textfile metrics so the bunker
// Prometheus alerts on failure and on missing or stale results.
const (
	browserEgressProbeURL      = "https://www.cloudflare.com/cdn-cgi/trace"
	browserEgressProbeInterval = time.Minute
	browserEgressMetricsFile   = "shed-browser-egress.prom"
)

type browserEgressProbe struct {
	client *http.Client
	url    string
	runner string
	dir    string
}

// StartBrowserEgressProbe runs the probe when this runner is provisioned for
// the route (relay configured) and HYDRA_BROWSER_EGRESS_METRICS_DIR names the
// node-exporter textfile directory. HYDRA_BROWSER_EGRESS_RUNNER labels the
// series; it is required so a missing runner is detectable by name.
func StartBrowserEgressProbe(ctx context.Context, cfg BrowserEgressConfig) error {
	dir := os.Getenv("HYDRA_BROWSER_EGRESS_METRICS_DIR")
	if cfg.RelayAddr == "" || dir == "" {
		return nil
	}
	runner := strings.TrimSpace(os.Getenv("HYDRA_BROWSER_EGRESS_RUNNER"))
	if runner == "" {
		return fmt.Errorf("HYDRA_BROWSER_EGRESS_RUNNER is required with HYDRA_BROWSER_EGRESS_METRICS_DIR")
	}
	proxyURL, _ := url.Parse(BrowserEgressProxyURL)
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		LocalAddr: &net.TCPAddr{IP: net.ParseIP(SandboxNetworkGateway)},
	}
	p := &browserEgressProbe{
		client: &http.Client{
			Timeout: 20 * time.Second,
			Transport: &http.Transport{
				Proxy:             http.ProxyURL(proxyURL),
				DialContext:       dialer.DialContext,
				DisableKeepAlives: true,
			},
		},
		url:    browserEgressProbeURL,
		runner: runner,
		dir:    dir,
	}
	go func() {
		ticker := time.NewTicker(browserEgressProbeInterval)
		defer ticker.Stop()
		for {
			if err := p.runOnce(ctx); err != nil {
				log.Error().Err(err).Msg("Browser egress probe could not write metrics")
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return nil
}

func (p *browserEgressProbe) runOnce(ctx context.Context) error {
	start := time.Now()
	success := 0
	exitIP := ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err == nil {
		var resp *http.Response
		resp, err = p.client.Do(req)
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			for _, line := range strings.Split(string(body), "\n") {
				if v, ok := strings.CutPrefix(line, "ip="); ok {
					exitIP = strings.TrimSpace(v)
				}
			}
			if resp.StatusCode == http.StatusOK && exitIP != "" {
				success = 1
			} else {
				err = fmt.Errorf("status %d", resp.StatusCode)
			}
		}
	}
	duration := time.Since(start)
	ev := log.Debug()
	if success == 0 {
		ev = log.Warn().Err(err)
	}
	ev.Str("route", "shed-browser").Str("exit_ip", exitIP).Dur("duration", duration).Msg("Browser egress probe")
	return p.write(success, duration, time.Now())
}

func (p *browserEgressProbe) write(success int, duration time.Duration, now time.Time) error {
	var b strings.Builder
	label := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(p.runner)
	fmt.Fprintln(&b, "# HELP helix_shed_browser_egress_probe_success Whether the managed-browser shed path returned the probe page.")
	fmt.Fprintln(&b, "# TYPE helix_shed_browser_egress_probe_success gauge")
	fmt.Fprintf(&b, "helix_shed_browser_egress_probe_success{runner=\"%s\"} %d\n", label, success)
	fmt.Fprintln(&b, "# HELP helix_shed_browser_egress_probe_duration_seconds Time spent on the probe.")
	fmt.Fprintln(&b, "# TYPE helix_shed_browser_egress_probe_duration_seconds gauge")
	fmt.Fprintf(&b, "helix_shed_browser_egress_probe_duration_seconds{runner=\"%s\"} %.3f\n", label, duration.Seconds())
	fmt.Fprintln(&b, "# HELP helix_shed_browser_egress_probe_timestamp_seconds Unix time of the most recent probe attempt.")
	fmt.Fprintln(&b, "# TYPE helix_shed_browser_egress_probe_timestamp_seconds gauge")
	fmt.Fprintf(&b, "helix_shed_browser_egress_probe_timestamp_seconds{runner=\"%s\"} %d\n", label, now.Unix())

	tmp, err := os.CreateTemp(p.dir, "."+browserEgressMetricsFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(b.String()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(p.dir, browserEgressMetricsFile))
}
