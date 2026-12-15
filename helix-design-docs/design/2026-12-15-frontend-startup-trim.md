# Frontend startup: residual asset trim

Date: 2026-12-15. Phase D of the frontend startup performance work. It follows
https://github.com/helixml/helix/pull/3738 and does not repeat it.

## Change

- The Helix logo on navigation, onboarding, PWA and provider-icon surfaces
  imports `frontend/src/assets/helix-logo.webp` (256×200, 18,216 B) instead
  of `/img/logo.png` (900×703, 784,756 B). The bundler emits it under
  `/assets/` with a content hash, so it gets the existing immutable cache
  rule. `/img/*` has no explicit cache policy.
- `frontend/index.html` no longer loads the Google Fonts IBM Plex Sans and
  Material Icons stylesheets. `indexHtmlIntegrity.test.ts` loses its Google
  Fonts exemption, so every third-party stylesheet now needs SRI.

Unchanged on purpose:
- `/img/logo.png`, which app-avatar fallbacks in `utils/app(s).ts` use at up
  to 112 px and which external links may reference.
- `login-logo.png`, which #3738 already optimised.
- The Sora, DM Sans and JetBrains Mono fontsource imports.
- `vite.config.ts`.

## Evidence that the fonts were unused

- `frontend/src`, `index.html` and the whole production `dist` contain no
  reference to `IBM Plex`, `Material Icons`, `material-icons`, a
  `baseClassName` or the MUI `<Icon>` ligature component. The `<Icon size=…>`
  matches are Lucide components passed as props.
- In the browser on login, the app shell and Projects, `document.fonts`
  reported no loaded face from either family. Every computed `font-family`
  resolved to the `TYPOGRAPHY` system stack or `monospace`.
- The shell CSP does not restrict style or font origins, so no CSP change is
  needed.

## Logo fidelity

The new asset is a Lanczos downscale of the 900 px master, saved as lossy WebP
q90 with lossless alpha.
- **Rejected alternatives:** a 256-colour PNG banded (99th-percentile error
  110/255); a full-colour 256 px PNG is 87 KB; q95 WebP gained almost nothing
  for +2.5 KB.
- **Rendered comparison:** at 2× DPR the before/after crops of every startup
  placement (nav 28×28 and 38×30, chat header 22×18, onboarding 18×18) differ
  by a mean of 1.2–3.8/255 in both dark and light themes. 0.5–2.3% of pixels
  differ by more than 32, all at anti-aliased edges.
- **Not screenshotted:** InstallPWA (48×48, phones only) and the provider
  avatars (16–32 px). Their sizes are within the asset's 2× budget.

## Method

- **Artifacts:** a production `vite build` of `origin/main` 6e3bdc662 (before)
  and of this change (after). Both were served by the local API in
  `FRONTEND_URL=/www` mode, which is not a deployment.
- **Browser:** each run used a fresh named `agent-browser` session with no
  cookies, then a password login.
- **Collector:** a CDP collector attached to that browser applied 2 Mbit/s
  up and down, 180 ms latency, no CPU throttle and cache disabled.
- **Fixture:** 20 synthetic projects in one org.
- **Readiness marks:** login is the "Sign in" button; shell is the
  `View projects` nav item; Projects is `fixture-project-20` rendered.
- **Runs:** 6 per arm. Runs 4–6 were interleaved (before, after, before, …)
  by swapping `dist` to cancel environment drift.

Local `http://localhost` is HTTP/1.1 (6 connections per host) and the API
does not compress. "Served" bytes below are therefore uncompressed, and the
gzip-equivalent figure is computed from the exact `dist` files. Absolute times
are not a proxy for SaaS or India latency.

## Results

Median of 6 runs per arm:

| Route | Metric | Before | After |
|---|---|---|---|
| Login | requests | 13 | 11 |
| Login | served bytes | 843,194 | 840,690 |
| Login | ready | 4,435 ms | 4,210 ms |
| Shell + Projects | requests | 144 | 142 |
| Shell + Projects | served bytes | 2,392,353 | 1,623,616 |
| Shell + Projects | static gzip-equivalent | 1,259,860 | 493,302 |
| Shell | ready | 6,176 ms | 5,954 ms |
| Projects | ready | 11,957 ms | 10,320 ms |

- **Interleaved pairs:** Projects readiness went 11,961→10,845,
  11,953→10,210 and 11,261→9,687 ms. After was faster in every pair.
- **Login outlier:** in one baseline run the two Google Fonts stylesheets
  stalled for 10.6 s. They were render-blocking `<link>`s in `<head>`, so the
  module entry waited behind them and login readiness reached 11,476 ms.
  Removing them takes a third-party origin off the critical path. The login
  median barely moves because that origin is usually fast.

## Waterfall review and preloads

No preload was added. In both arms:
1. **Document and entry, 0–3.3 s.** The 702 KB uncompressed entry dominates.
2. **AppShell and about 50 dependencies, all starting within 10 ms at
   3.36 s.** Vite's own `modulepreload` already flattens the graph.
3. **The Projects route chunk and about 45 dependencies, starting together at
   5.61 s, after AppShell runs.** This is the only serial chunk step. A static
   preload in `index.html` would pull route code into login and every other
   route. A route-aware prefetch can't be judged on HTTP/1.1 without
   compression; it needs deployed (HTTP/2 + gzip) evidence first.
4. **A serial API chain of about 1.8 s before Projects renders:**
   auth/config → org settings/user → organizations → members → org, roles
   and teams → projects. Then a per-project `/usage` fanout. This belongs to
   the org roster and project-count tasks, not to asset trimming.

`providers/detect-local` and `provider-endpoints` run alongside the chain and
do not gate the Projects UI, so admin provider discovery was not changed.

## Caching (after)

| Path | Cache-Control |
|---|---|
| `/`, SPA routes | `no-cache, no-store, must-revalidate` |
| `/assets/helix-logo-*.webp` | `public, max-age=31536000, immutable` |
| `/api/v1/*` | `no-store` |
| `/img/*` | none (unchanged) |

## Candidates left out (not proven here)

- `/img/favicon.png` is 41,126 B (180×180). With the cache disabled it was
  fetched twice on login and once on Projects. CDP reports the initiator only
  as `other`, so the cause and whether it repeats with a normal cache are
  unverified.
- The `cdn.jsdelivr.net` `file-icon-vectors` stylesheet is still
  render-blocking. It is pinned with SRI and its consumers were not audited.
