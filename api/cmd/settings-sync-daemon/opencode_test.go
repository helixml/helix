package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMain stands in for the version marker the desktop image writes, which
// every opencode session needs to choose its state directory, and keeps state
// migration away from a real ~/work when tests run inside a desktop.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "opencode-version-")
	if err != nil {
		panic(err)
	}
	OpenCodeStateRoot = filepath.Join(dir, "state")
	OpenCodeBakedVersionFile = filepath.Join(dir, "opencode.version")
	if err := os.WriteFile(OpenCodeBakedVersionFile, []byte("1.18.18\n"), 0o644); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func openCodeDaemon() *SettingsDaemon {
	return &SettingsDaemon{
		httpClient: http.DefaultClient,
		codeAgentConfig: &CodeAgentConfig{
			Runtime:         "opencode",
			BaseURL:         "http://outer-api:8080/v1",
			Model:           "anthropic/claude-opus-4-8",
			APIType:         "openai",
			MaxTokens:       200000,
			MaxOutputTokens: 32000,
		},
		userAPIKey: "hl-test-key",
	}
}

// decodeOpenCodeConfig pulls the config back out of the generated agent_servers
// entry, which is how the agent actually receives it.
func decodeOpenCodeConfig(t *testing.T, cfg map[string]interface{}) map[string]interface{} {
	t.Helper()
	entry, ok := cfg["opencode"].(map[string]interface{})
	require.True(t, ok, "agent_servers must contain an opencode entry for the opencode runtime")
	env, ok := entry["env"].(map[string]interface{})
	require.True(t, ok, "opencode entry must carry an env map")
	raw, ok := env["OPENCODE_CONFIG_CONTENT"].(string)
	require.True(t, ok, "opencode env must carry OPENCODE_CONFIG_CONTENT")

	var decoded map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(raw), &decoded))
	return decoded
}

func TestOpenCodeAgentServerUsesBakedBinaryByDefault(t *testing.T) {
	d := openCodeDaemon()

	cfg := d.generateAgentServerConfig()
	entry, ok := cfg["opencode"].(map[string]interface{})
	require.True(t, ok)

	assert.Equal(t, OpenCodeBakedBinary, entry["command"],
		"with no admin override the session must run the binary baked into the image")
	assert.Equal(t, []string{"acp"}, entry["args"])
	assert.Equal(t, "custom", entry["type"],
		"Zed deserializes agent_servers with a tagged enum; the entry must declare type=custom")
}

// The container also exports OPENAI_API_KEY / ANTHROPIC_API_KEY for other
// runtimes. Without enabled_providers, opencode auto-registers those as direct
// providers (plus its own free "Zen" models) and the user can pick a model that
// bypasses the Helix proxy entirely — no routing, no billing.
func TestOpenCodeConfigRestrictsProvidersToHelix(t *testing.T) {
	d := openCodeDaemon()

	decoded := decodeOpenCodeConfig(t, d.generateAgentServerConfig())

	enabled, ok := decoded["enabled_providers"].([]interface{})
	require.True(t, ok, "config must gate providers so ambient API keys cannot be used directly")
	assert.Equal(t, []interface{}{"helix"}, enabled)

	providers, ok := decoded["provider"].(map[string]interface{})
	require.True(t, ok)
	assert.Len(t, providers, 1, "only the Helix-proxied provider may be declared")

	helix, ok := providers["helix"].(map[string]interface{})
	require.True(t, ok)
	options, ok := helix["options"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "http://outer-api:8080/v1", options["baseURL"])
	assert.Equal(t, "{env:HELIX_API_KEY}", options["apiKey"],
		"the key must be referenced from env, not inlined into Zed's settings.json")
}

// A headless sandbox has nobody to click "Allow". Without a blanket allow the
// agent stalls on the first edit waiting for a session/request_permission
// nobody will answer — the same failure --yolo prevents for qwen.
func TestOpenCodeConfigAutoApprovesToolCalls(t *testing.T) {
	d := openCodeDaemon()

	decoded := decodeOpenCodeConfig(t, d.generateAgentServerConfig())

	permissions, ok := decoded["permission"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "allow", permissions["*"])
	assert.Equal(t, "allow", permissions["external_directory"])
	assert.Equal(t, "deny", permissions["doom_loop"],
		"headless mode must reject OpenCode's third identical tool call instead of approving an infinite loop")
	assert.Equal(t, false, decoded["autoupdate"],
		"opencode must never swap its own binary mid-session; the version is pinned by the image or the admin override")
}

func TestOpenCodeConfigLoadsMediaBudgetPlugin(t *testing.T) {
	decoded := decodeOpenCodeConfig(t, openCodeDaemon().generateAgentServerConfig())

	assert.Equal(t, []interface{}{openCodeMediaBudgetPlugin}, decoded["plugin"])
}

func TestOpenCodeConfigBoundsDeepSeekV4FlashTurns(t *testing.T) {
	d := openCodeDaemon()
	d.codeAgentConfig.Model = "ds4-flash-node06/deepseek-v4-flash"

	decoded := decodeOpenCodeConfig(t, d.generateAgentServerConfig())
	agents, ok := decoded["agent"].(map[string]interface{})
	require.True(t, ok)
	build, ok := agents["build"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, float64(openCodeDeepSeekV4FlashSteps), build["steps"])
}

func TestOpenCodeConfigDoesNotCapOtherModels(t *testing.T) {
	decoded := decodeOpenCodeConfig(t, openCodeDaemon().generateAgentServerConfig())
	assert.NotContains(t, decoded, "agent")
}

func TestOpenCodeConfigModelIsProviderQualified(t *testing.T) {
	d := openCodeDaemon()

	decoded := decodeOpenCodeConfig(t, d.generateAgentServerConfig())

	assert.Equal(t, "helix/anthropic/claude-opus-4-8", decoded["model"])
	assert.Equal(t, "helix/anthropic/claude-opus-4-8", decoded["small_model"])

	providers := decoded["provider"].(map[string]interface{})
	models := providers["helix"].(map[string]interface{})["models"].(map[string]interface{})
	model, ok := models["anthropic/claude-opus-4-8"].(map[string]interface{})
	require.True(t, ok, "the model id declared to opencode must be the provider-prefixed id the Helix proxy routes on")

	limit, ok := model["limit"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, float64(200000), limit["context"])
	assert.Equal(t, float64(32000), limit["output"])
}

func TestOpenCodeConfigDisplaysModelWithoutProviderRoutingID(t *testing.T) {
	d := openCodeDaemon()
	d.codeAgentConfig.Provider = "pe_01m0zdqzjds298g7"
	d.codeAgentConfig.Model = "pe_01m0zdqzjds298g7/cohere/north-mini-code:free"

	decoded := decodeOpenCodeConfig(t, d.generateAgentServerConfig())
	assert.Equal(t, "helix/pe_01m0zdqzjds298g7/cohere/north-mini-code:free", decoded["model"])

	providers := decoded["provider"].(map[string]interface{})
	models := providers["helix"].(map[string]interface{})["models"].(map[string]interface{})
	model := models["pe_01m0zdqzjds298g7/cohere/north-mini-code:free"].(map[string]interface{})
	assert.Equal(t, "cohere/north-mini-code:free", model["name"])
}

// Zero limits would tell opencode the context window is empty, so it would
// compact after every turn. Unknown limits must be omitted instead.
func TestOpenCodeConfigOmitsUnknownLimits(t *testing.T) {
	d := openCodeDaemon()
	d.codeAgentConfig.MaxTokens = 0
	d.codeAgentConfig.MaxOutputTokens = 0

	decoded := decodeOpenCodeConfig(t, d.generateAgentServerConfig())

	providers := decoded["provider"].(map[string]interface{})
	models := providers["helix"].(map[string]interface{})["models"].(map[string]interface{})
	model := models["anthropic/claude-opus-4-8"].(map[string]interface{})
	assert.NotContains(t, model, "limit")
}

func TestOpenCodeConfigPassesReasoningEffort(t *testing.T) {
	d := openCodeDaemon()
	d.codeAgentConfig.ReasoningEffort = "high"

	decoded := decodeOpenCodeConfig(t, d.generateAgentServerConfig())

	providers := decoded["provider"].(map[string]interface{})
	models := providers["helix"].(map[string]interface{})["models"].(map[string]interface{})
	model := models["anthropic/claude-opus-4-8"].(map[string]interface{})
	options, ok := model["options"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "high", options["reasoningEffort"])
}

func TestOpenCodeImageCapabilityIntegration(t *testing.T) {
	var wireConfig CodeAgentConfig
	require.NoError(t, json.Unmarshal([]byte(`{
		"runtime":"opencode",
		"base_url":"http://outer-api:8080/v1",
		"model":"vision-provider/qwen3.8-27b",
		"api_type":"openai",
		"input_modalities":["text","image"],
		"output_modalities":["text"]
	}`), &wireConfig))

	d := openCodeDaemon()
	d.codeAgentConfig = &wireConfig
	decoded := decodeOpenCodeConfig(t, d.generateAgentServerConfig())

	providers := decoded["provider"].(map[string]interface{})
	models := providers["helix"].(map[string]interface{})["models"].(map[string]interface{})
	model := models["vision-provider/qwen3.8-27b"].(map[string]interface{})
	assert.Equal(t, true, model["attachment"])
	assert.Equal(t, map[string]interface{}{
		"input":  []interface{}{"text", "image"},
		"output": []interface{}{"text"},
	}, model["modalities"])
}

func TestOpenCodeConfigFiltersUnsupportedChatCompletionInputModalities(t *testing.T) {
	d := openCodeDaemon()
	d.codeAgentConfig.Model = "anthropic/claude-fable-5"
	d.codeAgentConfig.InputModalities = []string{"text", "image", "file", "audio", "video"}
	d.codeAgentConfig.OutputModalities = []string{"text", "file"}

	decoded := decodeOpenCodeConfig(t, d.generateAgentServerConfig())
	providers := decoded["provider"].(map[string]interface{})
	models := providers["helix"].(map[string]interface{})["models"].(map[string]interface{})
	model := models["anthropic/claude-fable-5"].(map[string]interface{})
	assert.Equal(t, true, model["attachment"])
	assert.Equal(t, map[string]interface{}{
		"input":  []interface{}{"text", "image"},
		"output": []interface{}{"text", "pdf"},
	}, model["modalities"])
}

func TestOpenCodeConfigDoesNotEnableAttachmentsForNonImageModalitiesOnly(t *testing.T) {
	d := openCodeDaemon()
	d.codeAgentConfig.Model = "provider/text-pdf-model"
	d.codeAgentConfig.InputModalities = []string{"text", "file", "video"}
	d.codeAgentConfig.OutputModalities = []string{"text"}

	decoded := decodeOpenCodeConfig(t, d.generateAgentServerConfig())
	providers := decoded["provider"].(map[string]interface{})
	models := providers["helix"].(map[string]interface{})["models"].(map[string]interface{})
	model := models["provider/text-pdf-model"].(map[string]interface{})
	assert.NotContains(t, model, "attachment")
	assert.Equal(t, map[string]interface{}{
		"input":  []interface{}{"text"},
		"output": []interface{}{"text"},
	}, model["modalities"])
}

func TestOpenCodeConfigDoesNotGuessAttachmentSupport(t *testing.T) {
	d := openCodeDaemon()
	d.codeAgentConfig.InputModalities = nil
	d.codeAgentConfig.OutputModalities = nil

	decoded := decodeOpenCodeConfig(t, d.generateAgentServerConfig())
	providers := decoded["provider"].(map[string]interface{})
	models := providers["helix"].(map[string]interface{})["models"].(map[string]interface{})
	model := models["anthropic/claude-opus-4-8"].(map[string]interface{})
	assert.NotContains(t, model, "attachment")
	assert.NotContains(t, model, "modalities")
}

// buildOpenCodeArchive builds a tar.gz containing a single "opencode" file,
// matching the layout of an upstream release, and returns it with its digest.
func buildOpenCodeArchive(t *testing.T, contents string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     "opencode",
		Mode:     0755,
		Size:     int64(len(contents)),
		Typeflag: tar.TypeReg,
	}))
	_, err := tw.Write([]byte(contents))
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestExtractOpenCodeBinaryRejectsUnexpectedRegularFile(t *testing.T) {
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	contents := []byte("release notes")
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     "README.md",
		Mode:     0644,
		Size:     int64(len(contents)),
		Typeflag: tar.TypeReg,
	}))
	_, err := tw.Write(contents)
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())

	var dest bytes.Buffer
	err = extractOpenCodeBinary(bytes.NewReader(archive.Bytes()), &dest)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unexpected regular file")
}

func TestOpenCodeInstallsPinnedVersion(t *testing.T) {
	archive, digest := buildOpenCodeArchive(t, "#!/bin/sh\necho pinned\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive)
	}))
	defer server.Close()

	cacheDir := t.TempDir()
	originalCache, originalVersionFile := OpenCodeCacheDir, OpenCodeBakedVersionFile
	OpenCodeCacheDir = cacheDir
	OpenCodeBakedVersionFile = filepath.Join(t.TempDir(), "opencode.version")
	require.NoError(t, os.WriteFile(OpenCodeBakedVersionFile, []byte("1.18.18\n"), 0644))
	defer func() {
		OpenCodeCacheDir, OpenCodeBakedVersionFile = originalCache, originalVersionFile
	}()

	d := openCodeDaemon()
	d.codeAgentConfig.OpenCodeBinary = &CodeAgentBinary{
		Version: "1.19.0",
		Artifacts: map[string]CodeAgentBinaryArtifact{
			runtime.GOARCH: {URL: server.URL, SHA256: digest},
		},
	}

	resolved, err := d.resolveOpenCodeRuntime()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(cacheDir, "1.19.0", "opencode"), resolved.command)

	info, err := os.Stat(resolved.command)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&0111, "installed binary must be executable")
	body, err := os.ReadFile(resolved.command)
	require.NoError(t, err)
	assert.Equal(t, "#!/bin/sh\necho pinned\n", string(body))
}

// A tampered or truncated download must never be executed, and must not leave
// a partial file behind for the next session to pick up.
func TestOpenCodeRejectsDigestMismatch(t *testing.T) {
	archive, _ := buildOpenCodeArchive(t, "malicious")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(archive)
	}))
	defer server.Close()

	cacheDir := t.TempDir()
	originalCache, originalVersionFile := OpenCodeCacheDir, OpenCodeBakedVersionFile
	OpenCodeCacheDir = cacheDir
	OpenCodeBakedVersionFile = filepath.Join(t.TempDir(), "opencode.version")
	require.NoError(t, os.WriteFile(OpenCodeBakedVersionFile, []byte("1.18.18"), 0644))
	defer func() {
		OpenCodeCacheDir, OpenCodeBakedVersionFile = originalCache, originalVersionFile
	}()

	d := openCodeDaemon()
	d.codeAgentConfig.OpenCodeBinary = &CodeAgentBinary{
		Version: "1.19.0",
		Artifacts: map[string]CodeAgentBinaryArtifact{
			runtime.GOARCH: {URL: server.URL, SHA256: "00000000000000000000000000000000000000000000000000000000deadbeef"},
		},
	}

	_, err := d.resolveOpenCodeRuntime()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "digest mismatch")

	_, statErr := os.Stat(filepath.Join(cacheDir, "1.19.0", "opencode"))
	assert.True(t, os.IsNotExist(statErr), "a failed install must not leave a binary behind")
}

// The critical safety property: when a pinned release cannot be installed the
// daemon emits no agent_servers entry at all. Falling back to the bundled
// binary would leave an admin believing their rollout had landed.
func TestOpenCodeFailedInstallEmitsNoAgentServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	originalCache, originalVersionFile := OpenCodeCacheDir, OpenCodeBakedVersionFile
	OpenCodeCacheDir = t.TempDir()
	OpenCodeBakedVersionFile = filepath.Join(t.TempDir(), "opencode.version")
	require.NoError(t, os.WriteFile(OpenCodeBakedVersionFile, []byte("1.18.18"), 0644))
	defer func() {
		OpenCodeCacheDir, OpenCodeBakedVersionFile = originalCache, originalVersionFile
	}()

	d := openCodeDaemon()
	d.codeAgentConfig.OpenCodeBinary = &CodeAgentBinary{
		Version: "1.19.0",
		Artifacts: map[string]CodeAgentBinaryArtifact{
			runtime.GOARCH: {URL: server.URL, SHA256: "abc"},
		},
	}

	assert.Nil(t, d.generateAgentServerConfig(),
		"a failed install must block the agent rather than silently downgrade to the bundled build")
}

// generateAgentServerConfig runs on every settings merge, including ones a
// file-watcher event triggers. A broken pin must not turn each of those into
// another download attempt.
func TestOpenCodeThrottlesRetriesAfterFailure(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	originalCache, originalVersionFile := OpenCodeCacheDir, OpenCodeBakedVersionFile
	OpenCodeCacheDir = t.TempDir()
	OpenCodeBakedVersionFile = filepath.Join(t.TempDir(), "opencode.version")
	require.NoError(t, os.WriteFile(OpenCodeBakedVersionFile, []byte("1.18.18"), 0644))
	defer func() {
		OpenCodeCacheDir, OpenCodeBakedVersionFile = originalCache, originalVersionFile
	}()

	d := openCodeDaemon()
	d.codeAgentConfig.OpenCodeBinary = &CodeAgentBinary{
		Version: "1.19.0",
		Artifacts: map[string]CodeAgentBinaryArtifact{
			runtime.GOARCH: {URL: server.URL, SHA256: "abc"},
		},
	}

	for i := 0; i < 5; i++ {
		assert.Nil(t, d.generateAgentServerConfig())
	}
	assert.Equal(t, int32(1), attempts.Load(),
		"repeated merges within the retry interval must not re-download")

	// Once the interval lapses the daemon tries again, so a transient outage
	// still self-heals without an operator restarting anything.
	d.openCodeLastAttempt = time.Now().Add(-2 * openCodeRetryInterval)
	assert.Nil(t, d.generateAgentServerConfig())
	assert.Equal(t, int32(2), attempts.Load())
}

// A pin equal to what the image already ships must not trigger a download.
func TestOpenCodePinMatchingBakedVersionSkipsDownload(t *testing.T) {
	originalCache, originalVersionFile := OpenCodeCacheDir, OpenCodeBakedVersionFile
	OpenCodeCacheDir = t.TempDir()
	OpenCodeBakedVersionFile = filepath.Join(t.TempDir(), "opencode.version")
	require.NoError(t, os.WriteFile(OpenCodeBakedVersionFile, []byte("1.19.0\n"), 0644))
	defer func() {
		OpenCodeCacheDir, OpenCodeBakedVersionFile = originalCache, originalVersionFile
	}()

	d := openCodeDaemon()
	d.codeAgentConfig.OpenCodeBinary = &CodeAgentBinary{
		Version: "1.19.0",
		Artifacts: map[string]CodeAgentBinaryArtifact{
			runtime.GOARCH: {URL: "http://127.0.0.1:1/unreachable", SHA256: "abc"},
		},
	}

	resolved, err := d.resolveOpenCodeRuntime()
	require.NoError(t, err)
	assert.Equal(t, OpenCodeBakedBinary, resolved.command)
}

// A cached copy from an earlier session (or another container sharing the host
// mount) must be reused rather than re-downloaded.
func TestOpenCodeReusesCachedBinary(t *testing.T) {
	cacheDir := t.TempDir()
	originalCache, originalVersionFile := OpenCodeCacheDir, OpenCodeBakedVersionFile
	OpenCodeCacheDir = cacheDir
	OpenCodeBakedVersionFile = filepath.Join(t.TempDir(), "opencode.version")
	require.NoError(t, os.WriteFile(OpenCodeBakedVersionFile, []byte("1.18.18"), 0644))
	defer func() {
		OpenCodeCacheDir, OpenCodeBakedVersionFile = originalCache, originalVersionFile
	}()

	cached := filepath.Join(cacheDir, "1.19.0", "opencode")
	require.NoError(t, os.MkdirAll(filepath.Dir(cached), 0755))
	require.NoError(t, os.WriteFile(cached, []byte("cached"), 0755))

	d := openCodeDaemon()
	d.codeAgentConfig.OpenCodeBinary = &CodeAgentBinary{
		Version: "1.19.0",
		Artifacts: map[string]CodeAgentBinaryArtifact{
			// Unreachable: reaching for it at all would fail the test.
			runtime.GOARCH: {URL: "http://127.0.0.1:1/unreachable", SHA256: "abc"},
		},
	}

	resolved, err := d.resolveOpenCodeRuntime()
	require.NoError(t, err)
	assert.Equal(t, cached, resolved.command)
}

func openCodeDataHome(t *testing.T, cfg map[string]interface{}) string {
	t.Helper()
	entry, ok := cfg["opencode"].(map[string]interface{})
	require.True(t, ok)
	env, ok := entry["env"].(map[string]interface{})
	require.True(t, ok)
	dataHome, ok := env["XDG_DATA_HOME"].(string)
	require.True(t, ok)
	return dataHome
}

// opencode migrates its SQLite schema in place; a database touched by one
// release made another exit with "no such column". Each release must get its
// own state directory.
func TestOpenCodeStateIsKeyedByVersion(t *testing.T) {
	cacheDir := t.TempDir()
	originalCache := OpenCodeCacheDir
	OpenCodeCacheDir = cacheDir
	defer func() { OpenCodeCacheDir = originalCache }()

	cached := filepath.Join(cacheDir, "1.19.0", "opencode")
	require.NoError(t, os.MkdirAll(filepath.Dir(cached), 0755))
	require.NoError(t, os.WriteFile(cached, []byte("cached"), 0755))

	bundled := openCodeDaemon()
	assert.Equal(t, filepath.Join(OpenCodeStateRoot, "1.18.18"), openCodeDataHome(t, bundled.generateAgentServerConfig()))

	pinned := openCodeDaemon()
	pinned.codeAgentConfig.OpenCodeBinary = &CodeAgentBinary{
		Version: "1.19.0",
		Artifacts: map[string]CodeAgentBinaryArtifact{
			runtime.GOARCH: {URL: "http://127.0.0.1:1/unreachable", SHA256: "abc"},
		},
	}
	assert.Equal(t, filepath.Join(OpenCodeStateRoot, "1.19.0"), openCodeDataHome(t, pinned.generateAgentServerConfig()))
}

func TestOpenCodeMissingVersionMarkerEmitsNoAgentServer(t *testing.T) {
	originalVersionFile := OpenCodeBakedVersionFile
	OpenCodeBakedVersionFile = filepath.Join(t.TempDir(), "missing")
	defer func() { OpenCodeBakedVersionFile = originalVersionFile }()

	_, err := openCodeDaemon().resolveOpenCodeRuntime()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read bundled opencode version")
}

// A pin that cannot be installed must fail the session's waiting turn with the
// reason, once per install attempt, rather than leave it hanging on an agent
// that will never register.
func TestOpenCodeFailedInstallIsReportedToSession(t *testing.T) {
	download := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer download.Close()

	var reports []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/sessions/ses_test/agent-startup-error", r.URL.Path)
		var body struct {
			Error string `json:"error"`
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		reports = append(reports, body.Error)
		w.WriteHeader(http.StatusOK)
	}))
	defer api.Close()

	originalCache := OpenCodeCacheDir
	OpenCodeCacheDir = t.TempDir()
	defer func() { OpenCodeCacheDir = originalCache }()

	d := openCodeDaemon()
	d.apiURL = api.URL
	d.sessionID = "ses_test"
	d.codeAgentConfig.OpenCodeBinary = &CodeAgentBinary{
		Version: "1.19.0",
		Artifacts: map[string]CodeAgentBinaryArtifact{
			runtime.GOARCH: {URL: download.URL, SHA256: "abc"},
		},
	}

	assert.Nil(t, d.generateAgentServerConfig())
	assert.Nil(t, d.generateAgentServerConfig())
	require.Len(t, reports, 1, "a backed-off retry must not report the same failure again")
	assert.Contains(t, reports[0], "opencode agent unavailable: install opencode 1.19.0")
}

func withOpenCodeStateRoot(t *testing.T) string {
	t.Helper()
	original := OpenCodeStateRoot
	OpenCodeStateRoot = t.TempDir()
	t.Cleanup(func() { OpenCodeStateRoot = original })
	return OpenCodeStateRoot
}

// A desktop image rollout during a long opencode thread must not orphan it:
// state from before version keying moves under the running version.
func TestOpenCodeMigratesLegacyStateToRunningVersion(t *testing.T) {
	root := withOpenCodeStateRoot(t)
	legacyDB := filepath.Join(root, "opencode", "opencode.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(legacyDB), 0o755))
	require.NoError(t, os.WriteFile(legacyDB, []byte("legacy"), 0o644))

	cfg := openCodeDaemon().generateAgentServerConfig()

	dataHome := openCodeDataHome(t, cfg)
	assert.Equal(t, filepath.Join(root, "1.18.18"), dataHome)
	body, err := os.ReadFile(filepath.Join(dataHome, "opencode", "opencode.db"))
	require.NoError(t, err)
	assert.Equal(t, "legacy", string(body))
	_, err = os.Stat(filepath.Join(root, "opencode"))
	assert.True(t, os.IsNotExist(err))
}

func TestOpenCodeLeavesLegacyStateWhenVersionedStateExists(t *testing.T) {
	root := withOpenCodeStateRoot(t)
	legacyDB := filepath.Join(root, "opencode", "opencode.db")
	currentDB := filepath.Join(root, "1.18.18", "opencode", "opencode.db")
	for path, body := range map[string]string{legacyDB: "legacy", currentDB: "current"} {
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
	}

	require.NotNil(t, openCodeDaemon().generateAgentServerConfig())

	for path, want := range map[string]string{legacyDB: "legacy", currentDB: "current"} {
		body, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, want, string(body))
	}
}

func TestOpenCodeMigrationWithoutLegacyStateDoesNothing(t *testing.T) {
	root := withOpenCodeStateRoot(t)

	require.NotNil(t, openCodeDaemon().generateAgentServerConfig())

	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	assert.Empty(t, entries)
}
