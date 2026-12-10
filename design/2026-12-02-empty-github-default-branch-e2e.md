# End-to-end test: an empty GitHub repo keeps `main` as its default branch

PR: https://github.com/helixml/helix/pull/3690

GitHub makes the first branch pushed to an empty repository its default. HelixOS
module creation links an empty GitHub repo and creates a project, and project
creation pushes `helix-specs` before anything else, so the repo defaulted to
`helix-specs`. The fix pushes the default branch first.

## The fake GitHub

`api/pkg/github/fakegithub` serves git over smart HTTP (through `git http-backend`)
and the REST calls to create, read and delete a repository under `/api/v3`, the
GitHub Enterprise layout. Like GitHub:

- an empty repository advertises `main` as its unborn HEAD, so Helix's mirror clone
  reads `main` as the default branch;
- the first branch pushed becomes the default branch.

`GET /api/v3/repos/{owner}/{repo}/received-refs` (not a GitHub endpoint) returns the
refs in the order they arrived. `cmd/fake-github` runs it standalone, optionally over
TLS.

`TestLinkEmptyGitHubRepoThenSaveStartupScriptLeavesMainDefault` in `pkg/services`
runs `CreateRepository` on an empty fake repository and saves a startup script. It
fails without the fix (`actual: "helix-specs"`).

## Running it against a live stack

Only the API and Postgres are needed. The push happens at project creation, before
any desktop exists.

1. `.env` in the repo root (local only, gitignored):
   `API_PORT=8180`, `GIT_PROVIDERS_ALLOW_PRIVATE_NETWORKS=true`, `HYDRA_ENABLED=false`.
   Then `docker compose -f docker-compose.dev.yaml up -d postgres chrome postgres-mcp`
   and `docker compose -f docker-compose.dev.yaml up -d --no-deps api`.
2. Register a user, then enable the Claude Code subscription harness on its org
   (`PUT /api/v1/organizations/{org}/code-agent-harnesses`), so projects can be
   created without a provider.
3. Run the fake on the host and link repos as
   `http://host.docker.internal:8765/<owner>/<repo>`, with `username`/`password`
   set on the repository when the fake has a token.

To drive the real HelixOS module flow, which only accepts `https://github.com/...`,
run the fake as `github.com` on the Helix network and trust its CA in the API container:

```bash
# throwaway CA and a github.com certificate in /tmp/fakegh-tls (openssl)
docker run -d --name fake-github --network helix_default --network-alias github.com \
  -v /tmp/fake-github:/fake-github:ro -v /tmp/fakegh-tls:/tls:ro -v /tmp/fake-github-repos:/repos \
  --entrypoint /fake-github helix-api:latest \
  -listen :443 -root /repos -tls-cert /tls/tls.crt -tls-key /tls/tls.key -base-url https://github.com
docker cp /tmp/fakegh-tls/ca.crt helix-api-1:/usr/local/share/ca-certificates/fake-github-e2e.crt
docker exec helix-api-1 update-ca-certificates
```

In the local HelixOS, add an organization with a domain (`e2e.localhost`), an owner
membership for the `ADMIN_API_KEY` user (`admin`), and an `automation` tracked project
whose `helix_api_url` is `http://host.docker.internal:8180`. Reload the clients with
`POST /api/bridge/sync`, then call `POST /api/modules/new` with `Host: e2e.localhost`,
`repo_kind: github` and the fake's repo URL.

## Results (2026-12-02)

| Run | Refs GitHub received | Default branch |
|---|---|---|
| API sequence (create repo, create project, set startup script), fix | main, helix-specs, helix-specs | main |
| Same, fix disabled | helix-specs, helix-specs | helix-specs |
| Repo repointed at a second empty repo, then a startup script change | main, helix-specs | main |
| Upstream deleted and recreated at the same URL within 5 minutes | helix-specs | helix-specs (known gap) |
| Same, after the 5-minute expiry | main, helix-specs | main |
| HelixOS `POST /api/modules/new`, fix | main, helix-specs, helix-specs | main |
| Same, fix disabled | helix-specs, helix-specs | helix-specs |
| Agent's first push: `git push feature/agent-work` to Helix's git server for a linked empty repo with no project | main, feature/agent-work | main |
| Same, fix disabled | feature/agent-work | feature/agent-work |

Project creation itself pushes `helix-specs`; HelixOS's later startup-script update
pushes it again. With the fix, a clone of the new repo checks out `main` with a README
commit, and `helix-specs` holds `.helix/startup.sh`.

The agent-push run pushes from the host rather than a desktop. It exercises the same
git server receive path; a desktop clone would also seed `main` itself
(`helix-workspace-setup.sh`). In the fixed run the README commit is authored by the
pusher (Agent Bot).

Not covered: real github.com.

## Seeding the module template into an empty linked repository

A module linked to an existing, empty GitHub repository was deployed before it had
any code, so the web service never became healthy and recovery looped until the
monitoring alerts fired. Now `CreateRepository` takes `initial_files` for an external
repository too: when the linked upstream has no branches they become the first commit
of the default branch, pushed during creation. An upstream with branches is never
written to. HelixOS sends the module template for an existing GitHub/GitLab
repository (not for an import).

| Run (HelixOS `POST /api/modules/new`, empty fake repo) | Refs GitHub received | `main` |
|---|---|---|
| HelixOS without the change (stale build) | main, helix-specs, helix-specs | README only |
| HelixOS and Helix with the change | main, helix-specs | 56 template files; `dev`, `selftest`, `scripts/update-from-template`, `.helix/startup.sh` executable; `DefaultKey` stamped |

NOT tested: the first deploy actually becoming healthy, which needs a sandbox host
(this stack has none, so the deploy fails at "ensure sandbox").

Air in the API container did not always notice a file restored after a negative
control, leaving a stale binary. Check `/helix`'s timestamp or restart the container
before trusting a run; a restart also drops the test CA, so reinstall it.
