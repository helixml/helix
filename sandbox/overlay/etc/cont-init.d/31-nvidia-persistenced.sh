#!/bin/bash
# Remove the NVIDIA container toolkit's FILE bind mount of the
# nvidia-persistenced socket from this sandbox.
#
# The toolkit (legacy hook, CDI or JIT-CDI) bind-mounts
# /run/nvidia-persistenced/socket as a file. A file bind mount pins the
# inode, so when the host restarts nvidia-persistenced the path here becomes
# a deleted socket, and our own dockerd's toolkit then fails every new GPU
# desktop with "error mounting /run/nvidia-persistenced/socket ... no such
# file or directory".
#
# Leaving the standard path empty also stops this sandbox's toolkit from
# injecting the socket into desktops. Launchers bind the host's persistenced
# DIRECTORY at /run/helix-host/nvidia-persistenced instead, and Hydra binds
# that directory into NVIDIA desktops.
#
# persistenced is optional for CUDA: nothing here may fail startup.

SOCKET="${HELIX_PERSISTENCED_SOCKET:-/run/nvidia-persistenced/socket}"
MOUNTINFO="${HELIX_MOUNTINFO:-/proc/self/mountinfo}"
UMOUNT="${HELIX_UMOUNT:-umount}"

socket_mounted() {
    awk -v p="$SOCKET" '$5 == p { found = 1 } END { exit !found }' "$MOUNTINFO"
}

removed=0
while socket_mounted && [ "$removed" -lt 10 ]; do
    if ! "$UMOUNT" "$SOCKET" 2>/dev/null && ! "$UMOUNT" -l "$SOCKET"; then
        echo "[nvidia-persistenced] WARNING: could not unmount $SOCKET; GPU desktops may fail after a host persistenced restart"
        exit 0
    fi
    removed=$((removed + 1))
done

if [ "$removed" -gt 0 ]; then
    # The empty placeholder file runc created as the mountpoint.
    [ -S "$SOCKET" ] || rm -f "$SOCKET"
    echo "[nvidia-persistenced] removed $removed toolkit file mount(s) of $SOCKET"
fi

if [ -d /run/helix-host/nvidia-persistenced ]; then
    echo "[nvidia-persistenced] host directory bound at /run/helix-host/nvidia-persistenced"
fi
exit 0
