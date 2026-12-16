package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	authpkg "github.com/helixml/helix/api/pkg/auth"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
)

// Two tenants for GET /api/v1/organizations: org_a and org_b. The list is the
// only route touched by the viewer_role change; it has no write verbs and no
// per-object path, so the cross-tenant checks are: what each caller can see,
// what role it is told it has, and that nothing is written (the gomock store
// is strict — any unexpected call, including a write, fails the test).

type orgListFixture struct {
	orgs        map[string]*types.Organization
	memberships map[string][]*types.OrganizationMembership // by user id
	// projectCounts are org-wide totals; org_b has none so it must report 0.
	projectCounts map[string]int64
}

func newOrgListFixture() orgListFixture {
	return orgListFixture{
		orgs: map[string]*types.Organization{
			// Owner is the creator. usr_former created org_a but has since been
			// demoted to member; the list must not report them as owner.
			"org_a": {ID: "org_a", Name: "tenant-a", Owner: "usr_former"},
			"org_b": {ID: "org_b", Name: "tenant-b", Owner: "usr_b_owner"},
		},
		memberships: map[string][]*types.OrganizationMembership{
			"usr_a_owner":  {{OrganizationID: "org_a", UserID: "usr_a_owner", Role: types.OrganizationRoleOwner}},
			"usr_a_member": {{OrganizationID: "org_a", UserID: "usr_a_member", Role: types.OrganizationRoleMember}},
			"usr_former":   {{OrganizationID: "org_a", UserID: "usr_former", Role: types.OrganizationRoleMember}},
			"usr_b_owner":  {{OrganizationID: "org_b", UserID: "usr_b_owner", Role: types.OrganizationRoleOwner}},
			"usr_both": {
				{OrganizationID: "org_a", UserID: "usr_both", Role: types.OrganizationRoleOwner},
				{OrganizationID: "org_b", UserID: "usr_both", Role: types.OrganizationRoleMember},
			},
			"usr_admin": {{OrganizationID: "org_b", UserID: "usr_admin", Role: types.OrganizationRoleMember}},
		},
		projectCounts: map[string]int64{"org_a": 3},
	}
}

func (f orgListFixture) expect(st *store.MockStore) {
	st.EXPECT().ListOrganizationMemberships(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ any, q *store.ListOrganizationMembershipsQuery) ([]*types.OrganizationMembership, error) {
			return f.memberships[q.UserID], nil
		}).AnyTimes()
	st.EXPECT().GetOrganization(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ any, q *store.GetOrganizationQuery) (*types.Organization, error) {
			org, ok := f.orgs[q.ID]
			if !ok {
				return nil, store.ErrNotFound
			}
			copied := *org
			return &copied, nil
		}).AnyTimes()
	st.EXPECT().ListOrganizations(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ any, q *store.ListOrganizationsQuery) ([]*types.Organization, error) {
			ids := []string{"org_a", "org_b"}
			if q.IDs != nil {
				ids = q.IDs
			}
			out := []*types.Organization{}
			for _, id := range ids {
				if org, ok := f.orgs[id]; ok {
					copied := *org
					out = append(out, &copied)
				}
			}
			return out, nil
		}).AnyTimes()
	st.EXPECT().GetProjectCountsByOrganization(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ any, ids []string) (map[string]int64, error) {
			out := map[string]int64{}
			for _, id := range ids {
				if n, ok := f.projectCounts[id]; ok {
					out[id] = n
				}
			}
			return out, nil
		}).AnyTimes()
}

func callListOrganizations(t *testing.T, caller types.User) map[string]types.Organization {
	t.Helper()
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	newOrgListFixture().expect(st)
	server := &HelixAPIServer{Store: st}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/organizations", nil)
	req = req.WithContext(setRequestUser(req.Context(), caller))
	rec := httptest.NewRecorder()
	server.listOrganizations(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var orgs []types.Organization
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &orgs))
	byID := map[string]types.Organization{}
	for _, org := range orgs {
		byID[org.ID] = org
	}
	require.Len(t, byID, len(orgs), "duplicate org in list")
	return byID
}

type wantOrg struct {
	member bool
	role   types.OrganizationRole
}

var wantProjectCount = map[string]int{"org_a": 3, "org_b": 0}

func TestListOrganizationsViewerRoleAcrossTenants(t *testing.T) {
	cases := []struct {
		name   string
		caller types.User
		want   map[string]wantOrg
	}{
		{"tenant A owner sees only A as owner", types.User{ID: "usr_a_owner"},
			map[string]wantOrg{"org_a": {true, types.OrganizationRoleOwner}}},
		{"tenant A low-role member sees only A as member", types.User{ID: "usr_a_member"},
			map[string]wantOrg{"org_a": {true, types.OrganizationRoleMember}}},
		{"former owner (still org creator) is reported by current role", types.User{ID: "usr_former"},
			map[string]wantOrg{"org_a": {true, types.OrganizationRoleMember}}},
		{"tenant B owner sees only B", types.User{ID: "usr_b_owner"},
			map[string]wantOrg{"org_b": {true, types.OrganizationRoleOwner}}},
		{"user without memberships sees nothing", types.User{ID: "usr_nobody"},
			map[string]wantOrg{}},
		{"member of both sees each role", types.User{ID: "usr_both"},
			map[string]wantOrg{
				"org_a": {true, types.OrganizationRoleOwner},
				"org_b": {true, types.OrganizationRoleMember},
			}},
		{"key scoped to org B sees only B even though owner of A", types.User{
			ID: "usr_both", OrganizationID: "org_b", TokenType: types.TokenTypeAPIKey,
		}, map[string]wantOrg{"org_b": {true, types.OrganizationRoleMember}}},
		{"key scoped to an org the caller is not in sees nothing", types.User{
			ID: "usr_a_owner", OrganizationID: "org_b", TokenType: types.TokenTypeAPIKey,
		}, map[string]wantOrg{}},
		{"admin sees every org; non-member org has no role", types.User{ID: "usr_admin", Admin: true},
			map[string]wantOrg{
				"org_a": {false, ""},
				"org_b": {true, types.OrganizationRoleMember},
			}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := callListOrganizations(t, tc.caller)
			require.Len(t, got, len(tc.want), "visible orgs: %v", got)
			for id, want := range tc.want {
				org, ok := got[id]
				require.True(t, ok, "expected %s to be listed", id)
				require.Equal(t, want.member, org.Member, "%s member", id)
				require.Equal(t, want.role, org.ViewerRole, "%s viewer_role", id)
				require.Equal(t, wantProjectCount[id], org.ProjectCount, "%s project_count", id)
			}
		})
	}
}

// An absent role must be absent on the wire, not "", so clients can't confuse
// "not a member" with a role value.
func TestListOrganizationsOmitsViewerRoleForAdminNonMember(t *testing.T) {
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	newOrgListFixture().expect(st)
	server := &HelixAPIServer{Store: st}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/organizations", nil)
	req = req.WithContext(setRequestUser(req.Context(), types.User{ID: "usr_admin", Admin: true}))
	rec := httptest.NewRecorder()
	server.listOrganizations(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var raw []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &raw))
	for _, org := range raw {
		if org["id"] == "org_a" {
			_, present := org["viewer_role"]
			require.False(t, present, "viewer_role must be omitted for a non-member")
			return
		}
	}
	t.Fatal("org_a not listed for admin")
}

// Waitlisted and deactivated accounts are refused by the auth middleware
// before the handler runs, so they never see the list or their roles.
func TestListOrganizationsRefusesInactiveAccounts(t *testing.T) {
	for state, set := range accountStates {
		t.Run(state, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			st := store.NewMockStore(ctrl)
			user := &types.User{ID: "usr_a_owner"}
			set(user)
			st.EXPECT().GetUserSession(gomock.Any(), "session-123").Return(&types.UserSession{
				ID: "session-123", UserID: user.ID, ExpiresAt: time.Now().Add(time.Hour), LastUsedAt: time.Now(),
			}, nil)
			st.EXPECT().GetUser(gomock.Any(), &store.GetUserQuery{ID: user.ID}).Return(user, nil).AnyTimes()
			// No ListOrganizationMemberships / GetOrganization expectation:
			// reaching the handler fails the test.

			auth := newAuthMiddleware(nil, nil, st, authMiddlewareConfig{}, nil, authpkg.NewSessionManager(st, nil, nil))
			auth.lastSeenCache.Store(user.ID, time.Now())
			server := &HelixAPIServer{Store: st}

			req := httptest.NewRequest(http.MethodGet, "/api/v1/organizations", nil)
			req.AddCookie(&http.Cookie{Name: authpkg.SessionCookieName, Value: "session-123"})
			rec := httptest.NewRecorder()
			auth.extractMiddleware(http.HandlerFunc(server.listOrganizations)).ServeHTTP(rec, req)

			require.Equal(t, http.StatusForbidden, rec.Code)
			require.Contains(t, rec.Body.String(), user.AccountAccessError().Error())
		})
	}
}

// The Projects page now starts GET /projects?organization_id=<org> as soon as
// the org list resolves. listOrganizationProjects must still resolve the org
// via lookupOrg and refuse non-members before listing anything.
func TestListOrganizationProjectsRefusesOtherTenant(t *testing.T) {
	for _, orgRef := range []string{"org_a", "tenant-a"} {
		t.Run(orgRef, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			st := store.NewMockStore(ctrl)
			st.EXPECT().GetOrganization(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ any, q *store.GetOrganizationQuery) (*types.Organization, error) {
					if q.ID == "org_a" || q.Name == "tenant-a" {
						return &types.Organization{ID: "org_a", Name: "tenant-a"}, nil
					}
					return nil, store.ErrNotFound
				}).AnyTimes()
			st.EXPECT().GetOrganizationMembership(gomock.Any(), gomock.Any()).Return(nil, store.ErrNotFound).AnyTimes()
			// No ListProjects expectation: listing for a non-member fails the test.
			server := &HelixAPIServer{Store: st}

			_, httpErr := server.listOrganizationProjects(t.Context(), &types.User{ID: "usr_b_owner"}, orgRef)
			require.NotNil(t, httpErr)
			require.Equal(t, http.StatusForbidden, httpErr.StatusCode)
		})
	}
}
