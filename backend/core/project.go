package core

import "time"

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

// PageCursor 标识目录分页中上一页末项的稳定续页位置（按 updated_at DESC, id ASC 排序）。
type PageCursor struct {
	UpdatedAt time.Time `json:"updatedAt"`
	ID        string    `json:"id"`
}

// PageRequest 指定目录分页查询的页大小与可选续页位置。
type PageRequest struct {
	Limit int         `json:"limit"`
	After *PageCursor `json:"after,omitempty"`
}

// InvalidProject 记录可单独识别的异常项目条目，原始数据保持不动。
type InvalidProject struct {
	ID    string  `json:"id"`
	Path  string  `json:"path"`
	Error Failure `json:"error"`
}

// ProjectList 汇总单页正常项目列表、可隔离异常条目清单与可选续页位置。
type ProjectList struct {
	Projects []Project        `json:"projects"`
	Invalid  []InvalidProject `json:"invalid"`
	Next     *PageCursor      `json:"next,omitempty"`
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
