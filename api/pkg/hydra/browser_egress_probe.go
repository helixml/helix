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
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
)

// The probe exercises the real browser path for every route configured on
// this runner: Hydra's listener (as the reserved gateway identity), the
// route's relay, its egress proxy and that proxy's uplink. It writes
// node-exporter textfile metrics labelled {runner, route} so Prometheus
// alerts on failure and on missing or stale results per route.
const (
	browserEgressProbeURL      = "https://www.cloudflare.com/cdn-cgi/trace"
	browserEgressProbeInterval = time.Minute
	browserEgressMetricsFile   = "browser-egress.prom"
)

type browserEgressProbe struct {
	clients map[string]*http.Client // route -> client
	url     string
	runner  string
	dir     string
}

type browserEgressProbeResult struct {
	route    string
	success  int
	duration time.Duration
}

// StartBrowserEgressProbe runs the probe when at least one route is
// configured and HYDRA_BROWSER_EGRESS_METRICS_DIR names the node-exporter
// textfile directory. HYDRA_BROWSER_EGRESS_RUNNER labels the series; it is
// required so a missing runner is detectable by name.
func StartBrowserEgressProbe(ctx context.Context, cfg BrowserEgressConfig) error {
	dir := os.Getenv("HYDRA_BROWSER_EGRESS_METRICS_DIR")
	if len(cfg.Routes) == 0 || dir == "" {
		return nil
	}
	runner := strings.TrimSpace(os.Getenv("HYDRA_BROWSER_EGRESS_RUNNER"))
	if runner == "" {
		return fmt.Errorf("HYDRA_BROWSER_EGRESS_RUNNER is required with HYDRA_BROWSER_EGRESS_METRICS_DIR")
	}
	proxyURL, _ := url.Parse(BrowserEgressProxyURL)
	p := &browserEgressProbe{clients: map[string]*http.Client{}, url: browserEgressProbeURL, runner: runner, dir: dir}
	for _, route := range cfg.RouteNames() {
		dialer := &net.Dialer{
			Timeout:   10 * time.Second,
			LocalAddr: &net.TCPAddr{IP: net.ParseIP(SandboxNetworkGateway)},
		}
		p.clients[route] = &http.Client{
			Timeout: 20 * time.Second,
			Transport: &http.Transport{
				Proxy:              http.ProxyURL(proxyURL),
				ProxyConnectHeader: http.Header{browserEgressProbeRouteHeader: []string{route}},
				DialContext:        dialer.DialContext,
				DisableKeepAlives:  true,
			},
		}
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

// runOnce probes every route concurrently and writes one metrics file.
func (p *browserEgressProbe) runOnce(ctx context.Context) error {
	routes := make([]string, 0, len(p.clients))
	for route := range p.clients {
		routes = append(routes, route)
	}
	sort.Strings(routes)
	results := make([]browserEgressProbeResult, len(routes))
	var wg sync.WaitGroup
	for i, route := range routes {
		wg.Add(1)
		go func(i int, route string) {
			defer wg.Done()
			results[i] = p.probeRoute(ctx, route)
		}(i, route)
	}
	wg.Wait()
	return p.write(results, time.Now())
}

func (p *browserEgressProbe) probeRoute(ctx context.Context, route string) browserEgressProbeResult {
	start := time.Now()
	success := 0
	exitIP, exitLoc := "", ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err == nil {
		var resp *http.Response
		resp, err = p.clients[route].Do(req)
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			for _, line := range strings.Split(string(body), "\n") {
				if v, ok := strings.CutPrefix(line, "ip="); ok {
					exitIP = strings.TrimSpace(v)
				}
				if v, ok := strings.CutPrefix(line, "loc="); ok {
					exitLoc = strings.TrimSpace(v)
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
	ev.Str("route", route).Str("exit_ip", exitIP).Str("exit_loc", exitLoc).Dur("duration", duration).Msg("Browser egress probe")
	return browserEgressProbeResult{route: route, success: success, duration: duration}
}

func (p *browserEgressProbe) write(results []browserEgressProbeResult, now time.Time) error {
	var b strings.Builder
	esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	runner := esc.Replace(p.runner)
	metric := func(name, help string, value func(r browserEgressProbeResult) string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n", name, help, name)
		for _, r := range results {
			fmt.Fprintf(&b, "%s{runner=\"%s\",route=\"%s\"} %s\n", name, runner, esc.Replace(r.route), value(r))
		}
	}
	metric("helix_browser_egress_probe_success", "Whether the managed-browser egress route returned the probe page.",
		func(r browserEgressProbeResult) string { return fmt.Sprint(r.success) })
	metric("helix_browser_egress_probe_duration_seconds", "Time spent on the probe.",
		func(r browserEgressProbeResult) string { return fmt.Sprintf("%.3f", r.duration.Seconds()) })
	metric("helix_browser_egress_probe_timestamp_seconds", "Unix time of the most recent probe attempt.",
		func(browserEgressProbeResult) string { return fmt.Sprint(now.Unix()) })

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
