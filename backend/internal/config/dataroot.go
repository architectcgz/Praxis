// Package config 管理本地数据目录布局、首启默认模板初始化、config.yaml/secrets.env/AGENT.md 加载校验与原子热重载。
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"praxis/core"
)

// DataRoot 定义本地数据目录及所有配置、智能体、技能、记忆、转录、临时输出与数据库路径。
type DataRoot struct {
	HomeDir        string
	Root           string
	ConfigFile     string
	SecretsFile    string
	AgentsDir      string
	SkillsDir      string
	StickersDir    string
	HumanLikeDir   string
	MemoryDir      string
	TranscriptsDir string
	ToolOutputDir  string
	CorruptLogsDir string
	DatabaseFile   string
	LogFile        string
	LockFile       string
}

// ResolveDataRoot 解析用户主目录与本地数据根目录；override 为空时默认使用主目录下的 .praxis。
func ResolveDataRoot(override string) (DataRoot, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return DataRoot{}, core.NewError(
			core.ErrInternal,
			"无法定位当前用户主目录。",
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
			core.ErrInvalidInput,
			"数据目录路径不合法。",
			fmt.Errorf("resolve data root %q: %w", base, err),
		)
	}
	absRoot = filepath.Clean(absRoot)
	return DataRoot{
		HomeDir:        home,
		Root:           absRoot,
		ConfigFile:     filepath.Join(absRoot, "config.yaml"),
		SecretsFile:    filepath.Join(absRoot, "secrets.env"),
		AgentsDir:      filepath.Join(absRoot, "agents"),
		SkillsDir:      filepath.Join(absRoot, "skills"),
		StickersDir:    filepath.Join(absRoot, "stickers"),
		HumanLikeDir:   filepath.Join(absRoot, "humanlike"),
		MemoryDir:      filepath.Join(absRoot, "memory"),
		TranscriptsDir: filepath.Join(absRoot, "transcripts"),
		ToolOutputDir:  filepath.Join(absRoot, "tmp", "tool-output"),
		CorruptLogsDir: filepath.Join(absRoot, "logs", "corrupt"),
		DatabaseFile:   filepath.Join(absRoot, "praxis.db"),
		LogFile:        filepath.Join(absRoot, "praxis.log"),
		LockFile:       filepath.Join(absRoot, "praxis.lock"),
	}, nil
}

func (d DataRoot) ensureDirectories() error {
	dirs := []string{
		d.Root,
		d.AgentsDir,
		d.SkillsDir,
		d.StickersDir,
		d.HumanLikeDir,
		d.MemoryDir,
		d.TranscriptsDir,
		d.ToolOutputDir,
		d.CorruptLogsDir,
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return core.NewError(
				core.ErrInternal,
				"创建本地数据目录失败。",
				fmt.Errorf("create data directory %q: %w", dir, err),
			)
		}
	}
	return nil
}
