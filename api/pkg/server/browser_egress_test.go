package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/helixml/helix/api/pkg/browseregress"
	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/controller"
	"github.com/helixml/helix/api/pkg/services"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

// Not enrolled: org-c has a valid grant but no enrollment.
func TestCreateTaskFromPromptRejectsRouteForUnenrolledTenant(t *testing.T) {
	f := newBrowserEgressFixture(t, "org-a=uk-proxy")
	f.project.OrganizationID = "org-c"
	body := baseBody()
	body["browser_egress"] = "uk-proxy"
	rec := f.post(t, body, f.grant(t, "org-c", "project-1"))
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
}

type browserEgressFixture struct {
	server  *HelixAPIServer
	store   *store.MockStore
	user    types.User
	project *types.Project
	priv    ed25519.PrivateKey
}

func newBrowserEgressFixture(t *testing.T, enrollments ...string) *browserEgressFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	user := types.User{ID: "user-1", Email: "user@example.com", TokenType: types.TokenTypeOIDC}
	project := &types.Project{
		ID:     "project-1",
		UserID: user.ID,
		CodeAgentConfig: &types.CodeAgentExecutionConfig{
			Runtime:        types.CodeAgentRuntimeCodexCLI,
			CredentialType: types.CodeAgentCredentialTypeAPIKey,
			ProviderRef:    "provider-1",
			Model:          "model-1",
		},
	}
	mockStore.EXPECT().GetProject(gomock.Any(), project.ID).Return(project, nil).AnyTimes()
	mockStore.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, q *store.GetOrganizationMembershipQuery) (*types.OrganizationMembership, error) {
			return &types.OrganizationMembership{OrganizationID: q.OrganizationID, UserID: q.UserID, Role: types.OrganizationRoleOwner}, nil
		}).AnyTimes()

	service := services.NewSpecDrivenTaskService(
		mockStore, nil, "test-agent", nil, nil, nil, nil, nil, services.NewDisabledKoditService(),
	)
	service.SetTestMode(true)
	cfg := &config.ServerConfig{BrowserEgress: config.BrowserEgress{
		DispatchGrantPublicKeys: []string{base64.StdEncoding.EncodeToString(pub)},
		Enrollments:             enrollments,
	}}
	server := &HelixAPIServer{
		Cfg:   cfg,
		Store: mockStore,
		Controller: &controller.Controller{
			Ctx:     context.Background(),
			Options: controller.Options{Config: cfg, Store: mockStore},
		},
		specDrivenTaskService: service,
	}
	return &browserEgressFixture{server: server, store: mockStore, user: user, project: project, priv: priv}
}

func (f *browserEgressFixture) grant(t *testing.T, orgID, projectID string) string {
	t.Helper()
	return f.routeGrant(t, orgID, projectID, "uk-proxy")
}

func (f *browserEgressFixture) routeGrant(t *testing.T, orgID, projectID, route string) string {
	t.Helper()
	now := time.Now()
	g, err := browseregress.SignGrant(f.priv, browseregress.GrantClaims{
		Audience: browseregress.GrantAudience, OrganizationID: orgID, ProjectID: projectID, Route: route,
		IssuedAt: now.Unix(), ExpiresAt: now.Add(2 * time.Minute).Unix(),
	})
	require.NoError(t, err)
	return g
}

func (f *browserEgressFixture) post(t *testing.T, body map[string]any, grant string) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/spec-tasks/from-prompt", bytes.NewReader(raw))
	if grant != "" {
		req.Header.Set(browseregress.GrantHeader, grant)
	}
	req = req.WithContext(setRequestUser(req.Context(), f.user))
	rec := httptest.NewRecorder()
	f.server.createTaskFromPrompt(rec, req)
	return rec
}

func (f *browserEgressFixture) expectCreate(t *testing.T) *types.SpecTask {
	stored := &types.SpecTask{}
	f.store.EXPECT().IncrementGlobalTaskNumber(gomock.Any()).Return(42, nil)
	f.store.EXPECT().CreateSpecTask(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, task *types.SpecTask) error {
		*stored = *task
		return nil
	})
	return stored
}

func baseBody() map[string]any {
	return map[string]any{
		"project_id":      "project-1",
		"prompt":          "check the candidate profile",
		"sandbox_runtime": string(types.SandboxRuntimeHeadlessUbuntu),
	}
}

// An ordinary task (app.helix.ml, or any caller that does not ask) is direct,
// and the decision never depends on the grant configuration.
func TestCreateTaskFromPromptDefaultsToDirectBrowserEgress(t *testing.T) {
	f := newBrowserEgressFixture(t, "")
	stored := f.expectCreate(t)
	rec := f.post(t, baseBody(), "")
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Equal(t, types.BrowserEgressDirect, stored.BrowserEgressRoute)
}

// The persisted route column is not a request field: a client cannot set it.
func TestCreateTaskFromPromptIgnoresClientSuppliedRouteColumn(t *testing.T) {
	f := newBrowserEgressFixture(t, "")
	stored := f.expectCreate(t)
	body := baseBody()
	body["browser_egress_route"] = "uk-proxy"
	body["ValidatedBrowserEgress"] = "uk-proxy"
	rec := f.post(t, body, "")
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Equal(t, types.BrowserEgressDirect, stored.BrowserEgressRoute)
}

func TestCreateTaskFromPromptPersistsRouteForValidEnrolledGrant(t *testing.T) {
	f := newBrowserEgressFixture(t, "org-a=uk-proxy")
	f.project.OrganizationID = "org-a"
	stored := f.expectCreate(t)
	body := baseBody()
	body["browser_egress"] = "uk-proxy"
	rec := f.post(t, body, f.grant(t, "org-a", "project-1"))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Equal(t, "uk-proxy", stored.BrowserEgressRoute)
}

// A second route is pure configuration: the same tenant enrolled for "us-proxy"
// gets "us-proxy", and cannot use a grant for one route to take another.
func TestCreateTaskFromPromptPersistsConfiguredRoute(t *testing.T) {
	f := newBrowserEgressFixture(t, "org-a=uk-proxy", "org-a=us-proxy")
	f.project.OrganizationID = "org-a"
	stored := f.expectCreate(t)
	body := baseBody()
	body["browser_egress"] = "us-proxy"
	rec := f.post(t, body, f.routeGrant(t, "org-a", "project-1", "us-proxy"))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Equal(t, "us-proxy", stored.BrowserEgressRoute)

	rec = f.post(t, body, f.routeGrant(t, "org-a", "project-1", "uk-proxy"))
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
}

func TestCreateTaskFromPromptRejectsRouteTenantIsNotEnrolledFor(t *testing.T) {
	f := newBrowserEgressFixture(t, "org-a=uk-proxy", "org-b=us-proxy")
	f.project.OrganizationID = "org-a"
	body := baseBody()
	body["browser_egress"] = "us-proxy"
	rec := f.post(t, body, f.routeGrant(t, "org-a", "project-1", "us-proxy"))
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
}

func TestCreateTaskFromPromptRejectsMalformedRouteName(t *testing.T) {
	f := newBrowserEgressFixture(t, "org-a=uk-proxy")
	body := baseBody()
	body["browser_egress"] = "../uk-proxy"
	rec := f.post(t, body, "")
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
}

func TestCreateTaskFromPromptFailsClosedOnInvalidEnrollmentConfig(t *testing.T) {
	f := newBrowserEgressFixture(t, ":project-1=uk-proxy")
	body := baseBody()
	body["browser_egress"] = "uk-proxy"
	rec := f.post(t, body, f.grant(t, "", "project-1"))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
}

func TestCreateTaskFromPromptRejectsRouteWithoutValidGrant(t *testing.T) {
	cases := []struct {
		name  string
		grant func(f *browserEgressFixture) string
	}{
		{"no grant (same user, same project, plain request)", func(*browserEgressFixture) string { return "" }},
		{"unsigned header", func(*browserEgressFixture) string { return "helixos" }},
		{"grant for another project", func(f *browserEgressFixture) string { return f.grant(t, "org-a", "project-2") }},
		{"grant for another tenant", func(f *browserEgressFixture) string { return f.grant(t, "org-b", "project-1") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newBrowserEgressFixture(t, "org-a=uk-proxy", "org-b=uk-proxy")
			f.project.OrganizationID = "org-a"
			// No CreateSpecTask expectation: any attempt to persist fails the test.
			body := baseBody()
			body["browser_egress"] = "uk-proxy"
			rec := f.post(t, body, tc.grant(f))
			require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		})
	}
}

// Clones are app-side tasks: a routed source never makes a routed clone.
func TestCloneTaskToProjectDoesNotCopyBrowserEgressRoute(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	server := &HelixAPIServer{Store: mockStore}
	source := &types.SpecTask{
		ID: "source-task", ProjectID: "project-1", Name: "Recruit run",
		BrowserEgressRoute: "uk-proxy",
		SandboxRuntime:     types.SandboxRuntimeHeadlessUbuntu,
	}
	mockStore.EXPECT().GetProject(gomock.Any(), "project-1").Return(&types.Project{ID: "project-1", OrganizationID: "org-a"}, nil)
	mockStore.EXPECT().GetLatestDesignReview(gomock.Any(), source.ID).Return(nil, store.ErrNotFound)
	mockStore.EXPECT().IncrementGlobalTaskNumber(gomock.Any()).Return(7, nil)
	var created *types.SpecTask
	mockStore.EXPECT().CreateSpecTask(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, task *types.SpecTask) error {
		created = task
		return nil
	})
	_, err := server.cloneTaskToProject(context.Background(), source, "project-1", "group-1", "user-1", "user@example.com", false, false, testUserTurn)
	require.NoError(t, err)
	require.NotNil(t, created)
	require.Equal(t, types.BrowserEgressDirect, types.EffectiveBrowserEgressRoute(created.BrowserEgressRoute))
}
