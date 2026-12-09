package hydra

import (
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
