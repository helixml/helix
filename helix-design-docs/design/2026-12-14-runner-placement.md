# Inference-only runner placement

Date: 2026-12-14.

Inference-only is a placement policy, not a capacity value. The admin flag is
stored by the control plane. The runner configuration is reported through the
authenticated Hydra connection before reconnect makes the row eligible again,
then refreshed by each heartbeat. Hydra checks the same runner-local setting at
container creation, which closes the interval before the first heartbeat.

Existing sandboxes continue running. New placement skips the runner, while
inference routing and assigned profiles continue to use it. A new session with
only a preferred runner may be placed elsewhere. A session with persisted
runner state stays on that runner because its workspace, home disk and agent
thread are runner-local; resume fails until placement is enabled again. The
same refusal applies when the persisted runner is no longer registered.

The D4 idle shed path excludes inference-only runners and keeps the configured
Floor of placement-enabled Ready runners. Profile-assigned runners remain
protected from idle-shed. D1's physical healthy-host Floor and existing Max
provisioning ceiling remain unchanged and are separate from D4 dispatch
eligibility, so an all-inference-only fleet can remain healthy while
intentionally accepting no new sandbox placement.

On reconnect, the runner-owned placement value is stored before liveness is
reset. If that reset fails, the inference tunnel stays available and the next
heartbeat repairs liveness. Listing runners or writing the runner placement
configuration remains fail closed.

The installer persists an exported `SANDBOX_PLACEMENT_DISABLED` value in the
generated launcher using shell-safe quoting. The runner's `.env` and runtime
environment still override that default. Invalid values fail closed as
inference-only.

The operational guide is [Inference-only runners](../../docs/inference-only-runners.md).
