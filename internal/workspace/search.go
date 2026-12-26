package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

const (
	maxSearchOutput   = 256 << 10
	maxSearchEntries  = 4096
	maxSearchFile     = 4 << 20
	maxSearchScan     = 128 << 20
	maxCandidateBytes = 8 << 20
)

type GlobArgs struct {
	Pattern   string `json:"pattern"`
	Path      string `json:"path,omitempty"`
	Offset    int    `json:"offset,omitempty"`
	HeadLimit int    `json:"headLimit,omitempty"`
}

type GrepArgs struct {
	GlobArgs
	Glob            string `json:"glob,omitempty"`
	Type            string `json:"type,omitempty"`
	OutputMode      string `json:"outputMode,omitempty"`
	CaseInsensitive bool   `json:"caseInsensitive,omitempty"`
	LineNumbers     *bool  `json:"lineNumbers,omitempty"`
	AfterContext    int    `json:"afterContext,omitempty"`
	BeforeContext   int    `json:"beforeContext,omitempty"`
	Context         int    `json:"context,omitempty"`
	Multiline       bool   `json:"multiline,omitempty"`
}

type SearchResult struct {
	Result
	Path       string   `json:"path,omitempty"`
	Mode       string   `json:"mode,omitempty"`
	Results    []string `json:"results"`
	MatchCount int      `json:"matchCount"`
	Truncated  bool     `json:"truncated"`
}

type Searcher struct {
	bin   string
	info  os.FileInfo
	slots chan struct{}
}

// Resolve once, outside the exported tree. Never run a workspace-supplied
// program, shell, user config, preprocessor or compression helper.
func NewWorkspaceSearcher(cfg config.WorkspaceConfig) *Searcher {
	policy := cfg.Search
	if !policy.Enabled {
		return nil
	}
	if policy.RipgrepPath == "" {
		if exe, err := os.Executable(); err == nil && filepath.Base(exe) == "ExecProxy" && filepath.Base(filepath.Dir(exe)) == "MacOS" {
			policy.RipgrepPath = filepath.Join(filepath.Dir(exe), "rg")
		}
	}
	return NewSearcher(policy, cfg.Root, cfg.Folders...)
}
func NewSearcher(policy config.SearchPolicy, root string, folders ...config.Folder) *Searcher {
	if !policy.Enabled || root == "" {
		return nil
	}
	bin := policy.RipgrepPath
	if bin == "" {
		bin, _ = exec.LookPath("rg")
	}
	if !filepath.IsAbs(bin) {
		return nil
	}
	bin, err := filepath.EvalSymlinks(bin)
	if err != nil {
		return nil
	}
	for _, entry := range append([]config.Folder{{Root: root}}, folders...) {
		base, err := os.Stat(entry.Root)
		if err != nil {
			return nil
		}
		for dir := filepath.Dir(bin); ; dir = filepath.Dir(dir) {
			d, err := os.Stat(dir)
			if err != nil || os.SameFile(base, d) {
				return nil
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	info, err := os.Stat(bin)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	s := &Searcher{bin: bin, info: info, slots: make(chan struct{}, 2)}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, _, err := s.run(ctx, "", nil, 4096, "--version")
	if err != nil || !bytes.HasPrefix(out, []byte("ripgrep ")) {
		return nil
	}
	test, _, err := s.run(ctx, "", []byte("ok\n"), 128, "--no-context-separator", "--multiline", "--multiline-dotall", "-e", "^ok$", "-")
	if err != nil || strings.TrimSpace(string(test)) != "ok" {
		return nil
	}
	return s
}

type boundedBuffer struct {
	buf   bytes.Buffer
	limit int
	cut   bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	n := min(len(p), b.limit-b.buf.Len())
	b.buf.Write(p[:n])
	b.cut = b.cut || n < len(p)
	return len(p), nil
}

var errUnavailable = errors.New("ripgrep_unavailable")

func (s *Searcher) run(ctx context.Context, dir string, input []byte, limit int, args ...string) ([]byte, bool, error) {
	info, err := os.Stat(s.bin)
	if err != nil || !os.SameFile(info, s.info) || info.Size() != s.info.Size() || !info.ModTime().Equal(s.info.ModTime()) {
		return nil, false, errUnavailable
	}
	cmd := exec.CommandContext(ctx, s.bin, append([]string{"--no-config", "--color=never", "--threads=1"}, args...)...)
	cmd.Env = []string{"LC_ALL=C"}
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(input)
	out := &boundedBuffer{limit: limit}
	cmd.Stdout = out
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		err = nil
	} // no matches
	return out.buf.Bytes(), out.cut, err
}

func validGlob(glob string) bool {
	pattern := strings.TrimPrefix(glob, "!")
	if pattern == "" || strings.HasPrefix(pattern, "/") || strings.HasPrefix(pattern, "@") ||
		strings.HasPrefix(pattern, "~/") || pattern == "~" || strings.ContainsAny(pattern, ":\\") ||
		strings.IndexFunc(pattern, unicode.IsControl) >= 0 {
		return false
	}
	for part := range strings.SplitSeq(pattern, "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

func rgError(err error, fallback string) string {
	if errors.Is(err, errUnavailable) {
		return "ripgrep_unavailable"
	}
	return fallback
}

// Enumerate names only. A positive --glob overrides --type in rg, so
// intersect two listings when both filters are present.
func (s *Searcher) candidates(ctx context.Context, dir, glob, typ string, single bool) ([]byte, bool, string) {
	args := []string{"--files", "--null", "--hidden", "--no-ignore", "--no-follow", "--sort=path"}
	if single {
		args = append(args, "--max-depth=1")
	}
	list := func(flag, value string) ([]byte, bool, error) {
		flags := append([]string{}, args...)
		if value != "" {
			flags = append(flags, flag, value)
		}
		for _, deny := range []string{".git", ".ssh", ".aws", ".gnupg", ".kube", ".env", ".proxy-tmp-*", ".proxy-xfer-*"} {
			flags = append(flags, "--iglob", "!"+deny)
		}
		names, cut, err := s.run(ctx, dir, nil, maxCandidateBytes, append(flags, "--", ".")...)
		if cut {
			names = names[:bytes.LastIndexByte(names, 0)+1]
		}
		return names, cut, err
	}
	if typ != "" && glob == "" {
		typed, short, err := list("--type", typ)
		if err != nil {
			return nil, false, rgError(err, "grep_invalid_type")
		}
		return typed, short, ""
	}
	names, cut, err := list("--glob", glob)
	if err != nil {
		return nil, false, rgError(err, "grep_invalid_glob")
	}
	if typ != "" {
		typed, short, err := list("--type", typ)
		if err != nil {
			return nil, false, rgError(err, "grep_invalid_type")
		}
		cut = cut || short

		// Both lists use the same path order. Use an index for the intersection.
		keep := map[string]bool{}
		for entry := range bytes.SplitSeq(typed, []byte{0}) {
			if len(entry) > 0 {
				keep[string(entry)] = true
			}
		}
		filtered := names[:0]
		for entry := range bytes.SplitSeq(names, []byte{0}) {
			if keep[string(entry)] {
				filtered = append(filtered, entry...)
				filtered = append(filtered, 0)
			}
		}
		names = filtered
	}
	return names, cut, ""
}

func grepFlags(a GrepArgs) []string {
	flags := []string{"--no-heading", "--no-filename", "--no-context-separator", "--text", "--encoding=none"}
	if a.CaseInsensitive {
		flags = append(flags, "-i")
	}
	if a.Multiline {
		flags = append(flags, "--multiline", "--multiline-dotall")
	}
	switch a.OutputMode {
	case "files_with_matches":
		flags = append(flags, "--files-with-matches")
	case "count":
		flags = append(flags, "--count")
	case "content":
		if a.LineNumbers == nil || *a.LineNumbers {
			flags = append(flags, "-n")
		}
		for _, opt := range []struct {
			flag string
			n    int
		}{{"-A", a.AfterContext}, {"-B", a.BeforeContext}, {"-C", a.Context}} {
			if opt.n > 0 {
				flags = append(flags, opt.flag, strconv.Itoa(opt.n))
			}
		}
	}
	return append(flags, "-e", a.Pattern, "--", "-")
}

func (s *Searcher) Search(ctx context.Context, root *os.Root, tool string, a GrepArgs) SearchResult {
	fail := func(code string) SearchResult {
		if ctx.Err() != nil {
			code = "target_timeout"
		}
		return SearchResult{Result: Result{ExitCode: -1, Error: code}}
	}
	if s == nil {
		return fail("ripgrep_unavailable")
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-ctx.Done():
		return fail("target_timeout")
	}
	kind := strings.TrimPrefix(tool, "file_")
	if a.HeadLimit < 0 || a.Offset < 0 || min(a.AfterContext, a.BeforeContext, a.Context) < 0 || max(a.AfterContext, a.BeforeContext, a.Context) > 10000 {
		return fail("invalid_arguments")
	}
	if strings.TrimSpace(a.Pattern) == "" || strings.ContainsRune(a.Pattern, 0) {
		return fail(kind + "_invalid_pattern")
	}
	var flags []string
	switch tool {
	case "file_glob":
		a.Glob = strings.TrimSpace(a.Pattern)
		if !validGlob(a.Glob) {
			return fail("glob_invalid_pattern")
		}
	case "file_grep":
		if a.OutputMode == "" {
			a.OutputMode = "files_with_matches"
		}
		switch a.OutputMode {
		case "files_with_matches", "count", "content":
		default:
			return fail("grep_invalid_mode")
		}
		if a.Glob != "" && !validGlob(a.Glob) {
			return fail("grep_invalid_glob")
		}
		if strings.IndexFunc(a.Type, unicode.IsControl) >= 0 {
			return fail("grep_invalid_type")
		}
		flags = grepFlags(a)
		if _, _, err := s.run(ctx, "", nil, 128, flags...); err != nil {
			return fail(rgError(err, "grep_invalid_pattern"))
		}
	default:
		return fail("tool_unsupported")
	}
	dir, logical, ok := ResolveSubdir(root, a.Path)
	single := ""
	if !ok {
		name, valid := localPath(a.Path)
		if !valid {
			return fail("path_forbidden")
		}
		if tool != "file_grep" {
			return fail("glob_invalid_path")
		}
		f, _, regular := openRegular(root, name)
		if !regular {
			return fail("grep_invalid_path")
		}
		f.Close()
		single = filepath.Base(name)
		dir, logical, ok = ResolveSubdir(root, filepath.ToSlash(filepath.Dir(name)))
		if !ok {
			return fail("grep_invalid_path")
		}
	}
	names, cut, code := s.candidates(ctx, dir, a.Glob, a.Type, single != "")
	if code != "" {
		if tool == "file_glob" && code == "grep_invalid_glob" {
			code = "glob_invalid_pattern"
		}
		return fail(code)
	}
	result := SearchResult{Path: logical, Mode: a.OutputMode, Results: []string{}, Truncated: cut}
	if single != "" {
		result.Path += "/" + single
	}
	prefix := strings.TrimPrefix(logical+"/", "@workspace/")
	used, scanned := 0, 0
	full := false
	add := func(entry string) {
		result.MatchCount++
		if result.MatchCount <= a.Offset || full {
			return
		}
		if (a.HeadLimit > 0 && len(result.Results) >= a.HeadLimit) || len(result.Results) >= maxSearchEntries {
			result.Truncated, full = true, true
			return
		}
		encoded, _ := json.Marshal(entry)
		if used+len(encoded)+1 > maxSearchOutput {
			result.Truncated, full = true, true
			return
		}
		result.Results = append(result.Results, entry)
		used += len(encoded) + 1
	}
	for len(names) > 0 {
		if ctx.Err() != nil {
			return fail("target_timeout")
		}
		raw, rest, complete := bytes.Cut(names, []byte{0})
		if !complete {
			result.Truncated = true
			break
		}
		names = rest
		part := strings.TrimPrefix(filepath.ToSlash(string(raw)), "./")
		if single != "" && single != part {
			continue
		}
		path := prefix + part
		if strings.Contains(path, "..") || !utf8.ValidString(path) {
			continue
		}
		name, valid := localPath("@workspace/" + path)
		if !valid {
			continue
		}
		f, info, regular := openRegular(root, name)
		if !regular {
			continue
		}
		if tool == "file_glob" {
			f.Close()
			add(path)
			continue
		}
		if info.Size() > maxSearchFile {
			f.Close()
			result.Truncated = true
			continue
		}
		// rg sees only bounded, verified UTF-8 bytes on stdin. It never reopens
		// a potentially swapped filename, symlink, reparse point or hard link.
		data, err := io.ReadAll(io.LimitReader(f, maxSearchFile+1))
		f.Close()
		if err != nil || len(data) > maxSearchFile {
			result.Truncated = true
			continue
		}
		scanned += len(data)
		if scanned > maxSearchScan {
			result.Truncated = true
			break
		}
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			continue
		}
		out, short, err := s.run(ctx, "", data, 2<<20, flags...)
		if err != nil {
			return fail(rgError(err, "grep_failed"))
		}
		if short {
			result.Truncated = true
		}
		switch a.OutputMode {
		case "files_with_matches":
			if len(out) > 0 {
				add(path)
			}
		case "count":
			if len(out) > 0 {
				add(path + ":" + strings.TrimSpace(string(out)))
			}
		case "content":
			for line := range bytes.Lines(out) {
				if short && line[len(line)-1] != '\n' {
					break
				}
				if full || result.MatchCount < a.Offset {
					result.MatchCount++
					continue
				}
				add(path + ":" + strings.TrimRight(string(line), "\r\n"))
			}
		}
	}
	if ctx.Err() != nil {
		return fail("target_timeout")
	}
	return result
}
