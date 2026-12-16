package types

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

// Task represents a high-level work unit that can spawn multiple sessions
type Task struct {
	ID          string     `json:"id" gorm:"primaryKey;size:255"`
	Name        string     `json:"name" gorm:"not null;size:255"`
	Description string     `json:"description" gorm:"type:text"`
	TaskType    TaskType   `json:"task_type" gorm:"not null;size:50;index"`
	Status      TaskStatus `json:"status" gorm:"not null;size:50;default:pending;index"`
	Priority    int        `json:"priority" gorm:"default:0;index"` // Lower = higher priority

	// Ownership
	UserID         string `json:"user_id" gorm:"not null;size:255;index"`
	AppID          string `json:"app_id" gorm:"size:255;index"`
	OrganizationID string `json:"organization_id" gorm:"size:255;index"`

	// Configuration
	Config datatypes.JSON `json:"config" gorm:"type:jsonb"`

	// State tracking
	CreatedAt   time.Time  `json:"created_at" gorm:"not null;default:CURRENT_TIMESTAMP;index"`
	UpdatedAt   time.Time  `json:"updated_at" gorm:"not null;default:CURRENT_TIMESTAMP"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`

	// Relationships (loaded via joins, not stored)
	WorkSessions []WorkSession `json:"work_sessions,omitempty" gorm:"foreignKey:TaskID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
}

// WorkSession represents an individual work unit within a task
// Maps 1:1 to a Helix Session
type WorkSession struct {
	ID             string `json:"id" gorm:"primaryKey;size:255"`
	TaskID         string `json:"task_id" gorm:"not null;size:255;index"`
	HelixSessionID string `json:"helix_session_id" gorm:"not null;size:255;uniqueIndex"` // 1:1 mapping

	// Work session details
	Name        string     `json:"name,omitempty" gorm:"size:255"`
	Description string     `json:"description,omitempty" gorm:"type:text"`
	AgentType   AgentType  `json:"agent_type" gorm:"not null;size:50;index"`
	Status      WorkStatus `json:"status" gorm:"not null;size:50;default:pending;index"`

	// Relationships for spawning/branching
	ParentWorkSessionID *string `json:"parent_work_session_id,omitempty" gorm:"size:255;index"`
	SpawnedBySessionID  *string `json:"spawned_by_session_id,omitempty" gorm:"size:255;index"`

	// Configuration
	AgentConfig       datatypes.JSON `json:"agent_config,omitempty" gorm:"type:jsonb"`
	EnvironmentConfig datatypes.JSON `json:"environment_config,omitempty" gorm:"type:jsonb"`

	// State tracking
	CreatedAt   time.Time  `json:"created_at" gorm:"not null;default:CURRENT_TIMESTAMP;index"`
	UpdatedAt   time.Time  `json:"updated_at" gorm:"not null;default:CURRENT_TIMESTAMP"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`

	// Relationships (loaded via joins, not stored)
	Task              *Task             `json:"task,omitempty" gorm:"foreignKey:TaskID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
	HelixSession      *Session          `json:"helix_session,omitempty" gorm:"foreignKey:HelixSessionID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
	ParentWorkSession *WorkSession      `json:"parent_work_session,omitempty" gorm:"foreignKey:ParentWorkSessionID"`
	SpawnedBySession  *WorkSession      `json:"spawned_by_session,omitempty" gorm:"foreignKey:SpawnedBySessionID"`
	ZedThreadMapping  *ZedThreadMapping `json:"zed_thread_mapping,omitempty" gorm:"foreignKey:WorkSessionID"`
}

// ZedThreadMapping maps Zed threads to work sessions (only for agent_type = 'zed_agent')
type ZedThreadMapping struct {
	ID            string `json:"id" gorm:"primaryKey;size:255"`
	WorkSessionID string `json:"work_session_id" gorm:"not null;size:255;uniqueIndex"` // 1:1 mapping
	ZedSessionID  string `json:"zed_session_id" gorm:"not null;size:255;index"`
	ZedThreadID   string `json:"zed_thread_id" gorm:"not null;size:255;index"`

	// Zed-specific configuration
	ProjectPath     string         `json:"project_path,omitempty" gorm:"size:500"`
	WorkspaceConfig datatypes.JSON `json:"workspace_config,omitempty" gorm:"type:jsonb"`

	// Status tracking
	Status         ZedStatus  `json:"status" gorm:"not null;size:50;default:pending;index"`
	LastActivityAt *time.Time `json:"last_activity_at,omitempty"`

	CreatedAt time.Time `json:"created_at" gorm:"not null;default:CURRENT_TIMESTAMP"`
	UpdatedAt time.Time `json:"updated_at" gorm:"not null;default:CURRENT_TIMESTAMP"`

	// Relationships (loaded via joins, not stored)
	WorkSession *WorkSession `json:"work_session,omitempty" gorm:"foreignKey:WorkSessionID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
}

// Add unique constraint for zed_session_id + zed_thread_id combination
func (ZedThreadMapping) TableName() string {
	return "zed_thread_mappings"
}

// Enums

type TaskType string

const (
	TaskTypeInteractive   TaskType = "interactive"    // Long-running, user-driven (e.g., "User does coding")
	TaskTypeBatch         TaskType = "batch"          // Specific deliverable (e.g., "Implement feature X")
	TaskTypeCodingSession TaskType = "coding_session" // Focused session (e.g., "Debug performance issue")
)

// ValidateCodeAgentModelCompatibility rejects model families that cannot be
// used by runtimes with a fixed provider. Other runtimes deliberately remain
// permissive because they support arbitrary OpenAI-compatible providers.
func ValidateCodeAgentModelCompatibility(assistant AssistantConfig) error {
	models := []string{assistant.Model}
	if assistant.GenerationModel != "" {
		models = append(models, assistant.GenerationModel)
	}
	if assistant.ClaudeSubscriptionModel != "" {
		models = append(models, assistant.ClaudeSubscriptionModel)
	}

	for _, model := range models {
		model = strings.TrimSpace(strings.ToLower(model))
		if model == "" {
			continue
		}
		if slash := strings.LastIndex(model, "/"); slash >= 0 {
			model = model[slash+1:]
		}

		switch assistant.CodeAgentRuntime {
		case CodeAgentRuntimeCodexCLI:
			if !strings.HasPrefix(model, "gpt-") && !strings.HasPrefix(model, "codex-") {
				return fmt.Errorf("codex_cli requires a Codex model (gpt-* or codex-*), got %q", model)
			}
		case CodeAgentRuntimeClaudeCode:
			isClaudeAlias := model == "opus" || strings.HasPrefix(model, "opus[") || strings.HasPrefix(model, "opus-") ||
				model == "sonnet" || strings.HasPrefix(model, "sonnet[") || strings.HasPrefix(model, "sonnet-") ||
				model == "haiku" || strings.HasPrefix(model, "haiku[") || strings.HasPrefix(model, "haiku-")
			if !strings.Contains(model, "claude-") && !isClaudeAlias {
				return fmt.Errorf("claude_code requires an Anthropic Claude model, got %q", model)
			}
		}
	}
	return nil
}

type TaskStatus string

const (
	TaskStatusPending   TaskStatus = "pending"
	TaskStatusActive    TaskStatus = "active"
	TaskStatusCompleted TaskStatus = "completed"
	TaskStatusFailed    TaskStatus = "failed"
	TaskStatusCancelled TaskStatus = "cancelled"
)

type AgentType string

const (
	AgentTypeHelixBasic  AgentType = "helix_basic"  // Basic Helix agent
	AgentTypeHelixAgent  AgentType = "helix_agent"  // Standard Helix agent with skills
	AgentTypeZedExternal AgentType = "zed_external" // Zed-integrated agent
)

// CodeAgentRuntime specifies which code agent runtime to use inside Zed.
// This determines how the LLM is configured within the Zed editor.
type CodeAgentRuntime string

const (
	// CodeAgentRuntimeZedAgent uses Zed's built-in agent panel.
	// The LLM is configured via Zed's settings (agent.default_model) and env vars
	// like ANTHROPIC_API_KEY. Works best with Anthropic and OpenAI models.
	CodeAgentRuntimeZedAgent CodeAgentRuntime = "zed_agent"

	// CodeAgentRuntimeQwenCode uses the qwen code agent as a custom agent_server.
	// The LLM is configured via OPENAI_BASE_URL, OPENAI_API_KEY, and OPENAI_MODEL
	// env vars passed to the qwen command. Works with any OpenAI-compatible API.
	// Zed agent name: "qwen"
	CodeAgentRuntimeQwenCode CodeAgentRuntime = "qwen_code"

	// CodeAgentRuntimeClaudeCode uses Claude Code as a custom agent_server.
	// Requires Claude Code CLI to be installed in the container.
	// Zed agent name: "claude"
	CodeAgentRuntimeClaudeCode CodeAgentRuntime = "claude_code"

	// CodeAgentRuntimeGeminiCLI uses Gemini CLI as a custom agent_server.
	// Requires Gemini CLI to be installed in the container.
	// Zed agent name: "gemini"
	CodeAgentRuntimeGeminiCLI CodeAgentRuntime = "gemini_cli"

	// CodeAgentRuntimeCodexCLI uses Codex CLI as a custom agent_server.
	// Requires Codex CLI to be installed in the container.
	// Zed agent name: "codex"
	CodeAgentRuntimeCodexCLI CodeAgentRuntime = "codex_cli"

	// CodeAgentRuntimeGooseCode uses the goose CLI as a custom agent_server.
	// Requires the goose binary to be installed in the container (see
	// Dockerfile.ubuntu-helix's goose-build stage). The LLM is configured
	// via GOOSE_PROVIDER, GOOSE_MODEL, and provider-specific *_API_KEY /
	// *_BASE_URL env vars passed to the goose command.
	// Zed agent name: "goose"
	CodeAgentRuntimeGooseCode CodeAgentRuntime = "goose_code"

	// CodeAgentRuntimeOpenCode uses the opencode CLI as a custom agent_server.
	// Requires the opencode binary to be installed in the container (baked by
	// Dockerfile.ubuntu-helix, optionally overridden per-deployment via the
	// admin OpenCodeVersion setting). The LLM is configured entirely through
	// the OPENCODE_CONFIG_CONTENT env var, which declares a single
	// OpenAI-compatible provider pointing at the Helix proxy.
	// Zed agent name: "opencode"
	CodeAgentRuntimeOpenCode CodeAgentRuntime = "opencode"

	// CodeAgentRuntimeDeepSeekHarness uses DeepSeek Harness (`dsh`) as a custom
	// agent_server. Unlike every other runtime here, upstream ships no ACP
	// subcommand on its product CLI: the ACP server is a separate cordis
	// composition, so Dockerfile.ubuntu-helix installs it under /opt/helix/dsh
	// and exposes it as /usr/local/bin/dsh-acp. The LLM is configured through
	// that composition's env-driven llm-pi-ai route, which points at the Helix
	// OpenAI-compatible proxy.
	// Zed agent name: "dsh"
	CodeAgentRuntimeDeepSeekHarness CodeAgentRuntime = "deepseek_harness"

	// CodeAgentRuntimeAntigravityCLI uses Google's antigravity-acp agent, which
	// Zed installs on demand from the ACP registry, authenticated with the
	// user's Google account subscription. It has no API-key mode.
	// Zed agent name: "antigravity-acp"
	CodeAgentRuntimeAntigravityCLI CodeAgentRuntime = "antigravity_cli"
)

// CodeAgentCredentialType specifies how the code agent authenticates with the LLM provider.
type CodeAgentCredentialType string

const (
	// CodeAgentCredentialTypeAPIKey means the agent uses an API key routed through the Helix proxy.
	// This is the default when the field is empty.
	CodeAgentCredentialTypeAPIKey CodeAgentCredentialType = "api_key"

	// CodeAgentCredentialTypeSubscription means the agent uses OAuth credentials directly
	// (e.g., a Claude subscription). No API key or proxy is needed.
	CodeAgentCredentialTypeSubscription CodeAgentCredentialType = "subscription"
)

// IsSubscription returns true if the credential type is subscription-based (OAuth).
func (c CodeAgentCredentialType) IsSubscription() bool {
	return c == CodeAgentCredentialTypeSubscription
}

// ZedAgentName returns the agent name used in Zed for this runtime.
// This is used when sending open_thread commands to tell Zed which agent to use.
// Zed accepts "zed-agent" as the explicit name for its built-in NativeAgent.
func (r CodeAgentRuntime) ZedAgentName() string {
	switch r {
	case CodeAgentRuntimeQwenCode:
		return "qwen"
	case CodeAgentRuntimeClaudeCode:
		return "claude"
	case CodeAgentRuntimeGeminiCLI:
		return "gemini"
	case CodeAgentRuntimeCodexCLI:
		return "codex"
	case CodeAgentRuntimeOpenCode:
		return "opencode"
	case CodeAgentRuntimeDeepSeekHarness:
		return "dsh"
	case CodeAgentRuntimeGooseCode:
		return "goose"
	case CodeAgentRuntimeAntigravityCLI:
		return "antigravity-acp"
	default: // CodeAgentRuntimeZedAgent or empty
		return "zed-agent"
	}
}

// Helper functions for agent type checking with backward compatibility

// IsAgentMode checks if an assistant is in any agent mode (backward compatible)
func (a *AssistantConfig) IsAgentMode() bool {
	// Ensure migration has happened
	return a.AgentType != AgentTypeHelixBasic
}

// GetAgentType returns the agent type, with fallback to boolean AgentMode
func (a *AssistantConfig) GetAgentType() AgentType {
	// Ensure migration has happened
	return a.AgentType
}

// IsAgentType checks if the assistant is of a specific agent type
func (a *AssistantConfig) IsAgentType(agentType AgentType) bool {
	return a.GetAgentType() == agentType
}

// GetDefaultAgentType returns the default agent type for an app
func (a *AgentHelixConfig) GetDefaultAgentType() AgentType {
	if a.DefaultAgentType != "" {
		return a.DefaultAgentType
	}
	// If no default set, check if any assistant is in agent mode
	for _, assistant := range a.Assistants {
		if assistant.IsAgentMode() {
			return assistant.GetAgentType()
		}
	}
	return AgentTypeHelixBasic
}

type WorkStatus string

const (
	WorkStatusPending   WorkStatus = "pending"
	WorkStatusActive    WorkStatus = "active"
	WorkStatusCompleted WorkStatus = "completed"
	WorkStatusFailed    WorkStatus = "failed"
	WorkStatusCancelled WorkStatus = "cancelled"
)

type ZedStatus string

const (
	ZedStatusPending      ZedStatus = "pending"
	ZedStatusActive       ZedStatus = "active"
	ZedStatusDisconnected ZedStatus = "disconnected"
	ZedStatusCompleted    ZedStatus = "completed"
)

// Request types for API

type TaskCreateRequest struct {
	Name        string                 `json:"name" validate:"required,max=255"`
	Description string                 `json:"description,omitempty"`
	TaskType    TaskType               `json:"task_type" validate:"required,oneof=interactive batch coding_session"`
	Priority    int                    `json:"priority,omitempty"`
	AppID       string                 `json:"app_id,omitempty"`
	Config      map[string]interface{} `json:"config,omitempty"`
}

type TaskUpdateRequest struct {
	Name        string                 `json:"name,omitempty" validate:"omitempty,max=255"`
	Description string                 `json:"description,omitempty"`
	Status      TaskStatus             `json:"status,omitempty" validate:"omitempty,oneof=pending active completed failed cancelled"`
	Priority    int                    `json:"priority,omitempty"`
	Config      map[string]interface{} `json:"config,omitempty"`
}

type WorkSessionCreateRequest struct {
	TaskID              string                 `json:"task_id" validate:"required"`
	Name                string                 `json:"name,omitempty" validate:"omitempty,max=255"`
	Description         string                 `json:"description,omitempty"`
	AgentType           AgentType              `json:"agent_type" validate:"required,oneof=simple helix_agent zed_agent"`
	ParentWorkSessionID string                 `json:"parent_work_session_id,omitempty"`
	AgentConfig         map[string]interface{} `json:"agent_config,omitempty"`
	EnvironmentConfig   map[string]interface{} `json:"environment_config,omitempty"`
}

type WorkSessionUpdateRequest struct {
	Name        string                 `json:"name,omitempty" validate:"omitempty,max=255"`
	Description string                 `json:"description,omitempty"`
	Status      WorkStatus             `json:"status,omitempty" validate:"omitempty,oneof=pending active completed failed cancelled"`
	Config      map[string]interface{} `json:"config,omitempty"`
}

type ZedThreadCreateRequest struct {
	WorkSessionID   string                 `json:"work_session_id" validate:"required"`
	ProjectPath     string                 `json:"project_path,omitempty"`
	WorkspaceConfig map[string]interface{} `json:"workspace_config,omitempty"`
}

type ZedThreadUpdateRequest struct {
	Status          ZedStatus              `json:"status,omitempty" validate:"omitempty,oneof=pending active disconnected completed"`
	ProjectPath     string                 `json:"project_path,omitempty"`
	WorkspaceConfig map[string]interface{} `json:"workspace_config,omitempty"`
}

// Response types

type TaskListResponse struct {
	Tasks []Task `json:"tasks"`
	Total int    `json:"total"`
}

type WorkSessionListResponse struct {
	WorkSessions []WorkSession `json:"work_sessions"`
	Total        int           `json:"total"`
}

type TaskOverviewResponse struct {
	Task             Task          `json:"task"`
	WorkSessionCount int           `json:"work_session_count"`
	ActiveSessions   int           `json:"active_sessions"`
	ZedThreadCount   int           `json:"zed_thread_count"`
	LastActivity     *time.Time    `json:"last_activity,omitempty"`
	WorkSessions     []WorkSession `json:"work_sessions,omitempty"`
}

type WorkSessionDetailResponse struct {
	WorkSession      WorkSession       `json:"work_session"`
	Task             Task              `json:"task"`
	HelixSession     *Session          `json:"helix_session,omitempty"`
	ZedThreadMapping *ZedThreadMapping `json:"zed_thread_mapping,omitempty"`
}

// GORM Hooks for validation and consistency

func (t *Task) BeforeCreate(tx *gorm.DB) error {
	if t.ID == "" {
		t.ID = GenerateTaskID()
	}
	return nil
}

func (w *WorkSession) BeforeCreate(tx *gorm.DB) error {
	if w.ID == "" {
		w.ID = GenerateWorkSessionID()
	}
	return nil
}

func (z *ZedThreadMapping) BeforeCreate(tx *gorm.DB) error {
	if z.ID == "" {
		z.ID = GenerateZedMappingID()
	}
	return nil
}

// Helper functions for ID generation (these would be implemented elsewhere)
// These are just placeholders showing the interface

func GenerateTaskID() string {
	// Implementation would generate a unique task ID
	return "task_" + uuid.New().String()
}

func GenerateWorkSessionID() string {
	// Implementation would generate a unique work session ID
	return "ws_" + uuid.New().String()
}

func GenerateZedMappingID() string {
	// Implementation would generate a unique zed mapping ID
	return "zm_" + uuid.New().String()
}
