// Package transfer implements authorized, os.Root-confined bidirectional drag-and-drop
// file transfer (drag-in upload, drag-out download, and directory browsing) over
// same-origin one-time ticket streams.
package transfer

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/linlay/agent-exec-proxy/internal/config"
	"github.com/linlay/agent-exec-proxy/internal/consent"
	"github.com/linlay/agent-exec-proxy/internal/streamrelay"
	"github.com/linlay/agent-exec-proxy/internal/workspace"
)

type Actor struct {
	Subject  string
	DeviceID string
}

type RootSummary struct {
	ID    string `json:"rootId"`
	Scope string `json:"scope"`
}

type DescribeResult struct {
	UploadEnabled   bool          `json:"uploadEnabled"`
	DownloadEnabled bool          `json:"downloadEnabled"`
	Scope           string        `json:"scope"`
	MaxFileBytes    int64         `json:"maxFileBytes"`
	Roots           []RootSummary `json:"roots"`
}

type ListRequest struct {
	RootID string `json:"rootId,omitempty"`
	Path   string `json:"path,omitempty"`
}

type Entry struct {
	Name           string `json:"name"`
	Path           string `json:"path"`
	IsDir          bool   `json:"isDir"`
	SizeBytes      int64  `json:"sizeBytes"`
	ModifiedUnixMs int64  `json:"modifiedUnixMs"`
}

type ListResult struct {
	RootID  string  `json:"rootId"`
	Path    string  `json:"path"`
	Entries []Entry `json:"entries"`
}

type UploadRequest struct {
	RootID         string `json:"rootId,omitempty"`
	TargetPath     string `json:"targetPath"`
	TicketURL      string `json:"ticketUrl"`
	ExpectedBytes  int64  `json:"expectedBytes,omitempty"`
	ExpectedSHA256 string `json:"expectedSha256,omitempty"`
	ConflictPolicy string `json:"conflictPolicy,omitempty"` // "rename" (default) | "skip" | "overwrite"
	CreateParents  bool   `json:"createParents,omitempty"`
}

type UploadResult struct {
	RootID       string `json:"rootId"`
	Path         string `json:"path"`
	BytesWritten int64  `json:"bytesWritten"`
	SHA256       string `json:"sha256,omitempty"`
	Renamed      bool   `json:"renamed,omitempty"`
	Skipped      bool   `json:"skipped,omitempty"`
	Overwritten  bool   `json:"overwritten,omitempty"`
}

type DownloadRequest struct {
	RootID    string `json:"rootId,omitempty"`
	Path      string `json:"path"`
	TicketURL string `json:"ticketUrl"`
	Offset    int64  `json:"offset,omitempty"`
}

type DownloadResult struct {
	RootID    string `json:"rootId"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
	Offset    int64  `json:"offset,omitempty"`
	BytesSent int64  `json:"bytesSent"`
	SHA256    string `json:"sha256"`
}

type Manager struct {
	folders    *workspace.Folders
	gatewayURL string
	cfg        config.FileTransferConfig
	roots      map[string]string
	rootOrder  []string
	consent    *consent.Controller
	httpClient *http.Client
}

func NewManager(gatewayURL string, cfg config.FileTransferConfig, workspaceRoot string, ctrl *consent.Controller, httpClient *http.Client) *Manager {
	roots := map[string]string{}
	var order []string
	switch cfg.Scope {
	case config.TransferScopeTransferBox:
		if cfg.TransferBoxDir != "" {
			roots["transfer_box"] = cfg.TransferBoxDir
			order = append(order, "transfer_box")
		}
	case config.TransferScopeCustomRoots:
		for i, dir := range cfg.CustomRoots {
			id := fmt.Sprintf("root-%d", i)
			roots[id] = dir
			order = append(order, id)
		}
	default:
		if workspaceRoot != "" {
			roots["workspace"] = workspaceRoot
			order = append(order, "workspace")
		}
	}
	if cfg.MaxFileBytes <= 0 {
		cfg.MaxFileBytes = config.DefaultTransferMaxFileBytes
	}
	return &Manager{
		gatewayURL: gatewayURL,
		cfg:        cfg,
		roots:      roots,
		rootOrder:  order,
		consent:    ctrl,
		httpClient: httpClient,
	}
}

// UseFolders pins transfers to the same handles as the file tools.
func (m *Manager) UseFolders(folders *workspace.Folders) {
	m.folders = folders
	m.rootOrder = folders.Order
	m.roots = nil
}
func (m *Manager) Enabled() bool {
	return m.cfg.UploadEnabled || m.cfg.DownloadEnabled
}

func (m *Manager) Describe() DescribeResult {
	items := make([]RootSummary, 0, len(m.rootOrder))
	for _, id := range m.rootOrder {
		items = append(items, RootSummary{ID: id, Scope: m.cfg.Scope})
	}
	return DescribeResult{
		UploadEnabled:   m.cfg.UploadEnabled,
		DownloadEnabled: m.cfg.DownloadEnabled,
		Scope:           m.cfg.Scope,
		MaxFileBytes:    m.cfg.MaxFileBytes,
		Roots:           items,
	}
}

func (m *Manager) openRoot(rootID string) (string, *os.Root, error) {
	if rootID == "" && len(m.rootOrder) > 0 {
		rootID = m.rootOrder[0]
	}
	if m.folders != nil {
		parent, alias, _, valid := m.folders.Resolve(rootID, true)
		if !valid || alias != rootID {
			return "", nil, errors.New("transfer_root_forbidden")
		}
		child, err := parent.OpenRoot(".")
		if err != nil {
			return "", nil, errors.New("transfer_root_unavailable")
		}
		return rootID, child, nil
	}
	dir, ok := m.roots[rootID]
	if !ok {
		return "", nil, errors.New("transfer_root_forbidden")
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return "", nil, errors.New("transfer_root_unavailable")
	}
	return rootID, r, nil
}

func (m *Manager) List(ctx context.Context, actor Actor, req ListRequest) (ListResult, error) {
	if !m.Enabled() {
		return ListResult{}, errors.New("transfer_disabled")
	}
	if m.consent != nil {
		if _, err := m.consent.Authorize(ctx, consent.AuthRequest{
			Kind: consent.KindTransfer, Subject: actor.Subject, DeviceID: actor.DeviceID,
			Mode: "list", Target: req.Path,
		}); err != nil {
			return ListResult{}, err
		}
	}
	rootID, root, err := m.openRoot(req.RootID)
	if err != nil {
		return ListResult{}, err
	}
	defer root.Close()

	relDir := "."
	logicalDir := ""
	if strings.TrimSpace(req.Path) != "" && req.Path != "." && req.Path != "/" {
		clean, ok := sanitizeRelPath(req.Path)
		if !ok {
			return ListResult{}, errors.New("path_forbidden")
		}
		if err := verifyDirChain(root, clean); err != nil {
			return ListResult{}, err
		}
		relDir = clean
		logicalDir = filepath.ToSlash(clean)
	}

	dirFile, err := root.Open(relDir)
	if err != nil {
		return ListResult{}, errors.New("path_unavailable")
	}
	defer dirFile.Close()
	dirEntries, err := dirFile.ReadDir(2048)
	if err != nil {
		return ListResult{}, errors.New("path_unavailable")
	}

	entries := make([]Entry, 0, len(dirEntries))
	for _, de := range dirEntries {
		name := de.Name()
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "@") {
			continue
		}
		childRel := name
		if relDir != "." {
			childRel = filepath.Join(relDir, name)
		}
		info, err := root.Lstat(childRel)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			continue
		}
		logical := name
		if logicalDir != "" {
			logical = logicalDir + "/" + name
		}
		entries = append(entries, Entry{
			Name:           name,
			Path:           logical,
			IsDir:          info.IsDir(),
			SizeBytes:      info.Size(),
			ModifiedUnixMs: info.ModTime().UnixMilli(),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return entries[i].Name < entries[j].Name
	})
	return ListResult{RootID: rootID, Path: logicalDir, Entries: entries}, nil
}

// Upload implements "drag in" (Local -> Remote) with streaming SHA-256 verification and atomic commit.
func (m *Manager) Upload(ctx context.Context, actor Actor, req UploadRequest) (UploadResult, error) {
	if !m.cfg.UploadEnabled {
		return UploadResult{}, errors.New("transfer_upload_disabled")
	}
	cleanRel, ok := sanitizeRelPath(req.TargetPath)
	if !ok {
		return UploadResult{}, errors.New("path_forbidden")
	}
	if req.ExpectedBytes < 0 || req.ExpectedBytes > m.cfg.MaxFileBytes {
		return UploadResult{}, errors.New("file_too_large")
	}
	if req.ExpectedSHA256 != "" && !validHexSHA256(req.ExpectedSHA256) {
		return UploadResult{}, errors.New("invalid_sha256")
	}
	conflict := req.ConflictPolicy
	if conflict == "" {
		conflict = "rename"
	}
	if conflict != "rename" && conflict != "skip" && conflict != "overwrite" {
		return UploadResult{}, errors.New("invalid_conflict_policy")
	}

	var grantID string
	var sessCtx context.Context = ctx
	finish := func(string) {}
	if m.consent != nil {
		authReq := consent.AuthRequest{
			Kind: consent.KindTransfer, Subject: actor.Subject, DeviceID: actor.DeviceID,
			Mode: "upload", Target: filepath.ToSlash(cleanRel), Duration: 15 * time.Minute,
		}
		var err error
		grantID, err = m.consent.Authorize(ctx, authReq)
		if err != nil {
			return UploadResult{}, err
		}
		var snap consent.SessionSnapshot
		sessCtx, snap, finish = m.consent.StartSession(ctx, authReq, grantID, nil)
		_ = snap
	}
	defer finish("upload_finished")

	rootID, root, err := m.openRoot(req.RootID)
	if err != nil {
		return UploadResult{}, err
	}
	defer root.Close()

	if err := ensureParents(root, cleanRel, req.CreateParents); err != nil {
		return UploadResult{}, err
	}

	finalRel := cleanRel
	renamed := false
	overwritten := false
	if info, err := root.Lstat(finalRel); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return UploadResult{}, errors.New("path_forbidden")
		}
		switch conflict {
		case "skip":
			return UploadResult{RootID: rootID, Path: filepath.ToSlash(finalRel), Skipped: true}, nil
		case "rename":
			chosen, err := pickRenamedTarget(root, finalRel)
			if err != nil {
				return UploadResult{}, err
			}
			finalRel = chosen
			renamed = true
		case "overwrite":
			overwritten = true
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return UploadResult{}, errors.New("path_unavailable")
	}

	resp, err := streamrelay.GetHTTP(sessCtx, m.gatewayURL, req.TicketURL, m.httpClient)
	if err != nil {
		return UploadResult{}, err
	}
	defer resp.Body.Close()

	tmpRel := tempSibling(finalRel)
	tmpFile, err := root.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return UploadResult{}, errors.New("write_failed")
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = root.Remove(tmpRel)
		}
	}()

	hasher := sha256.New()
	limited := io.LimitReader(resp.Body, m.cfg.MaxFileBytes+1)
	written, err := io.Copy(io.MultiWriter(tmpFile, hasher), limited)
	if err != nil {
		_ = tmpFile.Close()
		return UploadResult{}, errors.New("transfer_interrupted")
	}
	if written > m.cfg.MaxFileBytes {
		_ = tmpFile.Close()
		return UploadResult{}, errors.New("file_too_large")
	}
	if req.ExpectedBytes > 0 && written != req.ExpectedBytes {
		_ = tmpFile.Close()
		return UploadResult{}, errors.New("size_mismatch")
	}
	digest := hex.EncodeToString(hasher.Sum(nil))
	if req.ExpectedSHA256 != "" && !strings.EqualFold(digest, req.ExpectedSHA256) {
		_ = tmpFile.Close()
		return UploadResult{}, errors.New("sha256_mismatch")
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return UploadResult{}, errors.New("write_failed")
	}
	if err := tmpFile.Close(); err != nil {
		return UploadResult{}, errors.New("write_failed")
	}
	if err := root.Rename(tmpRel, finalRel); err != nil {
		return UploadResult{}, errors.New("write_failed")
	}
	cleanup = false

	return UploadResult{
		RootID:       rootID,
		Path:         filepath.ToSlash(finalRel),
		BytesWritten: written,
		SHA256:       digest,
		Renamed:      renamed,
		Overwritten:  overwritten,
	}, nil
}

// Download implements "drag out" (Remote -> Local) with resumable offset and SHA-256 reporting.
func (m *Manager) Download(ctx context.Context, actor Actor, req DownloadRequest) (DownloadResult, error) {
	if !m.cfg.DownloadEnabled {
		return DownloadResult{}, errors.New("transfer_download_disabled")
	}
	cleanRel, ok := sanitizeRelPath(req.Path)
	if !ok {
		return DownloadResult{}, errors.New("path_forbidden")
	}
	if req.Offset < 0 {
		return DownloadResult{}, errors.New("invalid_offset")
	}

	var grantID string
	var sessCtx context.Context = ctx
	finish := func(string) {}
	if m.consent != nil {
		authReq := consent.AuthRequest{
			Kind: consent.KindTransfer, Subject: actor.Subject, DeviceID: actor.DeviceID,
			Mode: "download", Target: filepath.ToSlash(cleanRel), Duration: 15 * time.Minute,
		}
		var err error
		grantID, err = m.consent.Authorize(ctx, authReq)
		if err != nil {
			return DownloadResult{}, err
		}
		sessCtx, _, finish = m.consent.StartSession(ctx, authReq, grantID, nil)
	}
	defer finish("download_finished")

	rootID, root, err := m.openRoot(req.RootID)
	if err != nil {
		return DownloadResult{}, err
	}
	defer root.Close()

	f, info, err := openRegularNoSymlink(root, cleanRel)
	if err != nil {
		return DownloadResult{}, err
	}
	defer f.Close()

	size := info.Size()
	if size > m.cfg.MaxFileBytes {
		return DownloadResult{}, errors.New("file_too_large")
	}
	if req.Offset > size {
		return DownloadResult{}, errors.New("offset_out_of_range")
	}
	if req.Offset > 0 {
		if _, err := f.Seek(req.Offset, io.SeekStart); err != nil {
			return DownloadResult{}, errors.New("file_unavailable")
		}
	}

	hasher := sha256.New()
	remaining := size - req.Offset
	body := io.TeeReader(io.LimitReader(f, remaining), hasher)
	if err := streamrelay.PostHTTP(sessCtx, m.gatewayURL, req.TicketURL, "application/octet-stream", remaining, body, m.httpClient); err != nil {
		return DownloadResult{}, err
	}
	return DownloadResult{
		RootID:    rootID,
		Path:      filepath.ToSlash(cleanRel),
		SizeBytes: size,
		Offset:    req.Offset,
		BytesSent: remaining,
		SHA256:    hex.EncodeToString(hasher.Sum(nil)),
	}, nil
}

func sanitizeRelPath(raw string) (string, bool) {
	p := strings.TrimPrefix(strings.TrimSpace(raw), "@workspace/")
	p = strings.TrimPrefix(p, "/")
	if len(p) == 0 || len(p) > 4096 || strings.Count(p, "/") > 128 || !fs.ValidPath(p) || p == "." || strings.ContainsAny(p, ":\\") || strings.IndexFunc(p, unicode.IsControl) >= 0 {
		return "", false
	}
	for part := range strings.SplitSeq(p, "/") {
		if strings.HasPrefix(part, ".") || strings.HasPrefix(part, "@") || strings.TrimSpace(part) != part || strings.HasSuffix(part, ".") {
			return "", false
		}
	}
	local, err := filepath.Localize(p)
	return local, err == nil
}

func verifyDirChain(root *os.Root, localDir string) error {
	cur := ""
	for part := range strings.SplitSeq(localDir, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		info, err := root.Lstat(cur)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("path_unavailable")
		}
	}
	return nil
}

func ensureParents(root *os.Root, localName string, allowCreate bool) error {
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
				return errors.New("parent_not_found")
			}
			if mkErr := root.Mkdir(cur, 0o755); mkErr != nil {
				return errors.New("write_failed")
			}
			info, err = root.Lstat(cur)
		}
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New("path_forbidden")
		}
	}
	return nil
}

func openRegularNoSymlink(root *os.Root, localName string) (*os.File, fs.FileInfo, error) {
	var info fs.FileInfo
	var err error
	cur := ""
	for part := range strings.SplitSeq(localName, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		info, err = root.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, nil, errors.New("file_not_found")
			}
			return nil, nil, errors.New("file_unavailable")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, nil, errors.New("path_forbidden")
		}
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("file_unavailable")
	}
	f, err := root.Open(localName)
	if err != nil {
		return nil, nil, errors.New("file_unavailable")
	}
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) || !workspace.SingleLink(f, opened) {
		_ = f.Close()
		return nil, nil, errors.New("file_unavailable")
	}
	return f, opened, nil
}

func pickRenamedTarget(root *os.Root, localName string) (string, error) {
	dir := filepath.Dir(localName)
	base := filepath.Base(localName)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for i := 1; i <= 1000; i++ {
		cand := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if dir != "." && dir != "" {
			cand = filepath.Join(dir, cand)
		}
		if _, err := root.Lstat(cand); errors.Is(err, os.ErrNotExist) {
			return cand, nil
		}
	}
	return "", errors.New("too_many_conflicts")
}

func tempSibling(localName string) string {
	dir := filepath.Dir(localName)
	base := ".proxy-xfer-" + rand.Text()
	if dir == "." || dir == "" {
		return base
	}
	return filepath.Join(dir, base)
}

func validHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
