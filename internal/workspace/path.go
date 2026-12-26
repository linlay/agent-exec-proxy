package workspace

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
)

func localPath(raw string) (string, bool) {
	p := raw
	const prefix = "@workspace/"
	if len(p) >= len(prefix) && strings.EqualFold(p[:len(prefix)], prefix) {
		p = p[len(prefix):]
	}
	p = strings.TrimPrefix(p, "./")
	if p == "~" || strings.HasPrefix(p, "~/") || protectedPath(p) {
		return "", false
	}
	if len(p) > 4096 || strings.Count(p, "/") > 128 || !fs.ValidPath(p) || p == "." || strings.ContainsAny(p, ":\\") || strings.IndexFunc(p, unicode.IsControl) >= 0 {
		return "", false
	}
	for part := range strings.SplitSeq(p, "/") {
		if strings.HasPrefix(part, "@") || strings.TrimSpace(part) != part || strings.HasSuffix(part, ".") {
			return "", false
		}
	}
	name, err := filepath.Localize(p)
	return name, err == nil
}

// Keep this policy in sync with rundevice.IsProtectedSensitivePath. Staging
// files must stay private even when project dotfiles are visible.
func protectedPath(rel string) bool {
	previous := ""
	for part := range strings.SplitSeq(strings.ToLower(rel), "/") {
		switch part {
		case ".git", ".ssh", ".aws", ".gnupg", ".kube", ".npmrc", ".netrc", ".pypirc",
			"id_rsa", "id_ed25519", "id_ecdsa", "id_dsa", ".env":
			return true
		case ".env.example", ".env.sample", ".env.template", ".env.dist", ".env.defaults":
		default:
			if strings.HasPrefix(part, ".env.") ||
				strings.HasPrefix(part, ".proxy-tmp-") || strings.HasPrefix(part, ".proxy-xfer-") ||
				(previous == ".docker" && part == "config.json") ||
				strings.HasSuffix(part, ".pem") || strings.HasSuffix(part, ".key") ||
				strings.HasSuffix(part, ".p12") || strings.HasSuffix(part, ".pfx") {
				return true
			}
		}
		previous = part
	}
	return false
}

func matchesDenyGlobs(slashPath string, globs []string) bool {
	// Never allow a differently cased alias to bypass a local deny rule
	// on platforms with commonly case-insensitive filesystems.
	fold := runtime.GOOS == "darwin" || runtime.GOOS == "windows"
	if fold {
		slashPath = strings.ToLower(slashPath)
	}
	base := path.Base(slashPath)
	for _, pattern := range globs {
		if fold {
			pattern = strings.ToLower(pattern)
		}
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
	if trimmed == "" || strings.EqualFold(trimmed, "@workspace") || strings.EqualFold(trimmed, "@workspace/") || trimmed == "." || trimmed == "./" {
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
