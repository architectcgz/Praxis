package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"unicode"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/platform"
)

// maxConfigFileBytes 限制单个本地配置文件读取上限，防止异常大文件耗尽内存。
const maxConfigFileBytes = 4 << 20

// Config 保存启动期一次性只读加载并校验完成的不可变全局配置快照，运行期间无锁共享。
type Config struct {
	TitleModel  *core.ModelConfig
	Catalog     *core.ModelCatalog
	Credentials Credentials
	Agents      core.AgentDefinitions
	Settings    Settings
}

// Load 聚合只读加载并交叉校验全部配置文件，产出全进程不可变 *Config。
func Load(ctx context.Context, root DataRoot) (*Config, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	catalog, credentials, err := LoadModels(ctx, root)
	if err != nil {
		return nil, err
	}
	agents, err := LoadAgents(ctx, root)
	if err != nil {
		return nil, err
	}
	settings, titleChoice, err := LoadSettings(ctx, root)
	if err != nil {
		return nil, err
	}
	var titleModel *core.ModelConfig
	if titleChoice != nil {
		model, err := catalog.Get(*titleChoice)
		if err != nil {
			return nil, invalidConfigError(root.SettingsFile, "titleModel", "invalid", 0, err)
		}
		titleModel = &model
	}
	return &Config{
		TitleModel:  titleModel,
		Catalog:     catalog,
		Credentials: credentials,
		Agents:      agents,
		Settings:    settings,
	}, nil
}

// checkConfigDir 经 platform.LstatDir 核验配置目录已存在且为普通目录，并将哨兵错误映射为配置边界错误码。
func checkConfigDir(path string) error {
	_, err := platform.LstatDir(path)
	if err == nil {
		return nil
	}
	return classifyConfigDirError(path, err)
}

// inspectConfigDirIfExists 经 platform.LstatDir 核验已存在路径为普通目录；
// 目录缺失返回 (false, nil)，其余错误按配置边界规则分类。
func inspectConfigDirIfExists(path string) (bool, error) {
	_, err := platform.LstatDir(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, platform.ErrPathNotFound) {
		return false, nil
	}
	return false, classifyConfigDirError(path, err)
}

func classifyConfigDirError(path string, err error) error {
	if errors.Is(err, platform.ErrSymlinkNotAllowed) {
		return invalidConfigError(
			path,
			"",
			"symlink_not_allowed",
			0,
			fmt.Errorf("configuration directory %q: %w", path, err),
		)
	}
	if errors.Is(err, platform.ErrNotDirectory) {
		return invalidConfigError(
			path,
			"",
			"not_directory",
			0,
			fmt.Errorf("configuration path %q: %w", path, err),
		)
	}
	return readConfigFailedError(path, err)
}

// readConfigFile 校验目标为非符号链接普通文件后读取字节内容，并限制单文件最大读取体积。
func readConfigFile(path string) ([]byte, error) {
	if _, err := platform.LstatFile(path); err != nil {
		if errors.Is(err, platform.ErrSymlinkNotAllowed) {
			return nil, invalidConfigError(
				path,
				"",
				"symlink_not_allowed",
				0,
				fmt.Errorf("configuration file %q: %w", path, err),
			)
		}
		if errors.Is(err, platform.ErrNotRegularFile) {
			return nil, invalidConfigError(
				path,
				"",
				"not_regular_file",
				0,
				fmt.Errorf("configuration path %q: %w", path, err),
			)
		}
		return nil, readConfigFailedError(path, err)
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, readConfigFailedError(path, err)
	}
	failRead := func(primary error) error {
		if closeErr := file.Close(); closeErr != nil {
			return readConfigFailedError(path, fmt.Errorf("%w (close failed: %v)", primary, closeErr))
		}
		return readConfigFailedError(path, primary)
	}

	openedInfo, err := file.Stat()
	if err != nil {
		return nil, failRead(err)
	}
	if !openedInfo.Mode().IsRegular() {
		_ = file.Close()
		return nil, invalidConfigError(
			path,
			"",
			"not_regular_file",
			0,
			fmt.Errorf("configuration path %q must be a regular file", path),
		)
	}

	data, err := io.ReadAll(io.LimitReader(file, maxConfigFileBytes+1))
	if err != nil {
		return nil, failRead(err)
	}
	if err := file.Close(); err != nil {
		return nil, readConfigFailedError(path, err)
	}
	if len(data) > maxConfigFileBytes {
		return nil, invalidConfigError(
			path,
			"",
			"file_too_large",
			0,
			fmt.Errorf("configuration file %q exceeds %d bytes", path, maxConfigFileBytes),
		)
	}
	return data, nil
}

// decodeJSONObject 解析顶层必须为 JSON 对象的配置文件并拒绝尾随脏数据。
// 按 B2 配置边界“只校验消费字段、放行未知字段”原则，有意不启用 DisallowUnknownFields，
// 以允许用户添加 $schema、备注字段并兼容后续字段演进。
func decodeJSONObject(path string, data []byte, dst any) error {
	if !utf8.Valid(data) {
		return invalidConfigError(
			path,
			"",
			"invalid_utf8",
			0,
			fmt.Errorf("configuration file %q must be valid UTF-8", path),
		)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return invalidConfigError(
			path,
			"",
			"invalid_json",
			0,
			fmt.Errorf("configuration file %q is empty", path),
		)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(dst); err != nil {
		return decodeJSONError(path, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err != nil {
			if syntax, ok := errors.AsType[*json.SyntaxError](err); ok {
				return invalidConfigError(
					path,
					"",
					"trailing_data",
					syntax.Offset,
					fmt.Errorf("trailing JSON data in %q: %w", path, err),
				)
			}
			return invalidConfigError(
				path,
				"",
				"trailing_data",
				decoder.InputOffset(),
				fmt.Errorf("trailing JSON data in %q: %w", path, err),
			)
		}
		return invalidConfigError(
			path,
			"",
			"trailing_data",
			decoder.InputOffset(),
			fmt.Errorf("trailing JSON data in %q", path),
		)
	}
	// Go encoding/json 对顶层字面量 null 解码进结构体或 map 时不报错，此处显式要求根值为对象。
	if trimmed[0] != '{' {
		return invalidConfigError(
			path,
			"",
			"invalid_type",
			0,
			fmt.Errorf("configuration file %q must contain a JSON object", path),
		)
	}
	return nil
}

func decodeJSONError(path string, err error) *core.Error {
	if syntax, ok := errors.AsType[*json.SyntaxError](err); ok {
		return invalidConfigError(
			path,
			"",
			"invalid_json",
			syntax.Offset,
			fmt.Errorf("invalid JSON in %q: %w", path, err),
		)
	}
	if mismatch, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		// 不向 Params 暴露 mismatch.Field，避免 map 键场景泄漏未注册配置键或用户原文。
		return invalidConfigError(
			path,
			"",
			"invalid_type",
			mismatch.Offset,
			fmt.Errorf("unexpected JSON type in %q: %w", path, err),
		)
	}
	return invalidConfigError(
		path,
		"",
		"invalid_json",
		0,
		fmt.Errorf("decode JSON in %q: %w", path, err),
	)
}

func readConfigFailedError(path string, cause error) *core.Error {
	return core.NewError(
		core.ErrConfigurationReadFailed,
		map[string]any{core.ErrParamPath: path},
		fmt.Errorf("read configuration %q: %w", path, cause),
	)
}

func invalidConfigError(path, field, reason string, offset int64, cause error) *core.Error {
	params := map[string]any{core.ErrParamPath: path}
	if field != "" {
		params[core.ErrParamField] = field
	}
	if reason != "" {
		params[core.ErrParamReason] = reason
	}
	if offset > 0 {
		params[core.ErrParamOffset] = offset
	}
	return core.NewError(core.ErrConfigurationInvalid, params, cause)
}

func noSurroundingWhitespace(value string) bool {
	if value == "" {
		return true
	}
	first, _ := utf8.DecodeRuneInString(value)
	last, _ := utf8.DecodeLastRuneInString(value)
	return !unicode.IsSpace(first) && !unicode.IsSpace(last)
}
