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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeSquid accepts CONNECT/absolute-URI requests like the node01 proxy,
// records what it saw, and echoes tunnel bytes.
type fakeSquid struct {
	listener net.Listener
	mu       sync.Mutex
	seen     []*http.Request
	status   int
}

func startFakeSquid(t *testing.T, status int) *fakeSquid {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	f := &fakeSquid{listener: l, status: status}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go f.handle(conn)
		}
	}()
	return f
}

func (f *fakeSquid) handle(conn net.Conn) {
	defer conn.Close()
	r := bufio.NewReader(conn)
	req, err := http.ReadRequest(r)
	if err != nil {
		return
	}
	f.mu.Lock()
	f.seen = append(f.seen, req)
	f.mu.Unlock()
	if f.status != http.StatusOK {
		fmt.Fprintf(conn, "HTTP/1.1 %d Denied\r\nContent-Length: 0\r\n\r\n", f.status)
		return
	}
	if req.Method == http.MethodConnect {
		fmt.Fprint(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
		_, _ = io.Copy(conn, r) // echo
		return
	}
	body := "hello from " + req.URL.Host
	fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
}

func (f *fakeSquid) requests() []*http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*http.Request(nil), f.seen...)
}

type proxyHarness struct {
	addr  string
	proxy *browserEgressProxy
}

func startProxy(t *testing.T, cfg BrowserEgressConfig, lookup browserEgressLookup, neighbour neighbourMAC) *proxyHarness {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = l.Close() })
	p := newBrowserEgressProxy(cfg, lookup, neighbour)
	go p.serve(ctx, l)
	return &proxyHarness{addr: l.Addr().String(), proxy: p}
}

func routedLookup(identity *browserEgressIdentity) browserEgressLookup {
	return func(_ context.Context, ip netip.Addr) (*browserEgressIdentity, error) {
		if ip == netip.MustParseAddr("127.0.0.1") {
			return identity, nil
		}
		return nil, nil
	}
}

func ukProxyRoute(addr, auth string) map[string]BrowserEgressRelay {
	return map[string]BrowserEgressRelay{"uk-proxy": {Addr: addr, Auth: auth}}
}

func sameMAC(mac string) neighbourMAC {
	return func(netip.Addr) (string, error) { return mac, nil }
}

// send writes a raw proxy request and returns the response and the conn.
func send(t *testing.T, addr, raw string) (*http.Response, net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, err = io.WriteString(conn, raw)
	require.NoError(t, err)
	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, &http.Request{Method: strings.Fields(raw)[0]})
	require.NoError(t, err)
	return resp, conn, r
}

func connectReq(target string) string {
	return fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
}

func TestBrowserEgressTunnelsAuthorizedSessionWithRelayCredential(t *testing.T) {
	squid := startFakeSquid(t, http.StatusOK)
	h := startProxy(t, BrowserEgressConfig{Routes: ukProxyRoute(squid.listener.Addr().String(), "code:s3cret")},
		routedLookup(&browserEgressIdentity{SessionID: "ses_uk", Route: "uk-proxy", MAC: "02:42:c0:00:02:05"}), sameMAC("02:42:C0:00:02:05"))

	resp, conn, r := send(t, h.addr, connectReq("www.linkedin.com:443"))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_, err := io.WriteString(conn, "ping")
	require.NoError(t, err)
	buf := make([]byte, 4)
	_, err = io.ReadFull(r, buf)
	require.NoError(t, err)
	require.Equal(t, "ping", string(buf))

	seen := squid.requests()
	require.Len(t, seen, 1)
	require.Equal(t, "www.linkedin.com:443", seen[0].Host)
	require.Equal(t, "Basic "+base64.StdEncoding.EncodeToString([]byte("code:s3cret")), seen[0].Header.Get("Proxy-Authorization"))
}

func TestBrowserEgressForwardsPlainHTTPOnPort80(t *testing.T) {
	squid := startFakeSquid(t, http.StatusOK)
	h := startProxy(t, BrowserEgressConfig{Routes: ukProxyRoute(squid.listener.Addr().String(), "code:s3cret")},
		routedLookup(&browserEgressIdentity{SessionID: "ses_uk", Route: "uk-proxy"}), nil)

	resp, _, _ := send(t, h.addr, "GET http://example.com/login?next=x HTTP/1.1\r\nHost: example.com\r\nProxy-Authorization: Basic Zm9vOmJhcg==\r\n\r\n")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	body, _ := io.ReadAll(resp.Body)
	require.Equal(t, "hello from example.com", string(body))
	seen := squid.requests()
	require.Len(t, seen, 1)
	// The client's own Proxy-Authorization is replaced, never forwarded.
	require.Equal(t, "Basic "+base64.StdEncoding.EncodeToString([]byte("code:s3cret")), seen[0].Header.Get("Proxy-Authorization"))
}

// A direct task, another tenant's task and any ordinary sandbox client have
// no route label, so their IP has no identity.
func TestBrowserEgressRejectsUnauthorizedSourceWithoutDialing(t *testing.T) {
	squid := startFakeSquid(t, http.StatusOK)
	h := startProxy(t, BrowserEgressConfig{Routes: ukProxyRoute(squid.listener.Addr().String(), "")}, routedLookup(nil), nil)
	resp, _, _ := send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	require.Empty(t, squid.requests())
}

func TestBrowserEgressRejectsSpoofedSourceMAC(t *testing.T) {
	squid := startFakeSquid(t, http.StatusOK)
	h := startProxy(t, BrowserEgressConfig{Routes: ukProxyRoute(squid.listener.Addr().String(), "")},
		routedLookup(&browserEgressIdentity{SessionID: "ses_uk", Route: "uk-proxy", MAC: "02:42:c0:00:02:05"}), sameMAC("02:42:c0:00:02:99"))
	resp, _, _ := send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	require.Empty(t, squid.requests())

	h = startProxy(t, BrowserEgressConfig{Routes: ukProxyRoute(squid.listener.Addr().String(), "")},
		routedLookup(&browserEgressIdentity{SessionID: "ses_uk", Route: "uk-proxy", MAC: "02:42:c0:00:02:05"}),
		func(netip.Addr) (string, error) { return "", errors.New("no entry") })
	resp, _, _ = send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	require.Empty(t, squid.requests())
}

func TestBrowserEgressRejectsNonWebAndInternalTargets(t *testing.T) {
	squid := startFakeSquid(t, http.StatusOK)
	h := startProxy(t, BrowserEgressConfig{Routes: ukProxyRoute(squid.listener.Addr().String(), "")},
		routedLookup(&browserEgressIdentity{SessionID: "ses_uk", Route: "uk-proxy"}), nil)
	for _, raw := range []string{
		connectReq("www.cloudflare.com:22"),
		connectReq("192.168.0.29:443"),
		connectReq("100.100.100.100:443"),
		connectReq("169.254.169.254:443"),
		connectReq("[fd7a:115c:a1e0::1]:443"),
		connectReq("[::1]:443"),
		connectReq("localhost:443"),
		connectReq("helix-api.internal:443"),
		connectReq("node01:443"),
		"GET http://example.com:8080/ HTTP/1.1\r\nHost: example.com:8080\r\n\r\n",
		"GET http://10.0.0.1/ HTTP/1.1\r\nHost: 10.0.0.1\r\n\r\n",
	} {
		resp, _, _ := send(t, h.addr, raw)
		require.Contains(t, []int{http.StatusForbidden, http.StatusBadRequest}, resp.StatusCode, raw)
	}
	require.Empty(t, squid.requests())
}

// Each session reaches only its own route's relay with that route's
// credential; nothing a session sends can pick another route.
func TestBrowserEgressRoutesEachSessionToItsOwnRelay(t *testing.T) {
	ukRelay := startFakeSquid(t, http.StatusOK)
	usRelay := startFakeSquid(t, http.StatusOK)
	cfg := BrowserEgressConfig{Routes: map[string]BrowserEgressRelay{
		"uk-proxy": {Addr: ukRelay.listener.Addr().String(), Auth: "code:uk-secret"},
		"us-proxy": {Addr: usRelay.listener.Addr().String(), Auth: "code:us-proxy-secret"},
	}}
	h := startProxy(t, cfg, routedLookup(&browserEgressIdentity{SessionID: "ses_us", Route: "us-proxy"}), nil)
	resp, _, _ := send(t, h.addr, "CONNECT www.cloudflare.com:443 HTTP/1.1\r\nHost: www.cloudflare.com:443\r\n"+browserEgressProbeRouteHeader+": uk-proxy\r\n\r\n")
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Empty(t, ukRelay.requests(), "a session header must not select another route")
	seen := usRelay.requests()
	require.Len(t, seen, 1)
	require.Equal(t, "Basic "+base64.StdEncoding.EncodeToString([]byte("code:us-proxy-secret")), seen[0].Header.Get("Proxy-Authorization"))
	require.Empty(t, seen[0].Header.Get(browserEgressProbeRouteHeader))

	h = startProxy(t, cfg, routedLookup(&browserEgressIdentity{SessionID: "ses_uk", Route: "uk-proxy"}), nil)
	resp, _, _ = send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Len(t, ukRelay.requests(), 1)
	require.Len(t, usRelay.requests(), 1)

	// A route this runner has no relay for fails visibly and dials nothing.
	h = startProxy(t, cfg, routedLookup(&browserEgressIdentity{SessionID: "ses_eu", Route: "eu"}), nil)
	resp, _, _ = send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusBadGateway, resp.StatusCode)
	require.Len(t, ukRelay.requests(), 1)
	require.Len(t, usRelay.requests(), 1)
}

func TestParseBrowserEgressConfig(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "uk-proxy"), []byte("code:a\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "us-proxy"), []byte("code:b"), 0o600))

	cfg, err := parseBrowserEgressConfig(" uk-proxy=172.17.0.1:13140, us-proxy=172.17.0.1:13141 ", dir)
	require.NoError(t, err)
	require.Equal(t, map[string]BrowserEgressRelay{
		"uk-proxy": {Addr: "172.17.0.1:13140", Auth: "code:a"},
		"us-proxy": {Addr: "172.17.0.1:13141", Auth: "code:b"},
	}, cfg.Routes)
	require.Equal(t, []string{"uk-proxy", "us-proxy"}, cfg.RouteNames())

	cfg, err = parseBrowserEgressConfig("", "")
	require.NoError(t, err)
	require.Empty(t, cfg.Routes)

	for _, bad := range []string{
		"uk-proxy",             // no address
		"uk-proxy=no-port",     // not host:port
		"direct=127.0.0.1:1",   // reserved
		"UK-proxy=127.0.0.1:1", // uppercase
		"uk-proxy=127.0.0.1:1,uk-proxy=127.0.0.1:2",
		"eu=127.0.0.1:1", // no credential file in dir
	} {
		_, err := parseBrowserEgressConfig(bad, dir)
		require.Error(t, err, bad)
	}
}

// A route failure is a browser-visible proxy error, never a direct fallback.
func TestBrowserEgressFailsVisiblyWhenRouteIsDown(t *testing.T) {
	identity := routedLookup(&browserEgressIdentity{SessionID: "ses_uk", Route: "uk-proxy"})

	h := startProxy(t, BrowserEgressConfig{}, identity, nil)
	resp, _, _ := send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusBadGateway, resp.StatusCode)

	dead, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	deadAddr := dead.Addr().String()
	require.NoError(t, dead.Close())
	h = startProxy(t, BrowserEgressConfig{Routes: ukProxyRoute(deadAddr, ""), DialTimeout: time.Second}, identity, nil)
	resp, _, _ = send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusBadGateway, resp.StatusCode)

	refusing := startFakeSquid(t, http.StatusForbidden)
	h = startProxy(t, BrowserEgressConfig{Routes: ukProxyRoute(refusing.listener.Addr().String(), "")}, identity, nil)
	resp, _, _ = send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
}

func TestBrowserEgressCapsConnectionsPerSession(t *testing.T) {
	squid := startFakeSquid(t, http.StatusOK)
	h := startProxy(t, BrowserEgressConfig{Routes: ukProxyRoute(squid.listener.Addr().String(), ""), MaxConnsPerSession: 1},
		routedLookup(&browserEgressIdentity{SessionID: "ses_uk", Route: "uk-proxy"}), nil)
	first, _, _ := send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusOK, first.StatusCode)
	second, _, _ := send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusTooManyRequests, second.StatusCode)
}

func TestBrowserEgressProbeIdentityIsLimitedToItsTarget(t *testing.T) {
	p := newBrowserEgressProxy(BrowserEgressConfig{}, routedLookup(nil), nil)
	identity, _, _ := p.authorize(context.Background(), &net.TCPAddr{IP: net.ParseIP(SandboxNetworkGateway), Port: 4000})
	require.NotNil(t, identity)
	require.True(t, identity.Probe)

	squid := startFakeSquid(t, http.StatusOK)
	h := startProxy(t, BrowserEgressConfig{Routes: ukProxyRoute(squid.listener.Addr().String(), "")}, routedLookup(nil), nil)
	h.proxy.probeIP = netip.MustParseAddr("127.0.0.1")
	probeReq := func(target, route string) string {
		return fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n%s: %s\r\n\r\n", target, target, browserEgressProbeRouteHeader, route)
	}
	resp, _, _ := send(t, h.addr, probeReq("www.linkedin.com:443", "uk-proxy"))
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	resp, _, _ = send(t, h.addr, probeReq(browserEgressProbeTarget, "uk-proxy"))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	resp, _, _ = send(t, h.addr, probeReq(browserEgressProbeTarget, "us-proxy"))
	require.Equal(t, http.StatusBadGateway, resp.StatusCode, "the probe can only reach configured routes")
}

func TestParseProcNetARP(t *testing.T) {
	table := `IP address       HW type     Flags       HW address            Mask     Device
192.0.2.5        0x1         0x2         02:42:c0:00:02:05     *        helix0
192.0.2.6        0x1         0x0         00:00:00:00:00:00     *        helix0
`
	mac, err := parseProcNetARP(table, netip.MustParseAddr("192.0.2.5"))
	require.NoError(t, err)
	require.Equal(t, "02:42:c0:00:02:05", mac)
	_, err = parseProcNetARP(table, netip.MustParseAddr("192.0.2.6"))
	require.Error(t, err, "incomplete entries must not match")
	_, err = parseProcNetARP(table, netip.MustParseAddr("192.0.2.7"))
	require.Error(t, err)
}

// A project secret cannot choose the route, and golden builds never get it.
func TestBuildEnvBrowserEgressIsServerControlled(t *testing.T) {
	dm := &DevContainerManager{}
	get := func(env []string) string {
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, "HELIX_BROWSER_EGRESS="); ok {
				return v
			}
		}
		return "<unset>"
	}
	require.Equal(t, "direct", get(dm.buildEnv(&CreateDevContainerRequest{Env: []string{"HELIX_BROWSER_EGRESS=uk-proxy"}})))
	require.Equal(t, "uk-proxy", get(dm.buildEnv(&CreateDevContainerRequest{BrowserEgress: "uk-proxy"})))
	require.Equal(t, "us-proxy", get(dm.buildEnv(&CreateDevContainerRequest{BrowserEgress: "us-proxy"})))
	require.Equal(t, "direct", get(dm.buildEnv(&CreateDevContainerRequest{BrowserEgress: "uk-proxy", GoldenBuild: true})))
	require.Equal(t, "direct", get(dm.buildEnv(&CreateDevContainerRequest{BrowserEgress: "../uk-proxy"})))
	require.Equal(t, "direct", get(dm.buildEnv(&CreateDevContainerRequest{BrowserEgress: "direct"})))
	for _, kv := range dm.buildEnv(&CreateDevContainerRequest{BrowserEgress: "uk-proxy"}) {
		key, _, _ := strings.Cut(kv, "=")
		require.NotContains(t, []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY", "all_proxy"}, key)
	}
}
