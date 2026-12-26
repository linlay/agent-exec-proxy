package link

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
	"github.com/linlay/agent-exec-proxy/internal/receipt"
	"github.com/linlay/agent-exec-proxy/internal/workspace"
)

func (s *session) previewScope(f frame, call invocation) string {
	return s.binding + "/" + s.receiptKey(f.Actor.Device, call.RunID, call.ToolCallID).ID()
}

func (s *session) preview(ctx context.Context, f frame, call invocation) frame {
	var a workspace.PreviewArgs
	if jsonutil.StrictDecode(call.Arguments, &a) != nil || a.Tool != call.Tool || a.FilePath == "" {
		return f.fail(400, "invalid_arguments")
	}
	if a.CheckAbsent && a.Tool == "file_write" && len(f.Payload) > maxInvokePayloadBytes {
		return f.fail(413, "request_too_large")
	}
	m := workspace.Mutation{PreviewArgs: a, Scope: s.previewScope(f, call)}
	mu := s.pathMutex(a.FilePath)
	mu.Lock()
	defer mu.Unlock()
	if ctx.Err() != nil {
		return f.fail(408, "target_timeout")
	}
	root := s.root
	if len(s.cfg.Workspace.Folders) > 0 {
		var ok bool
		root, ok = s.remote.Folders.RouteMutation(&m)
		if !ok {
			return s.toolFailure(f, call, "path_forbidden")
		}
	}
	p, code := m.Preview(root, s.cfg.Workspace)
	if code != "" {
		return s.toolFailure(f, call, code)
	}
	return f.reply(map[string]any{"toolCallId": call.ToolCallID, "bindingId": s.binding, "result": workspace.Result{}, "preview": p})
}

func (s *session) invokeMutation(ctx context.Context, f frame, call invocation) frame {
	var m workspace.Mutation
	if call.Tool == "file_write" {
		// The wire requires both replacement strings and write content.
		// Omission or null must never turn into a destructive empty string.
		var a struct {
			workspace.WriteArgs
			Content *string `json:"content"`
		}
		if jsonutil.StrictDecode(call.Arguments, &a) != nil || a.Content == nil {
			return f.fail(400, "invalid_arguments")
		}
		a.WriteArgs.Content = *a.Content
		m = a.WriteArgs.Mutation()
	} else {
		var a struct {
			workspace.EditArgs
			OldString *string `json:"oldString"`
			NewString *string `json:"newString"`
		}
		if jsonutil.StrictDecode(call.Arguments, &a) != nil || a.OldString == nil || a.NewString == nil {
			return f.fail(400, "invalid_arguments")
		}
		a.EditArgs.OldString, a.EditArgs.NewString = *a.OldString, *a.NewString
		m = a.EditArgs.Mutation()
	}
	if m.FilePath == "" || (m.PreviewDigest != "" && s.accepted == nil) {
		return f.fail(400, "invalid_arguments")
	}
	m.Scope = s.previewScope(f, call)
	root := s.root
	if len(s.cfg.Workspace.Folders) > 0 {
		var ok bool
		root, ok = s.remote.Folders.RouteMutation(&m)
		if !ok {
			return s.toolFailure(f, call, "path_forbidden")
		}
	}
	started := time.Now()
	return s.invokeWithReceipt(ctx, f, call, func(callCtx context.Context) (receipt.Status, any, string) {
		mu := s.pathMutex(m.FilePath)
		mu.Lock()
		res := m.Commit(callCtx, root, s.cfg.Workspace)
		mu.Unlock()
		payload := struct {
			ToolCallID string `json:"toolCallId"`
			BindingID  string `json:"bindingId"`
			workspace.WriteResult
		}{call.ToolCallID, s.binding, res}
		status, activity := receipt.StatusCompleted, "ok"
		if res.Result.Error == "exec_cancelled" {
			status, activity = receipt.StatusCancelled, "cancelled"
		} else if res.Result.ExitCode != 0 {
			status, activity = receipt.StatusFailed, "error"
		}
		s.recordActivity(call.Tool, activity, started)
		return status, payload, res.Result.Error
	})
}

func (s *session) invokeSearch(ctx context.Context, f frame, call invocation) frame {
	var a workspace.GrepArgs
	if call.Tool == "file_glob" {
		var g workspace.GlobArgs
		if jsonutil.StrictDecode(call.Arguments, &g) != nil {
			return f.fail(400, "invalid_arguments")
		}
		a.GlobArgs = g
	} else if jsonutil.StrictDecode(call.Arguments, &a) != nil {
		return f.fail(400, "invalid_arguments")
	}
	timeout := 60 * time.Second
	if call.TimeoutMS > 0 && call.TimeoutMS < timeout.Milliseconds() {
		timeout = time.Duration(call.TimeoutMS) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	started := time.Now()
	var res workspace.SearchResult
	if len(s.cfg.Workspace.Folders) > 0 {
		res = s.remote.Folders.Search(ctx, s.search, call.Tool, a)
	} else {
		res = s.search.Search(ctx, s.root, call.Tool, a)
	}
	status := "ok"
	if res.ExitCode != 0 {
		status = "error"
	}
	s.recordActivity(call.Tool, status, started)
	return f.reply(map[string]any{"toolCallId": call.ToolCallID, "bindingId": s.binding, "result": res})
}

// An old receipt must not disclose data from a removed folder.
func (s *session) receiptWorkspace() string {
	if len(s.cfg.Workspace.Folders) == 0 {
		return s.cfg.Workspace.ID
	}
	data, _ := json.Marshal(s.cfg.Workspace.Folders)
	return fmt.Sprintf("%s/%x", s.cfg.Workspace.ID, sha256.Sum256(data))
}
