package workspace

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

func TestPreviewAndEdit(t *testing.T) {
	root := setupRoot(t)
	cfg := config.WorkspaceConfig{Edit: config.EditPolicy{Enabled: true}}
	const original = "private1\nfoo foo\nprivate2\nfoo\nprivate3"
	if err := root.WriteFile("a", []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	before := Read(root, ReadArgs{FilePath: "a"}).Snapshot
	m := EditArgs{FilePath: "a", OldString: "foo", NewString: "bar\nbaz", ExpectedFile: &ExpectedFile{before.Path, before.SHA256}}.Mutation()
	fail := func(m Mutation, code string) {
		t.Helper()
		if got := m.Commit(t.Context(), root, cfg); got.Result.Error != code || got.Snapshot != nil {
			t.Fatalf("expected %s got %+v", code, got)
		}
		if data, err := root.ReadFile("a"); err != nil || string(data) != original {
			t.Fatal("unexpected mutation")
		}
	}
	fail(m, "file_edit_multiple_matches")
	m.ReplaceAll = true
	p, code := m.Preview(root, cfg)
	if code != "" || !p.Exists || p.SHA256 != before.SHA256 || p.TotalLines != 5 || len(p.Matches) != 3 || p.ReplacementCount != 3 ||
		p.Matches[2] != (LineRange{4, 4}) || strings.Contains(p.Diff, "private") || !strings.Contains(p.Diff, "+bar") || len(p.PreviewDigest) != 64 {
		t.Fatalf("preview: %+v %q", p, code)
	}
	m.PreviewDigest = p.PreviewDigest
	fail(m, "file_edit_unseen_region")
	m.ReadRanges = []LineRange{{2, 2}}
	fail(m, "file_edit_unseen_region")
	m.ReadRanges = []LineRange{{2, 99}}
	fail(m, "invalid_arguments")
	m.ReadRanges = []LineRange{{4, 4}, {2, 2}}
	bad := m
	bad.OldString = "absent"
	fail(bad, "file_edit_string_not_found")
	bad = m
	bad.Scope = "changed binding"
	fail(bad, "invalid_arguments")
	bad = m
	bad.NewString = "different"
	fail(bad, "invalid_arguments")
	bad = m
	bad.ExpectedFile = &ExpectedFile{before.Path, strings.Repeat("0", 64)}
	fail(bad, "file_edit_modified_since_read")
	bad = m
	bad.ExpectedFile = &ExpectedFile{"elsewhere", before.SHA256}
	fail(bad, "invalid_precondition")
	bad = m
	bad.ExpectedFile = nil
	fail(bad, "precondition_required")
	bad = m
	bad.OldString = ""
	fail(bad, "file_edit_file_exists")
	res := m.Commit(t.Context(), root, cfg)
	if res.Result.ExitCode != 0 || res.Created || res.Replacements != 3 || !res.ReplaceAll || res.PreviousSHA256 != before.SHA256 ||
		!slices.Equal(res.LineEdits, []LineEdit{{2, 2, 3}, {4, 4, 2}}) || res.Snapshot.TotalLines != 8 || res.Snapshot.StartLine != 0 ||
		res.LineStats.AddedLines != 3 || res.LineStats.EditedLines != 2 {
		t.Fatalf("%+v", res)
	}
	after := Read(root, ReadArgs{FilePath: "a"})
	if after.Result.Output != strings.ReplaceAll(original, "foo", "bar\nbaz") || after.Snapshot.SHA256 != res.Snapshot.SHA256 {
		t.Fatal(after)
	}
	// Consecutive edit with ranges shifted by the first edit.
	next := EditArgs{FilePath: "a", OldString: "bar\nbaz", NewString: "X", ReplaceAll: true,
		ExpectedFile: &ExpectedFile{before.Path, res.Snapshot.SHA256}, ReadRanges: []LineRange{{2, 3}, {4, 4}, {6, 7}}}.Mutation()
	if got := next.Commit(t.Context(), root, cfg); got.Result.ExitCode != 0 || got.Snapshot.TotalLines != 5 {
		t.Fatal(got)
	}
}

func TestEditLineBoundaries(t *testing.T) {
	for _, tc := range []struct {
		before, old, new string
		edits            []LineEdit
	}{
		{"a\nb\n", "a\n", "", []LineEdit{{1, 1, 0}}},
		{"a\nb", "\n", "", []LineEdit{{1, 2, 1}}},
		{"a\nb", "b", "", []LineEdit{{2, 2, 0}}},
		{"a", "a", "b\n", []LineEdit{{1, 1, 1}}},
		{"a\n", "a\n", "b", []LineEdit{{1, 1, 1}}},
		{"a\na\na", "a", "b\n", []LineEdit{{1, 1, 2}, {2, 2, 2}, {3, 3, 1}}},
		{"a\r\nb\r\n", "a\r\nb", "é", []LineEdit{{1, 2, 1}}},
	} {
		c := change{before: []byte(tc.before), limit: 1024}
		c.preview.TotalLines = countLines(c.before)
		m := EditArgs{OldString: tc.old, NewString: tc.new, ReplaceAll: true, ReadRanges: []LineRange{{1, c.preview.TotalLines}}}.Mutation()
		if code := c.replace(m, false); code != "" || !slices.Equal(c.edits, tc.edits) {
			t.Errorf("%q %s %+v", tc.before, code, c.edits)
		}
	}
}

func TestMutationSafety(t *testing.T) {
	r := setupRoot(t)
	cfg := config.WorkspaceConfig{Write: config.WritePolicy{Enabled: true, AllowCreateParents: true, DenyGlobs: []string{"*.secret"}}, Edit: config.EditPolicy{Enabled: true}}
	for _, tool := range []string{"file_write", "file_edit"} {
		m := Mutation{PreviewArgs: PreviewArgs{Tool: tool, CheckAbsent: true, FilePath: "new/" + tool}}
		p, code := m.Preview(r, cfg)
		if code != "" || p.Exists || p.Diff != "" || p.SHA256 != "" || len(p.PreviewDigest) != 64 {
			t.Fatalf("%+v %q", p, code)
		}
		if _, err := r.Stat(m.FilePath); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("preview created file")
		}
		if tool == "file_write" {
			if _, err := r.Stat("new"); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("preview created parents")
			}
			m.Content = "x"
		} else {
			m.NewString = "x"
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if res := m.Commit(ctx, r, cfg); res.Result.Error != "exec_cancelled" {
			t.Fatal(res)
		}
		m.PreviewDigest = p.PreviewDigest
		got := m.Commit(t.Context(), r, cfg)
		if got.Result.ExitCode != 0 || !got.Created || got.LineStats.AddedLines != 1 {
			t.Fatal(got)
		}
		if res := m.Commit(t.Context(), r, cfg); res.Result.Error == "" {
			t.Fatal("allowed duplicate create")
		}
		for _, bad := range []string{"a.secret", ".env.local", ".git/config", "../f"} {
			m.FilePath = bad
			if res := m.Commit(t.Context(), r, cfg); res.Result.Error != "path_forbidden" {
				t.Fatal(res)
			}
		}
	}
	if err := r.WriteFile("empty", nil, 0600); err != nil {
		t.Fatal(err)
	}
	before := Read(r, ReadArgs{FilePath: "empty"}).Snapshot
	m := EditArgs{FilePath: "empty", ExpectedFile: &ExpectedFile{before.Path, before.SHA256}, NewString: "x"}.Mutation()
	if got := m.Commit(t.Context(), r, cfg); got.Result.ExitCode != 0 || got.Created || got.Replacements != 1 {
		t.Fatal(got)
	}
	snap := Read(r, ReadArgs{FilePath: "empty"}).Snapshot
	m = WriteArgs{FilePath: "empty", ExpectedFile: &ExpectedFile{snap.Path, snap.SHA256}, Content: strings.Repeat("大", 1<<16)}.Mutation()
	p, code := m.Preview(r, cfg)
	if code != "" || !utf8.ValidString(p.Diff) || len(p.Diff) > maxPreviewBytes || !strings.Contains(p.Diff, "truncated") {
		t.Fatalf("bad preview %s", code)
	}
	m.PreviewDigest = p.PreviewDigest
	m.Content = "changed"
	if res := m.Commit(t.Context(), r, cfg); res.Result.Error != "invalid_arguments" {
		t.Fatal(res)
	}
	if err := r.Remove("empty"); err != nil {
		t.Fatal(err)
	}
	if _, code := m.Preview(r, cfg); code != "file_not_found" {
		t.Fatal(code)
	}
	m.Tool = "file_edit"
	m.Content = ""
	if _, code := m.Preview(r, cfg); code != "file_edit_file_not_found" {
		t.Fatal(code)
	}
}

func TestEditExpansionBounds(t *testing.T) {
	c := change{before: []byte(strings.Repeat("x", 4096)), limit: 1 << 20}
	c.preview.TotalLines = 1
	m := EditArgs{OldString: "x", NewString: strings.Repeat("y", 1<<20), ReplaceAll: true}.Mutation()
	if code := c.replace(m, true); code != "file_edit_content_too_large" {
		t.Fatal(code)
	}
}
