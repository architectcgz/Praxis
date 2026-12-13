package tools

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"praxis/internal/platform"
)

type operationKind uint8

const (
	updateFile operationKind = iota + 1
	addFile
	deleteFile
)

// operation 记录补丁声明的单文件变更，不包含文件系统状态。
type operation struct {
	kind    operationKind
	path    string
	moveTo  string
	content []string
	hunks   []hunk
}

type hunk struct {
	oldStart int
	oldLines []string
	newLines []string
}

func patchSyntaxError(message string, cause error) *CallError {
	return invalidToolCallError("patch", "invalid", message, cause)
}

// parsePatch 校验补丁语法与跨平台相对路径，不访问或修改文件系统。
func parsePatch(patch string) ([]operation, *CallError) {
	lines := strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n")
	if len(lines) < 2 || lines[0] != "*** Begin Patch" {
		return nil, patchSyntaxError("Patch must start with *** Begin Patch.", nil)
	}
	end := -1
	for index := 1; index < len(lines); index++ {
		if lines[index] == "*** End Patch" {
			end = index
			break
		}
	}
	if end < 0 {
		return nil, patchSyntaxError("Patch must end with *** End Patch.", nil)
	}
	for _, line := range lines[end+1:] {
		if strings.TrimSpace(line) != "" {
			return nil, patchSyntaxError("Patch must not contain content after *** End Patch.", nil)
		}
	}

	operations := make([]operation, 0)
	seenTargets := make(map[string]struct{})
	for index := 1; index < end; {
		line := lines[index]
		switch {
		case strings.HasPrefix(line, "*** Update File: "):
			path, err := parsePatchPath(line, "*** Update File: ")
			if err != nil {
				return nil, err
			}
			if !rememberPatchTarget(seenTargets, path) {
				return nil, patchSyntaxError(
					"Patch contains duplicate target file paths.",
					fmt.Errorf("patch target %q is duplicated", path),
				)
			}
			value, next, err := parseUpdate(lines, index+1, end)
			if err != nil {
				return nil, err
			}
			if value.moveTo != "" && !rememberPatchTarget(seenTargets, value.moveTo) {
				return nil, patchSyntaxError(
					"Patch contains duplicate target file paths.",
					fmt.Errorf("move target %q is duplicated", value.moveTo),
				)
			}
			value.path = path
			operations = append(operations, value)
			index = next
		case strings.HasPrefix(line, "*** Add File: "):
			path, err := parsePatchPath(line, "*** Add File: ")
			if err != nil {
				return nil, err
			}
			if !rememberPatchTarget(seenTargets, path) {
				return nil, patchSyntaxError(
					"Patch contains duplicate target file paths.",
					fmt.Errorf("patch target %q is duplicated", path),
				)
			}
			content, next, err := parseAdd(lines, index+1, end)
			if err != nil {
				return nil, err
			}
			operations = append(operations, operation{
				kind:    addFile,
				path:    path,
				content: content,
			})
			index = next
		case strings.HasPrefix(line, "*** Delete File: "):
			path, err := parsePatchPath(line, "*** Delete File: ")
			if err != nil {
				return nil, err
			}
			if !rememberPatchTarget(seenTargets, path) {
				return nil, patchSyntaxError(
					"Patch contains duplicate target file paths.",
					fmt.Errorf("patch target %q is duplicated", path),
				)
			}
			operations = append(operations, operation{kind: deleteFile, path: path})
			index++
		default:
			return nil, patchSyntaxError(
				"Patch contains an unexpected line.",
				fmt.Errorf("unexpected patch line %q", line),
			)
		}
	}
	if len(operations) == 0 {
		return nil, patchSyntaxError("Patch must contain at least one file operation.", nil)
	}
	return operations, nil
}

func rememberPatchTarget(seen map[string]struct{}, normalizedRelPath string) bool {
	key := platform.PathKey(filepath.FromSlash(normalizedRelPath))
	if _, exists := seen[key]; exists {
		return false
	}
	seen[key] = struct{}{}
	return true
}

// parsePatchPath 统一处理 / 与 \ 跨平台分隔符，拒绝绝对路径、驱动器前缀与越界父段。
func parsePatchPath(line, prefix string) (string, *CallError) {
	raw := strings.TrimSpace(strings.TrimPrefix(line, prefix))
	if raw == "" {
		return "", patchSyntaxError("Patch file path is required.", nil)
	}
	if strings.ContainsAny(raw, "\x00\r\n") {
		return "", patchSyntaxError("Patch file path contains invalid characters.", nil)
	}
	unified := strings.ReplaceAll(raw, "\\", "/")
	if strings.HasPrefix(unified, "/") {
		return "", patchSyntaxError(
			"Patch file path must be relative.",
			fmt.Errorf("file path %q must be relative", raw),
		)
	}
	if len(unified) >= 2 && unified[1] == ':' &&
		((unified[0] >= 'a' && unified[0] <= 'z') || (unified[0] >= 'A' && unified[0] <= 'Z')) {
		return "", patchSyntaxError(
			"Patch file path must be relative.",
			fmt.Errorf("file path %q must be relative", raw),
		)
	}
	cleaned := filepath.Clean(filepath.FromSlash(unified))
	if cleaned == "." || cleaned == ".." || filepath.IsAbs(cleaned) || filepath.VolumeName(cleaned) != "" ||
		strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", patchSyntaxError(
			"Patch file path must stay inside the patch root.",
			fmt.Errorf("file path %q must stay inside the patch root", raw),
		)
	}
	return filepath.ToSlash(cleaned), nil
}

func parseAdd(lines []string, index, end int) ([]string, int, *CallError) {
	content := make([]string, 0)
	for index < end && !isOperationHeader(lines[index]) {
		line := lines[index]
		if line == "" || line[0] != '+' {
			return nil, index, patchSyntaxError("Added file content must prefix every line with '+'.", nil)
		}
		content = append(content, line[1:])
		index++
	}
	return content, index, nil
}

func parseUpdate(lines []string, index, end int) (operation, int, *CallError) {
	value := operation{kind: updateFile}
	for index < end && !isOperationHeader(lines[index]) {
		line := lines[index]
		switch {
		case strings.HasPrefix(line, "*** Move to: "):
			if value.moveTo != "" {
				return operation{}, index, patchSyntaxError("Move target must not be specified more than once.", nil)
			}
			path, err := parsePatchPath(line, "*** Move to: ")
			if err != nil {
				return operation{}, index, err
			}
			value.moveTo = path
			index++
		case line == "*** End of File":
			index++
		case strings.HasPrefix(line, "@@"):
			valueHunk, next, err := parseHunk(lines, index, end)
			if err != nil {
				return operation{}, index, err
			}
			value.hunks = append(value.hunks, valueHunk)
			index = next
		default:
			return operation{}, index, patchSyntaxError(
				"Updated file section contains an unexpected line.",
				fmt.Errorf("unexpected update line %q", line),
			)
		}
	}
	if len(value.hunks) == 0 {
		return operation{}, index, patchSyntaxError("Updated file requires at least one hunk.", nil)
	}
	return value, index, nil
}

func parseHunk(lines []string, index, end int) (hunk, int, *CallError) {
	oldStart, err := parseHunkStart(lines[index])
	if err != nil {
		return hunk{}, index, err
	}
	value := hunk{oldStart: oldStart}
	index++
	for index < end && !strings.HasPrefix(lines[index], "@@") && !isOperationHeader(lines[index]) &&
		!strings.HasPrefix(lines[index], "*** Move to: ") && lines[index] != "*** End of File" {
		line := lines[index]
		if line == "" {
			return hunk{}, index, patchSyntaxError("Hunk lines must start with ' ', '+', or '-'.", nil)
		}
		switch line[0] {
		case ' ':
			value.oldLines = append(value.oldLines, line[1:])
			value.newLines = append(value.newLines, line[1:])
		case '-':
			value.oldLines = append(value.oldLines, line[1:])
		case '+':
			value.newLines = append(value.newLines, line[1:])
		case '\\':
			if line != `\ No newline at end of file` {
				return hunk{}, index, patchSyntaxError(
					"Hunk contains an unsupported marker.",
					fmt.Errorf("unsupported hunk marker %q", line),
				)
			}
		default:
			return hunk{}, index, patchSyntaxError(
				"Hunk lines must start with ' ', '+', or '-'.",
				fmt.Errorf("invalid hunk line %q", line),
			)
		}
		index++
	}
	if len(value.oldLines) == 0 && len(value.newLines) == 0 {
		return hunk{}, index, patchSyntaxError("Hunk must not be empty.", nil)
	}
	return value, index, nil
}

func parseHunkStart(line string) (int, *CallError) {
	if line == "@@" {
		return 0, nil
	}
	rest := strings.TrimPrefix(line, "@@")
	rest, _, _ = strings.Cut(rest, "@@")
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return 0, nil
	}
	if !strings.HasPrefix(fields[0], "-") {
		return 0, patchSyntaxError("Hunk header is missing the old file range.", nil)
	}
	oldRange := strings.TrimPrefix(fields[0], "-")
	oldRange, _, _ = strings.Cut(oldRange, ",")
	start, err := strconv.Atoi(oldRange)
	if err != nil || start < 0 {
		return 0, patchSyntaxError("Hunk header has an invalid old file range.", err)
	}
	return start, nil
}

func isOperationHeader(line string) bool {
	return strings.HasPrefix(line, "*** Update File: ") ||
		strings.HasPrefix(line, "*** Add File: ") ||
		strings.HasPrefix(line, "*** Delete File: ")
}

// apply 计算新增或修改后的文件内容，不访问文件系统；上下文不匹配时返回错误。
func (o operation) apply(content []byte) ([]byte, error) {
	switch o.kind {
	case addFile:
		if len(o.content) == 0 {
			return nil, nil
		}
		return []byte(strings.Join(o.content, "\n") + "\n"), nil
	case updateFile:
		return applyHunks(content, o.hunks)
	default:
		return nil, errors.New("file operation does not produce content")
	}
}

func applyHunks(content []byte, hunks []hunk) ([]byte, error) {
	newline := "\n"
	if strings.Contains(string(content), "\r\n") {
		newline = "\r\n"
	}
	normalized := strings.ReplaceAll(string(content), "\r\n", "\n")
	endsWithNewline := strings.HasSuffix(normalized, "\n")
	if endsWithNewline {
		normalized = strings.TrimSuffix(normalized, "\n")
	}
	lines := strings.Split(normalized, "\n")
	if normalized == "" && !endsWithNewline {
		lines = nil
	}
	cursor := 0
	for _, value := range hunks {
		index := findHunk(lines, value, cursor)
		if index < 0 {
			return nil, errors.New("hunk context does not match the file")
		}
		updated := make([]string, 0, len(lines)-len(value.oldLines)+len(value.newLines))
		updated = append(updated, lines[:index]...)
		updated = append(updated, value.newLines...)
		updated = append(updated, lines[index+len(value.oldLines):]...)
		lines = updated
		cursor = index + len(value.newLines)
	}
	result := strings.Join(lines, "\n")
	if endsWithNewline && len(lines) > 0 {
		result += "\n"
	}
	if newline != "\n" {
		result = strings.ReplaceAll(result, "\n", newline)
	}
	return []byte(result), nil
}

// findHunk 优先匹配声明行号，否则从已应用位置向后搜索上下文，避免重复命中已处理片段。
func findHunk(lines []string, value hunk, cursor int) int {
	if len(value.oldLines) == 0 {
		if value.oldStart > 0 {
			return min(value.oldStart-1, len(lines))
		}
		return min(cursor, len(lines))
	}
	preferred := cursor
	if value.oldStart > 0 {
		preferred = value.oldStart - 1
	}
	if hunkMatches(lines, preferred, value.oldLines) {
		return preferred
	}
	for index := max(0, cursor); index+len(value.oldLines) <= len(lines); index++ {
		if hunkMatches(lines, index, value.oldLines) {
			return index
		}
	}
	return -1
}

func hunkMatches(lines []string, index int, expected []string) bool {
	if index < 0 || index+len(expected) > len(lines) {
		return false
	}
	for offset, line := range expected {
		if lines[index+offset] != line {
			return false
		}
	}
	return true
}
