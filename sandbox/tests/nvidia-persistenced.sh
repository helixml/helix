#!/usr/bin/env bash
# Tests sandbox cont-init 31-nvidia-persistenced.sh against fixture mountinfo:
# the toolkit's stacked socket FILE mount(s) must be unmounted, nothing else.

set -euo pipefail

repo_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
script="$repo_dir/sandbox/overlay/etc/cont-init.d/31-nvidia-persistenced.sh"
work=$(mktemp -d)
trap 'rm -r "$work"' EXIT
S="$work/run/nvidia-persistenced/socket"
mkdir -p "$(dirname "$S")"

# Fake umount: record the call and drop the LAST mount at that mountpoint
# from the fixture, as the kernel would.
cat > "$work/umount" <<'FAKE'
#!/usr/bin/env bash
target="${@: -1}"
echo "$*" >> "$CALLS"
line=$(awk -v p="$target" '$5 == p { n = NR } END { print n + 0 }' "$HELIX_MOUNTINFO")
[ "$line" -gt 0 ] || exit 32
sed -i "${line}d" "$HELIX_MOUNTINFO"
FAKE
chmod +x "$work/umount"

run() {
    : > "$work/calls"
    HELIX_PERSISTENCED_SOCKET="$S" HELIX_MOUNTINFO="$work/mountinfo" HELIX_UMOUNT="$work/umount" CALLS="$work/calls" \
        bash -ec 'source "$1"; echo "ENTRYPOINT CONTINUED"' _ "$script" > "$work/out"
    # entrypoint.sh sources cont-init scripts under set -e: the script must
    # neither exit nor fail, or sandbox startup stops.
    grep -q 'ENTRYPOINT CONTINUED' "$work/out" || fail "sourcing the script stopped the entrypoint"
}

fail() { echo "FAIL: $*"; cat "$work/out"; exit 1; }

# 1. Stale (deleted) socket file mount stacked on the directory bind, as
#    seen on code.helix.ml after needrestart restarted persistenced.
touch "$S"
cat > "$work/mountinfo" <<MI
1000 900 0:27 /nvidia-persistenced /run/helix-host/nvidia-persistenced rw,nosuid,nodev - tmpfs tmpfs rw
1001 900 0:27 /nvidia-persistenced/socket//deleted $S rw,nosuid,nodev,noexec - tmpfs tmpfs rw
1002 900 259:5 /usr/bin/nvidia-persistenced /usr/bin/nvidia-persistenced ro,nosuid,nodev - ext4 /dev/nvme2n1p2 rw
MI
run
[ "$(cat "$work/calls")" = "$S" ] || fail "expected one umount of the socket, got: $(cat "$work/calls")"
grep -q '/run/helix-host/nvidia-persistenced' "$work/mountinfo" || fail "directory bind was removed"
grep -q ' /usr/bin/nvidia-persistenced ' "$work/mountinfo" || fail "binary mount was removed"
grep -q 'removed 1 toolkit file mount' "$work/out" || fail "missing log line"

# 2. Two stacked file mounts (e.g. legacy hook + CDI) are both removed.
cat > "$work/mountinfo" <<MI
1001 900 0:27 /nvidia-persistenced/socket $S rw - tmpfs tmpfs rw
1003 1001 0:27 /nvidia-persistenced/socket $S rw - tmpfs tmpfs rw
MI
run
[ "$(wc -l < "$work/calls")" -eq 2 ] || fail "expected two umounts, got: $(cat "$work/calls")"

# 1b. The leftover empty mountpoint file is removed.
[ ! -e "$S" ] || fail "placeholder file left behind"

# 3. No socket mount (persistenced absent, or non-NVIDIA sandbox): no-op.
echo '1000 900 0:27 / /run rw - tmpfs tmpfs rw' > "$work/mountinfo"
run
[ ! -s "$work/calls" ] || fail "unexpected umount: $(cat "$work/calls")"

# 4. umount keeps failing: must not loop forever or fail startup.
echo "1001 900 0:27 /nvidia-persistenced/socket $S rw - tmpfs tmpfs rw" > "$work/mountinfo"
printf '#!/bin/sh\nexit 1\n' > "$work/umount"
run || fail "script failed when umount failed"
grep -q WARNING "$work/out" || fail "expected a warning"

echo "PASS: nvidia-persistenced cont-init"

# Every NVIDIA sandbox launcher must bind the host's persistenced DIRECTORY at
# the non-standard path the cont-init and Hydra rely on.
bind='/run/nvidia-persistenced:/run/helix-host/nvidia-persistenced'
need() { echo "FAIL: $1"; exit 1; }
compose_nvidia=$(awk '/^  sandbox-nvidia:/{f=1;next} f&&/^  [a-z]/{f=0} f' "$repo_dir/docker-compose.dev.yaml")
grep -qF -- "- $bind" <<< "$compose_nvidia" || need "docker-compose.dev.yaml sandbox-nvidia lacks $bind"
install_nvidia=$(grep -E '^ *GPU_FLAGS="--gpus all --runtime nvidia' "$repo_dir/install.sh" || true)
grep -qF -- "-v $bind" <<< "$install_nvidia" || need "install.sh NVIDIA GPU_FLAGS lacks -v $bind"
grep -qF -- "-v $bind" "$repo_dir/api/pkg/sandbox/compute/yellowdog/bash_script.sh" \
    || need "yellowdog bash_script.sh lacks -v $bind"
grep -qF -- "-v $bind" "$repo_dir/integration-test/gpucloud/internal/provision/cloudinit.go" \
    || need "gpucloud cloudinit.go lacks -v $bind"
for t in deployment statefulset; do
    f="$repo_dir/charts/helix-sandbox/templates/$t.yaml"
    grep -qF 'mountPath: /run/helix-host/nvidia-persistenced' "$f" || need "helm $t.yaml lacks the persistenced mount"
    grep -qF 'path: /run/nvidia-persistenced' "$f" || need "helm $t.yaml lacks the persistenced hostPath"
done
echo "PASS: nvidia-persistenced launchers"
