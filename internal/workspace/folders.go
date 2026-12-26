package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

// Folders owns independent directory handles. A parent of two selected
// directories is never opened, even for a search across the virtual root.
type Folders struct {
	Order []string
	Roots map[string]*os.Root
}

func OpenFolders(dirs []config.Folder) (*Folders, error) {
	set := &Folders{Roots: map[string]*os.Root{}}
	for _, d := range dirs {
		root, err := os.OpenRoot(d.Root)
		if err != nil {
			set.Close()
			return nil, err
		}
		set.Roots[d.Name] = root
		set.Order = append(set.Order, d.Name)
		if !sameDirectory(root) {
			set.Close()
			return nil, errors.New("workspace folder changed")
		}
	}
	return set, nil
}
func (set *Folders) Close() {
	for _, root := range set.Roots {
		root.Close()
	}
}
func sameDirectory(root *os.Root) bool {
	if root == nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(root.Name())
	if err != nil || resolved != root.Name() {
		return false
	}
	dir, err := os.Stat(resolved)
	if err != nil {
		return false
	}
	opened, err := root.Stat(".")
	return err == nil && os.SameFile(dir, opened)
}

// Resolve validates the entire logical path before removing its first component.
// There is no fallback to a default directory for unknown or missing names.
func (set *Folders) Resolve(raw string, directory bool) (*os.Root, string, string, bool) {
	local, ok := localPath(raw)
	if !ok {
		return nil, "", "", false
	}
	alias, rel, sub := strings.Cut(filepath.ToSlash(local), "/")
	root := set.Roots[alias]
	if !sameDirectory(root) || (!sub && !directory) {
		return nil, "", "", false
	}
	if !sub {
		return root, alias, "@workspace", true
	}
	return root, alias, "@workspace/" + rel, true
}

func (set *Folders) RouteMutation(m *Mutation) (*os.Root, bool) {
	root, alias, raw, ok := set.Resolve(m.FilePath, false)
	if !ok {
		return nil, false
	}
	if m.ExpectedFile != nil {
		_, other, path, valid := set.Resolve(m.ExpectedFile.Path, false)
		if !valid || other != alias {
			return nil, false
		}
		expected := *m.ExpectedFile
		expected.Path = path
		m.ExpectedFile = &expected
	}
	m.Mount = alias
	m.FilePath = raw
	return root, true
}

func (set *Folders) Search(ctx context.Context, s *Searcher, tool string, a GrepArgs) SearchResult {
	all := a.Path == "" || a.Path == "." || a.Path == "./" || strings.EqualFold(a.Path, "@workspace") || strings.EqualFold(a.Path, "@workspace/")
	names := set.Order
	if !all {
		_, alias, sub, ok := set.Resolve(a.Path, true)
		if !ok {
			return SearchResult{Result: Result{ExitCode: -1, Error: "path_forbidden"}}
		}
		names = []string{alias}
		a.Path = sub
	}
	result := SearchResult{Path: "@workspace", Results: []string{}}
	used := 0
	for _, alias := range names {
		root := set.Roots[alias]
		if !sameDirectory(root) {
			return SearchResult{Result: Result{ExitCode: -1, Error: "path_forbidden"}}
		}
		part := s.Search(ctx, root, tool, a)
		if part.ExitCode != 0 {
			return part
		}
		if !all {
			result.Path = "@workspace/" + alias + strings.TrimPrefix(part.Path, "@workspace")
		}
		result.Mode = part.Mode
		result.MatchCount += part.MatchCount
		result.Truncated = result.Truncated || part.Truncated
		a.Offset = max(0, a.Offset-part.MatchCount)
		for _, line := range part.Results {
			line = alias + "/" + line
			encoded, _ := json.Marshal(line)
			used += len(encoded) + 1
			if used > maxSearchOutput || len(result.Results) >= maxSearchEntries || (a.HeadLimit > 0 && len(result.Results) >= a.HeadLimit) {
				result.Truncated = true
				break
			}
			result.Results = append(result.Results, line)
		}
	}
	return result
}

// SingleLink rejects hard-link aliases for file transfers, just as for tool reads.
func SingleLink(f *os.File, info os.FileInfo) bool { return singleLink(f, info) }
