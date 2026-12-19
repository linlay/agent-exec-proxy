package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

func TestWritePreconditionsAtomicUpdateAndSecurity(t *testing.T) {
	r := setupRoot(t)
	disabled := config.WritePolicy{Enabled: false}
	if res := WriteWithPolicy(r, WriteArgs{FilePath: "a.txt", Content: "hi", IfAbsent: true}, disabled); res.Result.Error != "write_disabled" {
		t.Fatalf("expected write_disabled, got %+v", res)
	}

	policy := config.WritePolicy{
		Enabled:            true,
		MaxFileBytes:       1024,
		AllowCreateParents: false,
		DenyGlobs:          []string{"*.secret", "locked/*"},
	}

	// Missing or conflicting preconditions rejected.
	if res := WriteWithPolicy(r, WriteArgs{FilePath: "a.txt", Content: "hi"}, policy); res.Result.Error != "precondition_required" {
		t.Fatalf("expected precondition_required, got %+v", res)
	}
	if res := WriteWithPolicy(r, WriteArgs{
		FilePath:     "a.txt",
		Content:      "hi",
		IfAbsent:     true,
		ExpectedFile: &ExpectedFile{Path: "a.txt", SHA256: "0000000000000000000000000000000000000000000000000000000000000000"},
	}, policy); res.Result.Error != "invalid_precondition" {
		t.Fatalf("expected invalid_precondition, got %+v", res)
	}

	// Deny globs and dotfiles rejected.
	for _, denied := range []string{"api.secret", "locked/key.txt", ".env", "../escape.txt"} {
		if res := WriteWithPolicy(r, WriteArgs{FilePath: denied, Content: "x", IfAbsent: true}, policy); res.Result.Error != "path_forbidden" {
			t.Fatalf("expected path_forbidden for %q, got %+v", denied, res)
		}
	}

	// Missing parent rejected when allowCreateParents=false, created when true.
	if res := WriteWithPolicy(r, WriteArgs{FilePath: "sub/note.txt", Content: "v1\n", IfAbsent: true}, policy); res.Result.Error != "parent_not_found" {
		t.Fatalf("expected parent_not_found, got %+v", res)
	}
	policy.AllowCreateParents = true
	created := WriteWithPolicy(r, WriteArgs{FilePath: "@workspace/sub/note.txt", Content: "v1\n", IfAbsent: true}, policy)
	if created.Result.ExitCode != 0 || !created.Created || created.Snapshot == nil || created.Snapshot.Path != "@workspace/sub/note.txt" {
		t.Fatalf("create failed: %+v", created)
	}

	// Duplicate ifAbsent create fails cleanly.
	if dup := WriteWithPolicy(r, WriteArgs{FilePath: "sub/note.txt", Content: "v2\n", IfAbsent: true}, policy); dup.Result.Error != "file_already_exists" {
		t.Fatalf("expected file_already_exists, got %+v", dup)
	}

	// Optimistic lock overwrite succeeds with matching SHA-256.
	updated := WriteWithPolicy(r, WriteArgs{
		FilePath:     "sub/note.txt",
		Content:      "v2\nline2\n",
		ExpectedFile: &ExpectedFile{Path: "@workspace/sub/note.txt", SHA256: created.Snapshot.SHA256},
	}, policy)
	if updated.Result.ExitCode != 0 || !updated.Overwritten || updated.PreviousSHA256 != created.Snapshot.SHA256 || updated.Snapshot.TotalLines != 2 {
		t.Fatalf("overwrite failed: %+v", updated)
	}

	// Stale SHA-256 fails with file_modified_since_read.
	if stale := WriteWithPolicy(r, WriteArgs{
		FilePath:     "sub/note.txt",
		Content:      "v3\n",
		ExpectedFile: &ExpectedFile{Path: "sub/note.txt", SHA256: created.Snapshot.SHA256},
	}, policy); stale.Result.Error != "file_modified_since_read" {
		t.Fatalf("expected file_modified_since_read, got %+v", stale)
	}

	// Missing file overwrite fails with file_not_found.
	if missing := WriteWithPolicy(r, WriteArgs{
		FilePath:     "sub/missing.txt",
		Content:      "x",
		ExpectedFile: &ExpectedFile{Path: "sub/missing.txt", SHA256: created.Snapshot.SHA256},
	}, policy); missing.Result.Error != "file_not_found" {
		t.Fatalf("expected file_not_found, got %+v", missing)
	}

	// Verify content on disk via Read.
	readBack := Read(r, ReadArgs{FilePath: "sub/note.txt"})
	if readBack.Result.Output != "v2\nline2\n" || readBack.Snapshot.SHA256 != updated.Snapshot.SHA256 {
		t.Fatalf("read back mismatch: %+v", readBack)
	}
}

func TestResolveSubdir(t *testing.T) {
	r := setupRoot(t)
	if err := r.Mkdir("pkg", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r.WriteFile("pkg/file.go", []byte("package pkg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, logical, ok := ResolveSubdir(r, "@workspace")
	if !ok || dir != r.Name() || logical != "@workspace" {
		t.Fatalf("root resolve failed: %q %q %t", dir, logical, ok)
	}
	dir, logical, ok = ResolveSubdir(r, "@workspace/pkg")
	if !ok || dir != filepath.Join(r.Name(), "pkg") || logical != "@workspace/pkg" {
		t.Fatalf("subdir resolve failed: %q %q %t", dir, logical, ok)
	}
	for _, bad := range []string{"../", "@workspace/pkg/file.go", ".git", "@root/tmp"} {
		if _, _, ok := ResolveSubdir(r, bad); ok {
			t.Fatalf("accepted invalid cwd %q", bad)
		}
	}
	_ = os.ErrNotExist
}
