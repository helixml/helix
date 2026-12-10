// Package fakegithub is a fake GitHub (Enterprise) server for tests. It serves
// git over smart HTTP and the few REST endpoints needed to create and inspect
// repositories, and it reproduces the GitHub behaviour Helix has to work
// around: the first branch pushed to an empty repository becomes its default
// branch.
package fakegithub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// Server is a running fake GitHub. Repositories live in bare repos under Root.
type Server struct {
	Root string
	// Token, when set, is the only credential git and REST requests accept,
	// as a bearer token or as the password of HTTP basic auth.
	Token string

	mu      sync.Mutex
	backend *cgi.Handler
	http    *httptest.Server
}

// Repo is the REST representation of a repository.
type Repo struct {
	Name          string `json:"name"`
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch,omitempty"`
	CloneURL      string `json:"clone_url"`
	HTMLURL       string `json:"html_url"`
	Private       bool   `json:"private"`
}

var namePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// New returns a fake whose repositories live under root. Call Start or use
// Handler.
func New(root, token string) (*Server, error) {
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		return nil, fmt.Errorf("find git exec path: %w", err)
	}
	return &Server{
		Root:  root,
		Token: token,
		backend: &cgi.Handler{
			Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
			Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
		},
	}, nil
}

// Start serves the fake on an httptest server and returns its URL.
func (s *Server) Start() string {
	s.http = httptest.NewServer(s.Handler(""))
	return s.http.URL
}

// Close stops a server started with Start.
func (s *Server) Close() {
	if s.http != nil {
		s.http.Close()
	}
}

// Handler serves the fake. baseURL is the externally visible origin used in
// clone_url and html_url; when empty it is taken from each request.
func (s *Server) Handler(baseURL string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			w.Header().Set("WWW-Authenticate", `Basic realm="fakegithub"`)
			http.Error(w, "bad credentials", http.StatusUnauthorized)
			return
		}
		origin := baseURL
		if origin == "" {
			origin = "http://" + r.Host
		}
		if strings.HasPrefix(r.URL.Path, "/api/v3/") {
			s.serveREST(w, r, origin)
			return
		}
		s.serveGit(w, r)
	})
}

func (s *Server) authorized(r *http.Request) bool {
	if s.Token == "" {
		return true
	}
	if _, pass, ok := r.BasicAuth(); ok && pass == s.Token {
		return true
	}
	auth := r.Header.Get("Authorization")
	for _, prefix := range []string{"Bearer ", "token "} {
		if strings.TrimPrefix(auth, prefix) == s.Token && strings.HasPrefix(auth, prefix) {
			return true
		}
	}
	return false
}

// CreateRepo creates an empty repository, as GitHub does without auto_init.
func (s *Server) CreateRepo(owner, name string) error {
	if !namePattern.MatchString(owner) || !namePattern.MatchString(name) {
		return fmt.Errorf("invalid repository name %s/%s", owner, name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := s.repoDir(owner, name)
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("repository %s/%s already exists", owner, name)
	}
	// GitHub advertises an empty repository's HEAD as the configured default
	// branch name, and Helix reads it when it clones the empty repository.
	if out, err := exec.Command("git", "init", "--bare", "--quiet", "--initial-branch=main", dir).CombinedOutput(); err != nil {
		return fmt.Errorf("git init: %w: %s", err, out)
	}
	if out, err := exec.Command("git", "-C", dir, "config", "http.receivepack", "true").CombinedOutput(); err != nil {
		return fmt.Errorf("git config: %w: %s", err, out)
	}
	// An empty GitHub repository has no default branch until the first push,
	// which then sets it to the first branch received.
	hook := `#!/bin/sh
while read old new ref; do
  echo "$ref" >> received-refs.log
  if [ ! -f default-branch-set ] && [ "${ref#refs/heads/}" != "$ref" ]; then
    git symbolic-ref HEAD "$ref"
    touch default-branch-set
  fi
done
`
	return os.WriteFile(filepath.Join(dir, "hooks", "post-receive"), []byte(hook), 0o755)
}

// DeleteRepo deletes a repository.
func (s *Server) DeleteRepo(owner, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return os.RemoveAll(s.repoDir(owner, name))
}

// DefaultBranch returns the repository's default branch, or "" while it has
// none (an empty repository).
func (s *Server) DefaultBranch(owner, name string) (string, error) {
	dir := s.repoDir(owner, name)
	if _, err := os.Stat(filepath.Join(dir, "default-branch-set")); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	out, err := exec.Command("git", "-C", dir, "symbolic-ref", "--short", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("read HEAD: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// ReceivedRefs returns every ref pushed to the repository, in arrival order.
func (s *Server) ReceivedRefs(owner, name string) ([]string, error) {
	b, err := os.ReadFile(filepath.Join(s.repoDir(owner, name), "received-refs.log"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(b)), nil
}

func (s *Server) repoDir(owner, name string) string {
	return filepath.Join(s.Root, owner, name+".git")
}

func (s *Server) serveGit(w http.ResponseWriter, r *http.Request) {
	// Accept clone URLs with or without the .git suffix, as GitHub does.
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 3)
	if len(parts) < 3 {
		http.NotFound(w, r)
		return
	}
	owner, name := parts[0], strings.TrimSuffix(parts[1], ".git")
	if _, err := os.Stat(s.repoDir(owner, name)); err != nil {
		http.Error(w, "Repository not found.", http.StatusNotFound)
		return
	}
	r2 := r.Clone(r.Context())
	r2.URL.Path = "/" + owner + "/" + name + ".git/" + parts[2]
	s.backend.ServeHTTP(w, r2)
}

var (
	createOrgRepo  = regexp.MustCompile(`^/api/v3/orgs/([^/]+)/repos$`)
	createUserRepo = regexp.MustCompile(`^/api/v3/user/repos$`)
	repoPath       = regexp.MustCompile(`^/api/v3/repos/([^/]+)/([^/]+)$`)
	refsPath       = regexp.MustCompile(`^/api/v3/repos/([^/]+)/([^/]+)/received-refs$`)
)

// FakeUser is the login the fake reports for /user and uses for /user/repos.
const FakeUser = "helix-test"

func (s *Server) serveREST(w http.ResponseWriter, r *http.Request, origin string) {
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/api/v3/user":
		writeJSON(w, http.StatusOK, map[string]any{"login": FakeUser, "id": 1})
	case r.Method == http.MethodPost && (createOrgRepo.MatchString(path) || createUserRepo.MatchString(path)):
		owner := FakeUser
		if m := createOrgRepo.FindStringSubmatch(path); m != nil {
			owner = m[1]
		}
		var body struct {
			Name    string `json:"name"`
			Private bool   `json:"private"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"message": err.Error()})
			return
		}
		if err := s.CreateRepo(owner, body.Name); err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, s.repo(origin, owner, body.Name, body.Private))
	case r.Method == http.MethodGet && repoPath.MatchString(path):
		m := repoPath.FindStringSubmatch(path)
		if _, err := os.Stat(s.repoDir(m[1], m[2])); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		writeJSON(w, http.StatusOK, s.repo(origin, m[1], m[2], false))
	case r.Method == http.MethodDelete && repoPath.MatchString(path):
		m := repoPath.FindStringSubmatch(path)
		if err := s.DeleteRepo(m[1], m[2]); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": err.Error()})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && refsPath.MatchString(path):
		// Not a GitHub endpoint: the order refs arrived, for assertions.
		m := refsPath.FindStringSubmatch(path)
		refs, err := s.ReceivedRefs(m[1], m[2])
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"message": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"refs": refs})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
	}
}

func (s *Server) repo(origin, owner, name string, private bool) Repo {
	// Like GitHub, an empty repository reports the configured default name;
	// the first push then replaces it with the branch received.
	def, _ := s.DefaultBranch(owner, name)
	if def == "" {
		def = "main"
	}
	return Repo{
		Name: name, FullName: owner + "/" + name, DefaultBranch: def, Private: private,
		CloneURL: origin + "/" + owner + "/" + name + ".git",
		HTMLURL:  origin + "/" + owner + "/" + name,
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
