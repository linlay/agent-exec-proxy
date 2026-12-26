package workspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

type ExpectedFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type WriteArgs struct {
	FilePath      string        `json:"filePath"`
	Content       string        `json:"content"`
	Encoding      string        `json:"encoding,omitempty"`
	IfAbsent      bool          `json:"ifAbsent,omitempty"`
	ExpectedFile  *ExpectedFile `json:"expectedFile,omitempty"`
	PreviewDigest string        `json:"previewDigest,omitempty"`
}

type WriteResult struct {
	Result         Result     `json:"result"`
	Snapshot       *Snapshot  `json:"fileSnapshot,omitempty"`
	Created        bool       `json:"created,omitempty"`
	Overwritten    bool       `json:"overwritten,omitempty"`
	PreviousSHA256 string     `json:"previousSha256,omitempty"`
	BytesWritten   int        `json:"bytesWritten,omitempty"`
	Replacements   int        `json:"replacements,omitempty"`
	ReplaceAll     bool       `json:"replaceAll,omitempty"`
	LineEdits      []LineEdit `json:"lineEdits,omitempty"`
	LineStats      *LineStats `json:"lineStats,omitempty"`
}

type PreviewArgs struct {
	Tool         string        `json:"tool"`
	FilePath     string        `json:"filePath"`
	Encoding     string        `json:"encoding,omitempty"`
	Content      string        `json:"content,omitempty"`
	OldString    string        `json:"oldString,omitempty"`
	NewString    string        `json:"newString,omitempty"`
	ReplaceAll   bool          `json:"replaceAll,omitempty"`
	CheckAbsent  bool          `json:"checkAbsent,omitempty"`
	ExpectedFile *ExpectedFile `json:"expectedFile,omitempty"`
}

type Preview struct {
	Path             string      `json:"path"`
	Exists           bool        `json:"exists"`
	SHA256           string      `json:"sha256,omitempty"`
	TotalLines       int         `json:"totalLines"`
	Matches          []LineRange `json:"matches,omitempty"`
	Diff             string      `json:"diff,omitempty"`
	PreviewDigest    string      `json:"previewDigest"`
	ReplacementCount int         `json:"replacementCount,omitempty"`
}

// Mutation is the common input to validation, preview and commit. Scope binds
// an optional preview to the authenticated caller, binding and invocation.
type Mutation struct {
	PreviewArgs
	ReadRanges    []LineRange
	PreviewDigest string
	Scope         string
	Mount         string
}

func (a WriteArgs) Mutation() Mutation {
	return Mutation{PreviewArgs: PreviewArgs{Tool: "file_write", FilePath: a.FilePath, Encoding: a.Encoding,
		Content: a.Content, CheckAbsent: a.IfAbsent, ExpectedFile: a.ExpectedFile}, PreviewDigest: a.PreviewDigest}
}

type change struct {
	preview       Preview
	name          string
	before, after []byte
	mode          os.FileMode
	limit         int
	edits         []LineEdit
	stats         LineStats
}

func (m Mutation) failureCode(code string) string {
	if m.Tool == "file_edit" {
		switch code {
		case "file_not_found":
			return "file_edit_file_not_found"
		case "file_modified_since_read":
			return "file_edit_modified_since_read"
		case "file_already_exists":
			return "file_edit_file_exists"
		}
	}
	return code
}

func (m Mutation) prepare(root *os.Root, cfg config.WorkspaceConfig, preview bool) (*change, string) {
	edit := m.Tool == "file_edit"
	if (!edit && m.Tool != "file_write") || (edit && m.Content != "") ||
		(!edit && (m.OldString != "" || m.NewString != "" || m.ReplaceAll)) {
		return nil, "invalid_arguments"
	}
	if (edit && !cfg.Edit.Enabled) || (!edit && !cfg.Write.Enabled) {
		return nil, "write_disabled"
	}
	if m.Encoding != "" && !strings.EqualFold(m.Encoding, "utf-8") {
		return nil, "unsupported_encoding"
	}
	if m.CheckAbsent && m.ExpectedFile != nil {
		return nil, "invalid_precondition"
	}
	if !m.CheckAbsent && m.ExpectedFile == nil {
		return nil, "precondition_required"
	}
	if m.CheckAbsent && (m.OldString != "" || len(m.ReadRanges) > 0 || (preview && (m.Content != "" || m.NewString != "" || m.ReplaceAll))) {
		return nil, "invalid_arguments"
	}
	name, ok := localPath(m.FilePath)
	if !ok || matchesDenyGlobs(filepath.ToSlash(name), cfg.Write.DenyGlobs) {
		return nil, "path_forbidden"
	}
	c := &change{name: name, mode: 0644, limit: cfg.Write.MaxFileBytes}
	if c.limit <= 0 {
		c.limit = config.DefaultWriteMaxFileBytes
	}
	c.preview.Path = "@workspace/" + filepath.ToSlash(name)
	if m.Mount != "" {
		c.preview.Path = "@workspace/" + m.Mount + "/" + filepath.ToSlash(name)
		if matchesDenyGlobs(m.Mount+"/"+filepath.ToSlash(name), cfg.Write.DenyGlobs) {
			return nil, "path_forbidden"
		}
	}
	for _, s := range []string{m.Content, m.NewString, m.OldString} {
		if !utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0 {
			return nil, "unsupported_content"
		}
		if len(s) > c.limit {
			if edit {
				return nil, "file_edit_content_too_large"
			}
			return nil, "file_too_large"
		}
	}
	if m.ExpectedFile != nil {
		exp, valid := localPath(m.ExpectedFile.Path)
		if !valid || exp != name || !validHexSHA256(m.ExpectedFile.SHA256) {
			return nil, "invalid_precondition"
		}
	}
	// Never create parent directories as part of validation or preview.
	if err := ensureParentChain(root, name, false); err != nil {
		if !errors.Is(err, errParentMissing) {
			return nil, "path_forbidden"
		}
		if !m.CheckAbsent {
			return nil, m.failureCode("file_not_found")
		}
		if !cfg.Write.AllowCreateParents {
			return nil, "parent_not_found"
		}
	}
	if m.CheckAbsent {
		if info, err := root.Lstat(name); err == nil {
			if isReparseOrSymlink(info) {
				return nil, "path_forbidden"
			}
			return nil, m.failureCode("file_already_exists")
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, "file_unavailable"
		}
	} else {
		data, info, code := existingFile(root, name, m.ExpectedFile.SHA256, c.limit)
		if code != "" {
			return nil, m.failureCode(code)
		}
		c.before, c.mode = data, info.Mode().Perm()
		c.preview.Exists = true
		c.preview.SHA256 = strings.ToLower(m.ExpectedFile.SHA256)
		c.preview.TotalLines = countLines(data)
	}
	if edit {
		if code := c.replace(m, preview); code != "" {
			return nil, code
		}
	} else {
		c.after = []byte(m.Content)
	}
	// checkAbsent intentionally carries no body. The controller renders and
	// verifies the exact new content locally, while we bind only nonexistence.
	if preview || m.PreviewDigest != "" {
		a := m.PreviewArgs
		a.FilePath, a.Encoding = c.preview.Path, "utf-8"
		if m.CheckAbsent {
			a.Content, a.NewString, a.ReplaceAll = "", "", false
		}
		raw, _ := json.Marshal(struct {
			Scope string
			Args  PreviewArgs
		}{m.Scope, a})
		c.preview.PreviewDigest = fmt.Sprintf("%x", sha256.Sum256(raw))
		if m.PreviewDigest != "" && m.PreviewDigest != c.preview.PreviewDigest {
			return nil, "invalid_arguments"
		}
	}
	c.describeChanges(preview && !m.CheckAbsent)
	return c, ""
}

func (m Mutation) Preview(root *os.Root, cfg config.WorkspaceConfig) (*Preview, string) {
	c, code := m.prepare(root, cfg, true)
	if code != "" {
		return nil, code
	}
	return &c.preview, ""
}

func WriteWithPolicy(root *os.Root, args WriteArgs, policy config.WritePolicy) WriteResult {
	return args.Mutation().Commit(context.Background(), root, config.WorkspaceConfig{Write: policy})
}

func writeFailure(code string) WriteResult {
	return WriteResult{Result: Result{ExitCode: -1, Error: code}}
}

func (m Mutation) Commit(ctx context.Context, root *os.Root, cfg config.WorkspaceConfig) WriteResult {
	if ctx.Err() != nil {
		return writeFailure("exec_cancelled")
	}
	c, code := m.prepare(root, cfg, false)
	if code != "" {
		return writeFailure(code)
	}
	if ctx.Err() != nil {
		return writeFailure("exec_cancelled")
	}
	if m.CheckAbsent && cfg.Write.AllowCreateParents {
		if err := ensureParentChain(root, c.name, true); err != nil {
			return writeFailure("file_unavailable")
		}
	}
	if code := c.publish(ctx, root); code != "" {
		return writeFailure(m.failureCode(code))
	}
	snap := &Snapshot{Path: c.preview.Path, SHA256: fmt.Sprintf("%x", sha256.Sum256(c.after)), SizeBytes: int64(len(c.after)), TotalLines: countLines(c.after)}
	if snap.TotalLines > 0 && m.Tool == "file_write" {
		snap.StartLine, snap.EndLine = 1, snap.TotalLines
	}
	action := "updated"
	if m.CheckAbsent {
		action = "created"
	}
	return WriteResult{
		Result:   Result{Output: fmt.Sprintf("%s %s (%d bytes)", action, snap.Path, len(c.after))},
		Snapshot: snap, Created: m.CheckAbsent, Overwritten: !m.CheckAbsent, PreviousSHA256: c.preview.SHA256,
		BytesWritten: len(c.after), Replacements: c.preview.ReplacementCount, ReplaceAll: m.ReplaceAll,
		LineEdits: c.edits, LineStats: &c.stats,
	}
}

func (c *change) publish(ctx context.Context, root *os.Root) string {
	tmp := filepath.Join(filepath.Dir(c.name), ".proxy-tmp-"+rand.Text())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, c.mode)
	if err != nil {
		return "write_failed"
	}
	defer root.Remove(tmp)
	if _, err = f.Write(c.after); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return "write_failed"
	}
	// Recheck after staging. Once committed, a concurrent cancel must never
	// convert the successful receipt into a cancellation.
	if c.preview.Exists {
		if _, _, code := existingFile(root, c.name, c.preview.SHA256, c.limit); code != "" {
			return code
		}
	}
	if ctx.Err() != nil {
		return "exec_cancelled"
	}
	if !c.preview.Exists {
		// Atomic exclusive publish. Link cannot replace a concurrent creator.
		err = root.Link(tmp, c.name)
		if errors.Is(err, os.ErrExist) {
			return "file_already_exists"
		}
	} else {
		err = root.Rename(tmp, c.name)
	}
	if err != nil {
		return "write_failed"
	}
	return ""
}

func existingFile(root *os.Root, name, expectedSHA string, limit int) ([]byte, os.FileInfo, string) {
	if _, err := root.Lstat(name); errors.Is(err, os.ErrNotExist) {
		return nil, nil, "file_not_found"
	}
	f, info, ok := openRegular(root, name)
	if !ok {
		return nil, nil, "file_unavailable"
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, nil, "file_unavailable"
	}
	if len(data) > limit {
		return nil, nil, "file_too_large"
	}
	if !strings.EqualFold(fmt.Sprintf("%x", sha256.Sum256(data)), expectedSHA) {
		return nil, nil, "file_modified_since_read"
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, nil, "unsupported_encoding"
	}
	return data, info, ""
}

func validHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
