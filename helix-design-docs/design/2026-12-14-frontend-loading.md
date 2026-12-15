# Frontend loading boundaries

Date: 2026-12-14.

The authenticated application pays for the shell and the route it is showing.
The authentication shell stays separate from application contexts, while
authenticated pages load editors, terminals, desktop views, repository flows,
charts and syntax grammars at the route or interaction that needs them.
Shared library chunks must not pull those dependencies back into the login
entry; inspect the production dependency graph when changing chunk boundaries.

Optional shell panels follow the same visibility and viewport boundary: do not
load a panel module until that panel is visible in the current layout. Keep a
visible panel's Suspense fallback local to that panel so sibling page content
stays mounted and usable while the panel loads.

Visibility-gated queries follow the same boundary: offscreen usage cards and
execution charts do not start work, and cached values remain visible during a
failed refresh. Data that can cross users or organizations is keyed by the
authenticated user and canonical organization; unresolved transitions hide the
previous result and reject stale responses.

Lazy dialogs retain their mounted lifecycle after first use when close
transitions or drafts depend on it. Streaming Markdown coalesces intermediate
updates, flushes final text immediately, and reprocesses unchanged text when
citation maps, document URLs or retrieval context change.

Brand images on startup surfaces are imported through the bundler, so they get
hashed immutable URLs. They are sized for their largest rendered use at 2×.
`index.html` loads no third-party font CSS: app fonts come from `TYPOGRAPHY`
and the self-hosted `@fontsource-variable` imports. Evidence is in
[frontend startup residual asset trim](2026-12-15-frontend-startup-trim.md).

Focused tests cover lazy surfaces, scoped queries, visibility reads, streamed
Markdown and syntax aliases. A production build and TypeScript check are
required before merging. Browser smoke checks against a read-only fixture do
not establish deployed India latency, CDN behavior or desktop streaming health.

The sidebar-specific loading contract is documented in the
[sidebar loading boundaries](2026-12-14-sidebar-loading.md) leaf.
