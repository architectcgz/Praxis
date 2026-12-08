package config

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// ToolRegistryView 为配置加载提供最小工具注册只读视图，避免 config 与 tools 包形成强耦合。
type ToolRegistryView interface {
	ConfigurableToolNames() []string
	IsSystemTool(name string) bool
}

type toolSettingFile struct {
	Enabled *bool `json:"enabled"`
}

type toolsDocument struct {
	Tools map[string]toolSettingFile `json:"tools"`
}

// LoadTools 解析 tools.json 工具启停配置并校验工具名已注册且非系统内置；未配置的可配置工具默认启用。
// 调用方须传入非 nil 的冻结 ToolRegistryView。
func LoadTools(ctx context.Context, root DataRoot, registry ToolRegistryView) (map[string]bool, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	data, err := readConfigFile(root.ToolsFile)
	if err != nil {
		return nil, err
	}
	var doc toolsDocument
	if err := decodeJSONObject(root.ToolsFile, data, &doc); err != nil {
		return nil, err
	}
	if doc.Tools == nil {
		return nil, invalidConfigError(
			root.ToolsFile,
			"tools",
			"required",
			0,
			errors.New("tools config requires a non-null tools object"),
		)
	}

	configurable := registry.ConfigurableToolNames()
	enabled := make(map[string]bool, len(configurable))
	for _, name := range configurable {
		enabled[name] = true
	}

	for _, name := range slices.Sorted(maps.Keys(doc.Tools)) {
		if _, ok := enabled[name]; !ok {
			if registry.IsSystemTool(name) {
				return nil, invalidConfigError(
					root.ToolsFile,
					"tools",
					"system_tool",
					0,
					fmt.Errorf("tool %q is a built-in system tool and cannot be configured", name),
				)
			}
			return nil, invalidConfigError(
				root.ToolsFile,
				"tools",
				"unregistered_tool",
				0,
				fmt.Errorf("tool %q is not registered", name),
			)
		}
		setting := doc.Tools[name]
		if setting.Enabled == nil {
			return nil, invalidConfigError(
				root.ToolsFile,
				"tools.enabled",
				"required",
				0,
				fmt.Errorf("tool %q requires a boolean enabled field", name),
			)
		}
		enabled[name] = *setting.Enabled
	}
	return enabled, nil
}
