# Codex subscription model catalogue

Date: 2026-12-14.

## Problem

The Codex ChatGPT subscription picker exposed only the older GPT-6 models,
although the Codex CLI subscription included GPT-6.1 Sol with medium reasoning.
Helix serves this picker from a static catalogue; it does not discover models
from a user's ChatGPT subscription.

## Fix

The [Codex catalogue](../../api/pkg/types/code_agent_models.go) now includes
the newer subscription model IDs. GPT-6 Sol remains the first entry so
existing defaults and long-lived bot configurations do not move silently.
Selecting a model keeps the existing reasoning effort, including medium.

## Verification

- The backend catalogue test passed; removing `gpt-6.1-sol` from production
  made it fail, and restoring it made the full `go test ./pkg/types` pass.
- The focused `CodeAgentConfigPicker` suite passed, 33 tests.
- `git diff --check` passed.

No live browser, subscription entitlement or Codex inference retest was
performed because localhost:8080 was unavailable.
