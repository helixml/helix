package spectask

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/helixml/helix/api/pkg/types"
)

func TestCreateCommandSendsAttachmentsInlineToAvoidAutoStartRace(t *testing.T) {
	dir := t.TempDir()
	briefPath := filepath.Join(dir, "brief.md")
	attachPath := filepath.Join(dir, "scope.json")
	if err := os.WriteFile(briefPath, []byte("Full task brief content"), 0o600); err != nil {
		t.Fatalf("write brief: %v", err)
	}
	if err := os.WriteFile(attachPath, []byte(`{"scope":"demo"}`), 0o600); err != nil {
		t.Fatalf("write attachment: %v", err)
	}

	var gotReq types.CreateTaskRequest
	var postCreateUploadCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/spec-tasks/from-prompt":
			if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"spt_attach_test","name":"attach repro","status":"queued_implementation"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/spec-tasks/spt_attach_test/attachments":
			postCreateUploadCalls++
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.Error(w, "unexpected request: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer server.Close()

	t.Setenv("HELIX_URL", server.URL)
	t.Setenv("HELIX_API_KEY", "test-token")

	cmd := newCreateCommand()
	cmd.SetArgs([]string{
		"--project", "prj_test",
		"--name", "attach repro",
		"--prompt-file", briefPath,
		"--attach", attachPath,
		"--just-do-it",
		"--auto-start",
		"--quiet",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("create command failed: %v", err)
	}

	if gotReq.Prompt != "Full task brief content" {
		t.Fatalf("Prompt = %q, want %q", gotReq.Prompt, "Full task brief content")
	}
	if !gotReq.AutoStart {
		t.Fatalf("AutoStart = false, want true")
	}
	if len(gotReq.Attachments) != 1 {
		t.Fatalf("inline Attachments len = %d, want 1 (postCreateUploadCalls=%d)", len(gotReq.Attachments), postCreateUploadCalls)
	}
	if gotReq.Attachments[0].Name != "scope.json" {
		t.Fatalf("Attachment[0].Name = %q, want %q", gotReq.Attachments[0].Name, "scope.json")
	}
	decoded, err := base64.StdEncoding.DecodeString(gotReq.Attachments[0].ContentBase64)
	if err != nil || string(decoded) != `{"scope":"demo"}` {
		t.Fatalf("Attachment[0] decoded = %q (err=%v), want %q", string(decoded), err, `{"scope":"demo"}`)
	}
	if postCreateUploadCalls != 0 {
		t.Fatalf("postCreateUploadCalls = %d, want 0", postCreateUploadCalls)
	}
}
