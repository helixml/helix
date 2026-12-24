#!/usr/bin/env bash
set -euo pipefail

repo=$(CDPATH='' cd -- "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
work=$(cd "$work" && pwd -P)
trap 'rm -r "$work"' EXIT
mkdir -p "$work/repo/scripts" "$work/bin"
cp "$repo/stack" "$work/repo/stack"
chmod +x "$work/repo/stack"

cat > "$work/repo/scripts/sandbox-fingerprint.sh" <<'EOF'
#!/usr/bin/env bash
echo v1-test
EOF
chmod +x "$work/repo/scripts/sandbox-fingerprint.sh"

cat > "$work/bin/docker" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$DOCKER_CALLS"
if [[ "${1:-} ${2:-}" == "compose -f" && " $* " == *" ps -q --status running sandbox-nvidia "* ]]; then
  echo sandbox-id
elif [[ "${1:-} ${2:-}" == "inspect --format" && "${3:-}" == *helix.sandbox.fingerprint* ]]; then
  echo v1-test
elif [[ "${1:-} ${2:-}" == "inspect --format" && "${3:-}" == *com.docker.compose.project.config_files* ]]; then
  echo "${MOCK_CONFIG_FILES:-}"
fi
EOF
chmod +x "$work/bin/docker"

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

run_stack() {
  : > "$work/docker-calls"
  env -u HELIX_STACK_COMPOSE_OVERLAY \
    PATH="$work/bin:$PATH" DOCKER_CALLS="$work/docker-calls" \
    "$work/repo/stack" "$@"
}

assert_calls() {
  local expected="$1" actual
  actual=$(<"$work/docker-calls")
  [[ "$actual" == "$expected" ]] || fail "unexpected Docker call: [$actual], expected [$expected]"
}

run_stack rebuild api
assert_calls "compose -f docker-compose.dev.yaml up -d --build api"

touch "$work/repo/site.yaml" "$work/repo/shell.yaml"
cat > "$work/repo/.env" <<'EOF'
HELIX_VHOST_TLS_MODE=auto
HELIX_STACK_COMPOSE_OVERLAY=site.yaml
EOF
run_stack rebuild api >/dev/null
assert_calls "compose -f docker-compose.dev.yaml -f docker-compose.tls.yaml -f $work/repo/site.yaml up -d --build api"

: > "$work/docker-calls"
HELIX_STACK_COMPOSE_OVERLAY=shell.yaml \
  PATH="$work/bin:$PATH" DOCKER_CALLS="$work/docker-calls" \
  "$work/repo/stack" rebuild api >/dev/null
assert_calls "compose -f docker-compose.dev.yaml -f docker-compose.tls.yaml -f $work/repo/shell.yaml up -d --build api"

: > "$work/docker-calls"
HELIX_STACK_COMPOSE_OVERLAY= \
  PATH="$work/bin:$PATH" DOCKER_CALLS="$work/docker-calls" \
  "$work/repo/stack" rebuild api >/dev/null
assert_calls "compose -f docker-compose.dev.yaml -f docker-compose.tls.yaml up -d --build api"

: > "$work/docker-calls"
if HELIX_STACK_COMPOSE_OVERLAY=missing.yaml \
  PATH="$work/bin:$PATH" DOCKER_CALLS="$work/docker-calls" \
  "$work/repo/stack" rebuild api >"$work/missing.out" 2>&1; then
  fail "missing overlay was accepted"
fi
grep -F "HELIX_STACK_COMPOSE_OVERLAY is not a readable file: $work/repo/missing.yaml" "$work/missing.out" >/dev/null ||
  fail "missing overlay error was not clear"
[[ ! -s "$work/docker-calls" ]] || fail "Docker ran before the missing overlay failed"

: > "$work/docker-calls"
if ! HELIX_STACK_COMPOSE_OVERLAY=site.yaml \
  MOCK_CONFIG_FILES="$work/repo/docker-compose.dev.yaml" \
  PATH="$work/bin:$PATH" DOCKER_CALLS="$work/docker-calls" \
  "$work/repo/stack" sandbox-unchanged >"$work/not-applied.out" 2>&1; then
  grep -F "does not include $work/repo/site.yaml; it needs recreating" "$work/not-applied.out" >/dev/null ||
    fail "missing running overlay reason was not reported"
else
  fail "sandbox without the overlay was considered unchanged"
fi

HELIX_STACK_COMPOSE_OVERLAY=site.yaml \
  MOCK_CONFIG_FILES="$work/repo/docker-compose.dev.yaml,$work/repo/site.yaml" \
  PATH="$work/bin:$PATH" DOCKER_CALLS="$work/docker-calls" \
  "$work/repo/stack" sandbox-unchanged >/dev/null

echo "PASS: stack compose overlay"
