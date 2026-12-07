package core

import (
	"errors"
	"path/filepath"
	"strings"
	"time"
)

// ProjectState 表示用户项目的生命周期状态。
type ProjectState string

const (
	ProjectActive   ProjectState = "active"
	ProjectArchived ProjectState = "archived"
)

// Valid 判断项目状态是否合法。
func (s ProjectState) Valid() bool {
	return s == ProjectActive || s == ProjectArchived
}

// Project 保存用户项目的持久化身份、目录与生命周期状态。
type Project struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	Path      string       `json:"path"`
	State     ProjectState `json:"state"`
	CreatedAt time.Time    `json:"createdAt"`
	UpdatedAt time.Time    `json:"updatedAt"`
}

// InvalidProject 记录单文件损坏而被隔离的项目目录信息，原始损坏文件保持不动。
type InvalidProject struct {
	ID    string  `json:"id"`
	Path  string  `json:"path"`
	Error Failure `json:"error"`
}

// ProjectList 汇总目录扫描得到的正常项目列表与单文件损坏隔离清单。
type ProjectList struct {
	Projects []Project        `json:"projects"`
	Invalid  []InvalidProject `json:"invalid"`
}

// NewProject 使用入口已校验的身份、名称和路径构造处于 active 状态的项目记录。
func NewProject(id, name, path string, at time.Time) Project {
	now := at.UTC()
	return Project{
		ID:        id,
		Name:      name,
		Path:      path,
		State:     ProjectActive,
		CreatedAt: now,
		UpdatedAt: now,
	}
}

// Validate 检查持久化项目记录的最小完整性，不静默修补输入值。
func (p Project) Validate() error {
	if p.ID == "" {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "id", ErrParamReason: "invalid"},
			errors.New("project id is required"),
		)
	}
	if p.Name == "" || strings.ContainsAny(p.Name, "\x00\r\n") {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "name", ErrParamReason: "invalid"},
			errors.New("project name is required and cannot contain control characters"),
		)
	}
	if p.Path == "" ||
		strings.ContainsRune(p.Path, '\x00') ||
		!filepath.IsAbs(p.Path) ||
		filepath.Clean(p.Path) != p.Path {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "path", ErrParamReason: "invalid"},
			errors.New("project path must be a normalized absolute path"),
		)
	}
	if !p.State.Valid() {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "state", ErrParamReason: "invalid"},
			errors.New("project state is invalid"),
		)
	}
	if p.CreatedAt.IsZero() || p.UpdatedAt.IsZero() {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "timestamps", ErrParamReason: "invalid"},
			errors.New("project timestamps are required"),
		)
	}
	return nil
}
