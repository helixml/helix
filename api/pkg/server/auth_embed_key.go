package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/helixml/helix/api/pkg/types"
)

func (auth *authMiddleware) embedKeyAllows(ctx context.Context, user *types.User, r *http.Request) bool {
	path, ok := strings.CutPrefix(strings.TrimSuffix(r.URL.Path, "/"), "/api/v1/interactions/")
	parts := strings.Split(path, "/")
	if !ok || r.Method != http.MethodPost || len(parts) != 4 || parts[0] == "" ||
		parts[1] != "questions" || parts[2] == "" || (parts[3] != "respond" && parts[3] != "cancel") {
		return embedKeyAllows(user, r)
	}
	if user.SessionID == "" {
		return false
	}
	interaction, err := auth.store.GetInteraction(ctx, parts[0])
	return err == nil && interaction.SessionID == user.SessionID
}

// Authorization for embed API keys.
//
// An embed key (types.APIkeytypeEmbed) is handed to a BROWSER on an untrusted
// page — a candidate or client viewing their own agent chat in an iframe on a
// public site. It must therefore be far weaker than any other credential we
// issue: it may touch a fixed list of paths, and only ever the ONE spec task and
// ONE session recorded on the key.
//
// Why a distinct key type rather than enforcing on the existing SessionID /
// SpecTaskID fields: those are already set on ordinary ephemeral keys
// ("for metrics/attribution", spec_driven_task_service.go), which agent sandboxes
// use for broad API access. Enforcing on them retroactively would break every
// running agent. Opting in with a new type keeps existing behaviour byte for byte.
//
// FAIL CLOSED. Anything not explicitly matched is denied. A missing entry costs
// a visibly broken panel in the embed, which we fix by adding it; the opposite
// default would cost a silent cross-tenant read.
//
// Every subject is bounded HERE, never delegated to the handler. Embed keys for
// a given product are minted for one service account, so "the caller owns this
// session" is true for every visitor about every other visitor. The only
// trustworthy bound is the one recorded on the key itself.

// embedScope is what a matched path is allowed to address.
type embedScope int

const (
	// scopeGlobal: no per-resource id in the path. Safe because the response is
	// about the key's own (service) identity or is public config.
	scopeGlobal embedScope = iota
	// scopeTask: the path segment after /spec-tasks/ must equal key.SpecTaskID.
	scopeTask
	// scopeSession: the path segment after /sessions/ or /external-agents/ must
	// equal key.SessionID.
	scopeSession
)

// embedRule matches a concrete request path.
//
// prefix/suffix rather than a router pattern because this runs inside the auth
// middleware, before mux has parsed vars. `idAfter` names the prefix the scoped
// id follows.
type embedRule struct {
	methods []string // empty = any
	prefix  string
	// suffix follows the scoped id; "" = prefix must match the whole remaining
	// path. A "{}" segment matches exactly one non-empty segment, for ids of
	// sub-resources the handler itself binds to the scoped id.
	suffix string
	scope  embedScope

	// queryParam names a query parameter to read the scoped id from, for
	// endpoints that take their subject there rather than in the path.
	queryParam string
}

// embedRules is the complete allowlist for an embed key.
//
// Deliberately ABSENT, and each for a reason:
//   - /api/v1/spec-tasks (list) — returns every task in the project, i.e. every
//     other candidate's chat. This is the single most important omission.
//   - /api/v1/agents, /api/v1/organizations, /api/v1/projects/... — tenant-wide
//     inventory the embed does not need to render a conversation.
//   - /api/v1/external-agents/{id}/ws/input, /clipboard, /screenshot, the
//     terminal and the workspace-file endpoints — everything that DRIVES or
//     reads the desktop. The video stream is allowed but forced read-only; see
//     desktop_stream_readonly.go.
//   - Every mutation of the task itself (PUT /spec-tasks/{id}, labels, archive,
//     execution-config PATCH, start-planning, pr-proposals decide) — an end user must not be able to
//     re-point or reconfigure the agent run they are talking to.
var embedRules = []embedRule{
	// Bootstrap. The embed page redirects to /login unless /auth/authenticated
	// and /auth/user answer, so these are load-bearing, not optional. They
	// describe the key's own service identity — not any candidate's.
	{methods: []string{"GET"}, prefix: "/api/v1/config", scope: scopeGlobal},
	{methods: []string{"GET"}, prefix: "/api/v1/status", scope: scopeGlobal},
	{methods: []string{"GET"}, prefix: "/api/v1/auth/authenticated", scope: scopeGlobal},
	{methods: []string{"GET"}, prefix: "/api/v1/auth/user", scope: scopeGlobal},

	// The one task this key may read.
	{methods: []string{"GET"}, prefix: "/api/v1/spec-tasks/", scope: scopeTask},
	{methods: []string{"GET"}, prefix: "/api/v1/spec-tasks/", suffix: "/execution-config", scope: scopeTask},
	{methods: []string{"GET"}, prefix: "/api/v1/spec-tasks/", suffix: "/zed-threads", scope: scopeTask},
	{methods: []string{"GET"}, prefix: "/api/v1/spec-tasks/", suffix: "/clone-groups", scope: scopeTask},
	{methods: []string{"GET"}, prefix: "/api/v1/spec-tasks/", suffix: "/attachments", scope: scopeTask},
	// The task's pull request proposals, which the chat polls to show what the
	// agent wants to open. Read only: approving or rejecting one
	// (POST .../pr-proposals/{id}/decide) grants push rights and is an owner's
	// decision, so it has no rule here.
	{methods: []string{"GET"}, prefix: "/api/v1/spec-tasks/", suffix: "/pr-proposals", scope: scopeTask},
	// The task's plan, which the Plan tab renders from its design reviews.
	// Without these the tab reports a published plan as still in progress.
	// Read only: comments, document edits and submitting a review stay denied.
	// Each handler 404s a review that is not this task's (getTaskDesignReview),
	// so {} cannot name another task's review.
	{methods: []string{"GET"}, prefix: "/api/v1/spec-tasks/", suffix: "/design-reviews", scope: scopeTask},
	{methods: []string{"GET"}, prefix: "/api/v1/spec-tasks/", suffix: "/design-reviews/{}", scope: scopeTask},
	{methods: []string{"GET"}, prefix: "/api/v1/spec-tasks/", suffix: "/design-reviews/{}/comments", scope: scopeTask},
	{methods: []string{"GET"}, prefix: "/api/v1/spec-tasks/", suffix: "/design-reviews/{}/comment-queue-status", scope: scopeTask},

	// The one conversation this key may read and post to.
	{methods: []string{"GET"}, prefix: "/api/v1/sessions/", scope: scopeSession},
	{methods: []string{"GET"}, prefix: "/api/v1/sessions/", suffix: "/interactions", scope: scopeSession},
	{methods: []string{"GET"}, prefix: "/api/v1/sessions/", suffix: "/step-info", scope: scopeSession},
	// The session's coding identity, the session-shaped twin of the task's
	// execution-config read above. The PATCH stays denied.
	{methods: []string{"GET"}, prefix: "/api/v1/sessions/", suffix: "/execution-config", scope: scopeSession},
	// Inline visualizations the agent published into this conversation. The
	// handler reads them from this session's own folder only.
	{methods: []string{"GET"}, prefix: "/api/v1/sessions/", suffix: "/visualization", scope: scopeSession},
	{methods: []string{"GET"}, prefix: "/api/v1/sessions/", suffix: "/secret-requests", scope: scopeSession},
	{methods: []string{"POST"}, prefix: "/api/v1/sessions/", suffix: "/secret-requests/{}/submit", scope: scopeSession},
	{methods: []string{"POST"}, prefix: "/api/v1/sessions/", suffix: "/secret-requests/{}/cancel", scope: scopeSession},
	{methods: []string{"POST"}, prefix: "/api/v1/sessions/", suffix: "/cancel", scope: scopeSession},
	{methods: []string{"GET"}, prefix: "/api/v1/external-agents/", suffix: "/file", scope: scopeSession},

	// Watching the agent work. This socket is bidirectional — it carries input
	// as well as video — so allowing it is only safe because the API marks embed
	// connections read-only on the upgrade it sends to the sandbox, which then
	// drops keyboard/mouse/touch. See desktop_stream_readonly.go. Note that
	// /ws/input, the dedicated input socket, has no rule and stays denied.
	{methods: []string{"GET"}, prefix: "/api/v1/external-agents/", suffix: "/ws/stream", scope: scopeSession},

	// Streaming updates. The session id arrives as a query param; checked below.
	{methods: []string{"GET"}, prefix: "/api/v1/ws/user", scope: scopeGlobal},

	// The chat composer's own state. The spec-task UI marks a message "sent" by
	// reconciling against this list, and treats an entry MISSING from it as
	// permanently failed — so neutering it to [] does not merely hide data, it
	// actively breaks the queue. Bounded by the query parameter.
	{methods: []string{"GET"}, prefix: "/api/v1/prompt-history", queryParam: "spec_task_id", scope: scopeTask},

	// Which thread the UI is looking at, and how far the run has got. Both are
	// about the one session/task the key already reads.
	{methods: []string{"POST"}, prefix: "/api/v1/sessions/", suffix: "/foreground-thread", scope: scopeSession},
	{methods: []string{"GET"}, prefix: "/api/v1/spec-tasks/", suffix: "/progress", scope: scopeTask},
}

// Artifact IDs do not encode their task. These routes pass the read-only
// request through so the handler can load the artifact and compare its
// server-recorded SpecTaskID with the key's task.
func embedArtifactReadRequest(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	if strings.HasPrefix(path, "/api/v1/public/artifacts/") {
		id := strings.TrimPrefix(path, "/api/v1/public/artifacts/")
		return id != "" && !strings.Contains(id, "/")
	}
	if strings.HasPrefix(path, "/api/v1/artifacts/") {
		parts := strings.Split(strings.TrimPrefix(path, "/api/v1/artifacts/"), "/")
		return len(parts) == 2 && parts[0] != "" && parts[1] == "download"
	}
	if !strings.HasPrefix(path, "/artifacts/") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(path, "/artifacts/"), "/")
	if len(parts) < 2 || parts[0] == "" {
		return false
	}
	switch parts[1] {
	case "embed":
		return true
	case "document", "download":
		return len(parts) == 2
	default:
		return false
	}
}

// embedInteractiveRules are granted ONLY to interactive embed keys: driving the
// bound session's desktop. Interactive keys are minted for the desktop's own
// operator (a tenant watching and taking over its own agent) — never for a
// public page — and remain confined to their one session like every rule above.
var embedInteractiveRules = []embedRule{
	{methods: []string{"GET", "PATCH"}, prefix: "/api/v1/spec-tasks/", suffix: "/interactive-embed-model", scope: scopeTask},
	{methods: []string{"GET"}, prefix: "/api/v1/sessions/", suffix: "/operator-access", scope: scopeSession},
	{methods: []string{"GET"}, prefix: "/api/v1/external-agents/", suffix: "/ws/input", scope: scopeSession},
	{methods: []string{"GET", "POST"}, prefix: "/api/v1/external-agents/", suffix: "/clipboard", scope: scopeSession},
	// Starting the desktop again once it has stopped (Helix restarted, or the
	// sandbox idled out). Without it the operator sees "Desktop paused" with a
	// Start button that is refused, and has to abandon the run.
	{methods: []string{"POST"}, prefix: "/api/v1/sessions/", suffix: "/resume", scope: scopeSession},
	// Handing the agent a file: the chat's attach button, a long paste the
	// composer turns into an attachment, and a drop onto the desktop all post
	// here, and the file lands in the session's ~/work/incoming. Without it
	// every upload in an embedded chat fails with a 403 while the same upload
	// works on Helix itself. The handler still demands update rights on the
	// session, as it does for the clipboard write above.
	{methods: []string{"POST"}, prefix: "/api/v1/external-agents/", suffix: "/upload", scope: scopeSession},
}

// embedBodyRules covers endpoints whose subject is in the JSON body rather than
// the path or query.
//
// These MUST be enforced here rather than left to the handler. Every Find AI
// embed key is minted for the same service account — one owner for every
// candidate's chat — so a handler that authorizes "does this user own the
// session/task" authorizes every visitor for every other visitor's
// conversation. The bound has to come from the key, and the key only knows one
// session and one task.
//
// The path is matched exactly and the verdict is final: a request to one of
// these paths is never re-examined against embedRules.
var embedBodyRules = []embedBodyRule{
	// Sending a message directly.
	{method: "POST", path: "/api/v1/sessions/chat", field: "session_id", scope: scopeSession},

	// Sending a message via the composer's queue — what the spec-task UI
	// actually does. The sync IS the dispatch: syncPromptHistory kicks
	// processPendingPromptsForIdleSessions for the spec task named here, which
	// is why this is a write bounded on spec_task_id and not a read.
	{method: "POST", path: "/api/v1/prompt-history/sync", field: "spec_task_id", scope: scopeTask},
}

// embedBodyRule matches an exact path and reads the scoped id from a top-level
// string field of the JSON body.
type embedBodyRule struct {
	method string
	path   string
	field  string
	scope  embedScope
}

// embedNeutered maps paths the embed SPA *requires* to the empty response it
// should get instead of the real data.
//
// NEUTER, DON'T DENY. The spec-task page is an internal UI: it eagerly loads
// tenant inventory (organizations, agents, the project's task list) before it
// will render anything. Returning 403 breaks the page — the account context
// gives up and routes away, which is what a first attempt at this actually did.
// Returning an empty success satisfies the page and leaks nothing.
//
// `/spec-tasks` matters most: it is the enumeration path that would otherwise
// hand one visitor every other visitor's conversation. An empty list is strictly
// better than a denial here, because it is both safe AND lets the page work.
//
// Keys are exact paths (query strings are ignored); prefixes ending in "/"
// match any single trailing segment.
var embedNeutered = map[string]string{
	"/api/v1/spec-tasks":                "[]",
	"/api/v1/organizations":             "[]",
	"/api/v1/agents":                    "[]",
	"/api/v1/claude-subscriptions":      "[]",
	"/api/v1/codex-subscriptions":       "[]",
	"/api/v1/antigravity-subscriptions": "[]",
	"/api/v1/oauth/providers":           "[]",
	"/api/v1/oauth/connections":         "[]",
	"/api/v1/provider-endpoints":        "[]",
	"/api/v1/providers/detect-local":    "[]",
}

// embedNeuteredPrefixes covers id-bearing paths, which cannot be exact-matched.
// The response is an empty object because the SPA reads fields off these.
var embedNeuteredPrefixes = []string{
	"/api/v1/projects/",
	"/api/v1/users/",
}

// embedNeuteredResponse returns the body to serve instead of real data, if any.
func embedNeuteredResponse(r *http.Request) (string, bool) {
	path := strings.TrimSuffix(r.URL.Path, "/")
	if body, ok := embedNeutered[path]; ok {
		return body, true
	}
	for _, p := range embedNeuteredPrefixes {
		if strings.HasPrefix(path, p) {
			// Nested reads under these (labels, repositories, …) are equally
			// inventory; an empty list keeps list-shaped consumers happy.
			if strings.Count(strings.TrimPrefix(path, p), "/") > 0 {
				return "[]", true
			}
			return "{}", true
		}
	}
	return "", false
}

// embedKeyAllows reports whether an embed-key request may proceed.
func embedKeyAllows(user *types.User, r *http.Request) bool {
	path := strings.TrimSuffix(r.URL.Path, "/")
	if path == "" {
		return false
	}
	// A key with NOTHING bound to it can address nothing.
	//
	// Either binding is enough, and each confines on its own: the scopeTask
	// rules compare against user.SpecTaskID and the scopeSession rules against
	// user.SessionID, and embedSubjectInScope rejects an empty id. So a
	// session-only key (no task) silently fails every task rule, and vice
	// versa — there is no need to know which kind of key this is here.
	//
	// Session-only keys exist for org bot INSTANCES, which are bare sessions
	// (session_role = org_bot_instance) with no spec task behind them. Their
	// chat is embedded exactly as a task's is, through /embed/session.
	if user.SpecTaskID == "" && user.SessionID == "" {
		return false
	}
	if user.SpecTaskID != "" && embedArtifactReadRequest(r) {
		return true
	}

	// The websocket carries its subject as a query parameter rather than a path
	// segment, so bound it explicitly. Without this an embed key could subscribe
	// to another candidate's session stream.
	if path == "/api/v1/ws/user" {
		if sid := r.URL.Query().Get("session_id"); sid != "" && sid != user.SessionID {
			return false
		}
	}

	// Body-scoped paths are decided here and nowhere else — matching one is a
	// final verdict, so a denial can't be rescued by a later path rule.
	for _, rule := range embedBodyRules {
		if !strings.EqualFold(rule.method, r.Method) || path != rule.path {
			continue
		}
		id, ok := embedBodySubject(r, rule.field)
		if !ok {
			return false
		}
		return embedSubjectInScope(user, rule.scope, id)
	}

	rules := embedRules
	if user.EmbedInteractive {
		rules = append(append([]embedRule{}, embedRules...), embedInteractiveRules...)
	}
	for _, rule := range rules {
		if !rule.matchesMethod(r.Method) {
			continue
		}
		id, ok := rule.match(path)
		if !ok {
			continue
		}
		if rule.queryParam != "" {
			id = r.URL.Query().Get(rule.queryParam)
		}
		if embedSubjectInScope(user, rule.scope, id) {
			return true
		}
	}
	return false
}

// embedSubjectInScope reports whether an id the request named is the one the
// key is bound to. An empty id is always out of scope: "unspecified" must not
// mean "unrestricted".
func embedSubjectInScope(user *types.User, scope embedScope, id string) bool {
	switch scope {
	case scopeGlobal:
		return true
	case scopeTask:
		return id != "" && id == user.SpecTaskID
	case scopeSession:
		return id != "" && user.SessionID != "" && id == user.SessionID
	}
	return false
}

// embedMaxBodyPeek caps what we will buffer to vet a request body. Chat prompts
// and queue syncs are text; anything larger is not something an embed sends.
const embedMaxBodyPeek = 1 << 20 // 1 MiB

// embedBodySubject reads one top-level string field from a JSON body without
// consuming it, returning ok=false if the body cannot be vetted.
//
// The middleware runs before any handler, so the body is always restored — the
// handler downstream must see exactly the bytes the client sent.
func embedBodySubject(r *http.Request, field string) (string, bool) {
	if r.Body == nil {
		return "", false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, embedMaxBodyPeek+1))
	// Put the body back whatever happens next, so the request stays intact for
	// the handler on the allow path.
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil || len(body) > embedMaxBodyPeek {
		return "", false
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return "", false
	}
	raw, ok := fields[field]
	if !ok {
		return "", false
	}
	var id string
	if err := json.Unmarshal(raw, &id); err != nil {
		return "", false
	}
	return id, true
}

func (rule embedRule) matchesMethod(method string) bool {
	if len(rule.methods) == 0 {
		return true
	}
	for _, m := range rule.methods {
		if strings.EqualFold(m, method) {
			return true
		}
	}
	return false
}

// match reports whether path fits the rule, returning the scoped id segment.
//
// The id must be a single segment: a rule for /api/v1/spec-tasks/{id} must not
// match /api/v1/spec-tasks/{id}/something-else, or a suffix rule's protection
// would be bypassable by appending a path.
func (rule embedRule) match(path string) (string, bool) {
	if !strings.HasPrefix(path, rule.prefix) {
		return "", false
	}
	rest := strings.TrimPrefix(path, rule.prefix)

	if rule.suffix == "" {
		// Whole remaining path is the id (or empty for a fixed path).
		if strings.Contains(rest, "/") {
			return "", false
		}
		return rest, true
	}
	id, tail, found := strings.Cut(rest, "/")
	if !found || id == "" || !embedTailMatches("/"+tail, rule.suffix) {
		return "", false
	}
	return id, true
}

// embedTailMatches reports whether tail has exactly the segments of pattern,
// where a "{}" pattern segment matches one non-empty segment.
func embedTailMatches(tail, pattern string) bool {
	got, want := strings.Split(tail, "/"), strings.Split(pattern, "/")
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if want[i] == "{}" {
			if got[i] == "" {
				return false
			}
		} else if got[i] != want[i] {
			return false
		}
	}
	return true
}
