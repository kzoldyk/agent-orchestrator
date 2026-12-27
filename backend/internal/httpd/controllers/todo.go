package controllers

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
)

const (
	sessionTodoPath = "/api/v1/sessions/{sessionId}/todo"
	todoFileName    = "todo.md"
	maxTodoFileSize = 1 << 20
)

var (
	todoCheckboxRe    = regexp.MustCompile(`^(\s*[-*]\s+)\[([ xX])\](\s+)(.*)$`)
	todoPlainBulletRe = regexp.MustCompile(`^(\s*)-\s+(.*)$`)
	todoPlainNumberRe = regexp.MustCompile(`^(\s*)\d+\.\s+(.*)$`)
)

func (c *SessionsController) registerTodoRoutes(r chi.Router) {
	r.Get("/sessions/{sessionId}/todo", c.getSessionTodo)
	r.Patch("/sessions/{sessionId}/todo", c.updateSessionTodo)
}

func (c *SessionsController) getSessionTodo(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, sessionTodoPath)
		return
	}
	sess, _, err := c.artifactSession(r.Context(), sessionID(r))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	todoPath, ok := c.resolveSessionTodoPath(r.Context(), sess)
	if !ok {
		envelope.WriteJSON(w, http.StatusOK, SessionTodoResponse{
			Exists: false,
			Path:   "",
			Items:  []SessionTodoItem{},
		})
		return
	}
	data, _, err := readTodoFile(todoPath)
	if err != nil {
		if os.IsNotExist(err) {
			envelope.WriteJSON(w, http.StatusOK, SessionTodoResponse{
				Exists: false,
				Path:   "",
				Items:  []SessionTodoItem{},
			})
			return
		}
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, SessionTodoResponse{
		Exists: true,
		Path:   todoPath,
		Items:  parseTodoItems(string(data)),
	})
}

func (c *SessionsController) updateSessionTodo(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPatch, sessionTodoPath)
		return
	}
	sess, _, err := c.artifactSession(r.Context(), sessionID(r))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	var in UpdateSessionTodoRequest
	if err := decodeJSON(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	if in.Line < 1 {
		envelope.WriteError(w, r, apierr.Invalid("INVALID_TODO_LINE", "line must be >= 1", nil))
		return
	}
	todoPath, ok := c.resolveSessionTodoPath(r.Context(), sess)
	if !ok {
		envelope.WriteError(w, r, apierr.NotFound("TODO_NOT_FOUND", "todo.md not found"))
		return
	}
	data, perm, err := readTodoFile(todoPath)
	if err != nil {
		if os.IsNotExist(err) {
			envelope.WriteError(w, r, apierr.NotFound("TODO_NOT_FOUND", "todo.md not found"))
			return
		}
		envelope.WriteError(w, r, err)
		return
	}
	updated, ok := toggleTodoLine(string(data), in.Line, in.Done)
	if !ok {
		envelope.WriteError(w, r, apierr.Invalid("INVALID_TODO_LINE", "line is not a todo item", nil))
		return
	}
	if updated != string(data) {
		if err := writeTodoFileAtomic(todoPath, []byte(updated), perm); err != nil {
			envelope.WriteError(w, r, err)
			return
		}
	}
	envelope.WriteJSON(w, http.StatusOK, SessionTodoResponse{
		Exists: true,
		Path:   todoPath,
		Items:  parseTodoItems(updated),
	})
}

func (c *SessionsController) resolveSessionTodoPath(ctx context.Context, sess domain.Session) (string, bool) {
	if p, ok := resolveTodoInRoot(sess.Metadata.WorkspacePath); ok {
		return p, true
	}
	if c.Projects != nil && sess.ProjectID != "" {
		if result, err := c.Projects.Get(ctx, sess.ProjectID); err == nil && result.Project != nil && !result.Project.FolderMissing {
			if p, ok := resolveTodoInRoot(result.Project.Path); ok {
				return p, true
			}
		}
	}
	return "", false
}

func resolveTodoInRoot(root string) (string, bool) {
	root = strings.TrimSpace(root)
	if root == "" {
		return "", false
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", false
	}
	evalRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", false
	}
	candidate := filepath.Join(evalRoot, todoFileName)
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(evalRoot, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return resolved, true
}

func readTodoFile(path string) ([]byte, os.FileMode, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, err
	}
	if info.Size() > maxTodoFileSize {
		return nil, 0, apierr.Invalid("TODO_TOO_LARGE", "todo.md exceeds size limit", nil)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	return data, info.Mode().Perm(), nil
}

func writeTodoFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".todo-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func isFenceLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")
}

func parseTodoItems(content string) []SessionTodoItem {
	items := []SessionTodoItem{}
	lines := strings.Split(content, "\n")
	inFence := false
	for i, raw := range lines {
		line := strings.TrimSuffix(raw, "\r")
		if isFenceLine(line) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if m := todoCheckboxRe.FindStringSubmatch(line); m != nil {
			text := strings.TrimSpace(m[4])
			if text == "" {
				continue
			}
			items = append(items, SessionTodoItem{
				Line: i + 1,
				Text: text,
				Done: m[2] == "x" || m[2] == "X",
			})
			continue
		}
		if m := todoPlainBulletRe.FindStringSubmatch(line); m != nil {
			text := strings.TrimSpace(m[2])
			if text == "" || strings.HasPrefix(text, "---") {
				continue
			}
			items = append(items, SessionTodoItem{
				Line: i + 1,
				Text: text,
				Done: false,
			})
			continue
		}
		if m := todoPlainNumberRe.FindStringSubmatch(line); m != nil {
			text := strings.TrimSpace(m[2])
			if text == "" {
				continue
			}
			items = append(items, SessionTodoItem{
				Line: i + 1,
				Text: text,
				Done: false,
			})
		}
	}
	return items
}

func toggleTodoLine(content string, lineNumber int, done bool) (string, bool) {
	lines := strings.Split(content, "\n")
	if lineNumber < 1 || lineNumber > len(lines) {
		return content, false
	}
	inFence := false
	for i := 0; i < lineNumber-1; i++ {
		if isFenceLine(strings.TrimSuffix(lines[i], "\r")) {
			inFence = !inFence
		}
	}
	if inFence {
		return content, false
	}
	raw := lines[lineNumber-1]
	hasCR := strings.HasSuffix(raw, "\r")
	line := strings.TrimSuffix(raw, "\r")
	if isFenceLine(line) {
		return content, false
	}
	var updated string
	if m := todoCheckboxRe.FindStringSubmatch(line); m != nil {
		if strings.TrimSpace(m[4]) == "" {
			return content, false
		}
		mark := " "
		if done {
			mark = "x"
		}
		updated = m[1] + "[" + mark + "]" + m[3] + m[4]
	} else if m := todoPlainBulletRe.FindStringSubmatch(line); m != nil {
		text := strings.TrimSpace(m[2])
		if text == "" || strings.HasPrefix(text, "---") {
			return content, false
		}
		if done {
			updated = m[1] + "- [x] " + m[2]
		} else {
			updated = line
		}
	} else if m := todoPlainNumberRe.FindStringSubmatch(line); m != nil {
		text := strings.TrimSpace(m[2])
		if text == "" {
			return content, false
		}
		if done {
			updated = m[1] + "- [x] " + m[2]
		} else {
			updated = line
		}
	} else {
		return content, false
	}
	if hasCR {
		updated += "\r"
	}
	lines[lineNumber-1] = updated
	return strings.Join(lines, "\n"), true
}
