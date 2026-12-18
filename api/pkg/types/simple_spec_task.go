package types

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"gorm.io/datatypes"
)

type SpecTaskPriority string

const (
	SpecTaskPriorityLow      SpecTaskPriority = "low"
	SpecTaskPriorityMedium   SpecTaskPriority = "medium"
	SpecTaskPriorityHigh     SpecTaskPriority = "high"
	SpecTaskPriorityCritical SpecTaskPriority = "critical"
)

// Valid reports whether p is one of the documented priorities.
func (p SpecTaskPriority) Valid() bool {
	switch p {
	case SpecTaskPriorityLow, SpecTaskPriorityMedium, SpecTaskPriorityHigh, SpecTaskPriorityCritical:
		return true
	default:
		return false
	}
}

const (
	SpecTaskTypeFeature  = "feature"
	SpecTaskTypeBug      = "bug"
	SpecTaskTypeRefactor = "refactor"
)

// ValidSpecTaskType reports whether t is in the closed spec task type vocabulary.
func ValidSpecTaskType(t string) bool {
	switch t {
	case SpecTaskTypeFeature, SpecTaskTypeBug, SpecTaskTypeRefactor:
		return true
	default:
		return false
	}
}

// ValidateSpecTaskTypeAndPriority rejects values outside the documented enums.
// Empty values mean "unset" and are accepted.
func ValidateSpecTaskTypeAndPriority(taskType string, priority SpecTaskPriority) error {
	if taskType != "" && !ValidSpecTaskType(taskType) {
		return errors.New("invalid type: must be feature, bug, or refactor")
	}
	if priority != "" && !priority.Valid() {
		return errors.New("invalid priority: must be low, medium, high, or critical")
	}
	return nil
}

// SpecTaskNameMaxRunes caps a task's title (name and user short title). Titles
// are shown in boards, tabs and notifications and copied into clone groups;
// the longest generated title is 60 characters.
const SpecTaskNameMaxRunes = 255

// ValidateSpecTaskName rejects a title longer than SpecTaskNameMaxRunes.
func ValidateSpecTaskName(name string) error {
	if utf8.RuneCountInString(name) > SpecTaskNameMaxRunes {
		return fmt.Errorf("name must be at most %d characters", SpecTaskNameMaxRunes)
	}
	return nil
}

// TruncateSpecTaskName shortens a title derived from content the user does not
// type as a title (a requirements heading, an agent's thread title) to
// SpecTaskNameMaxRunes.
func TruncateSpecTaskName(name string) string {
	if utf8.RuneCountInString(name) <= SpecTaskNameMaxRunes {
		return name
	}
	return string([]rune(name)[:SpecTaskNameMaxRunes])
}

// BranchMode determines how branches are configured for a task
type BranchMode string

const (
	BranchModeNew      BranchMode = "new"      // Create new branch from base
	BranchModeExisting BranchMode = "existing" // Continue work on existing branch
)

// RepoPR tracks pull request information for a single repository
// Used to track PRs across multiple repos attached to a project
type RepoPR struct {
	RepositoryID   string `json:"repository_id"`
	RepositoryName string `json:"repository_name"`
	PRID           string `json:"pr_id"`
	PRNumber       int    `json:"pr_number"`
	PRURL          string `json:"pr_url"`
	PRState        string `json:"pr_state"` // "open", "closed", "merged"
	// HeadBranch is the branch the PR was opened from. ProposalID links PRs
	// opened from an approved SpecTaskPRProposal; their title and body come from
	// the approved proposal rather than the helix-specs pull_request*.md files.
	HeadBranch string `json:"head_branch,omitempty"`
	ProposalID string `json:"proposal_id,omitempty"`

	// CI status, populated by the spec task orchestrator's PR poll loop.
	// CIStatus is one of: "" (not yet evaluated), "running", "passed",
	// "failed", "none" (CI not configured for the PR's head SHA).
	// CIHeadSHA is the head commit we last evaluated; it lets the poller
	// detect a new push and reset CIStatus so a stale "passed" doesn't
	// suppress a fresh notification when the next commit fails.
	CIStatus     string    `json:"ci_status,omitempty"`
	CIURL        string    `json:"ci_url,omitempty"`
	CIUpdatedAt  time.Time `json:"ci_updated_at,omitempty"`
	CIHeadSHA    string    `json:"ci_head_sha,omitempty"`
	CIBaseSHA    string    `json:"ci_base_sha,omitempty"`
	CIBaseStatus string    `json:"ci_base_status,omitempty"`
}

// GetFirstOpenPR returns the first open PR from RepoPullRequests, or nil if none.
func (t *SpecTask) GetFirstOpenPR() *RepoPR {
	for i := range t.RepoPullRequests {
		if t.RepoPullRequests[i].PRState == "open" {
			return &t.RepoPullRequests[i]
		}
	}
	return nil
}

// GetPRForRepo returns the PR for a specific repository, or nil if none.
func (t *SpecTask) GetPRForRepo(repoID string) *RepoPR {
	for i := range t.RepoPullRequests {
		if t.RepoPullRequests[i].RepositoryID == repoID {
			return &t.RepoPullRequests[i]
		}
	}
	return nil
}

// HasAnyPR returns true if there are any PRs tracked.
func (t *SpecTask) HasAnyPR() bool {
	return len(t.RepoPullRequests) > 0
}

// StartPlanningOptions contains options for starting spec generation or just-do-it mode
// These options can be passed via query parameters for testing purposes
type StartPlanningOptions struct {
	// KeyboardLayout is the XKB keyboard layout code (e.g., "us", "fr", "de")
	// Used to configure the desktop container's keyboard layout from browser detection
	KeyboardLayout string `json:"keyboard_layout,omitempty"`
	// Timezone is the IANA timezone (e.g., "America/New_York", "Europe/Paris")
	Timezone string `json:"timezone,omitempty"`
	// Languages is the user's browser language preference list (navigator.languages),
	// comma-separated BCP 47 tags (e.g., "en-GB,en"). The desktop's browser sends these
	// as Accept-Language so websites don't pick the language of the runner's location.
	Languages string `json:"languages,omitempty"`
}

// Compile-time fallback for the spec task sandbox size. Config overrides it at
// startup via SetDefaultSpecTaskSandboxResources; this is what a binary with no
// configuration does, so it has to be a correct answer on its own.
//
// 12 vCPU / 24 GB is the size measured to fix the 2026-08-24 streaming outage:
// the 4 vCPU / 8 GB predecessor left desktop containers at 99.999% of memory.max
// with CFS throttling on 80% of periods, which stretched GStreamer's
// set_state(PLAYING) from under a second to 43-100s. Real steady-state demand of
// an uncapped desktop runs 2-30 GiB.
const (
	DefaultSpecTaskSandboxVCPUs    = 12
	DefaultSpecTaskSandboxMemoryMB = 24576
)

// configuredSpecTaskSandboxDefault holds the operator-configured default. Nil
// until SetDefaultSpecTaskSandboxResources runs, so a binary that never
// configures one keeps the compile-time constants above.
var configuredSpecTaskSandboxDefault atomic.Pointer[SandboxResourceOverrides]

// SetDefaultSpecTaskSandboxResources installs the operator-configured default
// sandbox size. Call it once from startup, before anything serves — it is read
// without synchronisation on every task start and is not meant to change under a
// running server.
//
// It rejects a pair that is not a valid preset rather than accepting a size the
// UI cannot represent and a failed resize cannot roll back to.
func SetDefaultSpecTaskSandboxResources(r SandboxResourceOverrides) error {
	if !r.ValidPreset() {
		return fmt.Errorf(
			"default spec task sandbox %d vCPU / %d MB is not a valid preset (vCPUs must be one of %s, with memory following)",
			r.VCPUs, r.MemoryMB, specTaskSandboxVCPUList())
	}
	configuredSpecTaskSandboxDefault.Store(&r)
	return nil
}

// SandboxResourceOverrides is the desired CPU and memory limit for the single
// desktop container owned by a SpecTask. A nil value resolves to the SpecTask
// default so legacy tasks and newly-created tasks run with the same limits.
type SandboxResourceOverrides struct {
	VCPUs    int `json:"vcpus,omitempty"`
	MemoryMB int `json:"memory_mb,omitempty"`
}

// SpecTaskSandboxPresets is the ladder of selectable sandbox sizes, ordered
// smallest first. vCPU is the key: memory is never independently selectable, so
// every rung must have a distinct vCPU count. Adding a rung here extends both
// SpecTaskSandboxPresetForVCPUs and ValidPreset; keep it in step with
// frontend/src/constants/sandboxPresets.ts, which mirrors it for the UI.
//
// Existing rungs must stay valid: a stored value that stops being a preset is
// rejected by every ValidPreset() call site the next time the row is updated.
var SpecTaskSandboxPresets = []SandboxResourceOverrides{
	{VCPUs: 1, MemoryMB: 2048},
	{VCPUs: 4, MemoryMB: 8192},
	{VCPUs: 8, MemoryMB: 16384},
	{VCPUs: 12, MemoryMB: 24576},
	{VCPUs: 16, MemoryMB: 32768},
	{VCPUs: 32, MemoryMB: 65536},
}

// DefaultSpecTaskSandboxResources returns the operator-configured default, or
// the compile-time constants when nothing configured one.
func DefaultSpecTaskSandboxResources() *SandboxResourceOverrides {
	if configured := configuredSpecTaskSandboxDefault.Load(); configured != nil {
		resources := *configured
		return &resources
	}
	return &SandboxResourceOverrides{
		VCPUs:    DefaultSpecTaskSandboxVCPUs,
		MemoryMB: DefaultSpecTaskSandboxMemoryMB,
	}
}

func EffectiveSpecTaskSandboxResources(resources *SandboxResourceOverrides) SandboxResourceOverrides {
	if resources == nil {
		return *DefaultSpecTaskSandboxResources()
	}
	return *resources
}

// SpecTaskSandboxPresetForVCPUs maps a vCPU count to its full preset. Memory is
// not independently selectable — ValidPreset rejects any other pairing — so
// callers that take only a vCPU count (the org MCP create tool, for one) resolve
// the memory here rather than each restating the table and risking a combination
// ValidPreset refuses.
//
// Returns false for a vCPU count that has no preset.
func SpecTaskSandboxPresetForVCPUs(vcpus int) (*SandboxResourceOverrides, bool) {
	for _, preset := range SpecTaskSandboxPresets {
		if preset.VCPUs == vcpus {
			return &preset, true
		}
	}
	return nil, false
}

func (r SandboxResourceOverrides) ValidPreset() bool {
	preset, ok := SpecTaskSandboxPresetForVCPUs(r.VCPUs)
	return ok && preset.MemoryMB == r.MemoryMB
}

// specTaskSandboxVCPUList renders the selectable vCPU counts for an error
// message, so the ladder is stated in one place rather than hand-copied into
// every validation failure.
func specTaskSandboxVCPUList() string {
	counts := make([]string, 0, len(SpecTaskSandboxPresets))
	for _, preset := range SpecTaskSandboxPresets {
		counts = append(counts, strconv.Itoa(preset.VCPUs))
	}
	return strings.Join(counts, ", ")
}

// SpecTaskSandboxVCPUList is the selectable vCPU counts as a human-readable
// list, for tool descriptions and validation errors.
func SpecTaskSandboxVCPUList() string { return specTaskSandboxVCPUList() }

// SpecTaskSandboxPresetList renders every rung as "N CPU/M GB", for validation
// errors shown to a user who picked a size.
func SpecTaskSandboxPresetList() string {
	rungs := make([]string, 0, len(SpecTaskSandboxPresets))
	for _, preset := range SpecTaskSandboxPresets {
		rungs = append(rungs, fmt.Sprintf("%d CPU/%d GB", preset.VCPUs, preset.MemoryMB/1024))
	}
	return strings.Join(rungs, ", ")
}

// Sandbox display resolution presets. Empty resolves to native where the host
// reported its display (Helix for Mac), 1080p otherwise.
const (
	SandboxResolution1080p  = "1080p"
	SandboxResolution4K     = "4k"
	SandboxResolution5K     = "5k"
	SandboxResolutionNative = "native"
)

// SandboxDisplay is the virtual desktop resolution for a SpecTask's sandbox.
// Nil or empty resolves to DefaultSandboxResolution(). The size is fixed when
// the desktop container starts, so changes apply on the next start.
type SandboxDisplay struct {
	Resolution string `json:"resolution,omitempty"` // "1080p", "4k", "5k" or "native"; empty => DefaultSandboxResolution()
	ZoomLevel  int    `json:"zoom_level,omitempty"` // GNOME zoom percentage; 0 => the preset's default
}

// NativeDisplay is the "native" resolution preset: a 16:9 desktop as wide, in
// pixels, as the host's own screen, at the screen's scale. Helix for Mac
// measures the Mac's main display and passes it to the API
// (HELIX_NATIVE_DISPLAY_*), so desktops look like the laptop they run on.
type NativeDisplay struct {
	Width     int `json:"width"`
	Height    int `json:"height"`
	ZoomLevel int `json:"zoom_level"`
}

// nativeDisplay holds the host's display, or nil where none was reported.
// Set once at startup by config.LoadServerConfig.
var nativeDisplay atomic.Pointer[NativeDisplay]

// SetNativeDisplay installs the host's display for the "native" preset and as
// the default resolution. A zero width clears it.
func SetNativeDisplay(d NativeDisplay) error {
	if d.Width == 0 && d.Height == 0 {
		nativeDisplay.Store(nil)
		return nil
	}
	if d.Width < 640 || d.Height < 360 || d.Width > 5120 || d.Height > 2880 {
		return fmt.Errorf("native display %dx%d is outside 640x360..5120x2880", d.Width, d.Height)
	}
	if d.ZoomLevel < 100 || d.ZoomLevel > 300 {
		return fmt.Errorf("native display zoom_level %d must be between 100 and 300", d.ZoomLevel)
	}
	nativeDisplay.Store(&d)
	return nil
}

// GetNativeDisplay returns the host's display, or nil if none was reported.
func GetNativeDisplay() *NativeDisplay {
	if d := nativeDisplay.Load(); d != nil {
		native := *d
		return &native
	}
	return nil
}

// DefaultSandboxResolution is the preset a desktop gets when none is chosen:
// native where the host reported its display, 1080p otherwise.
func DefaultSandboxResolution() string {
	if nativeDisplay.Load() != nil {
		return SandboxResolutionNative
	}
	return SandboxResolution1080p
}

// SandboxResolutionSize returns the pixel size of a resolution preset.
func SandboxResolutionSize(resolution string) (width, height int, ok bool) {
	switch resolution {
	case SandboxResolutionNative:
		if d := nativeDisplay.Load(); d != nil {
			return d.Width, d.Height, true
		}
		return 0, 0, false
	case SandboxResolution5K:
		return 5120, 2880, true
	case SandboxResolution4K:
		return 3840, 2160, true
	case SandboxResolution1080p:
		return 1920, 1080, true
	}
	return 0, 0, false
}

// SandboxResolutionDefaultZoom is the GNOME zoom a preset implies when none is
// set: high-res presets render at 2x so the UI stays readable.
func SandboxResolutionDefaultZoom(resolution string) int {
	switch resolution {
	case SandboxResolution5K, SandboxResolution4K:
		return 200
	case SandboxResolutionNative:
		if d := nativeDisplay.Load(); d != nil {
			return d.ZoomLevel
		}
	}
	return 100
}

func (d *SandboxDisplay) Validate() error {
	if d == nil {
		return nil
	}
	if d.Resolution != "" {
		if _, _, ok := SandboxResolutionSize(d.Resolution); !ok {
			if d.Resolution == SandboxResolutionNative {
				return fmt.Errorf("sandbox display resolution %q is only available where the host reports its display (Helix for Mac)", d.Resolution)
			}
			return fmt.Errorf("invalid sandbox display resolution %q: must be 1080p, 4k, 5k or native", d.Resolution)
		}
	}
	if d.ZoomLevel != 0 && (d.ZoomLevel < 100 || d.ZoomLevel > 300) {
		return fmt.Errorf("invalid sandbox display zoom_level %d: must be between 100 and 300", d.ZoomLevel)
	}
	return nil
}

// EffectiveResolution returns the preset name, never empty. A "native"
// setting falls back to the default if the host no longer reports a display.
func (d *SandboxDisplay) EffectiveResolution() string {
	if d == nil || d.Resolution == "" {
		return DefaultSandboxResolution()
	}
	if _, _, ok := SandboxResolutionSize(d.Resolution); !ok {
		return DefaultSandboxResolution()
	}
	return d.Resolution
}

// EffectiveSize returns the desktop width and height in pixels.
func (d *SandboxDisplay) EffectiveSize() (width, height int) {
	width, height, _ = SandboxResolutionSize(d.EffectiveResolution())
	return width, height
}

// EffectiveZoomLevel returns the explicit zoom or the preset's default.
func (d *SandboxDisplay) EffectiveZoomLevel() int {
	if d != nil && d.ZoomLevel > 0 {
		return d.ZoomLevel
	}
	return SandboxResolutionDefaultZoom(d.EffectiveResolution())
}

// EffectiveSpecTaskSandboxRuntime keeps legacy tasks on the full desktop while
// allowing newly-created tasks to opt into the headless agent runtime.
func EffectiveSpecTaskSandboxRuntime(runtime SandboxRuntime) SandboxRuntime {
	if runtime == "" {
		return SandboxRuntimeUbuntuDesktop
	}
	return runtime
}

func ValidSpecTaskSandboxRuntime(runtime SandboxRuntime) bool {
	switch runtime {
	case "", SandboxRuntimeUbuntuDesktop, SandboxRuntimeHeadlessUbuntu:
		return true
	default:
		return false
	}
}

// Request types
type CreateTaskRequest struct {
	ProjectID string `json:"project_id"`
	Prompt    string `json:"prompt"`
	// Name is the task title. Empty means derive it from the prompt.
	Name      string           `json:"name,omitempty"`
	Type      string           `json:"type"`
	Priority  SpecTaskPriority `json:"priority"`
	UserID    string           `json:"user_id"`
	UserEmail string           `json:"user_email,omitempty"` // Optional: User email for audit trail
	// CreatedByOrgBot is set by the server when the caller is an Org Bot's
	// session (its API key names a session with org_worker_id). Never
	// accepted from the client.
	CreatedByOrgBot string `json:"-"`
	// AppID is accepted only so the API can return an explicit migration error
	// to old clients. New tasks must provide CodeAgentConfig or inherit the
	// project's materialized configuration.
	AppID        string `json:"app_id,omitempty" swaggerignore:"true"`
	JustDoItMode bool   `json:"just_do_it_mode"` // Optional: Skip spec planning, go straight to implementation
	AutoStart    bool   `json:"auto_start"`      // Optional: Skip backlog and start immediately, regardless of project auto-start setting
	// Optional: approve the agent's pull request proposals without asking.
	// Unset takes the project's auto_approve_pull_requests default.
	AutoApprovePullRequests *bool    `json:"auto_approve_pull_requests,omitempty"`
	DependsOn               []string `json:"depends_on"`            // Optional: IDs of tasks this task depends on
	AssigneeID              string   `json:"assignee_id,omitempty"` // Optional: team member assigned to the task

	CodeAgentConfig          *CodeAgentExecutionConfig `json:"code_agent_config,omitempty"`
	PlanningCodeAgentConfig  *CodeAgentExecutionConfig `json:"planning_code_agent_config,omitempty"`
	CodeAgentOverrides       *CodeAgentOverrides       `json:"code_agent_overrides,omitempty" swaggerignore:"true"`
	SandboxResourceOverrides *SandboxResourceOverrides `json:"sandbox_resource_overrides,omitempty"`
	SandboxRuntime           SandboxRuntime            `json:"sandbox_runtime,omitempty"`
	SandboxDisplay           *SandboxDisplay           `json:"sandbox_display,omitempty"`
	// ConfineAgentKey confines the API keys minted for this task's sessions
	// to the task itself (see SpecTask.ConfineAgentKey). Fixed at creation.
	ConfineAgentKey bool `json:"confine_agent_key,omitempty"`

	// BrowserEgress requests a named managed-browser egress route (for example
	// "uk-proxy" or "us-proxy"; routes are defined by operator configuration). It is
	// honoured only for a HelixOS dispatch that carries a valid
	// X-Helix-Dispatch-Grant for a tenant enrolled for that route; otherwise
	// the request is rejected. Empty or "direct" means direct.
	BrowserEgress string `json:"browser_egress,omitempty"`
	// ValidatedBrowserEgress is the route the server authorized. It is the only
	// value persisted on the task and is never accepted from the client.
	ValidatedBrowserEgress string `json:"-"`

	// CredentialOwnerID optionally names the user whose Claude subscription should
	// authenticate this task's agent, for orchestrators dispatching work on a
	// human's behalf under one service API key. Credential resolution only — the
	// task is still created by, owned by, and attributed to the caller. Resolution
	// fails closed unless that user has delegated to this organization.
	CredentialOwnerID string `json:"credential_owner_id,omitempty"`

	// Branch configuration
	BranchMode    BranchMode `json:"branch_mode,omitempty"`    // "new" or "existing" - defaults to "new"
	BaseBranch    string     `json:"base_branch,omitempty"`    // For new mode: branch to create from (defaults to repo default)
	BranchPrefix  string     `json:"branch_prefix,omitempty"`  // For new mode: user-specified prefix (task# appended)
	WorkingBranch string     `json:"working_branch,omitempty"` // For existing mode: branch to continue working on

	// Goose recipe selection (only meaningful when the chosen agent's runtime
	// is goose_code). GooseRecipeName must match one of the agent's declared
	// recipes; GooseRecipeParams are substituted into the recipe at session
	// start. Recipes declared on the agent but not selected here are still
	// available as runtime slash-commands inside the desktop.
	GooseRecipeName           string            `json:"goose_recipe_name,omitempty"`
	GooseRecipeParams         map[string]string `json:"goose_recipe_params,omitempty"`
	PlanningGooseRecipeName   string            `json:"planning_goose_recipe_name,omitempty"`
	PlanningGooseRecipeParams map[string]string `json:"planning_goose_recipe_params,omitempty"`
	// Attachments are validated and stored before the task is exposed to dispatchers.
	Attachments []SpecTaskInlineAttachment `json:"attachments,omitempty"`

	// Git repositories are now managed at the project level - no task-level repo selection needed
}

// SpecTaskInlineAttachment is attachment content submitted with CreateTaskRequest.
// The API validates and stores it through the same path as multipart attachments.
type SpecTaskInlineAttachment struct {
	Name          string `json:"name" validate:"required"`           // Filename visible in the task workspace.
	ContentBase64 string `json:"content_base64" validate:"required"` // Standard base64-encoded file bytes.
	Caption       string `json:"caption,omitempty"`
}

// SpecTask represents a task following Kiro's actual spec-driven approach
// Simple, human-readable artifacts rather than complex nested structures
type SpecTask struct {
	ID             string `json:"id" gorm:"primaryKey"`
	ProjectID      string `json:"project_id" gorm:"index"`
	UserID         string `json:"user_id" gorm:"index"`                        // Owner user ID for search
	OrganizationID string `json:"organization_id" gorm:"index"`                // Organization scope for search
	AssigneeID     string `json:"assignee_id,omitempty" gorm:"size:255;index"` // Team member assigned to work on this task
	Name           string `json:"name" gorm:"index"`                           // Indexed for search prefix matching
	Description    string `json:"description" gorm:"type:text"`

	DependsOn []SpecTask `json:"depends_on,omitempty" gorm:"many2many:spec_task_dependencies;"`

	// Short title for tab display (auto-generated from agent writing short-title.txt)
	// UserShortTitle takes precedence if set (user override)
	ShortTitle      string           `json:"short_title,omitempty" gorm:"size:100"`      // Auto-generated by agent
	UserShortTitle  string           `json:"user_short_title,omitempty" gorm:"size:100"` // User override
	Type            string           `json:"type"`                                       // "feature", "bug", "refactor"
	Priority        SpecTaskPriority `json:"priority"`                                   // "low", "medium", "high", "critical"
	Status          SpecTaskStatus   `json:"status"`                                     // Spec-driven workflow statuses - see constants below
	StatusUpdatedAt *time.Time       `json:"status_updated_at,omitempty" gorm:"index"`   // When status last changed (for Kanban column sorting)

	// Kiro's actual approach: simple, human-readable artifacts
	OriginalPrompt     string `json:"original_prompt" gorm:"type:text"`     // The user's original request
	RequirementsSpec   string `json:"requirements_spec" gorm:"type:text"`   // User stories + EARS acceptance criteria (markdown)
	TechnicalDesign    string `json:"technical_design" gorm:"type:text"`    // Design document (markdown)
	ImplementationPlan string `json:"implementation_plan" gorm:"type:text"` // Discrete tasks breakdown (markdown)

	// Legacy migration source. New API writes are rejected and task start clears
	// this after materializing CodeAgentConfig. Remove the column after the
	// migration window.
	HelixAppID string `json:"helix_app_id,omitempty" gorm:"size:255;index"`

	// AgentTools are Helix MCP tools granted to this task on top of the
	// project's list. The effective surface is the union of the two.
	AgentTools []string `json:"agent_tools,omitempty" gorm:"type:jsonb;serializer:json"`

	// CodeAgentConfig is the implementation-phase execution configuration.
	CodeAgentConfig *CodeAgentExecutionConfig `json:"code_agent_config,omitempty" gorm:"type:jsonb;serializer:json"`
	// PlanningCodeAgentConfig is independently snapshotted when the task is
	// created so project-default changes cannot alter an existing planning run.
	PlanningCodeAgentConfig *CodeAgentExecutionConfig `json:"planning_code_agent_config,omitempty" gorm:"type:jsonb;serializer:json"`
	// Legacy migration source; cleared together with HelixAppID on task start.
	CodeAgentOverrides       *CodeAgentOverrides       `json:"code_agent_overrides,omitempty" gorm:"type:jsonb;serializer:json"`
	SandboxResourceOverrides *SandboxResourceOverrides `json:"sandbox_resource_overrides,omitempty" gorm:"type:jsonb;serializer:json"`
	SandboxRuntime           SandboxRuntime            `json:"sandbox_runtime,omitempty" gorm:"size:64"`
	// SandboxDisplay is the desktop resolution; nil means 1080p.
	SandboxDisplay *SandboxDisplay `json:"sandbox_display,omitempty" gorm:"type:jsonb;serializer:json"`
	// ConfineAgentKey confines every API key minted for this task's sessions
	// to this task: its sessions and the task itself, not the project's other
	// tasks and sessions, and it may not create tasks. Project files, git,
	// repositories, artifacts and the LLM proxy stay reachable as for any
	// project-scoped key. Set at creation and never changed, so a key cannot
	// outlive the confinement it was minted under.
	ConfineAgentKey bool `json:"confine_agent_key" gorm:"not null;default:false"`

	// BrowserEgressRoute is where the task's managed browser sends public web
	// traffic: "direct" (default, and every existing task) or a configured
	// route name such as "uk-proxy". Set once at creation from an authorized
	// HelixOS dispatch and never copied to clones. The agent shell and all non-browser traffic always stay direct.
	BrowserEgressRoute string `json:"browser_egress_route" gorm:"size:16;not null;default:'direct'"`

	// Git repository attachments: REMOVED - now inherited from parent Project
	// Repos are managed at the project level. Access via project.DefaultRepoID and GetProjectRepositories(project_id)

	// Session tracking (single Helix session for entire workflow - planning + implementation)
	// The same external agent/session is reused throughout the entire SpecTask lifecycle
	PlanningSessionID string `json:"planning_session_id,omitempty" gorm:"size:255;index"`

	// External agent tracking (single agent per SpecTask, spans entire workflow)
	ExternalAgentID string `json:"external_agent_id,omitempty" gorm:"size:255;index"`

	// Git tracking
	BranchName   string     `json:"branch_name,omitempty"`                           // The working branch for this task
	BaseBranch   string     `json:"base_branch,omitempty" gorm:"size:255"`           // The base branch this was created from
	BranchMode   BranchMode `json:"branch_mode,omitempty" gorm:"size:50;default:''"` // "new" or "existing"
	BranchPrefix string     `json:"branch_prefix,omitempty" gorm:"size:255"`         // User-specified prefix for new branches (task# appended)

	// Human-readable directory naming for design docs in helix-specs branch
	// TaskNumber is auto-assigned from project.NextTaskNumber when task starts
	// DesignDocPath format: "YYYY-MM-DD_shortname_N" e.g., "2025-12-09_install-cowsay_1"
	TaskNumber    int    `json:"task_number,omitempty" gorm:"default:0"`
	DesignDocPath string `json:"design_doc_path,omitempty" gorm:"size:255"`

	// Multi-repo PR tracking: list of PRs across all project repositories
	RepoPullRequests       []RepoPR `json:"repo_pull_requests,omitempty" gorm:"type:jsonb;serializer:json"`
	RepoPullRequestHistory []RepoPR `json:"repo_pull_request_history,omitempty" gorm:"type:jsonb;serializer:json"`

	// Agent activity tracking (computed from session/activity data, not stored)
	LastMessageAt        *time.Time     `json:"last_message_at,omitempty" gorm:"->;-:migration"` // Newest conversation interaction, selected for last-message sorting
	SessionUpdatedAt     *time.Time     `json:"session_updated_at,omitempty" gorm:"-"`           // When the session was last updated (for active/idle detection)
	AgentWorkState       AgentWorkState `json:"agent_work_state,omitempty" gorm:"-"`             // Current agent work state (idle/working/done) from activity tracking
	LastPromptContent    string         `json:"last_prompt_content,omitempty" gorm:"-"`          // Last prompt sent to agent (for continue functionality)
	SandboxState         string         `json:"sandbox_state,omitempty" gorm:"-"`                // "absent", "running", "starting" — derived from session config in listTasks
	SandboxStatusMessage string         `json:"sandbox_status_message,omitempty" gorm:"-"`       // Transient startup message e.g. "Unpacking build cache"
	QueueReason          string         `json:"queue_reason,omitempty" gorm:"-"`                 // Why a queued task hasn't started yet (WIP capacity or dependency); recomputed each read, never persisted

	// Multi-session support
	ZedInstanceID   string         `json:"zed_instance_id,omitempty" gorm:"size:255;index"`
	ProjectPath     string         `json:"project_path,omitempty" gorm:"size:500"`
	WorkspaceConfig datatypes.JSON `json:"workspace_config,omitempty" gorm:"type:jsonb"`

	// Approval tracking
	SpecApprovedBy    string                `json:"spec_approved_by,omitempty"` // User who approved specs
	SpecApprovedAt    *time.Time            `json:"spec_approved_at,omitempty"`
	SpecApproval      *SpecApprovalResponse `json:"spec_approval,omitempty" gorm:"type:jsonb;serializer:json"`
	SpecRevisionCount int                   `json:"spec_revision_count"`                                   // Number of spec revisions requested
	JustDoItMode      bool                  `json:"just_do_it_mode" gorm:"column:yolo_mode;default:false"` // Skip spec planning, go straight to implementation

	// Implementation tracking
	ImplementationApprovedBy string     `json:"implementation_approved_by,omitempty"` // User who approved implementation
	ImplementationApprovedAt *time.Time `json:"implementation_approved_at,omitempty"`
	RebaseRequestedAt        *time.Time `json:"rebase_requested_at,omitempty"` // Set when approveImplementation hits a divergent branch and asks the agent to rebase. Used to make the approve handler idempotent (no duplicate prompts) and to gate the Accept button until the agent's next push.

	// Git tracking
	LastPushCommitHash string     `json:"last_push_commit_hash,omitempty"`     // Last commit hash pushed to feature branch
	LastPushAt         *time.Time `json:"last_push_at,omitempty"`              // When branch was last pushed
	DesignDocsPushedAt *time.Time `json:"design_docs_pushed_at,omitempty"`     // When design docs were pushed to helix-specs branch
	MergedToMain       bool       `json:"merged_to_main" gorm:"default:false"` // Whether branch was merged to main
	MergedAt           *time.Time `json:"merged_at,omitempty"`                 // When merge happened
	MergeCommitHash    string     `json:"merge_commit_hash,omitempty"`         // Merge commit hash

	// Structured error from the last external (mirror) push. Set when a user-initiated
	// push to the external repo fails and refs are rolled back; cleared (nil) on the
	// next successful push. Surfaced on the board so failures aren't silent.
	LastPushError *PushError `json:"last_push_error,omitempty" gorm:"type:jsonb;serializer:json"`

	// Simple tracking
	EstimatedHours    int    `json:"estimated_hours,omitempty"`
	PlanningStartedBy string `json:"planning_started_by,omitempty"` // User who kicked off planning (may differ from CreatedBy)
	// QueuedBy is the caller who last queued agent work on this task: its
	// creator, then whoever starts planning or approves or rejects specs. The
	// orchestrator sends that work later, so the turns it writes name this
	// caller as triggered_by. Server-set only; never read from a request body.
	QueuedBy          TurnProvenance `json:"-" gorm:"type:jsonb"`
	PlanningStartedAt *time.Time     `json:"planning_started_at,omitempty"`
	StartedAt         *time.Time     `json:"started_at,omitempty"`
	CompletedAt       *time.Time     `json:"completed_at,omitempty"`

	// CredentialOwnerID names the user whose Claude subscription authenticates
	// this task's agent sessions, when that differs from CreatedBy. It changes
	// ONLY credential resolution — the task and its sessions are still owned by,
	// and attributed to, CreatedBy. Nothing "runs as" the credential owner.
	//
	// This exists for orchestrators (HelixOS) that dispatch every task with one
	// service API key but run work on behalf of different humans: without it the
	// service account's subscription authenticates everyone's bots, so one
	// person's expired token breaks all of them and no one can use their own
	// Claude account.
	//
	// Honoured only when the named user has delegated their subscription to this
	// organization (ClaudeSubscription.DelegatedOrgIDs) — otherwise anyone able
	// to create a task could spend another user's Claude quota. See
	// ResolveClaudeCredentialOwner.
	CredentialOwnerID string `json:"credential_owner_id,omitempty" gorm:"size:255;index"`

	// Metadata
	CreatedBy string `json:"created_by"`
	// CreatedByOrgBot is the Org Bot handle that created this task. CreatedBy
	// stays the person the Bot acts for; this records the Bot so its work can be
	// listed under it.
	CreatedByOrgBot string                 `json:"created_by_org_bot,omitempty" gorm:"column:created_by_org_agent;size:255;index"`
	CreatedAt       time.Time              `json:"created_at"`
	UpdatedAt       time.Time              `json:"updated_at"`
	Archived        bool                   `json:"archived" gorm:"default:false;index"` // Archive to hide from main view
	Labels          []string               `json:"labels" gorm:"type:jsonb;serializer:json"`
	Metadata        map[string]interface{} `json:"metadata,omitempty" gorm:"type:jsonb;serializer:json"`

	// Public sharing
	PublicDesignDocs bool `json:"public_design_docs" gorm:"default:false"` // Allow viewing design docs without login

	// Keep alive — prevent auto-idle-shutdown of desktop container
	KeepAlive bool `json:"keep_alive" gorm:"default:false"`

	// AutoApprovePullRequests approves the agent's PR proposals without asking.
	// They are approved as AutoApprovePullRequestsBy, whose provider
	// credentials push and open the PR; it is the user who turned this on.
	AutoApprovePullRequests   bool   `json:"auto_approve_pull_requests" gorm:"default:false"`
	AutoApprovePullRequestsBy string `json:"auto_approve_pull_requests_by,omitempty" gorm:"size:255"`

	// CompletionRequestedAt is set while the agent's request to mark the task
	// done (mark_task_complete) awaits the user's decision.
	CompletionRequestedAt    *time.Time `json:"completion_requested_at,omitempty"`
	CompletionRequestSummary string     `json:"completion_request_summary,omitempty" gorm:"type:text"`

	// Goose recipe binding (Phase 2b). When the parent project's agent uses
	// the goose_code runtime and the user picked a recipe at task-creation
	// time, GooseRecipeName names the AssistantGooseRecipe to invoke and
	// GooseRecipeParams holds the parameter values to substitute. The Helix
	// API bakes these into a CodeAgentBakedRecipe and pushes it to the
	// settings-sync-daemon, which writes a single slash_command pointing at
	// the substituted recipe YAML. Empty when no recipe was selected.
	GooseRecipeName           string            `json:"goose_recipe_name,omitempty" gorm:"size:255"`
	GooseRecipeParams         map[string]string `json:"goose_recipe_params,omitempty" gorm:"type:jsonb;serializer:json"`
	PlanningGooseRecipeName   string            `json:"planning_goose_recipe_name,omitempty" gorm:"size:255"`
	PlanningGooseRecipeParams map[string]string `json:"planning_goose_recipe_params,omitempty" gorm:"type:jsonb;serializer:json"`

	// Clone tracking
	ClonedFromID        string `json:"cloned_from_id,omitempty" gorm:"size:255;index"`         // Original task this was cloned from
	ClonedFromProjectID string `json:"cloned_from_project_id,omitempty" gorm:"size:255;index"` // Original project
	CloneGroupID        string `json:"clone_group_id,omitempty" gorm:"size:255;index"`         // Groups tasks from same clone operation

	// Relationships (loaded via joins, not stored in database)
	// NOTE: Use GORM preloading to load these when needed:
	//   db.Preload("WorkSessions").Preload("ZedThreads").Find(&specTask)
	// swaggerignore prevents circular reference in swagger generation
	WorkSessions []SpecTaskWorkSession `json:"work_sessions,omitempty" gorm:"foreignKey:SpecTaskID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE" swaggerignore:"true"`
	ZedThreads   []SpecTaskZedThread   `json:"zed_threads,omitempty" gorm:"foreignKey:SpecTaskID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE" swaggerignore:"true"`

	PlanningOptions StartPlanningOptions `json:"planning_options,omitempty" gorm:"type:jsonb;serializer:json"`
}

// PushError captures a failed external (mirror) push so the failure is queryable
// and shown on the task instead of being silently rolled back after the git
// client already received its 200. Cleared (set to nil) on the next successful push.
type PushError struct {
	Provider   ExternalRepositoryType `json:"provider"`    // e.g. "github"
	Account    string                 `json:"account"`     // VCS account the push was attempted as, e.g. "@linuxrecruit"
	Repo       string                 `json:"repo"`        // e.g. "helixml/find-ai"
	RawMessage string                 `json:"raw_message"` // verbatim provider error
	Cause      string                 `json:"cause"`       // translated human-readable cause
	NextStep   string                 `json:"next_step"`   // translated actionable next step
	FailedAt   time.Time              `json:"failed_at"`
}

// NewPushError builds a PushError, translating the raw provider message into a
// human-readable cause and next step. The motivating footgun: GitHub returns
// "404 Repository not found" (not 403) for a private repo the token can't see,
// which reads as "the repo doesn't exist" when the real cause is that the
// connected account can't access it. We translate that into an actionable
// switch-account prompt. Kept generic across providers via simple message matching.
func NewPushError(provider ExternalRepositoryType, account, repo, rawMessage string, failedAt time.Time) *PushError {
	pe := &PushError{
		Provider:   provider,
		Account:    account,
		Repo:       repo,
		RawMessage: rawMessage,
		FailedAt:   failedAt,
	}
	acct := account
	if acct == "" {
		acct = "your connected account"
	}
	repoName := repo
	if repoName == "" {
		repoName = "the repository"
	}
	lower := strings.ToLower(rawMessage)
	switch {
	case strings.Contains(lower, "not found") || strings.Contains(lower, "404"):
		pe.Cause = fmt.Sprintf("%s can't access %s. If the repo is private, this account isn't a member.", acct, repoName)
		pe.NextStep = "Switch to a VCS account that has access to this repo, then retry."
	case strings.Contains(lower, "forbidden") || strings.Contains(lower, "403") || strings.Contains(lower, "permission"):
		pe.Cause = fmt.Sprintf("%s doesn't have write permission to %s.", acct, repoName)
		pe.NextStep = "Switch to an account with write access, or ask an admin to grant it."
	case strings.Contains(lower, "authentication") || strings.Contains(lower, "401") || strings.Contains(lower, "credentials"):
		pe.Cause = fmt.Sprintf("Authentication failed for %s.", acct)
		pe.NextStep = "Reconnect the VCS account, then retry."
	default:
		pe.Cause = fmt.Sprintf("Push to %s as %s failed.", repoName, acct)
		pe.NextStep = "Check the account has access to the repo, or switch accounts, then retry."
	}
	return pe
}

// SampleSpecProject - simplified sample projects with proper spec-driven tasks
type SampleSpecProject struct {
	ID            string             `json:"id"`
	Name          string             `json:"name"`
	Description   string             `json:"description"`
	GitHubRepo    string             `json:"github_repo"`
	DefaultBranch string             `json:"default_branch"`
	Technologies  []string           `json:"technologies"`
	TaskPrompts   []SampleTaskPrompt `json:"task_prompts"` // Just prompts - specs generated dynamically
	ReadmeURL     string             `json:"readme_url"`
	DemoURL       string             `json:"demo_url,omitempty"`
	Difficulty    string             `json:"difficulty"`
	Category      string             `json:"category"`
}

// SampleTaskPrompt - just the user prompt, following Kiro's approach
type SampleTaskPrompt struct {
	Prompt      string   `json:"prompt"` // Natural language request like Kiro expects
	Priority    string   `json:"priority"`
	Labels      []string `json:"labels"`
	Context     string   `json:"context"`     // Additional context about the codebase
	Constraints string   `json:"constraints"` // Any specific constraints
}

// SpecGeneration represents the AI-generated specs from a prompt
type SpecGeneration struct {
	TaskID             string    `json:"task_id"`
	RequirementsSpec   string    `json:"requirements_spec"`   // Generated user stories + EARS criteria
	TechnicalDesign    string    `json:"technical_design"`    // Generated design doc
	ImplementationPlan string    `json:"implementation_plan"` // Generated task breakdown
	GeneratedAt        time.Time `json:"generated_at"`
	ModelUsed          string    `json:"model_used"`
	TokensUsed         int       `json:"tokens_used"`
}

// SpecTaskFilters for filtering spec tasks in queries
type SpecTaskFilters struct {
	// ID limits the list to one task: a task-confined key lists only its own.
	ID                 string           `json:"id,omitempty"`
	ProjectID          string           `json:"project_id,omitempty"`
	Status             SpecTaskStatus   `json:"status,omitempty"`
	ExcludeStatuses    []SpecTaskStatus `json:"exclude_statuses,omitempty"`
	UserID             string           `json:"user_id,omitempty"`
	FilterParticipants bool             `json:"filter_participants,omitempty"`
	ParticipantIDs     []string         `json:"participant_ids,omitempty"` // Created by or assigned to any selected user
	FilterProjectIDs   bool             `json:"filter_project_ids,omitempty"`
	ProjectIDs         []string         `json:"project_ids,omitempty"` // Any of these projects; empty matches nothing when FilterProjectIDs is set
	CreatedByOrgBot    string           `json:"created_by_org_bot,omitempty"`
	Type               string           `json:"type,omitempty"`
	Priority           string           `json:"priority,omitempty"`
	Limit              int              `json:"limit,omitempty"`
	Offset             int              `json:"offset,omitempty"`
	SortBy             string           `json:"sort_by,omitempty"`
	WithDependsOn      bool             `json:"with_depends_on,omitempty"`
	IncludeArchived    bool             `json:"include_archived,omitempty"`    // If true, include both archived and non-archived
	ArchivedOnly       bool             `json:"archived_only,omitempty"`       // If true, show only archived tasks
	DesignDocPath      string           `json:"design_doc_path,omitempty"`     // Filter by exact DesignDocPath (for git push detection)
	BranchName         string           `json:"branch_name,omitempty"`         // Filter by exact BranchName (for uniqueness check)
	PlanningSessionID  string           `json:"planning_session_id,omitempty"` // Filter by PlanningSessionID (reverse lookup)
	Labels             []string         `json:"labels,omitempty"`              // Filter tasks that have ALL of these labels (AND semantics)
	PRMatch            *SpecTaskPRMatch `json:"pr_match,omitempty"`            // Filter tasks tracking this repo + PR (webhook correlation)
	// ExcludeDeletedProjects drops tasks whose project is soft-deleted.
	ExcludeDeletedProjects bool `json:"exclude_deleted_projects,omitempty"`
}

// SpecTaskPRMatch selects tasks whose RepoPullRequests contain an entry with
// this repository id and PR number. Used by the GitHub review webhook to
// correlate an inbound PR event to spec tasks; the repository row's org
// ownership is the tenant boundary.
type SpecTaskPRMatch struct {
	RepositoryID string
	PRNumber     int
}

// SpecTaskUpdateRequest represents a request to update a SpecTask
type SpecTaskUpdateRequest struct {
	Status                  SpecTaskStatus   `json:"status,omitempty"`
	Priority                SpecTaskPriority `json:"priority,omitempty"`
	Name                    string           `json:"name,omitempty"`
	Description             string           `json:"description,omitempty"`
	JustDoItMode            *bool            `json:"just_do_it_mode,omitempty"`                   // Pointer to allow explicit false
	HelixAppID              string           `json:"helix_app_id,omitempty" swaggerignore:"true"` // Rejected legacy field
	UserShortTitle          *string          `json:"user_short_title,omitempty"`                  // User override for tab title (pointer to allow clearing with empty string)
	PublicDesignDocs        *bool            `json:"public_design_docs,omitempty"`                // Pointer to allow explicit false
	KeepAlive               *bool            `json:"keep_alive,omitempty"`                        // Pointer to allow explicit false — prevent auto-idle-shutdown
	AutoApprovePullRequests *bool            `json:"auto_approve_pull_requests,omitempty"`        // Approve the agent's PR proposals without asking, as the updating user
	DependsOn               []string         `json:"depends_on"`                                  // IDs of tasks this task depends on
	AssigneeID              *string          `json:"assignee_id,omitempty"`                       // Pointer to allow clearing (set to empty string to unassign)
	AgentTools              *[]string        `json:"agent_tools,omitempty"`                       // Extra Helix MCP tools for this task, on top of the project's
	Archived                *bool            `json:"archived,omitempty" swaggerignore:"true"`     // Rejected: archiving goes through PATCH /spec-tasks/{taskId}/archive
	// Rejected when it differs from the task's: fixed at creation.
	ConfineAgentKey *bool `json:"confine_agent_key,omitempty" swaggerignore:"true"`
}

// SpecTaskExecutionConfigUpdateRequest replaces exactly one of the task's
// complete code-agent config, its sandbox resource preset, or its sandbox
// display.
type SpecTaskExecutionConfigUpdateRequest struct {
	AgentID                  string                    `json:"agent_id,omitempty" swaggerignore:"true"` // Rejected legacy field
	Phase                    SpecTaskPhase             `json:"phase,omitempty" validate:"omitempty,oneof=planning implementation"`
	CodeAgentConfig          *CodeAgentExecutionConfig `json:"code_agent_config,omitempty"`
	CodeAgentOverrides       *CodeAgentOverrides       `json:"code_agent_overrides,omitempty" swaggerignore:"true"`
	SandboxResourceOverrides *SandboxResourceOverrides `json:"sandbox_resource_overrides,omitempty"`
	SandboxDisplay           *SandboxDisplay           `json:"sandbox_display,omitempty"`
}

type SpecTaskExecutionConfigUpdateResponse struct {
	Task                    *SpecTask `json:"task"`
	AgentThreadRestarted    bool      `json:"agent_thread_restarted"`
	SandboxResourcesApplied bool      `json:"sandbox_resources_applied"`
	// SandboxDisplayRequiresRestart is set when the display changed while the
	// desktop is running; it takes effect only after the desktop restarts.
	SandboxDisplayRequiresRestart bool `json:"sandbox_display_requires_restart"`
}

type SpecTaskStatus string

func (s SpecTaskStatus) String() string {
	return string(s)
}

// Two-phase workflow status constants
const (
	// Phase 1: Specification Generation (Helix Agent)
	TaskStatusPreparing SpecTaskStatus = "preparing" // Internal intake state; never dispatched
	TaskStatusBacklog   SpecTaskStatus = "backlog"   // Initial state, waiting for spec generation

	TaskStatusQueuedImplementation SpecTaskStatus = "queued_implementation"  // Transitional state, waiting for the orchestrator to pick it up
	TaskStatusQueuedSpecGeneration SpecTaskStatus = "queued_spec_generation" // Transitional state, waiting for the orchestrator to pick it up

	TaskStatusSpecGeneration SpecTaskStatus = "spec_generation" // Helix agent generating specs
	TaskStatusSpecReview     SpecTaskStatus = "spec_review"     // Human reviewing generated specs
	TaskStatusSpecRevision   SpecTaskStatus = "spec_revision"   // Human requested spec changes

	TaskStatusSpecApproved SpecTaskStatus = "spec_approved" // Specs approved, ready for implementation

	// Phase 2: Implementation (Zed Agent)
	TaskStatusImplementationQueued SpecTaskStatus = "implementation_queued" // Waiting for Zed agent pickup
	TaskStatusImplementation       SpecTaskStatus = "implementation"        // Zed agent coding
	TaskStatusImplementationReview SpecTaskStatus = "implementation_review" // Code review (PR created)
	TaskStatusPullRequest          SpecTaskStatus = "pull_request"          // External repo: PR opened, awaiting merge
	TaskStatusDone                 SpecTaskStatus = "done"                  // Task completed

	// Error states
	TaskStatusSpecFailed           SpecTaskStatus = "spec_failed"           // Spec generation failed
	TaskStatusImplementationFailed SpecTaskStatus = "implementation_failed" // Implementation failed
)

// Agent specialization types
const (
	AgentTypeSpecGeneration = "spec_generation" // Helix agents for planning/specs
	AgentTypeImplementation = "implementation"  // Zed agents for coding
)

// SpecApprovalRequest represents a request for human spec approval
type SpecApprovalRequest struct {
	TaskID             string    `json:"task_id"`
	RequirementsSpec   string    `json:"requirements_spec"`
	TechnicalDesign    string    `json:"technical_design"`
	ImplementationPlan string    `json:"implementation_plan"`
	ReviewerID         string    `json:"reviewer_id"`
	RequestedAt        time.Time `json:"requested_at"`
	Comments           string    `json:"comments,omitempty"`
}

// SpecApprovalResponse represents the human response to spec review
type SpecApprovalResponse struct {
	TaskID     string    `json:"task_id"`
	Approved   bool      `json:"approved"`
	Comments   string    `json:"comments,omitempty"`
	Changes    []string  `json:"changes,omitempty"` // Specific requested changes
	ApprovedBy string    `json:"approved_by"`
	ApprovedAt time.Time `json:"approved_at"`
}

// SpecTaskAttachment is a user-uploaded file (screenshot, document) attached to a SpecTask.
// Files live in the user's filestore under spec-tasks/{task_id}/attachments/ and are
// committed into the helix-specs branch under design/tasks/{design_doc_path}/attachments/
// when spec generation starts so the agent can read them from its workspace.
type SpecTaskAttachment struct {
	ID            string    `json:"id" gorm:"primaryKey;size:255"` // att_01k...
	SpecTaskID    string    `json:"spec_task_id" gorm:"size:255;index;not null"`
	ProjectID     string    `json:"project_id" gorm:"size:255;index;not null"` // denormalised for fast authz
	UserID        string    `json:"user_id" gorm:"size:255;index"`             // who uploaded
	Filename      string    `json:"filename" gorm:"size:512;not null"`         // original filename, sanitised
	MimeType      string    `json:"mime_type" gorm:"size:128;not null"`
	SizeBytes     int64     `json:"size_bytes" gorm:"not null"`
	Caption       string    `json:"caption,omitempty" gorm:"size:1024"`     // optional user note
	FilestorePath string    `json:"-" gorm:"size:1024;not null"`            // absolute filestore path (server-internal)
	CommittedSHA  string    `json:"committed_sha,omitempty" gorm:"size:64"` // helix-specs commit hash once staged
	CreatedAt     time.Time `json:"created_at"`
}

func (SpecTaskAttachment) TableName() string {
	return "spec_task_attachments"
}

// SpecTask attachment limits
const (
	SpecTaskAttachmentMaxBytes        = 100 * 1024 * 1024 // 100 MB per file
	SpecTaskAttachmentMaxPerTask      = 500               // 500 files per task
	SpecTaskInlineAttachmentsMaxBytes = 100 * 1024 * 1024 // 100 MB total per JSON request
	SpecTaskAttachmentCaptionMaxRunes = 1024
	// Filestore objects use "<30-byte attachment ID>__<filename>" as one path
	// component. Keep that component within the common NAME_MAX of 255 bytes.
	SpecTaskAttachmentStorageNameMaxBytes    = 255
	SpecTaskAttachmentStoragePrefixBytes     = 32
	SpecTaskAttachmentFilenameMaxBytes       = SpecTaskAttachmentStorageNameMaxBytes - SpecTaskAttachmentStoragePrefixBytes
	SpecTaskInlineAttachmentIngestionTimeout = 10 * time.Minute
)

// SpecTaskExternalAgent represents the external agent (desktop container) for a SpecTask
// Single agent per SpecTask that spans multiple Helix sessions via Zed threads
type SpecTaskExternalAgent struct {
	ID              string    `json:"id" gorm:"primaryKey;size:255"`                       // zed-spectask-{spectask_id}
	SpecTaskID      string    `json:"spec_task_id" gorm:"not null;size:255;index"`         // Parent SpecTask
	ContainerAppID  string    `json:"container_app_id" gorm:"size:255"`                    // Container app ID (deprecated)
	WorkspaceDir    string    `json:"workspace_dir" gorm:"size:500"`                       // /workspaces/spectasks/{id}/work/
	HelixSessionIDs []string  `json:"helix_session_ids" gorm:"type:jsonb;serializer:json"` // All sessions using this agent
	ZedThreadIDs    []string  `json:"zed_thread_ids" gorm:"type:jsonb;serializer:json"`    // Zed threads (1:1 with sessions)
	Status          string    `json:"status" gorm:"size:50;default:creating;index"`        // creating, running, terminated
	Created         time.Time `json:"created" gorm:"not null;default:CURRENT_TIMESTAMP"`
	LastActivity    time.Time `json:"last_activity" gorm:"not null;default:CURRENT_TIMESTAMP;index"`
	UserID          string    `json:"user_id" gorm:"size:255;index"`
}

// AgentWorkState tracks whether the agent was actively working
// Used to decide whether to send a continue prompt after restart
type AgentWorkState string

const (
	AgentWorkStateIdle    AgentWorkState = "idle"    // Agent connected but not actively working
	AgentWorkStateWorking AgentWorkState = "working" // Agent actively processing a prompt
	AgentWorkStateDone    AgentWorkState = "done"    // Agent finished its assigned task
)

// Table names
func (SpecTaskExternalAgent) TableName() string {
	return "spec_task_external_agents"
}

type SpecTaskArchiveRequest struct {
	Archived bool `json:"archived"`
	// StopAgent controls whether archiving stops the task's external agent and
	// frees its sandbox. Omitted (nil) means yes. Archiving never kills an agent
	// that is mid-turn unless the caller says so explicitly.
	StopAgent *bool `json:"stop_agent,omitempty"`
	// StopAgentExplicit records that the caller supplied StopAgent. Archiving
	// never kills an agent that is mid-turn unless the caller said so
	// explicitly — see issue #3427.
	StopAgentExplicit bool `json:"-" yaml:"-"`
	// DestroyWorkspace tears the task's desktop down for good instead of
	// stopping it: the container, the session's on-host data and the task's
	// workspace checkout are deleted, so a finished task stops holding disk.
	// Only honoured when the request archives and stop is enabled; the same
	// live-agent guard as stop_agent applies.
	DestroyWorkspace bool `json:"destroy_workspace,omitempty"`
}

// StopAgentEnabled reports whether archiving should stop the task's agent.
// The zero value keeps the historical default (stop), so existing callers and
// clients that do not send the field are unaffected.
func (r SpecTaskArchiveRequest) StopAgentEnabled() bool {
	if r.StopAgent == nil {
		return true
	}
	return *r.StopAgent
}

// DestroysWorkspace reports whether the request asks for the task's desktop to
// be destroyed (workspace included) rather than merely stopped. It only applies
// to an archive that stops the agent: unarchiving, or archiving with
// stop_agent=false, never deletes anything.
func (r SpecTaskArchiveRequest) DestroysWorkspace() bool {
	return r.Archived && r.StopAgentEnabled() && r.DestroyWorkspace
}

// UnmarshalJSON keeps StopAgentExplicit honest: it is true only when the
// request actually carried a stop_agent key, not merely because it defaulted.
func (r *SpecTaskArchiveRequest) UnmarshalJSON(data []byte) error {
	var raw struct {
		Archived         bool  `json:"archived"`
		StopAgent        *bool `json:"stop_agent"`
		DestroyWorkspace bool  `json:"destroy_workspace"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*r = SpecTaskArchiveRequest{
		Archived:          raw.Archived,
		StopAgent:         raw.StopAgent,
		StopAgentExplicit: raw.StopAgent != nil,
		DestroyWorkspace:  raw.DestroyWorkspace,
	}
	return nil
}

// CloneGroup tracks a batch of cloned tasks from the same source
type CloneGroup struct {
	ID                  string    `json:"id" gorm:"primaryKey;size:255"`
	SourceTaskID        string    `json:"source_task_id" gorm:"size:255;index;not null"`
	SourceProjectID     string    `json:"source_project_id" gorm:"size:255;index"`
	SourceTaskName      string    `json:"source_task_name" gorm:"size:500"`
	SourcePrompt        string    `json:"source_prompt" gorm:"type:text"`
	SourceRequirements  string    `json:"source_requirements_spec" gorm:"type:text"`
	SourceTechnicalSpec string    `json:"source_technical_spec" gorm:"type:text"`
	TotalTargets        int       `json:"total_targets"`
	CreatedBy           string    `json:"created_by" gorm:"size:255"`
	CreatedAt           time.Time `json:"created_at"`
}

func (CloneGroup) TableName() string {
	return "clone_groups"
}

// CloneTaskRequest is the request to clone a task to multiple projects
type CloneTaskRequest struct {
	TargetProjectIDs []string                     `json:"target_project_ids"`
	CreateProjects   []CloneTaskCreateProjectSpec `json:"create_projects,omitempty"` // Create new projects for repos
	AutoStart        bool                         `json:"auto_start"`                // Auto-start cloned tasks
	// ConfineAgentKey confines the clones' agent keys to their own task
	// (SpecTask.ConfineAgentKey). A clone of a confined task is always confined.
	ConfineAgentKey bool `json:"confine_agent_key,omitempty"`
}

type CloneTaskCreateProjectSpec struct {
	RepoID string `json:"repo_id"`
	Name   string `json:"name,omitempty"` // Optional, will use repo name if not provided
}

// CloneTaskResponse is the response from cloning a task
type CloneTaskResponse struct {
	CloneGroupID string            `json:"clone_group_id"`
	ClonedTasks  []CloneTaskResult `json:"cloned_tasks"`
	TotalCloned  int               `json:"total_cloned"`
	TotalFailed  int               `json:"total_failed"`
	Errors       []CloneTaskError  `json:"errors,omitempty"`
}

type CloneTaskResult struct {
	TaskID      string `json:"task_id"`
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
	Status      string `json:"status"` // "created", "started", "failed"
}

type CloneTaskError struct {
	ProjectID string `json:"project_id"`
	RepoID    string `json:"repo_id,omitempty"`
	Error     string `json:"error"`
}

// CloneGroupProgress tracks progress of all tasks in a clone group
type CloneGroupProgress struct {
	CloneGroupID    string                   `json:"clone_group_id"`
	SourceTask      *CloneGroupSourceTask    `json:"source_task"`
	Tasks           []CloneGroupTaskProgress `json:"tasks"`
	FullTasks       []SpecTaskWithProject    `json:"full_tasks"` // Full task objects for TaskCard rendering
	TotalTasks      int                      `json:"total_tasks"`
	CompletedTasks  int                      `json:"completed_tasks"`
	ProgressPct     int                      `json:"progress_pct"`
	StatusBreakdown map[string]int           `json:"status_breakdown"` // status -> count
}

// SpecTaskWithProject wraps SpecTask with project name for display
type SpecTaskWithProject struct {
	SpecTask
	ProjectName string `json:"project_name"`
}

type CloneGroupSourceTask struct {
	TaskID      string `json:"task_id"`
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
	Name        string `json:"name"`
}

type CloneGroupTaskProgress struct {
	TaskID      string `json:"task_id"`
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
	Name        string `json:"name"`
	Status      string `json:"status"`
}

// BrowserEgressDirect is the default managed-browser route: the browser uses
// the runner's own uplink like everything else in the session. Every other
// route is a name defined by operator configuration (see browseregress).
const BrowserEgressDirect = "direct"

// EffectiveBrowserEgressRoute maps the empty value (rows created before the
// column existed) to direct.
func EffectiveBrowserEgressRoute(route string) string {
	if route == "" {
		return BrowserEgressDirect
	}
	return route
}
