package external_agent

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/helixml/helix/api/pkg/hydra"
	"github.com/helixml/helix/api/pkg/sandbox"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"gorm.io/datatypes"
)

// Resume, fork and design-review rebuild the agent from session state. The task
// remains authoritative for both its resource preset and immutable runtime.
func TestResolveSpecTaskLaunchConfigAppliesTaskPreset(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	mockStore := store.NewMockStore(ctrl)
	executor := newTestExecutor(mockStore)

	mockStore.EXPECT().GetSpecTask(gomock.Any(), "spt_1").Return(&types.SpecTask{
		ID:                       "spt_1",
		ProjectID:                "prj_task",
		SandboxResourceOverrides: &types.SandboxResourceOverrides{VCPUs: 8, MemoryMB: 16384},
	}, nil)

	agent := &types.DesktopAgent{SessionID: "ses_1", SpecTaskID: "spt_1"}
	require.NoError(t, executor.resolveSpecTaskLaunchConfig(context.Background(), agent))
	require.Equal(t, 8, agent.VCPUs)
	require.Equal(t, 16384, agent.MemoryMB)
	require.Empty(t, agent.ProjectID)
}

func TestResolveSpecTaskLaunchConfigUsesAllowlistedTaskProject(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	mockStore := store.NewMockStore(ctrl)
	executor := newTestExecutor(mockStore)
	executor.desktopRootlessProjectIDs = []string{"prj_target", "prj_second"}

	mockStore.EXPECT().GetSpecTask(gomock.Any(), "spt_1").Return(&types.SpecTask{
		ID:        "spt_1",
		ProjectID: "prj_target",
	}, nil)

	agent := &types.DesktopAgent{SessionID: "ses_1", SpecTaskID: "spt_1", ProjectID: "prj_stale"}
	require.NoError(t, executor.resolveSpecTaskLaunchConfig(context.Background(), agent))
	require.Equal(t, "prj_target", agent.ProjectID)
	require.True(t, executor.desktopRootlessForProject(agent.ProjectID))
}

func TestResolveSpecTaskLaunchConfigUsesNonAllowlistedTaskProject(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	mockStore := store.NewMockStore(ctrl)
	executor := newTestExecutor(mockStore)
	executor.desktopRootlessProjectIDs = []string{"prj_target"}

	mockStore.EXPECT().GetSpecTask(gomock.Any(), "spt_1").Return(&types.SpecTask{
		ID:        "spt_1",
		ProjectID: "prj_other",
	}, nil)

	agent := &types.DesktopAgent{SessionID: "ses_1", SpecTaskID: "spt_1", ProjectID: "prj_target"}
	require.NoError(t, executor.resolveSpecTaskLaunchConfig(context.Background(), agent))
	require.Equal(t, "prj_other", agent.ProjectID)
	require.False(t, executor.desktopRootlessForProject(agent.ProjectID))
}

func TestAttachStoredSessionBootstrapUsesPersistedProjectForScopedRootless(t *testing.T) {
	executor := newTestExecutor(nil)
	executor.desktopRootlessProjectIDs = []string{"prj_target"}
	session := &types.Session{
		ID:        "ses_1",
		ProjectID: "prj_other",
	}

	agent := &types.DesktopAgent{SessionID: "ses_1", ProjectID: "prj_target"}
	require.NoError(t, executor.attachStoredSessionBootstrap(session, agent))
	require.Equal(t, "prj_other", agent.ProjectID)
	require.False(t, executor.desktopRootlessForProject(agent.ProjectID))
}

func TestAttachStoredSessionBootstrapLeavesProjectUnchangedWithoutScope(t *testing.T) {
	executor := newTestExecutor(nil)
	session := &types.Session{
		ID:        "ses_1",
		ProjectID: "prj_persisted",
	}

	agent := &types.DesktopAgent{SessionID: "ses_1", ProjectID: "prj_caller"}
	require.NoError(t, executor.attachStoredSessionBootstrap(session, agent))
	require.Equal(t, "prj_caller", agent.ProjectID)
}

// A legacy task with no explicit override resolves to the same default the
// task UI displays, so the billed size matches what the user is shown.
func TestResolveSpecTaskLaunchConfigFallsBackToTaskDefault(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	mockStore := store.NewMockStore(ctrl)
	executor := newTestExecutor(mockStore)

	mockStore.EXPECT().GetSpecTask(gomock.Any(), "spt_legacy").Return(&types.SpecTask{ID: "spt_legacy"}, nil)

	agent := &types.DesktopAgent{SessionID: "ses_1", SpecTaskID: "spt_legacy"}
	require.NoError(t, executor.resolveSpecTaskLaunchConfig(context.Background(), agent))

	expected := types.EffectiveSpecTaskSandboxResources(nil)
	require.Equal(t, expected.VCPUs, agent.VCPUs)
	require.Equal(t, expected.MemoryMB, agent.MemoryMB)
}

// An explicit caller-supplied size wins. The task is still read because its
// runtime remains authoritative, but an in-flight resize is not undone.
func TestResolveSpecTaskLaunchConfigLeavesExplicitSizeAlone(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	mockStore := store.NewMockStore(ctrl)
	executor := newTestExecutor(mockStore)
	mockStore.EXPECT().GetSpecTask(gomock.Any(), "spt_1").Return(&types.SpecTask{ID: "spt_1"}, nil)

	agent := &types.DesktopAgent{SessionID: "ses_1", SpecTaskID: "spt_1", VCPUs: 1, MemoryMB: 2048}
	require.NoError(t, executor.resolveSpecTaskLaunchConfig(context.Background(), agent))
	require.Equal(t, 1, agent.VCPUs)
	require.Equal(t, 2048, agent.MemoryMB)
}

func TestResolveSpecTaskLaunchConfigIgnoresNonTaskDesktops(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	mockStore := store.NewMockStore(ctrl)
	executor := newTestExecutor(mockStore)

	agent := &types.DesktopAgent{SessionID: "ses_1"}
	require.NoError(t, executor.resolveSpecTaskLaunchConfig(context.Background(), agent))
	require.Zero(t, agent.VCPUs)
	require.Zero(t, agent.MemoryMB)
}

func TestResolveSpecTaskLaunchConfigForcesHeadlessRuntime(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	mockStore := store.NewMockStore(ctrl)
	executor := newTestExecutor(mockStore)
	mockStore.EXPECT().GetSpecTask(gomock.Any(), "spt_headless").Return(&types.SpecTask{
		ID:             "spt_headless",
		SandboxRuntime: types.SandboxRuntimeHeadlessUbuntu,
	}, nil)

	agent := &types.DesktopAgent{SessionID: "ses_1", SpecTaskID: "spt_headless", DesktopType: "ubuntu"}
	require.NoError(t, executor.resolveSpecTaskLaunchConfig(context.Background(), agent))
	require.Equal(t, "headless", agent.DesktopType)
}

func TestGetContainerImageUsesUbuntuToolchainForHeadlessTask(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	mockStore := store.NewMockStore(ctrl)
	executor := newTestExecutor(mockStore)
	mockStore.EXPECT().GetSandboxInstance(gomock.Any(), "runner-1").Return(&types.SandboxInstance{
		ID:              "runner-1",
		DesktopVersions: datatypes.JSON([]byte(`{"ubuntu":"image-123"}`)),
	}, nil)

	image, err := executor.getContainerImage(context.Background(), "headless", "runner-1", &types.DesktopAgent{})
	require.NoError(t, err)
	require.Equal(t, "helix-ubuntu:image-123", image)
}

func TestBuildEnvVarsForcesHeadlessStartup(t *testing.T) {
	executor := newTestExecutor(nil)
	executor.gpuVendor = "nvidia"
	env := executor.buildEnvVars(&types.DesktopAgent{
		SessionID: "ses_1",
		Env:       []string{"HELIX_HEADLESS=0"},
	}, "headless", "/workspace")

	require.Equal(t, 1, countEnvKey(env, "HELIX_HEADLESS"))
	require.Contains(t, env, "HELIX_HEADLESS=1")
	for _, entry := range env {
		require.False(t, strings.HasPrefix(entry, "GAMESCOPE_"), entry)
		require.False(t, strings.HasPrefix(entry, "GOW_REQUIRED_DEVICES="), entry)
		require.False(t, strings.HasPrefix(entry, "GST_DEBUG="), entry)
		require.False(t, strings.HasPrefix(entry, "NVIDIA_"), entry)
		require.False(t, strings.HasPrefix(entry, "ZED_ALLOW_EMULATED_GPU="), entry)
	}
}

// The control plane is the single author of the sandbox-facing Helix API URL:
// buildEnvVars must emit the canonical hydra.SandboxAPIProxyURL for every API/LLM
// env var, so hydra and the settings daemon never rewrite addresses.
func TestBuildEnvVarsEmitsCanonicalSandboxAPIURL(t *testing.T) {
	executor := newTestExecutor(nil)
	env := executor.buildEnvVars(&types.DesktopAgent{SessionID: "ses_1"}, "ubuntu", "/workspace")

	proxy := hydra.SandboxAPIProxyURL
	require.Contains(t, env, "HELIX_API_URL="+proxy)
	require.Contains(t, env, "HELIX_API_BASE_URL="+proxy)
	require.Contains(t, env, "ANTHROPIC_BASE_URL="+proxy)
	require.Contains(t, env, "OPENAI_BASE_URL="+proxy+"/v1")
	require.Contains(t, env, "ZED_HELIX_URL="+hydra.SandboxAPIProxyHostname+":18080")
	require.Contains(t, env, "ZED_HELIX_TLS=false")
}

func TestExternalAgentIsolation(t *testing.T) {
	require.Equal(t, containerIsolation{rootlessContainerEngine: true}, externalAgentIsolation("headless", false, false))
	for _, containerType := range []string{"ubuntu", "sway", "zorin", "xfce", "kde"} {
		require.Equal(t, containerIsolation{privileged: true}, externalAgentIsolation(containerType, false, false), containerType)
	}
	// Bot instances: unprivileged and engine-free, desktop or not. A
	// no-container-engine (browser) instance wins over desktopRootless.
	for _, containerType := range []string{"headless", "ubuntu"} {
		require.Equal(t, containerIsolation{browserSandbox: true}, externalAgentIsolation(containerType, true, false), containerType)
		require.Equal(t, containerIsolation{browserSandbox: true}, externalAgentIsolation(containerType, true, true), containerType)
	}
	// desktopRootless on: desktops go unprivileged via rootless Docker; headless
	// is unaffected (it is already rootless).
	for _, containerType := range []string{"ubuntu", "sway", "zorin", "xfce", "kde"} {
		require.Equal(t, containerIsolation{desktopRootless: true}, externalAgentIsolation(containerType, false, true), containerType)
	}
	require.Equal(t, containerIsolation{rootlessContainerEngine: true}, externalAgentIsolation("headless", false, true))
}

func TestDesktopRootlessProjectAllowlist(t *testing.T) {
	executor := newTestExecutor(nil)
	executor.desktopRootlessProjectIDs = []string{"prj_target", " prj_second "}

	require.True(t, executor.desktopRootlessForProject("prj_target"))
	require.True(t, executor.desktopRootlessForProject("prj_second"))
	require.False(t, executor.desktopRootlessForProject("prj_other"))
	require.False(t, executor.desktopRootlessForProject(""))
}

func TestValidateDesktopRootlessLaunch(t *testing.T) {
	require.NoError(t, validateDesktopRootlessLaunch("sway", "custom/image", false, false))
	require.NoError(t, validateDesktopRootlessLaunch("ubuntu", "", false, true))
	require.NoError(t, validateDesktopRootlessLaunch("headless", "custom/image", false, true))
	require.NoError(t, validateDesktopRootlessLaunch("sway", "custom/image", true, true))
	require.EqualError(t, validateDesktopRootlessLaunch("ubuntu", "custom/image", false, true), "desktop rootless mode does not support custom images")
	for _, desktopType := range []string{"sway", "zorin", "xfce", "kde"} {
		require.EqualError(t, validateDesktopRootlessLaunch(desktopType, "", false, true),
			fmt.Sprintf("desktop rootless mode does not support desktop type %q", desktopType))
	}
}

func TestStartDesktopRejectsUnsupportedRootlessLaunchBeforeProvisioning(t *testing.T) {
	for _, test := range []struct {
		name  string
		agent *types.DesktopAgent
		err   string
	}{
		{"custom image", &types.DesktopAgent{SessionID: "ses_custom", DesktopType: "ubuntu", CustomImage: "custom/image"}, "desktop rootless mode does not support custom images"},
		{"sway", &types.DesktopAgent{SessionID: "ses_sway", DesktopType: "sway"}, `desktop rootless mode does not support desktop type "sway"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			mockStore.EXPECT().GetSession(gomock.Any(), test.agent.SessionID).
				Return(&types.Session{ID: test.agent.SessionID}, nil).Times(2)
			executor := newTestExecutor(mockStore)
			executor.desktopRootless = true

			_, err := executor.StartDesktop(context.Background(), test.agent)
			require.EqualError(t, err, test.err)
		})
	}
}

func TestStartDesktopReusesUnsupportedRunningSessionWithRootlessFlag(t *testing.T) {
	for _, agent := range []*types.DesktopAgent{
		{SessionID: "ses_sway", DesktopType: "sway"},
		{SessionID: "ses_custom", DesktopType: "ubuntu", CustomImage: "custom/image"},
		{SessionID: "ses_golden", DesktopType: "ubuntu", GoldenBuild: true},
	} {
		executor := newTestExecutor(nil)
		executor.desktopRootless = true
		executor.sessions[agent.SessionID] = &ZedSession{
			SessionID:   agent.SessionID,
			Status:      "running",
			ContainerID: "existing-container",
		}

		response, err := executor.StartDesktop(context.Background(), agent)
		require.NoError(t, err)
		require.Equal(t, "running", response.Status)
		require.Equal(t, "existing-container", response.DevContainerID)
	}
}

func TestBuildMountsUsesContainerEngineStorageForRuntime(t *testing.T) {
	executor := newTestExecutor(nil)
	agent := &types.DesktopAgent{SessionID: "ses_1"}

	headlessMounts := executor.buildMounts(agent, "/workspace/ses_1", "headless", false)
	require.Equal(t, "rootless-docker-data-ses_1", mountSourceForDestination(headlessMounts, "/home/retro/.local/share/docker"))
	require.Empty(t, mountSourceForDestination(headlessMounts, "/var/lib/docker"))

	desktopMounts := executor.buildMounts(agent, "/workspace/ses_1", "ubuntu", false)
	require.Equal(t, "docker-data-ses_1", mountSourceForDestination(desktopMounts, "/var/lib/docker"))
	require.Empty(t, mountSourceForDestination(desktopMounts, "/home/retro/.local/share/docker"))
	require.Equal(t, agentBinaryCacheDir, mountSourceForDestination(desktopMounts, "/opt/helix/agent-cache"))

	rootlessDesktopMounts := executor.buildMounts(agent, "/workspace/ses_1", "ubuntu", true)
	require.Equal(t, "rootless-docker-data-ses_1", mountSourceForDestination(rootlessDesktopMounts, "/home/retro/.local/share/docker"))
	require.Empty(t, mountSourceForDestination(rootlessDesktopMounts, "/var/lib/docker"))

	instance := &types.DesktopAgent{SessionID: "ses_1", OrgWorkerID: "b-broker", NoContainerEngine: true}
	for _, containerType := range []string{"headless", "ubuntu"} {
		mounts := executor.buildMounts(instance, "/workspace/ses_1", containerType, false)
		require.Empty(t, mountSourceForDestination(mounts, "/var/lib/docker"), containerType)
		require.Empty(t, mountSourceForDestination(mounts, "/home/retro/.local/share/docker"), containerType)
		require.Empty(t, mountSourceForDestination(mounts, "/opt/helix/agent-cache"), containerType)
	}

	mainBot := &types.DesktopAgent{SessionID: "ses_main", OrgWorkerID: "b-broker"}
	require.Empty(t, mountSourceForDestination(executor.buildMounts(mainBot, "/workspace/ses_main", "ubuntu", false), "/opt/helix/agent-cache"))
	require.Empty(t, mountSourceForDestination(executor.buildMounts(mainBot, "/workspace/ses_main", "ubuntu", false), containerSharedCacheDir))
}

func TestOrgSharedCacheMountAndEnv(t *testing.T) {
	executor := newTestExecutor(nil)

	t.Run("non-bot org agent mounts per-org cache and sets cache env", func(t *testing.T) {
		agent := &types.DesktopAgent{SessionID: "ses_1", OrganizationID: "org_01abc"}
		for _, containerType := range []string{"headless", "ubuntu"} {
			mounts := executor.buildMounts(agent, "/workspace/ses_1", containerType, false)
			require.Equal(t, "/data/org-cache/org_01abc", mountSourceForDestination(mounts, containerSharedCacheDir), containerType)

			env := executor.buildEnvVars(agent, "/workspace/ses_1", containerType)
			require.Contains(t, env, "HELIX_SHARED_CACHE=/opt/helix/cache", containerType)
			require.Contains(t, env, "PLAYWRIGHT_BROWSERS_PATH=/opt/helix/cache/ms-playwright", containerType)
			require.Contains(t, env, "PNPM_STORE_DIR=/opt/helix/cache/pnpm", containerType)
			require.Contains(t, env, "UV_CACHE_DIR=/opt/helix/cache/uv", containerType)
			require.Contains(t, env, "UV_LINK_MODE=hardlink", containerType)
			require.Contains(t, env, "GOMODCACHE=/opt/helix/cache/go/pkg/mod", containerType)
		}
	})

	t.Run("org bot does not mount or export shared cache", func(t *testing.T) {
		bot := &types.DesktopAgent{SessionID: "ses_bot", OrganizationID: "org_01abc", OrgWorkerID: "b-broker"}
		require.Empty(t, mountSourceForDestination(executor.buildMounts(bot, "/workspace/ses_bot", "ubuntu", false), containerSharedCacheDir))
		env := executor.buildEnvVars(bot, "/workspace/ses_bot", "ubuntu")
		require.Equal(t, 0, countEnvKey(env, "HELIX_SHARED_CACHE"))
		require.Equal(t, 0, countEnvKey(env, "PLAYWRIGHT_BROWSERS_PATH"))
	})

	t.Run("missing or invalid org id skips shared cache", func(t *testing.T) {
		for _, badOrg := range []string{"", "../other", "org/sub", "org with space"} {
			agent := &types.DesktopAgent{SessionID: "ses_bad", OrganizationID: badOrg}
			require.Empty(t, mountSourceForDestination(executor.buildMounts(agent, "/workspace/ses_bad", "headless", false), containerSharedCacheDir), badOrg)
			env := executor.buildEnvVars(agent, "/workspace/ses_bad", "headless")
			require.Equal(t, 0, countEnvKey(env, "HELIX_SHARED_CACHE"), badOrg)
		}
	})
}

func mountSourceForDestination(mounts []hydra.MountConfig, destination string) string {
	for _, item := range mounts {
		if item.Destination == destination {
			return item.Source
		}
	}
	return ""
}

func countEnvKey(env []string, key string) int {
	count := 0
	for _, entry := range env {
		if strings.HasPrefix(entry, key+"=") {
			count++
		}
	}
	return count
}

// Desktops with no cap (exploratory sessions, subscription logins) can use the
// whole host, so charging them a single core would undercharge the largest
// consumers. They bill at the standard desktop preset instead.
func TestDesktopBillingResourcesUsesStandardPresetWhenUncapped(t *testing.T) {
	standard := types.EffectiveSpecTaskSandboxResources(nil)

	vcpus, memoryMB := desktopBillingResources(&types.DesktopAgent{})
	require.Equal(t, standard.VCPUs, vcpus)
	require.Equal(t, standard.MemoryMB, memoryMB)

	vcpus, memoryMB = desktopBillingResources(&types.DesktopAgent{VCPUs: 8, MemoryMB: 16384})
	require.Equal(t, 8, vcpus)
	require.Equal(t, 16384, memoryMB)
}

// refusingMeter refuses every desktop start; the other methods are unused.
type refusingMeter struct {
	SandboxMeter
	err error
}

func (m refusingMeter) BeginSession(context.Context, *types.BeginSandboxSessionRequest) (*types.Sandbox, error) {
	return nil, m.err
}

// Auto-wake fails a turn at once only when it can recognise the refusal with
// errors.Is. A %v anywhere between the credit check and StartDesktop's caller
// would silently bring back the retry-then-"agent never came online" path.
func TestBeginSandboxMeteringKeepsCreditRefusalIdentity(t *testing.T) {
	executor := newTestExecutor(nil)
	executor.sandboxMeter = refusingMeter{err: fmt.Errorf("%w: balance 0.00, required 0.02", sandbox.ErrInsufficientCredits)}

	_, err := executor.beginSandboxMetering(context.Background(), &types.DesktopAgent{
		SessionID:      "ses_1",
		OrganizationID: "org_1",
		OrgWorkerID:    "bot",
	})

	require.ErrorIs(t, err, sandbox.ErrInsufficientCredits)
}

// The persisted task route drives every launch (start, resume, recreate all
// rebuild the agent and pass through resolveSpecTaskLaunchConfig).
func TestResolveSpecTaskLaunchConfigAppliesBrowserEgressRoute(t *testing.T) {
	for _, tc := range []struct {
		name  string
		route string
		want  string
	}{
		{"uk-proxy task", "uk-proxy", "uk-proxy"},
		{"us-proxy task", "us-proxy", "us-proxy"},
		{"direct task", types.BrowserEgressDirect, types.BrowserEgressDirect},
		{"pre-existing task without the column", "", types.BrowserEgressDirect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			mockStore := store.NewMockStore(ctrl)
			executor := newTestExecutor(mockStore)
			mockStore.EXPECT().GetSpecTask(gomock.Any(), "spt_1").Return(&types.SpecTask{
				ID: "spt_1", ProjectID: "prj_1", BrowserEgressRoute: tc.route,
			}, nil)
			agent := &types.DesktopAgent{SessionID: "ses_1", SpecTaskID: "spt_1"}
			require.NoError(t, executor.resolveSpecTaskLaunchConfig(context.Background(), agent))
			require.Equal(t, tc.want, agent.BrowserEgress)
		})
	}
}

// A caller-supplied route is discarded: only a spec task can grant a route.
func TestResolveSpecTaskLaunchConfigDiscardsCallerBrowserEgress(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockStore := store.NewMockStore(ctrl)
	executor := newTestExecutor(mockStore)

	agent := &types.DesktopAgent{SessionID: "ses_1", BrowserEgress: "uk-proxy"}
	require.NoError(t, executor.resolveSpecTaskLaunchConfig(context.Background(), agent))
	require.Equal(t, types.BrowserEgressDirect, agent.BrowserEgress)

	mockStore.EXPECT().GetSpecTask(gomock.Any(), "spt_direct").Return(&types.SpecTask{ID: "spt_direct", ProjectID: "prj_1"}, nil)
	agent = &types.DesktopAgent{SessionID: "ses_2", SpecTaskID: "spt_direct", BrowserEgress: "uk-proxy"}
	require.NoError(t, executor.resolveSpecTaskLaunchConfig(context.Background(), agent))
	require.Equal(t, types.BrowserEgressDirect, agent.BrowserEgress)
}
