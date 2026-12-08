// Package config 管理固定 .praxis 本地数据目录布局、首启默认配置补齐与只读配置加载校验。
package config

import (
	"fmt"
	"os"
	"path/filepath"

	"praxis/core"
)

// DataRoot 定义固定 .praxis 数据根目录与各配置/存储子路径。
type DataRoot struct {
	Root           string
	Config         string
	Projects       string
	Sessions       string
	ApplicationLog string
	ToolOutput     string
	ModelsFile     string
	AuthFile       string
	ToolsFile      string
	SettingsFile   string
	AgentsDir      string
}

// ResolveDataRoot 解析当前用户主目录下的固定 .praxis 根目录与子路径，不提供环境变量覆写。
func ResolveDataRoot() (DataRoot, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return DataRoot{}, core.NewError(
			core.ErrApplicationStartupFailed,
			nil,
			fmt.Errorf("resolve user home directory: %w", err),
		)
	}
	absRoot, err := filepath.Abs(filepath.Join(home, ".praxis"))
	if err != nil {
		return DataRoot{}, core.NewError(
			core.ErrApplicationStartupFailed,
			nil,
			fmt.Errorf("resolve data root: %w", err),
		)
	}
	configDir := filepath.Join(absRoot, "config")
	return DataRoot{
		Root:           absRoot,
		Config:         configDir,
		Projects:       filepath.Join(absRoot, "projects"),
		Sessions:       filepath.Join(absRoot, "sessions"),
		ApplicationLog: filepath.Join(absRoot, "praxis.log"),
		ToolOutput:     filepath.Join(os.TempDir(), "praxis", "tool-output"),
		ModelsFile:     filepath.Join(configDir, "models.json"),
		AuthFile:       filepath.Join(configDir, "auth.json"),
		ToolsFile:      filepath.Join(configDir, "tools.json"),
		SettingsFile:   filepath.Join(configDir, "settings.json"),
		AgentsDir:      filepath.Join(configDir, "agents"),
	}, nil
}

// EnsureDirectories 幂等创建 .praxis/、config/、projects/、sessions/ 与 agents/ 基础目录。
func (d DataRoot) EnsureDirectories() error {
	dirs := []string{
		d.Root,
		d.Config,
		d.Projects,
		d.Sessions,
		d.AgentsDir,
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return core.NewError(
				core.ErrStorageError,
				nil,
				fmt.Errorf("create data directory %q: %w", dir, err),
			)
		}
	}
	return nil
}
