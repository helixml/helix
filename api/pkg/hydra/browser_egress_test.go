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

func shedLookup(identity *browserEgressIdentity) browserEgressLookup {
	return func(_ context.Context, ip netip.Addr) (*browserEgressIdentity, error) {
		if ip == netip.MustParseAddr("127.0.0.1") {
			return identity, nil
		}
		return nil, nil
	}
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
	h := startProxy(t, BrowserEgressConfig{RelayAddr: squid.listener.Addr().String(), RelayAuth: "code:s3cret"},
		shedLookup(&browserEgressIdentity{SessionID: "ses_shed", MAC: "02:42:c0:00:02:05"}), sameMAC("02:42:C0:00:02:05"))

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
	h := startProxy(t, BrowserEgressConfig{RelayAddr: squid.listener.Addr().String(), RelayAuth: "code:s3cret"},
		shedLookup(&browserEgressIdentity{SessionID: "ses_shed"}), nil)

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
// no shed label, so their IP has no identity.
func TestBrowserEgressRejectsUnauthorizedSourceWithoutDialing(t *testing.T) {
	squid := startFakeSquid(t, http.StatusOK)
	h := startProxy(t, BrowserEgressConfig{RelayAddr: squid.listener.Addr().String()}, shedLookup(nil), nil)
	resp, _, _ := send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	require.Empty(t, squid.requests())
}

func TestBrowserEgressRejectsSpoofedSourceMAC(t *testing.T) {
	squid := startFakeSquid(t, http.StatusOK)
	h := startProxy(t, BrowserEgressConfig{RelayAddr: squid.listener.Addr().String()},
		shedLookup(&browserEgressIdentity{SessionID: "ses_shed", MAC: "02:42:c0:00:02:05"}), sameMAC("02:42:c0:00:02:99"))
	resp, _, _ := send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	require.Empty(t, squid.requests())

	h = startProxy(t, BrowserEgressConfig{RelayAddr: squid.listener.Addr().String()},
		shedLookup(&browserEgressIdentity{SessionID: "ses_shed", MAC: "02:42:c0:00:02:05"}),
		func(netip.Addr) (string, error) { return "", errors.New("no entry") })
	resp, _, _ = send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	require.Empty(t, squid.requests())
}

func TestBrowserEgressRejectsNonWebAndInternalTargets(t *testing.T) {
	squid := startFakeSquid(t, http.StatusOK)
	h := startProxy(t, BrowserEgressConfig{RelayAddr: squid.listener.Addr().String()},
		shedLookup(&browserEgressIdentity{SessionID: "ses_shed"}), nil)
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

// A shed failure is a browser-visible proxy error, never a direct fallback.
func TestBrowserEgressFailsVisiblyWhenShedPathIsDown(t *testing.T) {
	identity := shedLookup(&browserEgressIdentity{SessionID: "ses_shed"})

	h := startProxy(t, BrowserEgressConfig{}, identity, nil)
	resp, _, _ := send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusBadGateway, resp.StatusCode)

	dead, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	deadAddr := dead.Addr().String()
	require.NoError(t, dead.Close())
	h = startProxy(t, BrowserEgressConfig{RelayAddr: deadAddr, DialTimeout: time.Second}, identity, nil)
	resp, _, _ = send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusBadGateway, resp.StatusCode)

	refusing := startFakeSquid(t, http.StatusForbidden)
	h = startProxy(t, BrowserEgressConfig{RelayAddr: refusing.listener.Addr().String()}, identity, nil)
	resp, _, _ = send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
}

func TestBrowserEgressCapsConnectionsPerSession(t *testing.T) {
	squid := startFakeSquid(t, http.StatusOK)
	h := startProxy(t, BrowserEgressConfig{RelayAddr: squid.listener.Addr().String(), MaxConnsPerSession: 1},
		shedLookup(&browserEgressIdentity{SessionID: "ses_shed"}), nil)
	first, _, _ := send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusOK, first.StatusCode)
	second, _, _ := send(t, h.addr, connectReq("www.cloudflare.com:443"))
	require.Equal(t, http.StatusTooManyRequests, second.StatusCode)
}

func TestBrowserEgressProbeIdentityIsLimitedToItsTarget(t *testing.T) {
	p := newBrowserEgressProxy(BrowserEgressConfig{}, shedLookup(nil), nil)
	identity, _, _ := p.authorize(context.Background(), &net.TCPAddr{IP: net.ParseIP(SandboxNetworkGateway), Port: 4000})
	require.NotNil(t, identity)
	require.True(t, identity.Probe)

	squid := startFakeSquid(t, http.StatusOK)
	h := startProxy(t, BrowserEgressConfig{RelayAddr: squid.listener.Addr().String()}, shedLookup(nil), nil)
	h.proxy.probeIP = netip.MustParseAddr("127.0.0.1")
	resp, _, _ := send(t, h.addr, connectReq("www.linkedin.com:443"))
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	resp, _, _ = send(t, h.addr, connectReq(browserEgressProbeTarget))
	require.Equal(t, http.StatusOK, resp.StatusCode)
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
	require.Equal(t, "direct", get(dm.buildEnv(&CreateDevContainerRequest{Env: []string{"HELIX_BROWSER_EGRESS=shed"}})))
	require.Equal(t, "shed", get(dm.buildEnv(&CreateDevContainerRequest{BrowserEgress: "shed"})))
	require.Equal(t, "direct", get(dm.buildEnv(&CreateDevContainerRequest{BrowserEgress: "shed", GoldenBuild: true})))
	for _, kv := range dm.buildEnv(&CreateDevContainerRequest{BrowserEgress: "shed"}) {
		key, _, _ := strings.Cut(kv, "=")
		require.NotContains(t, []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY", "all_proxy"}, key)
	}
}
