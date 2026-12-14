# Inference-only runners

A GPU runner can serve inference (a runner profile, or "model setup") and also
host sandboxes: streamed desktops, headless spec-task agents, Sandboxes API
containers and web-service sandboxes. To keep a runner for inference only, turn
off sandbox placement on it. The runner stays online, keeps heartbeating, keeps
serving its assigned model setup, and can still have profiles assigned or
cleared. Helix just never puts a new sandbox on it.

Assigning a model setup does **not** do this by itself. A runner can serve
inference and host sandboxes at the same time, which is the default.

## Two ways to turn it on

Placement is off if **either** of these is set.

### Admin toggle (live, no restart)

In **Admin Panel → Runners**, pick the runner and turn on **Inference only (no
new sandboxes)**. It applies immediately. Sandboxes and desktops already
running on the runner keep running. The setting is stored by the control plane,
so it survives heartbeats, runner reconnects, and runner and API restarts.

The same toggle through the API (admin only):

```bash
curl -X PUT "$HELIX_URL/api/v1/sandboxes/<runner-id>/placement" \
  -H "Authorization: Bearer $HELIX_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"disabled": true}'      # false turns placement back on
```

`<runner-id>` is the runner's `SANDBOX_INSTANCE_ID`, as listed by
`GET /api/v1/sandboxes`.

### Runner environment variable (declarative)

Set `SANDBOX_PLACEMENT_DISABLED=true` on the runner's sandbox container:

| Deployment | Where |
|---|---|
| `install.sh` runner | `SANDBOX_PLACEMENT_DISABLED=true` in the runner's `.env`, or exported before running the install script |
| Docker Compose | `SANDBOX_PLACEMENT_DISABLED=true` in the environment of the sandbox service |
| Helm (`helix-sandbox`) | `sandbox.placementDisabled: true` |

For autoscaled (YellowDog) runners, use the admin toggle.

The runner reports the value on every heartbeat and on its authenticated Hydra
connection before the runner is marked ready. Hydra also enforces the setting
locally, so a new container cannot slip into the startup window before the
first heartbeat. An invalid value (anything `strconv.ParseBool` does not
accept) is treated as `true` and logged as a warning.

Changing the variable means recreating the runner's sandbox container, which
stops the desktops running on it. Use the admin toggle to switch without
disruption.

While the variable is set, the admin switch shows as on and locked, with the
chip **Inference only (runner config)**. To allow sandboxes again, remove the
variable and restart the runner; the next heartbeat clears it.

## What is affected

With placement off, the runner:

- gets no new streamed desktops, headless spec-task agents, Sandboxes API
  sandboxes (desktop, headless or custom image) or web-service sandboxes;
- is skipped when a new sandbox asks for it explicitly. A new session with only
  a preferred runner can be placed elsewhere. An existing session keeps its
  runner affinity so its workspace, home disk and agent thread remain together;
  resuming it while placement is disabled fails with an error telling you to
  re-enable placement on the runner. A persistent sandbox or Org Bot home that
  lives on this runner's disk is handled the same way and is not moved;
- adds no capacity to the spec-task capacity gate or to the autoscaler's
  headroom and "fleet at cap" checks, so queues and provisioning don't count
  slots that can't be used;
- builds no golden Docker caches;
- does not count as a display-capable host for desktop runtimes.

It is unaffected for inference: requests for its profile's models are still
routed to it. Idle-shed by the autoscaler still skips runners with an assigned
profile.

When placement is off on every runner, new sandboxes fail with an error that
mentions runners marked inference only, not "all runners at capacity".

Turning placement back on restores normal eligibility and capacity rules at
once.

## How this differs from `MAX_SANDBOXES`

| Setting | Meaning |
|---|---|
| `MAX_SANDBOXES` (runner) | Capacity cap: `0` or unset uses the control plane's `HELIX_SANDBOX_MAX_DEV_CONTAINERS`, `-1` is unlimited, `N` allows up to `N` sandboxes. There is no value for "zero sandboxes". |
| Admin **Inference only** toggle | Opt-out from all new placement, independent of the cap and of the model setup. Live, sticky. |
| `SANDBOX_PLACEMENT_DISABLED=true` (runner) | The same opt-out, declared in runner config and reported on each heartbeat. |

`MAX_SANDBOXES` keeps its meaning. Use the opt-out, not a cap, to dedicate a
runner to inference.
