package server

import (
	"bytes"
	"context"
	"encoding/json"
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
func (s *sessionSecretTestStore) TakeSessionSecretRequest(ctx context.Context, sessionID, id string, now time.Time) (*types.SessionSecretRequest, string, error) {
	return s.secrets.TakeSessionSecretRequest(ctx, sessionID, id, now)
}
func (s *sessionSecretTestStore) CancelSessionSecretRequest(ctx context.Context, sessionID, id string, now time.Time) (bool, error) {
	return s.secrets.CancelSessionSecretRequest(ctx, sessionID, id, now)
}
func (s *sessionSecretTestStore) ReapExpiredSessionSecretRequests(ctx context.Context, now time.Time) error {
	return s.secrets.ReapExpiredSessionSecretRequests(ctx, now)
}

func newSessionSecretTestEnv(t *testing.T) (*HelixAPIServer, *SecretsMCPBackend, *[]*types.PromptHistoryEntry, *types.Session, *types.User, *types.User) {
	t.Helper()
	t.Setenv("HELIX_ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.SessionSecretRequest{}))

	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	st := &sessionSecretTestStore{
		MockStore: mockStore,
		secrets:   store.NewSessionSecretRequestPersistence(db),
	}

	ownerA := &types.User{ID: "usr_a", Email: "alice@tenant-a.example", Type: types.OwnerTypeUser}
	ownerB := &types.User{ID: "usr_b", Email: "bob@tenant-b.example", Type: types.OwnerTypeUser}
	sessionA := &types.Session{
		ID:             "ses_tenant_a",
		Owner:          ownerA.ID,
		OrganizationID: "org_a",
		ProjectID:      "prj_a",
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
	mockStore.EXPECT().ListSpecTasks(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
	mockStore.EXPECT().CreatePromptHistoryEntry(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, e *types.PromptHistoryEntry) error {
		queuedPrompts = append(queuedPrompts, e)
		return nil
	}).AnyTimes()
	mockStore.EXPECT().ListPromptHistory(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()
	mockStore.EXPECT().ListPromptHistoryBySession(gomock.Any(), gomock.Any()).Return(nil, nil).AnyTimes()

	srv := &HelixAPIServer{Store: st}
	mcpBackend := NewSecretsMCPBackend(st, srv, srv.authorizeUserToSession)
	return srv, mcpBackend, &queuedPrompts, sessionA, ownerA, ownerB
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
	srv, mcpBackend, queuedPrompts, sessionA, ownerA, _ := newSessionSecretTestEnv(t)

	// 1. Agent calls request_secret MCP tool with username (plain) + password (secret)
	mcpCtx := context.WithValue(t.Context(), "user", ownerA)
	mcpCtx = context.WithValue(mcpCtx, "session_id", sessionA.ID)

	res, err := mcpBackend.handleRequestSecret(mcpCtx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "request_secret",
			Arguments: map[string]any{
				"label":  "LinkedIn sign-in",
				"reason": "Log into LinkedIn inside the browser so I can research target contacts.",
				"url":    "https://www.linkedin.com/login",
				"fields": []map[string]any{
					{"name": "email", "label": "Email or username", "placeholder": "you@company.com", "secret": false, "autocomplete": "username"},
					{"name": "password", "label": "Password", "secret": true, "autocomplete": "current-password"},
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
	srv.listSessionSecretRequestsHTTP(listRec, sessionSecretHTTPReq(http.MethodGet, "/api/v1/sessions/"+sessionA.ID+"/secret-requests", "", ownerA, map[string]string{"id": sessionA.ID}))
	require.Equal(t, http.StatusOK, listRec.Code)
	require.Equal(t, "no-store", listRec.Header().Get("Cache-Control"))
	var listed SessionSecretRequestListResponse
	require.NoError(t, json.Unmarshal(listRec.Body.Bytes(), &listed))
	require.Len(t, listed.Requests, 1)
	require.Equal(t, "LinkedIn sign-in", listed.Requests[0].Title)
	require.Equal(t, "pending", listed.Requests[0].Status)
	require.False(t, listed.Requests[0].Fields[0].Secret)
	require.True(t, listed.Requests[0].Fields[1].Secret)

	// 3. User submits credentials securely via inline card
	submitBody := `{"values":{"email":"karolis@helix.ml","password":"super-secret-li-password-99"}}`
	submitRec := httptest.NewRecorder()
	srv.submitSessionSecretRequestHTTP(submitRec, sessionSecretHTTPReq(
		http.MethodPost,
		"/api/v1/sessions/"+sessionA.ID+"/secret-requests/"+created.RequestID+"/submit",
		submitBody,
		ownerA,
		map[string]string{"id": sessionA.ID, "request_id": created.RequestID},
	))
	require.Equal(t, http.StatusNoContent, submitRec.Code)
	require.Equal(t, "no-store", submitRec.Header().Get("Cache-Control"))

	// Wakeup prompt enqueued for agent must carry request_id & provenance, NEVER secret values
	require.Len(t, *queuedPrompts, 1)
	require.Equal(t, types.SystemTurn(types.SystemTurnSecretRequestSubmitted), (*queuedPrompts)[0].Provenance)
	require.Contains(t, (*queuedPrompts)[0].Content, created.RequestID)
	require.NotContains(t, (*queuedPrompts)[0].Content, "super-secret-li-password-99")
	require.NotContains(t, (*queuedPrompts)[0].Content, "karolis@helix.ml")

	// List endpoint NEVER leaks submitted values
	listAfter := httptest.NewRecorder()
	srv.listSessionSecretRequestsHTTP(listAfter, sessionSecretHTTPReq(http.MethodGet, "/api/v1/sessions/"+sessionA.ID+"/secret-requests", "", ownerA, map[string]string{"id": sessionA.ID}))
	require.Equal(t, http.StatusOK, listAfter.Code)
	require.NotContains(t, listAfter.Body.String(), "super-secret-li-password-99")
	require.Contains(t, listAfter.Body.String(), `"status":"submitted"`)

	// Duplicate submission must fail 409
	dupSubmit := httptest.NewRecorder()
	srv.submitSessionSecretRequestHTTP(dupSubmit, sessionSecretHTTPReq(
		http.MethodPost,
		"/api/v1/sessions/"+sessionA.ID+"/secret-requests/"+created.RequestID+"/submit",
		submitBody,
		ownerA,
		map[string]string{"id": sessionA.ID, "request_id": created.RequestID},
	))
	require.Equal(t, http.StatusConflict, dupSubmit.Code)

	// 4. Agent calls consume_secret once -> receives decrypted values & burns ciphertext atomically
	consumeRes, err := mcpBackend.handleConsumeSecret(mcpCtx, mcp.CallToolRequest{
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
	require.Equal(t, "super-secret-li-password-99", consumed.Values["password"])

	// 5. Second consume_secret MUST fail (one-time burn)
	replayRes, err := mcpBackend.handleConsumeSecret(mcpCtx, mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "consume_secret",
			Arguments: map[string]any{"request_id": created.RequestID},
		},
	})
	require.NoError(t, err)
	require.True(t, replayRes.IsError)

	// 6. Defense-in-depth: password is registered in redactCredentials, while non-secret email is not over-redacted
	redacted := srv.redactCredentials("org_a", "Signed in karolis@helix.ml with super-secret-li-password-99")
	require.Contains(t, redacted, "karolis@helix.ml")
	require.NotContains(t, redacted, "super-secret-li-password-99")
	require.Contains(t, redacted, "<redacted>")
}

func TestSessionSecretRequestCrossTenantIDORAndCancel(t *testing.T) {
	srv, mcpBackend, _, sessionA, ownerA, ownerB := newSessionSecretTestEnv(t)

	item, err := srv.createSessionSecretRequest(t.Context(), sessionA, "GitHub token", "Need token", "", []types.SessionSecretField{
		{Name: "token", Label: "Token", Secret: true},
	})
	require.NoError(t, err)

	// Tenant B cannot list, submit, or cancel Tenant A's session secret requests
	listB := httptest.NewRecorder()
	srv.listSessionSecretRequestsHTTP(listB, sessionSecretHTTPReq(http.MethodGet, "/api/v1/sessions/"+sessionA.ID+"/secret-requests", "", ownerB, map[string]string{"id": sessionA.ID}))
	require.Equal(t, http.StatusForbidden, listB.Code)

	submitB := httptest.NewRecorder()
	srv.submitSessionSecretRequestHTTP(submitB, sessionSecretHTTPReq(http.MethodPost, "/api/v1/sessions/"+sessionA.ID+"/secret-requests/"+item.ID+"/submit", `{"values":{"token":"evil"}}`, ownerB, map[string]string{"id": sessionA.ID, "request_id": item.ID}))
	require.Equal(t, http.StatusForbidden, submitB.Code)

	cancelB := httptest.NewRecorder()
	srv.cancelSessionSecretRequestHTTP(cancelB, sessionSecretHTTPReq(http.MethodPost, "/api/v1/sessions/"+sessionA.ID+"/secret-requests/"+item.ID+"/cancel", "", ownerB, map[string]string{"id": sessionA.ID, "request_id": item.ID}))
	require.Equal(t, http.StatusForbidden, cancelB.Code)

	// Confirm nothing changed in store after all Tenant B attempts
	stillPending, err := srv.Store.GetSessionSecretRequest(t.Context(), sessionA.ID, item.ID)
	require.NoError(t, err)
	require.Equal(t, "pending", stillPending.Status)

	// Tenant B also cannot consume Tenant A's secret via MCP
	mcpCtxB := context.WithValue(t.Context(), "user", ownerB)
	mcpCtxB = context.WithValue(mcpCtxB, "session_id", sessionA.ID)
	resB, err := mcpBackend.handleConsumeSecret(mcpCtxB, mcp.CallToolRequest{
		Params: mcp.CallToolParams{Name: "consume_secret", Arguments: map[string]any{"request_id": item.ID}},
	})
	require.NoError(t, err)
	require.True(t, resB.IsError)

	// Embed key scoped to Session B is refused on Session A's secret-requests routes
	embedKeyB := &types.User{ID: ownerB.ID, APIKeyType: types.APIkeytypeEmbed, SessionID: "ses_other"}
	require.False(t, embedKeyAllows(embedKeyB, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/"+sessionA.ID+"/secret-requests", nil)))
	require.False(t, embedKeyAllows(embedKeyB, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+sessionA.ID+"/secret-requests/"+item.ID+"/submit", nil)))
	// Embed key scoped to Session A IS allowed on Session A
	embedKeyA := &types.User{ID: ownerA.ID, APIKeyType: types.APIkeytypeEmbed, SessionID: sessionA.ID}
	require.True(t, embedKeyAllows(embedKeyA, httptest.NewRequest(http.MethodGet, "/api/v1/sessions/"+sessionA.ID+"/secret-requests", nil)))
	require.True(t, embedKeyAllows(embedKeyA, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+sessionA.ID+"/secret-requests/"+item.ID+"/submit", nil)))
	require.True(t, embedKeyAllows(embedKeyA, httptest.NewRequest(http.MethodPost, "/api/v1/sessions/"+sessionA.ID+"/secret-requests/"+item.ID+"/cancel", nil)))

	// Tenant A cancels cleanly; subsequent submit fails 409
	cancelA := httptest.NewRecorder()
	srv.cancelSessionSecretRequestHTTP(cancelA, sessionSecretHTTPReq(http.MethodPost, "/api/v1/sessions/"+sessionA.ID+"/secret-requests/"+item.ID+"/cancel", "", ownerA, map[string]string{"id": sessionA.ID, "request_id": item.ID}))
	require.Equal(t, http.StatusNoContent, cancelA.Code)

	submitAfterCancel := httptest.NewRecorder()
	srv.submitSessionSecretRequestHTTP(submitAfterCancel, sessionSecretHTTPReq(http.MethodPost, "/api/v1/sessions/"+sessionA.ID+"/secret-requests/"+item.ID+"/submit", `{"values":{"token":"late"}}`, ownerA, map[string]string{"id": sessionA.ID, "request_id": item.ID}))
	require.Equal(t, http.StatusConflict, submitAfterCancel.Code)
}

func TestSessionSecretRequestReaperClearsExpired(t *testing.T) {
	srv, _, _, sessionA, _, _ := newSessionSecretTestEnv(t)
	now := time.Now().UTC()
	item := &types.SessionSecretRequest{
		ID: "ssr_exp", SessionID: sessionA.ID, OrganizationID: sessionA.OrganizationID,
		Title: "Expired", Fields: []types.SessionSecretField{{Name: "pw", Label: "Password", Secret: true}},
		Status: "submitted", ValuesEncrypted: "ciphertext", ExpiresAt: now.Add(-time.Hour), ValuesExpiresAt: now.Add(-time.Minute),
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
	}
	require.NoError(t, srv.Store.CreateSessionSecretRequest(t.Context(), item))
	require.NoError(t, srv.Store.ReapExpiredSessionSecretRequests(t.Context(), now))

	got, err := srv.Store.GetSessionSecretRequest(t.Context(), sessionA.ID, item.ID)
	require.NoError(t, err)
	require.Equal(t, "expired", got.Status)
}
