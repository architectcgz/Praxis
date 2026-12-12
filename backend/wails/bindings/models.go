package bindings

import (
	"context"
	"slices"

	"praxis/core"
)

// ModelBindings 提供启动状态核验、只读模型分组目录与全局默认审批模式的桌面绑定。
type ModelBindings struct {
	runtime runtimeAccess
}

// ProviderCatalogGroup 按 Provider 聚合展示模型选项，保留配置目录原始排序且不含凭据。
type ProviderCatalogGroup struct {
	ProviderID   string             `json:"providerId"`
	ProviderName string             `json:"providerName"`
	Models       []core.ModelOption `json:"models"`
}

// ModelCatalog 是面向桌面前端的只读模型目录投影，保留展示分组、Provider 列表与可选默认模型。
type ModelCatalog struct {
	Groups       []core.ModelGroup      `json:"groups"`
	Providers    []ProviderCatalogGroup `json:"providers"`
	DefaultModel *core.ModelChoice      `json:"defaultModel,omitempty"`
}

// RuntimeCatalog 组合启动期只读模型目录与全局默认审批模式。
type RuntimeCatalog struct {
	Catalog             ModelCatalog      `json:"catalog"`
	DefaultApprovalMode core.ApprovalMode `json:"defaultApprovalMode"`
}

// GetRuntimeCatalog 读取启动期只读模型目录与默认审批模式；若启动存在配置或存储错误直接返回对应安全错误。
func (b *ModelBindings) GetRuntimeCatalog(ctx context.Context) (RuntimeCatalog, error) {
	app, err := b.runtime.readyApp()
	if err != nil {
		return RuntimeCatalog{}, err
	}
	if err := ctx.Err(); err != nil {
		return RuntimeCatalog{}, wrapBindingError(err)
	}
	catalog := app.ModelCatalog()
	return RuntimeCatalog{
		Catalog:             projectModelCatalog(&catalog),
		DefaultApprovalMode: app.DefaultApprovalMode(),
	}, nil
}

func projectModelCatalog(catalog *core.ModelCatalog) ModelCatalog {
	rawGroups := catalog.Groups()
	groups := make([]core.ModelGroup, len(rawGroups))
	copy(groups, rawGroups)

	rawOptions := catalog.ListModels()
	providers := make([]ProviderCatalogGroup, 0)
	indexByProvider := make(map[string]int)
	for _, option := range rawOptions {
		cloned := option
		cloned.ReasoningLevels = slices.Clone(option.ReasoningLevels)
		idx, exists := indexByProvider[option.ProviderID]
		if !exists {
			idx = len(providers)
			indexByProvider[option.ProviderID] = idx
			providers = append(providers, ProviderCatalogGroup{
				ProviderID:   option.ProviderID,
				ProviderName: option.ProviderName,
				Models:       make([]core.ModelOption, 0, 1),
			})
		}
		providers[idx].Models = append(providers[idx].Models, cloned)
	}

	var defaultModel *core.ModelChoice
	if def := catalog.DefaultModel(); def.ProviderID != "" && def.ModelID != "" {
		defaultModel = new(def.DefaultChoice())
	}

	return ModelCatalog{
		Groups:       groups,
		Providers:    providers,
		DefaultModel: defaultModel,
	}
}
