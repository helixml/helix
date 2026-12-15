package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helixml/helix/api/pkg/org/application/nodes"
	"github.com/helixml/helix/api/pkg/org/application/publishing"
	"github.com/helixml/helix/api/pkg/org/application/workersecrets"
	"github.com/helixml/helix/api/pkg/org/domain/asset"
	"github.com/helixml/helix/api/pkg/org/domain/orgchart"
	"github.com/helixml/helix/api/pkg/org/domain/store"
	"github.com/helixml/helix/api/pkg/org/domain/tool"
	orggorm "github.com/helixml/helix/api/pkg/org/infrastructure/persistence/gorm"
	"github.com/helixml/helix/api/pkg/org/interfaces/mcptools"
	orgapi "github.com/helixml/helix/api/pkg/org/interfaces/server/api"
	"github.com/helixml/helix/api/pkg/types"
)

type failingAgentUpdater struct{}

func (failingAgentUpdater) UpdateAgent(context.Context, string, orgapi.AgentConfigPatch, *string, *string) error {
	return errors.New("agent update failed")
}

type interleavingFailingAgentUpdater struct {
	nodes store.Nodes
}

type countingNodeStore struct {
	store.Nodes
	updates int
}

func (s *countingNodeStore) Update(ctx context.Context, bot orgchart.Node) error {
	s.updates++
	return s.Nodes.Update(ctx, bot)
}

func (u interleavingFailingAgentUpdater) UpdateAgent(ctx context.Context, _ string, _ orgapi.AgentConfigPatch, _ *string, _ *string) error {
	bot, err := u.nodes.Get(ctx, "org-test", "b-agent")
	if err != nil {
		return err
	}
	if err := u.nodes.Update(ctx, bot.WithTools([]tool.Name{mcptools.ChatName})); err != nil {
		return err
	}
	return errors.New("agent update failed")
}

type recordingAgentPort struct {
	profile orgapi.AgentProfile
	patch   orgapi.AgentConfigPatch
}

type partialAgentReader struct{}

func (partialAgentReader) ReadAgent(_ context.Context, appID string) (orgapi.AgentProfile, error) {
	if appID == "app-invalid" {
		return orgapi.AgentProfile{}, fmt.Errorf("%w: linked App must contain exactly one assistant", orgapi.ErrInvalidAgentProfile)
	}
	return orgapi.AgentProfile{Name: "Canonical valid", Instructions: "Valid instructions"}, nil
}

type failingAgentReader struct{}

func (failingAgentReader) ReadAgent(context.Context, string) (orgapi.AgentProfile, error) {
	return orgapi.AgentProfile{}, errors.New("database unavailable")
}

func (p *recordingAgentPort) ReadAgent(context.Context, string) (orgapi.AgentProfile, error) {
	return p.profile, nil
}

func (p *recordingAgentPort) UpdateAgent(_ context.Context, _ string, patch orgapi.AgentConfigPatch, name, instructions *string) error {
	p.patch = patch
	if name != nil {
		p.profile.Name = *name
	}
	if instructions != nil {
		p.profile.Instructions = *instructions
	}
	if patch.CodeAgentRuntime != nil {
		p.profile.CodeAgentRuntime = *patch.CodeAgentRuntime
	}
	if patch.Model != nil {
		p.profile.Model = *patch.Model
	}
	return nil
}

func TestRESTBotResourceUsesBotDetail(t *testing.T) {
	deps, st, _ := newDeps(t)
	ctx := context.Background()
	bot, err := orgchart.NewNode("b-agent", "stale", nil, time.Now().UTC(), "org-test")
	if err != nil {
		t.Fatal(err)
	}
	bot = bot.WithAgentID("app-agent")
	if err := st.Nodes.Create(ctx, bot); err != nil {
		t.Fatal(err)
	}
	port := &recordingAgentPort{profile: orgapi.AgentProfile{
		Name:             "Canonical",
		Instructions:     "Canonical instructions",
		CodeAgentRuntime: types.CodeAgentRuntimeCodexCLI,
		Model:            "gpt-5",
	}}
	deps.AgentReader = port
	deps.AgentUpdater = port
	handler := orgapi.Handler(deps)

	rec := do(t, handler, http.MethodGet, "/bots/b-agent", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get status = %d; body=%s", rec.Code, rec.Body)
	}
	var got orgapi.BotDetailDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Bot.Name != "Canonical" || got.Bot.Content != "Canonical instructions" ||
		got.Bot.CodeAgentRuntime != types.CodeAgentRuntimeCodexCLI || got.Bot.Model != "gpt-5" {
		t.Fatalf("bot detail = %#v", got)
	}

	runtime := types.CodeAgentRuntimeClaudeCode
	model := "opus"
	rec = do(t, handler, http.MethodPatch, "/bots/b-agent", orgapi.UpdateBotRequest{
		CodeAgentRuntime: &runtime,
		Model:            &model,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch status = %d; body=%s", rec.Code, rec.Body)
	}
	if port.patch.CodeAgentRuntime == nil || *port.patch.CodeAgentRuntime != runtime ||
		port.patch.Model == nil || *port.patch.Model != model {
		t.Fatalf("flat patch = %#v", port.patch)
	}
}

func TestRESTBotListKeepsOtherBotsWhenOneLinkedAppIsInvalid(t *testing.T) {
	deps, st, _ := newDeps(t)
	ctx := context.Background()
	for _, fixture := range []struct {
		id, appID, content string
	}{
		{id: "b-invalid", appID: "app-invalid", content: "Bot fallback"},
		{id: "b-valid", appID: "app-valid", content: "Stale"},
	} {
		bot, err := orgchart.NewNode(orgchart.NodeID(fixture.id), fixture.content, nil, time.Now().UTC(), "org-test")
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Nodes.Create(ctx, bot.WithAgentID(fixture.appID)); err != nil {
			t.Fatal(err)
		}
	}
	deps.AgentReader = partialAgentReader{}

	rec := do(t, orgapi.Handler(deps), http.MethodGet, "/bots", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d; body=%s", rec.Code, rec.Body)
	}
	var got []orgapi.BotDTO
	decode(t, rec, &got)
	if len(got) != 2 {
		t.Fatalf("agents = %+v", got)
	}
	byID := map[string]orgapi.BotDTO{got[0].ID: got[0], got[1].ID: got[1]}
	if byID["b-invalid"].Content != "Bot fallback" {
		t.Fatalf("invalid fallback = %+v", byID["b-invalid"])
	}
	if byID["b-valid"].Name != "Canonical valid" || byID["b-valid"].Content != "Valid instructions" {
		t.Fatalf("valid canonical profile = %+v", byID["b-valid"])
	}
}

func TestRESTBotListFallsBackOnOperationalAppReadFailure(t *testing.T) {
	deps, st, _ := newDeps(t)
	ctx := context.Background()
	bot, err := orgchart.NewNode("b-agent", "Fallback", nil, time.Now().UTC(), "org-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Nodes.Create(ctx, bot.WithAgentID("app-agent")); err != nil {
		t.Fatal(err)
	}
	deps.AgentReader = failingAgentReader{}

	rec := do(t, orgapi.Handler(deps), http.MethodGet, "/bots", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200; body=%s", rec.Code, rec.Body)
	}
	var got []orgapi.BotDTO
	decode(t, rec, &got)
	if len(got) != 1 || got[0].ID != "b-agent" || got[0].Content != "Fallback" {
		t.Fatalf("Bot-owned fallback = %+v", got)
	}
}

// An unreadable legacy App must not blank out the execution config: the
// Bot owns it, so list and detail both have to serve the Bot's own
// CodeAgentConfig rather than empty runtime/model fields.
func TestRESTBotServesBotOwnedExecutionConfigWhenAppReadFails(t *testing.T) {
	deps, st, _ := newDeps(t)
	ctx := context.Background()
	bot, err := orgchart.NewNode("b-agent", "Fallback", nil, time.Now().UTC(), "org-test")
	if err != nil {
		t.Fatal(err)
	}
	bot = bot.WithAgentID("app-agent").WithCodeAgentConfig(&types.CodeAgentExecutionConfig{
		Runtime:         types.CodeAgentRuntimeCodexCLI,
		CredentialType:  types.CodeAgentCredentialTypeSubscription,
		Model:           "gpt-6-sol",
		ReasoningEffort: "high",
		ServiceTier:     "fast",
	})
	if err := st.Nodes.Create(ctx, bot); err != nil {
		t.Fatal(err)
	}
	deps.AgentReader = failingAgentReader{}
	handler := orgapi.Handler(deps)

	assertConfig := func(t *testing.T, what string, dto orgapi.BotDTO) {
		t.Helper()
		if dto.CodeAgentRuntime != types.CodeAgentRuntimeCodexCLI ||
			dto.CodeAgentCredentialType != types.CodeAgentCredentialTypeSubscription ||
			dto.Provider != "" || dto.Model != "gpt-6-sol" || dto.ReasoningEffort != "high" {
			t.Fatalf("%s Bot-owned execution config = %+v", what, dto)
		}
	}

	rec := do(t, handler, http.MethodGet, "/bots", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200; body=%s", rec.Code, rec.Body)
	}
	var list []orgapi.BotDTO
	decode(t, rec, &list)
	if len(list) != 1 {
		t.Fatalf("bots = %+v", list)
	}
	assertConfig(t, "list", list[0])

	// getBot used to 500 on the same failure the list tolerated.
	rec = do(t, handler, http.MethodGet, "/bots/b-agent", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail status = %d, want 200; body=%s", rec.Code, rec.Body)
	}
	var detail orgapi.BotDetailDTO
	decode(t, rec, &detail)
	assertConfig(t, "detail", detail.Bot)
	if detail.Bot.CodeAgentConfig == nil ||
		detail.Bot.CodeAgentConfig.ServiceTier != "fast" {
		t.Fatalf("detail complete execution config = %+v", detail.Bot.CodeAgentConfig)
	}
}

func TestRESTUpdateAgentRollbackPreservesConcurrentBotMutation(t *testing.T) {
	deps, st, _ := newDeps(t)
	ctx := context.Background()
	bot, err := orgchart.NewNode("b-agent", "old content", []tool.Name{mcptools.ManagersName}, time.Now().UTC(), "org-test")
	if err != nil {
		t.Fatal(err)
	}
	bot = bot.WithAgentID("app-agent").WithName("Old name")
	if err := st.Nodes.Create(ctx, bot); err != nil {
		t.Fatal(err)
	}
	deps.AgentUpdater = interleavingFailingAgentUpdater{nodes: st.Nodes}
	name := "New name"

	rec := do(t, orgapi.Handler(deps), http.MethodPatch, "/bots/b-agent", orgapi.UpdateBotRequest{Name: &name})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body)
	}
	got, err := st.Nodes.Get(ctx, "org-test", "b-agent")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Old name" {
		t.Fatalf("name = %q, want rolled back value", got.Name)
	}
	if !sameNames(got.Tools, []tool.Name{mcptools.ChatName}) {
		t.Fatalf("concurrent tools mutation was overwritten: %v", got.Tools)
	}
}

func TestRESTUpdateBotConfigFailureDoesNotWriteBot(t *testing.T) {
	deps, st, _ := newDeps(t)
	ctx := context.Background()
	bot, err := orgchart.NewNode("b-agent", "content", nil, time.Now().UTC(), "org-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Nodes.Create(ctx, bot.WithAgentID("app-agent")); err != nil {
		t.Fatal(err)
	}
	countingStore := &countingNodeStore{Nodes: st.Nodes}
	deps.Nodes = nodes.New(nodes.Deps{Nodes: countingStore})
	deps.AgentUpdater = failingAgentUpdater{}
	model := "new-model"

	rec := do(t, orgapi.Handler(deps), http.MethodPatch, "/bots/b-agent", orgapi.UpdateBotRequest{Model: &model})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body)
	}
	if countingStore.updates != 0 {
		t.Fatalf("Bot store updates = %d, want 0", countingStore.updates)
	}
}

func injectMCPPublishing(cfg *mcptools.Config) {
	deps := publishing.Deps{
		Triggers: cfg.Store.Triggers,
		Events:   cfg.Store.Events,
		Now:      cfg.Now,
		NewID:    cfg.NewID,
	}
	if cfg.Dispatcher != nil {
		deps.Router = cfg.Dispatcher
	}
	if cfg.Hub != nil {
		deps.Hub = cfg.Hub
	}
	cfg.Publishing = publishing.New(deps)
}

func TestRESTUpdateAgentRollsBackOrgProfile(t *testing.T) {
	deps, st, _ := newDeps(t)
	ctx := context.Background()
	bot, err := orgchart.NewNode("b-agent", "old content", []tool.Name{mcptools.ManagersName}, time.Now().UTC(), "org-test")
	if err != nil {
		t.Fatal(err)
	}
	bot = bot.WithAgentID("app-agent").
		WithName("Old name").
		WithProjectIDs([]string{"prj-old"}).
		WithPreserveContext(true)
	if err := st.Nodes.Create(ctx, bot); err != nil {
		t.Fatal(err)
	}
	deps.AgentUpdater = failingAgentUpdater{}
	name := "New name"
	content := "new content"
	preserve := false
	rec := do(t, orgapi.Handler(deps), http.MethodPatch, "/bots/b-agent", orgapi.UpdateBotRequest{
		Name:            &name,
		Content:         &content,
		Tools:           []string{mcptools.ChatName},
		ProjectIDs:      []string{"prj-new"},
		PreserveContext: &preserve,
	})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", rec.Code, rec.Body)
	}
	got, err := st.Nodes.Get(ctx, "org-test", "b-agent")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != bot.Name || got.Content != bot.Content || got.PreserveContext != bot.PreserveContext {
		t.Fatalf("profile was not rolled back: %#v", got)
	}
	if !sameNames(got.Tools, bot.Tools) || len(got.ProjectIDs) != 1 || got.ProjectIDs[0] != "prj-old" {
		t.Fatalf("profile collections were not rolled back: %#v", got)
	}
}

func TestRESTUpdateLinkedAgentRequiresUpdaterBeforeMutation(t *testing.T) {
	deps, st, _ := newDeps(t)
	ctx := context.Background()
	bot, err := orgchart.NewNode("b-agent", "old content", nil, time.Now().UTC(), "org-test")
	if err != nil {
		t.Fatal(err)
	}
	bot = bot.WithAgentID("app-agent").WithName("Old name")
	if err := st.Nodes.Create(ctx, bot); err != nil {
		t.Fatal(err)
	}
	name := "New name"
	content := "new content"

	rec := do(t, orgapi.Handler(deps), http.MethodPatch, "/bots/b-agent", orgapi.UpdateBotRequest{
		Name:    &name,
		Content: &content,
	})

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body)
	}
	got, err := st.Nodes.Get(ctx, "org-test", "b-agent")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != bot.Name || got.Content != bot.Content {
		t.Fatalf("missing updater mutated bot: %#v", got)
	}
}

// mcpRegistry builds a tools registry over a fresh store with the given
// deterministic clock/id, for driving MCP tools in parity tests.
func mcpRegistry(t *testing.T, st *store.Store, clock func() time.Time, newID func() string) *mcptools.Registry {
	t.Helper()
	deps := mcptools.DefaultDeps(st)
	deps.AgentCreator = fakeAgentCreator{}
	deps.Now = clock
	deps.NewID = newID
	injectMCPPublishing(&deps)
	reg := mcptools.NewRegistry()
	if err := mcptools.RegisterBuiltins(reg, deps.Build()); err != nil {
		t.Fatalf("register builtins: %v", err)
	}
	return reg
}

// ownerCaller is the tool.Caller a parity test acts as. The MCP server
// builds the equivalent adapter at the boundary.
func ownerCaller(t *testing.T) tool.Caller {
	t.Helper()
	return mcpCaller{id: "b-owner", orgID: "org-test", admin: true}
}

type mcpCaller struct {
	id, orgID string
	admin     bool
}

func (c mcpCaller) ID() string                  { return c.id }
func (c mcpCaller) OrganizationID() string      { return c.orgID }
func (c mcpCaller) CanManageOrganization() bool { return c.admin }

func sameNames(a, b []tool.Name) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestRESTCreateBot_EmptyToolsGetsDefaultWorkerSet pins the default granted
// during the in-browser demo of helixml/helix#2546: the chart UI's "New
// Bot" dialog may post an empty additions list. The REST handler unions
// DefaultBotTools the same way the MCP create_bot tool does.
func TestRESTCreateBot_EmptyToolsGetsDefaultWorkerSet(t *testing.T) {
	deps, st, _ := newDeps(t)
	h := orgapi.Handler(deps)

	rec := do(t, h, "POST", "/bots", orgapi.CreateBotRequest{
		ID:      "b-qa-engineer",
		Content: "# QA Engineer",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status: got %d, want 201; body=%s", rec.Code, rec.Body)
	}
	var out orgapi.CreateBotResponse
	decode(t, rec, &out)
	if out.ID != "b-qa-engineer" {
		t.Fatalf("created id = %q, want b-qa-engineer", out.ID)
	}

	bot, err := st.Nodes.Get(context.Background(), "org-test", "b-qa-engineer")
	if err != nil {
		t.Fatalf("get created bot: %v", err)
	}
	got := make(map[tool.Name]bool, len(bot.Tools))
	for _, name := range bot.Tools {
		got[name] = true
	}
	for _, name := range mcptools.DefaultBotTools() {
		if !got[name] {
			t.Errorf("default tool %q missing from REST-created bot; got: %v", name, bot.Tools)
		}
	}
}

func TestRESTCreateBot_MemberCannotGrantManagerTools(t *testing.T) {
	deps, st, _ := newDeps(t)
	h := orgapi.Handler(deps)

	standard := doAsRole(t, h, http.MethodPost, "/bots", orgapi.CreateBotRequest{
		ID:      "b-member-worker",
		Content: "# Worker",
	}, types.OrganizationRoleMember, false)
	if standard.Code != http.StatusCreated {
		t.Fatalf("standard create status = %d, want 201; body=%s", standard.Code, standard.Body)
	}

	for _, request := range []orgapi.CreateBotRequest{
		{ID: "b-owner", Content: "# Owner", Owner: true},
		{ID: "b-custom", Content: "# Custom", Tools: []string{string(mcptools.CreateBotName)}},
	} {
		rec := doAsRole(t, h, http.MethodPost, "/bots", request, types.OrganizationRoleMember, false)
		if rec.Code != http.StatusForbidden {
			t.Errorf("request %+v status = %d, want 403; body=%s", request, rec.Code, rec.Body)
		}
		if _, err := st.Nodes.Get(context.Background(), "org-test", orgchart.NodeID(request.ID)); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("rejected create %s left a bot row: %v", request.ID, err)
		}
	}
}

func TestRESTUpdateBot_MemberCannotGrantManagerTools(t *testing.T) {
	deps, st, _ := newDeps(t)
	ctx := context.Background()
	seedLinkedBot(t, st, ctx, "b-member-worker", "app-member-worker")
	// The member may edit both bots' agents; the tool-grant ceiling must
	// still refuse them.
	deps.AgentEditAuthorizer = fakeAgentEditAuthorizer{allowed: map[string]bool{"app-member-worker": true, "app-manager": true}}
	deps.AgentUpdater = &recordingAgentPort{}
	h := orgapi.Handler(deps)

	updatedContent := "# Updated worker"
	contentOnly := doAsRole(t, h, http.MethodPatch, "/bots/b-member-worker", orgapi.UpdateBotRequest{
		Content: &updatedContent,
	}, types.OrganizationRoleMember, false)
	if contentOnly.Code != http.StatusOK {
		t.Fatalf("content-only update status = %d, want 200; body=%s", contentOnly.Code, contentOnly.Body)
	}

	rec := doAsRole(t, h, http.MethodPatch, "/bots/b-member-worker", orgapi.UpdateBotRequest{
		Tools: []string{string(mcptools.ChatName), string(mcptools.CreateBotName)},
	}, types.OrganizationRoleMember, false)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("privileged tools update status = %d, want 403; body=%s", rec.Code, rec.Body)
	}
	bot, err := st.Nodes.Get(ctx, "org-test", "b-member-worker")
	if err != nil {
		t.Fatal(err)
	}
	if bot.Content != updatedContent {
		t.Fatalf("content = %q, want prior successful update %q", bot.Content, updatedContent)
	}
	for _, name := range bot.Tools {
		if name == mcptools.CreateBotName {
			t.Fatal("rejected manager tool was persisted")
		}
	}

	seedLinkedBot(t, st, ctx, "b-manager", "app-manager")
	managerTools := mcptools.OwnerBotTools()
	if _, err := deps.Nodes.Update(ctx, "org-test", "b-manager", nodes.UpdateParams{Tools: &managerTools, Grantor: nodes.Grantor{Admin: true}}); err != nil {
		t.Fatalf("seed manager tools: %v", err)
	}
	defaultsOnly := make([]string, 0, len(mcptools.DefaultBotTools()))
	for _, name := range mcptools.DefaultBotTools() {
		defaultsOnly = append(defaultsOnly, string(name))
	}
	downgrade := doAsRole(t, h, http.MethodPatch, "/bots/b-manager", orgapi.UpdateBotRequest{
		Tools: defaultsOnly,
	}, types.OrganizationRoleMember, false)
	if downgrade.Code != http.StatusForbidden {
		t.Fatalf("manager downgrade status = %d, want 403; body=%s", downgrade.Code, downgrade.Body)
	}
	manager, err := st.Nodes.Get(ctx, "org-test", "b-manager")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(manager.Tools, mcptools.CreateBotName) {
		t.Fatal("rejected downgrade stripped manager tools")
	}
}

// TestRESTCreateBot_UnionWithCallerTools pins the union semantics for the
// REST path — caller-supplied tools are preserved alongside the worker set,
// deduped.
func TestRESTCreateBot_UnionWithCallerTools(t *testing.T) {
	deps, st, _ := newDeps(t)
	h := orgapi.Handler(deps)

	rec := do(t, h, "POST", "/bots", orgapi.CreateBotRequest{
		ID:      "b-mixed",
		Content: "# Mixed",
		Tools:   []string{"chat", "managers", "attach_worker"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status: got %d, want 201; body=%s", rec.Code, rec.Body)
	}

	bot, err := st.Nodes.Get(context.Background(), "org-test", "b-mixed")
	if err != nil {
		t.Fatalf("get created bot: %v", err)
	}
	// managers (also in the baseline) must appear exactly once.
	var managersCount int
	got := make(map[tool.Name]bool, len(bot.Tools))
	for _, n := range bot.Tools {
		got[n] = true
		if n == mcptools.ManagersName {
			managersCount++
		}
	}
	if managersCount != 1 {
		t.Errorf("managers should appear exactly once after dedup; got %d in %v", managersCount, bot.Tools)
	}
	for _, name := range []tool.Name{"chat", "attach_worker"} {
		if !got[name] {
			t.Errorf("caller tool %q missing; got: %v", name, bot.Tools)
		}
	}
	for _, name := range mcptools.DefaultBotTools() {
		if !got[name] {
			t.Errorf("default tool %q missing from union; got: %v", name, bot.Tools)
		}
	}
}

// TestCreateBotParity_RESTvsMCP: the REST POST /bots handler and the MCP
// create_bot tool both go through lifecycle.Create, so both must produce
// identical bot rows — same content, same default-unioned tools.
func TestCreateBotParity_RESTvsMCP(t *testing.T) {
	clock := func() time.Time { return time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC) }
	newID := func() string { return "fixed" }

	restDeps, restStore, _ := newDepsClock(t, clock, newID)
	h := orgapi.Handler(restDeps)
	rec := do(t, h, "POST", "/bots", orgapi.CreateBotRequest{
		ID:      "b-qa",
		Content: "# QA",
		Tools:   []string{"chat", "attach_worker"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("REST create bot: %d body=%s", rec.Code, rec.Body)
	}

	mcpStore := orggorm.GetOrgTestDB(t)
	seedCaller(t, mcpStore, "b-owner", mcptools.OwnerBotTools())
	reg := mcpRegistry(t, mcpStore, clock, newID)
	createBot, _ := reg.Get(mcptools.CreateBotName)
	args, _ := json.Marshal(map[string]any{
		"id":       "b-qa",
		"content":  "# QA",
		"tools":    []string{"chat", "attach_worker"},
		"triggers": []string{},
	})
	if _, err := createBot.Invoke(context.Background(), tool.Invocation{Caller: ownerCaller(t), Args: args}); err != nil {
		t.Fatalf("MCP create_bot: %v", err)
	}

	restBot, err := restStore.Nodes.Get(context.Background(), "org-test", "b-qa")
	if err != nil {
		t.Fatalf("REST bot get: %v", err)
	}
	mcpBot, err := mcpStore.Nodes.Get(context.Background(), "org-test", "b-qa")
	if err != nil {
		t.Fatalf("MCP bot get: %v", err)
	}
	if restBot.Content != mcpBot.Content {
		t.Errorf("Content differs: REST=%q MCP=%q", restBot.Content, mcpBot.Content)
	}
	if !sameNames(restBot.Tools, mcpBot.Tools) {
		t.Errorf("Tools differ: REST=%v MCP=%v", restBot.Tools, mcpBot.Tools)
	}
}

// seedCaller persists the Bot an MCP test acts as, holding tools.
func seedCaller(t *testing.T, st *store.Store, id string, tools []tool.Name) {
	t.Helper()
	b, err := orgchart.NewNode(orgchart.NodeID(id), "# "+id, tools, time.Now().UTC(), "org-test")
	if err != nil {
		t.Fatalf("NewNode %s: %v", id, err)
	}
	if err := st.Nodes.Create(context.Background(), b); err != nil {
		t.Fatalf("create caller %s: %v", id, err)
	}
}

// TestToolGrantCeilingParity_RESTvsMCP: REST and MCP enforce the one
// tool-grant rule (nodes.AuthorizeTools) for the same inputs. A principal
// without authority over an organization-management tool cannot grant it
// on either surface; an owner (REST) or a Bot holding it (MCP) can.
func TestToolGrantCeilingParity_RESTvsMCP(t *testing.T) {
	ctx := context.Background()
	privileged := []string{string(mcptools.DeleteBotName)}

	restDeps, restStore, _ := newDeps(t)
	h := orgapi.Handler(restDeps)
	mcpStore := orggorm.GetOrgTestDB(t)
	// The MCP caller can create bots and grant tools, but does not hold
	// delete_bot — the same position a REST org member is in.
	seedCaller(t, mcpStore, "b-lead", mcptools.MergeDefaultBotTools([]tool.Name{mcptools.CreateBotName, mcptools.AttachToolName}))
	seedCaller(t, mcpStore, "b-cos", mcptools.OwnerBotTools())
	seedCaller(t, mcpStore, "b-worker", mcptools.DefaultBotTools())
	reg := mcpRegistry(t, mcpStore, time.Now, func() string { return "fixed" })
	createBot, _ := reg.Get(mcptools.CreateBotName)
	attachTool, _ := reg.Get(mcptools.AttachToolName)
	invoke := func(tl tool.Tool, caller string, admin bool, args map[string]any) error {
		raw, _ := json.Marshal(args)
		_, err := tl.Invoke(ctx, tool.Invocation{Caller: mcpCaller{id: caller, orgID: "org-test", admin: admin}, Args: raw})
		return err
	}

	// create with an organization-management tool.
	rec := doAsRole(t, h, http.MethodPost, "/bots", orgapi.CreateBotRequest{ID: "b-new", Content: "# New", Tools: privileged}, types.OrganizationRoleMember, false)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("REST member create status = %d, want 403; body=%s", rec.Code, rec.Body)
	}
	err := invoke(createBot, "b-lead", false, map[string]any{"id": "b-new", "content": "# New", "tools": privileged, "triggers": []string{}})
	if !errors.Is(err, nodes.ErrToolGrantForbidden) {
		t.Fatalf("MCP create_bot by b-lead err = %v, want ErrToolGrantForbidden", err)
	}
	for name, st := range map[string]*store.Store{"REST": restStore, "MCP": mcpStore} {
		if _, err := st.Nodes.Get(ctx, "org-test", "b-new"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s refused create left a bot row: %v", name, err)
		}
	}

	// grant to an existing bot — including the caller itself.
	seedBot(t, restStore, ctx, "b-worker", "# Worker")
	rec = doAsRole(t, h, http.MethodPatch, "/bots/b-worker", orgapi.UpdateBotRequest{Tools: privileged}, types.OrganizationRoleMember, false)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("REST member update status = %d, want 403; body=%s", rec.Code, rec.Body)
	}
	for _, target := range []string{"b-worker", "b-lead"} {
		err = invoke(attachTool, "b-lead", false, map[string]any{"botId": target, "tools": privileged})
		if !errors.Is(err, nodes.ErrToolGrantForbidden) {
			t.Fatalf("MCP attach_tool to %s err = %v, want ErrToolGrantForbidden", target, err)
		}
		bot, _ := mcpStore.Nodes.Get(ctx, "org-test", orgchart.NodeID(target))
		if slices.Contains(bot.Tools, mcptools.DeleteBotName) {
			t.Fatalf("refused attach_tool persisted delete_bot on %s", target)
		}
	}

	// Within authority both surfaces succeed: an owner over REST, a Bot
	// holding the tool over MCP (the Chief of Staff onboarding path).
	rec = doAsRole(t, h, http.MethodPost, "/bots", orgapi.CreateBotRequest{ID: "b-new", Content: "# New", Tools: privileged}, types.OrganizationRoleOwner, false)
	if rec.Code != http.StatusCreated {
		t.Fatalf("REST owner create status = %d, want 201; body=%s", rec.Code, rec.Body)
	}
	if err := invoke(createBot, "b-cos", true, map[string]any{"id": "b-new", "content": "# New", "tools": privileged, "triggers": []string{}}); err != nil {
		t.Fatalf("MCP create_bot by b-cos: %v", err)
	}
	if err := invoke(attachTool, "b-cos", true, map[string]any{"botId": "b-worker", "tools": []string{string(mcptools.AttachToolName)}}); err != nil {
		t.Fatalf("MCP attach_tool of a held tool: %v", err)
	}
	restBot, _ := restStore.Nodes.Get(ctx, "org-test", "b-new")
	mcpBot, _ := mcpStore.Nodes.Get(ctx, "org-test", "b-new")
	if !sameNames(restBot.Tools, mcpBot.Tools) {
		t.Errorf("Tools differ: REST=%v MCP=%v", restBot.Tools, mcpBot.Tools)
	}
}

// TestSetBotContentParity_RESTvsMCP: REST PATCH /bots/{id} and MCP
// set_bot_content both go through the bots service — both leave the bot's
// content in the same state, preserving tools.
func TestSetBotContentParity_RESTvsMCP(t *testing.T) {
	clock := func() time.Time { return time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC) }
	newID := func() string { return "fixed" }
	ctx := context.Background()

	restDeps, restStore, _ := newDepsClock(t, clock, newID)
	seedBot(t, restStore, ctx, "b-eng", "# Eng v1")
	h := orgapi.Handler(restDeps)
	newContent := "rewritten content"
	rec := do(t, h, "PATCH", "/bots/b-eng", orgapi.UpdateBotRequest{Content: &newContent})
	if rec.Code != http.StatusOK {
		t.Fatalf("REST update bot: %d body=%s", rec.Code, rec.Body)
	}

	mcpStore := orggorm.GetOrgTestDB(t)
	seedBot(t, mcpStore, ctx, "b-eng", "# Eng v1")
	reg := mcpRegistry(t, mcpStore, clock, newID)
	setContent, _ := reg.Get(mcptools.SetBotContentName)
	args, _ := json.Marshal(map[string]any{"botId": "b-eng", "content": "rewritten content"})
	if _, err := setContent.Invoke(ctx, tool.Invocation{Caller: ownerCaller(t), Args: args}); err != nil {
		t.Fatalf("MCP set_bot_content: %v", err)
	}

	restBot, _ := restStore.Nodes.Get(ctx, "org-test", "b-eng")
	mcpBot, _ := mcpStore.Nodes.Get(ctx, "org-test", "b-eng")
	if restBot.Content != mcpBot.Content {
		t.Errorf("content differs: REST=%q MCP=%q", restBot.Content, mcpBot.Content)
	}
	if restBot.Content != "rewritten content" {
		t.Errorf("content not applied: %q", restBot.Content)
	}
}

// TestRESTCreateBot_RejectsUnknownTool: a tool name the registry does not
// know must fail the create rather than being merged into the baseline
// and stored. A stored dead name is silently ignored at invoke time, so
// a typo would leave the operator with a Bot missing a capability they
// believe it has.
func TestRESTCreateBot_RejectsUnknownTool(t *testing.T) {
	deps, st, _ := newDeps(t)

	rec := do(t, orgapi.Handler(deps), http.MethodPost, "/bots", orgapi.CreateBotRequest{
		ID:      "b-typo",
		Content: "# Typo",
		Tools:   []string{mcptools.ChatName, "not_a_real_tool_abc"},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "not_a_real_tool_abc") {
		t.Errorf("error should name the offending tool; body=%s", rec.Body)
	}
	if _, err := st.Nodes.Get(context.Background(), "org-test", "b-typo"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("rejected create left a bot row: %v", err)
	}
}

// TestRESTUpdateBot_RejectsUnknownTool: the same guard on the patch path.
func TestRESTUpdateBot_RejectsUnknownTool(t *testing.T) {
	deps, st, _ := newDeps(t)
	ctx := context.Background()
	bot, err := orgchart.NewNode("b-eng", "# Eng", []tool.Name{mcptools.ChatName}, time.Now().UTC(), "org-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Nodes.Create(ctx, bot); err != nil {
		t.Fatal(err)
	}

	rec := do(t, orgapi.Handler(deps), http.MethodPatch, "/bots/b-eng", orgapi.UpdateBotRequest{
		Tools: []string{mcptools.ChatName, "totally_fake_tool_xyz"},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "totally_fake_tool_xyz") {
		t.Errorf("error should name the offending tool; body=%s", rec.Body)
	}
	got, err := st.Nodes.Get(ctx, "org-test", "b-eng")
	if err != nil {
		t.Fatal(err)
	}
	if !sameNames(got.Tools, []tool.Name{mcptools.ChatName}) {
		t.Fatalf("rejected patch mutated the row: %v", got.Tools)
	}
}

func seedLinkedBot(t *testing.T, st *store.Store, ctx context.Context, id, appID string) {
	t.Helper()
	b, err := orgchart.NewNode(orgchart.NodeID(id), "# Worker", nil, time.Now().UTC(), "org-test")
	if err != nil {
		t.Fatalf("NewNode %s: %v", id, err)
	}
	if err := st.Nodes.Create(ctx, b.WithAgentID(appID)); err != nil {
		t.Fatalf("create bot %s: %v", id, err)
	}
}

// A member may reconfigure, re-home or delete a bot only when they can edit
// that bot's agent app — the rule trigger attachments already follow. A
// project_ids / sandbox / instance-profile patch is not a canonical agent
// edit, so without this check it skipped authorization entirely.
func TestRESTBotMutationsRequireAgentEditForMembers(t *testing.T) {
	deps, st, _ := newDeps(t)
	ctx := context.Background()
	seedLinkedBot(t, st, ctx, "w-mine", "app-mine")
	seedLinkedBot(t, st, ctx, "w-theirs", "app-theirs")
	seedLinkedBot(t, st, ctx, "w-manager", "app-manager")
	seedLinkedBot(t, st, ctx, "w-their-manager", "app-their-manager")
	deps.AgentEditAuthorizer = fakeAgentEditAuthorizer{allowed: map[string]bool{"app-mine": true, "app-manager": true}}
	h := orgapi.Handler(deps)

	patch := orgapi.UpdateBotRequest{ProjectIDs: []string{"prj_secret"}}
	if rec := doAsRole(t, h, http.MethodPatch, "/bots/w-theirs", patch, types.OrganizationRoleMember, false); rec.Code != http.StatusForbidden {
		t.Fatalf("member patch of another's bot: status=%d body=%s", rec.Code, rec.Body)
	}
	theirs, err := st.Nodes.Get(ctx, "org-test", "w-theirs")
	if err != nil {
		t.Fatal(err)
	}
	if len(theirs.ProjectIDs) != 0 {
		t.Fatalf("rejected patch was persisted: project_ids=%v", theirs.ProjectIDs)
	}
	if rec := doAsRole(t, h, http.MethodPatch, "/bots/w-mine", patch, types.OrganizationRoleMember, false); rec.Code != http.StatusOK {
		t.Fatalf("member patch of editable bot: status=%d body=%s", rec.Code, rec.Body)
	}
	if rec := doAsRole(t, h, http.MethodPatch, "/bots/w-theirs", patch, types.OrganizationRoleOwner, false); rec.Code != http.StatusOK {
		t.Fatalf("owner patch: status=%d body=%s", rec.Code, rec.Body)
	}

	parent := map[string]any{"parent_id": "w-manager"}
	if rec := doAsRole(t, h, http.MethodPost, "/bots/w-theirs/parents", parent, types.OrganizationRoleMember, false); rec.Code != http.StatusForbidden {
		t.Fatalf("member re-homing another's bot: status=%d body=%s", rec.Code, rec.Body)
	}
	// Both ends of a reporting line are edits: the manager gains a report.
	if rec := doAsRole(t, h, http.MethodPost, "/bots/w-mine/parents", map[string]any{"parent_id": "w-their-manager"}, types.OrganizationRoleMember, false); rec.Code != http.StatusForbidden {
		t.Fatalf("member reporting own bot to another's manager: status=%d body=%s", rec.Code, rec.Body)
	}
	if rec := doAsRole(t, h, http.MethodPost, "/bots", orgapi.CreateBotRequest{ID: "w-new", Content: "# New", ParentID: "w-their-manager"}, types.OrganizationRoleMember, false); rec.Code != http.StatusForbidden {
		t.Fatalf("member creating a report for another's manager: status=%d body=%s", rec.Code, rec.Body)
	}
	if _, err := st.Nodes.Get(ctx, "org-test", "w-new"); err == nil {
		t.Fatal("rejected create persisted the bot")
	}
	if rec := doAsRole(t, h, http.MethodPost, "/bots/w-mine/parents", parent, types.OrganizationRoleMember, false); rec.Code != http.StatusNoContent {
		t.Fatalf("member re-homing editable bot: status=%d body=%s", rec.Code, rec.Body)
	}
	if rec := doAsRole(t, h, http.MethodDelete, "/bots/w-theirs/parents/w-manager", nil, types.OrganizationRoleMember, false); rec.Code != http.StatusForbidden {
		t.Fatalf("member removing another's reporting line: status=%d body=%s", rec.Code, rec.Body)
	}
	if rec := doAsRole(t, h, http.MethodDelete, "/bots/w-mine/parents/w-manager", nil, types.OrganizationRoleMember, false); rec.Code != http.StatusNoContent {
		t.Fatalf("member removing own reporting line: status=%d body=%s", rec.Code, rec.Body)
	}

	if rec := doAsRole(t, h, http.MethodDelete, "/bots/w-theirs", nil, types.OrganizationRoleMember, false); rec.Code != http.StatusForbidden {
		t.Fatalf("member delete of another's bot: status=%d body=%s", rec.Code, rec.Body)
	}
	if _, err := st.Nodes.Get(ctx, "org-test", "w-theirs"); err != nil {
		t.Fatalf("rejected delete removed the bot: %v", err)
	}
	if rec := doAsRole(t, h, http.MethodDelete, "/bots/w-mine", nil, types.OrganizationRoleMember, false); rec.Code != http.StatusAccepted {
		t.Fatalf("member delete of editable bot: status=%d body=%s", rec.Code, rec.Body)
	}
	if rec := doAsRole(t, h, http.MethodDelete, "/bots/w-theirs", nil, types.OrganizationRoleOwner, false); rec.Code != http.StatusAccepted {
		t.Fatalf("owner delete: status=%d body=%s", rec.Code, rec.Body)
	}

	// Without an authorizer wired, only owners and admins may.
	deps.AgentEditAuthorizer = nil
	h = orgapi.Handler(deps)
	if rec := doAsRole(t, h, http.MethodPatch, "/bots/w-manager", patch, types.OrganizationRoleMember, false); rec.Code != http.StatusForbidden {
		t.Fatalf("member patch without authorizer: status=%d body=%s", rec.Code, rec.Body)
	}
	if rec := doAsRole(t, h, http.MethodPatch, "/bots/w-manager", patch, types.OrganizationRoleMember, true); rec.Code != http.StatusOK {
		t.Fatalf("platform admin patch: status=%d body=%s", rec.Code, rec.Body)
	}
}

type fakeBotProjectAuthorizer struct {
	allowed map[string]bool // "bot/project"
	calls   []string
}

func (f *fakeBotProjectAuthorizer) AuthorizeBotProject(_ context.Context, _ string, botID orgchart.NodeID, projectID string) error {
	key := string(botID) + "/" + projectID
	f.calls = append(f.calls, key)
	if f.allowed[key] {
		return nil
	}
	return errors.New("hiring user has no access")
}

// A project is added to a bot's allowlist only when the bot's hiring user
// may access it, whoever edits the bot; ids already on the bot are kept
// without re-checking.
func TestRESTUpdateBot_ProjectIDsValidatedAgainstHiringUser(t *testing.T) {
	deps, st, _ := newDeps(t)
	ctx := context.Background()
	b, err := orgchart.NewNode("w-pm", "# PM", nil, time.Now().UTC(), "org-test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Nodes.Create(ctx, b.WithAgentID("app-pm").WithProjectIDs([]string{"prj_old"})); err != nil {
		t.Fatal(err)
	}
	auth := &fakeBotProjectAuthorizer{allowed: map[string]bool{"w-pm/prj_ok": true}}
	deps.BotProjectAuthorizer = auth
	deps.AgentEditAuthorizer = fakeAgentEditAuthorizer{allowed: map[string]bool{"app-pm": true}}
	h := orgapi.Handler(deps)

	for _, role := range []types.OrganizationRole{types.OrganizationRoleOwner, types.OrganizationRoleMember} {
		rec := doAsRole(t, h, http.MethodPatch, "/bots/w-pm", orgapi.UpdateBotRequest{ProjectIDs: []string{"prj_old", "prj_secret"}}, role, false)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s adding inaccessible project: status=%d body=%s", role, rec.Code, rec.Body)
		}
		if !strings.Contains(rec.Body.String(), "prj_secret") || !strings.Contains(rec.Body.String(), "hiring user has no access") {
			t.Fatalf("%s: rejection does not name the project and reason: %s", role, rec.Body)
		}
	}
	got, err := st.Nodes.Get(ctx, "org-test", "w-pm")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.ProjectIDs, []string{"prj_old"}) {
		t.Fatalf("rejected patch changed project_ids: %v", got.ProjectIDs)
	}
	rec := doAsRole(t, h, http.MethodPatch, "/bots/w-pm", orgapi.UpdateBotRequest{ProjectIDs: []string{"prj_old", "prj_ok"}}, types.OrganizationRoleMember, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("accessible project: status=%d body=%s", rec.Code, rec.Body)
	}
	if slices.Contains(auth.calls, "w-pm/prj_old") {
		t.Fatalf("existing project id was re-authorized: %v", auth.calls)
	}
}

// Every per-bot mutation follows the agent-edit rule; chat and activate stay
// open to members because talking to a bot is using it, not changing it.
func TestRESTBotRoutesFollowAgentEditRule(t *testing.T) {
	deps, st, _ := newDeps(t)
	ctx := context.Background()
	seedLinkedBot(t, st, ctx, "w-mine", "app-mine")
	seedLinkedBot(t, st, ctx, "w-theirs", "app-theirs")
	deps.AgentEditAuthorizer = fakeAgentEditAuthorizer{allowed: map[string]bool{"app-mine": true}}
	deps.BotConfigApplier = &fakeBotConfigApplier{}
	deps.BotInstances = &fakeInstances{}
	secrets, err := workersecrets.New(st.WorkerSecretBindings, st.Nodes, liveSourceResolver{}, time.Now, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	deps.WorkerSecrets = secrets
	h := orgapi.Handler(deps)

	routes := []struct{ method, path string }{
		{http.MethodPost, "/bots/%s/stop"},
		{http.MethodPost, "/bots/%s/restart"},
		{http.MethodPost, "/bots/%s/apply-config"},
		{http.MethodPost, "/bots/%s/instances"},
		{http.MethodDelete, "/bots/%s/instances/ses_1"},
		{http.MethodPut, "/bots/%s/secrets/TOKEN"},
		{http.MethodDelete, "/bots/%s/secrets/TOKEN"},
	}
	for _, rt := range routes {
		rec := doAsRole(t, h, rt.method, fmt.Sprintf(rt.path, "w-theirs"), map[string]any{}, types.OrganizationRoleMember, false)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s on another's bot as member: status=%d body=%s", rt.method, rt.path, rec.Code, rec.Body)
		}
		rec = doAsRole(t, h, rt.method, fmt.Sprintf(rt.path, "w-mine"), map[string]any{}, types.OrganizationRoleMember, false)
		if rec.Code == http.StatusForbidden {
			t.Errorf("%s %s on editable bot as member: status=%d body=%s", rt.method, rt.path, rec.Code, rec.Body)
		}
	}
	var created orgapi.AssetDTO
	decode(t, do(t, h, http.MethodPost, "/assets", orgapi.CreateAssetRequest{
		Name: "db-1", Kind: asset.KindServer,
		Server: &orgapi.ServerAssetWriteRequest{Address: "10.0.0.8", Port: 22, User: "ops", AuthType: asset.AuthSSHKey},
	}), &created)
	if rec := doAsRole(t, h, http.MethodPost, "/assets/"+created.ID+"/links", map[string]any{"bot_id": "w-theirs"}, types.OrganizationRoleMember, false); rec.Code != http.StatusForbidden {
		t.Errorf("member linking asset to another's bot: status=%d body=%s", rec.Code, rec.Body)
	}
	if rec := doAsRole(t, h, http.MethodPost, "/assets/"+created.ID+"/links", map[string]any{"bot_id": "w-mine"}, types.OrganizationRoleMember, false); rec.Code != http.StatusCreated {
		t.Errorf("member linking asset to editable bot: status=%d body=%s", rec.Code, rec.Body)
	}
	if rec := doAsRole(t, h, http.MethodDelete, "/assets/"+created.ID+"/links/w-theirs", nil, types.OrganizationRoleMember, false); rec.Code != http.StatusForbidden {
		t.Errorf("member unlinking asset from another's bot: status=%d body=%s", rec.Code, rec.Body)
	}
	if rec := doAsRole(t, h, http.MethodDelete, "/assets/"+created.ID+"/links/w-mine", nil, types.OrganizationRoleMember, false); rec.Code != http.StatusNoContent {
		t.Errorf("member unlinking asset from editable bot: status=%d body=%s", rec.Code, rec.Body)
	}
	for _, path := range []string{"/bots/w-theirs/chat", "/bots/w-theirs/activate"} {
		rec := doAsRole(t, h, http.MethodPost, path, map[string]any{}, types.OrganizationRoleMember, false)
		if rec.Code == http.StatusForbidden {
			t.Errorf("POST %s as member must stay open: status=%d body=%s", path, rec.Code, rec.Body)
		}
	}
}

type fakeBatchAgentEditAuthorizer struct {
	fakeAgentEditAuthorizer
	batches   int
	perAgent  int
	lastBatch []string
}

func (f *fakeBatchAgentEditAuthorizer) AuthorizeAgentUpdate(ctx context.Context, appID string) error {
	f.perAgent++
	return f.fakeAgentEditAuthorizer.AuthorizeAgentUpdate(ctx, appID)
}

func (f *fakeBatchAgentEditAuthorizer) EditableAgents(_ context.Context, appIDs []string) (map[string]bool, error) {
	f.batches++
	f.lastBatch = append([]string(nil), appIDs...)
	out := map[string]bool{}
	for _, id := range appIDs {
		out[id] = f.allowed[id]
	}
	return out, nil
}

// The bot list resolves the caller once for all rows when the authorizer
// can batch, and never consults it for owners and admins.
func TestRESTBotListBatchesCanEdit(t *testing.T) {
	deps, st, _ := newDeps(t)
	ctx := context.Background()
	seedLinkedBot(t, st, ctx, "w-mine", "app-mine")
	seedLinkedBot(t, st, ctx, "w-theirs", "app-theirs")
	seedBot(t, st, ctx, "w-legacy", "# No agent")
	auth := &fakeBatchAgentEditAuthorizer{fakeAgentEditAuthorizer: fakeAgentEditAuthorizer{allowed: map[string]bool{"app-mine": true}}}
	deps.AgentEditAuthorizer = auth
	h := orgapi.Handler(deps)

	var list []orgapi.BotDTO
	decode(t, doAsRole(t, h, http.MethodGet, "/bots", nil, types.OrganizationRoleMember, false), &list)
	if auth.batches != 1 || auth.perAgent != 0 {
		t.Fatalf("member list: batches=%d perAgent=%d, want one batch and no per-agent calls", auth.batches, auth.perAgent)
	}
	slices.Sort(auth.lastBatch)
	if !slices.Equal(auth.lastBatch, []string{"app-mine", "app-theirs"}) {
		t.Fatalf("batch = %v, want the two linked agents", auth.lastBatch)
	}
	got := map[string]bool{}
	for _, b := range list {
		got[b.ID] = b.CanEdit
	}
	for id, want := range map[string]bool{"w-mine": true, "w-theirs": false, "w-legacy": false} {
		if got[id] != want {
			t.Errorf("can_edit[%s] = %v, want %v", id, got[id], want)
		}
	}

	decode(t, doAsRole(t, h, http.MethodGet, "/bots", nil, types.OrganizationRoleOwner, false), &list)
	if auth.batches != 1 || auth.perAgent != 0 {
		t.Fatalf("owner list consulted the authorizer: batches=%d perAgent=%d", auth.batches, auth.perAgent)
	}
	for _, b := range list {
		if !b.CanEdit {
			t.Errorf("owner can_edit[%s] = false", b.ID)
		}
	}
}

// can_edit tells the UI which controls to show, computed by the same rule the
// mutations enforce.
func TestRESTBotDTOCanEdit(t *testing.T) {
	deps, st, _ := newDeps(t)
	ctx := context.Background()
	seedLinkedBot(t, st, ctx, "w-mine", "app-mine")
	seedLinkedBot(t, st, ctx, "w-theirs", "app-theirs")
	seedBot(t, st, ctx, "w-legacy", "# No agent")
	deps.AgentEditAuthorizer = fakeAgentEditAuthorizer{allowed: map[string]bool{"app-mine": true}}
	h := orgapi.Handler(deps)

	var list []orgapi.BotDTO
	decode(t, doAsRole(t, h, http.MethodGet, "/bots", nil, types.OrganizationRoleMember, false), &list)
	got := map[string]bool{}
	for _, b := range list {
		got[b.ID] = b.CanEdit
	}
	want := map[string]bool{"w-mine": true, "w-theirs": false, "w-legacy": false}
	for id, canEdit := range want {
		if got[id] != canEdit {
			t.Errorf("member list can_edit[%s] = %v, want %v", id, got[id], canEdit)
		}
	}
	var detail orgapi.BotDetailDTO
	decode(t, doAsRole(t, h, http.MethodGet, "/bots/w-theirs", nil, types.OrganizationRoleMember, false), &detail)
	if detail.Bot.CanEdit {
		t.Error("member detail of another's bot reports can_edit")
	}
	decode(t, doAsRole(t, h, http.MethodGet, "/bots/w-legacy", nil, types.OrganizationRoleOwner, false), &detail)
	if !detail.Bot.CanEdit {
		t.Error("owner detail of an agentless bot must report can_edit")
	}
}
