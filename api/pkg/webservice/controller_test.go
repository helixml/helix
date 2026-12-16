package webservice

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/helixml/helix/api/pkg/config"
	"github.com/helixml/helix/api/pkg/hydra"
	"github.com/helixml/helix/api/pkg/sandbox"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/types"
	"go.uber.org/mock/gomock"
)

func TestShellEscape(t *testing.T) {
	cases := map[string]string{
		"":                                 "''",
		"simple":                           "'simple'",
		"with spaces":                      "'with spaces'",
		"path/to/file.txt":                 "'path/to/file.txt'",
		"abc'def":                          `'abc'\''def'`,
		"; rm -rf / # injection attempt":   "'; rm -rf / # injection attempt'",
		"$(cat /etc/passwd)":               "'$(cat /etc/passwd)'",
		"`hostname`":                       "'`hostname`'",
		"https://user:p@ss@github.com/o/r": "'https://user:p@ss@github.com/o/r'",
	}
	for in, want := range cases {
		if got := shellEscape(in); got != want {
			t.Errorf("shellEscape(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDeployCloneURL(t *testing.T) {
	tests := []struct {
		name string
		repo *types.GitRepository
		want string
	}{
		{
			name: "hosted repository uses sandbox API proxy",
			repo: &types.GitRepository{ID: "repo_123", CloneURL: "https://helix.example/git/repo_123"},
			want: hydra.SandboxAPIProxyURL + "/git/repo_123",
		},
		{
			name: "external mirror uses sandbox API proxy",
			repo: &types.GitRepository{
				ID:          "repo_456",
				IsExternal:  true,
				ExternalURL: "https://github.com/helixml/helix.git",
				CloneURL:    "https://helix.example/git/repo_456",
			},
			want: hydra.SandboxAPIProxyURL + "/git/repo_456",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := deployCloneURL(tt.repo); got != tt.want {
				t.Fatalf("deployCloneURL() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestProjectSecretEnv(t *testing.T) {
	ctx := context.Background()

	// No getter wired: returns empty, never nil-panics.
	c := &Controller{}
	if got := c.projectSecretEnv(ctx, "prj_1", "sbx_1"); len(got) != 0 {
		t.Errorf("expected empty env with no getter, got %v", got)
	}

	// Empty project ID: getter must not be called.
	called := false
	c.SetProjectSecretsGetter(func(context.Context, string) ([]string, error) {
		called = true
		return []string{"X=1"}, nil
	})
	if got := c.projectSecretEnv(ctx, "", "sbx_1"); len(got) != 0 || called {
		t.Errorf("expected no getter call for empty project, got %v called=%v", got, called)
	}

	// Getter returns secrets: they are passed through verbatim.
	c.SetProjectSecretsGetter(func(_ context.Context, projectID string) ([]string, error) {
		if projectID != "prj_1" {
			t.Errorf("unexpected project id %q", projectID)
		}
		return []string{"API_KEY=prod", "DB_URL=prod"}, nil
	})
	got := c.projectSecretEnv(ctx, "prj_1", "sbx_1")
	if len(got) != 2 || got[0] != "API_KEY=prod" || got[1] != "DB_URL=prod" {
		t.Errorf("expected prod secrets passed through, got %v", got)
	}

	// Getter error: deploy is not blocked, env is empty.
	c.SetProjectSecretsGetter(func(context.Context, string) ([]string, error) {
		return nil, errors.New("boom")
	})
	if got := c.projectSecretEnv(ctx, "prj_1", "sbx_1"); len(got) != 0 {
		t.Errorf("expected empty env on getter error, got %v", got)
	}
}

// TestDeployScriptPreparesBeforeStop keeps the current app serving if Git or
// startup-script validation fails, while preserving the single-writer rule.
func TestDeployScriptPreparesBeforeStop(t *testing.T) {
	script := deployScript("https://github.com/o/r.git", "abc123", "main", "myrepo", 3000)

	prepareIdx := strings.Index(script, `if [ ! -f "$SPECS/.helix/startup.sh" ]`)
	ownershipIdx := strings.Index(script, `chown -hR retro:retro "$CODE" "$SPECS"`)
	killIdx := strings.Index(script, "kill -TERM")
	launchIdx := strings.Index(script, `setsid "${STARTUP_USER[@]}"`)
	if prepareIdx < 0 {
		t.Fatalf("deploy script never validates the replacement startup script: %s", script)
	}
	if killIdx < 0 {
		t.Fatalf("deploy script never stops the previous app: %s", script)
	}
	if launchIdx < 0 {
		t.Fatalf("deploy script never launches startup.sh: %s", script)
	}
	if prepareIdx > killIdx {
		t.Errorf("deploy script stops the old app before preparing the replacement (prepare@%d > kill@%d)", prepareIdx, killIdx)
	}
	if ownershipIdx < 0 || ownershipIdx > killIdx {
		t.Errorf("deploy script stops the old app before preparing rootless ownership (ownership@%d > kill@%d)", ownershipIdx, killIdx)
	}
	if killIdx > launchIdx {
		t.Errorf("deploy script launches the app before stopping the old one (kill@%d > launch@%d) — two writers on /data", killIdx, launchIdx)
	}
}

func TestDeployScriptTrustsOnlyItsCheckout(t *testing.T) {
	script := deployScript("https://github.com/o/r.git", "", "main", "myrepo", 8080)
	if !strings.Contains(script, `git -c safe.directory="$CODE" -C "$CODE" fetch --all`) {
		t.Fatalf("Git commands do not trust the known checkout:\n%s", script)
	}
	if strings.Contains(script, `git -C "$CODE"`) || strings.Contains(script, "safe.directory=*") || strings.Contains(script, "config --global") {
		t.Fatalf("deploy script grants broader Git trust than its checkout:\n%s", script)
	}
}

func TestDeployScriptGitFailureLeavesCurrentAppRunning(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	codeDir := filepath.Join(tmp, "workspace", "myrepo")
	binDir := filepath.Join(tmp, "bin")
	for _, dir := range []string{dataDir, filepath.Join(codeDir, ".git"), binDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	sentinel := exec.Command("sleep", "30")
	if err := sentinel.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sentinel.Process.Kill()
		_, _ = sentinel.Process.Wait()
	})
	if err := os.WriteFile(filepath.Join(dataDir, ".helix-webservice.pid"), []byte(strconv.Itoa(sentinel.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}

	gitArgs := filepath.Join(tmp, "git-args")
	fakeGit := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$GIT_ARGS\"\nexit 42\n"
	if err := os.WriteFile(filepath.Join(binDir, "git"), []byte(fakeGit), 0o755); err != nil {
		t.Fatal(err)
	}

	script := deployScript("https://github.com/o/r.git", "", "main", "myrepo", 8080)
	script = strings.ReplaceAll(script, "/workspace", filepath.Join(tmp, "workspace"))
	script = strings.ReplaceAll(script, "/data", dataDir)
	cmd := exec.Command("/bin/bash", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+binDir+":"+os.Getenv("PATH"), "GIT_ARGS="+gitArgs)
	if err := cmd.Run(); err == nil {
		t.Fatal("deploy unexpectedly succeeded with failing Git")
	}
	if err := sentinel.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("current app was stopped before Git preparation failed: %v", err)
	}
	args, err := os.ReadFile(gitArgs)
	if err != nil {
		t.Fatal(err)
	}
	want := "-c\nsafe.directory=" + codeDir + "\n-C\n" + codeDir + "\n"
	if !strings.HasPrefix(string(args), want) {
		t.Fatalf("Git did not receive trust for the exact checkout; args:\n%s", args)
	}
}

// TestDeployScriptDeploysOverLocalEdits — a hand-edited checkout must not
// block the deploy (we-find.ai, 2026-12-03: every deploy and recovery failed on
// "Your local changes ... would be overwritten by checkout"). The edits are
// kept as a patch under /data and the requested commit is deployed.
func TestDeployScriptDeploysOverLocalEdits(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "data")
	origin := filepath.Join(tmp, "origin")
	seed := filepath.Join(tmp, "seed")
	codeDir := filepath.Join(tmp, "workspace", "myrepo")
	gitEnv := append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = gitEnv
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	run(tmp, "init", "-q", "--bare", "-b", "main", origin)
	run(tmp, "init", "-q", "-b", "main", seed)
	write(filepath.Join(seed, "main.go"), "v1\n")
	run(seed, "add", ".")
	run(seed, "commit", "-qm", "v1")
	run(seed, "push", "-q", origin, "main")
	run(seed, "checkout", "-q", "--orphan", "helix-specs")
	run(seed, "rm", "-rqf", ".")
	write(filepath.Join(seed, ".helix", "startup.sh"), "#!/bin/bash\nexit 0\n")
	run(seed, "add", ".")
	run(seed, "commit", "-qm", "specs")
	run(seed, "push", "-q", origin, "helix-specs")

	// The deployed checkout, hand-edited the way the hotfix was.
	run(tmp, "clone", "-q", origin, codeDir)
	write(filepath.Join(codeDir, "main.go"), "hotfix\n")

	// Upstream moves on to the commit being deployed.
	run(seed, "checkout", "-q", "main")
	write(filepath.Join(seed, "main.go"), "v2\n")
	run(seed, "commit", "-qam", "v2")
	run(seed, "push", "-q", origin, "main")
	want := run(seed, "rev-parse", "HEAD")

	script := deployScript(origin, want, "main", "myrepo", 8080)
	script = strings.ReplaceAll(script, "/workspace", filepath.Join(tmp, "workspace"))
	script = strings.ReplaceAll(script, "/data", dataDir)
	cmd := exec.Command("/bin/bash", "-c", script)
	cmd.Env = gitEnv
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("deploy failed over local edits: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "WARNING: discarding local changes") {
		t.Errorf("discarded edits were not reported:\n%s", out)
	}
	if got := run(codeDir, "rev-parse", "HEAD"); got != want {
		t.Errorf("deployed %s, want %s", got, want)
	}
	if b, _ := os.ReadFile(filepath.Join(codeDir, "main.go")); string(b) != "v2\n" {
		t.Errorf("worktree has %q, want the deployed commit's content", b)
	}
	patches, _ := filepath.Glob(filepath.Join(dataDir, ".helix-webservice-discarded-*.patch"))
	if len(patches) != 1 {
		t.Fatalf("want one saved patch, got %v", patches)
	}
	if b, _ := os.ReadFile(patches[0]); !strings.Contains(string(b), "+hotfix") {
		t.Errorf("saved patch does not hold the local edit:\n%s", b)
	}
}

// TestDeployScriptExportsDataDirAndPort — the app receives the durable data
// dir and its port via env so it knows where to persist state.
func TestDeployScriptExportsDataDirAndPort(t *testing.T) {
	script := deployScript("https://github.com/o/r.git", "", "main", "myrepo", 8080)
	for _, want := range []string{
		"HELIX_WEB_SERVICE_DATA_DIR=/data",
		"HELIX_WEB_SERVICE_PORT=8080",
		"/data/.helix-webservice.pid",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("deploy script missing %q:\n%s", want, script)
		}
	}
	// The startup script is sourced from the helix-specs branch, checked out as
	// a SIBLING worktree of the code (not overlaid into it).
	if !strings.Contains(script, `worktree add --force --detach "$SPECS" FETCH_HEAD`) {
		t.Errorf("helix-specs must be checked out as a sibling worktree:\n%s", script)
	}
}

func TestDeployScriptRunsRootlessStartupAsRetro(t *testing.T) {
	script := deployScript("https://github.com/o/r.git", "", "main", "myrepo", 8080)
	for _, want := range []string{
		`STARTUP_USER=()`,
		`[ "${HELIX_ROOTLESS_CONTAINER_ENGINE:-}" = "1" ]`,
		`chown -hR retro:retro "$CODE" "$SPECS"`,
		`chown -hR retro:retro /home/retro/.docker`,
		`STARTUP_USER=(gosu retro env HOME=/home/retro USER=retro LOGNAME=retro XDG_RUNTIME_DIR=/run/user/1000)`,
		`setsid "${STARTUP_USER[@]}" env HELIX_WEB_SERVICE_PORT=8080 HELIX_WEB_SERVICE_DATA_DIR=/data bash "$SPECS/.helix/startup.sh" >"$LOGFILE" 2>&1 &`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("deploy script missing %q:\n%s", want, script)
		}
	}
}

// TestDeployScriptChecksOutSHA — when a SHA is given it is checked out (in the
// code worktree).
func TestDeployScriptChecksOutSHA(t *testing.T) {
	script := deployScript("https://github.com/o/r.git", "deadbeef", "main", "myrepo", 8080)
	if !strings.Contains(script, "checkout --force --detach 'deadbeef'") {
		t.Errorf("expected checkout of the requested SHA:\n%s", script)
	}
}

// TestDeployScriptMirrorsSpecTaskLayout encodes the core guarantee: the deploy
// reproduces the spec-task workspace layout so a startup script behaves
// identically in both contexts. The app code is cloned into its own dir and
// helix-specs is a SIBLING worktree (never a subdir of the code); startup.sh is
// invoked with CWD = the code dir and $0 = the helix-specs worktree.
func TestDeployScriptMirrorsSpecTaskLayout(t *testing.T) {
	script := deployScript("https://github.com/o/r.git", "", "main", "myrepo", 8080)
	for _, want := range []string{
		`CODE='/workspace/myrepo'`,
		`SPECS=/workspace/helix-specs`,
		`git -c safe.directory="$CODE" -C "$CODE" worktree add --force --detach "$SPECS" FETCH_HEAD`,
		`cd "$CODE"`,
		`bash "$SPECS/.helix/startup.sh"`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("deploy script missing %q (spec-task layout parity):\n%s", want, script)
		}
	}
	// helix-specs must be a SIBLING, not nested under the code dir — otherwise
	// `dirname "$0"/..` resolves to the code dir in web-service but the
	// helix-specs worktree in spec-task, re-introducing the asymmetry.
	if strings.Contains(script, "/workspace/myrepo/helix-specs") {
		t.Errorf("helix-specs must not be nested under the code dir:\n%s", script)
	}
}

// TestLastLiveSHA picks the most recent live/superseded deploy with a SHA,
// skipping pending/failed rows — that is the commit we roll back to.
func TestLastLiveSHA(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	st := store.NewMockStore(ctrl)
	c := &Controller{store: st}

	st.EXPECT().ListWebServiceDeploys(gomock.Any(), "prj_1", gomock.Any()).Return([]*types.WebServiceDeploy{
		{Status: types.WebServiceDeployStatusFailed, CommitSHA: "bad"},
		{Status: types.WebServiceDeployStatusSuperseded, CommitSHA: "good"},
		{Status: types.WebServiceDeployStatusLive, CommitSHA: "older"},
	}, nil)

	if got := c.lastLiveSHA(context.Background(), "prj_1"); got != "good" {
		t.Errorf("lastLiveSHA = %q, want %q", got, "good")
	}
}

// TestLastLiveSHANone — no prior good deploy means nothing to roll back to.
func TestLastLiveSHANone(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()
	st := store.NewMockStore(ctrl)
	c := &Controller{store: st}

	st.EXPECT().ListWebServiceDeploys(gomock.Any(), "prj_1", gomock.Any()).Return([]*types.WebServiceDeploy{
		{Status: types.WebServiceDeployStatusFailed, CommitSHA: "bad"},
	}, nil)

	if got := c.lastLiveSHA(context.Background(), "prj_1"); got != "" {
		t.Errorf("lastLiveSHA = %q, want empty", got)
	}
}

func TestEnsureSandboxPinsReplacementToRecordedHost(t *testing.T) {
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	runtimes, err := sandbox.NewRuntimeRegistry(config.Sandboxes{
		Runtimes:       "headless-ubuntu=ubuntu:22.04|sleep infinity",
		DefaultRuntime: "headless-ubuntu",
	})
	if err != nil {
		t.Fatal(err)
	}
	c := New(st, sandbox.New(st, nil, runtimes, "", ""))

	st.EXPECT().GetSandbox(gomock.Any(), "sbx_gone").Return(nil, store.ErrNotFound)
	st.EXPECT().GetSystemSettings(gomock.Any()).Return(&types.SystemSettings{}, nil)
	st.EXPECT().ListSandboxes(gomock.Any(), gomock.Any()).Return(nil, nil)
	st.EXPECT().ListSandboxInstances(gomock.Any()).Return([]*types.SandboxInstance{{ID: "host-pinned", Status: "online"}}, nil)
	st.EXPECT().CreateSandbox(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, sb *types.Sandbox) (*types.Sandbox, error) {
			if sb.HostDeviceID != "host-pinned" {
				t.Fatalf("replacement host = %q, want host-pinned", sb.HostDeviceID)
			}
			return nil, errors.New("stop after placement assertion")
		},
	)

	_, err = c.ensureSandbox(context.Background(), DeployRequest{Owner: "usr_1"}, &types.Project{
		ID: "prj_1", OrganizationID: "org_1",
	}, &types.ProjectWebServiceState{
		ProjectID: "prj_1", ActiveSandboxID: "sbx_gone", HostDeviceID: "host-pinned",
	})
	if err == nil || !strings.Contains(err.Error(), "stop after placement assertion") {
		t.Fatalf("ensureSandbox error = %v", err)
	}
}

func TestEnsureSandboxRefusesRunnerPinMismatch(t *testing.T) {
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	runtimes, err := sandbox.NewRuntimeRegistry(config.Sandboxes{
		Runtimes:       "headless-ubuntu=ubuntu:22.04|sleep infinity",
		DefaultRuntime: "headless-ubuntu",
	})
	if err != nil {
		t.Fatal(err)
	}
	c := New(st, sandbox.New(st, nil, runtimes, "", ""))
	state := &types.ProjectWebServiceState{
		ProjectID: "prj_1", ActiveSandboxID: "sbx_live", HostDeviceID: "host-stale",
	}
	st.EXPECT().GetSandbox(gomock.Any(), "sbx_live").Return(&types.Sandbox{
		ID: "sbx_live", HostDeviceID: "host-current", Status: types.SandboxStatusRunning,
	}, nil)
	_, err = c.ensureSandbox(context.Background(), DeployRequest{Owner: "usr_1"}, &types.Project{
		ID: "prj_1", OrganizationID: "org_1",
	}, state)
	if err == nil || !strings.Contains(err.Error(), `persistent data is pinned to runner "host-stale"`) {
		t.Fatalf("ensureSandbox error = %v", err)
	}
}

func TestEnsureSandboxRefusesActiveSandboxWithoutRunner(t *testing.T) {
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	runtimes, err := sandbox.NewRuntimeRegistry(config.Sandboxes{
		Runtimes:       "headless-ubuntu=ubuntu:22.04|sleep infinity",
		DefaultRuntime: "headless-ubuntu",
	})
	if err != nil {
		t.Fatal(err)
	}
	c := New(st, sandbox.New(st, nil, runtimes, "", ""))
	st.EXPECT().GetSandbox(gomock.Any(), "sbx_live").Return(&types.Sandbox{
		ID: "sbx_live", Status: types.SandboxStatusRunning,
	}, nil)

	_, err = c.ensureSandbox(context.Background(), DeployRequest{Owner: "usr_1"}, &types.Project{
		ID: "prj_1", OrganizationID: "org_1",
	}, &types.ProjectWebServiceState{
		ProjectID: "prj_1", ActiveSandboxID: "sbx_live", HostDeviceID: "host-with-data",
	})
	if err == nil || !strings.Contains(err.Error(), "has no pinned runner") {
		t.Fatalf("ensureSandbox error = %v", err)
	}
}

func TestWaitForReadyProbeStopsWhenSandboxIsMissing(t *testing.T) {
	c := &Controller{readinessWait: time.Minute, readinessPoll: time.Millisecond}
	calls := 0

	err := c.waitForReadyProbe(context.Background(), "sbx_1", 8080, func(context.Context, string, int) error {
		calls++
		return hydra.ErrDevContainerNotFound
	})

	if !errors.Is(err, hydra.ErrDevContainerNotFound) {
		t.Fatalf("expected missing sandbox error, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected one probe, got %d", calls)
	}
}

func TestWaitForReadyProbeRetriesTransientFailure(t *testing.T) {
	c := &Controller{readinessWait: time.Second, readinessPoll: time.Millisecond}
	calls := 0

	err := c.waitForReadyProbe(context.Background(), "sbx_1", 8080, func(context.Context, string, int) error {
		calls++
		if calls == 1 {
			return errors.New("revdial reconnecting")
		}
		return nil
	})

	if err != nil {
		t.Fatalf("expected transient failure to recover, got %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected two probes, got %d", calls)
	}
}

func TestWaitForReadyProbeStopsWhenDeployIsSuperseded(t *testing.T) {
	c := &Controller{readinessWait: time.Minute, readinessPoll: time.Millisecond}
	calls := 0

	err := c.waitForReadyProbe(context.Background(), "sbx_1", 8080, func(context.Context, string, int) error {
		calls++
		return errDeploySuperseded
	})

	if !errors.Is(err, errDeploySuperseded) {
		t.Fatalf("expected superseded error, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected one probe, got %d", calls)
	}
}

func TestServiceGenerationRejectsOldListenerDuringReplacementBuild(t *testing.T) {
	before := serviceGeneration{
		dockerIDs:      map[string]struct{}{"old-container": {}},
		listenerInodes: map[string]struct{}{"101": {}},
	}

	duringBuild := serviceGeneration{
		dockerIDs:      map[string]struct{}{"old-container": {}},
		listenerInodes: map[string]struct{}{"202": {}},
	}
	if before.replacedBy(duringBuild) {
		t.Fatal("old container must not become ready merely because its proxy listener restarted")
	}

	afterReplacement := serviceGeneration{
		dockerIDs:      map[string]struct{}{"new-container": {}},
		listenerInodes: map[string]struct{}{"303": {}},
	}
	if !before.replacedBy(afterReplacement) {
		t.Fatal("replacement container must be accepted as a new service generation")
	}
}

func TestServiceGenerationTracksNativeListenerReplacement(t *testing.T) {
	before := serviceGeneration{listenerInodes: map[string]struct{}{"101": {}}}
	if before.replacedBy(serviceGeneration{listenerInodes: map[string]struct{}{"101": {}}}) {
		t.Fatal("same native listener must not satisfy redeploy readiness")
	}
	if !before.replacedBy(serviceGeneration{listenerInodes: map[string]struct{}{"202": {}}}) {
		t.Fatal("new native listener must satisfy generation readiness")
	}
}

func TestServiceGenerationSupportsRuntimeTransitions(t *testing.T) {
	docker := serviceGeneration{
		dockerIDs:      map[string]struct{}{"old-container": {}},
		listenerInodes: map[string]struct{}{"101": {}},
	}
	native := serviceGeneration{
		listenerInodes: map[string]struct{}{"202": {}},
	}
	if !docker.replacedBy(native) {
		t.Fatal("new native listener must replace a removed Docker container")
	}
	if !native.replacedBy(serviceGeneration{
		dockerIDs: map[string]struct{}{"new-container": {}},
	}) {
		t.Fatal("new published Docker container must replace a removed native listener")
	}
	if native.replacedBy(serviceGeneration{
		dockerIDs:      map[string]struct{}{"new-container": {}},
		listenerInodes: map[string]struct{}{"202": {}},
	}) {
		t.Fatal("new Docker evidence must not hide a native listener that is still active")
	}
}

func TestServiceGenerationRequiresPositiveReplacementEvidence(t *testing.T) {
	if (serviceGeneration{}).replacedBy(serviceGeneration{}) {
		t.Fatal("an empty generation must not satisfy first-deploy readiness")
	}
	before := serviceGeneration{listenerInodes: map[string]struct{}{"101": {}}}
	if before.replacedBy(serviceGeneration{}) {
		t.Fatal("an empty generation must not satisfy replacement readiness")
	}
}

func TestServiceGenerationScriptMatchesTCPHostPort(t *testing.T) {
	binDir := t.TempDir()
	fakeDocker := `#!/bin/sh
case "$1" in
  ps) echo 0123456789abcdef ;;
  inspect) echo "0123456789abcdef $FAKE_BINDING" ;;
  *) exit 2 ;;
esac`
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte(fakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}

	run := func(binding string) string {
		cmd := exec.Command("/bin/bash", "-c", serviceGenerationScript, "generation", "8080")
		cmd.Env = append(os.Environ(), "PATH="+binDir+":/usr/bin:/bin", "FAKE_BINDING="+binding)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("generation script failed: %v\n%s", err, out)
		}
		return string(out)
	}

	if out := run("8080/3000/tcp"); !strings.Contains(out, "docker_id=0123456789abcdef") {
		t.Fatalf("TCP host port was not identified:\n%s", out)
	}
	if out := run("8080/53/udp"); strings.Contains(out, "docker_id=") {
		t.Fatalf("UDP host port was identified as the HTTP service:\n%s", out)
	}
}

func TestProbeServiceReplacementRejectsOldListenerBeforeHTTP(t *testing.T) {
	old := serviceGeneration{listenerInodes: map[string]struct{}{"101": {}}}
	httpCalls := 0
	err := probeServiceReplacement(context.Background(), old, func() (serviceGeneration, error) {
		return old, nil
	}, func() error {
		httpCalls++
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "previous service generation") {
		t.Fatalf("expected old generation error, got %v", err)
	}
	if httpCalls != 0 {
		t.Fatalf("old listener reached HTTP probe %d times", httpCalls)
	}
}

func TestProbeServiceReplacementSandwichesHTTPWithGenerationChecks(t *testing.T) {
	old := serviceGeneration{listenerInodes: map[string]struct{}{"101": {}}}
	newGeneration := serviceGeneration{listenerInodes: map[string]struct{}{"202": {}}}
	inspections := 0
	err := probeServiceReplacement(context.Background(), old, func() (serviceGeneration, error) {
		inspections++
		if inspections == 1 {
			return newGeneration, nil
		}
		return old, nil
	}, func() error { return nil })
	if err == nil || !strings.Contains(err.Error(), "answered during replacement") {
		t.Fatalf("expected generation race error, got %v", err)
	}

	inspections = 0
	err = probeServiceReplacement(context.Background(), old, func() (serviceGeneration, error) {
		inspections++
		return newGeneration, nil
	}, func() error { return nil })
	if err != nil {
		t.Fatalf("expected stable replacement to pass, got %v", err)
	}
	if inspections != 2 {
		t.Fatalf("expected two generation inspections, got %d", inspections)
	}
}

func TestProbeServiceReplacementPreservesMissingSandboxSignal(t *testing.T) {
	err := probeServiceReplacement(context.Background(), serviceGeneration{}, func() (serviceGeneration, error) {
		return serviceGeneration{}, errors.New("exec failed")
	}, func() error { return hydra.ErrDevContainerNotFound })
	if !errors.Is(err, hydra.ErrDevContainerNotFound) {
		t.Fatalf("expected missing sandbox error, got %v", err)
	}
}

func TestProbeExpectedGenerationRequiresIncumbentToRemainServing(t *testing.T) {
	incumbent := serviceGeneration{dockerIDs: map[string]struct{}{"original": {}}}
	replacement := serviceGeneration{dockerIDs: map[string]struct{}{"replacement": {}}}
	for _, tc := range []struct {
		name    string
		after   serviceGeneration
		wantErr bool
	}{
		{name: "incumbent remains", after: incumbent},
		{name: "replacement took over", after: replacement, wantErr: true},
		{name: "listener disappeared", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := incumbent
			err := probeExpectedGeneration(context.Background(), incumbent, func() (serviceGeneration, error) {
				return current, nil
			}, func() error {
				current = tc.after
				return nil
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("incumbent probe error = %v, want error: %v", err, tc.wantErr)
			}
		})
	}
}

func TestMarkFailedIfCurrentDoesNotOverwriteSupersededDeploy(t *testing.T) {
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	c := &Controller{store: st}

	st.EXPECT().ListWebServiceDeploys(gomock.Any(), "prj_1", 1).Return([]*types.WebServiceDeploy{{ID: "wsd_new"}}, nil)

	c.markFailedIfCurrent(context.Background(), "prj_1", "wsd_old", "sbx_1", "old failure")
}

func TestMarkLiveIfCurrentDoesNotOverwriteNewerDeploy(t *testing.T) {
	ctrl := gomock.NewController(t)
	st := store.NewMockStore(ctrl)
	c := &Controller{store: st}

	st.EXPECT().ListWebServiceDeploys(gomock.Any(), "prj_1", 1).Return([]*types.WebServiceDeploy{{ID: "wsd_new"}}, nil)

	c.markLiveIfCurrent(context.Background(), "prj_1", "wsd_old", "sbx_old")
}

// TestDeployScriptWithoutSHADeploysBranchTip — a redeploy with no SHA (the
// Deploy button, default-branch push auto-deploy) must check out the fetched
// tip. Fetching alone leaves the first clone's commit in the worktree, so the
// "redeploy" rebuilt old code.
func TestDeployScriptWithoutSHADeploysBranchTip(t *testing.T) {
	script := deployScript("https://github.com/o/r.git", "", "main", "myrepo", 8080)
	fetch := strings.Index(script, `git -c safe.directory="$CODE" -C "$CODE" fetch --all`)
	checkout := strings.Index(script, "checkout --force --detach 'origin/main'")
	if fetch < 0 || checkout < fetch {
		t.Fatalf("expected the fetched origin/main to be checked out after the fetch:\n%s", script)
	}
	if !strings.Contains(deployScript("u", "", "", "myrepo", 8080), "checkout --force --detach 'origin/HEAD'") {
		t.Error("no default branch recorded: expected origin/HEAD")
	}
	if !strings.Contains(script, deployedSHAMarker) {
		t.Error("the script must report the commit it checked out")
	}
}

func TestDeployedSHAFromOutput(t *testing.T) {
	out := "Cloning...\n" + deployedSHAMarker + "70e2a08abc\n"
	if got := deployedSHAFromOutput(out); got != "70e2a08abc" {
		t.Fatalf("got %q", got)
	}
	if got := deployedSHAFromOutput("no marker"); got != "" {
		t.Fatalf("got %q", got)
	}
}

// TestStartCrashedContainersScript runs the script against a fake docker:
// containers that crashed (non-zero exit) get a restart policy and are
// started; one-shot jobs that exited 0 are left alone.
func TestStartCrashedContainersScript(t *testing.T) {
	tmp := t.TempDir()
	log := filepath.Join(tmp, "docker.log")
	fake := `#!/bin/sh
case "$1" in
  ps) printf 'app\nmigrate\nworker\n' ;;
  inspect) case "$4" in app) echo 255 ;; migrate) echo 0 ;; worker) echo 137 ;; esac ;;
  *) echo "$@" >> "$DOCKER_LOG" ;;
esac
`
	if err := os.WriteFile(filepath.Join(tmp, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", startCrashedContainersScript)
	cmd.Env = append(os.Environ(), "PATH="+tmp+":"+os.Getenv("PATH"), "DOCKER_LOG="+log)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("script failed: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "2" {
		t.Errorf("started count = %q, want 2", got)
	}
	calls, _ := os.ReadFile(log)
	want := "update --restart unless-stopped app worker\nstart app worker\n"
	if string(calls) != want {
		t.Errorf("docker calls:\n%s\nwant:\n%s", calls, want)
	}
}
