package hydra

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/client"
	"github.com/rs/zerolog/log"

	"github.com/helixml/helix/api/pkg/browseregress"
)

// Managed-browser egress routes.
//
// A route is an operator-defined name ("uk-proxy", "us-proxy", ...) for an egress proxy
// this runner reaches through a local relay. A session whose spec task was
// authorized for route R is created with the label helix.browser-egress=R and
// HELIX_BROWSER_EGRESS=R. Its managed Chrome uses BrowserEgressProxyURL as a
// fixed proxy whatever the route. This listener, on the isolated session
// bridge gateway, accepts a connection only when the source IP belongs to a
// running container carrying the label (looked up in Docker, so it survives
// Hydra restarts) and the kernel neighbour entry for that IP has the
// container's MAC (a privileged neighbour cannot ARP-spoof its way in). It
// then forwards CONNECT :443 and plain-HTTP :80 requests to the relay for the
// container's route, adding that route's relay credential. Credentials never
// enter a session container, and no HTTP(S)_PROXY variable is set anywhere.
const (
	BrowserEgressPort          = 3130
	BrowserEgressListenAddress = SandboxNetworkGateway + ":3130"
	// BrowserEgressProxyURL is what the desktop passes to Chrome --proxy-server.
	BrowserEgressProxyURL = "http://" + BrowserEgressListenAddress

	containerBrowserEgressLabel = "helix.browser-egress"
	browserEgressDirect         = "direct"

	// browserEgressProbeRouteHeader selects the route for the probe identity.
	// It is ignored for every other source: a session's route comes only
	// from its container label.
	browserEgressProbeRouteHeader = "X-Helix-Probe-Route"

	// browserEgressProbeTarget is the only destination the probe identity
	// (Hydra itself, connecting from the gateway address) may reach.
	browserEgressProbeTarget = "www.cloudflare.com:443"
)

// browserEgressMode is the route a new container gets: the route the API
// resolved from the spec task when it is a well-formed route name; direct
// otherwise. Golden builds never get a route.
func browserEgressMode(req *CreateDevContainerRequest) string {
	if !req.GoldenBuild && browseregress.ValidRouteName(req.BrowserEgress) {
		return req.BrowserEgress
	}
	return browserEgressDirect
}

// BrowserEgressRelay is how this runner reaches one route's egress proxy.
type BrowserEgressRelay struct {
	// Addr is host:port of the runner-host relay to the route's proxy.
	Addr string
	// Auth is "user:password" for that proxy's basic auth.
	Auth string
}

// BrowserEgressConfig configures the relay side. Read from the sandbox
// container's environment; see BrowserEgressConfigFromEnv.
type BrowserEgressConfig struct {
	// Routes maps a route name to its relay. A route missing here is not
	// provisioned on this runner: its sessions get a 502 (a visible browser
	// failure), never a direct fallback.
	Routes map[string]BrowserEgressRelay
	// MaxConnsPerSession caps concurrent tunnels per session.
	MaxConnsPerSession int
	DialTimeout        time.Duration
	IdleTimeout        time.Duration
}

// BrowserEgressConfigFromEnv reads HYDRA_BROWSER_EGRESS_ROUTES, a comma list
// of route=host:port (for example "uk-proxy=172.17.0.1:13140,us-proxy=172.17.0.1:13141").
// When HYDRA_BROWSER_EGRESS_AUTH_DIR is set, each route's "user:password"
// relay credential is read from the file named after the route in that
// directory, and a missing file is an error.
func BrowserEgressConfigFromEnv() (BrowserEgressConfig, error) {
	return parseBrowserEgressConfig(os.Getenv("HYDRA_BROWSER_EGRESS_ROUTES"), os.Getenv("HYDRA_BROWSER_EGRESS_AUTH_DIR"))
}

func parseBrowserEgressConfig(routes, authDir string) (BrowserEgressConfig, error) {
	cfg := BrowserEgressConfig{
		Routes:             map[string]BrowserEgressRelay{},
		MaxConnsPerSession: 256,
		DialTimeout:        10 * time.Second,
		IdleTimeout:        5 * time.Minute,
	}
	for _, entry := range strings.Split(routes, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		name, addr, ok := strings.Cut(entry, "=")
		name, addr = strings.TrimSpace(name), strings.TrimSpace(addr)
		if !ok || !browseregress.ValidRouteName(name) {
			return cfg, fmt.Errorf("HYDRA_BROWSER_EGRESS_ROUTES entry %q: want route=host:port with a lowercase route name", entry)
		}
		if _, dup := cfg.Routes[name]; dup {
			return cfg, fmt.Errorf("HYDRA_BROWSER_EGRESS_ROUTES: route %q is listed twice", name)
		}
		if _, _, err := net.SplitHostPort(addr); err != nil {
			return cfg, fmt.Errorf("HYDRA_BROWSER_EGRESS_ROUTES route %q address %q: %w", name, addr, err)
		}
		relay := BrowserEgressRelay{Addr: addr}
		if authDir != "" {
			raw, err := os.ReadFile(filepath.Join(authDir, name))
			if err != nil {
				return cfg, fmt.Errorf("read relay credential for route %q: %w", name, err)
			}
			relay.Auth = strings.TrimSpace(string(raw))
			if !strings.Contains(relay.Auth, ":") {
				return cfg, fmt.Errorf("relay credential for route %q must be user:password", name)
			}
		}
		cfg.Routes[name] = relay
	}
	return cfg, nil
}

// RouteNames lists the configured routes in a stable order.
func (c BrowserEgressConfig) RouteNames() []string {
	names := make([]string, 0, len(c.Routes))
	for name := range c.Routes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// browserEgressIdentity is the authorized session behind a source IP.
type browserEgressIdentity struct {
	SessionID string
	Route     string
	MAC       string
	Probe     bool
}

// browserEgressLookup resolves a source IP to an authorized identity.
type browserEgressLookup func(ctx context.Context, ip netip.Addr) (*browserEgressIdentity, error)

// neighbourMAC returns the kernel's neighbour-table MAC for ip.
type neighbourMAC func(ip netip.Addr) (string, error)

type browserEgressProxy struct {
	cfg       BrowserEgressConfig
	lookup    browserEgressLookup
	neighbour neighbourMAC
	probeIP   netip.Addr
	dial      func(ctx context.Context, network, addr string) (net.Conn, error)

	mu    sync.Mutex
	conns map[string]int
}

func newBrowserEgressProxy(cfg BrowserEgressConfig, lookup browserEgressLookup, neighbour neighbourMAC) *browserEgressProxy {
	if cfg.MaxConnsPerSession <= 0 {
		cfg.MaxConnsPerSession = 256
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = 10 * time.Second
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = 5 * time.Minute
	}
	d := &net.Dialer{Timeout: cfg.DialTimeout}
	return &browserEgressProxy{
		cfg:       cfg,
		lookup:    lookup,
		neighbour: neighbour,
		probeIP:   netip.MustParseAddr(SandboxNetworkGateway),
		dial:      d.DialContext,
		conns:     map[string]int{},
	}
}

// StartBrowserEgressProxyWithRetry starts the listener on the session bridge
// gateway, retrying until dockerd has created the bridge address.
func (s *Server) StartBrowserEgressProxyWithRetry(ctx context.Context, cfg BrowserEgressConfig, retryInterval time.Duration) {
	if retryInterval <= 0 {
		retryInterval = 2 * time.Second
	}
	proxy := newBrowserEgressProxy(cfg, s.devContainerManager.browserEgressLookup(), procNetARPNeighbour)
	go func() {
		for {
			listener, err := net.Listen("tcp", BrowserEgressListenAddress)
			if err == nil {
				log.Info().Str("listen", listener.Addr().String()).
					Strs("routes", cfg.RouteNames()).
					Msg("Browser egress proxy started")
				go func() {
					<-ctx.Done()
					_ = listener.Close()
				}()
				proxy.serve(ctx, listener)
				return
			}
			log.Warn().Err(err).Dur("retry_in", retryInterval).Msg("Browser egress proxy listener unavailable")
			select {
			case <-ctx.Done():
				return
			case <-time.After(retryInterval):
			}
		}
	}()
}

func (p *browserEgressProxy) serve(ctx context.Context, listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			log.Warn().Err(err).Msg("Browser egress accept failed")
			time.Sleep(100 * time.Millisecond)
			continue
		}
		go p.handle(ctx, conn)
	}
}

// browserEgressLog is the only record of a request: route, identity,
// destination host:port, result and timing. Never paths, headers, bodies,
// cookies or credentials.
type browserEgressLog struct {
	route   string
	session string
	method  string
	target  string
	status  int
	reason  string
	start   time.Time
	bytes   int64
}

func (l *browserEgressLog) emit() {
	ev := log.Info()
	if l.status >= 400 || l.status == 0 {
		ev = log.Warn()
	}
	ev.Str("route", l.route).
		Str("session_id", l.session).
		Str("method", l.method).
		Str("target", l.target).
		Int("status", l.status).
		Str("reason", l.reason).
		Int64("bytes", l.bytes).
		Dur("duration", time.Since(l.start)).
		Msg("Browser egress request")
}

func (p *browserEgressProxy) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	entry := &browserEgressLog{start: time.Now()}
	defer entry.emit()

	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	reader := bufio.NewReader(conn)
	req, err := http.ReadRequest(reader)
	if err != nil {
		entry.reason = "bad request"
		return
	}
	entry.method = req.Method

	identity, status, reason := p.authorize(ctx, conn.RemoteAddr())
	if identity == nil {
		entry.status, entry.reason = status, reason
		writeProxyError(conn, status, reason)
		return
	}
	entry.session = identity.SessionID
	if identity.Probe {
		identity.Route = req.Header.Get(browserEgressProbeRouteHeader)
	}
	entry.route = identity.Route

	target, status, reason := browserEgressTarget(req)
	entry.target = target
	if status != 0 {
		entry.status, entry.reason = status, reason
		writeProxyError(conn, status, reason)
		return
	}
	if identity.Probe && target != browserEgressProbeTarget {
		entry.status, entry.reason = http.StatusForbidden, "probe identity is limited to its target"
		writeProxyError(conn, entry.status, entry.reason)
		return
	}
	relay, ok := p.cfg.Routes[identity.Route]
	if !ok {
		entry.status, entry.reason = http.StatusBadGateway, fmt.Sprintf("browser egress route %q is not provisioned on this runner", identity.Route)
		writeProxyError(conn, entry.status, entry.reason)
		return
	}
	if !p.acquire(identity.SessionID) {
		entry.status, entry.reason = http.StatusTooManyRequests, "too many browser egress connections"
		writeProxyError(conn, entry.status, entry.reason)
		return
	}
	defer p.release(identity.SessionID)
	_ = conn.SetReadDeadline(time.Time{})

	upstream, err := p.dial(ctx, "tcp", relay.Addr)
	if err != nil {
		entry.status, entry.reason = http.StatusBadGateway, "egress relay unreachable"
		writeProxyError(conn, entry.status, entry.reason)
		return
	}
	defer upstream.Close()

	if req.Method == http.MethodConnect {
		entry.status, entry.bytes, entry.reason = p.tunnel(conn, reader, upstream, target, relay)
		return
	}
	entry.status, entry.bytes, entry.reason = p.forwardHTTP(conn, req, upstream, relay)
}

// authorize maps the connection's source to an authorized identity.
func (p *browserEgressProxy) authorize(ctx context.Context, remote net.Addr) (*browserEgressIdentity, int, string) {
	tcpAddr, ok := remote.(*net.TCPAddr)
	if !ok {
		return nil, http.StatusForbidden, "not authorized for browser egress"
	}
	ip, ok := netip.AddrFromSlice(tcpAddr.IP)
	if !ok {
		return nil, http.StatusForbidden, "not authorized for browser egress"
	}
	ip = ip.Unmap()
	if ip == p.probeIP {
		return &browserEgressIdentity{SessionID: "probe", Probe: true}, 0, ""
	}
	identity, err := p.lookup(ctx, ip)
	if err != nil {
		log.Warn().Err(err).Msg("Browser egress identity lookup failed")
		return nil, http.StatusServiceUnavailable, "browser egress identity lookup failed"
	}
	if identity == nil {
		return nil, http.StatusForbidden, "not authorized for browser egress"
	}
	if identity.MAC != "" && p.neighbour != nil {
		mac, err := p.neighbour(ip)
		if err != nil || !strings.EqualFold(mac, identity.MAC) {
			log.Warn().Str("session_id", identity.SessionID).Msg("Browser egress source MAC does not match its container; rejecting")
			return nil, http.StatusForbidden, "not authorized for browser egress"
		}
	}
	return identity, 0, ""
}

// browserEgressTarget validates the request shape: CONNECT to :443, or an
// absolute http:// URL on :80. Private and special IP literals are refused
// here too; the route's proxy re-checks every resolved destination.
func browserEgressTarget(req *http.Request) (string, int, string) {
	var host, port string
	if req.Method == http.MethodConnect {
		h, p, err := net.SplitHostPort(req.Host)
		if err != nil || p != "443" {
			return req.Host, http.StatusForbidden, "only CONNECT to port 443 is allowed"
		}
		host, port = h, p
	} else {
		if req.URL == nil || req.URL.Scheme != "http" || req.URL.Host == "" {
			return "", http.StatusBadRequest, "absolute http:// URL required"
		}
		host, port = req.URL.Hostname(), req.URL.Port()
		if port == "" {
			port = "80"
		}
		if port != "80" {
			return net.JoinHostPort(host, port), http.StatusForbidden, "only port 80 is allowed for plain HTTP"
		}
	}
	target := net.JoinHostPort(host, port)
	if host == "" || strings.ContainsAny(host, " /\\@") {
		return target, http.StatusBadRequest, "invalid host"
	}
	if addr, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil && !publicAddr(addr) {
		return target, http.StatusForbidden, "destination is not a public address"
	}
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") || strings.HasSuffix(lower, ".internal") || strings.HasSuffix(lower, ".local") || !strings.Contains(lower, ".") {
		return target, http.StatusForbidden, "destination is not a public hostname"
	}
	return target, 0, ""
}

var nonPublicPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, s := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
		"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"::/128", "::1/128", "::ffff:0:0/96", "64:ff9b::/96", "100::/64", "2001::/23",
		"2001:db8::/32", "2002::/16", "fc00::/7", "fe80::/10", "ff00::/8",
	} {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}()

func publicAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, p := range nonPublicPrefixes {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

func proxyAuthHeader(relay BrowserEgressRelay) string {
	if relay.Auth == "" {
		return ""
	}
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(relay.Auth))
}

func (p *browserEgressProxy) tunnel(client net.Conn, clientReader *bufio.Reader, upstream net.Conn, target string, relay BrowserEgressRelay) (int, int64, string) {
	var b strings.Builder
	fmt.Fprintf(&b, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n", target, target)
	if auth := proxyAuthHeader(relay); auth != "" {
		fmt.Fprintf(&b, "Proxy-Authorization: %s\r\n", auth)
	}
	b.WriteString("\r\n")
	_ = upstream.SetDeadline(time.Now().Add(p.cfg.DialTimeout + 20*time.Second))
	if _, err := io.WriteString(upstream, b.String()); err != nil {
		writeProxyError(client, http.StatusBadGateway, "egress relay write failed")
		return http.StatusBadGateway, 0, "egress relay write failed"
	}
	upstreamReader := bufio.NewReader(upstream)
	resp, err := http.ReadResponse(upstreamReader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		writeProxyError(client, http.StatusBadGateway, "egress proxy did not answer")
		return http.StatusBadGateway, 0, "egress proxy did not answer"
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// Squid's own error statuses (403 policy, 503 upstream) pass through
		// so the browser shows a proxy error rather than a page.
		reason := "egress proxy refused: " + resp.Status
		writeProxyError(client, resp.StatusCode, reason)
		return resp.StatusCode, 0, reason
	}
	_ = upstream.SetDeadline(time.Time{})
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return http.StatusOK, 0, "client went away"
	}
	n := p.pipe(client, clientReader, upstream, upstreamReader)
	return http.StatusOK, n, ""
}

func (p *browserEgressProxy) forwardHTTP(client net.Conn, req *http.Request, upstream net.Conn, relay BrowserEgressRelay) (int, int64, string) {
	req.Header.Del("Proxy-Authorization")
	req.Header.Del("Proxy-Connection")
	req.Header.Del(browserEgressProbeRouteHeader)
	if auth := proxyAuthHeader(relay); auth != "" {
		req.Header.Set("Proxy-Authorization", auth)
	}
	// One request per connection keeps this a simple byte relay.
	req.Close = true
	req.Header.Set("Connection", "close")
	_ = upstream.SetDeadline(time.Now().Add(p.cfg.IdleTimeout))
	if err := req.WriteProxy(upstream); err != nil {
		writeProxyError(client, http.StatusBadGateway, "egress relay write failed")
		return http.StatusBadGateway, 0, "egress relay write failed"
	}
	upstreamReader := bufio.NewReader(upstream)
	resp, err := http.ReadResponse(upstreamReader, req)
	if err != nil {
		writeProxyError(client, http.StatusBadGateway, "egress proxy did not answer")
		return http.StatusBadGateway, 0, "egress proxy did not answer"
	}
	defer resp.Body.Close()
	resp.Close = true
	_ = client.SetWriteDeadline(time.Now().Add(p.cfg.IdleTimeout))
	counter := &countingWriter{w: client}
	if err := resp.Write(counter); err != nil {
		return resp.StatusCode, counter.n, "client write failed"
	}
	return resp.StatusCode, counter.n, ""
}

// pipe copies both directions, including bytes already buffered by the
// request/response readers, with an idle timeout on each read.
func (p *browserEgressProxy) pipe(client net.Conn, clientReader *bufio.Reader, upstream net.Conn, upstreamReader *bufio.Reader) int64 {
	var total int64
	var mu sync.Mutex
	var wg sync.WaitGroup
	copyDir := func(dst net.Conn, src net.Conn, srcReader io.Reader) {
		defer wg.Done()
		buf := make([]byte, 32*1024)
		for {
			_ = src.SetReadDeadline(time.Now().Add(p.cfg.IdleTimeout))
			n, err := srcReader.Read(buf)
			if n > 0 {
				if _, werr := dst.Write(buf[:n]); werr != nil {
					break
				}
				mu.Lock()
				total += int64(n)
				mu.Unlock()
			}
			if err != nil {
				break
			}
		}
		if tcp, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = tcp.CloseWrite()
		} else {
			_ = dst.Close()
		}
	}
	wg.Add(2)
	go copyDir(upstream, client, clientReader)
	go copyDir(client, upstream, upstreamReader)
	wg.Wait()
	return total
}

func (p *browserEgressProxy) acquire(session string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conns[session] >= p.cfg.MaxConnsPerSession {
		return false
	}
	p.conns[session]++
	return true
}

func (p *browserEgressProxy) release(session string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.conns[session]--
	if p.conns[session] <= 0 {
		delete(p.conns, session)
	}
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.n += int64(n)
	return n, err
}

func writeProxyError(conn net.Conn, status int, reason string) {
	if status == 0 {
		status = http.StatusBadGateway
	}
	body := reason + "\n"
	_, _ = fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		status, http.StatusText(status), len(body), body)
}

// browserEgressLookup authorizes a source IP from Docker state: a running
// container on the isolated session network, labelled with a route by Hydra
// at creation. Positive and negative answers are cached briefly so a
// page load does not hit Docker per connection; a stopped container loses
// access within browserEgressCacheTTL.
func (dm *DevContainerManager) browserEgressLookup() browserEgressLookup {
	cache := &browserEgressCache{entries: map[netip.Addr]browserEgressCacheEntry{}}
	return func(ctx context.Context, ip netip.Addr) (*browserEgressIdentity, error) {
		if identity, ok := cache.get(ip); ok {
			return identity, nil
		}
		dockerClient, err := dm.getDockerClient("")
		if err != nil {
			return nil, err
		}
		defer dockerClient.Close()
		identities, err := listBrowserEgressIdentities(ctx, dockerClient)
		if err != nil {
			return nil, err
		}
		cache.replace(identities)
		identity, _ := cache.get(ip)
		return identity, nil
	}
}

const browserEgressCacheTTL = 5 * time.Second

type browserEgressCacheEntry struct {
	identity *browserEgressIdentity
	expires  time.Time
}

type browserEgressCache struct {
	mu       sync.Mutex
	entries  map[netip.Addr]browserEgressCacheEntry
	loadedAt time.Time
}

// get returns (identity, true) when the cache is fresh; identity is nil for
// an IP that is fresh-known to be unauthorized.
func (c *browserEgressCache) get(ip netip.Addr) (*browserEgressIdentity, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.loadedAt) > browserEgressCacheTTL {
		return nil, false
	}
	return c.entries[ip].identity, true
}

func (c *browserEgressCache) replace(identities map[netip.Addr]*browserEgressIdentity) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[netip.Addr]browserEgressCacheEntry, len(identities))
	for ip, identity := range identities {
		c.entries[ip] = browserEgressCacheEntry{identity: identity}
	}
	c.loadedAt = time.Now()
}

func listBrowserEgressIdentities(ctx context.Context, dockerClient *client.Client) (map[netip.Addr]*browserEgressIdentity, error) {
	containers, err := dockerClient.ContainerList(ctx, container.ListOptions{
		Filters: filters.NewArgs(filters.Arg("label", containerBrowserEgressLabel)),
	})
	if err != nil {
		return nil, fmt.Errorf("list browser egress containers: %w", err)
	}
	out := map[netip.Addr]*browserEgressIdentity{}
	for _, c := range containers {
		route := c.Labels[containerBrowserEgressLabel]
		if c.NetworkSettings == nil || !browseregress.ValidRouteName(route) {
			continue
		}
		network, ok := c.NetworkSettings.Networks[SandboxNetworkName]
		if !ok || network == nil {
			continue
		}
		ip, err := netip.ParseAddr(network.IPAddress)
		if err != nil {
			continue
		}
		out[ip] = &browserEgressIdentity{
			SessionID: c.Labels[containerSessionIDLabel],
			Route:     route,
			MAC:       network.MacAddress,
		}
	}
	return out, nil
}

// procNetARPNeighbour reads the IPv4 neighbour table. Hydra has just
// completed a TCP handshake with ip, so its entry is present.
func procNetARPNeighbour(ip netip.Addr) (string, error) {
	raw, err := os.ReadFile("/proc/net/arp")
	if err != nil {
		return "", err
	}
	return parseProcNetARP(string(raw), ip)
}

func parseProcNetARP(table string, ip netip.Addr) (string, error) {
	for _, line := range strings.Split(table, "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		if fields[0] != ip.String() {
			continue
		}
		flags, err := strconv.ParseUint(strings.TrimPrefix(fields[2], "0x"), 16, 32)
		if err != nil || flags&0x2 == 0 { // ATF_COM: entry is complete
			continue
		}
		return fields[3], nil
	}
	return "", fmt.Errorf("no neighbour entry for %s", ip)
}
