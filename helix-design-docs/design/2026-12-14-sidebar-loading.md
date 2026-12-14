# Sidebar loading boundaries

Date: 2026-12-14.

The sidebar has two separate loading boundaries. A compact, authorized project
inventory determines which project groups belong in the first paint. Detail
queries then load chat, task and repository rows only for groups the user has
expanded and that are visible in the sidebar. An active search deliberately
opens the discovery path for groups outside the viewport.

Project chat uses one shared session predicate for the summary and direct
project listings. A session is task-owned when its task metadata identifies a
task or a persisted task points to the planning session; incomplete metadata
must not turn task history into a plain chat or bypass task archive and
assignee rules. Unscoped session history keeps its broader behavior.

The inventory is served by the typed `GET /api/v1/projects/sidebar-summary`
response. It carries the small set of fields needed for project names, chooser
search, branch details and ordering. A bulk store query marks active or
archived work for an optional member filter before groups mount. Full project
statistics, scripts and configuration stay outside this response.

The inventory is keyed by authenticated user, canonical organization, member
filter and archive mode. The server resolves organization references, checks
membership, applies visible project authorization and preserves project-scoped
key confinement. Mutations that change inventory or matching work invalidate
the summary. The observer node stays mounted while empty search results are
resolved so clearing a search cannot strand a group that needs discovery.

The organization Projects page treats pin state as part of its first paint:
cards remain in their loading state until the initial project and pin queries
are ready. This prevents pinned cards from moving after an unpinned list has
already appeared.

Implementation pointers:

- Summary route and authorization: [project handlers](../../api/pkg/server/project_handlers.go), [route registration](../../api/pkg/server/server.go), and [project store queries](../../api/pkg/store/store_projects.go).
- Shared project-chat session predicate: [session store queries](../../api/pkg/store/store_sessions.go).
- Summary shape: [project types](../../api/pkg/types/project.go).
- Sidebar query and detail boundary: [project service](../../frontend/src/services/projectService.ts), [sidebar](../../frontend/src/components/session/ProjectChatSidebar.tsx), and [group](../../frontend/src/components/session/ProjectChatGroup.tsx).
- Pin first-paint boundary: [Projects page](../../frontend/src/pages/Projects.tsx) and [project list](../../frontend/src/components/project/ProjectsListView.tsx).

The root [frontend loading boundaries](2026-12-14-frontend-loading.md) document
carries the app-wide loading principles. This leaf records the sidebar
contract; source code remains authoritative for current fields and timing.

Verification covered the compact store and server authorization paths, frontend
type checks and production build, and a local browser fixture for collapsed,
visible and offscreen groups. The fixture confirmed that offscreen groups make
no detail requests until they enter view. Deployed Meta behavior and the user's
low-bandwidth connection remain unverified.
