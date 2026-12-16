# Long chat interaction writes

Date: 2026-12-16

## Failure boundary

In deployed version 2.12.78, a long chat request returned HTTP 500 while
persisting 2,274 interaction-history rows. PostgreSQL rejected the generated
extended-protocol statement after it exceeded 65,535 parameters. The desktop
message-delivery path remained functional. The failure was reproduced through
the HTTP chat handler; inspection found the same full-history write pattern in
the external-agent startup helper.

## Persistence contract

- A single-message request writes only the new last turn in both the HTTP chat
  handler and the external-agent session starter.
- Regeneration writes the full changed history because retained interactions
  can be rewritten for the new generation.
- `CreateInteractions` uses bounded batches with the store's default atomic
  GORM transaction. If a later batch fails, earlier batches roll back.
- Existing upsert and interaction-history retention behavior is unchanged.

The handler owns the changed-row boundary; the store owns the database batch
boundary. Keeping those responsibilities separate avoids making the database
work around a caller that needlessly resends an entire session history.

## Source pointers

- [Session chat handlers](../../api/pkg/server/session_handlers.go) select the
  changed interactions for HTTP and external-agent starts.
- [Interaction store](../../api/pkg/store/store_interactions.go) batches the
  upsert without changing its conflict behavior.
- [Server tests](../../api/pkg/server/) cover HTTP, activation, persistence,
  and authorization boundaries.
- [Store tests](../../api/pkg/store/) cover long histories, cross-batch
  upserts, and rollback after a later failure.

## Verification and limits

- The original PostgreSQL parameter-limit failure was reproduced.
- Focused HTTP, activation, store, and authorization tests passed; negative
  controls failed as expected when the relevant protection was removed.
- The full store suite passed in 18.291s. The full server suite passed in
  50.936s with `TMPDIR=/tmp`; the initial macOS long Unix-socket-path failure
  was an environment limitation and passed on rerun with the short path.
- A store-error injection confirmed that an HTTP persistence error remains a
  500 at the handler boundary.

The store suite used a temporary PostgreSQL 17 instance on loopback port 55441
with trust authentication. That test container has been removed. Commands from
the worktree root were:

```bash
POSTGRES_HOST=127.0.0.1 POSTGRES_PORT=55441 POSTGRES_DATABASE=postgres \
POSTGRES_USER=postgres POSTGRES_PASSWORD=unused DATABASE_SEED_MODELS=false \
TZ=UTC TMPDIR=/tmp go test ./api/pkg/store -count=1 -timeout=5m
TMPDIR=/tmp go test ./api/pkg/server -count=1 -timeout=10m
```

The deployed endpoint and a complete live SaaS browser chat were not verified
in this change. Production rollout is not part of this PR.
