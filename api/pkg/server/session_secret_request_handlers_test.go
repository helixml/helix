package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type sessionSecretTestStore struct {
	*store.MockStore
	secrets *store.SessionSecretRequestPersistence
}

func (s *sessionSecretTestStore) CreateSessionSecretRequest(ctx context.Context, req *types.SessionSecretRequest) error {
	return s.secrets.CreateSessionSecretRequest(ctx, req)
}
func (s *sessionSecretTestStore) GetSessionSecretRequest(ctx context.Context, sessionID, id string) (*types.SessionSecretRequest, error) {
	return s.secrets.GetSessionSecretRequest(ctx, sessionID, id)
}
func (s *sessionSecretTestStore) ListSessionSecretRequests(ctx context.Context, sessionID string) ([]*types.SessionSecretRequest, error) {
	return s.secrets.ListSessionSecretRequests(ctx, sessionID)
}
func (s *sessionSecretTestStore) SubmitSessionSecretRequest(ctx context.Context, sessionID, id, encrypted string, now, valuesExpiresAt time.Time) (bool, error) {
	return s.secrets.SubmitSessionSecretRequest(ctx, sessionID, id, encrypted, now, valuesExpiresAt)
}
func (s *sessionSecretTestStore) RevertSessionSecretRequestSubmission(ctx context.Context, sessionID, id string, now time.Time) error {
	return s.secrets.RevertSessionSecretRequestSubmission(ctx, sessionID, id, now)
}
func (s *sessionSecretTestStore) TakeSessionSecretRequest(ctx context.Context, sessionID, id string, now time.Time, verify func(cipher string) error) (*types.SessionSecretRequest, string, error) {
	return s.secrets.TakeSessionSecretRequest(ctx, sessionID, id, now, verify)
}
func (s *sessionSecretTestStore) CancelSessionSecretRequest(ctx context.Context, sessionID, id string, now time.Time) (bool, error) {
	return s.secrets.CancelSessionSecretRequest(ctx, sessionID, id, now)
}
func (s *sessionSecretTestStore) ReapExpiredSessionSecretRequests(ctx context.Context, now time.Time) error {
	return s.secrets.ReapExpiredSessionSecretRequests(ctx, now)
}

type sessionSecretTestEnv struct {
	srv           *HelixAPIServer
	mcpBackend    *SecretsMCPBackend
	db            *gorm.DB
	queuedPrompts *[]*types.PromptHistoryEntry
	promptErr     *error
	sessionA      *types.Session
	ownerA        *types.User
	agentKeyA     *types.User
	ownerB        *types.User
}

func newSessionSecretTestEnv(t *testing.T) *sessionSecretTestEnv {
	t.Helper()
	t.Setenv("HELIX_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	store.ClearEphemeralSecretsForTesting()
	t.Cleanup(store.ClearEphemeralSecretsForTesting)

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.SessionSecretRequest{}))

	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	st := &sessionSecretTestStore{
		MockStore: mockStore,
		secrets:   store.NewSessionSecretRequestPersistence(db),
	}

	ownerA := &types.User{ID: "usr_a", Email: "alice@tenant-a.example", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
	ownerB := &types.User{ID: "usr_b", Email: "bob@tenant-b.example", Type: types.OwnerTypeUser, TokenType: types.TokenTypeOIDC}
	sessionA := &types.Session{
		ID:             "ses_tenant_a",
		Owner:          ownerA.ID,
		OrganizationID: "org_a",
		ProjectID:      "prj_a",
	}
	agentKeyA := &types.User{
		ID:             ownerA.ID,
		Email:          ownerA.Email,
		Type:           types.OwnerTypeUser,
		TokenType:      types.TokenTypeAPIKey,
		APIKeyType:     types.APIkeytypeAPI,
		SessionID:      sessionA.ID,
		OrganizationID: sessionA.OrganizationID,
	}

	mockStore.EXPECT().GetSession(gomock.Any(), sessionA.ID).Return(sessionA, nil).AnyTimes()
	mockStore.EXPECT().GetSession(gomock.Any(), "ses_other").Return(&types.Session{
		ID: "ses_other", Owner: ownerB.ID, OrganizationID: "org_b", ProjectID: "prj_b",
	}, nil).AnyTimes()
	mockStore.EXPECT().GetSession(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound).AnyTimes()
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).AnyTimes().DoAndReturn(
		func(_ context.Context, q *store.GetOrganizationMembershipQuery) (*types.OrganizationMembership, error) {
			if q != nil && q.OrganizationID == "org_a" && q.UserID == ownerA.ID {
				return &types.OrganizationMembership{
					OrganizationID: "org_a",
					UserID:         ownerA.ID,
					Role:           types.OrganizationRoleOwner,
				}, nil
			}
			return nil, store.ErrNotFound
		},
	)
	mockStore.EXPECT().GetProject(gomock.Any(), "prj_a").Return(&types.Project{
		ID: "prj_a", OrganizationID: "org_a",
	}, nil).AnyTimes()

	var queuedPrompts []*types.PromptHistoryEntry
	var promptErr error
	mockStore.EXPECT().ListSpecTasks(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
	mockStore.EXPECT().CreatePromptHistoryEntry(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, e *types.PromptHistoryEntry) error {
		if promptErr != nil {
			return promptErr
		}
		queuedPrompts = append(queuedPrompts, e)
		return nil
	}).AnyTimes()
	mockStore.EXPECT().ListPromptHistory(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
	mockStore.EXPECT().ListPromptHistoryBySession(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()

	srv := &HelixAPIServer{Store: st}
	mcpBackend := NewSecretsMCPBackend(st, srv, srv.authorizeUserToSession)
	return &sessionSecretTestEnv{
		srv:           srv,
		mcpBackend:    mcpBackend,
		db:            db,
		queuedPrompts: &queuedPrompts,
		promptErr:     &promptErr,
		sessionA:      sessionA,
		ownerA:        ownerA,
		agentKeyA:     agentKeyA,
		ownerB:        ownerB,
	}
}

func rawEncryptedColumn(t *testing.T, db *gorm.DB, id string) string {
	t.Helper()
	var val string
	require.NoError(t, db.Raw("SELECT values_encrypted FROM session_secret_requests WHERE id = ?", id).Scan(&val).Error)
	return val
}

func sessionSecretHTTPReq(method, path, body string, user *types.User, vars map[string]string) *http.Request {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	if user != nil {
		req = req.WithContext(setRequestUser(req.Context(), *user))
	}
	return mux.SetURLVars(req, vars)
}

func TestSessionSecretRequestEndToEndMCPAndRedaction(t *testing.T) {
	env := newSessionSecretTestEnv(t)

	// 1. Session's own agent calls request_secret MCP tool with username (plain) + password (secret)
	mcpCtx := context.WithValue(t.Context(), "user", env.agentKeyA)
	mcpCtx = context.WithValue(mcpCtx, "session_id", env.sessionA.ID)

	res, err := env.mcpBackend.handleRequestSecret(mcpCtx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "request_secret",
			Arguments: map[string]any{
				"label":  "LinkedIn sign-in",
				"reason": "Log into LinkedIn inside the browser so I can research target contacts.",
				"url":    "https://www.linkedin.com/login",
				"fields": []map[string]any{
					{"name": "email", "label": "Email or username", "placeholder": "you@company.com", "secret": false, "autocomplete": "username"},
					{"name": "password", "label": "Password", "secret": true, "autocomplete": "off"},
				},
			},
		},
	})
	require.NoError(t, err)
	require.False(t, res.IsError, "expected request_secret success, got: %+v", res.Content)

	var created struct {
		RequestID string   `json:"request_id"`
		Status    string   `json:"status"`
		Fields    []string `json:"fields"`
	}
	require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &created))
	require.True(t, strings.HasPrefix(created.RequestID, "ssr_"))
	require.Equal(t, "pending", created.Status)
	require.Equal(t, []string{"email", "password"}, created.Fields)

	// 2. Frontend lists pending secret requests for the session (metadata only)
	listRec := httptest.NewRecorder()
	env.srv.listSessionSecretRequestsHTTP(listRec, sessionSecretHTTPReq(http.MethodGet, "/api/v1/sessions/"+env.sessionA.ID+"/secret-requests", "", env.ownerA, map[string]string{"id": env.sessionA.ID}))
	require.Equal(t, http.StatusOK, listRec.Code)
	require.Equal(t, "no-store", listRec.Header().Get("Cache-Control"))
	var listed SessionSecretRequestListResponse
	require.NoError(t, json.Unmarshal(listRec.Body.Bytes(), &listed))
	require.Len(t, listed.Requests, 1)
	require.Equal(t, "LinkedIn sign-in", listed.Requests[0].Title)
	require.Equal(t, "pending", listed.Requests[0].Status)
	require.False(t, listed.Requests[0].Fields[0].Secret)
	require.True(t, listed.Requests[0].Fields[1].Secret)

	// 3. User submits credentials securely via inline card (with HTML/JSON-special chars)
	trickyPassword := "test" + "&<1>\"\\" + "aaaa"
	payloadBytes, err := json.Marshal(SessionSecretSubmitRequest{
		Values: map[string]string{"email": "karolis@helix.ml", "password": trickyPassword},
	})
	require.NoError(t, err)
	submitRec := httptest.NewRecorder()
	env.srv.submitSessionSecretRequestHTTP(submitRec, sessionSecretHTTPReq(
		http.MethodPost,
		"/api/v1/sessions/"+env.sessionA.ID+"/secret-requests/"+created.RequestID+"/submit",
		string(payloadBytes),
		env.ownerA,
		map[string]string{"id": env.sessionA.ID, "request_id": created.RequestID},
	))
	require.Equal(t, http.StatusNoContent, submitRec.Code)
	require.Equal(t, "no-store", submitRec.Header().Get("Cache-Control"))
	require.NotEmpty(t, rawEncryptedColumn(t, env.db, created.RequestID))

	// Wakeup prompt enqueued for agent must carry request_id & provenance, NEVER secret values
	require.Len(t, *env.queuedPrompts, 1)
	require.Equal(t, types.SystemTurn(types.SystemTurnSecretRequestSubmitted), (*env.queuedPrompts)[0].Provenance)
	require.Contains(t, (*env.queuedPrompts)[0].Content, created.RequestID)
	require.NotContains(t, (*env.queuedPrompts)[0].Content, trickyPassword)
	require.NotContains(t, (*env.queuedPrompts)[0].Content, "karolis@helix.ml")

	// List endpoint NEVER leaks submitted values
	listAfter := httptest.NewRecorder()
	env.srv.listSessionSecretRequestsHTTP(listAfter, sessionSecretHTTPReq(http.MethodGet, "/api/v1/sessions/"+env.sessionA.ID+"/secret-requests", "", env.ownerA, map[string]string{"id": env.sessionA.ID}))
	require.Equal(t, http.StatusOK, listAfter.Code)
	require.NotContains(t, listAfter.Body.String(), trickyPassword)
	require.Contains(t, listAfter.Body.String(), `"status":"submitted"`)

	// Duplicate submission and cancel-after-submit must both fail 409
	dupSubmit := httptest.NewRecorder()
	env.srv.submitSessionSecretRequestHTTP(dupSubmit, sessionSecretHTTPReq(
		http.MethodPost,
		"/api/v1/sessions/"+env.sessionA.ID+"/secret-requests/"+created.RequestID+"/submit",
		string(payloadBytes),
		env.ownerA,
		map[string]string{"id": env.sessionA.ID, "request_id": created.RequestID},
	))
	require.Equal(t, http.StatusConflict, dupSubmit.Code)

	cancelAfterSubmit := httptest.NewRecorder()
	env.srv.cancelSessionSecretRequestHTTP(cancelAfterSubmit, sessionSecretHTTPReq(
		http.MethodPost,
		"/api/v1/sessions/"+env.sessionA.ID+"/secret-requests/"+created.RequestID+"/cancel",
		"",
		env.ownerA,
		map[string]string{"id": env.sessionA.ID, "request_id": created.RequestID},
	))
	require.Equal(t, http.StatusConflict, cancelAfterSubmit.Code)

	// 4. Same-org owner with human OIDC credentials CANNOT steal submitted secret via MCP
	humanOwnerCtx := context.WithValue(t.Context(), "user", env.ownerA)
	humanOwnerCtx = context.WithValue(humanOwnerCtx, "session_id", env.sessionA.ID)
	stolenRes, err := env.mcpBackend.handleConsumeSecret(humanOwnerCtx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "consume_secret", Arguments: map[string]any{"request_id": created.RequestID}},
	})
	require.NoError(t, err)
	require.True(t, stolenRes.IsError, "human OIDC user must not be allowed to consume_secret")

	// Embed key bound to sessionA also CANNOT call consume_secret
	embedCtx := context.WithValue(t.Context(), "user", &types.User{
		ID: env.ownerA.ID, TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeEmbed, SessionID: env.sessionA.ID,
	})
	embedCtx = context.WithValue(embedCtx, "session_id", env.sessionA.ID)
	embedRes, err := env.mcpBackend.handleConsumeSecret(embedCtx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "consume_secret", Arguments: map[string]any{"request_id": created.RequestID}},
	})
	require.NoError(t, err)
	require.True(t, embedRes.IsError, "embed key must not be allowed to consume_secret")

	// 5. Session's own agent calls consume_secret once -> receives decrypted values & wipes ciphertext
	consumeRes, err := env.mcpBackend.handleConsumeSecret(mcpCtx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "consume_secret",
			Arguments: map[string]any{"request_id": created.RequestID},
		},
	})
	require.NoError(t, err)
	require.False(t, consumeRes.IsError)
	var consumed struct {
		Status string            `json:"status"`
		Values map[string]string `json:"values"`
	}
	require.NoError(t, json.Unmarshal([]byte(consumeRes.Content[0].(mcp.TextContent).Text), &consumed))
	require.Equal(t, "consumed", consumed.Status)
	require.Equal(t, "karolis@helix.ml", consumed.Values["email"])
	require.Equal(t, trickyPassword, consumed.Values["password"])

	// Verify ciphertext is physically destroyed in DB column
	require.Empty(t, rawEncryptedColumn(t, env.db, created.RequestID))

	// 6. Second consume_secret MUST fail (one-time burn)
	replayRes, err := env.mcpBackend.handleConsumeSecret(mcpCtx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "consume_secret",
			Arguments: map[string]any{"request_id": created.RequestID},
		},
	})
	require.NoError(t, err)
	require.True(t, replayRes.IsError)

	// 7. Defense-in-depth: both raw and JSON-escaped password forms are scrubbed in chat & LLM call payloads,
	// while non-secret email is preserved; consume_secret tool names are explicitly detected.
	require.True(t, isConsumeSecretToolName("consume_secret"))
	require.True(t, isConsumeSecretToolName("mcp__helix-secrets__consume_secret"))
	require.True(t, isConsumeSecretToolName("helix-secrets_consume_secret"))
	require.True(t, isConsumeSecretToolName("helix-secrets.consume_secret"))
	require.True(t, isConsumeSecretToolName("Run MCP tool `consume_secret` ssr_123"))
	require.False(t, isConsumeSecretToolName("request_secret"))

	rawEcho := store.RedactEphemeralSecrets(env.sessionA.ID, "Signed in karolis@helix.ml with "+trickyPassword)
	require.Contains(t, rawEcho, "karolis@helix.ml")
	require.NotContains(t, rawEcho, trickyPassword)
	require.Contains(t, rawEcho, "<redacted>")

	// Double-encoded LLM payload shape (actual handleConsumeSecret JSON output as a string inside tool_result)
	llmPayload, _ := json.Marshal(map[string]any{
		"max_tokens": 4096,
		"messages": []map[string]any{
			{"role": "user", "content": []map[string]any{{"type": "tool_result", "content": consumeRes.Content[0].(mcp.TextContent).Text}}},
		},
	})
	scrubbedLLM := store.RedactEphemeralSecretsBytes(env.sessionA.ID, llmPayload)
	require.True(t, json.Valid(scrubbedLLM))
	require.NotContains(t, string(scrubbedLLM), "aaaa")
	require.Contains(t, string(scrubbedLLM), "karolis@helix.ml")
	require.Contains(t, string(scrubbedLLM), "<redacted>")
}

func TestSessionSecretRequestCrossTenantIDORAndCancel(t *testing.T) {
	env := newSessionSecretTestEnv(t)

	item, err := env.srv.createSessionSecretRequest(t.Context(), env.sessionA, "GitHub token", "Need token", "", []types.SessionSecretField{
		{Name: "token", Label: "Token", Secret: true},
	})
	require.NoError(t, err)

	// Tenant B cannot list, submit, or cancel Tenant A's session secret requests
	listB := httptest.NewRecorder()
	env.srv.listSessionSecretRequestsHTTP(listB, sessionSecretHTTPReq(http.MethodGet, "/api/v1/sessions/"+env.sessionA.ID+"/secret-requests", "", env.ownerB, map[string]string{"id": env.sessionA.ID}))
	require.Equal(t, http.StatusForbidden, listB.Code)

	submitB := httptest.NewRecorder()
	env.srv.submitSessionSecretRequestHTTP(submitB, sessionSecretHTTPReq(http.MethodPost, "/api/v1/sessions/"+env.sessionA.ID+"/secret-requests/"+item.ID+"/submit", `{"values":{"token":"evil"}}`, env.ownerB, map[string]string{"id": env.sessionA.ID, "request_id": item.ID}))
	require.Equal(t, http.StatusForbidden, submitB.Code)

	cancelB := httptest.NewRecorder()
	env.srv.cancelSessionSecretRequestHTTP(cancelB, sessionSecretHTTPReq(http.MethodPost, "/api/v1/sessions/"+env.sessionA.ID+"/secret-requests/"+item.ID+"/cancel", "", env.ownerB, map[string]string{"id": env.sessionA.ID, "request_id": item.ID}))
	require.Equal(t, http.StatusForbidden, cancelB.Code)

	// Confirm nothing changed in store after all Tenant B attempts
	stillPending, err := env.srv.Store.GetSessionSecretRequest(t.Context(), env.sessionA.ID, item.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", stillPending.Status)

	// Another session's agent API key cannot consume Tenant A's secret via MCP
	mcpCtxB := context.WithValue(t.Context(), "user", &types.User{
		ID: env.ownerB.ID, TokenType: types.TokenTypeAPIKey, APIKeyType: types.APIkeytypeAPI, SessionID: "ses_other",
	})
	mcpCtxB = context.WithValue(mcpCtxB, "session_id", env.sessionA.ID)
	resB, err := env.mcpBackend.handleConsumeSecret(mcpCtxB, mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "consume_secret", Arguments: map[string]any{"request_id": item.ID}},
	})
	require.NoError(t, err)
	require.True(t, resB.IsError)

	// Embed key scoped to Session B is refused on Session A's secret-requests routes
	embedKeyB := &types.User{ID: env.ownerB.ID, APIKeyType: types.APIkeytypeEmbed, SessionID: "ses_other"}
	require.False(t, embedKeyAllows(embedKeyB, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/"+env.sessionA.ID+"/secret-requests", nil)))
	require.False(t, embedKeyAllows(embedKeyB, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+env.sessionA.ID+"/secret-requests/"+item.ID+"/submit", nil)))
	// Embed key scoped to Session A IS allowed on Session A
	embedKeyA := &types.User{ID: env.ownerA.ID, APIKeyType: types.APIkeytypeEmbed, SessionID: env.sessionA.ID}
	require.True(t, embedKeyAllows(embedKeyA, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/"+env.sessionA.ID+"/secret-requests", nil)))
	require.True(t, embedKeyAllows(embedKeyA, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+env.sessionA.ID+"/secret-requests/"+item.ID+"/submit", nil)))
	require.True(t, embedKeyAllows(embedKeyA, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+env.sessionA.ID+"/secret-requests/"+item.ID+"/cancel", nil)))

	// Tenant A cancels cleanly; subsequent submit fails 409
	cancelA := httptest.NewRecorder()
	env.srv.cancelSessionSecretRequestHTTP(cancelA, sessionSecretHTTPReq(http.MethodPost, "/api/v1/sessions/"+env.sessionA.ID+"/secret-requests/"+item.ID+"/cancel", "", env.ownerA, map[string]string{"id": env.sessionA.ID, "request_id": item.ID}))
	require.Equal(t, http.StatusNoContent, cancelA.Code)
	require.Empty(t, rawEncryptedColumn(t, env.db, item.ID))

	submitAfterCancel := httptest.NewRecorder()
	env.srv.submitSessionSecretRequestHTTP(submitAfterCancel, sessionSecretHTTPReq(http.MethodPost, "/api/v1/sessions/"+env.sessionA.ID+"/secret-requests/"+item.ID+"/submit", `{"values":{"token":"late"}}`, env.ownerA, map[string]string{"id": env.sessionA.ID, "request_id": item.ID}))
	require.Equal(t, http.StatusConflict, submitAfterCancel.Code)
}

func TestSessionSecretRequestValidationCapRollbackAndReaper(t *testing.T) {
	env := newSessionSecretTestEnv(t)

	// Rejects URL with embedded userinfo and rejects current-password autocomplete
	_, err := env.srv.createSessionSecretRequest(t.Context(), env.sessionA, "Spoofed", "Reason", "https://linkedin.com@evil.example/login", []types.SessionSecretField{
		{Name: "password", Label: "Password", Secret: true},
	})
	require.Error(t, err)

	_, err = env.srv.createSessionSecretRequest(t.Context(), env.sessionA, "Autofill", "Reason", "", []types.SessionSecretField{
		{Name: "password", Label: "Password", Secret: true, Autocomplete: "current-password"},
	})
	require.Error(t, err)

	// Wakeup enqueue failure rolls submission back to pending & wipes ciphertext (503) so user can retry
	item, err := env.srv.createSessionSecretRequest(t.Context(), env.sessionA, "Retry test", "Reason", "", []types.SessionSecretField{
		{Name: "token", Label: "Token", Secret: true},
	})
	require.NoError(t, err)
	*env.promptErr = errors.New("db queue unavailable")
	failRec := httptest.NewRecorder()
	env.srv.submitSessionSecretRequestHTTP(failRec, sessionSecretHTTPReq(
		http.MethodPost,
		"/api/v1/sessions/"+env.sessionA.ID+"/secret-requests/"+item.ID+"/submit",
		`{"values":{"token":"tok_12345"}}`,
		env.ownerA,
		map[string]string{"id": env.sessionA.ID, "request_id": item.ID},
	))
	require.Equal(t, http.StatusServiceUnavailable, failRec.Code)
	reverted, err := env.srv.Store.GetSessionSecretRequest(t.Context(), env.sessionA.ID, item.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", reverted.Status)
	require.Empty(t, rawEncryptedColumn(t, env.db, item.ID))
	*env.promptErr = nil

	// Active request cap enforces MaxActiveSessionSecretRequests (we already have 1 active above)
	for i := 1; i < store.MaxActiveSessionSecretRequests; i++ {
		_, err = env.srv.createSessionSecretRequest(t.Context(), env.sessionA, "Req", "Reason", "", []types.SessionSecretField{
			{Name: "token", Label: "Token", Secret: true},
		})
		require.NoError(t, err)
	}
	_, err = env.srv.createSessionSecretRequest(t.Context(), env.sessionA, "Overflow", "Reason", "", []types.SessionSecretField{
		{Name: "token", Label: "Token", Secret: true},
	})
	require.ErrorIs(t, err, store.ErrTooManySessionSecretRequests)

	// Reaper marks expired rows as expired AND physically destroys values_encrypted column
	now := time.Now().UTC()
	exp := &types.SessionSecretRequest{
		ID: "ssr_exp", SessionID: "ses_reaper", OrganizationID: env.sessionA.OrganizationID,
		Title: "Expired", Fields: []types.SessionSecretField{{Name: "pw", Label: "Password", Secret: true}},
		Status: "submitted", ValuesEncrypted: "ciphertext-must-be-wiped", ExpiresAt: now.Add(-time.Hour), ValuesExpiresAt: now.Add(-time.Minute),
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
	}
	require.NoError(t, env.srv.Store.CreateSessionSecretRequest(t.Context(), exp))
	require.Equal(t, "ciphertext-must-be-wiped", rawEncryptedColumn(t, env.db, exp.ID))

	require.NoError(t, env.srv.Store.ReapExpiredSessionSecretRequests(t.Context(), now))
	got, err := env.srv.Store.GetSessionSecretRequest(t.Context(), "ses_reaper", exp.ID)
	require.NoError(t, err)
	require.Equal(t, "expired", got.Status)
	require.Empty(t, rawEncryptedColumn(t, env.db, exp.ID))
}

func TestSessionSecretRequestRejectsDefaultKeyAndPreservesOnDecryptFailure(t *testing.T) {
	env := newSessionSecretTestEnv(t)

	// 1. Refuse creation when HELIX_ENCRYPTION_KEY is unset or set to the public default
	t.Setenv("HELIX_ENCRYPTION_KEY", "")
	_, err := env.srv.createSessionSecretRequest(t.Context(), env.sessionA, "Blocked", "Reason", "", []types.SessionSecretField{
		{Name: "token", Label: "Token", Secret: true},
	})
	require.Error(t, err)

	t.Setenv("HELIX_ENCRYPTION_KEY", "helix-default-encryption-key")
	_, err = env.srv.createSessionSecretRequest(t.Context(), env.sessionA, "Blocked", "Reason", "", []types.SessionSecretField{
		{Name: "token", Label: "Token", Secret: true},
	})
	require.Error(t, err)

	// 2. Submit under key A, attempt consume under rotated key B -> decrypt fails WITHOUT burning ciphertext
	t.Setenv("HELIX_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	item, err := env.srv.createSessionSecretRequest(t.Context(), env.sessionA, "Rotate test", "Reason", "", []types.SessionSecretField{
		{Name: "token", Label: "Token", Secret: true},
	})
	require.NoError(t, err)

	submitRec := httptest.NewRecorder()
	env.srv.submitSessionSecretRequestHTTP(submitRec, sessionSecretHTTPReq(
		http.MethodPost,
		"/api/v1/sessions/"+env.sessionA.ID+"/secret-requests/"+item.ID+"/submit",
		`{"values":{"token":"test-tok-aaaa"}}`,
		env.ownerA,
		map[string]string{"id": env.sessionA.ID, "request_id": item.ID},
	))
	require.Equal(t, http.StatusNoContent, submitRec.Code)
	origCipher := rawEncryptedColumn(t, env.db, item.ID)
	require.NotEmpty(t, origCipher)

	t.Setenv("HELIX_ENCRYPTION_KEY", strings.Repeat("cd", 32))
	_, _, err = env.srv.consumeSessionSecretRequest(t.Context(), env.sessionA, item.ID)
	require.Error(t, err)

	// Row must still be submitted with original ciphertext intact
	stillSubmitted, err := env.srv.Store.GetSessionSecretRequest(t.Context(), env.sessionA.ID, item.ID)
	require.NoError(t, err)
	require.Equal(t, "submitted", stillSubmitted.Status)
	require.Equal(t, origCipher, rawEncryptedColumn(t, env.db, item.ID))

	// Restoring key A allows clean one-time consume and burns ciphertext
	t.Setenv("HELIX_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	_, vals, err := env.srv.consumeSessionSecretRequest(t.Context(), env.sessionA, item.ID)
	require.NoError(t, err)
	require.Equal(t, "test-tok-aaaa", vals["token"])
	require.Empty(t, rawEncryptedColumn(t, env.db, item.ID))

	// 3. Custom ttl_seconds validation (rejects <60s and >24h, honours valid 1h TTL)
	ttlItem, err := env.srv.createSessionSecretRequest(t.Context(), env.sessionA, "TTL test", "Reason", "", []types.SessionSecretField{
		{Name: "token", Label: "Token", Secret: true},
	})
	require.NoError(t, err)

	tooShort := httptest.NewRecorder()
	env.srv.submitSessionSecretRequestHTTP(tooShort, sessionSecretHTTPReq(
		http.MethodPost,
		"/api/v1/sessions/"+env.sessionA.ID+"/secret-requests/"+ttlItem.ID+"/submit",
		`{"values":{"token":"test-tok-aaaa"},"ttl_seconds":30}`,
		env.ownerA,
		map[string]string{"id": env.sessionA.ID, "request_id": ttlItem.ID},
	))
	require.Equal(t, http.StatusBadRequest, tooShort.Code)

	tooLong := httptest.NewRecorder()
	env.srv.submitSessionSecretRequestHTTP(tooLong, sessionSecretHTTPReq(
		http.MethodPost,
		"/api/v1/sessions/"+env.sessionA.ID+"/secret-requests/"+ttlItem.ID+"/submit",
		`{"values":{"token":"test-tok-aaaa"},"ttl_seconds":100000}`,
		env.ownerA,
		map[string]string{"id": env.sessionA.ID, "request_id": ttlItem.ID},
	))
	require.Equal(t, http.StatusBadRequest, tooLong.Code)

	before := time.Now().UTC()
	validTTL := httptest.NewRecorder()
	env.srv.submitSessionSecretRequestHTTP(validTTL, sessionSecretHTTPReq(
		http.MethodPost,
		"/api/v1/sessions/"+env.sessionA.ID+"/secret-requests/"+ttlItem.ID+"/submit",
		`{"values":{"token":"test-tok-aaaa"},"ttl_seconds":3600}`,
		env.ownerA,
		map[string]string{"id": env.sessionA.ID, "request_id": ttlItem.ID},
	))
	require.Equal(t, http.StatusNoContent, validTTL.Code)
	savedTTL, err := env.srv.Store.GetSessionSecretRequest(t.Context(), env.sessionA.ID, ttlItem.ID)
	require.NoError(t, err)
	require.WithinDuration(t, before.Add(time.Hour), savedTTL.ValuesExpiresAt, 5*time.Second)
}
