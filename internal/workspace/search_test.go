package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

func testSearcher(t *testing.T, r *os.Root) *Searcher {
	t.Helper()
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("ripgrep unavailable")
	}
	s := NewSearcher(config.SearchPolicy{Enabled: true}, r.Name())
	if s == nil {
		t.Fatal("ripgrep probe failed")
	}
	return s
}

func TestSensitivePolicy(t *testing.T) {
	r := setupRoot(t)
	for _, path := range []string{".gitignore", ".env.defaults", ".env.example", ".env.template", ".env.sample", ".env.dist", ".editorconfig", ".eslintrc"} {
		if err := r.WriteFile(path, []byte("ok"), 0600); err != nil {
			t.Fatal(err)
		}
		if got := Read(r, ReadArgs{FilePath: "@workspace/" + path}); got.Result.Output != "ok" {
			t.Fatal(path, got)
		}
	}
	for _, path := range []string{".git/index", "sub/.GiT/config", ".ssh/file", ".aws/a", ".gnupg/a", ".kube/config", "foo/.docker/CONFIG.json",
		".env", ".env.local", ".env.development", ".npmrc", ".netrc", ".pypirc", "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa",
		"key.PEM", "a.p12", "a.PfX", "a.key", ".proxy-tmp-hidden", "src/.PROXY-XFER-pending",
		"~/abc", "../outside", "@runtime/x", "/tmp/f", "a:b", "a\\b", "f\n"} {
		if _, ok := localPath(path); ok {
			t.Errorf("accepted protected path %q", path)
		}
	}
}

func TestManagedSearch(t *testing.T) {
	r := setupRoot(t)
	s := testSearcher(t, r)
	for _, p := range []string{".git", ".ssh", ".docker", "src", "src/sub"} {
		if err := r.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{".git/config", ".env", ".env.dev", "src/secret.PEM", ".ssh/conf", ".docker/config.json",
		"src/.proxy-xfer-pending", "src/.proxy-tmp-pending",
		"src/main.go", "src/sub/b.go", "src/main.txt", ".gitignore", ".env.example", "odd\nfile"} {
		if err := r.WriteFile(filepath.FromSlash(p), []byte("header\nNeedle1\nnext\nneedle2\n"), 0600); err != nil && p != "odd\nfile" {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("needle"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(r.Name(), "hard")); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(outside, filepath.Join(r.Name(), "sym"))
	_ = os.Symlink(".ssh", filepath.Join(r.Name(), "linked"))
	run := func(tool string, a GrepArgs, want ...string) SearchResult {
		t.Helper()
		got := s.Search(t.Context(), r, tool, a)
		if got.ExitCode != 0 || !slices.Equal(got.Results, want) {
			t.Fatalf("%s %+v got %+v want %v", tool, a, got, want)
		}
		return got
	}
	want := []string{".env.example", ".gitignore", "src/main.go", "src/main.txt", "src/sub/b.go"}
	a := GrepArgs{GlobArgs: GlobArgs{Pattern: "**/*", HeadLimit: 2}}
	if first := run("file_glob", a, want[:2]...); !first.Truncated || first.MatchCount != len(want) {
		t.Fatal(first)
	}
	a.Offset, a.HeadLimit = 2, 0
	if rest := run("file_glob", a, want[2:]...); rest.Truncated || rest.MatchCount != len(want) {
		t.Fatal(rest)
	}
	a = GrepArgs{GlobArgs: GlobArgs{Pattern: "needle[12]"}, CaseInsensitive: true}
	run("file_grep", a, want...)
	a.OutputMode = "count"
	a.Path = "@workspace/src"
	a.Glob = "main.*"
	a.Type = "go"
	run("file_grep", a, "src/main.go:2")
	a.Type, a.Glob, a.Path, a.OutputMode = "", "", "src/main.go", "content"
	a.Pattern = "^needle1"
	a.Context = 1
	run("file_grep", a, "src/main.go:1-header", "src/main.go:2:Needle1", "src/main.go:3-next")
	a.LineNumbers = new(false)
	a.Context = 0
	a.Multiline = true
	a.Pattern = "needle1.*next"
	run("file_grep", a, "src/main.go:Needle1", "src/main.go:next")
	a.Pattern = "absent"
	run("file_grep", a)
	a.Pattern = "(?"
	if res := s.Search(t.Context(), r, "file_grep", a); res.Error != "grep_invalid_pattern" {
		t.Fatal(res)
	}
	for _, tc := range []struct{ tool, path, pattern, glob, typ, mode, code string }{
		{"file_glob", ".git", "*", "", "", "", "path_forbidden"},
		{"file_glob", "", "../*", "", "", "", "glob_invalid_pattern"},
		{"file_glob", "", "[", "", "", "", "glob_invalid_pattern"},
		{"file_grep", "../foo", "x", "", "", "", "path_forbidden"},
		{"file_grep", ".env", "x", "", "", "", "path_forbidden"},
		{"file_grep", "linked", "x", "", "", "", "grep_invalid_path"},
		{"file_grep", "", "x", "[", "", "", "grep_invalid_glob"},
		{"file_grep", "", "x", "", "no_such_type", "", "grep_invalid_type"},
		{"file_grep", "", "x", "", "", "files", "grep_invalid_mode"},
	} {
		res := s.Search(t.Context(), r, tc.tool, GrepArgs{GlobArgs: GlobArgs{Pattern: tc.pattern, Path: tc.path}, Glob: tc.glob, Type: tc.typ, OutputMode: tc.mode})
		if res.Error != tc.code || len(res.Results) > 0 || res.MatchCount != 0 {
			t.Errorf("%+v result %+v", tc, res)
		}
	}
}

func TestSearchLimitsAndAvailability(t *testing.T) {
	r := setupRoot(t)
	bin := filepath.Join(r.Name(), "rg")
	if err := os.WriteFile(bin, []byte("not executable"), 0600); err != nil {
		t.Fatal(err)
	}
	if NewSearcher(config.SearchPolicy{Enabled: true, RipgrepPath: bin}, r.Name()) != nil {
		t.Fatal("accepted workspace rg")
	}
	if NewSearcher(config.SearchPolicy{Enabled: true, RipgrepPath: filepath.Join(t.TempDir(), "missing")}, r.Name()) != nil {
		t.Fatal("accepted missing rg")
	}
	s := testSearcher(t, r)
	if err := r.WriteFile("many", []byte(strings.Repeat(strings.Repeat("<", 25)+"\n", 5000)), 0600); err != nil {
		t.Fatal(err)
	}
	a := GrepArgs{GlobArgs: GlobArgs{Pattern: "<"}, OutputMode: "content"}
	res := s.Search(t.Context(), r, "file_grep", a)
	if !res.Truncated || res.MatchCount != 5000 || len(res.Results) == 0 || len(res.Results) > 1800 {
		t.Fatalf("bad budget: %d/%d", len(res.Results), res.MatchCount)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := s.Search(ctx, r, "file_grep", a); got.Error != "target_timeout" {
		t.Fatal(got)
	}
}
