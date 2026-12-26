package workspace

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	maxPreviewBytes = 128 << 10
	maxEditMatches  = 4096 // bound the approval and persistent receipt metadata
)

type LineRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

type LineEdit struct {
	StartLine    int `json:"startLine"`
	EndLine      int `json:"endLine"`
	NewLineCount int `json:"newLineCount"`
}

type LineStats struct {
	AddedLines   int `json:"addedLines"`
	DeletedLines int `json:"deletedLines"`
	EditedLines  int `json:"editedLines"`
}

type EditArgs struct {
	FilePath      string        `json:"filePath"`
	OldString     string        `json:"oldString"`
	NewString     string        `json:"newString"`
	ReplaceAll    bool          `json:"replaceAll,omitempty"`
	Encoding      string        `json:"encoding,omitempty"`
	IfAbsent      bool          `json:"ifAbsent,omitempty"`
	ExpectedFile  *ExpectedFile `json:"expectedFile,omitempty"`
	ReadRanges    []LineRange   `json:"readRanges,omitempty"`
	PreviewDigest string        `json:"previewDigest,omitempty"`
}

func (a EditArgs) Mutation() Mutation {
	return Mutation{PreviewArgs: PreviewArgs{Tool: "file_edit", FilePath: a.FilePath, Encoding: a.Encoding,
		OldString: a.OldString, NewString: a.NewString, ReplaceAll: a.ReplaceAll, CheckAbsent: a.IfAbsent, ExpectedFile: a.ExpectedFile},
		ReadRanges: a.ReadRanges, PreviewDigest: a.PreviewDigest}
}

// The controller supplies ranges actually delivered to the model. Normalize
// their union once, then compare in ascending order against every occurrence.
func normalizeRanges(ranges []LineRange, total int) ([]LineRange, bool) {
	if len(ranges) > maxEditMatches {
		return nil, false
	}
	ranges = slices.Clone(ranges)
	for _, r := range ranges {
		if r.Start < 1 || r.Start > r.End || r.End > total {
			return nil, false
		}
	}
	slices.SortFunc(ranges, func(a, b LineRange) int { return a.Start - b.Start })
	out := ranges[:0]
	for _, r := range ranges {
		if n := len(out); n > 0 && r.Start <= out[n-1].End+1 {
			out[n-1].End = max(out[n-1].End, r.End)
		} else {
			out = append(out, r)
		}
	}
	return out, true
}

func (c *change) replace(m Mutation, preview bool) string {
	ranges, ok := normalizeRanges(m.ReadRanges, c.preview.TotalLines)
	if !ok {
		return "invalid_arguments"
	}
	old, repl := []byte(m.OldString), []byte(m.NewString)
	if len(old) == 0 {
		if len(c.before) > 0 {
			return "file_edit_file_exists"
		}
		c.after = repl
		if !preview || !m.CheckAbsent {
			c.preview.ReplacementCount = 1
		}
		return ""
	}
	n := bytes.Count(c.before, old)
	if n == 0 {
		return "file_edit_string_not_found"
	}
	if n > 1 && !m.ReplaceAll {
		return "file_edit_multiple_matches"
	}
	// Check expansion before allocating even for tiny oldString and huge newString.
	if n > maxEditMatches || int64(len(c.before))+int64(n)*int64(len(repl)-len(old)) > int64(c.limit) {
		return "file_edit_content_too_large"
	}
	c.preview.ReplacementCount = n
	breaks := bytes.Count(old, []byte{'\n'})
	delta := bytes.Count(repl, []byte{'\n'}) - breaks
	span := countLines(old)
	line, from := 1, 0
	for range n {
		at := from + bytes.Index(c.before[from:], old)
		line += bytes.Count(c.before[from:at], []byte{'\n'})
		end := line + span - 1
		// Joining a following line changes it too. Deleting a whole line
		// cleanly, on the other hand, only shifts the untouched suffix.
		if old[len(old)-1] == '\n' && end < c.preview.TotalLines && !bytes.HasSuffix(repl, []byte{'\n'}) &&
			(len(repl) > 0 || (at > 0 && c.before[at-1] != '\n')) {
			end++
		}
		if !preview {
			for len(ranges) > 0 && ranges[0].End < line {
				ranges = ranges[1:]
			}
			if len(ranges) == 0 || ranges[0].Start > line || ranges[0].End < end {
				return "file_edit_unseen_region"
			}
		}
		c.preview.Matches = append(c.preview.Matches, LineRange{line, end})
		// Several replacements can share a source line. Report one disjoint
		// line transformation per group so the controller never shifts it twice.
		if k := len(c.edits); k > 0 && line <= c.edits[k-1].EndLine {
			e := &c.edits[k-1]
			e.NewLineCount += max(0, end-e.EndLine) + delta
			e.EndLine = max(e.EndLine, end)
		} else {
			c.edits = append(c.edits, LineEdit{line, end, end - line + 1 + delta})
		}
		line += breaks
		from = at + len(old)
	}
	c.after = bytes.ReplaceAll(c.before, old, repl)
	// A trailing fragment counts as a line, including at EOF without LF.
	c.edits[len(c.edits)-1].NewLineCount += countLines(c.after) - c.preview.TotalLines - n*delta
	return ""
}

// describeChanges emits zero-context hunks. For partial edits only touched
// lines are ever included, even if approval happens next to unread secrets.
func (c *change) describeChanges(preview bool) {
	if bytes.Equal(c.before, c.after) {
		return
	}
	var diff strings.Builder
	if preview {
		fmt.Fprintf(&diff, "--- %s\n+++ %s\n", c.preview.Path, c.preview.Path)
	}
	emit := func(prefix string, data []byte) {
		if !preview {
			return
		}
		for line := range bytes.Lines(data) {
			if diff.Len() > maxPreviewBytes {
				break
			}
			diff.WriteString(prefix)
			diff.Write(line[:min(len(line), maxPreviewBytes+1-diff.Len())])
			if line[len(line)-1] != '\n' {
				diff.WriteString("\n\\ No newline at end of file\n")
			}
		}
	}
	hunk := func(start, next int, old, newData []byte) {
		// Drop identical leading/trailing lines for full-file overwrites too.
		for len(old) > 0 && len(newData) > 0 {
			a, _, _ := bytes.Cut(old, []byte{'\n'})
			if len(a) >= len(old) || !bytes.HasPrefix(newData, old[:len(a)+1]) {
				break
			}
			old, newData = old[len(a)+1:], newData[len(a)+1:]
			start++
			next++
		}
		for len(old) > 0 && len(newData) > 0 {
			i := bytes.LastIndexByte(old[:len(old)-1], '\n') + 1
			j := bytes.LastIndexByte(newData[:len(newData)-1], '\n') + 1
			if !bytes.Equal(old[i:], newData[j:]) {
				break
			}
			old, newData = old[:i], newData[:j]
		}
		a, b := countLines(old), countLines(newData)
		c.stats.AddedLines += max(0, b-a)
		c.stats.DeletedLines += max(0, a-b)
		c.stats.EditedLines += min(a, b)
		if !preview || diff.Len() > maxPreviewBytes || a+b == 0 {
			return
		}
		if a == 0 {
			start--
		}
		if b == 0 {
			next--
		}
		fmt.Fprintf(&diff, "@@ -%d,%d +%d,%d @@\n", start, a, next, b)
		emit("-", old)
		emit("+", newData)
	}
	if len(c.edits) == 0 {
		hunk(1, 1, c.before, c.after)
	} else {
		a, b, pos, shift := c.before, c.after, 1, 0
		for _, e := range c.edits {
			_, a = takeLines(a, e.StartLine-pos)
			_, b = takeLines(b, e.StartLine-pos)
			var old, newData []byte
			old, a = takeLines(a, e.EndLine-e.StartLine+1)
			newData, b = takeLines(b, e.NewLineCount)
			hunk(e.StartLine, e.StartLine+shift, old, newData)
			pos = e.EndLine + 1
			shift += e.NewLineCount - (e.EndLine - e.StartLine + 1)
		}
	}
	c.preview.Diff = diff.String()
	if diff.Len() > maxPreviewBytes {
		const note = "\n... [diff truncated]\n"
		cut := maxPreviewBytes - len(note)
		for !utf8.RuneStart(c.preview.Diff[cut]) {
			cut--
		}
		c.preview.Diff = c.preview.Diff[:cut] + note
	}
}

func takeLines(data []byte, n int) ([]byte, []byte) {
	end := 0
	for range n {
		i := bytes.IndexByte(data[end:], '\n')
		if i < 0 {
			return data, nil
		}
		end += i + 1
	}
	return data[:end], data[end:]
}
