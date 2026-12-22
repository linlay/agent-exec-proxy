package remotebrowser

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
)

type BundleManifest struct {
	Kind       string            `json:"kind"`
	Protocol   int               `json:"protocol"`
	Version    string            `json:"version"`
	NodeSource string            `json:"nodeSource"`
	NodeBin    string            `json:"nodeBin,omitempty"`
	Entrypoint string            `json:"entrypoint"`
	Files      map[string]string `json:"files"`
}

type VerifiedBundle struct {
	Dir       string
	Manifest  BundleManifest
	NodePath  string
	EntryPath string
}

// VerifyHeadlessBundle validates a locked browser-worker bundle directory inside os.Root
// and checks the SHA-256 digest of every file declared in manifest.json before launch.
func VerifyHeadlessBundle(dir string) (VerifiedBundle, error) {
	if strings.TrimSpace(dir) == "" {
		return VerifiedBundle{}, errors.New("headless directory not configured")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return VerifiedBundle{}, errors.New("headless bundle directory unavailable")
	}
	defer root.Close()

	raw, err := root.ReadFile("manifest.json")
	if err != nil {
		return VerifiedBundle{}, errors.New("headless manifest.json missing")
	}
	var m BundleManifest
	if err := jsonutil.StrictDecode(raw, &m); err != nil {
		return VerifiedBundle{}, fmt.Errorf("invalid headless manifest: %w", err)
	}
	if m.Kind != "headless" || m.Protocol != ProtocolVersion || m.Entrypoint == "" || len(m.Files) == 0 {
		return VerifiedBundle{}, errors.New("incompatible headless worker manifest")
	}
	if _, ok := m.Files[m.Entrypoint]; !ok {
		return VerifiedBundle{}, errors.New("headless manifest missing entrypoint digest")
	}
	if _, ok := m.Files[m.NodeBin]; m.NodeSource != "bundled" || m.NodeBin == "" || !ok {
		return VerifiedBundle{}, errors.New("headless worker requires a bundled nodeBin with digest")
	}

	for rel, expectedSHA := range m.Files {
		local, err := filepath.Localize(rel)
		if err != nil {
			return VerifiedBundle{}, fmt.Errorf("invalid manifest path %q", rel)
		}
		info, err := root.Lstat(local)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return VerifiedBundle{}, fmt.Errorf("missing or non-regular bundle file %q", rel)
		}
		f, err := root.Open(local)
		if err != nil {
			return VerifiedBundle{}, fmt.Errorf("open bundle file %q: %w", rel, err)
		}
		h := sha256.New()
		_, copyErr := io.Copy(h, f)
		_ = f.Close()
		if copyErr != nil {
			return VerifiedBundle{}, fmt.Errorf("hash bundle file %q: %w", rel, copyErr)
		}
		actual := hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(actual, expectedSHA) {
			return VerifiedBundle{}, fmt.Errorf("digest mismatch for %q", rel)
		}
	}

	entryLocal, err := filepath.Localize(m.Entrypoint)
	if err != nil {
		return VerifiedBundle{}, errors.New("invalid entrypoint path")
	}
	nodeLocal, err := filepath.Localize(m.NodeBin)
	if err != nil {
		return VerifiedBundle{}, errors.New("invalid nodeBin path")
	}
	nodePath := filepath.Join(root.Name(), nodeLocal)
	if _, err := exec.LookPath(nodePath); err != nil {
		return VerifiedBundle{}, errors.New("bundled nodeBin is not executable")
	}
	return VerifiedBundle{
		Dir:       root.Name(),
		Manifest:  m,
		NodePath:  nodePath,
		EntryPath: filepath.Join(root.Name(), entryLocal),
	}, nil
}
