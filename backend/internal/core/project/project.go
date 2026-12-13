// Package project 管理按需常驻的项目运行实体、共享启用状态与项目内会话注册表。
package project

import (
	"fmt"
	"maps"
	"slices"
	"sync"

	"praxis/core"
	"praxis/internal/core/session"
)

// Project 持有单个项目的不可变身份与目录、内存共享启用状态以及本项目独占的会话注册表。
// mu 仅保护 state 与 sessions；严禁在持锁期间调用 Session 方法、访问数据库或执行阻塞等待。
type Project struct {
	id   string
	path string

	mu       sync.Mutex
	state    core.ProjectState
	sessions map[string]*session.Session
}

var _ session.Project = (*Project)(nil)

// New 使用已校验的项目元数据构造运行实体，仅保留运行所需的身份、目录与共享状态。
func New(meta core.Project) *Project {
	return &Project{
		id:       meta.ID,
		path:     meta.Path,
		state:    meta.State,
		sessions: make(map[string]*session.Session),
	}
}

// ID 返回稳定项目标识。
func (p *Project) ID() string { return p.id }

// Path 返回规范化的不可变项目目录。
func (p *Project) Path() string { return p.path }

// Active 读取内存共享启用状态，不执行文件或数据库查询。
func (p *Project) Active() bool {
	p.mu.Lock()
	active := p.state == core.ProjectActive
	p.mu.Unlock()
	return active
}

// SetState 在 SDK 写库成功后同步内存共享启用状态，所属会话即时观测到新状态。
func (p *Project) SetState(state core.ProjectState) {
	p.mu.Lock()
	p.state = state
	p.mu.Unlock()
}

// Register 按会话 ID 排他登记会话实例；若同一 ID 已被占用，先释放项目锁再读取冲突原因。
func (p *Project) Register(sess *session.Session) error {
	id := sess.ID()
	p.mu.Lock()
	if existing, exists := p.sessions[id]; exists {
		p.mu.Unlock()
		reason := existing.ConflictReason()
		return core.NewError(
			core.ErrConflict,
			map[string]any{
				core.ErrParamResource: "session",
				core.ErrParamReason:   reason,
			},
			fmt.Errorf("session %s in project %s is %s", id, p.id, reason),
		)
	}
	p.sessions[id] = sess
	p.mu.Unlock()
	return nil
}

// ClaimDeletion 在同一临界区内取现有实例或发布删除占位，同一会话的删除者共享该实例。
func (p *Project) ClaimDeletion(placeholder *session.Session) *session.Session {
	id := placeholder.ID()
	p.mu.Lock()
	defer p.mu.Unlock()
	if existing := p.sessions[id]; existing != nil {
		return existing
	}
	p.sessions[id] = placeholder
	return placeholder
}

// Session 仅在本项目注册表中按 ID 查找会话实例，不存在时不隐式打开。
func (p *Project) Session(id string) (*session.Session, bool) {
	p.mu.Lock()
	sess, ok := p.sessions[id]
	p.mu.Unlock()
	return sess, ok
}

// Remove 按指针身份移除指定会话实例，防止旧注销回调误删随后重开的同 ID 新实例。
func (p *Project) Remove(sess *session.Session) {
	if sess == nil {
		return
	}
	id := sess.ID()
	p.mu.Lock()
	if p.sessions[id] == sess {
		delete(p.sessions, id)
	}
	p.mu.Unlock()
}

// Sessions 在短锁内复制当前注册表的会话指针快照，供退出或枚举时在锁外安全遍历。
func (p *Project) Sessions() []*session.Session {
	p.mu.Lock()
	list := slices.Collect(maps.Values(p.sessions))
	p.mu.Unlock()
	return list
}

// HasSessions 在 SDK 项目操作准入保护下报告本项目是否存在任意会话占位（含四态）。
func (p *Project) HasSessions() bool {
	p.mu.Lock()
	has := len(p.sessions) > 0
	p.mu.Unlock()
	return has
}
