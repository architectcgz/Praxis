package sdk

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/platform"
)

const (
	maxInputBytes      = 32 * 1024
	listPageLimit      = 100
	maxHistoryPageSize = 200
)

func invalid(field string) error {
	return core.NewError(core.ErrInvalidRequest, map[string]any{core.ErrParamField: field}, nil)
}

func conflict(reason string) error {
	return core.NewError(core.ErrConflict, map[string]any{core.ErrParamReason: reason}, nil)
}

func requestError(err error) error {
	if err == nil || core.CodeOf(err) != "" {
		return err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.NewError(core.ErrRequestTimeout, nil, err)
	}
	if errors.Is(err, context.Canceled) {
		return core.NewError(core.ErrRequestCanceled, nil, err)
	}
	return err
}

func coordinates(projectID, sessionID string) error {
	if !platform.ValidResourceID(projectID) {
		return invalid("projectId")
	}
	if !platform.ValidResourceID(sessionID) {
		return invalid("sessionId")
	}
	return nil
}

func singleLine(s string) bool {
	return len(s) <= maxInputBytes && utf8.ValidString(s) && !strings.ContainsAny(s, "\r\n\x00")
}

func projectPath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if !singleLine(path) || !filepath.IsAbs(path) {
		return "", invalid("path")
	}
	invalidProjectPath := func(err error) error {
		return core.NewError(core.ErrProjectInvalid, map[string]any{core.ErrParamField: "path"}, err)
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return "", invalidProjectPath(err)
	}
	if _, err := platform.LstatDir(real); err != nil {
		return "", invalidProjectPath(err)
	}
	return real, nil
}

func validatePage(page core.PageRequest) error {
	if page.Limit <= 0 || page.Limit > listPageLimit {
		return invalid("limit")
	}
	if after := page.After; after != nil {
		if !platform.ValidResourceID(after.ID) || after.UpdatedAt.IsZero() {
			return invalid("after")
		}
	}
	return nil
}

func checkRun(projectID, sessionID, agentID, runID string) error {
	if err := coordinates(projectID, sessionID); err != nil {
		return err
	}
	if !platform.ValidResourceID(agentID) {
		return invalid("agentId")
	}
	if !platform.ValidResourceID(runID) {
		return invalid("runId")
	}
	return nil
}

func validateSubmission(req SubmitUserInputRequest) error {
	if err := coordinates(req.ProjectID, req.SessionID); err != nil {
		return err
	}
	if len(req.Prompt) > maxInputBytes || !utf8.ValidString(req.Prompt) || strings.TrimSpace(req.Prompt) == "" ||
		strings.ContainsRune(req.Prompt, 0) {
		return invalid("prompt")
	}
	return nil
}

func validateCompaction(req CompactSessionRequest) error {
	if err := coordinates(req.ProjectID, req.SessionID); err != nil {
		return err
	}
	if len(req.Focus) > maxInputBytes || !utf8.ValidString(req.Focus) || strings.ContainsRune(req.Focus, 0) {
		return invalid("focus")
	}
	return nil
}
