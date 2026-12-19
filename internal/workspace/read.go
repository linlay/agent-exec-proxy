// Package workspace exposes bounded reads and controlled writes of regular UTF-8 files under one local root.
package workspace

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/linlay/agent-exec-proxy/internal/config"
)

const (
	maxFileBytes = config.DefaultReadMaxFileBytes
	maxPageBytes = config.DefaultReadMaxPageBytes
)

type ReadArgs struct {
	FilePath       string `json:"filePath"`
	Offset         *int   `json:"offset,omitempty"`
	Limit          *int   `json:"limit,omitempty"`
	Encoding       string `json:"encoding,omitempty"`
	AddLineNumbers bool   `json:"addLineNumbers,omitempty"`
}

type Snapshot struct {
	Path       string `json:"path"`
	SHA256     string `json:"sha256"`
	TotalLines int    `json:"totalLines"`
	StartLine  int    `json:"startLine"`
	EndLine    int    `json:"endLine"`
	HasMore    bool   `json:"hasMore"`
	NextOffset int    `json:"nextOffset,omitempty"`
	SizeBytes  int64  `json:"sizeBytes,omitempty"`
}

type Result struct {
	ExitCode int    `json:"exitCode"`
	Output   string `json:"output,omitempty"`
	Error    string `json:"error,omitempty"`
}

type ReadResult struct {
	Result   Result    `json:"result"`
	Snapshot *Snapshot `json:"fileSnapshot,omitempty"`
}

func failure(code string) ReadResult {
	return ReadResult{Result: Result{ExitCode: -1, Error: code}}
}

// Reject links and reparse points even within the workspace so a path has a single spelling.
// The root descriptor enforces containment at open time, including during renames.
func openRegular(root *os.Root, name string) (*os.File, fs.FileInfo, bool) {
	var info fs.FileInfo
	var err error
	cur := ""
	for part := range strings.SplitSeq(name, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		info, err = root.Lstat(cur)
		if err != nil || isReparseOrSymlink(info) {
			return nil, nil, false
		}
	}
	if !info.Mode().IsRegular() {
		return nil, nil, false
	}
	f, err := root.OpenFile(name, readFlags, 0)
	if err != nil {
		return nil, nil, false
	}
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) || !singleLink(f, opened) {
		_ = f.Close()
		return nil, nil, false
	}
	return f, opened, true
}

func Read(root *os.Root, args ReadArgs) ReadResult {
	return ReadWithPolicy(root, args, config.ReadPolicy{
		MaxFileBytes: maxFileBytes,
		MaxPageBytes: maxPageBytes,
	})
}

func ReadWithPolicy(root *os.Root, args ReadArgs, policy config.ReadPolicy) ReadResult {
	if policy.Enabled != nil && !*policy.Enabled {
		return failure("read_disabled")
	}
	fileCap := policy.MaxFileBytes
	if fileCap <= 0 {
		fileCap = maxFileBytes
	}
	pageCap := policy.MaxPageBytes
	if pageCap <= 0 {
		pageCap = maxPageBytes
	}
	if args.Encoding != "" && !strings.EqualFold(args.Encoding, "utf-8") {
		return failure("unsupported_encoding")
	}
	start, limit := 1, fileCap
	if args.Offset != nil {
		start = *args.Offset
	}
	if args.Limit != nil {
		limit = *args.Limit
	}
	if start < 1 || limit < 1 {
		return failure("invalid_page")
	}
	name, ok := localPath(args.FilePath)
	if !ok {
		return failure("path_forbidden")
	}
	f, _, ok := openRegular(root, name)
	if !ok {
		return failure("file_unavailable")
	}
	defer f.Close()
	content, err := io.ReadAll(io.LimitReader(f, int64(fileCap)+1))
	if err != nil {
		return failure("file_unavailable")
	}
	if len(content) > fileCap {
		return failure("file_too_large")
	}
	if !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
		return failure("unsupported_content")
	}

	total := countLines(content)
	if start > max(total, 1) {
		return failure("offset_out_of_range")
	}
	snapshot := &Snapshot{
		Path:       "@workspace/" + filepath.ToSlash(name),
		SHA256:     fmt.Sprintf("%x", sha256.Sum256(content)),
		TotalLines: total,
		SizeBytes:  int64(len(content)),
	}
	var output strings.Builder
	line := 0
	for raw := range bytes.Lines(content) {
		line++
		if line < start {
			continue
		}
		if line-start >= limit {
			break
		}
		prefix := ""
		if args.AddLineNumbers {
			prefix = fmt.Sprintf("%6d\t", line)
		}
		if output.Len()+len(prefix)+len(raw) > pageCap {
			if output.Len() == 0 {
				return failure("line_too_long")
			}
			break
		}
		output.WriteString(prefix)
		output.Write(raw)
		snapshot.StartLine = start
		snapshot.EndLine = line
	}
	if snapshot.EndLine < total {
		snapshot.HasMore = true
		snapshot.NextOffset = snapshot.EndLine + 1
	}
	return ReadResult{Result: Result{Output: output.String()}, Snapshot: snapshot}
}

func countLines(content []byte) int {
	total := bytes.Count(content, []byte{'\n'})
	if len(content) > 0 && content[len(content)-1] != '\n' {
		total++
	}
	return total
}
