package mcptools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/helixml/helix/api/pkg/org/domain/tool"
	"github.com/helixml/helix/api/pkg/org/infrastructure/runtime"
	"github.com/helixml/helix/api/pkg/types"
)

// This file holds the MCP spec-task tools — the surface a helix-org
// Worker uses to manage the spec tasks in its own Helix project. Each
// tool is a thin adapter: parse args, call the spectasks application
// service (deps.SpecTasks) with the calling Worker, marshal the result.
// The service + runtime port own the scoping (a Worker only ever touches
// its own project) and the reuse of the canonical Helix spec-task code.
//
// They live together in one file because they are eight small, tightly
// related adapters over one service; splitting them buys nothing.

// --- create_spectask ------------------------------------------------------

const CreateSpecTaskName tool.Name = "create_spectask"

type CreateSpecTask struct{ deps Deps }

func NewCreateSpecTask(deps Deps) *CreateSpecTask { return &CreateSpecTask{deps: deps} }

type createSpecTaskArgs struct {
	ProjectID      string   `json:"project_id,omitempty"`
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	Type           string   `json:"type,omitempty"`
	Priority       string   `json:"priority,omitempty"`
	OriginalPrompt string   `json:"original_prompt,omitempty"`
	SkipPlanning   bool     `json:"skip_planning,omitempty"`
	DependsOn      []string `json:"depends_on,omitempty"`
	SandboxVCPUs   int      `json:"sandbox_vcpus,omitempty"`
	SandboxRuntime string   `json:"sandbox_runtime,omitempty"`
	// ConfineAgentKey confines the task's agent key to the task itself.
	ConfineAgentKey bool `json:"confine_agent_key,omitempty"`
}

var createSpecTaskSchema = mustSchema[createSpecTaskArgs]()

func (t *CreateSpecTask) Name() tool.Name                 { return CreateSpecTaskName }
func (t *CreateSpecTask) InputSchema() *jsonschema.Schema { return createSpecTaskSchema }
func (t *CreateSpecTask) Description() string {
	// The ladder is rendered from types.SpecTaskSandboxPresets rather than spelled
	// out here: a Worker follows this prose literally, so a stale copy makes it
	// pass a vCPU count the API then rejects.
	return "Create a new spec task. Provide a short name and a high-level " +
		"description of the desired outcome. Optional: project_id (a project you manage in " +
		"your org — omit to use your own project), type (feature|bug|refactor), priority " +
		"(low|medium|high|critical), skip_planning (go straight to implementation), depends_on " +
		"(task IDs), sandbox_vcpus (" + types.SpecTaskSandboxVCPUList() +
		" — memory follows; omit for the project default), " +
		"sandbox_runtime (headless-ubuntu for agent-only work, ubuntu-desktop when the task " +
		"needs a GUI; omit for the project default), confine_agent_key (confine the task's " +
		"agent to this one task: it cannot read or message the project's other tasks or " +
		"sessions, nor create tasks — use it when another task must check this one's work). " +
		"The task runs on the coding agent and model configured for the project, which is your " +
		"own — do not try to set one, and do not call the REST API to work around this tool. " +
		"The task starts in backlog — call start_spectask_planning to begin work."
}
func (t *CreateSpecTask) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	var args createSpecTaskArgs
	if err := json.Unmarshal(inv.Args, &args); err != nil {
		return nil, fmt.Errorf("parse args: %w", err)
	}
	view, err := t.deps.SpecTasks.Create(ctx, inv.Caller, args.ProjectID, runtime.CreateSpecTaskInput{
		Name:            args.Name,
		Description:     args.Description,
		Type:            args.Type,
		Priority:        args.Priority,
		OriginalPrompt:  args.OriginalPrompt,
		SkipPlanning:    args.SkipPlanning,
		DependsOn:       args.DependsOn,
		SandboxVCPUs:    args.SandboxVCPUs,
		SandboxRuntime:  args.SandboxRuntime,
		ConfineAgentKey: args.ConfineAgentKey,
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(view)
}

// --- list_spectasks -------------------------------------------------------

const ListSpecTasksName tool.Name = "list_spectasks"

type ListSpecTasks struct{ deps Deps }

func NewListSpecTasks(deps Deps) *ListSpecTasks { return &ListSpecTasks{deps: deps} }

type listSpecTasksArgs struct {
	ProjectID       string `json:"project_id,omitempty"`
	Status          string `json:"status,omitempty"`
	Priority        string `json:"priority,omitempty"`
	Type            string `json:"type,omitempty"`
	IncludeArchived bool   `json:"include_archived,omitempty"`
	PullRequestURL  string `json:"pull_request_url,omitempty"`
}

var listSpecTasksSchema = mustSchema[listSpecTasksArgs]()

func (t *ListSpecTasks) Name() tool.Name                 { return ListSpecTasksName }
func (t *ListSpecTasks) InputSchema() *jsonschema.Schema { return listSpecTasksSchema }
func (t *ListSpecTasks) Description() string {
	return "List spec tasks, optionally filtered by status, priority, type, or pull_request_url. Archived tasks are " +
		"excluded unless include_archived is true. Pass project_id to list tasks in a project you " +
		"manage in your org; omit it to list your own project's tasks."
}
func (t *ListSpecTasks) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	var args listSpecTasksArgs
	if err := json.Unmarshal(inv.Args, &args); err != nil {
		return nil, fmt.Errorf("parse args: %w", err)
	}
	views, err := t.deps.SpecTasks.List(ctx, inv.Caller, args.ProjectID, runtime.ListSpecTasksFilter{
		Status:          args.Status,
		Priority:        args.Priority,
		Type:            args.Type,
		IncludeArchived: args.IncludeArchived,
		PullRequestURL:  args.PullRequestURL,
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(views)
}

// --- get_spectask ---------------------------------------------------------

const GetSpecTaskName tool.Name = "get_spectask"

type GetSpecTask struct{ deps Deps }

func NewGetSpecTask(deps Deps) *GetSpecTask { return &GetSpecTask{deps: deps} }

type taskIDArgs struct {
	ProjectID string `json:"project_id,omitempty"`
	TaskID    string `json:"task_id"`
}

var getSpecTaskSchema = mustSchema[taskIDArgs]()

func (t *GetSpecTask) Name() tool.Name                 { return GetSpecTaskName }
func (t *GetSpecTask) InputSchema() *jsonschema.Schema { return getSpecTaskSchema }
func (t *GetSpecTask) Description() string {
	return "Get the full details of one spec task by its task_id. Pass project_id when the task " +
		"is in a project you manage in your org; omit it for your own project."
}
func (t *GetSpecTask) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	args, err := parseTaskID(inv.Args)
	if err != nil {
		return nil, err
	}
	view, err := t.deps.SpecTasks.Get(ctx, inv.Caller, args.ProjectID, args.TaskID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(view)
}

// --- update_spectask ------------------------------------------------------

const UpdateSpecTaskName tool.Name = "update_spectask"

type UpdateSpecTask struct{ deps Deps }

func NewUpdateSpecTask(deps Deps) *UpdateSpecTask { return &UpdateSpecTask{deps: deps} }

type updateSpecTaskArgs struct {
	ProjectID    string    `json:"project_id,omitempty"`
	TaskID       string    `json:"task_id"`
	Name         *string   `json:"name,omitempty"`
	Description  *string   `json:"description,omitempty"`
	Type         *string   `json:"type,omitempty"`
	Priority     *string   `json:"priority,omitempty"`
	SkipPlanning *bool     `json:"skip_planning,omitempty"`
	DependsOn    *[]string `json:"depends_on,omitempty"`
}

var updateSpecTaskSchema = mustSchema[updateSpecTaskArgs]()

func (t *UpdateSpecTask) Name() tool.Name                 { return UpdateSpecTaskName }
func (t *UpdateSpecTask) InputSchema() *jsonschema.Schema { return updateSpecTaskSchema }
func (t *UpdateSpecTask) Description() string {
	return "Update a spec task's editable metadata: name, description, type, priority, " +
		"skip_planning, or depends_on. Use the dedicated lifecycle tools to start, review, " +
		"approve, or stop work. Pass project_id for a project you manage in your org."
}
func (t *UpdateSpecTask) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	var args updateSpecTaskArgs
	if err := json.Unmarshal(inv.Args, &args); err != nil {
		return nil, fmt.Errorf("parse args: %w", err)
	}
	if args.TaskID == "" {
		return nil, errors.New("task_id is required")
	}
	view, err := t.deps.SpecTasks.Update(ctx, inv.Caller, args.ProjectID, args.TaskID, runtime.UpdateSpecTaskInput{
		Name: args.Name, Description: args.Description, Type: args.Type, Priority: args.Priority,
		SkipPlanning: args.SkipPlanning, DependsOn: args.DependsOn,
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(view)
}

// --- start_spectask_planning ---------------------------------------------

const StartSpecTaskPlanningName tool.Name = "start_spectask_planning"

type StartSpecTaskPlanning struct{ deps Deps }

func NewStartSpecTaskPlanning(deps Deps) *StartSpecTaskPlanning {
	return &StartSpecTaskPlanning{deps: deps}
}

var startSpecTaskPlanningSchema = mustSchema[taskIDArgs]()

func (t *StartSpecTaskPlanning) Name() tool.Name                 { return StartSpecTaskPlanningName }
func (t *StartSpecTaskPlanning) InputSchema() *jsonschema.Schema { return startSpecTaskPlanningSchema }
func (t *StartSpecTaskPlanning) Description() string {
	return "Start a spec task: begin spec generation (or go straight to implementation if the " +
		"task was created with skip_planning). Use after create_spectask. Pass project_id for a " +
		"task in a project you manage in your org; omit it for your own project."
}
func (t *StartSpecTaskPlanning) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	args, err := parseTaskID(inv.Args)
	if err != nil {
		return nil, err
	}
	view, err := t.deps.SpecTasks.StartPlanning(ctx, inv.Caller, args.ProjectID, args.TaskID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(view)
}

// --- send_spectask_agent_message -----------------------------------------

const SendSpecTaskAgentMessageName tool.Name = "send_spectask_agent_message"

type SendSpecTaskAgentMessage struct{ deps Deps }

func NewSendSpecTaskAgentMessage(deps Deps) *SendSpecTaskAgentMessage {
	return &SendSpecTaskAgentMessage{deps: deps}
}

type sendSpecTaskAgentMessageArgs struct {
	ProjectID string `json:"project_id,omitempty"`
	TaskID    string `json:"task_id"`
	Content   string `json:"content"`
	Interrupt bool   `json:"interrupt,omitempty"`
}

var sendSpecTaskAgentMessageSchema = mustSchema[sendSpecTaskAgentMessageArgs]()

func (t *SendSpecTaskAgentMessage) Name() tool.Name { return SendSpecTaskAgentMessageName }
func (t *SendSpecTaskAgentMessage) InputSchema() *jsonschema.Schema {
	return sendSpecTaskAgentMessageSchema
}
func (t *SendSpecTaskAgentMessage) Description() string {
	return "Send a follow-up message to the agent inside a spec task. By default the durable " +
		"message is steered into the agent's current turn at its next step without stopping its " +
		"work (agents that cannot steer receive it when the turn ends); set interrupt=true only " +
		"when the current turn must be cancelled first. A stopped desktop is started automatically for delivery. " +
		"Responses appear on the existing spec-task transcript and event stream. Pass project_id " +
		"for a task in a project you manage in your org; omit it for your own project."
}
func (t *SendSpecTaskAgentMessage) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	var args sendSpecTaskAgentMessageArgs
	if err := json.Unmarshal(inv.Args, &args); err != nil {
		return nil, fmt.Errorf("parse args: %w", err)
	}
	if args.TaskID == "" {
		return nil, errors.New("task_id is required")
	}
	if strings.TrimSpace(args.Content) == "" {
		return nil, errors.New("content is required")
	}
	view, err := t.deps.SpecTasks.SendAgentMessage(ctx, inv.Caller, args.ProjectID, args.TaskID, runtime.SpecTaskMessageInput{
		Content:   args.Content,
		Interrupt: args.Interrupt,
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(view)
}

// --- list_spectask_agent_messages ----------------------------------------

const ListSpecTaskAgentMessagesName tool.Name = "list_spectask_agent_messages"

type ListSpecTaskAgentMessages struct{ deps Deps }

func NewListSpecTaskAgentMessages(deps Deps) *ListSpecTaskAgentMessages {
	return &ListSpecTaskAgentMessages{deps: deps}
}

type listSpecTaskAgentMessagesArgs struct {
	ProjectID string `json:"project_id,omitempty"`
	TaskID    string `json:"task_id"`
	Limit     int    `json:"limit,omitempty"`
}

var listSpecTaskAgentMessagesSchema = mustSchema[listSpecTaskAgentMessagesArgs]()

func (t *ListSpecTaskAgentMessages) Name() tool.Name { return ListSpecTaskAgentMessagesName }
func (t *ListSpecTaskAgentMessages) InputSchema() *jsonschema.Schema {
	return listSpecTaskAgentMessagesSchema
}
func (t *ListSpecTaskAgentMessages) Description() string {
	return "Read the latest user and agent turns from a spec task's canonical planning session, " +
		"returned oldest-to-newest within the selected window. Use this after " +
		"send_spectask_agent_message to observe the reply. limit defaults to 20 and must be 1-100. " +
		"Pass project_id for a task in a project you manage in your org."
}
func (t *ListSpecTaskAgentMessages) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	var args listSpecTaskAgentMessagesArgs
	if err := json.Unmarshal(inv.Args, &args); err != nil {
		return nil, fmt.Errorf("parse args: %w", err)
	}
	if args.TaskID == "" {
		return nil, errors.New("task_id is required")
	}
	views, err := t.deps.SpecTasks.ListAgentMessages(ctx, inv.Caller, args.ProjectID, args.TaskID, args.Limit)
	if err != nil {
		return nil, err
	}
	return json.Marshal(views)
}

// --- unarchive_spectask --------------------------------------------------

const UnarchiveSpecTaskName tool.Name = "unarchive_spectask"

type UnarchiveSpecTask struct{ deps Deps }

func NewUnarchiveSpecTask(deps Deps) *UnarchiveSpecTask { return &UnarchiveSpecTask{deps: deps} }

var unarchiveSpecTaskSchema = mustSchema[taskIDArgs]()

func (t *UnarchiveSpecTask) Name() tool.Name                 { return UnarchiveSpecTaskName }
func (t *UnarchiveSpecTask) InputSchema() *jsonschema.Schema { return unarchiveSpecTaskSchema }
func (t *UnarchiveSpecTask) Description() string {
	return "Restore an archived spec task to active work for reuse of its existing planning session. " +
		"This does not recreate an explicitly destroyed workspace. A completed task returns to pull_request when it has pull requests, " +
		"otherwise implementation. Call start_spectask_agent afterwards to resume its stopped desktop. " +
		"Pass project_id for a task in a project you manage in your org."
}
func (t *UnarchiveSpecTask) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	args, err := parseTaskID(inv.Args)
	if err != nil {
		return nil, err
	}
	view, err := t.deps.SpecTasks.Unarchive(ctx, inv.Caller, args.ProjectID, args.TaskID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(view)
}

// --- start_spectask_agent -------------------------------------------------

const StartSpecTaskAgentName tool.Name = "start_spectask_agent"

type StartSpecTaskAgent struct{ deps Deps }

func NewStartSpecTaskAgent(deps Deps) *StartSpecTaskAgent { return &StartSpecTaskAgent{deps: deps} }

var startSpecTaskAgentSchema = mustSchema[taskIDArgs]()

func (t *StartSpecTaskAgent) Name() tool.Name                 { return StartSpecTaskAgentName }
func (t *StartSpecTaskAgent) InputSchema() *jsonschema.Schema { return startSpecTaskAgentSchema }
func (t *StartSpecTaskAgent) Description() string {
	return "Resume a stopped spec-task agent desktop while preserving its conversation and " +
		"workspace. The task must already have a planning session; use start_spectask_planning " +
		"for a new backlog task. Pass project_id for a task in a project you manage in your org."
}
func (t *StartSpecTaskAgent) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	args, err := parseTaskID(inv.Args)
	if err != nil {
		return nil, err
	}
	view, err := t.deps.SpecTasks.StartAgent(ctx, inv.Caller, args.ProjectID, args.TaskID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(view)
}

// --- stop_spectask_agent --------------------------------------------------

const StopSpecTaskAgentName tool.Name = "stop_spectask_agent"

type StopSpecTaskAgent struct{ deps Deps }

func NewStopSpecTaskAgent(deps Deps) *StopSpecTaskAgent { return &StopSpecTaskAgent{deps: deps} }

var stopSpecTaskAgentSchema = mustSchema[taskIDArgs]()

func (t *StopSpecTaskAgent) Name() tool.Name                 { return StopSpecTaskAgentName }
func (t *StopSpecTaskAgent) InputSchema() *jsonschema.Schema { return stopSpecTaskAgentSchema }
func (t *StopSpecTaskAgent) Description() string {
	return "Stop a spec task's running agent desktop without deleting the task or session, so it " +
		"can be resumed later. Pass project_id for a project you manage in your org."
}
func (t *StopSpecTaskAgent) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	args, err := parseTaskID(inv.Args)
	if err != nil {
		return nil, err
	}
	view, err := t.deps.SpecTasks.StopAgent(ctx, inv.Caller, args.ProjectID, args.TaskID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(view)
}

// --- complete_spectask ---------------------------------------------------

const CompleteSpecTaskName tool.Name = "complete_spectask"

type CompleteSpecTask struct{ deps Deps }

func NewCompleteSpecTask(deps Deps) *CompleteSpecTask { return &CompleteSpecTask{deps: deps} }

var completeSpecTaskSchema = mustSchema[taskIDArgs]()

func (t *CompleteSpecTask) Name() tool.Name                 { return CompleteSpecTaskName }
func (t *CompleteSpecTask) InputSchema() *jsonschema.Schema { return completeSpecTaskSchema }
func (t *CompleteSpecTask) Description() string {
	return "Mark a spec task done when its work is finished, which stops its agent desktop. Tasks never " +
		"finish on their own, not even when their pull requests merge: the task's agent asks to finish " +
		"(you receive a completion_request event) and you confirm with this tool, or you finish it " +
		"yourself. To send the task back instead, tell its agent what is missing with " +
		"send_spectask_agent_message. Pass project_id for a project you manage in your org."
}
func (t *CompleteSpecTask) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	args, err := parseTaskID(inv.Args)
	if err != nil {
		return nil, err
	}
	view, err := t.deps.SpecTasks.Complete(ctx, inv.Caller, args.ProjectID, args.TaskID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(view)
}

// --- restart_spectask_agent ----------------------------------------------

const RestartSpecTaskAgentName tool.Name = "restart_spectask_agent"

type RestartSpecTaskAgent struct{ deps Deps }

func NewRestartSpecTaskAgent(deps Deps) *RestartSpecTaskAgent {
	return &RestartSpecTaskAgent{deps: deps}
}

var restartSpecTaskAgentSchema = mustSchema[taskIDArgs]()

func (t *RestartSpecTaskAgent) Name() tool.Name                 { return RestartSpecTaskAgentName }
func (t *RestartSpecTaskAgent) InputSchema() *jsonschema.Schema { return restartSpecTaskAgentSchema }
func (t *RestartSpecTaskAgent) Description() string {
	return "Recreate a spec task's agent desktop using the canonical restart path. The workspace " +
		"and healthy conversation are preserved; a positively wedged agent thread is reset and " +
		"crashed prompts are queued again. Pass project_id for a task in a project you manage in your org."
}
func (t *RestartSpecTaskAgent) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	args, err := parseTaskID(inv.Args)
	if err != nil {
		return nil, err
	}
	view, err := t.deps.SpecTasks.RestartAgent(ctx, inv.Caller, args.ProjectID, args.TaskID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(view)
}

// --- review_spectask_spec -------------------------------------------------

const ReviewSpecTaskSpecName tool.Name = "review_spectask_spec"

type ReviewSpecTaskSpec struct{ deps Deps }

func NewReviewSpecTaskSpec(deps Deps) *ReviewSpecTaskSpec { return &ReviewSpecTaskSpec{deps: deps} }

var reviewSpecTaskSpecSchema = mustSchema[taskIDArgs]()

func (t *ReviewSpecTaskSpec) Name() tool.Name                 { return ReviewSpecTaskSpecName }
func (t *ReviewSpecTaskSpec) InputSchema() *jsonschema.Schema { return reviewSpecTaskSpecSchema }
func (t *ReviewSpecTaskSpec) Description() string {
	return "Read the generated specification (requirements, design, implementation plan) for a " +
		"spec task so you can review it before approving or requesting changes. Pass project_id " +
		"for a task in a project you manage in your org; omit it for your own project."
}
func (t *ReviewSpecTaskSpec) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	args, err := parseTaskID(inv.Args)
	if err != nil {
		return nil, err
	}
	review, err := t.deps.SpecTasks.ReviewSpec(ctx, inv.Caller, args.ProjectID, args.TaskID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(review)
}

// --- approve_spectask_spec ------------------------------------------------

const ApproveSpecTaskSpecName tool.Name = "approve_spectask_spec"

type ApproveSpecTaskSpec struct{ deps Deps }

func NewApproveSpecTaskSpec(deps Deps) *ApproveSpecTaskSpec { return &ApproveSpecTaskSpec{deps: deps} }

var approveSpecTaskSpecSchema = mustSchema[taskIDArgs]()

func (t *ApproveSpecTaskSpec) Name() tool.Name                 { return ApproveSpecTaskSpecName }
func (t *ApproveSpecTaskSpec) InputSchema() *jsonschema.Schema { return approveSpecTaskSpecSchema }
func (t *ApproveSpecTaskSpec) Description() string {
	return "Approve a spec task's generated specification. This advances the task toward " +
		"implementation. Review the spec first with review_spectask_spec. Pass project_id for a " +
		"task in a project you manage in your org; omit it for your own project."
}
func (t *ApproveSpecTaskSpec) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	args, err := parseTaskID(inv.Args)
	if err != nil {
		return nil, err
	}
	view, err := t.deps.SpecTasks.ApproveSpec(ctx, inv.Caller, args.ProjectID, args.TaskID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(view)
}

// --- request_spectask_changes --------------------------------------------

const RequestSpecTaskChangesName tool.Name = "request_spectask_changes"

type RequestSpecTaskChanges struct{ deps Deps }

func NewRequestSpecTaskChanges(deps Deps) *RequestSpecTaskChanges {
	return &RequestSpecTaskChanges{deps: deps}
}

type requestChangesArgs struct {
	ProjectID string `json:"project_id,omitempty"`
	TaskID    string `json:"task_id"`
	Comment   string `json:"comment"`
}

var requestSpecTaskChangesSchema = mustSchema[requestChangesArgs]()

func (t *RequestSpecTaskChanges) Name() tool.Name { return RequestSpecTaskChangesName }
func (t *RequestSpecTaskChanges) InputSchema() *jsonschema.Schema {
	return requestSpecTaskChangesSchema
}
func (t *RequestSpecTaskChanges) Description() string {
	return "Send a spec task's specification back for revision with a comment explaining what " +
		"needs to change. The task returns to revision and the agent regenerates the spec. Pass " +
		"project_id for a task in a project you manage in your org; omit it for your own project."
}
func (t *RequestSpecTaskChanges) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	var args requestChangesArgs
	if err := json.Unmarshal(inv.Args, &args); err != nil {
		return nil, fmt.Errorf("parse args: %w", err)
	}
	if args.TaskID == "" {
		return nil, errors.New("task_id is required")
	}
	if args.Comment == "" {
		return nil, errors.New("comment is required")
	}
	view, err := t.deps.SpecTasks.RequestChanges(ctx, inv.Caller, args.ProjectID, args.TaskID, args.Comment)
	if err != nil {
		return nil, err
	}
	return json.Marshal(view)
}

// --- create_spectask_prs --------------------------------------------------

const CreateSpecTaskPRsName tool.Name = "create_spectask_prs"

type CreateSpecTaskPRs struct{ deps Deps }

func NewCreateSpecTaskPRs(deps Deps) *CreateSpecTaskPRs { return &CreateSpecTaskPRs{deps: deps} }

var createSpecTaskPRsSchema = mustSchema[taskIDArgs]()

func (t *CreateSpecTaskPRs) Name() tool.Name                 { return CreateSpecTaskPRsName }
func (t *CreateSpecTaskPRs) InputSchema() *jsonschema.Schema { return createSpecTaskPRsSchema }
func (t *CreateSpecTaskPRs) Description() string {
	return "When you're happy with the implemented code, tell the system to open the pull " +
		"request(s) for a spec task — one per repository attached to the project. This does NOT " +
		"merge or approve on GitHub; the merge approval still happens on GitHub itself. Pass " +
		"project_id for a task in a project you manage in your org; omit it for your own project."
}
func (t *CreateSpecTaskPRs) Invoke(ctx context.Context, inv tool.Invocation) (json.RawMessage, error) {
	args, err := parseTaskID(inv.Args)
	if err != nil {
		return nil, err
	}
	view, err := t.deps.SpecTasks.CreatePullRequests(ctx, inv.Caller, args.ProjectID, args.TaskID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(view)
}

// parseTaskID is the shared arg-parse for the single-task-id tools.
func parseTaskID(raw json.RawMessage) (taskIDArgs, error) {
	var args taskIDArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return taskIDArgs{}, fmt.Errorf("parse args: %w", err)
	}
	if args.TaskID == "" {
		return taskIDArgs{}, errors.New("task_id is required")
	}
	return args, nil
}
