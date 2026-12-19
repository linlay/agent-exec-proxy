package workspace

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func setupRoot(t *testing.T) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func TestReadPages(t *testing.T) {
	r := setupRoot(t)
	const text = "first\n二\nlast"
	if err := r.WriteFile("readme", []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	first := Read(r, ReadArgs{FilePath: "@workspace/readme", Limit: new(2)})
	want := Snapshot{
		Path:       "@workspace/readme",
		SHA256:     fmt.Sprintf("%x", sha256.Sum256([]byte(text))),
		TotalLines: 3,
		StartLine:  1,
		EndLine:    2,
		HasMore:    true,
		NextOffset: 3,
		SizeBytes:  int64(len(text)),
	}
	if first.Result.Output != "first\n二\n" || first.Snapshot == nil || *first.Snapshot != want {
		t.Fatalf("%+v %+v", first, first.Snapshot)
	}
	last := Read(r, ReadArgs{FilePath: "readme", Offset: &first.Snapshot.NextOffset, AddLineNumbers: true})
	want.StartLine, want.EndLine, want.HasMore, want.NextOffset = 3, 3, false, 0
	if last.Result.Output != "     3\tlast" || last.Snapshot == nil || *last.Snapshot != want {
		t.Fatalf("%+v %+v", last, last.Snapshot)
	}
	if err := r.WriteFile("readme", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	empty := Read(r, ReadArgs{FilePath: "readme"})
	if empty.Snapshot == nil || empty.Snapshot.SHA256 == want.SHA256 || empty.Snapshot.TotalLines != 0 || empty.Snapshot.HasMore {
		t.Fatal(empty)
	}
}

func TestWorkspaceBoundary(t *testing.T) {
	r := setupRoot(t)
	other := t.TempDir()
	for _, path := range []string{filepath.Join(other, "private"), filepath.Join(r.Name(), ".env")} {
		if err := os.WriteFile(path, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	symlinksCreated := true
	if err := os.Symlink(other, filepath.Join(r.Name(), "outside")); err != nil {
		if runtime.GOOS == "windows" {
			symlinksCreated = false
		} else {
			t.Fatal(err)
		}
	}
	if symlinksCreated {
		if err := os.Symlink(".env", filepath.Join(r.Name(), "alias")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(other, "private"), filepath.Join(r.Name(), "hardlink")); err != nil {
		t.Fatal(err)
	}
	paths := []string{"hardlink", "", "/etc/passwd", "../private", "dir/../../private", "@workspace/../private", "@root/private", "@chat/a", `C:\test`, "file:stream", "./.env", ".env", ".git/config", "@workspace//private", "foo\x00bar", "CON", "NUL"}
	if symlinksCreated {
		paths = append(paths, "alias", "outside/private")
	}
	for _, path := range paths {
		got := Read(r, ReadArgs{FilePath: path})
		if got.Snapshot != nil || got.Result.ExitCode == 0 || got.Result.Output != "" || got.Result.Error == "" {
			t.Fatalf("unexpected read %q: %+v", path, got)
		}
	}
}

func TestReadLimits(t *testing.T) {
	r := setupRoot(t)
	for name, data := range map[string]string{
		"long":    strings.Repeat("a", maxPageBytes+1),
		"big":     strings.Repeat("b", maxFileBytes+1),
		"page":    strings.Repeat("c", maxPageBytes-1) + "\nnext\n",
		"binary":  "x\x00y",
		"invalid": "\xff",
	} {
		if err := r.WriteFile(name, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	page := Read(r, ReadArgs{FilePath: "page"})
	if len(page.Result.Output) != maxPageBytes || page.Snapshot.NextOffset != 2 || page.Snapshot.TotalLines != 2 {
		t.Fatal("bad page")
	}
	for _, tc := range []struct {
		args ReadArgs
		code string
	}{
		{ReadArgs{FilePath: "long"}, "line_too_long"},
		{ReadArgs{FilePath: "big"}, "file_too_large"},
		{ReadArgs{FilePath: "binary"}, "unsupported_content"},
		{ReadArgs{FilePath: "invalid"}, "unsupported_content"},
		{ReadArgs{FilePath: "page", Encoding: "gbk"}, "unsupported_encoding"},
		{ReadArgs{FilePath: "page", Offset: new(0)}, "invalid_page"},
		{ReadArgs{FilePath: "page", Limit: new(-1)}, "invalid_page"},
		{ReadArgs{FilePath: "page", Offset: new(3)}, "offset_out_of_range"},
	} {
		got := Read(r, tc.args)
		if got.Result.Error != tc.code || got.Snapshot != nil {
			t.Fatalf("want %q, got %+v", tc.code, got)
		}
	}
}
