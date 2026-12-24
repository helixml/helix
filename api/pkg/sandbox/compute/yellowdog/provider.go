// Package yellowdog implements compute.Provider against the YellowDog
// REST API.
//
// The package surface is deliberately tiny: only the Provider type and
// its Config are exported. YellowDog's domain vocabulary (work
// requirements, task groups, worker pools) does not leak out of this
// package - callers interact via the compute.Provider abstraction
// (Provision / Deprovision / List / HealthCheck) and never see a YD
// primitive directly.
//
// Authentication uses the YD API key pair (header format
// "Authorization: yd-key <id>:<secret>"). Credentials are loaded
// operator-side via Config and never logged.
//
// Wire format details are in http.go; the domain logic for how a
// Helix sandbox host maps to a YD work requirement is in provider.go.
package yellowdog

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/helixml/helix/api/pkg/sandbox/compute"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

// providerKind is the prefix of the value returned by Provider.Name().
// Combined with the DeploymentTag at construction time to form the
// full per-deployment provider name (e.g. "yellowdog-prod-eu-west-2").
//
// The per-deployment suffix distinguishes work requirements created
// by this Helix install from WRs created by other Helix installs or
// other tooling sharing the same YD account. Without it, two Helix
// installs sharing a YD namespace would also see each other's
// SandboxInstance rows as owned.
//
// Stable across releases - SandboxInstance rows persist the full
// composite string in their Provider column, so renaming it is a data
// migration.
const providerKind = "yellowdog"

// Config carries operator-supplied configuration for the YellowDog
// provider. Loaded from env/secret-store at Helix startup; not loaded
// from any user request.
type Config struct {
	// APIKeyID and APISecret are the YD account credentials. Both
	// required; NewProvider rejects empty values.
	APIKeyID  string
	APISecret string

	// BaseURL overrides the production API endpoint. Empty falls back
	// to https://portal.yellowdog.co/api. Tests inject an httptest URL.
	BaseURL string

	// Namespace is the YD namespace all our work requirements live in.
	// Required. Matches the Helix deployment's allocated namespace
	// (e.g. "helix-prod", "helix-staging").
	Namespace string

	// DeploymentTag identifies WRs originated by this Helix install,
	// used by List to filter out unrelated WRs in the same namespace.
	// Required. Pick something stable per deployment (e.g. the Helix
	// install ID).
	DeploymentTag string

	// WorkerTag is the tag the operator's worker pool advertises.
	// Tasks include this in their RunSpecification so the scheduler
	// only assigns them to workers from the matching pool. Required.
	WorkerTag string

	// TaskTimeout bounds individual task runtime. The platform aborts
	// the task and records TaskError type=TIMED_OUT when exceeded.
	// Zero means "use platform default". The YD API expresses this
	// as ISO 8601 minutes - we translate from time.Duration here.
	TaskTimeout time.Duration

	// TaskType is the worker task-type handler name (registered on
	// each worker via the operator's userdata scripts). Defaults to
	// "docker" if empty - YD's docker task type handler
	// (add-docker-run-script.sh) reads the task's Arguments as
	// docker run flags and invokes the container directly. The
	// older "bash" path is still supported for backwards compat
	// but is being phased out (no need to ship + maintain a
	// separate bash script).
	TaskType string

	// TaskArguments overrides the positional argument vector passed
	// to each task. Empty (the default) uses the auto-built bash
	// launcher argument vector constructed from HelixURL + a freshly
	// minted per-runner token + HelixImage. Tests inject a custom
	// vector to keep assertion shape simple.
	TaskArguments []string

	// HelixURL is the Helix control-plane URL the helix-sandbox
	// container connects back to. Auto-built launcher args pass it
	// as $1 -> "-e HELIX_API_URL=<HelixURL>".
	HelixURL string

	// MintRunnerToken mints a fresh per-host per-runner token bound to
	// runnerID (spec.Labels["helix.sandbox_id"]), storing only its hash
	// in Helix's store and returning the token's non-secret ID and raw
	// secret for one-time injection into the launched host. Required
	// whenever TaskArguments is empty and HelixURL/HelixImage are set:
	// managed hosts must never be launched with the shared RUNNER_TOKEN.
	MintRunnerToken func(ctx context.Context, runnerID string) (tokenID, secret string, err error)

	// RevokeRunnerToken revokes a specific per-runner token by id.
	// Called on Provision rollback if a token was minted before
	// submitting the work requirement or task failed, and as a fallback
	// during Deprovision when RevokeRunnerTokens is unset.
	RevokeRunnerToken func(ctx context.Context, tokenID string) error

	// RevokeRunnerTokens revokes all active per-runner tokens bound to
	// runnerID. Called when a provisioned host is deprovisioned so a
	// torn-down host can no longer authenticate or hold live tunnels.
	RevokeRunnerTokens func(ctx context.Context, runnerID string) error

	// HelixImage is the helix-sandbox container image the YD worker
	// will docker-run. Passed as $3 to the embedded launcher script.
	HelixImage string

	// NeuronCompileCacheURL, RunnerReadinessTimeout, and
	// SandboxEgressAllowCIDRs are operator
	// config forwarded into the sandbox container. They have to be forwarded
	// explicitly: a YD runner receives only what bash_script's `docker run -e`
	// list injects. taskEnvironment puts them in the task env and bash_script
	// forwards them with `-e`. Empty = not forwarded.
	NeuronCompileCacheURL   string
	RunnerReadinessTimeout  string
	SandboxEgressAllowCIDRs string

	// HTTPClient overrides the default *http.Client. Tests inject
	// an httptest-backed client. Nil falls back to http.DefaultClient.
	HTTPClient *http.Client

	// MaxRetries caps retry attempts for idempotent requests (GET,
	// PUT, DELETE). POST is never retried. Zero or one disables retry.
	MaxRetries int

	// InitialBackoff is the first sleep before retry. Subsequent
	// sleeps double up to a 10s ceiling, with ±25% jitter.
	InitialBackoff time.Duration

	// AllowInsecureBaseURL permits BaseURL with an http:// scheme.
	// Off by default - sending a yd-key auth header over cleartext
	// is a credential leak. Set true only for an httptest server in
	// unit tests.
	AllowInsecureBaseURL bool
}

// Provider implements compute.Provider against the YellowDog REST API.
// One Provider instance is created per Helix deployment and shared
// across goroutines (all methods are safe for concurrent use - all
// fields are set at NewProvider time and never mutated).
type Provider struct {
	cfg     Config
	creds   credentials
	httpc   *http.Client
	baseURL string
	retry   retryConfig
	name    string // composite: providerKind + "-" + cfg.DeploymentTag
}

// Compile-time conformance check. If compute.Provider drifts and
// Provider stops satisfying it, the build fails here rather than at
// the call site.
var _ compute.Provider = (*Provider)(nil)

// NewProvider validates cfg and returns a ready Provider.
func NewProvider(cfg Config) (*Provider, error) {
	creds := credentials{keyID: cfg.APIKeyID, secret: cfg.APISecret}
	if !creds.valid() {
		return nil, errors.New("yellowdog: APIKeyID and APISecret are required")
	}
	// Reject CR/LF in credentials to foreclose header-injection. Risk
	// is theoretical (creds are operator-supplied, not user input) but
	// the check is trivial and prevents a class of mistakes if creds
	// ever start flowing through less-trusted paths.
	if strings.ContainsAny(cfg.APIKeyID, "\r\n") || strings.ContainsAny(cfg.APISecret, "\r\n") {
		return nil, errors.New("yellowdog: APIKeyID and APISecret must not contain CR or LF")
	}
	if cfg.Namespace == "" {
		return nil, errors.New("yellowdog: Namespace is required")
	}
	if cfg.DeploymentTag == "" {
		return nil, errors.New("yellowdog: DeploymentTag is required")
	}
	if cfg.WorkerTag == "" {
		return nil, errors.New("yellowdog: WorkerTag is required")
	}
	if len(cfg.TaskArguments) == 0 && (cfg.HelixURL != "" || cfg.HelixImage != "") && cfg.MintRunnerToken == nil {
		return nil, errors.New("yellowdog: MintRunnerToken is required to launch sandbox hosts with per-runner tokens")
	}
	if cfg.TaskType == "" {
		cfg.TaskType = "bash"
	}
	base := cfg.BaseURL
	if base == "" {
		base = defaultBaseURL
	}
	// HTTPS is mandatory: the yd-key auth header is sent on every
	// request. Operators who genuinely need http:// (httptest in unit
	// tests, or a local mock during dev) must opt in explicitly via
	// AllowInsecureBaseURL.
	if !cfg.AllowInsecureBaseURL && !strings.HasPrefix(base, "https://") {
		return nil, fmt.Errorf("yellowdog: BaseURL must use https:// (got %q); set AllowInsecureBaseURL=true to override (tests only)", base)
	}
	httpc := cfg.HTTPClient
	if httpc == nil {
		// Build a private client that (a) bounds total request time
		// so a hung TCP connection from a broken upstream can't pin
		// a goroutine forever, and (b) refuses to follow redirects
		// so an upstream 302 cannot replay the yd-key Authorization
		// header against an attacker-influenced host.
		httpc = &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &Provider{
		cfg:     cfg,
		creds:   creds,
		httpc:   httpc,
		baseURL: base,
		retry: retryConfig{
			maxAttempts:    cfg.MaxRetries,
			initialBackoff: cfg.InitialBackoff,
		},
		name: providerKind + "-" + cfg.DeploymentTag,
	}, nil
}

// Name returns the composite identifier "yellowdog-<deploymentTag>".
// Persisted on every SandboxInstance row this Provider creates, so two
// Helix installations sharing a Postgres but using different deployment
// tags do not see each other's rows as owned.
func (p *Provider) Name() string { return p.name }

// Provision submits a YD work requirement that runs the configured
// bash script on a worker matching cfg.WorkerTag, then returns a
// Handle in StateProvisioning. The script is responsible for bringing
// up the helix-sandbox container, which later registers back to the
// Helix control plane via WebSocket.
//
// Per the compute.Provider contract this is fire-and-forget with
// respect to *boot*: the WR status will be RUNNING long before the
// helix-sandbox process inside it has finished booting and
// registering. It is NOT fire-and-forget with respect to *submission*
// - we make two synchronous calls (POST WR, POST task) and one
// synchronous rollback (PUT cancel) on the second's failure. These
// are short JSON requests to the YD control plane (~hundreds of ms);
// the latency is bounded and caller error reporting is informative.
// If the upstream is slow this can block the caller for a few
// seconds, so HTTP handlers should run Provision behind a queue or
// in a request-scoped goroutine, not inline on the response path.
func (p *Provider) Provision(ctx context.Context, spec compute.Spec) (*compute.Handle, error) {
	sandboxID := strings.TrimSpace(spec.Labels["helix.sandbox_id"])

	var runnerTokenID, runnerTokenSecret string
	if len(p.cfg.TaskArguments) == 0 && p.cfg.MintRunnerToken != nil {
		if sandboxID == "" {
			return nil, errors.New("yellowdog: Provision: helix.sandbox_id label is required to mint a per-runner token")
		}
		var err error
		runnerTokenID, runnerTokenSecret, err = p.cfg.MintRunnerToken(ctx, sandboxID)
		if err != nil {
			return nil, fmt.Errorf("yellowdog: Provision: mint per-runner token for %s: %w", sandboxID, err)
		}
		if !strings.HasPrefix(runnerTokenSecret, types.RunnerTokenPrefix) {
			p.revokeMintedToken(ctx, runnerTokenID)
			return nil, errors.New("yellowdog: Provision: minted token must be a per-runner token")
		}
	}

	// One TG with one task: the simplest mapping of "one Provision call
	// = one new sandbox host". Multi-task batches are out of scope.
	tgName := fmt.Sprintf("tg-%d", time.Now().UnixNano())
	wrName := fmt.Sprintf("helix-%d", time.Now().UnixNano())

	wr := workRequirement{
		Namespace: p.cfg.Namespace,
		Name:      wrName,
		Tag:       p.cfg.DeploymentTag,
		TaskGroups: []taskGroup{{
			Name: tgName,
			RunSpecification: map[string]any{
				"workerTags": []string{p.cfg.WorkerTag},
				"taskTypes":  []string{p.cfg.TaskType},
			},
		}},
	}
	created, err := p.submitWorkRequirement(ctx, &wr)
	if err != nil {
		p.revokeMintedToken(ctx, runnerTokenID)
		return nil, fmt.Errorf("yellowdog: Provision: submit WR: %w", err)
	}
	if len(created.TaskGroups) == 0 || created.TaskGroups[0].ID == "" {
		p.revokeMintedToken(ctx, runnerTokenID)
		return nil, fmt.Errorf("yellowdog: Provision: WR %s returned with no task groups", created.ID)
	}

	tg := created.TaskGroups[0]
	task := taskPayload{
		Name:        fmt.Sprintf("task-%d", time.Now().UnixNano()),
		TaskType:    p.cfg.TaskType,
		Arguments:   p.taskArguments(runnerTokenSecret),
		Environment: p.taskEnvironment(spec),
		Timeout:     isoMinutes(p.cfg.TaskTimeout),
	}
	if err := p.addTask(ctx, tg.ID, &task); err != nil {
		// Roll back the WR and minted token so we don't leak a stuck empty
		// task group or an unused active runner token. Best effort - if
		// cancel fails, the reaper will see an orphan WR later.
		_ = p.cancelWorkRequirement(ctx, created.ID, true)
		p.revokeMintedToken(ctx, runnerTokenID)
		return nil, fmt.Errorf("yellowdog: Provision: add task to TG %s: %w", tg.ID, err)
	}

	meta := map[string]string{
		"yd.namespace":     p.cfg.Namespace,
		"yd.work_req_name": created.Name,
		"yd.task_group_id": tg.ID,
	}
	if runnerTokenID != "" {
		meta["helix.runner_token_id"] = runnerTokenID
	}

	h := &compute.Handle{
		ProviderName: p.name,
		ProviderID:   created.ID,
		SandboxID:    sandboxID,
		State:        compute.StateProvisioning,
		CreatedAt:    time.Now(),
		Metadata:     meta,
	}
	return h, nil
}

func (p *Provider) revokeMintedToken(ctx context.Context, tokenID string) {
	if p.cfg.RevokeRunnerToken == nil || tokenID == "" {
		return
	}
	if err := p.cfg.RevokeRunnerToken(ctx, tokenID); err != nil {
		log.Warn().Err(err).Str("runner_token_id", tokenID).Msg("yellowdog: failed to revoke per-runner token during rollback")
	}
}

func (p *Provider) revokeHostTokens(ctx context.Context, h *compute.Handle) {
	if h == nil {
		return
	}
	if p.cfg.RevokeRunnerTokens != nil && h.SandboxID != "" {
		if err := p.cfg.RevokeRunnerTokens(ctx, h.SandboxID); err != nil {
			log.Warn().Err(err).Str("sandbox_id", h.SandboxID).Msg("yellowdog: failed to revoke per-runner tokens on deprovision")
		}
		return
	}
	if h.Metadata != nil {
		p.revokeMintedToken(ctx, h.Metadata["helix.runner_token_id"])
	}
}

// Deprovision cancels the WR identified by handle. Force=true asks the
// platform to abort in-flight tasks rather than draining them.
// Idempotent: returns nil if the WR is already in a terminal state or
// doesn't exist (per the compute.Provider contract).
func (p *Provider) Deprovision(ctx context.Context, h *compute.Handle, opts compute.DeprovisionOpts) error {
	if h == nil || h.ProviderID == "" {
		return errors.New("yellowdog: Deprovision: handle.ProviderID required")
	}
	err := p.cancelWorkRequirement(ctx, h.ProviderID, opts.Force)
	if err == nil {
		h.State = compute.StateTerminating
		p.revokeHostTokens(ctx, h)
		return nil
	}
	if isNotFound(err) {
		// Already gone - idempotent success.
		h.State = compute.StateTerminated
		p.revokeHostTokens(ctx, h)
		return nil
	}
	return fmt.Errorf("yellowdog: Deprovision: %w", err)
}

// List returns Handles for every WR this provider owns - i.e. WRs in
// the configured namespace tagged with the deployment tag. Used by the
// reconciler to detect drift between Helix's view and YD's view.
func (p *Provider) List(ctx context.Context) ([]*compute.Handle, error) {
	wrs, err := p.searchWorkRequirements(ctx, p.cfg.Namespace, p.cfg.DeploymentTag)
	if err != nil {
		return nil, fmt.Errorf("yellowdog: List: %w", err)
	}
	out := make([]*compute.Handle, 0, len(wrs))
	for _, wr := range wrs {
		state, _ := wrStatusToState(wr.Status)
		if state == "" {
			// Unknown YD status. Surface as Failed so the reconciler
			// notices the drift rather than silently treating it as
			// "still provisioning".
			state = compute.StateFailed
		}
		out = append(out, &compute.Handle{
			ProviderName: p.name,
			ProviderID:   wr.ID,
			State:        state,
			CreatedAt:    derefTime(wr.CreatedTime),
			Metadata: map[string]string{
				"yd.namespace":     wr.Namespace,
				"yd.work_req_name": wr.Name,
				"yd.status":        wr.Status,
			},
		})
	}
	return out, nil
}

// HealthCheck fetches the WR's current status, updates handle.State, and
// returns a non-nil error if the WR is in a failure/terminal state.
func (p *Provider) HealthCheck(ctx context.Context, h *compute.Handle) error {
	if h == nil || h.ProviderID == "" {
		return errors.New("yellowdog: HealthCheck: handle.ProviderID required")
	}
	wr, err := p.getWorkRequirement(ctx, h.ProviderID)
	if err != nil {
		if isNotFound(err) {
			h.State = compute.StateTerminated
			return fmt.Errorf("yellowdog: HealthCheck: WR %s not found", h.ProviderID)
		}
		return fmt.Errorf("yellowdog: HealthCheck: %w", err)
	}
	state, known := wrStatusToState(wr.Status)
	if !known {
		// Unknown YD status. Don't claim a State (leave it as-is from
		// the caller) and surface the drift loudly so we notice when
		// YD adds a new enum value we haven't taught the mapper.
		return fmt.Errorf("yellowdog: HealthCheck: WR %s in unknown YD status %q", h.ProviderID, wr.Status)
	}
	h.State = state
	switch h.State {
	case compute.StateFailed:
		return fmt.Errorf("yellowdog: HealthCheck: WR %s in FAILED state", h.ProviderID)
	case compute.StateTerminated:
		return fmt.Errorf("yellowdog: HealthCheck: WR %s terminated", h.ProviderID)
	}
	return nil
}

// --- Internal types -----------------------------------------------------
//
// These mirror just the YD JSON fields this package needs. They are
// unexported on purpose: YD's vocabulary stays inside this package.

type workRequirement struct {
	ID                string      `json:"id,omitempty"`
	Namespace         string      `json:"namespace"`
	Name              string      `json:"name"`
	Tag               string      `json:"tag,omitempty"`
	TaskGroups        []taskGroup `json:"taskGroups,omitempty"`
	Status            string      `json:"status,omitempty"`
	CreatedTime       *time.Time  `json:"createdTime,omitempty"`
	StatusChangedTime *time.Time  `json:"statusChangedTime,omitempty"`
}

type taskGroup struct {
	ID               string         `json:"id,omitempty"`
	Name             string         `json:"name"`
	RunSpecification map[string]any `json:"runSpecification,omitempty"`
	Status           string         `json:"status,omitempty"`
}

type taskPayload struct {
	Name        string            `json:"name"`
	TaskType    string            `json:"taskType"`
	Arguments   []string          `json:"arguments,omitempty"`
	Environment map[string]string `json:"environment,omitempty"`
	Timeout     string            `json:"timeout,omitempty"`
}

// embeddedBashScript is the helix-sandbox launcher we ship inline to
// every YD task. The YD 'bash' task type handler is `/bin/bash` plus
// task arguments, so by sending ["-c", <body>, "yd-inline", url, token,
// image] we get the body executed with $0=yd-inline, $1=url, $2=token,
// $3=image - matching the existing yellowdog-poc bash-script.sh
// convention.
//
//go:embed bash_script.sh
var embeddedBashScript string

// taskArguments builds the positional argument vector for the YD
// task. YD's bash task type handler is /bin/bash, so YD invokes:
//
//	/bin/bash <task.Arguments...>
//
// We use the "bash -c <body> <argv>" form: arguments[0]="-c",
// arguments[1]=<embedded script body>, and arguments[2..] become $0,
// $1, $2... inside the body. The embedded script reads $1, $2, $3
// for helix_url, runner_token, helix_image (matching the original
// yellowdog-poc bash-script.sh).
//
// Tests can inject cfg.TaskArguments to skip the auto-build.
func (p *Provider) taskArguments(runnerToken string) []string {
	if len(p.cfg.TaskArguments) > 0 {
		return p.cfg.TaskArguments
	}
	if p.cfg.HelixURL == "" || runnerToken == "" || p.cfg.HelixImage == "" {
		// Returning empty produces a task that fails immediately on
		// the worker - operator sees the failure in YD logs and
		// notices the missing config. Better than silently
		// submitting a task that "almost works."
		return nil
	}
	return []string{
		"-c",
		embeddedBashScript,
		// $0 (conventionally the "script name" under bash -c)
		"yd-inline",
		// $1, $2, $3 — consumed by the embedded script
		p.cfg.HelixURL,
		runnerToken,
		p.cfg.HelixImage,
	}
}

// taskEnvironment builds the env var map attached to the YD task.
// The YD bash task type's handler is `/bin/bash` - whatever we set
// here lands in the bash process's environment, visible to the
// embedded script as $VAR.
//
// One load-bearing entry: SANDBOX_INSTANCE_ID. The embedded
// bash_script.sh reads it (matching the existing yellowdog-poc
// convention) and propagates it to helix-sandbox via docker -e.
// That's the cross-package bridge between compute.Manager (which
// generated the sandbox id) and the helix-sandbox container
// (which will register with that id so the auto-register bridge
// can promote the existing row).
//
// Any other spec.Labels are passed through verbatim - useful for
// operator-supplied YD-side tagging / debugging.
func (p *Provider) taskEnvironment(spec compute.Spec) map[string]string {
	env := make(map[string]string, len(spec.Labels)+2)
	for k, v := range spec.Labels {
		env[k] = v
	}
	if id := spec.Labels["helix.sandbox_id"]; id != "" {
		env["SANDBOX_INSTANCE_ID"] = id
	}
	if spec.MaxSandboxes == -1 || spec.MaxSandboxes > 0 {
		env["MAX_SANDBOXES"] = strconv.Itoa(spec.MaxSandboxes)
	}
	// GPU_VENDOR tells the embedded bash_script which docker device flags to
	// use when launching helix-sandbox. Without it the script defaults to
	// nvidia (--gpus all), which fails on a neuron/inf2 host. The device
	// flags themselves are derived host-side in bash_script (it globs
	// /dev/neuron*) because the control plane can't know the host's device
	// node count.
	if spec.GPUVendor != "" {
		env["GPU_VENDOR"] = spec.GPUVendor
	}
	// Forward operator knobs that compose-manager reads inside the sandbox.
	// Without this they never reach a YD runner (see Config fields). The
	// names are kept identical so compose-manager's existing env lookups
	// (HELIX_NEURON_COMPILE_CACHE_URL / HELIX_RUNNER_READINESS_TIMEOUT) work
	// unchanged; bash_script forwards them with `-e`.
	if p.cfg.NeuronCompileCacheURL != "" {
		env["HELIX_NEURON_COMPILE_CACHE_URL"] = p.cfg.NeuronCompileCacheURL
	}
	if p.cfg.RunnerReadinessTimeout != "" {
		env["HELIX_RUNNER_READINESS_TIMEOUT"] = p.cfg.RunnerReadinessTimeout
	}
	if p.cfg.SandboxEgressAllowCIDRs != "" {
		env["HELIX_SANDBOX_EGRESS_ALLOW_CIDRS"] = p.cfg.SandboxEgressAllowCIDRs
	}
	if len(env) == 0 {
		return nil
	}
	return env
}

// --- HTTP helper methods (one per YD call we make) ----------------------

func (p *Provider) submitWorkRequirement(ctx context.Context, wr *workRequirement) (*workRequirement, error) {
	var out workRequirement
	if err := doJSON(ctx, p.httpc, p.creds, p.baseURL, http.MethodPost, "/work/requirements", nil, wr, &out, p.retry); err != nil {
		return nil, err
	}
	return &out, nil
}

func (p *Provider) addTask(ctx context.Context, taskGroupID string, t *taskPayload) error {
	path := "/work/taskGroups/" + url.PathEscape(taskGroupID) + "/tasks"
	// The endpoint accepts an array of tasks; we only ever post one.
	body := []taskPayload{*t}
	return doJSON(ctx, p.httpc, p.creds, p.baseURL, http.MethodPost, path, nil, body, nil, p.retry)
}

func (p *Provider) getWorkRequirement(ctx context.Context, id string) (*workRequirement, error) {
	var out workRequirement
	path := "/work/requirements/" + url.PathEscape(id)
	if err := doJSON(ctx, p.httpc, p.creds, p.baseURL, http.MethodGet, path, nil, nil, &out, p.retry); err != nil {
		return nil, err
	}
	return &out, nil
}

func (p *Provider) searchWorkRequirements(ctx context.Context, namespace, tag string) ([]workRequirement, error) {
	// Three surprises confirmed live on 2026-06-05:
	//
	//   1. GET /work/requirements returns a flat JSON array, NOT the
	//      {items, nextSliceId} envelope the OpenAPI spec describes.
	//
	//   2. The `search` query parameter is silently ignored by the
	//      server - even garbage like `search=not-json` returns 200
	//      with the full unfiltered list. We still send it (in case
	//      it starts working someday) but cannot rely on it.
	//
	//   3. The API key's visibility scope is the only actual filter:
	//      we see WRs created by this key and no others. The result
	//      set is naturally small for a dedicated-key deployment.
	//
	// Because (2) is unsafe to assume, we re-filter client-side on
	// (namespace, tag) so a future YD account that contains WRs from
	// other tools using the same key won't be mistaken for ours.
	q := url.Values{}
	q.Set("search", fmt.Sprintf(`{"namespace":%q,"tag":%q}`, namespace, tag))
	var raw []workRequirement
	if err := doJSON(ctx, p.httpc, p.creds, p.baseURL, http.MethodGet, "/work/requirements", q, nil, &raw, p.retry); err != nil {
		return nil, err
	}
	out := raw[:0]
	for _, wr := range raw {
		if wr.Namespace == namespace && wr.Tag == tag {
			out = append(out, wr)
		}
	}
	return out, nil
}

func (p *Provider) cancelWorkRequirement(ctx context.Context, id string, force bool) error {
	// YD enforces a state machine: RUNNING/HELD -> CANCELLING ->
	// CANCELLED. We can only request the transition to CANCELLING;
	// the platform propagates to CANCELLED on its own once the
	// in-flight tasks drain (or are aborted, if abort=true).
	// Trying to PUT .../transition/CANCELLED directly returns
	// HTTP 403 InvalidWorkRequirementStatusException. Confirmed
	// live 2026-06-05.
	path := "/work/requirements/" + url.PathEscape(id) + "/transition/CANCELLING"
	var query url.Values
	if force {
		query = url.Values{"abort": []string{"true"}}
	}
	return doJSON(ctx, p.httpc, p.creds, p.baseURL, http.MethodPut, path, query, nil, nil, p.retry)
}

// --- Helpers ------------------------------------------------------------

// wrStatusToState maps the YD WorkRequirement.Status enum to the
// compute.State enum. The mapping is intentionally lossy: the YD enum
// has finer-grained distinctions than compute.State exposes, and we
// collapse the differences (e.g. CANCELLING and CANCELLED both
// become StateTerminating/StateTerminated).
//
// RUNNING maps to StateProvisioning, NOT StateReady. YD reports
// "RUNNING" the moment a WR is accepted by the scheduler - long
// before any worker picks the task up, and well before helix-sandbox
// has booted and phoned home. The only signal that the host is
// actually serving is its WebSocket registration. The auto-register
// bridge (server.ensureSandboxRegistered) is responsible for
// transitioning ComputeState from provisioning to ready when that
// happens. Surfaced live on 2026-06-09 when a row jumped to ready
// after 15s despite no helix-sandbox container existing.
//
// COMPLETED maps to StateTerminated because each WR runs exactly one
// task that brings up exactly one host: when YD reports COMPLETED,
// the task has finished and the host underneath it is gone.
//
// Returns ("", false) for unknown statuses so the caller can decide
// whether to treat that as failure or schema drift. Silently
// defaulting to StateProvisioning hides real bugs - e.g. YD adding
// a STARTING enum value would have HealthCheck cheerfully report
// "still booting" forever.
func wrStatusToState(s string) (compute.State, bool) {
	switch s {
	case "RUNNING":
		return compute.StateProvisioning, true
	case "HELD":
		return compute.StateProvisioning, true
	case "COMPLETED":
		return compute.StateTerminated, true
	case "FAILED":
		return compute.StateFailed, true
	case "CANCELLING":
		return compute.StateTerminating, true
	case "CANCELLED":
		return compute.StateTerminated, true
	default:
		return "", false
	}
}

func derefTime(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// isoMinutes formats a duration as a YD-compatible ISO 8601 minute
// expression. Empty string for zero (signals "use platform default").
// Rounds up to the next whole minute - sub-minute timeouts make no
// sense for compute provisioning.
func isoMinutes(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	mins := int(d / time.Minute)
	if d%time.Minute > 0 {
		mins++
	}
	return fmt.Sprintf("PT%dM", mins)
}
