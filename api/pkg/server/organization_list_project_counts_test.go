package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
)

// Postgres-backed checks for GET /api/v1/organizations project counts. They
// run the real handler against the real store so the SQL statement count is
// what Postgres actually sees, not what a mock was told to expect.

var (
	sqlCounterOnce sync.Once
	sqlCounting    atomic.Bool
	sqlStatements  atomic.Int64
	sqlNanos       atomic.Int64
)

const sqlStartKey = "orglist_test:start"

func installSQLCounter(t *testing.T, db *gorm.DB) {
	t.Helper()
	sqlCounterOnce.Do(func() {
		before := func(tx *gorm.DB) {
			if sqlCounting.Load() {
				tx.InstanceSet(sqlStartKey, time.Now())
			}
		}
		after := func(tx *gorm.DB) {
			if !sqlCounting.Load() {
				return
			}
			sqlStatements.Add(1)
			if v, ok := tx.InstanceGet(sqlStartKey); ok {
				sqlNanos.Add(int64(time.Since(v.(time.Time))))
			}
		}
		cb := db.Callback()
		require.NoError(t, cb.Query().Before("gorm:query").Register("orglist_test:before_query", before))
		require.NoError(t, cb.Query().After("gorm:after_query").Register("orglist_test:after_query", after))
		require.NoError(t, cb.Row().Before("gorm:row").Register("orglist_test:before_row", before))
		require.NoError(t, cb.Row().After("gorm:row").Register("orglist_test:after_row", after))
		require.NoError(t, cb.Raw().Before("gorm:raw").Register("orglist_test:before_raw", before))
		require.NoError(t, cb.Raw().After("gorm:raw").Register("orglist_test:after_raw", after))
	})
}

type orgListDataset struct {
	orgIDs   []string
	counts   map[string]int
	adminID  string
	memberID string // low-role member of every org
	nobodyID string
	cleanup  func()
}

// seedOrgListDataset creates nOrgs orgs. Every fifth org has no projects; the
// rest have perOrg projects each. The member user is a low-role member of
// every org; the admin user belongs to the first org only.
func seedOrgListDataset(t testing.TB, st *store.PostgresStore, nOrgs, perOrg int) orgListDataset {
	t.Helper()
	db := st.GetDB()
	suffix := system.GenerateID()
	ds := orgListDataset{
		counts:   map[string]int{},
		adminID:  "usr_ol_admin_" + suffix,
		memberID: "usr_ol_member_" + suffix,
		nobodyID: "usr_ol_nobody_" + suffix,
	}
	users := []*types.User{}
	for _, id := range []string{ds.adminID, ds.memberID, ds.nobodyID} {
		users = append(users, &types.User{ID: id, Email: id + "@example.com", Username: id})
	}
	require.NoError(t, db.Create(&users).Error)

	orgs := []*types.Organization{}
	memberships := []*types.OrganizationMembership{}
	projects := []*types.Project{}
	for i := 0; i < nOrgs; i++ {
		id := fmt.Sprintf("org_ol_%s_%03d", suffix, i)
		ds.orgIDs = append(ds.orgIDs, id)
		orgs = append(orgs, &types.Organization{ID: id, Name: id, DisplayName: id, Owner: ds.adminID})
		memberships = append(memberships, &types.OrganizationMembership{OrganizationID: id, UserID: ds.memberID, Role: types.OrganizationRoleMember})
		if i == 0 {
			memberships = append(memberships, &types.OrganizationMembership{OrganizationID: id, UserID: ds.adminID, Role: types.OrganizationRoleOwner})
		}
		n := perOrg
		if i%5 == 4 {
			n = 0
		}
		ds.counts[id] = n
		for j := 0; j < n; j++ {
			projects = append(projects, &types.Project{
				ID: fmt.Sprintf("prj_ol_%s_%03d_%03d", suffix, i, j), Name: "p", UserID: ds.memberID, OrganizationID: id,
			})
		}
	}
	require.NoError(t, db.CreateInBatches(&orgs, 500).Error)
	require.NoError(t, db.CreateInBatches(&memberships, 500).Error)
	if len(projects) > 0 {
		require.NoError(t, db.CreateInBatches(&projects, 1000).Error)
	}

	ds.cleanup = func() {
		db.Unscoped().Where("organization_id IN ?", ds.orgIDs).Delete(&types.Project{})
		db.Where("organization_id IN ?", ds.orgIDs).Delete(&types.OrganizationMembership{})
		db.Unscoped().Where("id IN ?", ds.orgIDs).Delete(&types.Organization{})
		db.Where("id IN ?", []string{ds.adminID, ds.memberID, ds.nobodyID}).Delete(&types.User{})
	}
	return ds
}

type orgListCall struct {
	orgs       []types.Organization
	statements int64
	dbTime     time.Duration
	handler    time.Duration
}

func callListOrganizationsPostgres(t testing.TB, server *HelixAPIServer, caller types.User) orgListCall {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/organizations", nil)
	req = req.WithContext(setRequestUser(context.Background(), caller))
	rec := httptest.NewRecorder()

	sqlStatements.Store(0)
	sqlNanos.Store(0)
	sqlCounting.Store(true)
	start := time.Now()
	server.listOrganizations(rec, req)
	elapsed := time.Since(start)
	sqlCounting.Store(false)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var orgs []types.Organization
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &orgs))
	return orgListCall{orgs: orgs, statements: sqlStatements.Load(), dbTime: time.Duration(sqlNanos.Load()), handler: elapsed}
}

func requirePostgres(t *testing.T) *store.PostgresStore {
	t.Helper()
	if os.Getenv("POSTGRES_HOST") == "" {
		t.Skip("POSTGRES_HOST not set; skipping Postgres-backed test")
	}
	st := store.GetTestDB()
	installSQLCounter(t, st.GetDB())
	return st
}

type orgListCaller struct {
	name string
	user func(ds orgListDataset) types.User
}

var orgListCallers = []orgListCaller{
	{"admin", func(ds orgListDataset) types.User { return types.User{ID: ds.adminID, Admin: true} }},
	{"member", func(ds orgListDataset) types.User { return types.User{ID: ds.memberID} }},
	{"nobody", func(ds orgListDataset) types.User { return types.User{ID: ds.nobodyID} }},
	{"scoped_key", func(ds orgListDataset) types.User {
		return types.User{ID: ds.memberID, OrganizationID: ds.orgIDs[0], TokenType: types.TokenTypeAPIKey}
	}},
}

// TestMeasureListOrganizationsQueries prints SQL statement counts and timings
// for the org list across dataset sizes and callers. It only runs when
// HELIX_MEASURE_ORG_LIST is set, and expects to be the only test touching the
// database (admins see every org in it):
//
//	HELIX_MEASURE_ORG_LIST=30 go test ./pkg/server -run TestMeasureListOrganizationsQueries -v
func TestMeasureListOrganizationsQueries(t *testing.T) {
	runs, _ := strconv.Atoi(os.Getenv("HELIX_MEASURE_ORG_LIST"))
	if runs <= 0 {
		t.Skip("HELIX_MEASURE_ORG_LIST not set")
	}
	st := requirePostgres(t)
	server := &HelixAPIServer{Store: st}

	pct := func(d []time.Duration, p float64) time.Duration {
		sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
		return d[int(float64(len(d)-1)*p)]
	}
	t.Logf("| orgs | projects/org | caller | orgs returned | SQL statements | handler p50 | handler p95 | DB p50 | DB p95 |")
	t.Logf("|---|---|---|---|---|---|---|---|---|")
	for _, nOrgs := range []int{1, 10, 50, 200} {
		for _, perOrg := range []int{0, 5, 50} {
			ds := seedOrgListDataset(t, st, nOrgs, perOrg)
			// Bulk-loaded tables have no planner statistics until autovacuum
			// runs; production tables do.
			require.NoError(t, st.GetDB().Exec("ANALYZE projects, organizations, organization_memberships, users").Error)
			for _, c := range orgListCallers {
				caller := c.user(ds)
				for i := 0; i < 3; i++ { // warm-up
					callListOrganizationsPostgres(t, server, caller)
				}
				var handler, db []time.Duration
				var last orgListCall
				for i := 0; i < runs; i++ {
					last = callListOrganizationsPostgres(t, server, caller)
					handler = append(handler, last.handler)
					db = append(db, last.dbTime)
				}
				t.Logf("| %d | %d | %s | %d | %d | %s | %s | %s | %s |", nOrgs, perOrg, c.name, len(last.orgs), last.statements,
					pct(handler, 0.5).Round(time.Microsecond), pct(handler, 0.95).Round(time.Microsecond),
					pct(db, 0.5).Round(time.Microsecond), pct(db, 0.95).Round(time.Microsecond))
			}
			ds.cleanup()
		}
	}
}

// Against Postgres: every caller sees exactly the orgs it may see, with the
// org-wide project count, and the number of SQL statements does not grow with
// the number of orgs.
func TestListOrganizationsProjectCountsPostgres(t *testing.T) {
	st := requirePostgres(t)
	server := &HelixAPIServer{Store: st}

	statements := map[string][]int64{}
	for _, nOrgs := range []int{3, 12} {
		ds := seedOrgListDataset(t, st, nOrgs, 4)
		t.Cleanup(ds.cleanup)

		// A second tenant whose orgs no caller above belongs to.
		other := seedOrgListDataset(t, st, 2, 1)
		t.Cleanup(other.cleanup)

		for _, c := range orgListCallers {
			res := callListOrganizationsPostgres(t, server, c.user(ds))
			statements[c.name] = append(statements[c.name], res.statements)

			got := map[string]types.Organization{}
			for _, org := range res.orgs {
				got[org.ID] = org
			}
			require.Len(t, got, len(res.orgs), "%s: duplicate org", c.name)

			var want []string
			switch c.name {
			case "admin":
				want = append(append(want, ds.orgIDs...), other.orgIDs...)
			case "member":
				want = ds.orgIDs
			case "scoped_key":
				want = ds.orgIDs[:1]
			case "nobody":
				require.Empty(t, res.orgs, "nobody sees no orgs")
			}
			if c.name != "admin" {
				require.Len(t, got, len(want), "%s sees only its own orgs: %v", c.name, got)
			}
			for _, id := range want {
				org, ok := got[id]
				require.True(t, ok, "%s: %s missing", c.name, id)
				wantCount := ds.counts[id]
				if n, ok := other.counts[id]; ok {
					wantCount = n
				}
				require.Equal(t, wantCount, org.ProjectCount, "%s: %s project_count", c.name, id)
				count, err := st.GetProjectsCount(context.Background(), &store.GetProjectsCountQuery{OrganizationID: id})
				require.NoError(t, err)
				require.Equal(t, int(count), org.ProjectCount, "%s: %s matches GetProjectsCount", c.name, id)
			}
			for _, id := range other.orgIDs {
				if c.name != "admin" {
					require.NotContains(t, got, id, "%s must not see another tenant's org", c.name)
				}
			}
			if c.name == "member" || c.name == "scoped_key" {
				for _, org := range res.orgs {
					require.True(t, org.Member, "%s: %s member", c.name, org.ID)
					require.Equal(t, types.OrganizationRoleMember, org.ViewerRole, "%s: %s viewer_role", c.name, org.ID)
				}
			}
		}
	}

	for caller, counts := range statements {
		require.Equal(t, counts[0], counts[1], "%s: SQL statements must not grow with org count (3 orgs vs 12 orgs)", caller)
	}
}
