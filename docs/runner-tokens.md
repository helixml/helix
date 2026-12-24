# Per-runner tokens

Sandbox hosts authenticate to the control plane with `RUNNER_TOKEN`. By default
(`RUNNER_REQUIRE_PER_HOST_TOKENS=true`), runner identity routes **refuse** the
shared control-plane `RUNNER_TOKEN` and require each sandbox host to present a
**per-runner token** bound to its own `SANDBOX_INSTANCE_ID`. Without per-runner
tokens, every host would share one credential and any holder of it could
register another host's `hydra-<id>` or `sandbox-<id>` tunnel and hijack its
traffic.

A **per-runner token** is bound to one runner id, the host's
`SANDBOX_INSTANCE_ID`. With it, a host can only:

- register its own RevDial tunnels (`hydra-<id>`, `sandbox-<id>`);
- open the runner websockets as `<id>`;
- register, heartbeat, deregister, read disk history, and read container blkio
  stats for sandbox `<id>`;
- read runner `<id>`'s profile assignment, and only the profile assigned to it;
- list sandboxes: it sees only its own host's row;
- read agent credentials and sandbox configuration only for sessions running
  on sandbox `<id>`.

Using a per-runner token for any other runner id gets `403`. Using the shared
`RUNNER_TOKEN` on any runner-identity route above gets `403` under the default
configuration. A revoked or unknown token gets `401`. The shared `RUNNER_TOKEN`
still authenticates the control plane's own internal non-identity calls, so
keep it configured on the control plane.

The shared token cannot read any session's agent credentials or sandbox
configuration (`/sessions/{id}/zed-config`, `/claude-credentials`,
`/codex-credentials`, `/antigravity-credentials`): it names no host, so it is
refused there regardless of `RUNNER_REQUIRE_PER_HOST_TOKENS`. The sandbox's
settings-sync daemon reads them with the session's own API key.

The control plane stores only a SHA-256 hash of each per-runner token. The raw
token is shown once when minted by an admin, or injected once into a managed
compute host at launch.

## Managed compute pool

When the control plane provisions sandbox hosts itself (the managed compute
pool, e.g. `HELIX_COMPUTE_PROVIDER=yellowdog`), it automatically mints a fresh
per-runner token bound to each host's pre-assigned `SANDBOX_INSTANCE_ID` at
launch, stores only the SHA-256 hash in `runner_tokens` (`created_by =
"compute-manager"`), and injects the raw token into that host's environment.
Managed hosts never receive the shared `RUNNER_TOKEN`.

When a managed host is deprovisioned or rolled back on launch failure, the
control plane revokes its per-runner token(s) and closes any live RevDial
tunnels registered with them. Managed compute pools therefore run with the
default `RUNNER_REQUIRE_PER_HOST_TOKENS=true` without manual token minting.

## Self-registered hosts (bare metal, Docker Compose, Helm)

1. **Choose each host's runner id.** It is the host's `SANDBOX_INSTANCE_ID`,
   the `<id>` in its `hydra-<id>` tunnel. Mint tokens for the bare id:
   `gpu-host-1`, not `hydra-gpu-host-1`. A `hydra-` or `sandbox-` prefixed id
   is refused, since the token already covers both of the host's tunnel ids.

2. **Mint a token per host** (as a global admin, with `HELIX_URL` and
   `HELIX_API_KEY` set):

   ```bash
   helix runner token create --runner-id gpu-host-1 --name "gpu-host-1 (rack 3)"
   ```

   The API equivalent is `POST /api/v1/admin/runner-tokens` with
   `{"runner_id": "...", "name": "..."}`.

3. **Set the token on the host.** The variable keeps its name (`RUNNER_TOKEN`);
   the server recognizes the `hrt-` per-runner token prefix.
   - **Docker Compose / `install.sh` hosts:** set `RUNNER_TOKEN=<new token>` in
     the host's `.env` and make sure `SANDBOX_INSTANCE_ID` is set to the same
     id the token was minted for, then `docker compose up -d`.
   - **Helm (`helix-sandbox` chart):** a token is per host, so install one
     release per host with a fixed id and the token in its own Secret:

     ```yaml
     sandbox:
       instanceId: gpu-host-1            # must match --runner-id
       runnerTokenExistingSecret: helix-runner-token-gpu-host-1
       runnerTokenExistingSecretKey: token
     ```

     Without `sandbox.instanceId` the chart uses the pod name as the id, and
     all replicas of a release read the same Secret, which cannot work with
     per-host tokens.

4. **Check** with `helix runner token list` and the control plane logs that the
   host's tunnels register cleanly.

5. **Temporary migration escape hatch for legacy hosts.** If you are upgrading
   existing self-registered hosts that still use the shared `RUNNER_TOKEN`, you
   can temporarily set:

   ```bash
   RUNNER_REQUIRE_PER_HOST_TOKENS=false
   ```

   (Helm `helix-controlplane`: under `controlplane.extraEnv`). Hosts still
   using the shared token log a one-time deprecation warning per id on the
   control plane:

   ```
   Runner is using the shared RUNNER_TOKEN, which is deprecated for runner hosts ...
   ```

   Once every self-registered host has rotated to a per-runner token, remove
   the override (or set `RUNNER_REQUIRE_PER_HOST_TOKENS=true`).

## Revoking

```bash
helix runner token list --runner-id gpu-host-1
helix runner token revoke rtok_...
```

New requests with a revoked token are refused immediately (`401`), and the
RevDial tunnels it registered are closed at once: the control plane stops
dispatching to that host until it registers again with a valid token. A tunnel
the host has since re-registered with another credential is left alone.
Websocket sessions already open with the token end when they next reconnect.

The token row keeps who created and who revoked it, and when; every mint and
revoke request is also in the request audit log.

## NATS proxy

`RUNNER_NATS_PROXY_ENABLED` exposes the embedded NATS bus at
`/api/v1/runner/{id}/ws`. NATS authenticates with the shared token only and has
no per-runner subject permissions, so per-runner tokens do not work there.
Leave it off (the default). Under the default
`RUNNER_REQUIRE_PER_HOST_TOKENS=true`, the route is not registered even if the
proxy is enabled.
