package controllers_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
)

func todoServer(t *testing.T, workspacePath string, projects skillsProjects) *httptest.Server {
	t.Helper()
	svc := newFakeSessionService()
	s := svc.sessions["ao-1"]
	s.ProjectID = "proj-1"
	s.Metadata.WorkspacePath = workspacePath
	svc.sessions["ao-1"] = s
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.Config{DataDir: t.TempDir(), AllowedOrigins: []string{"app://renderer"}}
	srv := httptest.NewServer(httpd.NewRouterWithControl(cfg, log, nil, httpd.APIDeps{Sessions: svc, Projects: projects}, httpd.ControlDeps{}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSessionTodoParseToggleFallbackAndSafety(t *testing.T) {
	wsDir := t.TempDir()
	projDir := t.TempDir()
	projects := skillsProjects{paths: map[domain.ProjectID]string{"proj-1": projDir}}

	srv := todoServer(t, wsDir, projects)

	status, body := canvasCall(t, srv, http.MethodGet, "/api/v1/sessions/ao-1/todo", "")
	if status != http.StatusOK {
		t.Fatalf("missing todo status = %d body = %s", status, body)
	}
	var empty controllers.SessionTodoResponse
	if err := json.Unmarshal([]byte(body), &empty); err != nil || empty.Exists || len(empty.Items) != 0 {
		t.Fatalf("expected empty response, got %+v (%v)", empty, err)
	}

	status, _ = canvasCall(t, srv, http.MethodPatch, "/api/v1/sessions/ao-1/todo", `{"line":1,"done":true}`)
	if status != http.StatusNotFound {
		t.Fatalf("patch missing todo status = %d, want 404", status)
	}

	projTodo := filepath.Join(projDir, "todo.md")
	if err := os.WriteFile(projTodo, []byte("# Plan\n- [ ] Project task\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	status, body = canvasCall(t, srv, http.MethodGet, "/api/v1/sessions/ao-1/todo", "")
	if status != http.StatusOK {
		t.Fatalf("project fallback status = %d body = %s", status, body)
	}
	var fromProj controllers.SessionTodoResponse
	if err := json.Unmarshal([]byte(body), &fromProj); err != nil || !fromProj.Exists || len(fromProj.Items) != 1 || fromProj.Items[0].Text != "Project task" {
		t.Fatalf("unexpected project fallback: %+v (%v)", fromProj, err)
	}

	outsideFile := filepath.Join(t.TempDir(), "secret.md")
	if err := os.WriteFile(outsideFile, []byte("- [ ] Secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wsTodo := filepath.Join(wsDir, "todo.md")
	if err := os.Symlink(outsideFile, wsTodo); err != nil {
		t.Fatal(err)
	}
	status, body = canvasCall(t, srv, http.MethodGet, "/api/v1/sessions/ao-1/todo", "")
	if status != http.StatusOK || strings.Contains(body, "Secret") {
		t.Fatalf("symlink escape not blocked: %d %s", status, body)
	}
	_ = os.Remove(wsTodo)

	content := strings.Join([]string{
		"# Tasks",
		"- [ ] First checkbox",
		"- [X] Done checkbox",
		"* [ ] Star checkbox",
		"- Plain bullet",
		"1. Plain numbered",
		"```md",
		"- [ ] Ignored in code fence",
		"```",
		"",
	}, "\n")
	if err := os.WriteFile(wsTodo, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	status, body = canvasCall(t, srv, http.MethodGet, "/api/v1/sessions/ao-1/todo", "")
	if status != http.StatusOK {
		t.Fatalf("get workspace todo = %d %s", status, body)
	}
	var parsed controllers.SessionTodoResponse
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatal(err)
	}
	if !parsed.Exists || len(parsed.Items) != 5 {
		t.Fatalf("expected 5 items, got %+v", parsed.Items)
	}
	if parsed.Items[0].Line != 2 || parsed.Items[0].Done {
		t.Fatalf("item 0 = %+v", parsed.Items[0])
	}
	if parsed.Items[1].Line != 3 || !parsed.Items[1].Done {
		t.Fatalf("item 1 = %+v", parsed.Items[1])
	}
	if parsed.Items[3].Line != 5 || parsed.Items[3].Text != "Plain bullet" || parsed.Items[3].Done {
		t.Fatalf("item 3 = %+v", parsed.Items[3])
	}
	if parsed.Items[4].Line != 6 || parsed.Items[4].Text != "Plain numbered" || parsed.Items[4].Done {
		t.Fatalf("item 4 = %+v", parsed.Items[4])
	}

	status, body = canvasCall(t, srv, http.MethodPatch, "/api/v1/sessions/ao-1/todo", `{"line":5,"done":true}`)
	if status != http.StatusOK {
		t.Fatalf("toggle plain bullet = %d %s", status, body)
	}
	status, body = canvasCall(t, srv, http.MethodPatch, "/api/v1/sessions/ao-1/todo", `{"line":6,"done":true}`)
	if status != http.StatusOK {
		t.Fatalf("toggle plain numbered = %d %s", status, body)
	}
	status, body = canvasCall(t, srv, http.MethodPatch, "/api/v1/sessions/ao-1/todo", `{"line":3,"done":false}`)
	if status != http.StatusOK {
		t.Fatalf("uncheck checkbox = %d %s", status, body)
	}

	rawAfter, err := os.ReadFile(wsTodo)
	if err != nil {
		t.Fatal(err)
	}
	after := string(rawAfter)
	for _, want := range []string{"- [ ] Done checkbox", "- [x] Plain bullet", "- [x] Plain numbered"} {
		if !strings.Contains(after, want) {
			t.Fatalf("expected %q in updated file:\n%s", want, after)
		}
	}

	for _, bad := range []string{`{"line":0,"done":true}`, `{"line":1,"done":true}`, `{"line":8,"done":true}`, `{"line":99,"done":true}`} {
		status, _ = canvasCall(t, srv, http.MethodPatch, "/api/v1/sessions/ao-1/todo", bad)
		if status != http.StatusBadRequest {
			t.Fatalf("bad body %s status = %d, want 400", bad, status)
		}
	}
}
