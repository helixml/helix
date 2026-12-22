package services

import (
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	giteagit "code.gitea.io/gitea/modules/git"
	"code.gitea.io/gitea/modules/git/gitcmd"
	"github.com/gorilla/mux"
	"github.com/helixml/helix/api/pkg/store"
	"github.com/helixml/helix/api/pkg/system"
	"github.com/helixml/helix/api/pkg/types"
	"github.com/rs/zerolog/log"
)

type TriggerManager interface {
	ProcessGitPushEvent(ctx context.Context, specTask *types.SpecTask, repo *types.GitRepository, commitHash string) error
}

// AuthorizationToRepositoryFunc is the function signature for authorization checks
type AuthorizationToRepositoryFunc func(ctx context.Context, user *types.User, repository *types.GitRepository, action types.Action) error

// SpecTaskMessageSender is a function type for sending messages to spec task agents.
// Returns (requestID, interactionID, error).
//
// The fourth string is a notifyUserID (empty = no extra notification). interrupt=true
// tells the agent to cancel its current turn before processing — use it for reactive
// feedback like design-review comments; use false for system-driven instructions.
type SpecTaskMessageSender func(ctx context.Context, task *types.SpecTask, message string, notifyUserID string, interrupt bool) (string, string, error)

// SpecTaskMessageEnqueuer enqueues a message onto the session-scoped prompt
// queue for a spec task's canonical planning session and returns once the row is
// persisted (delivery is async — the poller dispatches when the agent is idle,
// or cancels-then-sends for interrupt=true). notifyUserID, when non-empty, is
// the user the response should be streamed to (design-review commenter).
//
// This is the single sender abstraction for pkg/services callers; it replaces
// SpecTaskMessageSender's immediate direct dispatch.
type SpecTaskMessageEnqueuer func(ctx context.Context, task *types.SpecTask, message string, notifyUserID string, provenance types.TurnProvenance) error

// BranchRestriction holds the result of checking branch permissions for an API key
type BranchRestriction struct {
	IsAgentKey      bool     // True if this is a session-scoped agent key
	AllowedBranches []string // The branches the agent can push to
	ErrorMessage    string   // Set if the agent is not allowed to push at all
}

// setNoCacheHeaders sets HTTP headers to prevent caching of git protocol responses.
func setNoCacheHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-cache, max-age=0, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "Fri, 01 Jan 1980 00:00:00 GMT")
}

// flushingWriter wraps an http.ResponseWriter to flush after each write.
type flushingWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
}

func newFlushingWriter(w http.ResponseWriter) *flushingWriter {
	fw := &flushingWriter{w: w}
	if f, ok := w.(http.Flusher); ok {
		fw.flusher = f
	}
	return fw
}

func (fw *flushingWriter) Write(p []byte) (n int, err error) {
	n, err = fw.w.Write(p)
	if fw.flusher != nil && n > 0 {
		fw.flusher.Flush()
	}
	return
}

// GitHTTPServer provides HTTP access to git repositories using native git.
// This replaces the go-git based implementation for better performance and reliability.
// Bounded waits for the per-repo lock. A pull only needs the lock for its
// optional upstream pre-sync, so it gives up quickly and serves local data.
// Variables so tests can shorten them.
var (
	uploadPackLockWait    = 5 * time.Second
	uploadPackSyncTimeout = 30 * time.Second
	uploadPackSyncBackoff = 2 * time.Minute
	// uploadPackSyncFreshness is how long after a successful full mirror sync
	// pulls are served from the mirror without fetching upstream again. Without
	// it every upload-pack (two per clone) refetched all branches: a client
	// re-cloning every few seconds turned into one upstream fetch per request.
	// 30s caps that at two fetches a minute per repo, while a change made
	// upstream (outside Helix) is at most 30s late, less than it takes a person
	// to switch from the forge to Helix. Pushes through Helix don't wait on it:
	// the mirror already holds them.
	uploadPackSyncFreshness = 30 * time.Second
	receivePackLockWait     = 60 * time.Second
)

type GitHTTPServer struct {
	store            store.Store
	gitRepoService   *GitRepositoryService
	serverBaseURL    string
	authTokenHeader  string
	enablePush       bool
	enablePull       bool
	maxRepoSize      int64
	requestTimeout   time.Duration
	testMode         bool
	authorizeFn      AuthorizationToRepositoryFunc
	triggerManager   TriggerManager
	attentionService *AttentionService
	prProposals      *PRProposalService
	// onDefaultBranchPush, when set, is invoked asynchronously after a
	// successful receive-pack on the repository's default branch. The
	// project-web-service auto-deploy hook uses this to trigger
	// webservice.Controller.Redeploy on the user pushing to main.
	onDefaultBranchPush func(ctx context.Context, repoID, branch, userID string)
	wg                  sync.WaitGroup
}

// SetAttentionService sets the attention service for emitting human-needed events.
func (s *GitHTTPServer) SetAttentionService(svc *AttentionService) {
	s.attentionService = svc
}

// SetPRProposals wires the PR proposal flow: approved proposals extend an
// agent's push allowlist, and pushes to their branches open the PRs.
func (s *GitHTTPServer) SetPRProposals(svc *PRProposalService) {
	s.prProposals = svc
}

// SetOnDefaultBranchPush installs the post-receive hook that fires
// (in a goroutine) after every successful push to a repo's default
// branch. Used by the api server to wire up the web-service auto-deploy.
func (s *GitHTTPServer) SetOnDefaultBranchPush(fn func(ctx context.Context, repoID, branch, userID string)) {
	s.onDefaultBranchPush = fn
}

// NotifyDefaultBranchMerged fires the default-branch hook after the server
// itself merged into an internal repo's default branch (Accept, auto-merge).
// Those merges move the ref without a receive-pack, so without this the
// web-service auto-deploy only ran for direct pushes to main. External repos
// are skipped: their merge is pushed upstream and deployed from there.
func (s *GitHTTPServer) NotifyDefaultBranchMerged(repo *types.GitRepository, branch, userID string) {
	if s == nil || s.onDefaultBranchPush == nil || repo == nil || repo.IsExternal || branch == "" || branch != repo.DefaultBranch {
		return
	}
	go s.onDefaultBranchPush(context.Background(), repo.ID, branch, userID)
}

// GitHTTPServerConfig holds configuration for the git HTTP server
type GitHTTPServerConfig struct {
	ServerBaseURL   string        `json:"server_base_url"`
	AuthTokenHeader string        `json:"auth_token_header"`
	EnablePush      bool          `json:"enable_push"`
	EnablePull      bool          `json:"enable_pull"`
	MaxRepoSize     int64         `json:"max_repo_size"`
	RequestTimeout  time.Duration `json:"request_timeout"`
}

// NewGitHTTPServer creates a new native git HTTP server
func NewGitHTTPServer(
	store store.Store,
	gitRepoService *GitRepositoryService,
	config GitHTTPServerConfig,
	authorizeFn AuthorizationToRepositoryFunc,
	triggerManager TriggerManager,
) *GitHTTPServer {
	// Note: gitcmd is already initialized by GitRepositoryService.Initialize()
	// which is called before NewGitHTTPServer. The initGitCmd function in
	// git_repository_service.go handles the initialization idempotently.
	return &GitHTTPServer{
		store:           store,
		gitRepoService:  gitRepoService,
		serverBaseURL:   config.ServerBaseURL,
		authTokenHeader: config.AuthTokenHeader,
		enablePush:      config.EnablePush,
		enablePull:      config.EnablePull,
		maxRepoSize:     config.MaxRepoSize,
		requestTimeout:  config.RequestTimeout,
		authorizeFn:     authorizeFn,
		triggerManager:  triggerManager,
	}
}

func (s *GitHTTPServer) SetTestMode(enabled bool) {
	s.testMode = enabled
}

// RegisterRoutes registers the git HTTP routes
func (s *GitHTTPServer) RegisterRoutes(router *mux.Router) {
	// Git smart HTTP protocol endpoints
	gitRouter := router.PathPrefix("/git").Subrouter()
	gitRouter.Use(s.gzipDecompressMiddleware)
	gitRouter.Use(s.authMiddleware)

	// info/refs - ref advertisement
	gitRouter.HandleFunc("/{repo_id}/info/refs", s.handleInfoRefs).Methods("GET")

	// git-upload-pack - clone/fetch
	gitRouter.HandleFunc("/{repo_id}/git-upload-pack", s.handleUploadPack).Methods("POST")

	// git-receive-pack - push
	gitRouter.HandleFunc("/{repo_id}/git-receive-pack", s.handleReceivePack).Methods("POST")

	// Clone info endpoint (for UI)
	gitRouter.HandleFunc("/{repo_id}/clone-info", s.handleCloneInfo).Methods("GET")

	// Repository status endpoint
	gitRouter.HandleFunc("/{repo_id}/status", s.handleRepositoryStatus).Methods("GET")
}

func (s *GitHTTPServer) gzipDecompressMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Encoding") == "gzip" {
			gz, err := gzip.NewReader(r.Body)
			if err != nil {
				http.Error(w, "Failed to decompress request", http.StatusBadRequest)
				return
			}
			defer gz.Close()
			r.Body = gz
			r.Header.Del("Content-Encoding")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *GitHTTPServer) GetCloneURL(repositoryID string) string {
	baseURL := strings.TrimSuffix(s.serverBaseURL, "/")
	return fmt.Sprintf("%s/git/%s", baseURL, repositoryID)
}

func (s *GitHTTPServer) GetCloneInstructions(repositoryID string, apiKey string) string {
	cloneURL := s.GetCloneURL(repositoryID)
	return fmt.Sprintf("git clone %s\n\n# Use your API key as the password when prompted", cloneURL)
}

// authMiddleware handles authentication for git requests
func (s *GitHTTPServer) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.Info().Str("method", r.Method).Str("path", r.URL.Path).Str("remote_addr", r.RemoteAddr).Msg("Git HTTP request received")

		apiKey := s.extractAPIKey(r)
		if apiKey == "" {
			log.Warn().Str("method", r.Method).Str("path", r.URL.Path).Msg("Git request missing API key")
			w.Header().Set("WWW-Authenticate", `Basic realm="Helix Git"`)
			http.Error(w, "Authentication required", http.StatusUnauthorized)
			return
		}

		user, keyRecord, err := s.validateAPIKeyAndGetUser(r.Context(), apiKey)
		if err != nil {
			log.Warn().Err(err).Msg("Invalid API key")
			http.Error(w, "Invalid API key", http.StatusUnauthorized)
			return
		}
		if err := user.AccountAccessError(); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		if !s.keyTypeAllowsGit(r, keyRecord) {
			log.Warn().
				Str("path", r.URL.Path).
				Str("key_type", string(keyRecord.Type)).
				Str("session_id", keyRecord.SessionID).
				Msg("Git request denied for restricted API key")
			http.Error(w, "this API key may not access this repository", http.StatusForbidden)
			return
		}

		log.Info().Str("path", r.URL.Path).Str("user_id", user.ID).Msg("Git request authenticated")

		ctx := context.WithValue(r.Context(), "user", user)
		ctx = context.WithValue(ctx, "api_key", apiKey)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *GitHTTPServer) extractAPIKey(r *http.Request) string {
	// Check Authorization header (Basic auth)
	if auth := r.Header.Get("Authorization"); auth != "" {
		if strings.HasPrefix(auth, "Basic ") {
			payload, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(auth, "Basic "))
			if err == nil {
				parts := strings.SplitN(string(payload), ":", 2)
				if len(parts) == 2 {
					return s.extractRawAPIKey(parts[1])
				}
			}
		}
	}

	// Check custom header
	if s.authTokenHeader != "" {
		if token := r.Header.Get(s.authTokenHeader); token != "" {
			return s.extractRawAPIKey(token)
		}
	}

	return ""
}

func (s *GitHTTPServer) validateAPIKeyAndGetUser(ctx context.Context, apiKey string) (*types.User, *types.ApiKey, error) {
	rawKey := s.extractRawAPIKey(apiKey)
	if rawKey == "" || strings.HasPrefix(rawKey, types.HashedAPIKeyPrefix) {
		return nil, nil, fmt.Errorf("invalid API key")
	}

	// Use the correct query type for GetAPIKey
	apiKeyRecord, err := s.store.GetAPIKey(ctx, &types.ApiKey{Key: rawKey})
	if err != nil {
		return nil, nil, fmt.Errorf("invalid API key: %w", err)
	}

	// Use the correct query type for GetUser
	user, err := s.store.GetUser(ctx, &store.GetUserQuery{ID: apiKeyRecord.Owner})
	if err != nil {
		return nil, nil, fmt.Errorf("user not found: %w", err)
	}
	// Carry the key's scope so repository authorization confines a
	// project-scoped key to its project and an org-scoped key to its
	// organization, as the API auth middleware does. No non-personal key
	// carries its owner's global admin there either.
	user.APIKeyType = apiKeyRecord.Type
	if apiKeyRecord.AppID != nil && apiKeyRecord.AppID.Valid {
		user.AppID = apiKeyRecord.AppID.String
	}
	user.ProjectID = apiKeyRecord.ProjectID
	user.SpecTaskID = apiKeyRecord.SpecTaskID
	user.SessionID = apiKeyRecord.SessionID
	user.TaskConfined = apiKeyRecord.TaskConfined
	user.OrganizationID = apiKeyRecord.OrganizationID
	if !apiKeyRecord.IsPersonal() {
		user.Admin = false
	}

	return user, apiKeyRecord, nil
}

// keyTypeAllowsGit applies the restricted key types to git, which does its
// own authentication and would otherwise treat every key as its owner.
//   - Embed keys live in a browser on an untrusted page and never need git.
//   - A bot instance key may only clone and fetch its own project's
//     repositories: its sandbox reads untrusted input, and the repository is
//     operator-authored, so pushing and every other repository are denied.
//   - A key bound to a sandbox outside any project has no repositories of
//     its own, so it would otherwise reach every repository of its owner.
//   - So has a session key for a session outside any project (a plain chat's
//     desktop): its desktop clones only a project's repositories. A helix-org
//     worker's session key is the exception: the worker registers and
//     attaches its organization's repositories as its hiring user.
func (s *GitHTTPServer) keyTypeAllowsGit(r *http.Request, key *types.ApiKey) bool {
	// App keys act for one agent and never reach git, whether or not the type
	// field was set.
	if key.Type == types.APIkeytypeApp ||
		(key.AppID != nil && key.AppID.Valid && key.AppID.String != "") {
		return false
	}
	if key.ProjectID == "" && system.IsSandboxID(key.SessionID) {
		return false
	}
	if s.isConfinedSessionKey(r.Context(), key) {
		return false
	}
	switch key.Type {
	case types.APIkeytypeAPI, types.APIkeytypeNone:
		return true
	case types.APIkeytypeBotInstance:
		return s.botInstanceGitAllows(r, key)
	default:
		// Fail closed: embed keys and any unknown type never reach git.
		return false
	}
}

// isConfinedSessionKey reports whether key is an ordinary API key bound to a
// session with no project, other than a helix-org worker's. It fails closed:
// a key whose session cannot be loaded is confined.
func (s *GitHTTPServer) isConfinedSessionKey(ctx context.Context, key *types.ApiKey) bool {
	if key.ProjectID != "" || key.SessionID == "" || system.IsSandboxID(key.SessionID) {
		return false
	}
	if key.AppID != nil && key.AppID.Valid && key.AppID.String != "" {
		return false
	}
	if key.Type != types.APIkeytypeAPI && key.Type != "" {
		return false
	}
	session, err := s.store.GetSession(ctx, key.SessionID)
	if err != nil || session == nil {
		return true
	}
	return session.Metadata.OrgWorkerID == ""
}

func (s *GitHTTPServer) botInstanceGitAllows(r *http.Request, key *types.ApiKey) bool {
	repoID := mux.Vars(r)["repo_id"]
	if repoID == "" || key.ProjectID == "" {
		return false
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	readOnly := (r.Method == http.MethodGet && strings.HasSuffix(path, "/info/refs") &&
		r.URL.Query().Get("service") == "git-upload-pack") ||
		(r.Method == http.MethodPost && strings.HasSuffix(path, "/git-upload-pack"))
	if !readOnly {
		return false
	}
	repos, err := s.store.ListGitRepositories(r.Context(), &types.ListGitRepositoriesRequest{ProjectID: key.ProjectID})
	if err != nil {
		log.Warn().Err(err).Str("project_id", key.ProjectID).Msg("List project repositories for bot instance git access")
		return false
	}
	for _, repo := range repos {
		if repo.ID == repoID {
			return true
		}
	}
	return false
}

func (s *GitHTTPServer) extractRawAPIKey(apiKey string) string {
	if strings.HasPrefix(apiKey, "Bearer ") {
		return strings.TrimPrefix(apiKey, "Bearer ")
	}
	return apiKey
}

// getRepoPath gets the local filesystem path for a repository
func (s *GitHTTPServer) getRepoPath(ctx context.Context, repoID string) (string, *types.GitRepository, error) {
	repo, err := s.gitRepoService.GetRepository(ctx, repoID)
	if err != nil {
		return "", nil, fmt.Errorf("repository not found: %w", err)
	}

	if repo.LocalPath == "" {
		return "", nil, fmt.Errorf("repository has no local path")
	}

	if _, err := os.Stat(repo.LocalPath); os.IsNotExist(err) {
		return "", nil, fmt.Errorf("repository path does not exist: %s", repo.LocalPath)
	}

	return repo.LocalPath, repo, nil
}

// prepareGitCmd creates a git command for the given service using string literals
// This follows gitea's pattern to ensure type safety with internal.CmdArg
func (s *GitHTTPServer) prepareGitCmd(service string, advertiseRefs bool) *gitcmd.Command {
	switch service {
	case "git-upload-pack":
		if advertiseRefs {
			return gitcmd.NewCommand("upload-pack").AddArguments("--stateless-rpc", "--advertise-refs")
		}
		return gitcmd.NewCommand("upload-pack").AddArguments("--stateless-rpc")
	case "git-receive-pack":
		if advertiseRefs {
			return gitcmd.NewCommand("receive-pack").AddArguments("--stateless-rpc", "--advertise-refs")
		}
		return gitcmd.NewCommand("receive-pack").AddArguments("--stateless-rpc")
	default:
		return nil
	}
}

// handleInfoRefs handles GET /info/refs (ref advertisement)
func (s *GitHTTPServer) handleInfoRefs(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["repo_id"]
	service := r.URL.Query().Get("service")
	user := s.getUser(r)

	log.Info().Str("repo_id", repoID).Str("service", service).Str("user_id", user.ID).Msg("Handling info/refs request")

	if service != "git-upload-pack" && service != "git-receive-pack" {
		http.Error(w, "Invalid service", http.StatusBadRequest)
		return
	}

	// Check access based on service type
	if service == "git-upload-pack" {
		if !s.enablePull || !s.hasReadAccess(r.Context(), user, repoID) {
			http.Error(w, "Access denied", http.StatusForbidden)
			return
		}
	} else if service == "git-receive-pack" {
		if !s.enablePush || !s.hasWriteAccess(r.Context(), user, repoID) {
			http.Error(w, "Access denied", http.StatusForbidden)
			return
		}
	}

	repoPath, _, err := s.getRepoPath(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get repository path")
		http.Error(w, "Repository not found", http.StatusNotFound)
		return
	}

	// Build git command using the helper that uses string literals
	cmd := s.prepareGitCmd(service, true)
	if cmd == nil {
		http.Error(w, "Invalid service", http.StatusBadRequest)
		return
	}

	// Set up environment
	environ := append(os.Environ(), gitcmd.CommonGitCmdEnvs()...)
	if protocol := r.Header.Get("Git-Protocol"); protocol != "" {
		environ = append(environ, "GIT_PROTOCOL="+protocol)
	}

	// Run git command and capture output using RunOpts
	stdout, _, err := cmd.AddDynamicArguments(".").RunStdBytes(r.Context(), &gitcmd.RunOpts{
		Dir: repoPath,
		Env: environ,
	})
	if err != nil {
		log.Error().Err(err).Msg("Failed to advertise references")
		http.Error(w, "Failed to get references", http.StatusInternalServerError)
		return
	}

	// Write response with proper headers
	w.Header().Set("Content-Type", fmt.Sprintf("application/x-%s-advertisement", service))
	setNoCacheHeaders(w)

	// Write packet header
	pktLine := fmt.Sprintf("# service=%s\n", service)
	pktLen := fmt.Sprintf("%04x", len(pktLine)+4)
	w.Write([]byte(pktLen + pktLine))
	w.Write([]byte("0000")) // flush packet

	// Write refs
	w.Write(stdout)

	log.Info().Str("repo_id", repoID).Str("service", service).Msg("Sent advertised references")
}

// handleUploadPack handles POST /git-upload-pack (clone/fetch)
func (s *GitHTTPServer) handleUploadPack(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["repo_id"]
	user := s.getUser(r)

	log.Info().Str("repo_id", repoID).Str("user_id", user.ID).Int64("content_length", r.ContentLength).Msg("Handling upload-pack request")

	if !s.enablePull || !s.hasReadAccess(r.Context(), user, repoID) {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}

	// Validate Content-Type (following gitea's pattern)
	expectedContentType := "application/x-git-upload-pack-request"
	if r.Header.Get("Content-Type") != expectedContentType {
		log.Warn().Str("expected", expectedContentType).Str("got", r.Header.Get("Content-Type")).Msg("Invalid Content-Type for upload-pack")
		http.Error(w, "Invalid Content-Type", http.StatusBadRequest)
		return
	}

	repoPath, repo, err := s.getRepoPath(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Msg("Failed to get repository path")
		http.Error(w, "Failed to access repository", http.StatusInternalServerError)
		return
	}

	if repo != nil && repo.ExternalURL != "" {
		s.syncBeforePull(r.Context(), repo)
	}

	// Handle GZIP-encoded request body (following gitea's pattern)
	reqBody := r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		var gzErr error
		reqBody, gzErr = gzip.NewReader(reqBody)
		if gzErr != nil {
			log.Error().Err(gzErr).Msg("Failed to create gzip reader")
			http.Error(w, "Failed to decompress request", http.StatusBadRequest)
			return
		}
	}

	// Set response headers
	w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
	w.Header().Set("Connection", "Keep-Alive")
	w.Header().Set("Transfer-Encoding", "chunked")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	setNoCacheHeaders(w)

	// Build git command: git upload-pack --stateless-rpc .
	// Using string literals for gitcmd.NewCommand to satisfy internal.CmdArg type
	cmd := gitcmd.NewCommand("upload-pack").
		AddArguments("--stateless-rpc").
		AddDynamicArguments(".")

	// Set up environment
	environ := append(os.Environ(), gitcmd.CommonGitCmdEnvs()...)
	if protocol := r.Header.Get("Git-Protocol"); protocol != "" {
		environ = append(environ, "GIT_PROTOCOL="+protocol)
	}

	// Use flushing writer for streaming
	fw := newFlushingWriter(w)

	// Run git upload-pack with stdin/stdout piped to HTTP
	err = cmd.Run(r.Context(), &gitcmd.RunOpts{
		Dir:    repoPath,
		Env:    environ,
		Stdin:  reqBody,
		Stdout: fw,
	})
	if err != nil {
		if !isContextCanceledOrKilled(err) {
			log.Error().Err(err).Msg("Upload-pack failed")
		}
		return
	}

	log.Info().Str("repo_id", repoID).Msg("Upload-pack completed")
}

// syncBeforePull refreshes an external repository's mirror from upstream
// before a pull is served. It is best-effort: the pull is served from the local
// mirror when the mirror synced recently, the upstream failed recently, the
// repo lock is held (e.g. an upstream push is still running), or the sync
// fails or times out.
func (s *GitHTTPServer) syncBeforePull(ctx context.Context, repo *types.GitRepository) {
	if s.gitRepoService.UpstreamFailedWithin(repo.ID, uploadPackSyncBackoff) {
		log.Info().Str("repo_id", repo.ID).Msg("Upstream failed recently - serving pull from local mirror without upstream sync")
		return
	}
	if s.gitRepoService.UpstreamSyncedWithin(repo.ID, uploadPackSyncFreshness) {
		log.Debug().Str("repo_id", repo.ID).Msg("Mirror synced recently - serving pull without upstream sync")
		return
	}

	// Serialize with concurrent pushes and syncs.
	lock := s.gitRepoService.GetRepoLock(repo.ID)
	if err := lock.LockTimeout(ctx, uploadPackLockWait); err != nil {
		log.Warn().Err(err).Str("repo_id", repo.ID).Msg("Repository busy - serving pull from local mirror without upstream sync")
		return
	}
	defer lock.Unlock()
	// Concurrent pulls queue on the lock behind the first one's sync; they are
	// served from what it fetched.
	if s.gitRepoService.UpstreamSyncedWithin(repo.ID, uploadPackSyncFreshness) {
		log.Debug().Str("repo_id", repo.ID).Msg("Mirror synced while waiting for the lock - serving pull without upstream sync")
		return
	}

	log.Info().Str("repo_id", repo.ID).Str("external_url", RedactURLCredentials(repo.ExternalURL)).Msg("Syncing from upstream before serving pull")
	syncCtx, cancel := context.WithTimeout(ctx, uploadPackSyncTimeout)
	defer cancel()
	if err := s.gitRepoService.SyncAllBranches(syncCtx, repo.ID, true); err != nil {
		log.Warn().Err(err).Str("repo_id", repo.ID).Msg("Failed to sync from upstream before pull - serving cached data")
		return
	}
	log.Info().Str("repo_id", repo.ID).Msg("Successfully synced from upstream before pull")
}

// handleReceivePack handles POST /git-receive-pack (push)
func (s *GitHTTPServer) handleReceivePack(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["repo_id"]
	user := s.getUser(r)

	log.Info().Str("repo_id", repoID).Str("user_id", user.ID).Int64("content_length", r.ContentLength).Msg("Handling receive-pack request")

	if !s.enablePush || !s.hasWriteAccess(r.Context(), user, repoID) {
		http.Error(w, "Access denied", http.StatusForbidden)
		return
	}

	// Validate Content-Type (following gitea's pattern)
	expectedContentType := "application/x-git-receive-pack-request"
	if r.Header.Get("Content-Type") != expectedContentType {
		log.Warn().Str("expected", expectedContentType).Str("got", r.Header.Get("Content-Type")).Msg("Invalid Content-Type for receive-pack")
		http.Error(w, "Invalid Content-Type", http.StatusBadRequest)
		return
	}

	repoPath, repo, err := s.getRepoPath(r.Context(), repoID)
	if err != nil {
		log.Error().Err(err).Msg("Failed to get repository path")
		http.Error(w, "Failed to access repository", http.StatusInternalServerError)
		return
	}

	// Resolve agent branch restrictions before external synchronization. A
	// planning session whose only writable branch is helix-specs must not depend
	// on external repository credentials to publish its local plan.
	apiKey := s.extractAPIKey(r)
	restriction, err := s.getBranchRestrictionForAPIKey(r.Context(), apiKey, repoID)
	if err != nil {
		// Without the key record we cannot tell whether this is a restricted
		// agent key, so refuse rather than push unrestricted.
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get branch restriction for API key")
		http.Error(w, "Push denied: could not resolve push permissions; try again", http.StatusServiceUnavailable)
		return
	}
	if restriction != nil && restriction.IsAgentKey && restriction.ErrorMessage != "" {
		log.Error().Str("repo_id", repoID).Str("error", restriction.ErrorMessage).Msg("Agent push denied")
		http.Error(w, "Push denied: "+restriction.ErrorMessage, http.StatusForbidden)
		return
	}
	planningOnlyPush := restriction != nil &&
		restriction.IsAgentKey &&
		len(restriction.AllowedBranches) == 1 &&
		restriction.AllowedBranches[0] == SpecsBranchName

	// Acquire repo lock to serialize all git operations on this repository.
	// This prevents race conditions where a concurrent read (with force sync)
	// could overwrite commits between receive-pack and upstream push.
	// The lock MUST be held for the entire push flow: sync -> receive-pack -> upstream push.
	lock := s.gitRepoService.GetRepoLock(repoID)
	if err := lock.LockTimeout(r.Context(), receivePackLockWait); err != nil {
		log.Warn().Err(err).Str("repo_id", repoID).Msg("Repository busy - rejecting push")
		http.Error(w, "Repository busy syncing with upstream, retry shortly", http.StatusServiceUnavailable)
		return
	}
	defer lock.Unlock()

	// If this is an external repository, sync from upstream BEFORE accepting the push.
	// This keeps mirrored branches current; SyncAllBranches deliberately excludes
	// the local-authoritative helix-specs branch.
	if repo != nil && repo.ExternalURL != "" && !planningOnlyPush {
		log.Info().Str("repo_id", repoID).Str("external_url", RedactURLCredentials(repo.ExternalURL)).Msg("Syncing from upstream before accepting push")
		if err := s.gitRepoService.SyncAllBranches(r.Context(), repoID, true); err != nil {
			log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to sync from upstream - rejecting push")
			http.Error(w, "Conflict: "+err.Error(), http.StatusConflict)
			return
		}
		log.Info().Str("repo_id", repoID).Msg("Successfully synced from upstream before push")
	} else if planningOnlyPush {
		log.Debug().Str("repo_id", repoID).Msg("Skipping external sync for local-authoritative planning push")
	}

	// Handle GZIP-encoded request body (following gitea's pattern)
	reqBody := r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		var gzErr error
		reqBody, gzErr = gzip.NewReader(reqBody)
		if gzErr != nil {
			log.Error().Err(gzErr).Msg("Failed to create gzip reader")
			http.Error(w, "Failed to decompress request", http.StatusBadRequest)
			return
		}
	}

	// Get branches before push to detect what changed (for post-push processing)
	branchesBefore := s.getBranchHashes(repoPath)

	// Set response headers
	w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
	w.Header().Set("Connection", "Keep-Alive")
	w.Header().Set("Transfer-Encoding", "chunked")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	setNoCacheHeaders(w)

	// Build git command: git receive-pack --stateless-rpc .
	cmd := gitcmd.NewCommand("receive-pack").
		AddArguments("--stateless-rpc").
		AddDynamicArguments(".")

	// Set up environment
	environ := append(os.Environ(), gitcmd.CommonGitCmdEnvs()...)
	if protocol := r.Header.Get("Git-Protocol"); protocol != "" {
		environ = append(environ, "GIT_PROTOCOL="+protocol)
	}

	// Check branch restrictions for agent API keys BEFORE running receive-pack.
	// Pass allowed branches via env var so the pre-receive hook can enforce them.
	if restriction != nil && restriction.IsAgentKey {
		if len(restriction.AllowedBranches) > 0 {
			// Pass allowed branches to pre-receive hook via environment variable
			environ = append(environ, "HELIX_ALLOWED_BRANCHES="+strings.Join(restriction.AllowedBranches, ","))
			log.Info().Str("repo_id", repoID).Strs("allowed_branches", restriction.AllowedBranches).Msg("Agent branch restriction set for pre-receive hook")
		}
	}

	// Use flushing writer for streaming
	fw := newFlushingWriter(w)

	// Run git receive-pack with stdin/stdout piped to HTTP
	// Note: We sync from upstream before receive-pack (above), so the agent's push
	// should be fast-forward. Non-fast-forward pushes will be rejected by git.
	err = cmd.Run(r.Context(), &gitcmd.RunOpts{
		Dir:    repoPath,
		Env:    environ,
		Stdin:  reqBody,
		Stdout: fw,
	})
	if err != nil {
		if !isContextCanceledOrKilled(err) {
			log.Error().Err(err).Msg("Receive-pack failed")
		}
		return
	}

	// Detect pushed branches by comparing before/after
	// Returns map[branch]isForce where isForce=true means force push detected
	branchesAfter := s.getBranchHashes(repoPath)
	pushedBranchesMap := s.detectChangedBranches(repoPath, branchesBefore, branchesAfter)

	// Extract branch names for logging
	pushedBranches := make([]string, 0, len(pushedBranchesMap))
	for branch := range pushedBranchesMap {
		pushedBranches = append(pushedBranches, branch)
	}

	log.Info().Str("repo_id", repoID).Strs("pushed_branches", pushedBranches).Msg("Receive-pack completed")

	// Fire the project-web-service auto-deploy hook (if installed) for
	// every push that touched the repo's default branch. Detached so a
	// slow deploy never blocks the git client's response.
	if s.onDefaultBranchPush != nil && repo != nil && repo.DefaultBranch != "" {
		if _, hit := pushedBranchesMap[repo.DefaultBranch]; hit {
			var deployUserID string
			if pushUser := s.getUser(r); pushUser != nil {
				deployUserID = pushUser.ID
			}
			go s.onDefaultBranchPush(context.Background(), repoID, repo.DefaultBranch, deployUserID)
		}
	}

	// Note: Branch restrictions for agent API keys are now enforced by the pre-receive hook
	// via the HELIX_ALLOWED_BRANCHES environment variable set above. No post-receive
	// rollback is needed - unauthorized pushes are rejected before refs are updated.

	// For external repos, push to upstream synchronously.
	// IMPORTANT: We use a background context here because the git client may disconnect
	// after receiving the successful receive-pack response. At this point, HTTP response
	// headers have already been sent, so we cannot signal mirrored-branch failures to the
	// client. Mirrored branches are rolled back, while helix-specs remains available from
	// Helix and upstream publication is best-effort.
	if len(pushedBranchesMap) > 0 && repo != nil && repo.ExternalURL != "" {
		log.Debug().Str("repo_id", repoID).Int("branch_count", len(pushedBranchesMap)).Msg("Starting external push with detached context")

		// Resolve the acting user for push credentials: use the actor's OAuth
		// token so the push is attributed correctly on GitHub.
		//
		// Walk the phase chain from most to least recent:
		//   ImplementationApprovedBy — user clicked "Open PR"
		//   SpecApprovedBy           — user approved specs and moved task to implementation
		//   PlanningStartedBy        — user kicked off planning (first phase that can push to helix-specs)
		//
		// Using the latest actor available means agent-initiated pushes at
		// any phase carry a real user identity rather than anonymous creds.
		var pushUserID string
		var pushTaskID string
		if restriction != nil && restriction.IsAgentKey {
			rawKey := s.extractRawAPIKey(apiKey)
			if keyRecord, err := s.store.GetAPIKey(context.Background(), &types.ApiKey{Key: rawKey}); err == nil && keyRecord.SpecTaskID != "" {
				pushTaskID = keyRecord.SpecTaskID
				if pushTask, err := s.store.GetSpecTask(context.Background(), keyRecord.SpecTaskID); err == nil {
					pushUserID = pushTask.ImplementationApprovedBy
					if pushUserID == "" {
						pushUserID = pushTask.SpecApprovedBy
					}
					if pushUserID == "" {
						pushUserID = pushTask.PlanningStartedBy
					}
				}
			}
		}

		// helix-specs is served from Helix, so its upstream publication must not
		// keep the client (and every other git operation on the repo) waiting.
		// The goroutine takes the repo lock once this handler releases it.
		for branch, isForce := range pushedBranchesMap {
			if isLocalAuthoritativeBranch(branch) {
				s.wg.Add(1)
				go s.publishLocalAuthoritativeBranch(repoID, branch, isForce, pushUserID)
			}
		}

		upstreamPushFailed := false
		var pushErr error
		for branch, isForce := range pushedBranchesMap {
			if isLocalAuthoritativeBranch(branch) {
				continue
			}

			// Create per-branch timeout so later branches don't get starved
			branchCtx, branchCancel := context.WithTimeout(context.Background(), 90*time.Second)

			log.Info().Str("repo_id", repoID).Str("branch", branch).Bool("force", isForce).Msg("Pushing branch to upstream")
			err := s.gitRepoService.PushBranchToRemote(branchCtx, repoID, branch, isForce, pushUserID)
			branchCancel()

			if err != nil {
				log.Error().Err(err).Str("repo_id", repoID).Str("branch", branch).Bool("force", isForce).Msg("Failed to push branch to upstream - rolling back")
				upstreamPushFailed = true
				pushErr = err
				break
			}
			log.Info().Str("repo_id", repoID).Str("branch", branch).Bool("force", isForce).Msg("Successfully pushed branch to upstream")
		}

		if upstreamPushFailed {
			rollbackBranches := make([]string, 0, len(pushedBranches))
			retainedBranches := make([]string, 0, 1)
			for _, branch := range pushedBranches {
				if isLocalAuthoritativeBranch(branch) {
					retainedBranches = append(retainedBranches, branch)
				} else {
					rollbackBranches = append(rollbackBranches, branch)
				}
			}
			log.Warn().Str("repo_id", repoID).Strs("branches", rollbackBranches).Msg("Rolling back mirrored refs due to upstream push failure")
			s.rollbackBranchRefs(repoPath, branchesBefore, rollbackBranches)
			// Persist a structured error on the task so the failure is surfaced
			// instead of silently rolled back after the client already got 200.
			s.recordPushError(context.Background(), pushTaskID, repo, pushUserID, pushErr)
			pushedBranches = retainedBranches
			if len(pushedBranches) == 0 {
				return
			}
		} else {
			// External push succeeded, or only best-effort helix-specs publication
			// failed. Clear stale blocking errors because local data is available.
			s.clearPushError(context.Background(), pushTaskID)
		}
	}

	// Trigger post-push hooks asynchronously
	if len(pushedBranches) > 0 && repo != nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.handlePostPushHook(context.Background(), repoID, repo.LocalPath, pushedBranches)
		}()
	}
}

// specsPublishTimeout bounds a background helix-specs publication, including
// the wait for the repo lock held by the push that triggered it.
const specsPublishTimeout = 10 * time.Minute

// publishLocalAuthoritativeBranch pushes a local-authoritative branch upstream in
// the background. Failures are logged and recorded on the repository; the commit
// stays in Helix and is retried by startup recovery or the next push.
func (s *GitHTTPServer) publishLocalAuthoritativeBranch(repoID, branch string, force bool, userID string) {
	defer s.wg.Done()
	ctx, cancel := context.WithTimeout(context.Background(), specsPublishTimeout)
	defer cancel()

	lock := s.gitRepoService.GetRepoLock(repoID)
	if err := lock.LockContext(ctx); err != nil {
		log.Warn().Err(err).Str("repo_id", repoID).Str("branch", branch).Msg("Upstream publication skipped; repository lock not acquired")
		return
	}
	defer lock.Unlock()

	if err := s.gitRepoService.PushBranchToRemote(ctx, repoID, branch, force, userID); err != nil {
		log.Warn().Err(err).Str("repo_id", repoID).Str("branch", branch).Msg("Upstream publication failed; retained local-authoritative branch")
		return
	}
	log.Info().Str("repo_id", repoID).Str("branch", branch).Msg("Published local-authoritative branch to upstream")
}

// isContextCanceledOrKilled checks if the error is due to context cancellation or process being killed
func isContextCanceledOrKilled(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	errStr := err.Error()
	return strings.Contains(errStr, "signal: killed") || strings.Contains(errStr, "context canceled")
}

// getBranchHashes returns a map of branch names to their current commit hashes
func (s *GitHTTPServer) getBranchHashes(repoPath string) map[string]string {
	result := make(map[string]string)

	stdout, _, err := gitcmd.NewCommand("for-each-ref").
		AddArguments("--format=%(refname:short) %(objectname)").
		AddDynamicArguments("refs/heads/").
		RunStdString(context.Background(), &gitcmd.RunOpts{
			Dir: repoPath,
		})
	if err != nil {
		return result
	}

	for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, " ", 2)
		if len(parts) == 2 {
			result[parts[0]] = parts[1]
		}
	}

	return result
}

// detectChangedBranches compares before/after branch hashes to find changed branches.
// Returns a map of branch name -> isForce (true if force push detected).
// A force push is detected when the old commit is NOT an ancestor of the new commit.
func (s *GitHTTPServer) detectChangedBranches(repoPath string, before, after map[string]string) map[string]bool {
	result := make(map[string]bool)
	for branch, newHash := range after {
		oldHash, existed := before[branch]
		if !existed || oldHash != newHash {
			isForce := false
			if existed && oldHash != "" {
				// Check if old commit is ancestor of new commit (fast-forward)
				// If NOT ancestor, this is a force push
				_, _, err := gitcmd.NewCommand("merge-base", "--is-ancestor").
					AddDynamicArguments(oldHash, newHash).
					RunStdString(context.Background(), &gitcmd.RunOpts{Dir: repoPath})
				if err != nil {
					// merge-base --is-ancestor returns non-zero if not ancestor
					isForce = true
					log.Info().
						Str("branch", branch).
						Str("old_hash", oldHash).
						Str("new_hash", newHash).
						Msg("Force push detected: old commit is not ancestor of new commit")
				}
			}
			result[branch] = isForce
		}
	}
	return result
}

// rollbackBranchRefs restores branch refs to their previous state using native git
func (s *GitHTTPServer) rollbackBranchRefs(repoPath string, previousHashes map[string]string, branches []string) {
	for _, branch := range branches {
		refName := "refs/heads/" + branch
		if prevHash, existed := previousHashes[branch]; existed {
			// Branch existed before - restore to previous hash
			_, _, err := gitcmd.NewCommand("update-ref").
				AddDynamicArguments(refName, prevHash).
				RunStdString(context.Background(), &gitcmd.RunOpts{
					Dir: repoPath,
				})
			if err != nil {
				log.Error().Err(err).Str("branch", branch).Str("hash", prevHash).Msg("Failed to rollback branch ref")
			} else {
				log.Info().Str("branch", branch).Str("hash", prevHash).Msg("Rolled back branch ref")
			}
		} else {
			// Branch was newly created - delete it
			_, _, err := gitcmd.NewCommand("update-ref").
				AddArguments("-d").
				AddDynamicArguments(refName).
				RunStdString(context.Background(), &gitcmd.RunOpts{
					Dir: repoPath,
				})
			if err != nil {
				log.Error().Err(err).Str("branch", branch).Msg("Failed to remove newly created branch ref")
			} else {
				log.Info().Str("branch", branch).Msg("Removed newly created branch ref")
			}
		}
	}
}

// recordPushError persists a structured PushError on the spec task after a
// user-initiated external push failed and its refs were rolled back. This is the
// signal the board/agent reads instead of silently reporting success. Best-effort:
// logs and returns on any error rather than failing the (already-completed) push.
func (s *GitHTTPServer) recordPushError(ctx context.Context, taskID string, repo *types.GitRepository, actingUserID string, pushErr error) {
	if taskID == "" || repo == nil {
		return
	}
	task, err := s.store.GetSpecTask(ctx, taskID)
	if err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Could not load spec task to record push error")
		return
	}
	rawMsg := ""
	if pushErr != nil {
		rawMsg = pushErr.Error()
	}
	account := s.gitRepoService.GetActingAccountHandle(ctx, repo, actingUserID)
	task.LastPushError = types.NewPushError(repo.ExternalType, account, RepoOwnerName(repo), rawMsg, time.Now())
	if err := s.store.UpdateSpecTask(ctx, task); err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to persist push error on spec task")
		return
	}
	log.Warn().Str("task_id", taskID).Str("account", account).Str("repo", RepoOwnerName(repo)).Msg("Recorded external push failure on spec task")
}

// clearPushError removes a stale PushError from the task after a successful push.
func (s *GitHTTPServer) clearPushError(ctx context.Context, taskID string) {
	if taskID == "" {
		return
	}
	task, err := s.store.GetSpecTask(ctx, taskID)
	if err != nil || task.LastPushError == nil {
		return
	}
	task.LastPushError = nil
	if err := s.store.UpdateSpecTask(ctx, task); err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("Failed to clear push error on spec task")
	}
}

// getBranchRestrictionForAPIKey checks if an API key has branch restrictions
func (s *GitHTTPServer) getBranchRestrictionForAPIKey(ctx context.Context, apiKey, repoID string) (*BranchRestriction, error) {
	rawKey := s.extractRawAPIKey(apiKey)

	apiKeyRecord, err := s.store.GetAPIKey(ctx, &types.ApiKey{Key: rawKey})
	if err != nil {
		return nil, err
	}

	// Check if this is an agent API key (has spec_task_id)
	if apiKeyRecord.SpecTaskID == "" {
		return nil, nil // Not an agent key, no restrictions
	}

	allowedBranches, err := s.AgentPushBranches(ctx, apiKeyRecord.SpecTaskID, repoID)
	if err != nil {
		log.Error().Err(err).Str("task_id", apiKeyRecord.SpecTaskID).Str("repo_id", repoID).Msg("Failed to resolve agent push branches")
		return &BranchRestriction{IsAgentKey: true, ErrorMessage: AgentPushBranchesMessage(err)}, nil
	}
	return &BranchRestriction{
		IsAgentKey:      true,
		AllowedBranches: allowedBranches,
	}, nil
}

var (
	ErrAgentSpecTaskNotFound    = errors.New("agent's spec task not found")
	ErrAgentBranchesUnavailable = errors.New("could not load the branches this agent may push to; try again")
)

// AgentPushBranchesMessage is the refusal text for an AgentPushBranches error.
func AgentPushBranchesMessage(err error) string {
	if errors.Is(err, ErrAgentSpecTaskNotFound) {
		return "Agent's spec task not found"
	}
	return ErrAgentBranchesUnavailable.Error()
}

// AgentPushBranches lists the branches of repoID that the agent of spec task
// specTaskID may write: helix-specs (design docs), the task's feature branch,
// and any branch a user granted it by approving a PR proposal. Git pushes (the
// pre-receive hook) and the REST write routes both enforce this list.
func (s *GitHTTPServer) AgentPushBranches(ctx context.Context, specTaskID, repoID string) ([]string, error) {
	task, err := s.store.GetSpecTask(ctx, specTaskID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrAgentSpecTaskNotFound, err)
	}
	allowedBranches := []string{SpecsBranchName}
	if task.BranchName != "" {
		allowedBranches = append(allowedBranches, task.BranchName)
	}
	if s.prProposals != nil {
		granted, err := s.prProposals.AllowedPushBranches(ctx, task.ID, repoID)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrAgentBranchesUnavailable, err)
		}
		for _, branch := range granted {
			if !slices.Contains(allowedBranches, branch) {
				allowedBranches = append(allowedBranches, branch)
			}
		}
	}
	return allowedBranches, nil
}

func (s *GitHTTPServer) hasReadAccess(ctx context.Context, user *types.User, repoID string) bool {
	if s.authorizeFn == nil {
		log.Debug().Str("repo_id", repoID).Msg("hasReadAccess: no authorizeFn, allowing access")
		return true
	}
	// Use proper authorization check
	repo, err := s.gitRepoService.GetRepository(ctx, repoID)
	if err != nil {
		log.Warn().Err(err).Str("repo_id", repoID).Msg("hasReadAccess: failed to get repository")
		return false
	}

	// Use ActionGet for read access on projects (requires org membership)
	err = s.authorizeFn(ctx, user, repo, types.ActionGet)
	if err != nil {
		log.Warn().Err(err).Str("repo_id", repoID).Str("user_id", user.ID).Msg("hasReadAccess: authorization failed")
		return false
	}
	log.Debug().Str("repo_id", repoID).Str("user_id", user.ID).Msg("hasReadAccess: authorized")
	return true
}

func (s *GitHTTPServer) hasWriteAccess(ctx context.Context, user *types.User, repoID string) bool {
	if s.authorizeFn == nil {
		log.Debug().Str("repo_id", repoID).Msg("hasWriteAccess: no authorizeFn, allowing access")
		return true
	}
	// Use proper authorization check
	repo, err := s.gitRepoService.GetRepository(ctx, repoID)
	if err != nil {
		log.Warn().Err(err).Str("repo_id", repoID).Msg("hasWriteAccess: failed to get repository")
		return false
	}

	// Use ActionUpdate for write access on projects (requires org membership)
	err = s.authorizeFn(ctx, user, repo, types.ActionUpdate)
	if err != nil {
		log.Warn().Err(err).Str("repo_id", repoID).Str("org_id", repo.OrganizationID).Str("user_id", user.ID).Msg("hasWriteAccess: authorization failed")
		return false
	}
	log.Debug().Str("repo_id", repoID).Str("user_id", user.ID).Msg("hasWriteAccess: authorized")
	return true
}

func (s *GitHTTPServer) getUser(r *http.Request) *types.User {
	if user, ok := r.Context().Value("user").(*types.User); ok {
		return user
	}
	return &types.User{ID: "anonymous"}
}

func (s *GitHTTPServer) handleCloneInfo(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["repo_id"]

	if !s.hasReadAccess(r.Context(), s.getUser(r), repoID) {
		http.Error(w, "Repository not found", http.StatusNotFound)
		return
	}

	cloneURL := s.GetCloneURL(repoID)

	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"clone_url": "%s", "instructions": "Use your API key as the password"}`, cloneURL)
}

func (s *GitHTTPServer) handleRepositoryStatus(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	repoID := vars["repo_id"]

	if !s.hasReadAccess(r.Context(), s.getUser(r), repoID) {
		http.Error(w, "Repository not found", http.StatusNotFound)
		return
	}

	repoPath, repo, err := s.getRepoPath(r.Context(), repoID)
	if err != nil {
		http.Error(w, "Repository not found", http.StatusNotFound)
		return
	}

	// Get branch count using gitea's high-level API
	gitRepo, err := giteagit.OpenRepository(r.Context(), repoPath)
	branchCount := 0
	if err == nil {
		defer gitRepo.Close()
		_, branchCount, _ = gitRepo.GetBranchNames(0, 0)
	}

	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"id": "%s", "name": "%s", "branch_count": %d, "is_external": %t}`,
		repo.ID, repo.Name, branchCount, repo.IsExternal)
}

// handlePostPushHook processes commits after a successful push
// This delegates to the existing post-push logic
func (s *GitHTTPServer) handlePostPushHook(ctx context.Context, repoID, repoPath string, pushedBranches []string) {
	log.Info().Str("repo_id", repoID).Strs("pushed_branches", pushedBranches).Msg("Processing post-push hook")

	repo, err := s.gitRepoService.GetRepository(ctx, repoID)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to get repository in post-push hook")
		return
	}

	gitRepo, err := OpenGitRepo(repoPath)
	if err != nil {
		log.Error().Err(err).Str("repo_path", repoPath).Msg("Failed to open git repository")
		return
	}
	defer gitRepo.Close()

	for _, pushedBranch := range pushedBranches {
		commitHash, err := gitRepo.GetBranchCommitHash(pushedBranch)
		if err != nil {
			log.Warn().Err(err).Str("branch", pushedBranch).Msg("Failed to get commit hash")
			continue
		}

		log.Info().Str("repo_id", repoID).Str("branch", pushedBranch).Str("commit", commitHash).Msg("Processing pushed branch")

		// Feature branch push detection
		if strings.HasPrefix(pushedBranch, "feature/") {
			s.handleFeatureBranchPush(ctx, repo, pushedBranch, commitHash, repoPath, gitRepo)
		}

		// Process design docs
		s.processDesignDocsForBranch(ctx, repo, repoPath, pushedBranch, commitHash, gitRepo)

		if s.prProposals != nil && pushedBranch != SpecsBranchName && pushedBranch != repo.DefaultBranch {
			s.prProposals.OnBranchPushed(ctx, repo.ID, pushedBranch)
		}
	}
}

// handleFeatureBranchPush transitions task from implementation → implementation_review
func (s *GitHTTPServer) handleFeatureBranchPush(ctx context.Context, repo *types.GitRepository, branchName, commitHash, repoPath string, gitRepo *GitRepo) {
	log.Info().Str("repo_id", repo.ID).Str("branch", branchName).Str("commit", commitHash).Msg("Detected feature branch push")

	projectIDs, err := s.store.GetProjectsForRepository(ctx, repo.ID)
	if err != nil || len(projectIDs) == 0 {
		return
	}

	var allTasks []*types.SpecTask
	for _, projectID := range projectIDs {
		tasks, _ := s.store.ListSpecTasks(ctx, &types.SpecTaskFilters{ProjectID: projectID})
		allTasks = append(allTasks, tasks...)
	}

	for _, task := range allTasks {
		if task.BranchName != branchName {
			continue
		}

		switch task.Status {
		case types.TaskStatusImplementation:
			log.Info().Str("task_id", task.ID).Str("branch", branchName).Msg("Recording push to implementation branch")

			// Record the push but don't transition status or send prompt automatically
			now := time.Now()
			task.LastPushCommitHash = commitHash
			task.LastPushAt = &now
			task.UpdatedAt = now
			if err := s.store.UpdateSpecTask(ctx, task); err != nil {
				log.Error().Err(err).Str("task_id", task.ID).Msg("Failed to update task")
				continue
			}

			// Autonomous runs have nobody to click Accept. When the repo has no
			// pull-request path in play, the branch would otherwise never be
			// merged by any route: it just accumulates commits, diverges from
			// main, and eventually cannot even fast-forward. That is how a
			// fortnight of chris-outreach memory ended up stranded across five
			// branches. Helix-hosted repos DO have pull requests now — but only
			// through a proposal a human approves, so when the task has one in
			// flight (tracked PR or outstanding proposal) the PR flow owns the
			// merge and the auto-merge must stay out of the way. The repo passed
			// on is not necessarily the project default: a bot contributing to a
			// shared internal repo pushes there while the default repo is
			// external.
			if isAutonomousRun(task.Type) && !repo.IsExternal && len(task.RepoPullRequests) == 0 && !s.taskHasOutstandingProposal(ctx, task.ID) {
				s.wg.Add(1)
				go func(taskID string, pushedRepo *types.GitRepository) {
					defer s.wg.Done()
					s.tryAutoMergeBotRun(context.Background(), taskID, pushedRepo)
				}(task.ID, repo)
			}
		case types.TaskStatusImplementationReview:
			// If the user previously approved (RebaseRequestedAt set), also try
			// the FF merge again automatically — without this, the user would
			// have to click Accept a second time and would have no signal that
			// the rebase landed.
			if task.RebaseRequestedAt == nil {
				log.Trace().Str("task_id", task.ID).Str("branch", branchName).Msg("Push to implementation_review task without prior rebase request — leaving for explicit Accept")
				continue
			}
			now := time.Now()
			task.LastPushCommitHash = commitHash
			task.LastPushAt = &now
			task.UpdatedAt = now
			if err := s.store.UpdateSpecTask(ctx, task); err != nil {
				log.Error().Err(err).Str("task_id", task.ID).Msg("Failed to update task last_push_at")
				continue
			}
			s.wg.Add(1)
			go func(taskID string) {
				defer s.wg.Done()
				s.tryAutoMergeAfterRebase(context.Background(), taskID)
			}(task.ID)
		case types.TaskStatusPullRequest:
			// PRs are only opened from approved proposals (see OnBranchPushed);
			// a push here updates an existing PR and re-runs code review.
			if s.triggerManager != nil {
				s.wg.Add(1)
				go func(t *types.SpecTask, r *types.GitRepository, commit string) {
					defer s.wg.Done()
					if err := s.triggerManager.ProcessGitPushEvent(context.Background(), t, r, commit); err != nil {
						log.Error().Err(err).Str("spec_task_id", t.ID).Msg("Failed to process code review")
					}
				}(task, repo, commitHash)
			}
		case types.TaskStatusDone:
			now := time.Now()
			task.LastPushCommitHash = commitHash
			task.LastPushAt = &now
			task.UpdatedAt = now
			if err := s.store.UpdateSpecTask(ctx, task); err != nil {
				log.Error().Err(err).Str("task_id", task.ID).Msg("Failed to record follow-up push")
			}
		default:
			continue
		}
	}
}

func BranchHasChanges(ctx context.Context, repoPath, targetBranch, featureBranch string) (bool, error) {
	stdout, _, err := gitcmd.NewCommand("diff", "--name-only").
		AddDynamicArguments(targetBranch+"..."+featureBranch).
		RunStdString(ctx, &gitcmd.RunOpts{Dir: repoPath})
	if err != nil {
		return false, fmt.Errorf("failed to compare %s with %s: %w", featureBranch, targetBranch, err)
	}
	return strings.TrimSpace(stdout) != "", nil
}

// tryAutoMergeAfterRebase re-attempts the server-side fast-forward merge after the
// agent has pushed a (presumably rebased) feature branch. Mirrors the merge half
// of approveImplementation in spec_task_workflow_handlers.go. If the FF still
// fails the task is left in implementation_review; we do not re-prompt the agent
// here because the same flow that calls this also recorded the push, so the next
// user-driven Accept will see LastPushAt > RebaseRequestedAt and re-issue the
// rebase request only if needed.
//
// Re-fetches the task by ID rather than operating on a pointer passed from the
// caller — between the push hook firing and this goroutine running, the row may
// have been mutated by the orchestrator or by a user action (move-to-backlog,
// archive, etc). Operating on a stale pointer would silently overwrite those
// changes.
func (s *GitHTTPServer) tryAutoMergeAfterRebase(ctx context.Context, taskID string) {
	task, err := s.store.GetSpecTask(ctx, taskID)
	if err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("auto-merge: get task failed")
		return
	}
	// Status guard: if the user moved the task elsewhere (backlog, archived) or
	// it already reached `done` via another path, do nothing. Without this guard
	// the goroutine would resurrect the task as `done` and overwrite the user's
	// deliberate intervention.
	if task.Status != types.TaskStatusImplementationReview {
		log.Debug().
			Str("task_id", taskID).
			Str("status", string(task.Status)).
			Msg("auto-merge: task no longer in implementation_review, skipping")
		return
	}
	project, err := s.store.GetProject(ctx, task.ProjectID)
	if err != nil {
		log.Error().Err(err).Str("task_id", task.ID).Msg("auto-merge: get project failed")
		return
	}
	if project.DefaultRepoID == "" {
		return
	}
	repo, err := s.store.GetGitRepository(ctx, project.DefaultRepoID)
	if err != nil {
		log.Error().Err(err).Str("task_id", task.ID).Msg("auto-merge: get repo failed")
		return
	}
	targetBranch := TaskTargetBranch(repo, task, project.DefaultRepoID)
	if targetBranch == "" {
		return
	}

	var oldTargetRef string
	if repo.IsExternal && repo.ExternalURL != "" {
		lock := s.gitRepoService.GetRepoLock(repo.ID)
		lock.Lock()
		defer lock.Unlock()

		if err := s.gitRepoService.SyncAllBranches(ctx, repo.ID, true); err != nil {
			log.Warn().Err(err).Str("task_id", task.ID).Str("repo_id", repo.ID).Msg("auto-merge: sync failed, continuing with local state")
		}
		oldTargetRef, _ = GetBranchCommitID(ctx, repo.LocalPath, targetBranch)
	}

	if _, mergeErr := MergeBranchFastForward(ctx, repo.LocalPath, task.BranchName, targetBranch); mergeErr != nil {
		log.Info().
			Err(mergeErr).
			Str("task_id", task.ID).
			Str("source_branch", task.BranchName).
			Str("target_branch", targetBranch).
			Msg("auto-merge: FF still not possible after agent push — leaving task in implementation_review")
		return
	}

	if repo.IsExternal && repo.ExternalURL != "" {
		if pushErr := s.gitRepoService.PushBranchToRemote(ctx, repo.ID, targetBranch, false); pushErr != nil {
			log.Error().Err(pushErr).Str("task_id", task.ID).Str("branch", targetBranch).Msg("auto-merge: push to upstream failed - rolling back")
			if oldTargetRef != "" {
				if rollbackErr := UpdateBranchRef(ctx, repo.LocalPath, targetBranch, oldTargetRef); rollbackErr != nil {
					log.Error().Err(rollbackErr).Str("task_id", task.ID).Str("branch", targetBranch).Msg("auto-merge: rollback failed")
				}
			}
			return
		}
	}

	now := time.Now()
	task.MergedToMain = true
	task.MergedAt = &now
	task.Status = types.TaskStatusDone
	task.StatusUpdatedAt = &now
	task.CompletedAt = &now
	task.ImplementationApprovedAt = &now
	task.UpdatedAt = now
	if err := s.store.UpdateSpecTask(ctx, task); err != nil {
		log.Error().Err(err).Str("task_id", task.ID).Msg("auto-merge: failed to mark task done after successful auto-merge")
		return
	}
	DismissTaskAttentionEvents(ctx, s.store, task.ID)
	s.NotifyDefaultBranchMerged(repo, targetBranch, task.ImplementationApprovedBy)

	log.Info().
		Str("task_id", task.ID).
		Str("source_branch", task.BranchName).
		Str("target_branch", targetBranch).
		Msg("auto-merge: server-side merge completed after agent rebase push")
}

// SpecTask.Type values HelixOS sets for its unattended runs. All of them are
// dispatched by the same helper (helixos handlers.dispatchBotRun) and share the
// defining property: nobody ever clicks Accept, so the merge has to be driven for
// them.
//
// Matching only "bot_run" was a bug. A hypothesis run is dispatched as
// "hypothesis" and a candidate sourcing run as "candidate_search", so both were
// silently excluded from auto-merge — including the hypothesis bots that do the
// daily outreach and write back to the shared playbook repo.
const (
	specTaskTypeBotRun          = "bot_run"
	specTaskTypeHypothesis      = "hypothesis"
	specTaskTypeCandidateSearch = "candidate_search"
)

// isAutonomousRun reports whether a task is an unattended HelixOS run that must
// have its merge driven server-side.
func isAutonomousRun(taskType string) bool {
	switch taskType {
	case specTaskTypeBotRun, specTaskTypeHypothesis, specTaskTypeCandidateSearch:
		return true
	default:
		return false
	}
}

// taskHasOutstandingProposal reports whether the task is waiting on (or has
// opened) a pull request through the proposal flow, in which case the PR owns
// the merge and the autonomous fast-forward must not shortcut it.
func (s *GitHTTPServer) taskHasOutstandingProposal(ctx context.Context, taskID string) bool {
	if s.prProposals == nil {
		return false
	}
	outstanding, err := s.prProposals.HasOutstanding(ctx, taskID)
	if err != nil {
		return false
	}
	return outstanding
}

// tryAutoMergeBotRun fast-forward merges an autonomous bot run's feature branch
// into the default branch after the agent pushes.
//
// Only for INTERNAL repos. External repos already have a working path (open a PR,
// human merges it); internal repos have none, because CreatePullRequest refuses a
// repo with no ExternalURL and the only other route, approveImplementation, waits
// on a human click that never comes for a cron run.
//
// Deliberately does NOT set the task to `done`. HelixOS treats bots as
// long-running (one persistent spec task per bot, terminated only when the bot is
// archived), so completing the task here would stop the bot. We record the merge
// and leave the lifecycle alone.
//
// If the fast-forward is not possible the branch has diverged. We do not attempt a
// content merge server-side: the agent is told to merge the base branch into its
// own before pushing (see agent_instruction_service.go), which is where conflict
// resolution belongs — it can read the files, apply judgment, and ask a human.
// repo MUST be the repository that was actually pushed to, not the project's
// default. Re-resolving project.DefaultRepoID here was a bug: in a project whose
// default repo is external (GitHub) but which also contains an internal repo, the
// external guard below tripped on the default repo and returned every time — so a
// bot pushing to the internal repo was never merged at all. That is the shape of
// the HelixOS project: an external primary plus one internal playbook repo.
func (s *GitHTTPServer) tryAutoMergeBotRun(ctx context.Context, taskID string, repo *types.GitRepository) {
	task, err := s.store.GetSpecTask(ctx, taskID)
	if err != nil {
		log.Error().Err(err).Str("task_id", taskID).Msg("bot auto-merge: get task failed")
		return
	}
	// Re-check under fresh state: the row may have moved since the push hook fired.
	if task.Status != types.TaskStatusImplementation || !isAutonomousRun(task.Type) {
		return
	}
	if task.BranchName == "" {
		return
	}
	if repo == nil || repo.DefaultBranch == "" {
		return
	}
	// Guard on the pushed repo: external repos have the PR path instead.
	if repo.IsExternal {
		return
	}

	if _, mergeErr := MergeBranchFastForward(ctx, repo.LocalPath, task.BranchName, repo.DefaultBranch); mergeErr != nil {
		log.Warn().
			Err(mergeErr).
			Str("task_id", task.ID).
			Str("source_branch", task.BranchName).
			Str("target_branch", repo.DefaultBranch).
			Msg("bot auto-merge: branch has diverged from the default branch and cannot fast-forward - the agent must merge the base branch into its feature branch and push again")
		return
	}

	now := time.Now()
	task.MergedToMain = true
	task.MergedAt = &now
	task.UpdatedAt = now
	if err := s.store.UpdateSpecTask(ctx, task); err != nil {
		log.Error().Err(err).Str("task_id", task.ID).Msg("bot auto-merge: failed to record merge on task")
		return
	}
	s.NotifyDefaultBranchMerged(repo, repo.DefaultBranch, task.UserID)

	log.Info().
		Str("task_id", task.ID).
		Str("source_branch", task.BranchName).
		Str("target_branch", repo.DefaultBranch).
		Msg("bot auto-merge: fast-forward merged autonomous run into default branch")
}

// parsePullRequestMarkdown parses a pull_request.md file content into title and description.
// Format: First line (with optional "# " prefix) = title, everything after first blank line = description.
// Returns (title, description, ok). ok is false if content is empty or has no title.
func parsePullRequestMarkdown(content string) (string, string, bool) {
	lines := strings.Split(strings.TrimSpace(content), "\n")
	if len(lines) == 0 {
		return "", "", false
	}

	// First line is title (strip # prefix if present)
	title := strings.TrimSpace(lines[0])
	title = strings.TrimPrefix(title, "# ")
	title = strings.TrimSpace(title)

	if title == "" {
		return "", "", false
	}

	// Find first blank line, everything after is description
	var descLines []string
	foundBlank := false
	for i := 1; i < len(lines); i++ {
		if !foundBlank && strings.TrimSpace(lines[i]) == "" {
			foundBlank = true
			continue
		}
		if foundBlank {
			descLines = append(descLines, lines[i])
		}
	}

	description := strings.TrimSpace(strings.Join(descLines, "\n"))
	return title, description, true
}

// getPullRequestContent reads pull_request.md from helix-specs branch for a task.
// For multi-repo projects, tries pull_request_<repo-name>.md first, then falls back to pull_request.md.
// Returns (title, description, found). If not found or error, returns empty strings and false.
func (s *GitHTTPServer) getPullRequestContent(repoPath string, task *types.SpecTask, repoName string) (string, string, bool) {
	if task.DesignDocPath == "" {
		return "", "", false
	}

	basePath := "design/tasks/" + task.DesignDocPath

	// Try repo-specific file first: pull_request_<repo-name>.md
	if repoName != "" {
		filePath := basePath + "/pull_request_" + repoName + ".md"
		cmd := exec.Command("git", "show", "helix-specs:"+filePath)
		cmd.Dir = repoPath
		if output, err := cmd.Output(); err == nil {
			if title, desc, ok := parsePullRequestMarkdown(string(output)); ok {
				log.Debug().Str("task_id", task.ID).Str("repo_name", repoName).Str("file", filePath).Msg("Using repo-specific pull_request.md")
				return title, desc, true
			}
		}
	}

	// Fall back to generic pull_request.md
	filePath := basePath + "/pull_request.md"
	cmd := exec.Command("git", "show", "helix-specs:"+filePath)
	cmd.Dir = repoPath
	output, err := cmd.Output()
	if err != nil {
		// File doesn't exist or other error - this is expected for tasks without pull_request.md
		return "", "", false
	}

	return parsePullRequestMarkdown(string(output))
}

// pullRequestFileChangedForTask returns true if the given changed-file list
// includes a pull_request*.md inside the task's design doc directory.
// Used to decide whether a helix-specs push should trigger a PR description
// re-sync for this task.
func pullRequestFileChangedForTask(files []string, designDocPath string) bool {
	if designDocPath == "" {
		return false
	}
	prefix := "design/tasks/" + designDocPath + "/"
	for _, f := range files {
		if !strings.HasPrefix(f, prefix) {
			continue
		}
		rest := f[len(prefix):]
		if strings.Contains(rest, "/") {
			// Only files directly in the task dir, not in subdirectories
			// (e.g. screenshots/). pull_request_*.md always lives at the top.
			continue
		}
		if strings.HasPrefix(rest, "pull_request") && strings.HasSuffix(rest, ".md") {
			return true
		}
	}
	return false
}

type openPRDescriptionTarget struct {
	repository  *types.GitRepository
	pullRequest *types.RepoPR
}

func openPRDescriptionTargets(task *types.SpecTask, repos []*types.GitRepository) []openPRDescriptionTarget {
	targets := make([]openPRDescriptionTarget, 0, len(repos))
	for _, repo := range repos {
		if repo == nil || repo.ExternalURL == "" {
			continue
		}
		for i := range task.RepoPullRequests {
			pr := &task.RepoPullRequests[i]
			// PRs opened from a proposal carry the title and body the user
			// approved; pull_request*.md only describes the legacy task PR.
			if pr.RepositoryID != repo.ID || pr.ProposalID != "" || pr.PRState != "open" || pr.PRNumber == 0 {
				continue
			}
			targets = append(targets, openPRDescriptionTarget{repository: repo, pullRequest: pr})
			break
		}
	}
	return targets
}

// SyncOpenPRDescriptions re-reads pull_request_<repo-name>.md (or generic
// pull_request.md) from the primary repo's helix-specs branch and updates every
// open PR tracked by the task. A multi-repo task stores all PR description files
// on that one branch, so one specs push must update all of its PRs.
func (s *GitHTTPServer) SyncOpenPRDescriptions(ctx context.Context, task *types.SpecTask, primaryRepoPath string) {
	repos, err := s.store.ListGitRepositories(ctx, &types.ListGitRepositoriesRequest{
		ProjectID: task.ProjectID,
	})
	if err != nil {
		log.Error().Err(err).Str("task_id", task.ID).Msg("Failed to list repositories for PR description sync")
		return
	}

	orgName := ""
	if task.OrganizationID != "" {
		if org, err := s.store.GetOrganization(ctx, &store.GetOrganizationQuery{ID: task.OrganizationID}); err == nil && org != nil {
			orgName = org.Name
		}
	}

	for _, target := range openPRDescriptionTargets(task, repos) {
		repo := target.repository
		pr := target.pullRequest

		title, description, found := s.getPullRequestContent(primaryRepoPath, task, repo.Name)
		if !found {
			// Leave manually-authored PR content untouched when no metadata file exists.
			continue
		}

		footer, err := s.renderPRFooter(ctx, repo, task, orgName, taskPRUserID(task))
		if err != nil {
			log.Error().Err(err).
				Str("task_id", task.ID).
				Str("repo_id", repo.ID).
				Msg("Failed to render PR footer")
			continue
		}
		description = AppendPRFooter(description, footer)

		if err := s.gitRepoService.UpdatePullRequest(ctx, repo.ID, pr.PRNumber, title, description, taskPRUserID(task)); err != nil {
			log.Error().Err(err).
				Str("task_id", task.ID).
				Str("repo_id", repo.ID).
				Int("pr_number", pr.PRNumber).
				Msg("Failed to update PR description from helix-specs")
			continue
		}
		log.Info().
			Str("task_id", task.ID).
			Str("repo_id", repo.ID).
			Int("pr_number", pr.PRNumber).
			Msg("Updated PR title/body from helix-specs pull_request_*.md")
	}
}

// getSpecDocsBaseURL builds a URL to view spec docs in the external repo's web UI.
// Returns empty string if URL cannot be constructed (unknown provider or internal repo).
func getSpecDocsBaseURL(repo *types.GitRepository, designDocPath string) string {
	if repo.ExternalURL == "" {
		return ""
	}

	baseURL := strings.TrimSuffix(repo.ExternalURL, ".git")

	// Build blob/browse URL based on provider
	switch repo.ExternalType {
	case types.ExternalRepositoryTypeGitHub:
		// GitHub: https://github.com/owner/repo/blob/helix-specs/design/tasks/{path}
		return fmt.Sprintf("%s/blob/helix-specs/design/tasks/%s", baseURL, designDocPath)
	case types.ExternalRepositoryTypeGitLab:
		// GitLab: https://gitlab.com/owner/repo/-/blob/helix-specs/design/tasks/{path}
		return fmt.Sprintf("%s/-/blob/helix-specs/design/tasks/%s", baseURL, designDocPath)
	case types.ExternalRepositoryTypeADO:
		// Azure DevOps: https://dev.azure.com/org/project/_git/repo?path=/design/tasks/{path}&version=GBhelix-specs
		return fmt.Sprintf("%s?path=/design/tasks/%s&version=GBhelix-specs", baseURL, designDocPath)
	case types.ExternalRepositoryTypeBitbucket:
		// Bitbucket Cloud: https://bitbucket.org/owner/repo/src/helix-specs/design/tasks/{path}
		return fmt.Sprintf("%s/src/helix-specs/design/tasks/%s", baseURL, designDocPath)
	default:
		return ""
	}
}

func taskPRUserID(task *types.SpecTask) string {
	if task.ImplementationApprovedBy != "" {
		return task.ImplementationApprovedBy
	}
	return task.CreatedBy
}

func (s *GitHTTPServer) renderPRFooter(ctx context.Context, repo *types.GitRepository, task *types.SpecTask, orgName, userID string) (string, error) {
	footerTemplate := DefaultPRFooterTemplate
	if userID != "" {
		user, err := s.store.GetUser(ctx, &store.GetUserQuery{ID: userID})
		if err != nil {
			return "", fmt.Errorf("get PR owner settings: %w", err)
		}
		footerTemplate = UserPRFooterTemplate(user)
	}
	return RenderPRFooter(footerTemplate, repo, task, orgName, s.serverBaseURL)
}

// TaskTargetBranch is the branch a task's work lands on in repo: the task's
// selected base for the primary repo, the repo default otherwise. Every prompt,
// merge and PR that names a task's target branch must resolve it here.
func TaskTargetBranch(repo *types.GitRepository, task *types.SpecTask, primaryRepoID string) string {
	if primaryRepoID == repo.ID && task.BaseBranch != "" {
		return task.BaseBranch
	}
	return repo.DefaultBranch
}

// processDesignDocsForBranch handles design doc detection and spec task processing
func (s *GitHTTPServer) processDesignDocsForBranch(ctx context.Context, repo *types.GitRepository, repoPath, pushedBranch, commitHash string, gitRepo *GitRepo) {
	repoID := repo.ID

	// Get task IDs from pushed design docs
	// IMPORTANT: Use the specific commitHash, not the current branch tip, because
	// with multi-writer helix-specs branch, the tip may have moved since we received the push
	pushedTaskIDs, dirNamesNeedingLookup, err := s.getTaskIDsFromPushedDesignDocs(ctx, gitRepo, commitHash)
	if err != nil {
		log.Error().Err(err).Str("repo_id", repoID).Msg("Failed to check for design docs")
		return
	}

	// Fetch the commit's changed files once so we can decide per-task whether
	// to re-sync the corresponding GitHub PR body from pull_request_*.md.
	// Cheap (single git diff-tree); only used for the PR sync path below.
	var changedFiles []string
	if pushedBranch == SpecsBranchName {
		changedFiles, _ = gitRepo.GetChangedFilesInCommit(commitHash)
	}

	// Look up tasks by DesignDocPath for new-format directories
	for _, dirName := range dirNamesNeedingLookup {
		tasks, err := s.store.ListSpecTasks(ctx, &types.SpecTaskFilters{
			DesignDocPath:   dirName,
			IncludeArchived: true,
		})
		if err != nil || len(tasks) == 0 {
			continue
		}
		pushedTaskIDs = append(pushedTaskIDs, tasks[0].ID)
	}

	if len(pushedTaskIDs) == 0 {
		log.Debug().Str("repo_id", repoID).Str("commit", commitHash).Msg("No design docs found in push")
		return
	}

	log.Info().Str("repo_id", repoID).Str("commit", commitHash).Strs("task_ids", pushedTaskIDs).Msg("Design docs detected in push")

	for _, taskID := range pushedTaskIDs {
		task, err := s.store.GetSpecTask(ctx, taskID)
		if err != nil {
			log.Error().Err(err).Str("task_id", taskID).Msg("Failed to get spec task")
			continue
		}

		log.Info().Str("task_id", task.ID).Str("status", task.Status.String()).Str("commit", commitHash).Msg("Processing SpecTask for design doc push")

		switch task.Status {
		case types.TaskStatusSpecGeneration:
			now := time.Now()
			task.DesignDocsPushedAt = &now
			task.Status = types.TaskStatusSpecReview
			task.StatusUpdatedAt = &now
			task.UpdatedAt = now
			if err := s.store.UpdateSpecTask(ctx, task); err != nil {
				log.Error().Err(err).Str("task_id", task.ID).Msg("Failed to update spec task status")
			}
			s.wg.Add(1)
			go func(t *types.SpecTask, branch string) {
				defer s.wg.Done()
				s.createDesignReviewForPush(context.Background(), t.ID, branch, commitHash, repoPath, gitRepo)
			}(task, pushedBranch)
			s.wg.Add(1)
			go func(t *types.SpecTask, branch string) {
				defer s.wg.Done()
				s.checkCommentResolution(context.Background(), t.ID, repoPath, branch, gitRepo)
			}(task, pushedBranch)

		case types.TaskStatusSpecReview, types.TaskStatusSpecRevision:
			s.wg.Add(1)
			go func(t *types.SpecTask, branch string) {
				defer s.wg.Done()
				s.createDesignReviewForPush(context.Background(), t.ID, branch, commitHash, repoPath, gitRepo)
			}(task, pushedBranch)
			s.wg.Add(1)
			go func(t *types.SpecTask, branch string) {
				defer s.wg.Done()
				s.checkCommentResolution(context.Background(), t.ID, repoPath, branch, gitRepo)
			}(task, pushedBranch)

		case types.TaskStatusImplementation:
			s.wg.Add(1)
			go func(t *types.SpecTask, branch string) {
				defer s.wg.Done()
				s.createDesignReviewForPush(context.Background(), t.ID, branch, commitHash, repoPath, gitRepo)
			}(task, pushedBranch)
			s.wg.Add(1)
			go func(t *types.SpecTask, branch string) {
				defer s.wg.Done()
				s.checkCommentResolution(context.Background(), t.ID, repoPath, branch, gitRepo)
			}(task, pushedBranch)

		case types.TaskStatusPullRequest:
			log.Info().Str("spec_task_id", task.ID).Str("branch", pushedBranch).Str("commit", commitHash).Msg("Processing pull request")

			s.wg.Add(1)
			go func(t *types.SpecTask) {
				defer s.wg.Done()
				s.createDesignReviewForPush(context.Background(), t.ID, pushedBranch, commitHash, repoPath, gitRepo)
			}(task)
		}

		// If this push was to helix-specs and touched the task's
		// pull_request_*.md, re-sync every open PR's title and body so
		// edits to the description after the PR was first opened propagate
		// (previously the PR was templated once at creation time and never
		// updated, so any pull_request_*.md added later was ignored).
		if pushedBranch == SpecsBranchName && pullRequestFileChangedForTask(changedFiles, task.DesignDocPath) {
			s.wg.Add(1)
			go func(t *types.SpecTask) {
				defer s.wg.Done()
				s.SyncOpenPRDescriptions(context.Background(), t, repoPath)
			}(task)
		}

		// Emit specs_pushed attention event for every design doc commit
		if s.attentionService != nil {
			s.wg.Add(1)
			go func(t *types.SpecTask, commit string) {
				defer s.wg.Done()
				_, err := s.attentionService.EmitEvent(
					context.Background(),
					types.AttentionEventSpecsPushed,
					t,
					commit, // qualifier = commit hash for idempotency
					map[string]interface{}{
						"commit": commit,
					},
				)
				if err != nil {
					log.Warn().Err(err).
						Str("spec_task_id", t.ID).
						Str("commit", commit).
						Msg("Failed to emit specs_pushed attention event")
				}
			}(task, commitHash)
		}
	}
}

// getTaskIDsFromPushedDesignDocs extracts task IDs from design docs in a specific commit.
// The commitHash parameter specifies which commit to examine. This is critical for multi-writer
// scenarios where the branch tip may have moved since the push was received.
func (s *GitHTTPServer) getTaskIDsFromPushedDesignDocs(ctx context.Context, gitRepo *GitRepo, commitHash string) ([]string, []string, error) {
	// Use the specific commit hash, not the branch tip
	// This prevents race conditions when multiple agents push to helix-specs concurrently
	files, err := gitRepo.GetChangedFilesInCommit(commitHash)
	if err != nil {
		log.Warn().Err(err).Str("commit", commitHash).Msg("Failed to get changed files from commit")
		return nil, nil, nil
	}

	taskIDs, dirNamesNeedingLookup := ParseDesignDocTaskIDs(files)
	return taskIDs, dirNamesNeedingLookup, nil
}

// createDesignReviewForPush creates or updates design review records
func (s *GitHTTPServer) createDesignReviewForPush(ctx context.Context, specTaskID, branch, commitHash, repoPath string, _ *GitRepo) {
	log.Info().Str("spec_task_id", specTaskID).Str("branch", branch).Str("commit", commitHash).Msg("Creating/updating design review")

	// Open a fresh GitRepo from the filesystem path. We cannot reuse the GitRepo
	// from the push handler because it runs in a goroutine and the push handler's
	// git pipe may already be closed by the time we get here ("read/write on closed pipe").
	freshRepo, err := OpenGitRepo(repoPath)
	if err != nil {
		log.Error().Err(err).Str("spec_task_id", specTaskID).Str("repo_path", repoPath).Msg("Failed to open git repo for design review creation")
		return
	}
	defer freshRepo.Close()

	task, err := s.store.GetSpecTask(ctx, specTaskID)
	if err != nil {
		log.Error().Err(err).Str("spec_task_id", specTaskID).Msg("Failed to get task")
		return
	}

	taskDir, err := freshRepo.FindTaskDirInBranch("helix-specs", task.DesignDocPath, specTaskID)
	if err != nil {
		log.Warn().Err(err).Str("spec_task_id", specTaskID).Msg("No task directory found")
		return
	}

	docs, err := freshRepo.ReadDesignDocs("helix-specs", taskDir)
	if err != nil {
		log.Error().Err(err).Str("spec_task_id", specTaskID).Msg("Failed to read design docs")
		return
	}

	// Update task name from requirements.md title (on every push)
	if reqContent, ok := docs["requirements.md"]; ok {
		if specTitle := SpecTitleFromRequirements(reqContent); specTitle != "" && specTitle != task.Name {
			task.Name = specTitle
			task.UpdatedAt = time.Now()
			if err := s.store.UpdateSpecTask(ctx, task); err != nil {
				log.Error().Err(err).Str("spec_task_id", specTaskID).Msg("Failed to update task name from spec title")
			} else {
				log.Info().Str("spec_task_id", specTaskID).Str("new_name", specTitle).Msg("Updated task name from spec title")
			}
		}
	}

	existingReviews, _ := s.store.ListSpecTaskDesignReviews(ctx, specTaskID)
	var activeReview *types.SpecTaskDesignReview
	for i := range existingReviews {
		if existingReviews[i].Status != types.SpecTaskDesignReviewStatusSuperseded {
			activeReview = &existingReviews[i]
			break
		}
	}

	now := time.Now()
	if activeReview != nil {
		activeReview.RequirementsSpec = docs["requirements.md"]
		activeReview.TechnicalDesign = docs["design.md"]
		activeReview.ImplementationPlan = docs["tasks.md"]
		activeReview.GitBranch = branch
		activeReview.GitCommitHash = commitHash
		activeReview.GitPushedAt = now
		activeReview.UpdatedAt = now
		if err := s.store.UpdateSpecTaskDesignReview(ctx, activeReview); err != nil {
			log.Error().Err(err).Str("review_id", activeReview.ID).Msg("Failed to update review")
		} else {
			log.Info().Str("review_id", activeReview.ID).Msg("Design review updated")
		}
	} else {
		review := &types.SpecTaskDesignReview{
			ID:                 system.GenerateUUID(),
			SpecTaskID:         specTaskID,
			Status:             types.SpecTaskDesignReviewStatusPending,
			RequirementsSpec:   docs["requirements.md"],
			TechnicalDesign:    docs["design.md"],
			ImplementationPlan: docs["tasks.md"],
			GitBranch:          branch,
			GitCommitHash:      commitHash,
			GitPushedAt:        now,
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		if err := s.store.CreateSpecTaskDesignReview(ctx, review); err != nil {
			log.Error().Err(err).Str("spec_task_id", specTaskID).Msg("Failed to create review")
		} else {
			log.Info().Str("review_id", review.ID).Msg("Design review created")
		}
	}
}

var (
	markdownImageRe = regexp.MustCompile(`!\[([^\]]*)\]\([^)]*\)`)
	markdownLinkRe  = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	markdownTokenRe = regexp.MustCompile("[*_`~#>]+")
	whitespaceRe    = regexp.MustCompile(`\s+`)
)

// normalizeForCommentMatch reduces markdown text to a comparable plain-text form
// so a comment's quoted_text (captured from rendered text, without markdown
// syntax) can be matched against the raw markdown source. Both sides MUST be
// passed through this function. It resolves links/images to their visible text,
// strips common inline markdown tokens, and collapses all whitespace to single
// spaces. It intentionally over-normalizes: the goal is to avoid auto-resolving
// a comment whose text is still present, so a few false matches (keeping a
// comment that could have been resolved) are preferable to false non-matches
// (silently deleting a live comment).
func normalizeForCommentMatch(s string) string {
	s = markdownImageRe.ReplaceAllString(s, "$1")
	s = markdownLinkRe.ReplaceAllString(s, "$1")
	s = markdownTokenRe.ReplaceAllString(s, "")
	s = whitespaceRe.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

// checkCommentResolution checks if design review comments should be auto-resolved
// because the quoted text was removed/updated in the design documents
func (s *GitHTTPServer) checkCommentResolution(ctx context.Context, specTaskID, repoPath, branch string, gitRepo *GitRepo) {
	comments, err := s.store.GetUnresolvedCommentsForTask(ctx, specTaskID)
	if err != nil || len(comments) == 0 {
		return
	}

	log.Info().Str("spec_task_id", specTaskID).Str("branch", branch).Int("count", len(comments)).Msg("Checking comments for auto-resolution")

	// Get task to find the design doc path
	task, err := s.store.GetSpecTask(ctx, specTaskID)
	if err != nil {
		log.Error().Err(err).Str("spec_task_id", specTaskID).Msg("Failed to get task for comment resolution")
		return
	}

	// Find task directory in helix-specs branch (design docs are always stored there)
	// Note: branch parameter is the pushed branch, but design docs live in helix-specs
	taskDir, err := gitRepo.FindTaskDirInBranch(SpecsBranchName, task.DesignDocPath, specTaskID)
	if err != nil {
		log.Debug().Err(err).Str("spec_task_id", specTaskID).Str("branch", SpecsBranchName).Msg("Task directory not found in helix-specs branch")
		return
	}

	// Read design docs from the task directory in helix-specs
	docContents := make(map[string]string)
	docTypes := map[string]string{
		"requirements":        "requirements.md",
		"technical_design":    "design.md",
		"implementation_plan": "tasks.md",
	}

	for docType, filename := range docTypes {
		filePath := taskDir + "/" + filename
		content, err := gitRepo.ReadFileFromBranch(SpecsBranchName, filePath)
		if err == nil {
			docContents[docType] = string(content)
		}
	}

	// Pre-normalize each document once so the quoted_text (rendered, no markdown
	// syntax) can be matched against a comparable form of the raw markdown.
	normalizedDocs := make(map[string]string, len(docContents))
	for docType, content := range docContents {
		normalizedDocs[docType] = normalizeForCommentMatch(content)
	}

	now := time.Now()
	resolvedCount := 0
	for _, comment := range comments {
		if comment.QuotedText == "" {
			continue
		}
		content, exists := normalizedDocs[comment.DocumentType]
		if !exists {
			continue
		}
		normalizedQuote := normalizeForCommentMatch(comment.QuotedText)
		// Fail safe: if the quote normalizes to nothing we can't confidently
		// decide it was removed, so keep the comment rather than dropping it.
		if normalizedQuote == "" {
			continue
		}
		if !strings.Contains(content, normalizedQuote) {
			log.Info().Str("comment_id", comment.ID).Str("document_type", comment.DocumentType).Msg("Auto-resolving comment - quoted text removed")
			// Use targeted update that only modifies resolution fields
			if err := s.store.UpdateCommentResolved(ctx, comment.ID, true, &now, "system", "auto_text_removed"); err != nil {
				log.Error().Err(err).Str("comment_id", comment.ID).Msg("Failed to auto-resolve comment")
				continue
			}
			resolvedCount++
		}
	}

	if resolvedCount > 0 {
		log.Info().Str("spec_task_id", specTaskID).Int("resolved_count", resolvedCount).Msg("Auto-resolved design review comments")
	}
}
