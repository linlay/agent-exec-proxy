package workspace

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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
	FilePath     string        `json:"filePath"`
	Content      string        `json:"content"`
	Encoding     string        `json:"encoding,omitempty"`
	IfAbsent     bool          `json:"ifAbsent,omitempty"`
	ExpectedFile *ExpectedFile `json:"expectedFile,omitempty"`
}

type WriteResult struct {
	Result         Result    `json:"result"`
	Snapshot       *Snapshot `json:"fileSnapshot,omitempty"`
	Created        bool      `json:"created,omitempty"`
	Overwritten    bool      `json:"overwritten,omitempty"`
	PreviousSHA256 string    `json:"previousSha256,omitempty"`
}

func writeFailure(code string) WriteResult {
	return WriteResult{Result: Result{ExitCode: -1, Error: code}}
}

// WriteWithPolicy performs a precondition-guarded UTF-8 file write confined to os.Root.
// Callers MUST specify either IfAbsent=true (exclusive create) OR ExpectedFile (optimistic lock overwrite).
func WriteWithPolicy(root *os.Root, args WriteArgs, policy config.WritePolicy) WriteResult {
	if !policy.Enabled {
		return writeFailure("write_disabled")
	}
	if args.Encoding != "" && !strings.EqualFold(args.Encoding, "utf-8") {
		return writeFailure("unsupported_encoding")
	}
	if args.IfAbsent && args.ExpectedFile != nil {
		return writeFailure("invalid_precondition")
	}
	if !args.IfAbsent && args.ExpectedFile == nil {
		return writeFailure("precondition_required")
	}
	maxBytes := policy.MaxFileBytes
	if maxBytes <= 0 {
		maxBytes = config.DefaultWriteMaxFileBytes
	}
	data := []byte(args.Content)
	if len(data) > maxBytes {
		return writeFailure("file_too_large")
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return writeFailure("unsupported_content")
	}

	name, ok := localPath(args.FilePath)
	if !ok {
		return writeFailure("path_forbidden")
	}
	slashPath := filepath.ToSlash(name)
	if matchesDenyGlobs(slashPath, policy.DenyGlobs) {
		return writeFailure("path_forbidden")
	}

	if args.ExpectedFile != nil {
		expName, expOK := localPath(args.ExpectedFile.Path)
		if !expOK || expName != name || !validHexSHA256(args.ExpectedFile.SHA256) {
			return writeFailure("invalid_precondition")
		}
	}

	if err := ensureParentChain(root, name, policy.AllowCreateParents); err != nil {
		if errors.Is(err, errParentMissing) {
			return writeFailure("parent_not_found")
		}
		return writeFailure("file_unavailable")
	}

	newSum := sha256.Sum256(data)
	newSHA := hex.EncodeToString(newSum[:])
	total := countLines(data)
	snap := &Snapshot{
		Path:       "@workspace/" + slashPath,
		SHA256:     newSHA,
		TotalLines: total,
		SizeBytes:  int64(len(data)),
	}
	if total > 0 {
		snap.StartLine = 1
		snap.EndLine = total
	}

	if args.IfAbsent {
		if info, err := root.Lstat(name); err == nil {
			if isReparseOrSymlink(info) {
				return writeFailure("path_forbidden")
			}
			return writeFailure("file_already_exists")
		} else if !errors.Is(err, os.ErrNotExist) {
			return writeFailure("file_unavailable")
		}
		f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				return writeFailure("file_already_exists")
			}
			return writeFailure("file_unavailable")
		}
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			_ = root.Remove(name)
			return writeFailure("write_failed")
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			_ = root.Remove(name)
			return writeFailure("write_failed")
		}
		if err := f.Close(); err != nil {
			_ = root.Remove(name)
			return writeFailure("write_failed")
		}
		return WriteResult{
			Result:   Result{ExitCode: 0, Output: fmt.Sprintf("created %s (%d bytes)", snap.Path, len(data))},
			Snapshot: snap,
			Created:  true,
		}
	}

	// Overwrite mode: verify current file matches expected SHA-256 before writing temp file and again before swap.
	beforeSHA, beforeInfo, code := verifyExistingVersion(root, name, args.ExpectedFile.SHA256, maxBytes)
	if code != "" {
		return writeFailure(code)
	}

	tmpName := tempSiblingName(name)
	tmpFile, err := root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, beforeInfo.Mode().Perm())
	if err != nil {
		return writeFailure("write_failed")
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = root.Remove(tmpName)
		}
	}()
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return writeFailure("write_failed")
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return writeFailure("write_failed")
	}
	if err := tmpFile.Close(); err != nil {
		return writeFailure("write_failed")
	}

	// Re-verify right before atomic replacement to narrow the TOCTOU window.
	if _, _, code := verifyExistingVersion(root, name, args.ExpectedFile.SHA256, maxBytes); code != "" {
		return writeFailure(code)
	}
	if err := root.Rename(tmpName, name); err != nil {
		return writeFailure("write_failed")
	}
	cleanupTmp = false

	return WriteResult{
		Result:         Result{ExitCode: 0, Output: fmt.Sprintf("updated %s (%d bytes)", snap.Path, len(data))},
		Snapshot:       snap,
		Overwritten:    true,
		PreviousSHA256: beforeSHA,
	}
}

func verifyExistingVersion(root *os.Root, name, expectedSHA string, maxBytes int) (string, os.FileInfo, string) {
	if _, err := root.Lstat(name); errors.Is(err, os.ErrNotExist) {
		return "", nil, "file_not_found"
	}
	f, info, ok := openRegular(root, name)
	if !ok {
		return "", nil, "file_unavailable"
	}
	defer f.Close()
	existing, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	if err != nil {
		return "", nil, "file_unavailable"
	}
	if len(existing) > maxBytes {
		return "", nil, "file_too_large"
	}
	sum := sha256.Sum256(existing)
	actual := hex.EncodeToString(sum[:])
	if !strings.EqualFold(actual, expectedSHA) {
		return "", nil, "file_modified_since_read"
	}
	return actual, info, ""
}

func tempSiblingName(localName string) string {
	dir := filepath.Dir(localName)
	base := ".proxy-tmp-" + rand.Text()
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
