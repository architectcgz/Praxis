// Package project 提供独立于 SQLite 与 JSONL 的本地项目元数据文件存储。
package project

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"praxis/core"
	"praxis/internal/platform"
)

const projectConfigFile = "project.json"

// Store 定义项目元数据存储对外契约，隐藏底层本地目录文件实现。
type Store interface {
	Get(ctx context.Context, projectID string) (core.Project, error)
	List(ctx context.Context, limit int) (core.ProjectList, error)
	Save(ctx context.Context, value core.Project) error
	Delete(ctx context.Context, projectID string) error
}

// fileStore 管理 .praxis/projects/<projectID>/project.json 的原子读写与目录删除。
// fileStore 无持久化连接、无 Close 生命周期，也不持有应用层锁。
type fileStore struct {
	root string
}

// New 构造指向指定项目根目录的本地文件项目存储。
func New(projectsRoot string) Store {
	return &fileStore{
		root: filepath.Clean(projectsRoot),
	}
}

// Get 读取并严格校验单个项目的 project.json；缺失返回 generic.not_found，损坏透传 storage.corrupted。
func (s *fileStore) Get(ctx context.Context, projectID string) (core.Project, error) {
	if err := contextError(ctx); err != nil {
		return core.Project{}, err
	}
	dir := s.projectDir(projectID)
	path := filepath.Join(dir, projectConfigFile)

	dirInfo, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return core.Project{}, notFoundError(err)
		}
		return core.Project{}, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("inspect project directory %s: %w", dir, err),
		)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return core.Project{}, corruptedError(path, errors.New("project directory is not a regular directory"))
	}

	fileInfo, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return core.Project{}, notFoundError(err)
		}
		return core.Project{}, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("inspect project config %s: %w", path, err),
		)
	}
	if fileInfo.Mode()&os.ModeSymlink != 0 || !fileInfo.Mode().IsRegular() {
		return core.Project{}, corruptedError(path, errors.New("project config is not a regular file"))
	}

	data, err := readRegularFile(path)
	if err != nil {
		return core.Project{}, err
	}

	var value core.Project
	if err := decodeStrictJSON(data, &value); err != nil {
		return core.Project{}, corruptedError(path, fmt.Errorf("decode project config: %w", err))
	}
	if err := value.Validate(); err != nil {
		return core.Project{}, corruptedError(path, err)
	}
	if value.ID != projectID {
		return core.Project{}, corruptedError(path, errors.New("project id does not match directory name"))
	}
	value.CreatedAt = value.CreatedAt.UTC()
	value.UpdatedAt = value.UpdatedAt.UTC()
	return value, nil
}

// List 扫描项目目录，分别返回按最近活跃时间倒序排列的正常项目与单文件损坏隔离清单。
// 损坏的 project.json 不会被修改或删除，且不阻断其他正常项目加载。
func (s *fileStore) List(ctx context.Context, limit int) (core.ProjectList, error) {
	if err := contextError(ctx); err != nil {
		return core.ProjectList{}, err
	}
	entries, err := os.ReadDir(s.root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return core.ProjectList{
				Projects: []core.Project{},
				Invalid:  []core.InvalidProject{},
			}, nil
		}
		return core.ProjectList{}, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("list projects directory %s: %w", s.root, err),
		)
	}

	result := core.ProjectList{
		Projects: make([]core.Project, 0, len(entries)),
		Invalid:  make([]core.InvalidProject, 0),
	}
	for _, entry := range entries {
		if err := contextError(ctx); err != nil {
			return core.ProjectList{}, err
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		id := entry.Name()
		path := filepath.Join(s.root, id, projectConfigFile)
		if !platform.ValidResourceID(id) {
			if _, statErr := os.Lstat(path); statErr == nil {
				result.Invalid = append(result.Invalid, core.InvalidProject{
					ID:    id,
					Path:  path,
					Error: corruptedError(path, errors.New("project directory name is invalid")).Failure(),
				})
			}
			continue
		}

		value, err := s.Get(ctx, id)
		if err != nil {
			if errors.Is(err, core.ErrNotFound) {
				continue
			}
			if coreErr, ok := errors.AsType[*core.Error](err); ok && coreErr.Code == core.ErrStorageCorrupted {
				result.Invalid = append(result.Invalid, core.InvalidProject{
					ID:    id,
					Path:  path,
					Error: coreErr.Failure(),
				})
				continue
			}
			return core.ProjectList{}, err
		}
		result.Projects = append(result.Projects, value)
	}

	slices.SortFunc(result.Projects, func(a, b core.Project) int {
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(a.ID, b.ID))
	})
	slices.SortFunc(result.Invalid, func(a, b core.InvalidProject) int {
		return cmp.Compare(a.ID, b.ID)
	})
	if limit > 0 && len(result.Projects) > limit {
		result.Projects = result.Projects[:limit]
	}
	return result, nil
}

// Save 通过同目录临时文件写盘、刷盘、原子替换与目录刷盘完整写入 project.json。
func (s *fileStore) Save(ctx context.Context, value core.Project) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	value.CreatedAt = value.CreatedAt.UTC()
	value.UpdatedAt = value.UpdatedAt.UTC()

	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("encode project config: %w", err),
		)
	}
	data = append(data, '\n')

	dir := s.projectDir(value.ID)
	path := filepath.Join(dir, projectConfigFile)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("create project directory %s: %w", dir, err),
		)
	}
	if err := ensureWritableTarget(dir, path); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, "project.json.*.tmp")
	if err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("create temporary project config in %s: %w", dir, err),
		)
	}
	tmpPath := tmp.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	written, err := tmp.Write(data)
	if err == nil && written != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("write temporary project config %s: %w", tmpPath, err),
		)
	}
	if err := tmp.Sync(); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("sync temporary project config %s: %w", tmpPath, err),
		)
	}
	if err := tmp.Close(); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("close temporary project config %s: %w", tmpPath, err),
		)
	}
	if err := contextError(ctx); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("replace project config %s: %w", path, err),
		)
	}
	renamed = true

	if err := syncDir(dir); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("sync project directory %s: %w", dir, err),
		)
	}
	return nil
}

// Delete 仅移除 .praxis/projects/<projectID>/ 元数据目录，绝不触碰用户本地代码目录。
func (s *fileStore) Delete(ctx context.Context, projectID string) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	dir := s.projectDir(projectID)
	info, err := os.Lstat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return notFoundError(err)
		}
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("inspect project directory %s for delete: %w", dir, err),
		)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("refuse to delete symlink project path %s", dir),
		)
	}
	if err := os.RemoveAll(dir); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("remove project directory %s: %w", dir, err),
		)
	}
	if err := syncDir(s.root); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("sync projects root %s after delete: %w", s.root, err),
		)
	}
	return nil
}

func (s *fileStore) projectDir(projectID string) string {
	return filepath.Join(s.root, projectID)
}

func readRegularFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, notFoundError(err)
		}
		return nil, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("open project config %s: %w", path, err),
		)
	}
	defer func() {
		_ = file.Close()
	}()

	info, err := file.Stat()
	if err != nil {
		return nil, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("stat project config %s: %w", path, err),
		)
	}
	if !info.Mode().IsRegular() {
		return nil, corruptedError(path, errors.New("project config is not a regular file"))
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("read project config %s: %w", path, err),
		)
	}
	return data, nil
}

func ensureWritableTarget(dir, path string) error {
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("inspect project directory %s: %w", dir, err),
		)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("project directory %s must be a regular directory", dir),
		)
	}
	fileInfo, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("inspect project config %s: %w", path, err),
		)
	}
	if fileInfo.Mode()&os.ModeSymlink != 0 || !fileInfo.Mode().IsRegular() {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("project config %s must be a regular file", path),
		)
	}
	return nil
}

func decodeStrictJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON data")
	}
	return nil
}

func syncDir(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func notFoundError(cause error) *core.Error {
	return core.NewError(
		core.ErrNotFound,
		map[string]any{core.ErrParamResource: "project"},
		cause,
	)
}

func corruptedError(path string, cause error) *core.Error {
	return core.NewError(
		core.ErrStorageCorrupted,
		map[string]any{core.ErrParamPath: path},
		cause,
	)
}

func contextError(ctx context.Context) error {
	err := ctx.Err()
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.NewError(core.ErrRequestTimeout, nil, err)
	}
	return core.NewError(core.ErrRequestCanceled, nil, err)
}
