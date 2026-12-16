# GET /api/v1/organizations: project-count and org-lookup N+1 (2026-12-15)

Phase C of the frontend startup performance work. This covers server-side API cost only.
It excludes browser, network, response transfer and UI readiness, and it does not claim
this endpoint is the remaining startup bottleneck.

## Setup

- Source: `ccb4c43e2` (main after the org roster change in https://github.com/helixml/helix/pull/3750) as "before"; this branch as "after".
- Postgres 17.12 (`postgres:17-alpine`) on loopback; a fresh database per test process (`store.GetTestDB`), fully migrated.
- Go 1.25.4, AMD EPYC 7443P, 30 cores.
- Harness: `TestMeasureListOrganizationsQueries` in `api/pkg/server/organization_list_project_counts_test.go`.
  - Calls the real `listOrganizations` handler in-process (`httptest`) against the real `PostgresStore`.
  - GORM query/row/raw callbacks count every SQL statement sent while the handler runs. The org store shares the same `*gorm.DB`, so its statements are counted too.
  - Per cell: seed the data, `ANALYZE`, 3 warm-up calls, then 30 measured calls. Handler time is wall-clock around the handler call, including JSON encoding.
- Dataset: N orgs with P projects each. Every fifth org has no projects.
- Callers:
  - `admin`: an admin who is a member of one org.
  - `member`: a low-role member of all N orgs, the worst case for a non-admin.
  - `nobody`: a user with no memberships.
  - `scoped_key`: an API key scoped to one org, whose owner is a member of all N orgs.
- Reproduce: `HELIX_MEASURE_ORG_LIST=30 POSTGRES_HOST=… go test ./pkg/server -run TestMeasureListOrganizationsQueries -v`

## Finding (before)

- Admin: 3 + N statements. That is the memberships list, its `Preload("User")`, `ListOrganizations`, and one `COUNT(*)` per org.
- Non-admin member: 2 + 2N statements, because it also runs `GetOrganization` for each membership.
- At 200 orgs: admin p50 is 32–44 ms and p95 47–67 ms; member p50 is 67–82 ms and p95 103–147 ms.
- Up to 10 orgs every caller is under 5 ms. So this is material only for admins and users with tens of orgs or more, and it grows linearly from there.
- These timings are on loopback, at roughly 0.15 ms per round trip. With a network hop to the database each statement costs one more round trip, so the before numbers would grow by N × RTT.

## Change

- The store gains `GetProjectCountsByOrganization(orgIDs)`. It runs one `SELECT organization_id, count(*) … WHERE organization_id IN ? GROUP BY organization_id` on the existing `idx_projects_organization_id` index. GORM's soft-delete scope still applies, exactly as it does for `GetProjectsCount`.
- `ListOrganizationsQuery` (orgstore) gains `IDs`. A non-nil empty list matches nothing.
- The handler's non-admin path filters memberships first: for an org-scoped key, only the key's org. It then loads those orgs with one `ListOrganizations{IDs}` call and keeps membership order. Missing or soft-deleted orgs are skipped, as the `ErrNotFound` skip did before.
- `populateOrgProjectCounts` makes one batched call for orgs that have already been filtered. On error it logs and leaves counts at 0, the same best-effort behaviour as before.

## Results (same dataset, before → after)

| orgs | projects/org | caller | orgs returned | SQL statements before → after | handler p50 before → after | handler p95 before → after |
|---|---|---|---|---|---|---|
| 1 | 0 | admin | 1 | 4 → 4 | 589µs → 662µs | 1.026ms → 861µs |
| 1 | 0 | member | 1 | 4 → 4 | 591µs → 640µs | 659µs → 709µs |
| 1 | 0 | nobody | 0 | 1 → 1 | 136µs → 126µs | 154µs → 144µs |
| 1 | 0 | scoped_key | 1 | 4 → 4 | 577µs → 554µs | 625µs → 606µs |
| 1 | 5 | admin | 1 | 4 → 4 | 604µs → 658µs | 647µs → 932µs |
| 1 | 5 | member | 1 | 4 → 4 | 617µs → 886µs | 662µs → 1.102ms |
| 1 | 5 | nobody | 0 | 1 → 1 | 134µs → 148µs | 146µs → 175µs |
| 1 | 5 | scoped_key | 1 | 4 → 4 | 636µs → 602µs | 727µs → 714µs |
| 1 | 50 | admin | 1 | 4 → 4 | 592µs → 624µs | 906µs → 939µs |
| 1 | 50 | member | 1 | 4 → 4 | 585µs → 613µs | 928µs → 780µs |
| 1 | 50 | nobody | 0 | 1 → 1 | 129µs → 140µs | 147µs → 185µs |
| 1 | 50 | scoped_key | 1 | 4 → 4 | 588µs → 621µs | 633µs → 753µs |
| 10 | 0 | admin | 10 | 13 → 4 | 2.038ms → 908µs | 3.318ms → 988µs |
| 10 | 0 | member | 10 | 22 → 4 | 3.295ms → 958µs | 3.661ms → 1.265ms |
| 10 | 0 | nobody | 0 | 1 → 1 | 134µs → 191µs | 154µs → 235µs |
| 10 | 0 | scoped_key | 1 | 4 → 4 | 858µs → 877µs | 1.036ms → 1.005ms |
| 10 | 5 | admin | 10 | 13 → 4 | 2.054ms → 996µs | 2.686ms → 1.249ms |
| 10 | 5 | member | 10 | 22 → 4 | 3.256ms → 751µs | 3.511ms → 1.239ms |
| 10 | 5 | nobody | 0 | 1 → 1 | 138µs → 134µs | 153µs → 151µs |
| 10 | 5 | scoped_key | 1 | 4 → 4 | 624µs → 631µs | 676µs → 654µs |
| 10 | 50 | admin | 10 | 13 → 4 | 2.252ms → 879µs | 2.61ms → 1.267ms |
| 10 | 50 | member | 10 | 22 → 4 | 3.951ms → 1.229ms | 4.88ms → 1.307ms |
| 10 | 50 | nobody | 0 | 1 → 1 | 171µs → 148µs | 193µs → 163µs |
| 10 | 50 | scoped_key | 1 | 4 → 4 | 880µs → 695µs | 995µs → 834µs |
| 50 | 0 | admin | 50 | 53 → 4 | 10.655ms → 1.124ms | 13.591ms → 1.642ms |
| 50 | 0 | member | 50 | 102 → 4 | 21.284ms → 1.272ms | 26.883ms → 1.929ms |
| 50 | 0 | nobody | 0 | 1 → 1 | 150µs → 142µs | 172µs → 164µs |
| 50 | 0 | scoped_key | 1 | 4 → 4 | 1.26ms → 817µs | 1.362ms → 951µs |
| 50 | 5 | admin | 50 | 53 → 4 | 8.014ms → 1.356ms | 10.479ms → 1.63ms |
| 50 | 5 | member | 50 | 102 → 4 | 16.829ms → 1.57ms | 21.675ms → 1.733ms |
| 50 | 5 | nobody | 0 | 1 → 1 | 257µs → 121µs | 286µs → 133µs |
| 50 | 5 | scoped_key | 1 | 4 → 4 | 1.544ms → 720µs | 1.835ms → 779µs |
| 50 | 50 | admin | 50 | 53 → 4 | 8.663ms → 2.488ms | 11.972ms → 2.722ms |
| 50 | 50 | member | 50 | 102 → 4 | 26.413ms → 2.148ms | 29.677ms → 2.85ms |
| 50 | 50 | nobody | 0 | 1 → 1 | 119µs → 129µs | 142µs → 154µs |
| 50 | 50 | scoped_key | 1 | 4 → 4 | 956µs → 838µs | 1.281ms → 1.245ms |
| 200 | 0 | admin | 200 | 203 → 4 | 44.418ms → 3.607ms | 67.031ms → 4.455ms |
| 200 | 0 | member | 200 | 402 → 4 | 81.532ms → 4.464ms | 118.37ms → 5.804ms |
| 200 | 0 | nobody | 0 | 1 → 1 | 173µs → 126µs | 189µs → 168µs |
| 200 | 0 | scoped_key | 1 | 4 → 4 | 1.22ms → 1.84ms | 1.345ms → 2.119ms |
| 200 | 5 | admin | 200 | 203 → 4 | 35.313ms → 5.073ms | 51.423ms → 5.706ms |
| 200 | 5 | member | 200 | 402 → 4 | 67.537ms → 4.831ms | 102.575ms → 8.885ms |
| 200 | 5 | nobody | 0 | 1 → 1 | 258µs → 194µs | 294µs → 252µs |
| 200 | 5 | scoped_key | 1 | 4 → 4 | 2.285ms → 2.056ms | 2.726ms → 3.225ms |
| 200 | 50 | admin | 200 | 203 → 4 | 31.797ms → 6.289ms | 47.01ms → 7.753ms |
| 200 | 50 | member | 200 | 402 → 4 | 67.43ms → 7.254ms | 146.906ms → 8.313ms |
| 200 | 50 | nobody | 0 | 1 → 1 | 118µs → 161µs | 141µs → 192µs |
| 200 | 50 | scoped_key | 1 | 4 → 4 | 998µs → 1.552ms | 1.099ms → 1.961ms |

`orgs returned` was identical before and after in every cell (the comparison script asserts it).

## Gotcha: planner statistics

The first after run did not `ANALYZE` the freshly bulk-loaded tables. At 200 orgs × 50 projects
the grouped count then took about 52 ms, no better than before. `EXPLAIN ANALYZE` with
statistics shows an index-only scan on `idx_projects_organization_id` that finishes in 1.6 ms
for 8,000 rows. Long-lived production tables have statistics, so both runs above use `ANALYZE`
after seeding.
