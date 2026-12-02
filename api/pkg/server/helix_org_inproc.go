// Package server: helix_org_inproc.go provides the in-process adapter
// satisfying runtimehelix.ProjectService and runtimehelix.SpawnerClient
// for the embedded helix-org module.
//
// Both ports share one struct (`inProcHelixClient`) so a single
// instance can be wired into the WorkerProject.Service slot (project /
// git / app surface) and the Spawner.Client slot (chat session
// surface). The struct routes each call to the matching HelixAPIServer
// handler method by crafting an *http.Request, attaching the caller's
// *types.User to the context, and invoking the handler in-process —
// no HTTP loopback.
//
// Caller identity is resolved per request from runtimehelix's context
// stashes. Org-scoped background work uses the organization owner.
package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/gorilla/mux"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"

	external_agent "github.com/helixml/helix/api/pkg/external-agent"
	"github.com/helixml/helix/api/pkg/hydra"
	"github.com/helixml/helix/api/pkg/org/application/configregistry"
	"github.com/helixml/helix/api/pkg/org/application/lifecycle"
	orgactivation "github.com/helixml/helix/api/pkg/org/domain/activation"
	"github.com/helixml/helix/api/pkg/org/domain/orgchart"
	runtimehelix "github.com/helixml/helix/api/pkg/org/infrastructure/runtime/helix"
	helixorgserver "github.com/helixml/helix/api/pkg/org/interfaces/server"
	orgapi "github.com/helixml/helix/api/pkg/org/interfaces/server/api"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
)

// inProcHelixClient satisfies both runtimehelix.ProjectService and
// runtimehelix.SpawnerClient by routing through the HelixAPIServer's
// handler methods in-process.
type inProcHelixClient struct {
	server  *HelixAPIServer
	configs *configregistry.Registry
}

func NewInProcHelixClient(s *HelixAPIServer, configs ...*configregistry.Registry) *inProcHelixClient {
	client := &inProcHelixClient{server: s}
	if len(configs) > 0 {
		client.configs = configs[0]
	}
	return client
}

func (c *inProcHelixClient) CreateAgent(ctx context.Context, orgID, name, instructions string, config lifecycle.AgentConfig) (lifecycle.CreatedAgent, error) {
	user, err := c.resolveUser(ctx)
	if err != nil {
		org, orgErr := c.server.lookupOrg(ctx, orgID)
		if orgErr != nil {
			return lifecycle.CreatedAgent{}, fmt.Errorf("resolve organization %s: %w", orgID, orgErr)
		}
		user, err = c.server.Store.GetUser(ctx, &store.GetUserQuery{ID: org.Owner})
		if err != nil {
			return lifecycle.CreatedAgent{}, fmt.Errorf("resolve owner %s for organization %s: %w", org.Owner, org.ID, err)
		}
		if user == nil {
			return lifecycle.CreatedAgent{}, fmt.Errorf("resolve owner %s for organization %s: user not found", org.Owner, org.ID)
		}
	}
	if user.ID == "" {
		return lifecycle.CreatedAgent{}, errors.New("create agent: user is missing")
	}
	if name == "" {
		return lifecycle.CreatedAgent{}, errors.New("create agent: name is missing")
	}
	assistant := types.AssistantConfig{
		Name:             name,
		SystemPrompt:     instructions,
		AgentType:        types.AgentTypeZedExternal,
		CodeAgentRuntime: types.CodeAgentRuntimeZedAgent,
	}
	if c.configs != nil && c.configs.IsDefaultAgentConfigured(ctx, orgID) {
		defaults, configErr := c.configs.GetDefaultAgentConfig(ctx, orgID)
		if configErr != nil {
			return lifecycle.CreatedAgent{}, fmt.Errorf("read default agent config: %w", configErr)
		}
		applyResolvedAgentDefaults(&assistant, defaults)
	}
	if config.CodeAgentRuntime != "" {
		applyResolvedAgentDefaults(&assistant, types.AssistantConfig{
			CodeAgentRuntime:        config.CodeAgentRuntime,
			CodeAgentCredentialType: config.CodeAgentCredentialType,
			Provider:                config.Provider,
			Model:                   config.Model,
			ReasoningEffort:         config.ReasoningEffort,
		})
	}
	if err := types.ValidateCodeAgentModelCompatibility(assistant); err != nil {
		return lifecycle.CreatedAgent{}, fmt.Errorf("create agent: %w", err)
	}
	app, err := c.server.Store.CreateApp(ctx, &types.App{
		Owner:          user.ID,
		OwnerType:      types.OwnerTypeUser,
		OrganizationID: orgID,
		AgentKind:      types.AgentKindOrg,
		Config: types.AppConfig{Helix: types.AppHelixConfig{
			Name:                 name,
			DefaultAgentType:     types.AgentTypeZedExternal,
			ExternalAgentEnabled: true,
			Assistants:           []types.AssistantConfig{assistant},
		}},
	})
	if err != nil {
		return lifecycle.CreatedAgent{}, err
	}
	executionConfig, err := external_agent.MaterializeCodeAgentConfig(app, nil)
	if err != nil {
		return lifecycle.CreatedAgent{}, fmt.Errorf("materialize Org Bot execution config: %w", err)
	}
	return lifecycle.CreatedAgent{LegacyAppID: app.ID, CodeAgentConfig: executionConfig}, nil
}

func (c *inProcHelixClient) ReadAgentExecutionConfig(ctx context.Context, legacyAppID string) (*types.CodeAgentExecutionConfig, error) {
	app, err := c.server.Store.GetApp(ctx, legacyAppID)
	if err != nil {
		return nil, err
	}
	return external_agent.MaterializeCodeAgentConfig(app, nil)
}

func (c *inProcHelixClient) ApplyAgentDefaults(ctx context.Context, appID string, defaults types.AssistantConfig) error {
	app, err := c.server.Store.GetApp(ctx, appID)
	if err != nil {
		return err
	}
	if len(app.Config.Helix.Assistants) != 1 {
		return errors.New("apply agent defaults: org-linked agent must contain exactly one assistant")
	}
	assistant := &app.Config.Helix.Assistants[0]
	if !isDeferredAgentScaffold(*assistant) {
		return nil
	}
	previous := *app
	previous.Config.Helix.Assistants = append([]types.AssistantConfig(nil), app.Config.Helix.Assistants...)
	applyResolvedAgentDefaults(assistant, defaults)
	if err := types.ValidateCodeAgentModelCompatibility(*assistant); err != nil {
		return fmt.Errorf("apply agent defaults: %w", err)
	}
	updated, err := c.server.Store.UpdateApp(ctx, app)
	if err != nil {
		return err
	}
	if c.server.helixOrg == nil {
		return nil
	}
	if err := c.server.syncOrgAgentProjectCodeAgentConfig(ctx, updated); err != nil {
		if _, rollbackErr := c.server.Store.UpdateApp(context.WithoutCancel(ctx), &previous); rollbackErr != nil {
			return fmt.Errorf("sync Org Bot execution config: %v; restore legacy App: %w", err, rollbackErr)
		}
		return fmt.Errorf("sync Org Bot execution config: %w", err)
	}
	return nil
}

func isDeferredAgentScaffold(assistant types.AssistantConfig) bool {
	return assistant.AgentType == types.AgentTypeZedExternal &&
		assistant.CodeAgentRuntime == types.CodeAgentRuntimeZedAgent &&
		assistant.CodeAgentCredentialType == "" &&
		assistant.Provider == "" &&
		assistant.Model == "" &&
		(assistant.ReasoningEffort == "" || assistant.ReasoningEffort == types.ReasoningEffortNone) &&
		assistant.GenerationModelProvider == "" &&
		assistant.GenerationModel == ""
}

func applyResolvedAgentDefaults(assistant *types.AssistantConfig, defaults types.AssistantConfig) {
	runtime := defaults.CodeAgentRuntime
	if runtime == "" {
		runtime = types.CodeAgentRuntimeClaudeCode
	}
	credentials := defaults.CodeAgentCredentialType
	if credentials == "" {
		credentials = types.CodeAgentCredentialTypeSubscription
	}
	if !workerRuntimeSupportsSubscription(string(runtime)) {
		credentials = types.CodeAgentCredentialTypeAPIKey
	}
	assistant.CodeAgentRuntime = runtime
	assistant.CodeAgentCredentialType = credentials
	assistant.Provider = ""
	assistant.Model = ""
	assistant.GenerationModelProvider = ""
	assistant.GenerationModel = ""
	if credentials == types.CodeAgentCredentialTypeAPIKey {
		assistant.Provider = defaults.Provider
		assistant.Model = defaults.Model
		assistant.GenerationModelProvider = defaults.Provider
		assistant.GenerationModel = defaults.Model
	} else if runtime == types.CodeAgentRuntimeCodexCLI {
		assistant.Model = defaults.Model
	}
	assistant.ReasoningEffort = defaults.ReasoningEffort
}

// AuthorizeProject reports whether userID may perform action on projectID
// — what an org Bot acting in a project other than its own may do on that
// user's behalf. An empty userID is a Bot hired before hiring users were
// recorded; such a Bot acts as the organization owner, the same identity
// its activations run under.
func (c *inProcHelixClient) AuthorizeProject(ctx context.Context, orgID, userID, projectID string, action types.Action) error {
	var user *types.User
	if userID == "" {
		owner, err := resolveOrgOwner(ctx, c.server.Store, orgID)
		if err != nil {
			return err
		}
		user = owner
	} else {
		u, err := c.server.Store.GetUser(ctx, &store.GetUserQuery{ID: userID})
		if err != nil {
			return fmt.Errorf("get user %s: %w", userID, err)
		}
		if u == nil {
			return fmt.Errorf("user %s not found", userID)
		}
		user = u
	}
	return c.server.authorizeUserToProjectByID(ctx, user, projectID, action)
}

// EditableAgents resolves the request's user once and reports which of
// appIDs they may update. Apps that cannot be read are reported false.
func (c *inProcHelixClient) EditableAgents(ctx context.Context, appIDs []string) (map[string]bool, error) {
	user, err := c.resolveUser(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(appIDs))
	for _, appID := range appIDs {
		if _, done := out[appID]; done {
			continue
		}
		app, err := c.server.Store.GetApp(ctx, appID)
		if err != nil {
			out[appID] = false
			continue
		}
		out[appID] = c.server.authorizeUserToApp(ctx, user, app, types.ActionUpdate) == nil
	}
	return out, nil
}

// AuthorizeAgentUpdate reports whether the request's user may update appID.
func (c *inProcHelixClient) AuthorizeAgentUpdate(ctx context.Context, appID string) error {
	user, err := c.resolveUser(ctx)
	if err != nil {
		return err
	}
	app, err := c.server.Store.GetApp(ctx, appID)
	if err != nil {
		return err
	}
	return c.server.authorizeUserToApp(ctx, user, app, types.ActionUpdate)
}

func (c *inProcHelixClient) UpdateAgent(ctx context.Context, appID string, patch orgapi.AgentConfigPatch, name, instructions *string) error {
	user, err := c.resolveUser(ctx)
	if err != nil {
		return err
	}
	existing, err := c.server.Store.GetApp(ctx, appID)
	if err != nil {
		return err
	}
	if err := c.server.authorizeUserToApp(ctx, user, existing, types.ActionUpdate); err != nil {
		return err
	}
	update := existing
	if len(update.Config.Helix.Assistants) != 1 {
		return errors.New("update agent: org-linked agent must contain exactly one assistant")
	}
	assistant := &update.Config.Helix.Assistants[0]
	if name != nil {
		update.Config.Helix.Name = *name
		assistant.Name = *name
	}
	if instructions != nil {
		assistant.SystemPrompt = *instructions
	}
	if patch.CodeAgentRuntime != nil {
		assistant.CodeAgentRuntime = *patch.CodeAgentRuntime
	}
	if patch.CodeAgentCredentialType != nil {
		assistant.CodeAgentCredentialType = *patch.CodeAgentCredentialType
	}
	if patch.Provider != nil {
		assistant.Provider = *patch.Provider
	}
	if patch.Model != nil {
		assistant.Model = *patch.Model
	}
	if patch.ReasoningEffort != nil {
		assistant.ReasoningEffort = *patch.ReasoningEffort
	}
	if patch.CodeAgentCredentialType != nil || patch.Provider != nil || patch.Model != nil {
		if assistant.CodeAgentCredentialType == types.CodeAgentCredentialTypeAPIKey {
			assistant.GenerationModelProvider = assistant.Provider
			assistant.GenerationModel = assistant.Model
		} else {
			assistant.GenerationModelProvider = ""
			assistant.GenerationModel = ""
		}
	}
	r, err := c.newRequest(ctx, http.MethodPut, "/api/v1/agents/"+appID, update, map[string]string{"id": appID})
	if err != nil {
		return err
	}
	if _, herr := c.server.updateAgent(nil, r); herr != nil {
		return errors.New(herr.Error())
	}
	return nil
}

func (c *inProcHelixClient) UpdateAgentContent(ctx context.Context, appID, content string) error {
	return c.UpdateAgent(ctx, appID, orgapi.AgentConfigPatch{}, nil, &content)
}

func (c *inProcHelixClient) ReadAgent(ctx context.Context, appID string) (orgapi.AgentProfile, error) {
	app, err := c.server.Store.GetApp(ctx, appID)
	if err != nil {
		return orgapi.AgentProfile{}, err
	}
	if len(app.Config.Helix.Assistants) != 1 {
		return orgapi.AgentProfile{}, fmt.Errorf("%w: org-linked agent app must contain exactly one assistant", orgapi.ErrInvalidAgentProfile)
	}
	assistant := app.Config.Helix.Assistants[0]
	name := assistant.Name
	if name == "" {
		name = app.Config.Helix.Name
	}
	return orgapi.AgentProfile{
		Name:                    name,
		Instructions:            assistant.SystemPrompt,
		CodeAgentRuntime:        assistant.CodeAgentRuntime,
		CodeAgentCredentialType: assistant.CodeAgentCredentialType,
		Provider:                assistant.Provider,
		Model:                   assistant.Model,
		ReasoningEffort:         assistant.ReasoningEffort,
	}, nil
}

func (c *inProcHelixClient) AgentProfile(ctx context.Context, appID string) (string, string, error) {
	profile, err := c.ReadAgent(ctx, appID)
	if err != nil {
		return "", "", err
	}
	return profile.Name, profile.Instructions, nil
}

// resolveUser returns the *types.User to attach to a handler-bound
// request context. Explicit users win; org-scoped background work runs
// as the organization owner.
func (c *inProcHelixClient) resolveUser(ctx context.Context) (*types.User, error) {
	if u := runtimehelix.UserFromContext(ctx); u != nil {
		return u, nil
	}
	if uid := runtimehelix.UserIDFromContext(ctx); uid != "" {
		// Try the store for the full user row; fall back to a thin
		// User{} carrying just the ID so handlers that only need user.ID
		// still work.
		if user, err := c.server.Store.GetUser(ctx, &store.GetUserQuery{ID: uid}); err == nil && user != nil {
			return user, nil
		}
		return &types.User{ID: uid}, nil
	}
	orgID := runtimehelix.OrganizationIDFromContext(ctx)
	if orgID == "" {
		orgID = helixorgserver.OrgIDFromContext(ctx)
	}
	if orgID == "" {
		return nil, errors.New("inproc helix client: no user or organization on context")
	}
	org, err := c.server.lookupOrg(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("resolve organization %s: %w", orgID, err)
	}
	owner, err := c.server.Store.GetUser(ctx, &store.GetUserQuery{ID: org.Owner})
	if err != nil {
		return nil, fmt.Errorf("resolve owner %s for organization %s: %w", org.Owner, org.ID, err)
	}
	if owner == nil {
		return nil, fmt.Errorf("resolve owner %s for organization %s: user not found", org.Owner, org.ID)
	}
	return owner, nil
}

// newRequest builds an *http.Request whose body is the JSON encoding
// of body (or nil), context carries the resolved user via
// setRequestUser, and mux URL vars carry the supplied map (so handlers
// using mux.Vars(r) see the right ID).
func (c *inProcHelixClient) newRequest(ctx context.Context, method, path string, body any, vars map[string]string) (*http.Request, error) {
	user, err := c.resolveUser(ctx)
	if err != nil {
		return nil, err
	}
	var rdr *bytes.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request body: %w", err)
		}
		rdr = bytes.NewReader(buf)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, path, rdr)
	if err != nil {
		return nil, err
	}
	req = req.WithContext(setRequestUser(req.Context(), *user))
	if len(vars) > 0 {
		req = mux.SetURLVars(req, vars)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// ---- runtimehelix.ProjectService ----

// WhoAmI returns the authenticated user's ID. The HelixAPIServer's
// /api/v1/status endpoint surfaces this via Controller.GetStatus, but
// in-process we already have the resolved *types.User on the context
// (or the service-user fallback), so we just return its ID.
func (c *inProcHelixClient) WhoAmI(ctx context.Context) (string, error) {
	user, err := c.resolveUser(ctx)
	if err != nil {
		return "", err
	}
	return user.ID, nil
}

// ApplyProject upserts a project by name within the resolved user's
// organisation. Routes through HelixAPIServer.applyProject so the same
// idempotency / authorization rules apply as the public HTTP path.
func (c *inProcHelixClient) ApplyProject(ctx context.Context, req types.ProjectApplyRequest) (types.ProjectApplyResponse, error) {
	r, err := c.newRequest(ctx, http.MethodPut, "/api/v1/projects/apply", req, nil)
	if err != nil {
		return types.ProjectApplyResponse{}, err
	}
	resp, herr := c.server.applyProject(nil, r)
	if herr != nil {
		return types.ProjectApplyResponse{}, fmt.Errorf("apply project: %s", herr.Error())
	}
	if resp == nil {
		return types.ProjectApplyResponse{}, errors.New("apply project: nil response")
	}
	// applyProject classifies the agent app it creates/links as a coding agent
	// (the classification every non-org caller wants). A bot's agent belongs to
	// the org graph instead, so reclassify here rather than in the shared
	// handler — that keeps the public apply endpoint from silently converting a
	// caller's coding agent into an org agent. Also repairs bots whose apps
	// predate agent_kind.
	if resp.AgentAppID != "" {
		if err := c.markAgentAppAsOrgKind(ctx, resp.AgentAppID); err != nil {
			return types.ProjectApplyResponse{}, err
		}
	}
	return *resp, nil
}

// markAgentAppAsOrgKind flips an agent app to org_agent so it is excluded from
// the coding-agent surfaces (spec-task selectors, project agent configuration,
// the Apps "Coding Agents" tab) that org bots must not appear in.
func (c *inProcHelixClient) markAgentAppAsOrgKind(ctx context.Context, appID string) error {
	app, err := c.server.Store.GetApp(ctx, appID)
	if err != nil {
		return fmt.Errorf("get agent app %s: %w", appID, err)
	}
	if app.AgentKind == types.AgentKindOrg {
		return nil
	}
	app.AgentKind = types.AgentKindOrg
	if _, err := c.server.Store.UpdateApp(ctx, app); err != nil {
		return fmt.Errorf("classify legacy App %s as Org Bot backing App: %w", appID, err)
	}
	return nil
}

// GetProject returns a project by ID. Maps 404 → runtimehelix.ErrProjectNotFound
// so WorkerProject.Ensure's stale-pointer recovery path triggers correctly.
func (c *inProcHelixClient) GetProject(ctx context.Context, id string) (types.Project, error) {
	r, err := c.newRequest(ctx, http.MethodGet, "/api/v1/projects/"+id, nil, map[string]string{"id": id})
	if err != nil {
		return types.Project{}, err
	}
	resp, herr := c.server.getProject(nil, r)
	if herr != nil {
		if herr.StatusCode == http.StatusNotFound {
			return types.Project{}, fmt.Errorf("%w: %s", runtimehelix.ErrProjectNotFound, herr.Message)
		}
		return types.Project{}, fmt.Errorf("get project %s: %s", id, herr.Error())
	}
	if resp == nil {
		return types.Project{}, fmt.Errorf("%w: nil project", runtimehelix.ErrProjectNotFound)
	}
	return *resp, nil
}

// UpdateProject applies a partial patch to a project. Routes
// through HelixAPIServer.updateProject which only writes fields
// whose pointers are non-nil — same semantics as the public REST
// endpoint. Used by the helix-org runtime's ProjectConfig impl to
// back the configure_worker_project MCP tool.
func (c *inProcHelixClient) UpdateProject(ctx context.Context, id string, patch types.ProjectUpdateRequest) (types.Project, error) {
	r, err := c.newRequest(ctx, http.MethodPut, "/api/v1/projects/"+id, patch, map[string]string{"id": id})
	if err != nil {
		return types.Project{}, err
	}
	resp, herr := c.server.updateProject(nil, r)
	if herr != nil {
		if herr.StatusCode == http.StatusNotFound {
			return types.Project{}, fmt.Errorf("%w: %s", runtimehelix.ErrProjectNotFound, herr.Message)
		}
		return types.Project{}, fmt.Errorf("update project %s: %s", id, herr.Error())
	}
	if resp == nil {
		return types.Project{}, errors.New("update project: nil response")
	}
	return *resp, nil
}

// PutProjectSecret upserts a project-scoped secret.
//
// The underlying store does NOT upsert: store.CreateSecret rejects
// duplicates on (owner, name, project_id, app_id) with "already
// exists", and the public POST handler exposes that error verbatim
// (intentional — UI users editing secrets get duplicate-name form
// validation). Plain "POST create" therefore breaks the spawner,
// which runs on every activation and needs idempotent write +
// in-place value refresh so a rotated OAuth token actually
// propagates to the next session without re-hiring.
//
// So here we list-then-create-or-update:
//   - GET /api/v1/projects/<id>/secrets and find any secret named
//     `name`. listProjectSecrets strips Value (we only need the ID).
//   - If none, POST /api/v1/projects/<id>/secrets to create.
//   - If one exists, PUT /api/v1/secrets/<existing-id> to overwrite
//     the value in place. updateSecret preserves owner / project_id
//     / app_id so the row stays project-scoped.
//
// Race note: two concurrent activations for the same project +
// name could both see "no existing" and both POST — the second
// would hit the duplicate-name error. The spawner already logs
// (and tolerates) PutProjectSecret errors as best-effort, and
// activations for the same worker serialize at the spawner level,
// so the race window is theoretical for current callers.
func (c *inProcHelixClient) PutProjectSecret(ctx context.Context, projectID, name, value string) error {
	listReq, err := c.newRequest(ctx, http.MethodGet, "/api/v1/projects/"+projectID+"/secrets", nil, map[string]string{"id": projectID})
	if err != nil {
		return err
	}
	existing, herr := c.server.listProjectSecrets(nil, listReq)
	if herr != nil {
		return fmt.Errorf("put project secret (list): %s", herr.Error())
	}
	var existingID string
	for _, s := range existing {
		if s != nil && s.Name == name {
			existingID = s.ID
			break
		}
	}

	if existingID == "" {
		body := types.CreateSecretRequest{Name: name, Value: value}
		r, err := c.newRequest(ctx, http.MethodPost, "/api/v1/projects/"+projectID+"/secrets", body, map[string]string{"id": projectID})
		if err != nil {
			return err
		}
		if _, herr := c.server.createProjectSecret(nil, r); herr != nil {
			return fmt.Errorf("put project secret: %s", herr.Error())
		}
		return nil
	}

	// updateSecret decodes the body into a fresh types.Secret and
	// preserves Owner/ProjectID/AppID from the existing row — but NOT
	// Name. If we omit Name here it gets blanked to "", and
	// GetProjectSecretsAsEnvVars later emits an env var "=<value>",
	// which Docker rejects as `invalid environment variable: =<value>`
	// at container-create time. Always pass Name so the row keeps its
	// identity.
	updateBody := types.Secret{Name: name, Value: []byte(value)}
	r, err := c.newRequest(ctx, http.MethodPut, "/api/v1/secrets/"+existingID, updateBody, map[string]string{"id": existingID})
	if err != nil {
		return err
	}
	if _, herr := c.server.updateSecret(nil, r); herr != nil {
		return fmt.Errorf("put project secret (update): %s", herr.Error())
	}
	return nil
}

// DeleteProjectSecret removes a named project secret when present. It is used
// to migrate worker identity out of project scope; absence is already the
// desired state and is therefore idempotent.
func (c *inProcHelixClient) DeleteProjectSecret(ctx context.Context, projectID, name string) error {
	listReq, err := c.newRequest(ctx, http.MethodGet, "/api/v1/projects/"+projectID+"/secrets", nil, map[string]string{"id": projectID})
	if err != nil {
		return err
	}
	existing, herr := c.server.listProjectSecrets(nil, listReq)
	if herr != nil {
		return fmt.Errorf("delete project secret (list): %s", herr.Error())
	}
	for _, secret := range existing {
		if secret == nil || secret.Name != name {
			continue
		}
		r, err := c.newRequest(ctx, http.MethodDelete, "/api/v1/secrets/"+secret.ID, nil, map[string]string{"id": secret.ID})
		if err != nil {
			return err
		}
		if _, herr := c.server.deleteSecret(nil, r); herr != nil {
			return fmt.Errorf("delete project secret: %s", herr.Error())
		}
		return nil
	}
	return nil
}

// ListProjectSecrets returns the project's dev-scoped secrets as a
// decrypted name→value map. Reuses GetProjectSecretsAsEnvVars (the same
// resolver the desktop-boot injection uses) so scope filtering and
// decryption stay in one place, then splits each `KEY=value` back into a
// map. Dev scope matches the desktop container's environment — the bot
// reads exactly what it would have had injected at boot.
func (c *inProcHelixClient) ListProjectSecrets(ctx context.Context, projectID string) (map[string]string, error) {
	secrets, err := c.server.GetProjectSecretsAsEnvVars(ctx, projectID, types.SecretScopeDev)
	if err != nil {
		return nil, err
	}
	return parseEnvVarsToMap(secrets.Env), nil
}

func (c *inProcHelixClient) ListProjectSecretRecords(ctx context.Context, projectID string) ([]types.Secret, error) {
	req, err := c.newRequest(ctx, http.MethodGet, "/api/v1/projects/"+projectID+"/secrets", nil, map[string]string{"id": projectID})
	if err != nil {
		return nil, err
	}
	rows, herr := c.server.listProjectSecrets(nil, req)
	if herr != nil {
		return nil, fmt.Errorf("list project secrets: %s", herr.Error())
	}
	out := make([]types.Secret, 0, len(rows))
	for _, row := range rows {
		if row != nil {
			out = append(out, *row)
		}
	}
	return out, nil
}

// parseEnvVarsToMap splits `KEY=value` env-var strings back into a map.
// Cut on the FIRST `=` so a value that itself contains `=` (base64, a
// URL query, …) round-trips intact. Entries with no `=` or an empty name
// are skipped — GetProjectSecretsAsEnvVars never emits those, but the
// guard keeps a malformed entry from producing a `""` key.
func parseEnvVarsToMap(envVars []string) map[string]string {
	out := make(map[string]string, len(envVars))
	for _, kv := range envVars {
		name, value, found := strings.Cut(kv, "=")
		if !found || name == "" {
			continue
		}
		out[name] = value
	}
	return out
}

// CreateGitRepo creates an internal Helix git repository. The
// createGitRepository handler writes its response directly to the
// ResponseWriter (not the typed-handler shape), so we capture the
// response with httptest.NewRecorder and parse the JSON body.
func (c *inProcHelixClient) CreateGitRepo(ctx context.Context, req types.GitRepositoryCreateRequest) (types.GitRepository, error) {
	r, err := c.newRequest(ctx, http.MethodPost, "/api/v1/git/repositories", req, nil)
	if err != nil {
		return types.GitRepository{}, err
	}
	rec := httptest.NewRecorder()
	c.server.createGitRepository(rec, r)
	if rec.Code >= 400 {
		return types.GitRepository{}, fmt.Errorf("create git repo: %s: %s", rec.Result().Status, strings.TrimSpace(rec.Body.String()))
	}
	var repo types.GitRepository
	if err := json.Unmarshal(rec.Body.Bytes(), &repo); err != nil {
		return types.GitRepository{}, fmt.Errorf("decode git repo response: %w", err)
	}
	if repo.ID == "" {
		return types.GitRepository{}, errors.New("create git repo: empty id in response")
	}
	return repo, nil
}

// GetGitRepo returns a repo by ID, mapping a 404 to ErrRepoNotFound so the
// worker-project fast path can detect a deleted repo and re-provision.
func (c *inProcHelixClient) GetGitRepo(ctx context.Context, repoID string) (types.GitRepository, error) {
	r, err := c.newRequest(ctx, http.MethodGet, "/api/v1/git/repositories/"+repoID, nil, map[string]string{"id": repoID})
	if err != nil {
		return types.GitRepository{}, err
	}
	rec := httptest.NewRecorder()
	c.server.getGitRepository(rec, r)
	if rec.Code == http.StatusNotFound {
		return types.GitRepository{}, fmt.Errorf("%w: %s", runtimehelix.ErrRepoNotFound, strings.TrimSpace(rec.Body.String()))
	}
	if rec.Code >= 400 {
		return types.GitRepository{}, fmt.Errorf("get git repo %s: %s: %s", repoID, rec.Result().Status, strings.TrimSpace(rec.Body.String()))
	}
	var repo types.GitRepository
	if err := json.Unmarshal(rec.Body.Bytes(), &repo); err != nil {
		return types.GitRepository{}, fmt.Errorf("decode git repo response: %w", err)
	}
	return repo, nil
}

// DeleteGitRepo removes a repo by ID. A missing repo is treated as success
// (the goal is that it's gone).
func (c *inProcHelixClient) DeleteGitRepo(ctx context.Context, repoID string) error {
	r, err := c.newRequest(ctx, http.MethodDelete, "/api/v1/git/repositories/"+repoID, nil, map[string]string{"id": repoID})
	if err != nil {
		return err
	}
	rec := httptest.NewRecorder()
	c.server.deleteGitRepository(rec, r)
	if rec.Code == http.StatusNotFound {
		return nil
	}
	if rec.Code >= 400 {
		return fmt.Errorf("delete git repo %s: %s: %s", repoID, rec.Result().Status, strings.TrimSpace(rec.Body.String()))
	}
	return nil
}

// AttachRepoToProject attaches a repo to a project, optionally marking
// it primary. Two underlying handlers (attachRepositoryToProject +
// setProjectPrimaryRepository) are called in sequence to mirror the
// HTTP path's two-step interaction.
func (c *inProcHelixClient) AttachRepoToProject(ctx context.Context, projectID, repoID string, primary bool) error {
	vars := map[string]string{"id": projectID, "repo_id": repoID}
	attachReq, err := c.newRequest(ctx, http.MethodPut, "/api/v1/projects/"+projectID+"/repositories/"+repoID+"/attach", nil, vars)
	if err != nil {
		return err
	}
	if _, herr := c.server.attachRepositoryToProject(nil, attachReq); herr != nil {
		return fmt.Errorf("attach repo: %s", herr.Error())
	}
	if primary {
		primaryReq, err := c.newRequest(ctx, http.MethodPut, "/api/v1/projects/"+projectID+"/repositories/"+repoID+"/primary", nil, vars)
		if err != nil {
			return err
		}
		if _, herr := c.server.setProjectPrimaryRepository(nil, primaryReq); herr != nil {
			return fmt.Errorf("set primary repo: %s", herr.Error())
		}
	}
	return nil
}

// CreateBranch makes a new branch on a repo from baseBranch. The
// underlying handler uses the non-typed http.ResponseWriter shape, so
// we capture via httptest.NewRecorder.
func (c *inProcHelixClient) CreateBranch(ctx context.Context, repoID, branch, baseBranch string) error {
	body := types.CreateBranchRequest{BranchName: branch, BaseBranch: baseBranch}
	r, err := c.newRequest(ctx, http.MethodPost, "/api/v1/git/repositories/"+repoID+"/branches", body, map[string]string{"id": repoID})
	if err != nil {
		return err
	}
	rec := httptest.NewRecorder()
	c.server.createGitRepositoryBranch(rec, r)
	if rec.Code >= 400 {
		return fmt.Errorf("create branch %s on %s: %s: %s", branch, repoID, rec.Result().Status, strings.TrimSpace(rec.Body.String()))
	}
	return nil
}

// GetAppConfig returns the typed config for an App.
func (c *inProcHelixClient) GetAppConfig(ctx context.Context, id string) (types.AppConfig, error) {
	r, err := c.newRequest(ctx, http.MethodGet, "/api/v1/agents/"+id, nil, map[string]string{"id": id})
	if err != nil {
		return types.AppConfig{}, err
	}
	app, herr := c.server.loadReadableAgent(r)
	if herr != nil {
		if herr.StatusCode == http.StatusNotFound {
			return types.AppConfig{}, fmt.Errorf("get app %s: %w", id, store.ErrNotFound)
		}
		return types.AppConfig{}, fmt.Errorf("get app %s: %s", id, herr.Error())
	}
	if app == nil {
		return types.AppConfig{}, fmt.Errorf("get app %s: nil response", id)
	}
	return app.Config, nil
}

func (c *inProcHelixClient) GetApp(ctx context.Context, id string) (*types.App, error) {
	return c.server.Store.GetApp(ctx, id)
}

// UpdateAppConfig persists a mutated app config.
func (c *inProcHelixClient) UpdateAppConfig(ctx context.Context, id string, cfg types.AppConfig) error {
	app, err := c.server.Store.GetApp(ctx, id)
	if err != nil {
		return fmt.Errorf("get app %s: %w", id, err)
	}
	app.Config = cfg
	if _, err := c.server.Store.UpdateApp(ctx, app); err != nil {
		return fmt.Errorf("update app %s: %w", id, err)
	}
	return nil
}

func (s *HelixAPIServer) publishAgentToolChange(ctx context.Context, appID string) {
	app, err := s.Store.GetApp(ctx, appID)
	if err != nil {
		log.Warn().Err(err).Str("app_id", appID).Msg("tool change: failed to get linked agent")
		return
	}
	sessions, _, err := s.Store.ListSessions(ctx, store.ListSessionsQuery{
		Owner:                 app.Owner,
		OwnerType:             app.OwnerType,
		OrganizationID:        app.OrganizationID,
		AppID:                 appID,
		IncludeExternalAgents: true,
	})
	if err != nil {
		log.Warn().Err(err).Str("app_id", appID).Msg("tool change: failed to list linked sessions")
		return
	}
	for _, session := range sessions {
		s.publishAgentConfigChange(ctx, session, "tools")
	}
}

// DeleteProject tears down a bot-owned Helix project: it destroys every
// desktop, spec-task workspace, sandbox, and golden Docker cache the project
// holds on sandbox hosts, then soft-deletes the project. Used only by the bot
// delete cascade. A 404 from the underlying handler is mapped to
// ErrProjectNotFound so callers can treat already-gone projects as success.
func (c *inProcHelixClient) DeleteProject(ctx context.Context, id string) error {
	project, err := c.server.Store.GetProject(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("%w: project %s", runtimehelix.ErrProjectNotFound, id)
		}
		return err
	}
	if err := c.destroyProjectRuntime(ctx, project); err != nil {
		return err
	}
	deleteCtx := ctx
	if project.OrganizationID != "" {
		org, err := c.server.Store.GetOrganization(ctx, &store.GetOrganizationQuery{ID: project.OrganizationID})
		if err != nil {
			return fmt.Errorf("resolve project organization %s: %w", project.OrganizationID, err)
		}
		owner, err := c.server.Store.GetUser(ctx, &store.GetUserQuery{ID: org.Owner})
		if err != nil {
			return fmt.Errorf("resolve project organization owner %s: %w", org.Owner, err)
		}
		deleteCtx = runtimehelix.WithUser(ctx, owner)
	}
	r, err := c.newRequest(deleteCtx, http.MethodDelete, "/api/v1/projects/"+id, nil, map[string]string{"id": id})
	if err != nil {
		return err
	}
	if _, herr := c.server.deleteProject(nil, r); herr != nil {
		if herr.StatusCode == http.StatusNotFound {
			return fmt.Errorf("%w: %s", runtimehelix.ErrProjectNotFound, herr.Message)
		}
		return fmt.Errorf("delete project %s: %s", id, herr.Error())
	}
	return nil
}

type projectRuntimeSession struct {
	ID         string
	SpecTaskID string
}

// destroyProjectRuntime removes what a bot's project accumulates on sandbox
// hosts. Soft-deleting the project alone only stops the newest desktop and
// leaves workspaces, inner Docker data, and sandboxes behind. Desktops on a
// sandbox host that is no longer connected are skipped so a replaced sandbox
// pod cannot make a bot undeletable; the orphan reaper treats sessions and
// tasks of deleted projects as dead, so it removes whatever this pass could not
// reach. A connected host that fails the destroy still fails the delete.
func (c *inProcHelixClient) destroyProjectRuntime(ctx context.Context, project *types.Project) error {
	accessor, ok := c.server.Store.(interface{ GormDB() *gorm.DB })
	if !ok {
		return fmt.Errorf("destroy project runtime: store %T has no shared database", c.server.Store)
	}
	db := accessor.GormDB().WithContext(ctx)
	var taskIDs []string
	if err := db.Model(&types.SpecTask{}).Where("project_id = ?", project.ID).Pluck("id", &taskIDs).Error; err != nil {
		return fmt.Errorf("list project spec tasks: %w", err)
	}
	projectTasks := make(map[string]bool, len(taskIDs))
	for _, taskID := range taskIDs {
		projectTasks[taskID] = true
	}
	// Desktop sessions of the project's org only. Spec-task sessions do not
	// always carry the task's project_id, so also match them through the task.
	// Soft-deleted sessions still own host data.
	var sessions []projectRuntimeSession
	match := "project_id = ?"
	args := []any{project.ID}
	if len(taskIDs) > 0 {
		match = "(project_id = ? OR config->>'spec_task_id' IN ?)"
		args = append(args, taskIDs)
	}
	query := db.Unscoped().Model(&types.Session{}).
		Select("id, config->>'spec_task_id' AS spec_task_id").
		Where("organization_id = ?", project.OrganizationID).
		Where("(model_name = ? OR config->>'agent_type' = ?)", "external_agent", "zed_external").
		Where(match, args...)
	if err := query.Scan(&sessions).Error; err != nil {
		return fmt.Errorf("list project sessions: %w", err)
	}

	if executor := c.server.externalAgentExecutor; executor != nil {
		for _, session := range sessions {
			specTaskID := ""
			if projectTasks[session.SpecTaskID] {
				specTaskID = session.SpecTaskID
			}
			if err := destroyDesktopUnlessHostGone(ctx, executor, session.ID, specTaskID); err != nil {
				return fmt.Errorf("destroy project desktop %s: %w", session.ID, err)
			}
		}
	}

	if c.server.sandboxController != nil {
		sandboxes, err := c.server.sandboxController.List(ctx, project.OrganizationID, project.ID)
		if err != nil {
			return fmt.Errorf("list project sandboxes: %w", err)
		}
		for _, sandbox := range sandboxes {
			if err := c.server.sandboxController.Delete(ctx, sandbox.ID); err != nil {
				log.Warn().Err(err).
					Str("project_id", project.ID).
					Str("sandbox_id", sandbox.ID).
					Msg("failed to delete project sandbox")
			}
		}
	}

	if builds, err := c.server.Store.ListGoldenBuilds(ctx, &store.ListGoldenBuildsQuery{ProjectID: project.ID}); err != nil {
		return fmt.Errorf("list project golden builds: %w", err)
	} else if len(builds) > 0 {
		if _, failures, err := c.server.deleteGoldenCacheFromSandboxes(ctx, project.ID); err != nil {
			log.Warn().Err(err).Str("project_id", project.ID).Msg("failed to delete project golden cache")
		} else if len(failures) > 0 {
			log.Warn().Strs("failures", failures).Str("project_id", project.ID).Msg("failed to delete project golden cache on some sandboxes")
		}
	}
	return nil
}

// DeleteApp removes a Helix App. Used by the fire-worker cascade to
// clean up the per-Worker agent app that ApplyProject auto-
// provisioned. 404 maps to ErrProjectNotFound (the same "already
// gone" semantics; we re-use the sentinel rather than minting a
// second one for the cascade caller's sake).
func (c *inProcHelixClient) DeleteApp(ctx context.Context, id string) error {
	if _, err := c.server.Store.GetApp(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: app %s", runtimehelix.ErrProjectNotFound, id)
		}
		return err
	}
	return c.server.deleteAppData(ctx, id, false)
}

func (c *inProcHelixClient) DeleteLinkedAgent(ctx context.Context, orgID string, botID orgchart.NodeID, appID, sessionID string) error {
	if sessionID != "" && c.server.externalAgentExecutor != nil {
		// DeleteProject already destroyed this session when it belongs to the
		// bot's project; this covers a session outside it.
		if err := destroyDesktopUnlessHostGone(ctx, c.server.externalAgentExecutor, sessionID, ""); err != nil {
			return fmt.Errorf("destroy linked agent desktop %s: %w", sessionID, err)
		}
	}
	if c.server.externalAgentExecutor != nil {
		// Every desktop of the bot is destroyed by now, so nothing mounts
		// the home. Purge it before the runtime state that records it.
		if err := purgeBotHomeUnlessHostGone(ctx, c.server.externalAgentExecutor, orgID, string(botID)); err != nil {
			return fmt.Errorf("purge bot home of %s: %w", botID, err)
		}
	}
	accessor, ok := c.server.Store.(interface{ GormDB() *gorm.DB })
	if !ok {
		return fmt.Errorf("delete linked agent: store %T has no shared database", c.server.Store)
	}
	return accessor.GormDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// The lifecycle archives the runtime-owned project first. Detach the app
		// from any other configured projects without touching their repositories.
		if err := tx.Model(&types.Project{}).
			Where("default_helix_app_id = ?", appID).
			Update("default_helix_app_id", "").Error; err != nil {
			return fmt.Errorf("detach agent from projects: %w", err)
		}
		knowledgeIDs := tx.Model(&types.Knowledge{}).Select("id").Where("app_id = ?", appID)
		if err := tx.Where("knowledge_id IN (?)", knowledgeIDs).Delete(&types.KnowledgeVersion{}).Error; err != nil {
			return fmt.Errorf("delete knowledge versions: %w", err)
		}
		if err := tx.Where("app_id = ?", appID).Delete(&types.Knowledge{}).Error; err != nil {
			return fmt.Errorf("delete knowledge: %w", err)
		}
		// Soft-deleting the session makes it dead to the orphan reaper, which
		// then removes anything a skipped destroy left on a returning host.
		if sessionID != "" {
			if err := tx.Delete(&types.Session{ID: sessionID}).Error; err != nil {
				return fmt.Errorf("delete linked agent session: %w", err)
			}
		}
		if err := tx.Exec(
			"DELETE FROM org_bot_runtime_state WHERE org_id = ? AND bot_id = ?",
			orgID, string(botID),
		).Error; err != nil {
			return fmt.Errorf("delete runtime state: %w", err)
		}
		result := tx.Exec(
			"DELETE FROM org_bots WHERE org_id = ? AND id = ? AND agent_app_id = ?",
			orgID, string(botID), appID,
		)
		if result.Error != nil {
			return fmt.Errorf("delete bot: %w", result.Error)
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("delete bot: linked graph node not found")
		}
		if err := tx.Delete(&types.App{ID: appID}).Error; err != nil {
			return fmt.Errorf("delete app: %w", err)
		}
		return nil
	})
}

// ---- runtimehelix.SpawnerClient ----

// ServerStatus returns the desktop quota for the activation's organization.
func (c *inProcHelixClient) ServerStatus(ctx context.Context) (runtimehelix.ServerStatus, error) {
	req := &types.QuotaRequest{OrganizationID: helixorgserver.OrgIDFromContext(ctx)}
	if req.OrganizationID == "" {
		req.OrganizationID = runtimehelix.OrganizationIDFromContext(ctx)
	}
	if req.OrganizationID == "" {
		user, err := c.resolveUser(ctx)
		if err != nil {
			return runtimehelix.ServerStatus{}, err
		}
		req.UserID = user.ID
	}
	quotas, err := c.server.quotaManager.GetQuotas(ctx, req)
	if err != nil {
		return runtimehelix.ServerStatus{}, err
	}
	return runtimehelix.ServerStatus{
		MaxConcurrentDesktops:    quotas.MaxConcurrentDesktops,
		ActiveConcurrentDesktops: quotas.ActiveConcurrentDesktops,
	}, nil
}

// GetOutput returns the latest output snapshot for a session.
func (c *inProcHelixClient) GetOutput(ctx context.Context, sessionID string) (types.SessionOutputResponse, error) {
	r, err := c.newRequest(ctx, http.MethodGet, "/api/v1/sessions/"+sessionID+"/output", nil, map[string]string{"id": sessionID})
	if err != nil {
		return types.SessionOutputResponse{}, err
	}
	resp, herr := c.server.getSessionOutput(nil, r)
	if herr != nil {
		if herr.StatusCode == http.StatusNotFound {
			return types.SessionOutputResponse{}, fmt.Errorf("%w: %s", runtimehelix.ErrSessionNotFound, sessionID)
		}
		return types.SessionOutputResponse{}, fmt.Errorf("get session output %s: %s", sessionID, herr.Error())
	}
	if resp == nil {
		return types.SessionOutputResponse{}, fmt.Errorf("get session output %s: nil response", sessionID)
	}
	return *resp, nil
}

// SessionOwner returns the user ID that owns the session. The
// transcript bridge needs it to subscribe to the correct per-session
// pubsub topic: helix publishes session updates to
// GetSessionQueue(session.Owner, …), so subscribing with an empty owner
// (or the wrong user) silently yields zero frames — only the spawner's
// own lifecycle markers reach the activation stream. Mirrors the owner
// lookup in websocket_server_user.go.
func (c *inProcHelixClient) SessionOwner(ctx context.Context, sessionID string) (string, error) {
	session, err := c.server.Store.GetSession(ctx, sessionID)
	if err != nil {
		return "", fmt.Errorf("get session %s: %w", sessionID, err)
	}
	if session == nil {
		return "", fmt.Errorf("get session %s: not found", sessionID)
	}
	return session.Owner, nil
}

// StopExternalAgent stops a session's external Zed agent.
func (c *inProcHelixClient) StopExternalAgent(ctx context.Context, sessionID string) error {
	r, err := c.newRequest(ctx, http.MethodDelete, "/api/v1/sessions/"+sessionID+"/stop-external-agent", nil, map[string]string{"id": sessionID})
	if err != nil {
		return err
	}
	if _, herr := c.server.stopExternalAgentSession(nil, r); herr != nil {
		return fmt.Errorf("stop external agent %s: %s", sessionID, herr.Error())
	}
	return nil
}

// StartSession creates the worker's session (+ desktop + queued first
// message) via the shared StartExternalAgentSession primitive the cron
// trigger uses. Non-blocking. session_role "exploratory" so the mirror's
// GetProjectExploratorySession lookup resolves it.
func activationDeliveryID(prefix, deliveryID string) string {
	sum := sha256.Sum256([]byte(deliveryID))
	return prefix + "activation_" + fmt.Sprintf("%x", sum[:16])
}

func interactionCompleted(interaction *types.Interaction) bool {
	return interaction != nil && interaction.State == types.InteractionStateComplete
}

const externalAgentStoppedTurnError = "External agent stopped before completing the turn"

func recoverableActivationDeliveryError(interaction *types.Interaction) bool {
	if interaction == nil || interaction.State != types.InteractionStateError {
		return false
	}
	// The agent never came online, so no work happened and the turn is safe
	// to replay. Without this a retried activation re-reads the old error
	// forever instead of delivering again.
	if interaction.Error == externalAgentStoppedTurnError || interaction.Error == agentNeverConnectedReason {
		return true
	}
	// Zed emits this registration error before it starts the harness command.
	return strings.HasPrefix(interaction.Error, "agent connect failed: Custom agent server `") &&
		strings.HasSuffix(interaction.Error, "` is not registered") &&
		interaction.ResponseMessage == "" && len(interaction.ResponseEntries) == 0 &&
		len(interaction.ToolCalls) == 0 && interaction.LastZedMessageID == ""
}

func (c *inProcHelixClient) StartSession(ctx context.Context, params runtimehelix.StartSessionParams) (runtimehelix.DeliveryResult, error) {
	if params.Prompt == "" {
		return runtimehelix.DeliveryResult{}, errors.New("StartSession: Prompt is required")
	}
	user, err := c.resolveUser(ctx)
	if err != nil {
		return runtimehelix.DeliveryResult{}, err
	}
	req := &types.SessionChatRequest{
		ProjectID:      params.ProjectID,
		OrganizationID: params.OrganizationID,
		AppID:          params.AppID,
		AgentType:      params.AgentType,
		Provider:       types.Provider(params.Provider),
		Model:          params.Model,
		SessionRole:    types.SessionRoleExploratory,
		// Org workers are fully autonomous — nobody is watching to click the
		// in-chat Restart button — so recover the agent automatically on crash.
		AutoRestartOnCrash:  true,
		OrgWorkerID:         params.WorkerID,
		RuntimeInstructions: params.Instructions,
		InteractionTrigger:  params.InteractionTrigger,
		SessionName:         params.Name,
		SandboxRuntime:      params.Launch.SandboxRuntime,
		SandboxResourceOverrides: &types.SandboxResourceOverrides{
			VCPUs:    params.Launch.SandboxResources.VCPUs,
			MemoryMB: params.Launch.SandboxResources.MemoryMB,
		},
		Messages: []*types.Message{{
			Role:    "user",
			Content: types.MessageContent{Parts: []any{params.Prompt}},
		}},
	}
	if params.DeliveryID != "" {
		req.InteractionID = activationDeliveryID(system.InteractionPrefix, params.DeliveryID)
	}
	session, err := c.server.StartExternalAgentSession(ctx, req, user.ID, types.SystemTurn(types.SystemTurnOrgActivation))
	if err != nil {
		err = fmt.Errorf("start external agent session: %w", err)
		if errors.Is(err, errDeliveryIDConflict) {
			return runtimehelix.DeliveryResult{}, orgactivation.NonRetryable(err)
		}
		return runtimehelix.DeliveryResult{}, err
	}
	result := runtimehelix.DeliveryResult{SessionID: session.ID, InteractionID: req.InteractionID}
	if req.InteractionID != "" {
		interaction, getErr := c.server.Store.GetInteraction(ctx, req.InteractionID)
		if getErr != nil {
			return runtimehelix.DeliveryResult{}, fmt.Errorf("load activation interaction: %w", getErr)
		}
		if interaction.State == types.InteractionStateError {
			return c.SendMessage(ctx, session.ID, params.Prompt, params.DeliveryID, false)
		}
		result.Completed = interactionCompleted(interaction)
	}
	return result, nil
}

// SendMessage dispatches a follow-up turn via the same REST handler the
// frontend / spec tasks use (POST /sessions/{id}/messages). Fire-and-
// forget; Helix auto-starts a downed desktop and delivers on reconnect.
func (c *inProcHelixClient) SendMessage(ctx context.Context, sessionID, prompt, deliveryID string, resetSession bool) (runtimehelix.DeliveryResult, error) {
	if sessionID == "" {
		return runtimehelix.DeliveryResult{}, errors.New("SendMessage: sessionID is required")
	}
	if deliveryID != "" {
		user, err := c.resolveUser(ctx)
		if err != nil {
			return runtimehelix.DeliveryResult{}, err
		}
		session, err := c.server.Store.GetSession(ctx, sessionID)
		if err != nil {
			return runtimehelix.DeliveryResult{}, err
		}
		if err := c.server.authorizeUserToSession(ctx, user, session, types.ActionUpdate); err != nil {
			return runtimehelix.DeliveryResult{}, err
		}
		interactionID := activationDeliveryID(system.InteractionPrefix, deliveryID)
		interaction, err := c.server.Store.GetInteraction(ctx, interactionID)
		if err == nil {
			if interaction.SessionID != sessionID || interaction.PromptMessage != prompt {
				return runtimehelix.DeliveryResult{}, orgactivation.NonRetryable(fmt.Errorf("%w: activation interaction %s does not match delivery", errDeliveryIDConflict, interactionID))
			}
			if interaction.State != types.InteractionStateError {
				return runtimehelix.DeliveryResult{SessionID: sessionID, InteractionID: interactionID, Completed: interactionCompleted(interaction)}, nil
			}
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) && !errors.Is(err, store.ErrNotFound) {
			return runtimehelix.DeliveryResult{}, fmt.Errorf("load activation interaction: %w", err)
		}
		promptID := activationDeliveryID(system.PromptHistoryPrefix, deliveryID)
		var previousInteractionID string
		entry, err := c.server.Store.GetPromptHistoryEntry(ctx, promptID)
		if err != nil {
			return runtimehelix.DeliveryResult{}, fmt.Errorf("load activation prompt: %w", err)
		}
		if entry != nil {
			if entry.SessionID != sessionID || entry.Content != prompt {
				return runtimehelix.DeliveryResult{}, orgactivation.NonRetryable(fmt.Errorf("%w: prompt delivery ID %s conflicts with another message", errDeliveryIDConflict, promptID))
			}
			if entry.DeletedAt != nil {
				return runtimehelix.DeliveryResult{}, fmt.Errorf("%w: activation prompt %s was deleted", orgactivation.ErrNonRetryable, promptID)
			}
			interaction, err = c.server.Store.GetLatestInteractionByPromptID(ctx, promptID)
			if err != nil {
				return runtimehelix.DeliveryResult{}, err
			}
			if interactionCompleted(interaction) {
				return runtimehelix.DeliveryResult{SessionID: sessionID, InteractionID: interaction.ID, PromptID: promptID, Completed: true}, nil
			}
			if interaction != nil && interaction.State == types.InteractionStateError && entry.Status == "sent" {
				failure, failureErr := c.server.providerFailureForInteraction(ctx, interaction)
				if failureErr != nil {
					return runtimehelix.DeliveryResult{}, fmt.Errorf("load activation provider failure: %w", failureErr)
				}
				if failure != nil && c.server.recordProviderRecovery(ctx, interaction, failure) {
					return runtimehelix.DeliveryResult{}, fmt.Errorf("activation is waiting for model provider recovery")
				}
			}
		}
		if err := requireUnpaused(session); err != nil {
			return runtimehelix.DeliveryResult{}, errors.New(err.Error())
		}
		if err := c.server.reconcileSessionAgentWithApp(ctx, session, types.SystemTurn(types.SystemTurnOrgActivation)); err != nil {
			return runtimehelix.DeliveryResult{}, errors.New(err.Error())
		}
		defer c.server.lockPromptDrain(sessionID)()
		if entry != nil && (entry.Status == "sent" || entry.Status == "sending") && recoverableActivationDeliveryError(interaction) {
			_, recoverErr := c.server.Store.RecoverFailedPrompt(ctx, sessionID, promptID, interaction.ID)
			if recoverErr != nil {
				return runtimehelix.DeliveryResult{}, fmt.Errorf("recover failed activation: %w", recoverErr)
			}
		}
		entry = &types.PromptHistoryEntry{
			ID:         promptID,
			UserID:     session.Owner,
			ProjectID:  session.ProjectID,
			SessionID:  sessionID,
			Content:    prompt,
			Status:     "reserved",
			Steer:      true, // like enqueueAgentMessage: automated messages steer
			Provenance: types.SystemTurn(types.SystemTurnOrgActivation),
		}
		created, err := c.server.Store.CreatePromptHistoryEntryIfAbsent(ctx, entry)
		if err != nil {
			return runtimehelix.DeliveryResult{}, fmt.Errorf("persist activation prompt: %w", err)
		}
		if !created {
			entry, err = c.server.Store.GetPromptHistoryEntry(ctx, promptID)
			if err != nil {
				return runtimehelix.DeliveryResult{}, fmt.Errorf("reload activation prompt: %w", err)
			}
			if entry == nil || entry.SessionID != sessionID || entry.Content != prompt {
				return runtimehelix.DeliveryResult{}, orgactivation.NonRetryable(fmt.Errorf("%w: prompt delivery ID %s conflicts with another message", errDeliveryIDConflict, promptID))
			}
			if entry.DeletedAt != nil {
				return runtimehelix.DeliveryResult{}, fmt.Errorf("%w: activation prompt %s was deleted", orgactivation.ErrNonRetryable, promptID)
			}
		}
		interaction, err = c.server.Store.GetLatestInteractionByPromptID(ctx, promptID)
		if err != nil {
			return runtimehelix.DeliveryResult{}, err
		}
		if interactionCompleted(interaction) {
			return runtimehelix.DeliveryResult{SessionID: sessionID, InteractionID: interaction.ID, PromptID: promptID, Completed: true}, nil
		}
		if entry.Status == "reserved" {
			if resetSession {
				if err := c.ClearSession(ctx, sessionID); err != nil {
					return runtimehelix.DeliveryResult{}, err
				}
			}
			if err := c.server.Store.MarkPromptAsPending(ctx, promptID); err != nil {
				return runtimehelix.DeliveryResult{}, err
			}
			entry.Status = "pending"
		}
		if entry.Status == "sending" && interaction == nil {
			if err := c.server.Store.MarkPromptAsPending(ctx, promptID); err != nil {
				return runtimehelix.DeliveryResult{}, err
			}
			entry.Status = "pending"
		}
		if entry.Status == "failed" {
			if store.PromptRetriesExhausted(entry) {
				return runtimehelix.DeliveryResult{}, orgactivation.NonRetryable(fmt.Errorf("activation prompt %s will not be retried: %s", promptID, entry.ErrorMessage))
			}
			c.server.nudgeSessionQueue(sessionID)
			return runtimehelix.DeliveryResult{}, fmt.Errorf("activation prompt %s is pending retry", promptID)
		}
		if interaction != nil && interaction.State == types.InteractionStateError && entry.Status == "sent" {
			return runtimehelix.DeliveryResult{}, orgactivation.NonRetryable(fmt.Errorf("activation turn %s failed: %s", interaction.ID, interaction.Error))
		}
		if entry.Status == "pending" {
			if recoverableActivationDeliveryError(interaction) {
				previousInteractionID = interaction.ID
			}
			c.server.nudgeSessionQueue(sessionID)
		}
		queuedInteractionID := ""
		if interaction != nil && interaction.ID != previousInteractionID {
			queuedInteractionID = interaction.ID
		}
		return runtimehelix.DeliveryResult{
			SessionID: sessionID, InteractionID: queuedInteractionID, PromptID: promptID, PreviousInteractionID: previousInteractionID,
		}, nil
	}
	if resetSession {
		if err := c.ClearSession(ctx, sessionID); err != nil {
			return runtimehelix.DeliveryResult{}, err
		}
	}
	body := SessionMessageRequest{Content: prompt, Steer: true}
	r, err := c.newRequest(withSystemTurn(ctx, types.SystemTurn(types.SystemTurnOrgActivation)), http.MethodPost, "/api/v1/sessions/"+sessionID+"/messages", body, map[string]string{"id": sessionID})
	if err != nil {
		return runtimehelix.DeliveryResult{}, err
	}
	if _, herr := c.server.sendSessionMessage(nil, r); herr != nil {
		return runtimehelix.DeliveryResult{}, fmt.Errorf("send session message to %s: %s", sessionID, herr.Error())
	}
	return runtimehelix.DeliveryResult{SessionID: sessionID}, nil
}

func (c *inProcHelixClient) GetDeliveryOutput(ctx context.Context, delivery runtimehelix.DeliveryResult) (types.SessionOutputResponse, error) {
	var interaction *types.Interaction
	var err error
	if delivery.PromptID != "" {
		interaction, err = c.server.Store.GetLatestInteractionByPromptID(ctx, delivery.PromptID)
	} else {
		interaction, err = c.server.Store.GetInteraction(ctx, delivery.InteractionID)
		if errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, store.ErrNotFound) {
			return types.SessionOutputResponse{}, nil
		}
	}
	if err != nil || interaction == nil {
		return types.SessionOutputResponse{}, err
	}
	if interaction.ID == delivery.PreviousInteractionID {
		return types.SessionOutputResponse{}, nil
	}
	output := interaction.ResponseMessage
	if interaction.State == types.InteractionStateError {
		output = interaction.Error
	}
	return types.SessionOutputResponse{
		SessionID:     interaction.SessionID,
		InteractionID: interaction.ID,
		Status:        string(interaction.State),
		Output:        output,
	}, nil
}

// ClearSession wipes a session's conversation history — and, for a
// Zed/ACP external-agent session, resets the Zed thread — via the same
// handler the public POST /sessions/{id}/clear endpoint uses. The
// spawner calls this before every worker re-activation so each turn
// starts on a fresh context window instead of growing one long-lived
// session until it hits the model limit and compacts. Authorization is
// identical to SendMessage's path (authorizeUserToSession ActionUpdate),
// so the service/hiring user the activation already runs as is allowed.
func (c *inProcHelixClient) ClearSession(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return errors.New("ClearSession: sessionID is required")
	}
	r, err := c.newRequest(ctx, http.MethodPost, "/api/v1/sessions/"+sessionID+"/clear", nil, map[string]string{"id": sessionID})
	if err != nil {
		return err
	}
	if _, herr := c.server.clearSessionHandler(nil, r); herr != nil {
		return fmt.Errorf("clear session %s: %s", sessionID, herr.Error())
	}
	return nil
}

// SyncAgentProfile refreshes the display name on every existing session and
// the instruction files read natively by Codex and Claude on running desktops.
// The spawner calls this before clearing the existing ACP thread.
func (c *inProcHelixClient) SyncAgentProfile(ctx context.Context, sessionID, sessionName, workerID, instructions string, launch runtimehelix.SessionLaunchConfig) error {
	if sessionID == "" {
		return errors.New("SyncAgentProfile: sessionID is required")
	}
	session, err := c.server.Store.GetSession(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("get session %s: %w", sessionID, err)
	}
	changed := false
	if sessionName != "" && session.Name != sessionName {
		session.Name = sessionName
		changed = true
	}
	if session.Metadata.OrgWorkerID != workerID || session.Metadata.RuntimeInstructions != instructions {
		session.Metadata.OrgWorkerID = workerID
		session.Metadata.RuntimeInstructions = instructions
		changed = true
	}
	// The Bot's sandbox runtime/size is session state for the same reason the
	// instructions are: every container start path rebuilds the DesktopAgent
	// from the session, so a changed Bot config must land here before the
	// next start — including the auto-start a queued message triggers.
	resources := session.Metadata.SandboxResourceOverrides
	if session.Metadata.SandboxRuntime != launch.SandboxRuntime ||
		resources == nil ||
		resources.VCPUs != launch.SandboxResources.VCPUs ||
		resources.MemoryMB != launch.SandboxResources.MemoryMB {
		session.Metadata.SandboxRuntime = launch.SandboxRuntime
		session.Metadata.SandboxResourceOverrides = &types.SandboxResourceOverrides{
			VCPUs:    launch.SandboxResources.VCPUs,
			MemoryMB: launch.SandboxResources.MemoryMB,
		}
		changed = true
	}
	if session.ParentApp != "" && session.Metadata.CodeAgentConfig == nil {
		app, appErr := c.server.Store.GetApp(ctx, session.ParentApp)
		if appErr != nil {
			return fmt.Errorf("get agent app %s for session %s: %w", session.ParentApp, sessionID, appErr)
		}
		runtime, modelName, ok := currentAgentInfo(app, session.Metadata.AssistantID)
		if ok && (session.Metadata.CodeAgentRuntime != runtime || session.Metadata.ZedAgentName != runtime.ZedAgentName() || session.ModelName != modelName) {
			session.Metadata.CodeAgentRuntime = runtime
			session.Metadata.ZedAgentName = runtime.ZedAgentName()
			session.ModelName = modelName
			changed = true
		}
	}
	if changed {
		if _, err := c.server.Store.UpdateSession(ctx, *session); err != nil {
			return fmt.Errorf("update agent profile for session %s: %w", sessionID, err)
		}
	}
	if c.server.externalAgentExecutor == nil {
		return errors.New("SyncAgentProfile: external agent executor is not configured")
	}
	if !c.server.externalAgentExecutor.HasRunningContainer(ctx, sessionID) {
		return nil
	}
	runtimeSession, err := c.server.externalAgentExecutor.GetSession(sessionID)
	if err != nil {
		return fmt.Errorf("get running desktop session %s: %w", sessionID, err)
	}
	sandboxID := runtimeSession.SandboxID
	if sandboxID == "" {
		sandboxID = "local"
	}
	hydraClient := hydra.NewRevDialClient(c.server.connman, "hydra-"+sandboxID)
	for _, path := range []string{"/home/retro/work/AGENTS.md", "/home/retro/work/CLAUDE.md"} {
		if err := hydraClient.WriteSandboxFile(ctx, sessionID, path, []byte(instructions), 0o644); err != nil {
			return fmt.Errorf("write %s for session %s: %w", path, sessionID, err)
		}
	}
	return nil
}

// DeleteSession removes a session row via the same DELETE /sessions/{id}
// handler the public API uses. Mirrors StopExternalAgent. Used by the
// bot-page "Restart agent session" reset: deleting the (exploratory)
// session is what makes the follow-up activation mint a brand-new one
// rather than reuse the singleton.
func (c *inProcHelixClient) DeleteSession(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return errors.New("DeleteSession: sessionID is required")
	}
	r, err := c.newRequest(ctx, http.MethodDelete, "/api/v1/sessions/"+sessionID, nil, map[string]string{"id": sessionID})
	if err != nil {
		return err
	}
	if _, herr := c.server.deleteSession(nil, r); herr != nil {
		return fmt.Errorf("delete session %s: %s", sessionID, herr.Error())
	}
	return nil
}

// Compile-time interface assertions — both ports must be satisfied by
// the same struct so a single instance can drive WorkerProject.Service
// AND SpawnerConfig.Client.
var (
	_ runtimehelix.ProjectService = (*inProcHelixClient)(nil)
	_ runtimehelix.SpawnerClient  = (*inProcHelixClient)(nil)
)
