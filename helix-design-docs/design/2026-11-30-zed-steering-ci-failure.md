# Zed steering CI failure

Date: 2026-11-30.

## Problem

Drone build [6098](https://drone.lukemarsden.net/helixml/helix/6098) failed
the `zed-e2e-protocol-lifecycle` step during Phase 18, the mid-turn steering
check. The ACP agent acknowledged the steer, but its reply was assigned to the
original interaction. The new steer interaction completed with an empty
response and an error.

The pinned Zed source had a response/update race: the steering request returned
`injected` before Zed recorded the synthetic user entry and split the running
turn. ACP session updates could therefore be dispatched against the old
interaction first.

## Fix

Zed now buffers ACP session updates while a steering request is in flight. It
records the interaction split before replaying the buffered updates, holds
prompt completion behind the same release, and waits for replay to finish
before accepting another steer. Failure, idle-session fallback and dropped
steering requests release the buffer as well.

The deterministic ACP test agent now publishes its steer reply immediately
after the `injected` response. This exercises the ordering race directly
instead of relying on a timing delay.

## Verification

- The Go E2E test harness built on Prime.
- The E2E runtime image was built with the pinned baseline Zed binary.
- That baseline binary passed one immediate-output lifecycle run, showing the
  regression stimulus remains timing-dependent.
- `git diff --check` and the Go formatting check passed.

The patched Rust release build and patched lifecycle flow were not tested.
Validation moved to CI; the Prime build and test repeats were stopped. The
exact baseline binary hash was
`7126982155ea63ef4a07fab3fac1cc46fa44b00a97d7d0ed1a5fa4ab13332a60`.

Focused self-review found no blockers. The Go fixture compile, formatting and
diff checks passed. Zed was committed at
`4104eaa117b1d6a4f3b4d1a5a3671f1a79f19284`, and `sandbox-versions.txt` now
pins it. The user approved PR creation and CI validation; Rust and lifecycle
validation remain pending CI.
