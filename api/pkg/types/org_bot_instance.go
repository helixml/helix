package types

import (
	"errors"
	"fmt"
	"slices"
)

// SessionRoleExploratory marks a project's exploratory session. For an org
// bot it is the bot's main session: the one that mounts the bot home, gets
// triggers and is mirrored to the transcript.
const SessionRoleExploratory = "exploratory"

// SessionRoleOrgBotInstance marks a session as an instance of an org bot: an
// extra session with the bot's identity and its own sandbox. It is never the
// bot's main (exploratory) session, so triggers and the transcript mirror
// ignore it.
const SessionRoleOrgBotInstance = "org_bot_instance"

const (
	DefaultBotInstanceDiskSizeGB = 10
	MaxBotInstanceDiskSizeGB     = 1000
	// DefaultBotInstancePidsLimit stops fork bombs. An idle desktop instance
	// already runs ~450 tasks on a 12-core host (thread pools scale with
	// cores), so the limit leaves room for real work on larger hosts.
	DefaultBotInstancePidsLimit = 4096
)

// ErrBotInstanceSubscriptionCredentials rejects a subscription-backed bot for
// instances: a subscription is its owner's personal login, not something to
// share with the untrusted users an instance serves.
var ErrBotInstanceSubscriptionCredentials = errors.New("org bot instances do not support subscription credentials; configure the bot to use API-key credentials")

// BotInstanceDiskSize is the capacity of an instance's home disk in GB.
// Instances created before the size was recorded use the default.
func (m SessionMetadata) BotInstanceDiskSize() int {
	if m.BotInstanceDiskSizeGB == 0 {
		return DefaultBotInstanceDiskSizeGB
	}
	return m.BotInstanceDiskSizeGB
}

// BotInstanceSudo reports whether an instance may escalate with sudo. Desktop
// instances always may: GNOME startup configures devices as root.
func (m SessionMetadata) BotInstanceSudo() bool {
	return m.BotInstanceAllowSudo || m.SandboxRuntime == SandboxRuntimeUbuntuDesktop
}

// Built-in context servers an instance profile can keep. Project MCP servers
// are referenced by their own names.
const (
	InstanceMCPServerBrowser      = "chrome-devtools"
	InstanceMCPServerHelixSession = "helix-session"
	InstanceMCPServerHelixDesktop = "helix-desktop"
	InstanceMCPServerKodit        = "kodit"
	// InstanceMCPServerHelixOrg is the org tools server. It is controlled by
	// BotInstanceProfile.Tools, never listed in MCPServers.
	InstanceMCPServerHelixOrg = "helix"
	// MCPServerHelixViz serves html_render (inline visualizations). Every
	// instance keeps it: it only writes a page into the instance's own chat.
	MCPServerHelixViz = "helix-viz"
	// MCPServerHelixSecrets serves request_secret and consume_secret (inline
	// encrypted credential cards). Every instance keeps it: it only operates on
	// the instance's own session.
	MCPServerHelixSecrets = "helix-secrets"
)

// MCPBackendVisualization is the MCP gateway backend behind MCPServerHelixViz
// (/api/v1/mcp/visualization).
const MCPBackendVisualization = "visualization"

// MCPBackendSecrets is the MCP gateway backend behind MCPServerHelixSecrets
// (/api/v1/mcp/secrets).
const MCPBackendSecrets = "secrets"

// BotInstanceProfile configures the sessions an org bot starts as instances.
// Instances are minimal by default: a browser and the bot's own instructions,
// no helix-org tools, no helix agent skills.
type BotInstanceProfile struct {
	// SandboxRuntime is the default runtime for new instances. Empty means the
	// bot's own runtime.
	SandboxRuntime SandboxRuntime `json:"sandbox_runtime,omitempty"`
	// MCPServers lists the context servers kept in an instance's agent
	// config: built-in names above or the bot project's own MCP servers.
	// Every other server is removed.
	MCPServers []string `json:"mcp_servers"`
	// Tools lists the helix-org tools an instance may call. The served set is
	// Tools ∩ the bot's own tools. Empty removes the org tools server.
	Tools []string `json:"tools"`
	// HelixSkills links the helix-* agent skills. The project repo's own
	// skills are always linked.
	HelixSkills bool `json:"helix_skills,omitempty"`
}

// DefaultBotInstanceProfile is the profile of a bot that never configured one.
func DefaultBotInstanceProfile() BotInstanceProfile {
	return BotInstanceProfile{
		MCPServers: []string{InstanceMCPServerBrowser},
		Tools:      []string{},
	}
}

// Validate checks the fields that don't need the bot or its project.
func (p BotInstanceProfile) Validate() error {
	switch p.SandboxRuntime {
	case "", SandboxRuntimeHeadlessUbuntu, SandboxRuntimeUbuntuDesktop:
	default:
		return fmt.Errorf("instance sandbox_runtime %q is not supported", p.SandboxRuntime)
	}
	if slices.Contains(p.MCPServers, InstanceMCPServerHelixOrg) {
		return fmt.Errorf("the %q MCP server is controlled by instance tools, not mcp_servers", InstanceMCPServerHelixOrg)
	}
	return nil
}
