package types

import (
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/datatypes"
)

// ParseSandboxMaxSandboxes parses the runner's MAX_SANDBOXES value.
// -1 means unlimited; 0 or empty means the runner did not set a limit.
func ParseSandboxMaxSandboxes(value string) (int, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, true
	}
	maxSandboxes, err := strconv.Atoi(value)
	if err != nil || maxSandboxes < -1 {
		return 0, false
	}
	return maxSandboxes, true
}

// ParseSandboxPlacementDisabled parses the runner's SANDBOX_PLACEMENT_DISABLED
// value. Empty means false. An unparsable value returns (true, false): fail
// closed, because an operator who tried to set it wants no sandboxes there.
func ParseSandboxPlacementDisabled(value string) (bool, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return false, true
	}
	disabled, err := strconv.ParseBool(value)
	if err != nil {
		return true, false
	}
	return disabled, true
}

// SandboxRuntime identifies the type of sandbox to create.
type SandboxRuntime string

const (
	// SandboxRuntimeUbuntuDesktop is the full Ubuntu desktop image used for
	// dev containers, but with no Zed/agent autoboot — a clean desktop the
	// user can stream into and exec commands inside.
	SandboxRuntimeUbuntuDesktop SandboxRuntime = "ubuntu-desktop"

	// SandboxRuntimeHeadlessUbuntu selects an Ubuntu runtime without a GUI.
	// Standalone sandboxes use the configured lightweight image; spec tasks use
	// the Helix agent toolchain image without compositor or streaming services.
	SandboxRuntimeHeadlessUbuntu SandboxRuntime = "headless-ubuntu"
)

// SandboxPurposeWebService marks the single long-lived sandbox that hosts a
// project's web service. The provisioner mounts the per-project durable data
// dir at /data for sandboxes with this purpose.
const SandboxPurposeWebService = "web-service"

// Column limits for user-derived sandbox fields. Postgres varchar(n) counts
// characters, so values are bounded by rune count with TruncateRunes. Keep in
// sync with the gorm size tags on Sandbox.
const (
	SandboxNameMaxLen     = 512
	SandboxOrgBotIDMaxLen = 128
)

// TruncateRunes bounds s to max runes so it fits a varchar(max) column. With
// ellipsis, a truncated value ends in "…" (still max runes in total). Invalid
// UTF-8 is replaced first so the result is always valid.
func TruncateRunes(s string, max int, ellipsis bool) string {
	if max <= 0 {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	keep := max
	if ellipsis {
		keep = max - 1
	}
	runes := []rune(s)
	out := string(runes[:keep])
	if ellipsis {
		out += "…"
	}
	return out
}

// SandboxStatus reflects lifecycle state of a sandbox.
type SandboxStatus string

const (
	SandboxStatusPending  SandboxStatus = "pending"
	SandboxStatusRunning  SandboxStatus = "running"
	SandboxStatusStopping SandboxStatus = "stopping"
	SandboxStatusStopped  SandboxStatus = "stopped"
	SandboxStatusFailed   SandboxStatus = "failed"
)

// Sandbox is a user-created ephemeral container managed via the Sandboxes API.
// Sandboxes are scoped to an organization and never persisted across deletion.
type Sandbox struct {
	ID             string `json:"id" gorm:"primaryKey"`
	Name           string `json:"name" gorm:"size:512;index"` // SandboxNameMaxLen
	OrganizationID string `json:"organization_id" gorm:"size:64;index;not null"`
	// ProjectID is optional. When set, the sandbox is associated with a
	// specific project for organisational/UI grouping purposes; nothing in the
	// lifecycle path branches on it. Empty means org-scoped only.
	ProjectID     string         `json:"project_id,omitempty" gorm:"size:64;index"`
	Owner         string         `json:"owner" gorm:"size:64;index;not null"`
	Runtime       SandboxRuntime `json:"runtime" gorm:"size:64;not null"`
	Image         string         `json:"image" gorm:"size:255"`
	Status        SandboxStatus  `json:"status" gorm:"size:32;index;not null"`
	StatusMessage string         `json:"status_message,omitempty" gorm:"size:1024"`

	VCPUs    int `json:"vcpus" gorm:"not null;default:1"`
	MemoryMB int `json:"memory_mb" gorm:"not null;default:2048"`

	// Persistent indicates that the sandbox should mount a persistent
	// workspace volume (so files survive across reboots/restarts of the
	// underlying container). Non-persistent sandboxes use the container's
	// ephemeral filesystem only.
	Persistent bool `json:"persistent" gorm:"not null;default:false"`

	// HostDeviceID is the RevDial device ID of the hydra host that runs the
	// underlying container. Empty until the controller schedules it.
	HostDeviceID string `json:"host_device_id,omitempty" gorm:"size:255;index"`
	ContainerID  string `json:"container_id,omitempty" gorm:"size:255"`

	// Purpose is an optional marker describing what the sandbox is used for.
	// Empty for ordinary agent/dev sandboxes. "web-service" marks the single
	// long-lived sandbox that hosts a project's web service; the provisioner
	// uses it to bind-mount the per-project durable data dir at /data.
	Purpose string `json:"purpose,omitempty" gorm:"size:32;index"`

	// SessionID links the row to the Helix session that owns the container,
	// for sandboxes whose container is provisioned by the external-agent
	// executor rather than by sandbox.Controller.provision (spec-task
	// desktops, exploratory sessions, subscription desktops). The row exists
	// so those containers are metered, quota-checked and visible in the
	// Sandboxes UI on the same terms as user-created sandboxes.
	//
	// Non-empty is the discriminator for "session-backed": hydra registers
	// every operation for such a container under the session id, so callers
	// must route hydra ops via HydraOpsID() rather than the row id.
	SessionID string `json:"session_id,omitempty" gorm:"size:64;index"`

	// SpecTaskID is the spec task that owns the session, when there is one.
	// Denormalised from the session purely so the Sandboxes list can link back
	// to the task without joining through sessions.
	SpecTaskID string `json:"spec_task_id,omitempty" gorm:"size:64;index"`

	// OrgBotID is the helix-org bot whose session owns this container, when
	// there is one. Denormalised from the session (org_worker_id) so the bot
	// detail and the Sandboxes list can link both ways without joining sessions.
	OrgBotID string `json:"org_bot_id,omitempty" gorm:"size:128;index"` // SandboxOrgBotIDMaxLen

	// Display fields apply to desktop runtimes.
	DisplayWidth  int `json:"display_width,omitempty"`
	DisplayHeight int `json:"display_height,omitempty"`
	DisplayFPS    int `json:"display_fps,omitempty"`

	Env  datatypes.JSON `json:"env,omitempty" gorm:"type:jsonb"`
	Tags datatypes.JSON `json:"tags,omitempty" gorm:"type:jsonb"`

	// TimeoutSeconds is the lifetime in seconds; ExpiresAt = CreatedAt + TimeoutSeconds.
	TimeoutSeconds int `json:"timeout_seconds" gorm:"not null;default:3600"`

	CreatedAt            time.Time  `json:"created_at" gorm:"index"`
	UpdatedAt            time.Time  `json:"updated_at"`
	StartedAt            *time.Time `json:"started_at,omitempty"`
	StoppedAt            *time.Time `json:"stopped_at,omitempty"`
	BillingLastChargedAt *time.Time `json:"billing_last_charged_at,omitempty" gorm:"index"`
	ExpiresAt            *time.Time `json:"expires_at,omitempty" gorm:"index"`
	DeletedAt            *time.Time `json:"deleted_at,omitempty" gorm:"index"`
}

// TableName tells GORM which table to use.
func (Sandbox) TableName() string {
	return "sandboxes"
}

// SessionBacked reports whether the underlying container is provisioned and
// torn down by the external-agent executor instead of sandbox.Controller.
func (s *Sandbox) SessionBacked() bool {
	return s != nil && s.SessionID != ""
}

// HydraOpsID is the key hydra filed the container under. Controller-managed
// sandboxes are created with the row id as their hydra session id; session-
// backed ones use the Helix session id.
func (s *Sandbox) HydraOpsID() string {
	if s.SessionBacked() {
		return s.SessionID
	}
	return s.ID
}

// CreateSandboxRequest is the API payload for POST /organizations/{org}/sandboxes.
type CreateSandboxRequest struct {
	Name string `json:"name,omitempty"`
	// HostDeviceID pins internal replacement workflows to the host that owns
	// their persistent data. Public API payloads cannot set it.
	HostDeviceID string `json:"-"`
	// Runtime selects one of the operator-configured runtimes
	// (e.g. "headless-ubuntu", "node22", "ubuntu-desktop"). Mutually
	// exclusive with Image.
	Runtime SandboxRuntime `json:"runtime,omitempty"`
	// Image is an optional explicit Docker image override. Only honoured
	// when the operator has set HELIX_SANDBOX_ALLOW_CUSTOM_IMAGE=true.
	// Mutually exclusive with Runtime.
	Image          string            `json:"image,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	Tags           map[string]string `json:"tags,omitempty"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty"`
	VCPUs          int               `json:"vcpus,omitempty"`
	MemoryMB       int               `json:"memory_mb,omitempty"`
	DisplayWidth   int               `json:"display_width,omitempty"`
	DisplayHeight  int               `json:"display_height,omitempty"`
	DisplayFPS     int               `json:"display_fps,omitempty"`
	// ProjectID optionally associates the sandbox with a project the caller
	// belongs to. Empty means org-scoped only.
	ProjectID string `json:"project_id,omitempty"`
	// Persistent makes the sandbox keep a workspace mount across container
	// restarts. Files written under /home/retro/work survive teardown until
	// the sandbox is explicitly deleted.
	Persistent bool `json:"persistent,omitempty"`
	// Purpose is an optional marker (e.g. "web-service") that selects extra
	// provisioning behaviour. Empty for ordinary sandboxes. Not settable via
	// the public REST API — set internally by the web-service controller.
	Purpose string `json:"purpose,omitempty"`
}

// UpdateSandboxRequest is the API payload for PATCH /sandboxes/{id}.
type UpdateSandboxRequest struct {
	Name           *string            `json:"name,omitempty"`
	TimeoutSeconds *int               `json:"timeout_seconds,omitempty"`
	Tags           *map[string]string `json:"tags,omitempty"`
}

// BeginSandboxSessionRequest opens the billing/quota record for a container
// that the external-agent executor is about to provision itself. Lives in
// types so the executor and the sandbox controller can talk without either
// importing the other.
type BeginSandboxSessionRequest struct {
	SessionID      string
	OrganizationID string
	Owner          string
	ProjectID      string
	SpecTaskID     string
	OrgBotID       string
	Name           string
	Runtime        SandboxRuntime
	VCPUs          int
	MemoryMB       int
	DisplayWidth   int
	DisplayHeight  int
	DisplayFPS     int
}

// SandboxListResponse is the API response for GET /organizations/{org}/sandboxes.
type SandboxListResponse struct {
	Sandboxes []*Sandbox `json:"sandboxes"`
	Total     int        `json:"total"`
}

// SandboxCommandStatus reflects state of an exec'd command inside a sandbox.
type SandboxCommandStatus string

const (
	SandboxCommandStatusPending  SandboxCommandStatus = "pending"
	SandboxCommandStatusRunning  SandboxCommandStatus = "running"
	SandboxCommandStatusFinished SandboxCommandStatus = "finished"
	SandboxCommandStatusFailed   SandboxCommandStatus = "failed"
	SandboxCommandStatusKilled   SandboxCommandStatus = "killed"
)

// SandboxCommand is the in-memory representation of a command run via
// POST /sandboxes/{id}/commands. Not persisted in the database — the source
// of truth lives in hydra for the lifetime of the sandbox.
type SandboxCommand struct {
	ID         string               `json:"id"`
	SandboxID  string               `json:"sandbox_id"`
	Cmd        string               `json:"cmd"`
	Args       []string             `json:"args,omitempty"`
	Cwd        string               `json:"cwd,omitempty"`
	Env        map[string]string    `json:"env,omitempty"`
	Sudo       bool                 `json:"sudo,omitempty"`
	Detached   bool                 `json:"detached,omitempty"`
	Status     SandboxCommandStatus `json:"status"`
	ExitCode   *int                 `json:"exit_code,omitempty"`
	StartedAt  time.Time            `json:"started_at"`
	FinishedAt *time.Time           `json:"finished_at,omitempty"`
	// Stdout/Stderr are only populated for non-detached commands that
	// completed before the response was returned.
	Stdout string `json:"stdout,omitempty"`
	Stderr string `json:"stderr,omitempty"`
}

// RunSandboxCommandRequest is the body for POST /sandboxes/{id}/commands.
type RunSandboxCommandRequest struct {
	Cmd      string            `json:"cmd"`
	Args     []string          `json:"args,omitempty"`
	Cwd      string            `json:"cwd,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	Sudo     bool              `json:"sudo,omitempty"`
	Detached bool              `json:"detached,omitempty"`
	// TimeoutSeconds is per-command timeout. Defaults to 60s if 0 and !detached.
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
}

// SandboxFileEntry describes a single entry returned by the directory list endpoint.
type SandboxFileEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	Mode    string `json:"mode"`
	ModTime string `json:"mod_time"`
}

// SandboxFileListResponse is the response for GET /sandboxes/{id}/files/list.
type SandboxFileListResponse struct {
	Path    string             `json:"path"`
	Entries []SandboxFileEntry `json:"entries"`
}

// SandboxRun is one continuous interval a sandbox's container was running.
// A session-backed row is reopened on every restart, overwriting its
// started/stopped timestamps, so runtime history lives here instead: one row
// per start, closed when the sandbox stops, fails, is deleted or resized.
// Usage reports runtime from these rows whether or not compute is billed.
type SandboxRun struct {
	ID             string         `json:"id" gorm:"primaryKey"`
	SandboxID      string         `json:"sandbox_id" gorm:"size:64;index;not null"`
	OrganizationID string         `json:"organization_id" gorm:"size:64;index:idx_sandbox_runs_org_started;not null"`
	Runtime        SandboxRuntime `json:"runtime" gorm:"size:64;not null"`
	VCPUs          int            `json:"vcpus" gorm:"not null;default:1"`
	StartedAt      time.Time      `json:"started_at" gorm:"index:idx_sandbox_runs_org_started;not null"`
	// StoppedAt is nil while the container is still running.
	StoppedAt *time.Time `json:"stopped_at,omitempty" gorm:"index"`
}

func (SandboxRun) TableName() string {
	return "sandbox_runs"
}
