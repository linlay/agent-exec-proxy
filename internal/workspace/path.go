package workspace

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
)

func localPath(raw string) (string, bool) {
	p := strings.TrimPrefix(raw, "@workspace/")
	if len(p) > 4096 || strings.Count(p, "/") > 128 || !fs.ValidPath(p) || p == "." || strings.ContainsAny(p, ":\\") || strings.IndexFunc(p, unicode.IsControl) >= 0 {
		return "", false
	}
	for part := range strings.SplitSeq(p, "/") {
		if strings.HasPrefix(part, ".") || strings.HasPrefix(part, "@") || strings.TrimSpace(part) != part || strings.HasSuffix(part, ".") {
			return "", false
		}
	}
	name, err := filepath.Localize(p)
	return name, err == nil
}

func matchesDenyGlobs(slashPath string, globs []string) bool {
	base := path.Base(slashPath)
	for _, pattern := range globs {
		if ok, _ := path.Match(pattern, slashPath); ok {
			return true
		}
		if ok, _ := path.Match(pattern, base); ok {
			return true
		}
	}
	return false
}

// ResolveSubdir resolves "@workspace" or "@workspace/sub/dir" (or relative "sub/dir")
// to an existing symlink-free host directory beneath root.
func ResolveSubdir(root *os.Root, raw string) (hostDir string, logical string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "@workspace" || trimmed == "@workspace/" || trimmed == "." {
		return root.Name(), "@workspace", true
	}
	name, valid := localPath(trimmed)
	if !valid {
		return "", "", false
	}
	cur := ""
	for part := range strings.SplitSeq(name, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		info, err := root.Lstat(cur)
		if err != nil || isReparseOrSymlink(info) || !info.IsDir() {
			return "", "", false
		}
	}
	return filepath.Join(root.Name(), name), "@workspace/" + filepath.ToSlash(name), true
}

func ensureParentChain(root *os.Root, localName string, allowCreate bool) error {
	parent := filepath.Dir(localName)
	if parent == "." || parent == "" {
		return nil
	}
	cur := ""
	for part := range strings.SplitSeq(parent, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		info, err := root.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			if !allowCreate {
				return errParentMissing
			}
			if mkErr := root.Mkdir(cur, 0o755); mkErr != nil {
				return mkErr
			}
			info, err = root.Lstat(cur)
		}
		if err != nil || isReparseOrSymlink(info) || !info.IsDir() {
			return errPathUnavailable
		}
	}
	return nil
}

var (
	errParentMissing   = errors.New("parent_not_found")
	errPathUnavailable = errors.New("file_unavailable")
)
