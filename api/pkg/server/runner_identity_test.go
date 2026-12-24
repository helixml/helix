package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/gorilla/websocket"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/connman"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
)

const (
	testSharedRunnerToken = "shared-runner-token-value"
	// testHost1Token is a per-runner token bound to "host1".
	testHost1Token = types.RunnerTokenPrefix + "host1-secret-0123456789abcdefghijklmnopqrstuv"
	// testHost2Token is a per-runner token bound to "host2".
	testHost2Token = types.RunnerTokenPrefix + "host2-secret-0123456789abcdefghijklmnopqrstuv"
	// testRevokedToken is a per-runner token that has been revoked.
	testRevokedToken = types.RunnerTokenPrefix + "revoked-secret-0123456789abcdefghijklmnopqrst"
)

// runnerAuthFixture serves the runner-facing routes behind the real auth
// middleware, the way registerRoutes wires them.
type runnerAuthFixture struct {
	store     *store.MockStore
	apiServer *HelixAPIServer
	connman   *connman.ConnectionManager
	srv       *httptest.Server
}

func newRunnerAuthFixtureWithConfig(t *testing.T, cfg *config.ServerConfig) *runnerAuthFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	st.EXPECT().GetActiveRunnerTokenByHash(gomock.Any(), types.HashRunnerToken(testHost1Token)).
		Return(&types.RunnerToken{ID: "rtok_1", RunnerID: "host1"}, nil).AnyTimes()
	st.EXPECT().GetActiveRunnerTokenByHash(gomock.Any(), types.HashRunnerToken(testHost2Token)).
		Return(&types.RunnerToken{ID: "rtok_2", RunnerID: "host2"}, nil).AnyTimes()
	st.EXPECT().GetActiveRunnerTokenByHash(gomock.Any(), types.HashRunnerToken(testRevokedToken)).
		Return(nil, store.ErrNotFound).AnyTimes()
	// RevDial host registrations auto-register the sandbox row.
	st.EXPECT().ListSandboxInstances(gomock.Any()).Return(nil, nil).AnyTimes()
	st.EXPECT().RegisterSandboxInstance(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()

	cfg.WebServer.RunnerToken = testSharedRunnerToken

	cm := connman.New()
	t.Cleanup(cm.Stop)
	apiServer := &HelixAPIServer{Cfg: cfg, Store: st, connman: cm}
	apiServer.authMiddleware = newAuthMiddleware(nil, nil, st, authMiddlewareConfig{runnerToken: testSharedRunnerToken}, cfg, nil)

	router := mux.NewRouter()
	sub := router.PathPrefix(APIPrefix).Subrouter()
	sub.Use(apiServer.authMiddleware.extractMiddleware)
	authRouter := sub.MatcherFunc(matchAllRoutes).Subrouter()
	authRouter.Use(requireUser)
	runnerRouter := sub.MatcherFunc(matchAllRoutes).Subrouter()
	runnerRouter.Use(requireRunner)
	adminOrRunnerRouter := sub.MatcherFunc(matchAllRoutes).Subrouter()
	adminOrRunnerRouter.Use(requireAdminOrRunner)
	userOrRunnerRouter := sub.MatcherFunc(matchAllRoutes).Subrouter()
	userOrRunnerRouter.Use(requireUserOrRunner)

	userOrRunnerRouter.Handle("/revdial", apiServer.handleRevDial()).Methods(http.MethodGet)
	apiServer.registerSandboxRegistryRoutes(authRouter, runnerRouter, adminOrRunnerRouter, userOrRunnerRouter)
	runnerRouter.HandleFunc("/runner/{runner_id}/assignment", apiServer.getRunnerAssignment).Methods(http.MethodGet)
	runnerRouter.HandleFunc("/runner/profiles/{id}", apiServer.getRunnerProfile).Methods(http.MethodGet)
	apiServer.startRunnerWebSocketServer(context.Background(), router.PathPrefix(APIPrefix).Subrouter(), "/ws/runner")
	apiServer.startExternalAgentRunnerWebSocketServer(router.PathPrefix(APIPrefix).Subrouter(), "/ws/external-agent-runner")

	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	return &runnerAuthFixture{store: st, apiServer: apiServer, connman: cm, srv: srv}
}

func newRunnerAuthFixture(t *testing.T, requirePerHost bool) *runnerAuthFixture {
	t.Helper()
	cfg := &config.ServerConfig{}
	cfg.WebServer.RunnerRequirePerHostTokens = requirePerHost
	return newRunnerAuthFixtureWithConfig(t, cfg)
}

// dialRevDial opens a RevDial control connection with a bearer token and
// returns the HTTP status of the upgrade.
func (f *runnerAuthFixture) dialRevDial(t *testing.T, token, runnerID string) int {
	t.Helper()
	url := "ws" + strings.TrimPrefix(f.srv.URL, "http") + "/api/v1/revdial?runnerid=" + runnerID
	header := http.Header{"Authorization": []string{"Bearer " + token}}
	conn, resp, err := websocket.DefaultDialer.Dial(url, header)
	if err != nil {
		if resp == nil {
			t.Fatalf("dial %s: %v", runnerID, err)
		}
		return resp.StatusCode
	}
	t.Cleanup(func() { conn.Close() })
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
	return resp.StatusCode
}

func (f *runnerAuthFixture) do(t *testing.T, method, path, token string, body any) *http.Response {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		bts, err := json.Marshal(body)
		require.NoError(t, err)
		reader = bytes.NewReader(bts)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, f.srv.URL+path, reader)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	return resp
}

func (f *runnerAuthFixture) registered(id string) bool {
	for _, key := range f.connman.List() {
		if key == id {
			return true
		}
	}
	return false
}

// captureLog redirects the global logger for the rest of the test.
func captureLog(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	previous := log.Logger
	log.Logger = zerolog.New(buf)
	t.Cleanup(func() { log.Logger = previous })
	return buf
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestRunnerIDsMatch(t *testing.T) {
	for _, tc := range []struct {
		bound, presented string
		want             bool
	}{
		{"host1", "host1", true},
		{"host1", "hydra-host1", true},
		{"host1", "sandbox-host1", true},
		{"hydra-host1", "host1", true},
		{"host1", "host2", false},
		{"host1", "hydra-host2", false},
		{"host1", "hydra-sandbox-host1", false},
		{"host1", "desktop-host1", false},
		{"host1", "", false},
		{"", "host1", false},
	} {
		if got := types.RunnerIDsMatch(tc.bound, tc.presented); got != tc.want {
			t.Errorf("RunnerIDsMatch(%q, %q) = %v, want %v", tc.bound, tc.presented, got, tc.want)
		}
	}
}

func TestRunnerUserFromToken(t *testing.T) {
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	st.EXPECT().GetActiveRunnerTokenByHash(gomock.Any(), types.HashRunnerToken(testHost1Token)).
		Return(&types.RunnerToken{ID: "rtok_1", RunnerID: "host1"}, nil)
	st.EXPECT().GetActiveRunnerTokenByHash(gomock.Any(), types.HashRunnerToken(testRevokedToken)).
		Return(nil, store.ErrNotFound)
	ctx := context.Background()

	shared, ok, err := runnerUserFromToken(ctx, st, testSharedRunnerToken, testSharedRunnerToken)
	require.NoError(t, err)
	require.True(t, ok)
	require.True(t, isRunner(shared))
	require.Empty(t, shared.RunnerID, "the shared token names no runner")

	bound, ok, err := runnerUserFromToken(ctx, st, testSharedRunnerToken, testHost1Token)
	require.NoError(t, err)
	require.True(t, ok)
	require.True(t, isRunner(bound))
	require.Equal(t, "host1", bound.RunnerID)

	_, ok, err = runnerUserFromToken(ctx, st, testSharedRunnerToken, testRevokedToken)
	require.True(t, ok)
	require.ErrorIs(t, err, errRunnerTokenInvalid)

	// Anything else is not a runner credential (the store is not consulted).
	_, ok, err = runnerUserFromToken(ctx, st, testSharedRunnerToken, types.APIKeyPrefix+"user-key")
	require.NoError(t, err)
	require.False(t, ok)

	// An unset shared token never matches an empty or any other token.
	_, ok, _ = runnerUserFromToken(ctx, st, "", "")
	require.False(t, ok)
}

func TestRunnerToken_RevDialRegistrationBinding(t *testing.T) {
	f := newRunnerAuthFixture(t, false)

	require.Equal(t, http.StatusSwitchingProtocols, f.dialRevDial(t, testHost1Token, "hydra-host1"))
	require.Equal(t, http.StatusSwitchingProtocols, f.dialRevDial(t, testHost1Token, "sandbox-host1"))
	waitFor(t, func() bool { return f.registered("hydra-host1") && f.registered("sandbox-host1") })

	require.Equal(t, http.StatusForbidden, f.dialRevDial(t, testHost1Token, "hydra-host2"))
	require.Equal(t, http.StatusForbidden, f.dialRevDial(t, testHost1Token, "sandbox-host2"))
	require.Equal(t, http.StatusForbidden, f.dialRevDial(t, testHost1Token, "desktop-ses_host1"))
	require.False(t, f.registered("hydra-host2"))
	require.False(t, f.registered("sandbox-host2"))

	require.Equal(t, http.StatusUnauthorized, f.dialRevDial(t, testRevokedToken, "hydra-host1"))
}

// With the switch off, the shared token still registers any host tunnel, and
// each runner id is warned about once.
func TestRunnerToken_SharedTokenAllowedWithDeprecationWarning(t *testing.T) {
	buf := captureLog(t)
	f := newRunnerAuthFixture(t, false)

	require.Equal(t, http.StatusSwitchingProtocols, f.dialRevDial(t, testSharedRunnerToken, "hydra-host1"))
	require.Equal(t, http.StatusSwitchingProtocols, f.dialRevDial(t, testSharedRunnerToken, "hydra-host1"))
	require.Equal(t, http.StatusSwitchingProtocols, f.dialRevDial(t, testSharedRunnerToken, "hydra-host2"))
	waitFor(t, func() bool { return f.registered("hydra-host1") && f.registered("hydra-host2") })

	resp := f.do(t, http.MethodPost, "/api/v1/sandboxes/register", testSharedRunnerToken, types.SandboxInstance{ID: "host1"})
	require.Equal(t, http.StatusOK, resp.StatusCode)

	warnings := strings.Count(buf.String(), "is using the shared RUNNER_TOKEN")
	require.Equal(t, 2, warnings, "one deprecation warning per runner (host1, host2):\n%s", buf.String())
	require.NotContains(t, buf.String(), testSharedRunnerToken)
}

func TestRunnerToken_SharedTokenRefusedWhenPerHostRequired(t *testing.T) {
	f := newRunnerAuthFixture(t, true)

	require.Equal(t, http.StatusForbidden, f.dialRevDial(t, testSharedRunnerToken, "hydra-host1"))
	require.False(t, f.registered("hydra-host1"))
	require.Equal(t, http.StatusForbidden,
		f.do(t, http.MethodPost, "/api/v1/sandboxes/register", testSharedRunnerToken, types.SandboxInstance{ID: "host1"}).StatusCode)
	require.Equal(t, http.StatusForbidden,
		f.do(t, http.MethodGet, "/api/v1/runner/host1/assignment", testSharedRunnerToken, nil).StatusCode)
	require.Equal(t, http.StatusForbidden,
		f.do(t, http.MethodGet, "/api/v1/runner/profiles/p1", testSharedRunnerToken, nil).StatusCode)

	// The per-runner token keeps working.
	require.Equal(t, http.StatusSwitchingProtocols, f.dialRevDial(t, testHost1Token, "hydra-host1"))

	// The shared token is still a runner credential for routes that are not
	// about one runner.
	f.store.EXPECT().ListSandboxInstances(gomock.Any()).Return(nil, nil).AnyTimes()
	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/v1/sandboxes", testSharedRunnerToken, nil).StatusCode)
}

// The sandbox registry and runner assignment routes act on the caller's own
// runner id only. A refused request must not reach the store.
func TestRunnerToken_RunnerScopedRoutesBinding(t *testing.T) {
	f := newRunnerAuthFixture(t, false)

	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"register another sandbox", http.MethodPost, "/api/v1/sandboxes/register", types.SandboxInstance{ID: "host2"}},
		{"heartbeat for another sandbox", http.MethodPost, "/api/v1/sandboxes/host2/heartbeat", types.SandboxHeartbeatRequest{}},
		{"deregister another sandbox", http.MethodDelete, "/api/v1/sandboxes/host2", nil},
		{"another sandbox's disk history", http.MethodGet, "/api/v1/sandboxes/host2/disk-history", nil},
		{"another runner's assignment", http.MethodGet, "/api/v1/runner/host2/assignment", nil},
		{"another host's container blkio", http.MethodGet, "/api/v1/sandboxes/host2/containers/ses_1/blkio", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := f.do(t, tc.method, tc.path, testHost1Token, tc.body)
			require.Equal(t, http.StatusForbidden, resp.StatusCode)
		})
	}

	// Its own runner id works.
	resp := f.do(t, http.MethodPost, "/api/v1/sandboxes/register", testHost1Token, types.SandboxInstance{ID: "host1"})
	require.Equal(t, http.StatusOK, resp.StatusCode)
	f.store.EXPECT().GetRunnerAssignment(gomock.Any(), "host1").Return(&types.RunnerAssignment{RunnerID: "host1", ProfileID: "p1"}, nil).AnyTimes()
	require.Equal(t, http.StatusOK, f.do(t, http.MethodGet, "/api/v1/runner/host1/assignment", testHost1Token, nil).StatusCode)

	// A profile other than the one assigned to host1 is refused.
	require.Equal(t, http.StatusForbidden, f.do(t, http.MethodGet, "/api/v1/runner/profiles/p2", testHost1Token, nil).StatusCode)

	// A revoked token is not a credential at all.
	require.Equal(t, http.StatusUnauthorized,
		f.do(t, http.MethodPost, "/api/v1/sandboxes/register", testRevokedToken, types.SandboxInstance{ID: "host1"}).StatusCode)
}

func TestRunnerToken_RunnerWebSocketBinding(t *testing.T) {
	f := newRunnerAuthFixture(t, false)
	dial := func(token, runnerID string) int {
		url := "ws" + strings.TrimPrefix(f.srv.URL, "http") + "/api/v1/ws/runner?runnerid=" + runnerID
		conn, resp, err := websocket.DefaultDialer.Dial(url, http.Header{"Authorization": []string{"Bearer " + token}})
		if err != nil {
			require.NotNil(t, resp, err)
			return resp.StatusCode
		}
		conn.Close()
		return resp.StatusCode
	}
	require.Equal(t, http.StatusForbidden, dial(testHost1Token, "host2"))
	require.Equal(t, http.StatusUnauthorized, dial(testRevokedToken, "host1"))
	require.Equal(t, http.StatusSwitchingProtocols, dial(testHost1Token, "host1"))
}

func TestRunnerToken_ExternalAgentRunnerWebSocketBinding(t *testing.T) {
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	st.EXPECT().GetActiveRunnerTokenByHash(gomock.Any(), types.HashRunnerToken(testHost1Token)).
		Return(&types.RunnerToken{ID: "rtok_1", RunnerID: "host1"}, nil).AnyTimes()
	st.EXPECT().GetActiveRunnerTokenByHash(gomock.Any(), types.HashRunnerToken(testRevokedToken)).
		Return(nil, store.ErrNotFound).AnyTimes()
	cfg := &config.ServerConfig{}
	cfg.WebServer.RunnerToken = testSharedRunnerToken
	server := &HelixAPIServer{Cfg: cfg, Store: st}
	router := mux.NewRouter()
	server.startExternalAgentRunnerWebSocketServer(router, "/ws/external-agent-runner")

	status := func(runnerID, token string) int {
		req := httptest.NewRequest(http.MethodGet, "/ws/external-agent-runner?runnerid="+runnerID+"&access_token="+token, nil)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr.Code
	}
	require.Equal(t, http.StatusForbidden, status("host2", testHost1Token))
	require.Equal(t, http.StatusUnauthorized, status("host1", testRevokedToken))

	cfg.WebServer.RunnerRequirePerHostTokens = true
	require.Equal(t, http.StatusForbidden, status("host1", testSharedRunnerToken))
}

func TestRunnerNATSProxy_NotRegisteredWhenPerHostTokensRequired(t *testing.T) {
	apiServer := &HelixAPIServer{Cfg: &config.ServerConfig{}}
	apiServer.Cfg.WebServer.RunnerNATSProxyEnabled = true
	apiServer.Cfg.WebServer.RunnerRequirePerHostTokens = true
	router := mux.NewRouter()
	apiServer.registerRunnerNATSProxy(router)
	var match mux.RouteMatch
	require.False(t, router.Match(httptest.NewRequest(http.MethodGet, "/runner/any-runner/ws", nil), &match),
		"the NATS proxy only accepts the shared token, so it stays off once hosts must use per-runner tokens")
}

// A store failure while checking a per-runner token is logged, and the client
// sees only the generic invalid-token error.
func TestRunnerUserFromToken_StoreErrorIsNotShownToClient(t *testing.T) {
	buf := captureLog(t)
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	st.EXPECT().GetActiveRunnerTokenByHash(gomock.Any(), gomock.Any()).
		Return(nil, errors.New("pq: connection refused to db-internal-7")).AnyTimes()

	_, ok, err := runnerUserFromToken(context.Background(), st, testSharedRunnerToken, testHost1Token)
	require.True(t, ok)
	require.ErrorIs(t, err, errRunnerTokenInvalid)
	require.Contains(t, buf.String(), "db-internal-7", "the cause is logged")

	am := newAuthMiddleware(nil, nil, st, authMiddlewareConfig{runnerToken: testSharedRunnerToken}, &config.ServerConfig{}, nil)
	h := am.extractMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sandboxes", nil)
	req.Header.Set("Authorization", "Bearer "+testHost1Token)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	require.Equal(t, http.StatusUnauthorized, rr.Code)
	require.NotContains(t, rr.Body.String(), "db-internal-7")
	require.Contains(t, rr.Body.String(), errRunnerTokenInvalid.Error())
}

// Runner ids in the deprecation warning come from the caller: malformed ids
// are not recorded, and the set stops growing at its cap.
func TestWarnSharedRunnerToken_BoundedAndValidated(t *testing.T) {
	buf := captureLog(t)
	apiServer := &HelixAPIServer{}

	for _, bad := range []string{"", "../x", "a/b", strings.Repeat("a", 129), "-x", ".hidden"} {
		apiServer.warnSharedRunnerToken(bad)
	}
	require.Zero(t, apiServer.sharedRunnerTokenWarnCount.Load())
	require.Empty(t, buf.String())

	for i := 0; i < maxSharedRunnerTokenWarnings+100; i++ {
		apiServer.warnSharedRunnerToken(fmt.Sprintf("hydra-host%d", i))
	}
	// Repeats of a recorded id are not counted again.
	apiServer.warnSharedRunnerToken("hydra-host0")
	apiServer.warnSharedRunnerToken("sandbox-host0")

	require.EqualValues(t, maxSharedRunnerTokenWarnings, apiServer.sharedRunnerTokenWarnCount.Load())
	recorded := 0
	apiServer.sharedRunnerTokenWarned.Range(func(_, _ any) bool { recorded++; return true })
	require.Equal(t, maxSharedRunnerTokenWarnings, recorded)
	require.Equal(t, maxSharedRunnerTokenWarnings, strings.Count(buf.String(), "is using the shared RUNNER_TOKEN"))
}

// Refusals are logged at most a burst per period, however many arrive.
func TestAuthorizeRunnerIdentity_RefusalWarningsRateLimited(t *testing.T) {
	previous := runnerRefusalSampler
	runnerRefusalSampler = &zerolog.BurstSampler{Burst: 20, Period: time.Hour}
	t.Cleanup(func() { runnerRefusalSampler = previous })
	buf := captureLog(t)

	apiServer := &HelixAPIServer{}
	user := &types.User{ID: "runner-system", TokenType: types.TokenTypeRunner, Token: testHost1Token, RunnerID: "host1"}
	for i := 0; i < 500; i++ {
		require.Error(t, apiServer.authorizeRunnerIdentity(user, fmt.Sprintf("hydra-other%d", i)))
	}
	require.Equal(t, 20, strings.Count(buf.String(), "per-runner token used for another runner"))
}

// Only a per-runner token for the session's own sandbox host reads its agent
// credentials or sandbox config. The shared token names no host and is
// refused, as is any token for another host or a session with no host.
func TestCanRunnerReadSession_OnlyOwnHostPerRunnerToken(t *testing.T) {
	shared := &types.User{ID: "runner-system", TokenType: types.TokenTypeRunner, Token: testSharedRunnerToken}
	bound := &types.User{ID: "runner-system", TokenType: types.TokenTypeRunner, Token: testHost1Token, RunnerID: "host1"}
	onHost1 := &types.Session{ID: "ses_1", Owner: "usr_A", SandboxID: "host1"}
	onHost1Tunnel := &types.Session{ID: "ses_4", Owner: "usr_A", SandboxID: "hydra-host1"}
	onHost2 := &types.Session{ID: "ses_2", Owner: "usr_B", SandboxID: "host2"}
	noHost := &types.Session{ID: "ses_3", Owner: "usr_B"}
	apiServer := &HelixAPIServer{}
	ctx := context.Background()

	for _, s := range []*types.Session{onHost1, onHost2, noHost} {
		require.False(t, canUseSessionAgentCredential(shared, s, s.Owner, types.OwnerTypeUser), s.ID)
		require.Error(t, apiServer.authorizeSessionSandboxConfig(ctx, shared, s), s.ID)
	}

	for _, s := range []*types.Session{onHost1, onHost1Tunnel} {
		require.True(t, canUseSessionAgentCredential(bound, s, "usr_A", types.OwnerTypeUser), s.ID)
		require.NoError(t, apiServer.authorizeSessionSandboxConfig(ctx, bound, s), s.ID)
	}
	for _, s := range []*types.Session{onHost2, noHost} {
		require.False(t, canUseSessionAgentCredential(bound, s, "usr_B", types.OwnerTypeUser), s.ID)
		require.Error(t, apiServer.authorizeSessionSandboxConfig(ctx, bound, s), s.ID)
	}
}

// Through the real handlers, for every verb: runner B's session is refused to
// runner A's per-runner token and to the shared token, before anything is
// decrypted or written. The strict mock store fails the test on any call
// other than the lookups declared here.
func TestSessionReadRoutes_CrossRunnerRefused(t *testing.T) {
	session := &types.Session{ID: "ses_2", Owner: "usr_B", OrganizationID: "org_B", SandboxID: "host2"}
	claudeBody := `{"accessToken":"a","refreshToken":"r"}`
	codexBody := `{"auth_mode":"chatgpt","tokens":{"id_token":"i","access_token":"a","refresh_token":"r","account_id":"acc"},"last_refresh":"2026-11-13T00:00:00Z"}`
	callers := map[string]types.User{
		"runner A per-runner token": {ID: "runner-system", TokenType: types.TokenTypeRunner, Token: testHost1Token, RunnerID: "host1"},
		"shared runner token":       {ID: "runner-system", TokenType: types.TokenTypeRunner, Token: testSharedRunnerToken},
	}
	routes := []struct {
		name    string
		method  string
		body    string
		handler func(*HelixAPIServer, *http.Request) (any, *system.HTTPError)
	}{
		{"GET claude-credentials", http.MethodGet, "", func(a *HelixAPIServer, r *http.Request) (any, *system.HTTPError) {
			return a.getSessionClaudeCredentials(nil, r)
		}},
		{"PUT claude-credentials", http.MethodPut, claudeBody, func(a *HelixAPIServer, r *http.Request) (any, *system.HTTPError) {
			return a.updateSessionClaudeCredentials(nil, r)
		}},
		{"GET codex-credentials", http.MethodGet, "", func(a *HelixAPIServer, r *http.Request) (any, *system.HTTPError) {
			return a.getSessionCodexCredentials(nil, r)
		}},
		{"PUT codex-credentials", http.MethodPut, codexBody, func(a *HelixAPIServer, r *http.Request) (any, *system.HTTPError) {
			return a.updateSessionCodexCredentials(nil, r)
		}},
		{"GET zed-config", http.MethodGet, "", func(a *HelixAPIServer, r *http.Request) (any, *system.HTTPError) {
			return a.getZedConfig(nil, r)
		}},
		{"POST zed-config/user", http.MethodPost, `{}`, func(a *HelixAPIServer, r *http.Request) (any, *system.HTTPError) {
			return a.updateZedUserSettings(nil, r)
		}},
	}
	for callerName, user := range callers {
		for _, route := range routes {
			t.Run(callerName+"/"+route.name, func(t *testing.T) {
				ctrl := gomock.NewController(t)
				st := store.NewMockStore(ctrl)
				st.EXPECT().GetSession(gomock.Any(), "ses_2").Return(session, nil)
				st.EXPECT().GetSessionClaudeSubscription(gomock.Any(), session).
					Return(&types.ClaudeSubscription{ID: "csub_1", OwnerID: "usr_B", OwnerType: types.OwnerTypeUser}, nil).AnyTimes()
				st.EXPECT().GetEffectiveCodexSubscription(gomock.Any(), "usr_B", "org_B").
					Return(&types.CodexSubscription{ID: "cxsub_1", OwnerID: "usr_B", OwnerType: types.OwnerTypeUser}, nil).AnyTimes()
				apiServer := &HelixAPIServer{Store: st}

				req := httptest.NewRequest(route.method, "/api/v1/sessions/ses_2", strings.NewReader(route.body))
				req = mux.SetURLVars(req.WithContext(setRequestUser(req.Context(), user)), map[string]string{"id": "ses_2"})
				resp, httpErr := route.handler(apiServer, req)
				require.NotNil(t, httpErr)
				require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
				require.Nil(t, resp)
			})
		}
	}
}

// dialRevDialConn opens a RevDial control connection and returns a channel
// closed when the server ends it.
func (f *runnerAuthFixture) dialRevDialConn(t *testing.T, token, runnerID string) <-chan struct{} {
	t.Helper()
	url := "ws" + strings.TrimPrefix(f.srv.URL, "http") + "/api/v1/revdial?runnerid=" + runnerID
	conn, _, err := websocket.DefaultDialer.Dial(url, http.Header{"Authorization": []string{"Bearer " + token}})
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
	return closed
}

// Revoking a per-runner token cuts the tunnels it registered at once; other
// hosts' tunnels, and a tunnel since re-registered with another credential,
// stay up.
func TestRevokeRunnerToken_ClosesItsLiveTunnels(t *testing.T) {
	f := newRunnerAuthFixture(t, false)
	f.store.EXPECT().RevokeRunnerToken(gomock.Any(), "rtok_1", "usr_admin").
		Return(&types.RunnerToken{ID: "rtok_1", RunnerID: "host1"}, nil).AnyTimes()

	hydra1 := f.dialRevDialConn(t, testHost1Token, "hydra-host1")
	sandbox1 := f.dialRevDialConn(t, testHost1Token, "sandbox-host1")
	other := f.dialRevDialConn(t, testSharedRunnerToken, "hydra-host2")
	waitFor(t, func() bool {
		return f.registered("hydra-host1") && f.registered("sandbox-host1") && f.registered("hydra-host2")
	})

	admin := runnerTokenAdminRouterFor(f.apiServer, testAdmin)
	require.Equal(t, http.StatusOK, serveJSON(admin, http.MethodDelete, "/admin/runner-tokens/rtok_1", nil).Code)

	for name, closed := range map[string]<-chan struct{}{"hydra-host1": hydra1, "sandbox-host1": sandbox1} {
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s tunnel was not closed on revoke", name)
		}
		require.False(t, f.registered(name), "%s is still dialable after revoke", name)
	}
	_, err := f.connman.Dial(context.Background(), "hydra-host1")
	require.ErrorIs(t, err, connman.ErrNoConnection)

	select {
	case <-other:
		t.Fatal("another host's tunnel was closed")
	default:
	}
	require.True(t, f.registered("hydra-host2"))
}

func TestRevokeRunnerToken_LeavesTunnelReRegisteredWithOtherCredential(t *testing.T) {
	f := newRunnerAuthFixture(t, false)
	f.store.EXPECT().RevokeRunnerToken(gomock.Any(), "rtok_1", "usr_admin").
		Return(&types.RunnerToken{ID: "rtok_1", RunnerID: "host1"}, nil)

	f.dialRevDialConn(t, testHost1Token, "hydra-host1")
	waitFor(t, func() bool { return f.registered("hydra-host1") })
	replacement := f.dialRevDialConn(t, testSharedRunnerToken, "hydra-host1")
	time.Sleep(100 * time.Millisecond) // let the displacement settle

	admin := runnerTokenAdminRouterFor(f.apiServer, testAdmin)
	require.Equal(t, http.StatusOK, serveJSON(admin, http.MethodDelete, "/admin/runner-tokens/rtok_1", nil).Code)

	time.Sleep(100 * time.Millisecond)
	select {
	case <-replacement:
		t.Fatal("revoke closed a tunnel registered with another credential")
	default:
	}
	require.True(t, f.registered("hydra-host1"))
}

// GET /sandboxes with a per-runner token lists only that host's row.
func TestListSandboxes_PerRunnerTokenSeesOnlyItsHost(t *testing.T) {
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	fleet := []*types.SandboxInstance{
		{ID: "host1", Hostname: "h1", IPAddress: "10.0.0.1"},
		{ID: "host2", Hostname: "h2", IPAddress: "10.0.0.2"},
	}
	st.EXPECT().ListSandboxInstances(gomock.Any()).Return(fleet, nil).AnyTimes()
	apiServer := &HelixAPIServer{Store: st}

	list := func(user types.User) []*types.SandboxInstance {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/sandboxes", nil)
		req = req.WithContext(setRequestUser(req.Context(), user))
		rr := httptest.NewRecorder()
		apiServer.listSandboxes(rr, req)
		require.Equal(t, http.StatusOK, rr.Code)
		var got []*types.SandboxInstance
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &got))
		return got
	}

	bound := list(types.User{ID: "runner-system", TokenType: types.TokenTypeRunner, Token: testHost1Token, RunnerID: "host1"})
	require.Len(t, bound, 1)
	require.Equal(t, "host1", bound[0].ID)

	require.Len(t, list(types.User{ID: "runner-system", TokenType: types.TokenTypeRunner, Token: testSharedRunnerToken}), 2)
	require.Len(t, list(testAdmin), 2)

	none := list(types.User{ID: "runner-system", TokenType: types.TokenTypeRunner, Token: testHost1Token, RunnerID: "host9"})
	require.Empty(t, none)
}

// Regression test for HXA-26-003: under default config.LoadServerConfig(),
// RUNNER_REQUIRE_PER_HOST_TOKENS is true, so the shared RUNNER_TOKEN is
// refused on every runner identity route (RevDial, sandbox register/heartbeat/
// deregister/disk-history/blkio, runner websockets, assignment/profile) and
// cannot displace a legitimate host's RevDial tunnel. Per-runner tokens work
// only for their bound host id, and revoking a token refuses new requests and
// closes its live tunnels immediately.
func TestRunnerToken_DefaultConfigRefusesSharedTokenAndPreventsDisplacement(t *testing.T) {
	original, wasSet := os.LookupEnv("RUNNER_REQUIRE_PER_HOST_TOKENS")
	t.Cleanup(func() {
		if wasSet {
			require.NoError(t, os.Setenv("RUNNER_REQUIRE_PER_HOST_TOKENS", original))
			return
		}
		require.NoError(t, os.Unsetenv("RUNNER_REQUIRE_PER_HOST_TOKENS"))
	})
	require.NoError(t, os.Unsetenv("RUNNER_REQUIRE_PER_HOST_TOKENS"))

	loadedCfg, err := config.LoadServerConfig()
	require.NoError(t, err)
	require.True(t, loadedCfg.WebServer.RunnerRequirePerHostTokens)

	f := newRunnerAuthFixtureWithConfig(t, &loadedCfg)
	f.store.EXPECT().UpdateSandboxHeartbeat(gomock.Any(), "host1", gomock.Any(), gomock.Any()).Return(nil)
	f.store.EXPECT().GetRunnerAssignment(gomock.Any(), "host1").
		Return(&types.RunnerAssignment{RunnerID: "host1", ProfileID: "p1"}, nil).AnyTimes()
	f.store.EXPECT().RevokeRunnerToken(gomock.Any(), "rtok_1", "usr_admin").
		Return(&types.RunnerToken{ID: "rtok_1", RunnerID: "host1"}, nil)

	// Legitimate host1 registers its live RevDial tunnels with its per-runner token.
	victimHydra := f.dialRevDialConn(t, testHost1Token, "hydra-host1")
	victimSandbox := f.dialRevDialConn(t, testHost1Token, "sandbox-host1")
	host2Hydra := f.dialRevDialConn(t, testHost2Token, "hydra-host2")
	waitFor(t, func() bool {
		return f.registered("hydra-host1") && f.registered("sandbox-host1") && f.registered("hydra-host2")
	})

	// Shared RUNNER_TOKEN cannot register or displace victim host's tunnels under default config.
	require.Equal(t, http.StatusForbidden, f.dialRevDial(t, testSharedRunnerToken, "hydra-host1"))
	require.Equal(t, http.StatusForbidden, f.dialRevDial(t, testSharedRunnerToken, "sandbox-host1"))
	require.Equal(t, http.StatusForbidden, f.dialRevDial(t, testSharedRunnerToken, "hydra-other"))
	require.False(t, f.registered("hydra-other"))

	// Host2's per-runner token also cannot displace host1's tunnels.
	require.Equal(t, http.StatusForbidden, f.dialRevDial(t, testHost2Token, "hydra-host1"))
	require.Equal(t, http.StatusForbidden, f.dialRevDial(t, testHost2Token, "sandbox-host1"))

	// Victim's live tunnel was NOT displaced.
	select {
	case <-victimHydra:
		t.Fatal("victim hydra-host1 tunnel was displaced")
	default:
	}

	// Shared RUNNER_TOKEN is refused on all runner identity HTTP/WS routes under default config.
	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"register", http.MethodPost, "/api/v1/sandboxes/register", types.SandboxInstance{ID: "host1"}},
		{"heartbeat", http.MethodPost, "/api/v1/sandboxes/host1/heartbeat", types.SandboxHeartbeatRequest{}},
		{"deregister", http.MethodDelete, "/api/v1/sandboxes/host1", nil},
		{"disk-history", http.MethodGet, "/api/v1/sandboxes/host1/disk-history", nil},
		{"blkio", http.MethodGet, "/api/v1/sandboxes/host1/containers/ses_1/blkio", nil},
		{"assignment", http.MethodGet, "/api/v1/runner/host1/assignment", nil},
		{"profile", http.MethodGet, "/api/v1/runner/profiles/p1", nil},
		{"external-agent-runner ws", http.MethodGet, "/api/v1/ws/external-agent-runner?runnerid=host1&access_token=" + testSharedRunnerToken, nil},
	} {
		t.Run("shared/"+tc.name, func(t *testing.T) {
			resp := f.do(t, tc.method, tc.path, testSharedRunnerToken, tc.body)
			require.Equal(t, http.StatusForbidden, resp.StatusCode)
		})
	}
	runnerWSURL := "ws" + strings.TrimPrefix(f.srv.URL, "http") + "/api/v1/ws/runner?runnerid=host1"
	_, wsResp, wsErr := websocket.DefaultDialer.Dial(runnerWSURL, http.Header{"Authorization": []string{"Bearer " + testSharedRunnerToken}})
	require.Error(t, wsErr)
	require.NotNil(t, wsResp)
	require.Equal(t, http.StatusForbidden, wsResp.StatusCode)

	// Per-runner token works for its own bound id and is refused for other ids.
	require.Equal(t, http.StatusOK,
		f.do(t, http.MethodPost, "/api/v1/sandboxes/register", testHost1Token, types.SandboxInstance{ID: "host1"}).StatusCode)
	require.Equal(t, http.StatusOK,
		f.do(t, http.MethodPost, "/api/v1/sandboxes/host1/heartbeat", testHost1Token, types.SandboxHeartbeatRequest{}).StatusCode)
	require.Equal(t, http.StatusForbidden,
		f.do(t, http.MethodPost, "/api/v1/sandboxes/register", testHost1Token, types.SandboxInstance{ID: "host2"}).StatusCode)
	require.Equal(t, http.StatusForbidden,
		f.do(t, http.MethodPost, "/api/v1/sandboxes/host2/heartbeat", testHost1Token, types.SandboxHeartbeatRequest{}).StatusCode)

	// Revoked per-runner token is refused with 401.
	require.Equal(t, http.StatusUnauthorized, f.dialRevDial(t, testRevokedToken, "hydra-host1"))
	require.Equal(t, http.StatusUnauthorized,
		f.do(t, http.MethodPost, "/api/v1/sandboxes/register", testRevokedToken, types.SandboxInstance{ID: "host1"}).StatusCode)
	require.Equal(t, http.StatusUnauthorized,
		f.do(t, http.MethodPost, "/api/v1/sandboxes/host1/heartbeat", testRevokedToken, types.SandboxHeartbeatRequest{}).StatusCode)

	// Revoking host1's active token closes host1's live tunnels while leaving host2 intact.
	admin := runnerTokenAdminRouterFor(f.apiServer, testAdmin)
	require.Equal(t, http.StatusOK, serveJSON(admin, http.MethodDelete, "/admin/runner-tokens/rtok_1", nil).Code)
	for name, closed := range map[string]<-chan struct{}{"hydra-host1": victimHydra, "sandbox-host1": victimSandbox} {
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s tunnel was not closed on revoke", name)
		}
		require.False(t, f.registered(name))
	}
	select {
	case <-host2Hydra:
		t.Fatal("host2 tunnel was closed when revoking host1 token")
	default:
	}
	require.True(t, f.registered("hydra-host2"))
}

// Fail-closed guard: a server constructed without Cfg refuses the shared
// runner token on identity and profile routes.
func TestAuthorizeRunnerIdentity_NilConfigFailsClosed(t *testing.T) {
	apiServer := &HelixAPIServer{}
	shared := &types.User{ID: "runner-system", TokenType: types.TokenTypeRunner, Token: testSharedRunnerToken}
	require.ErrorIs(t, apiServer.authorizeRunnerIdentity(shared, "hydra-host1"), errSharedRunnerTokenRefused)
	require.ErrorIs(t, apiServer.authorizeRunnerProfileRead(context.Background(), shared, "p1"), errSharedRunnerTokenRefused)
}
