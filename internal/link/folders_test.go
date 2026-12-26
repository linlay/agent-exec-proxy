package link

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/transfer"
	"github.com/linlay/agent-exec-proxy/internal/workspace"
)

func TestAuthorizedFolders(t *testing.T) {
	cfg := sampleConfig(t)
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"alpha", "beta", "private"} {
		root := filepath.Join(parent, dir)
		if err := os.Mkdir(root, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "doc.txt"), []byte(dir), 0600); err != nil {
			t.Fatal(err)
		}
		if dir != "private" {
			if err := cfg.Workspace.AddFolder(root); err != nil {
				t.Fatal(err)
			}
		}
	}
	cfg.Workspace.Write.Enabled = true
	cfg.Workspace.Edit.Enabled = true
	if binary, err := exec.LookPath("rg"); err == nil {
		cfg.Workspace.Search = config.SearchPolicy{Enabled: true, RipgrepPath: binary}
	}
	cfg.Remote.FileTransfer.DownloadEnabled = true
	if err := cfg.ApplyDefaultsAndValidate("", config.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	dirs, err := workspace.OpenFolders(cfg.Workspace.Folders)
	if err != nil {
		t.Fatal(err)
	}
	defer dirs.Close()
	xfer := transfer.NewManager(cfg.GatewayURL, cfg.Remote.FileTransfer, cfg.Workspace.Root, nil, nil)
	xfer.UseFolders(dirs)
	s := testFileSession(t, cfg, RemoteProtocol)
	s.remote = &RemoteServices{Folders: dirs, Transfer: xfer}
	s.acceptTools(s.offeredTools())
	desc := toolRequest(t, s, opDescribe, struct{}{})
	if !bytes.Contains(desc.Data, []byte(`"workspacePaths":["@workspace/alpha","@workspace/beta"]`)) || bytes.Contains(desc.Data, []byte(parent)) {
		t.Fatalf("describe: %s", desc.Data)
	}
	for _, op := range []string{opDesktopOpen, opSSHOpen} {
		if got := toolRequest(t, s, op, struct{}{}); got.Code != 403 {
			t.Fatal("whole-machine access", op)
		}
	}
	invoke := func(op, tool, id string, args any) frame {
		return toolRequest(t, s, op, invocation{Tool: tool, IssuedAtUnix: time.Now().Unix(), RunID: "run", ToolCallID: id, WorkspaceID: "demo", BindingID: s.binding, Arguments: encode(t, args)})
	}
	read := func(path string) workspace.ReadResult {
		got := invoke(opInvoke, "file_read", "read", workspace.ReadArgs{FilePath: path})
		var reply workspace.ReadResult
		if err := json.Unmarshal(got.Data, &reply); err != nil {
			t.Fatal(err, got)
		}
		return reply
	}
	for _, alias := range dirs.Order {
		path := "@workspace/" + alias + "/doc.txt"
		res := read(path)
		if res.Snapshot == nil || res.Snapshot.Path != path || res.Result.Output != alias {
			t.Fatalf("read %s: %+v", path, res)
		}
		ls, err := xfer.List(t.Context(), transfer.Actor{}, transfer.ListRequest{RootID: alias})
		if err != nil || len(ls.Entries) != 1 || ls.Entries[0].Name != "doc.txt" {
			t.Fatal(ls, err)
		}
	}
	if _, err := xfer.List(t.Context(), transfer.Actor{}, transfer.ListRequest{RootID: "private"}); err == nil {
		t.Fatal("transfer accepted unauthorized root")
	}
	if cfg.SearchEnabled() && slices.Contains(s.enabledTools(), "file_glob") {
		res := invoke(opInvoke, "file_glob", "glob", workspace.GlobArgs{Pattern: "*.txt"})
		if !bytes.Contains(res.Data, []byte(`["alpha/doc.txt","beta/doc.txt"]`)) {
			t.Fatal(string(res.Data))
		}
		res = invoke(opInvoke, "file_grep", "grep", workspace.GrepArgs{GlobArgs: workspace.GlobArgs{Pattern: "beta", Path: "@workspace/beta"}})
		if !bytes.Contains(res.Data, []byte(`"beta/doc.txt"`)) {
			t.Fatal(string(res.Data))
		}
	}
	outside := filepath.Join(parent, "private", "doc.txt")
	_ = os.Symlink(filepath.Dir(outside), filepath.Join(parent, "beta", "link"))
	_ = os.Link(outside, filepath.Join(parent, "alpha", "hardlink"))
	for _, bad := range []string{"doc.txt", "@workspace/private/doc.txt", "@workspace/alpha/../private/doc.txt", "@workspace/beta/link/doc.txt", "@workspace/alpha/hardlink", outside, "@workspace/beta//foo", "@workspace/alpha/@workspace/beta/doc.txt", "alpha/../../private/doc.txt"} {
		if got := read(bad); got.Snapshot != nil || got.Result.ExitCode == 0 {
			t.Fatalf("read escaped %q", bad)
		}
	}
	denied := invoke(opInvoke, "file_write", "bad", workspace.WriteArgs{FilePath: "@workspace/alpha/../private/new", Content: "no", IfAbsent: true})
	if !bytes.Contains(denied.Data, []byte("path_forbidden")) {
		t.Fatal("write escaped", string(denied.Data))
	}
	dest := "@workspace/beta/new.txt"
	prev := invoke(opPreview, "file_write", "create", workspace.PreviewArgs{Tool: "file_write", FilePath: dest, CheckAbsent: true})
	var p struct{ Preview workspace.Preview }
	if err := json.Unmarshal(prev.Data, &p); err != nil || p.Preview.Path != dest {
		t.Fatal(err, string(prev.Data))
	}
	created := invoke(opInvoke, "file_write", "create", workspace.WriteArgs{FilePath: dest, Content: "only beta", IfAbsent: true, PreviewDigest: p.Preview.PreviewDigest})
	if !bytes.Contains(created.Data, []byte(`"created":true`)) || read(dest).Result.Output != "only beta" {
		t.Fatal(string(created.Data))
	}
	if read("alpha/new.txt").Snapshot != nil {
		t.Fatal("misdirected write")
	}
	actual := read("beta/doc.txt")
	expected := &workspace.ExpectedFile{Path: "@workspace/alpha/doc.txt", SHA256: actual.Snapshot.SHA256}
	mismatch := invoke(opInvoke, "file_write", "mismatch", workspace.WriteArgs{FilePath: "beta/doc.txt", ExpectedFile: expected, Content: "bad"})
	if !bytes.Contains(mismatch.Data, []byte("path_forbidden")) {
		t.Fatal("accepted a precondition from a different folder")
	}
	expected.Path = actual.Snapshot.Path
	updated := invoke(opInvoke, "file_write", "update", workspace.WriteArgs{FilePath: "beta/doc.txt", ExpectedFile: expected, Content: "updated"})
	if !bytes.Contains(updated.Data, []byte("overwritten")) || read("beta/doc.txt").Result.Output != "updated" || read("alpha/doc.txt").Result.Output != "alpha" {
		t.Fatal(string(updated.Data))
	}
	old := s.receiptWorkspace()
	s.cfg.Workspace.Folders = s.cfg.Workspace.Folders[:1]
	if old == s.receiptWorkspace() {
		t.Fatal("receipt namespace must change after removal")
	}
	if err := os.Rename(filepath.Join(parent, "beta"), filepath.Join(parent, "moved")); err == nil {
		if err := os.Symlink(filepath.Join(parent, "private"), filepath.Join(parent, "beta")); err == nil && read("beta/doc.txt").Snapshot != nil {
			t.Fatal("replaced folder remained available")
		}
	}
}
