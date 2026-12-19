// Package config 管理本地数据目录布局、首启默认配置补齐与只读配置加载校验。
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"praxis/core"
)

// DataRoot 定义本地数据根目录、当前用户主目录及各配置、记忆、锁与日志子路径。
type DataRoot struct {
	HomeDir        string
	Root           string
	Config         string
	MemoryDir      string
	ApplicationLog string
	LockFile       string
	ToolOutput     string
	ModelsFile     string
	AuthFile       string
	ChannelsFile   string
	SettingsFile   string
	MCPFile        string
	AgentsDir      string
}

// ResolveDataRoot 解析当前用户主目录与本地数据根目录；override 为空时默认使用主目录下的 .praxis。
func ResolveDataRoot(override string) (DataRoot, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return DataRoot{}, core.NewError(
			core.ErrApplicationStartupFailed,
			nil,
			fmt.Errorf("resolve user home directory: %w", err),
		)
	}
	base := strings.TrimSpace(override)
	if base == "" {
		base = filepath.Join(home, ".praxis")
	}
	absRoot, err := filepath.Abs(base)
	if err != nil {
		return DataRoot{}, core.NewError(
			core.ErrApplicationStartupFailed,
			nil,
			fmt.Errorf("resolve data root: %w", err),
		)
	}
	configDir := filepath.Join(absRoot, "config")
	return DataRoot{
		HomeDir:        home,
		Root:           absRoot,
		Config:         configDir,
		MemoryDir:      filepath.Join(absRoot, "memory"),
		ApplicationLog: filepath.Join(absRoot, "praxis.log"),
		LockFile:       filepath.Join(absRoot, "praxis.lock"),
		ToolOutput:     filepath.Join(os.TempDir(), "praxis", "tool-output"),
		ModelsFile:     filepath.Join(configDir, "models.json"),
		AuthFile:       filepath.Join(configDir, "auth.json"),
		ChannelsFile:   filepath.Join(configDir, "channels.json"),
		SettingsFile:   filepath.Join(configDir, "settings.json"),
		MCPFile:        filepath.Join(configDir, "mcp.json"),
		AgentsDir:      filepath.Join(configDir, "agents"),
	}, nil
}

// EnsureDirectories 准备数据根、配置与记忆目录；历史目录由第一次实际写入创建。
func (d DataRoot) EnsureDirectories() error {
	dirs := []string{
		d.Root,
		d.Config,
		d.AgentsDir,
		d.MemoryDir,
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
