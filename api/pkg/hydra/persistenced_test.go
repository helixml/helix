package hydra

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/stretchr/testify/require"
)

func TestConfigureGPUNvidiaBindsPersistencedDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nvidia-persistenced")
	require.NoError(t, os.Mkdir(dir, 0o755))
	orig := persistencedHostDir
	persistencedHostDir = dir
	t.Cleanup(func() { persistencedHostDir = orig })

	hc := &container.HostConfig{}
	(&DevContainerManager{}).configureGPU(hc, "nvidia", nil)

	require.Contains(t, hc.Binds, dir+":/run/nvidia-persistenced")
	for _, b := range hc.Binds {
		require.False(t, strings.Contains(b, "/run/nvidia-persistenced/socket"),
			"socket FILE must never be bind-mounted: a file mount pins the inode and goes stale when persistenced restarts (%s)", b)
	}
}

func TestConfigureGPUNvidiaWithoutPersistencedIsNotFatal(t *testing.T) {
	orig := persistencedHostDir
	persistencedHostDir = filepath.Join(t.TempDir(), "missing")
	t.Cleanup(func() { persistencedHostDir = orig })

	hc := &container.HostConfig{}
	(&DevContainerManager{}).configureGPU(hc, "nvidia", nil)

	require.Empty(t, hc.Binds)
	require.Equal(t, "nvidia", hc.Runtime)
}

func TestConfigureGPUNonNvidiaNeverBindsPersistenced(t *testing.T) {
	dir := t.TempDir()
	orig := persistencedHostDir
	persistencedHostDir = dir
	t.Cleanup(func() { persistencedHostDir = orig })

	for _, vendor := range []string{"amd", "intel", "none", ""} {
		hc := &container.HostConfig{}
		(&DevContainerManager{}).configureGPU(hc, vendor, nil)
		require.Empty(t, hc.Binds, vendor)
	}
}

// After a stock-unit restart (ExecStopPost=rm -rf) the sandbox's bind source
// is a deleted directory; runc can't bind it, so Hydra must skip the bind
// rather than fail the desktop.
func TestConfigureGPUNvidiaSkipsDeletedPersistencedDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nvidia-persistenced")
	require.NoError(t, os.Mkdir(dir, 0o755))
	f, err := os.Open(dir)
	require.NoError(t, err)
	t.Cleanup(func() { f.Close() })
	require.NoError(t, os.Remove(dir))

	orig := persistencedHostDir
	// /proc/self/fd/N resolves to the deleted directory, like a bind mount
	// whose source was removed.
	persistencedHostDir = fmt.Sprintf("/proc/self/fd/%d", f.Fd())
	t.Cleanup(func() { persistencedHostDir = orig })

	hc := &container.HostConfig{}
	(&DevContainerManager{}).configureGPU(hc, "nvidia", nil)
	require.Empty(t, hc.Binds)
}
