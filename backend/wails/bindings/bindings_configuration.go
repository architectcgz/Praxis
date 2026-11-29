package bindings

import "praxis/internal/model"

type ConfigurationBindings struct{ host Host }

type ModelOption struct {
	ProviderID            string   `json:"providerId"`
	ModelID               string   `json:"modelId"`
	Label                 string   `json:"label"`
	ProviderName          string   `json:"providerName"`
	ReasoningLevels       []string `json:"reasoningLevels"`
	DefaultReasoningLevel string   `json:"defaultReasoningLevel"`
}

// ModelSelection 只包含公开模型身份与推理等级，不暴露运行配置或凭据。
type ModelSelection struct {
	ProviderID     string `json:"providerId"`
	ModelID        string `json:"modelId"`
	ReasoningLevel string `json:"reasoningLevel"`
}

type ModelCatalogResponse struct {
	Models       []ModelOption  `json:"models"`
	DefaultModel ModelSelection `json:"defaultModel"`
}

func (b *ConfigurationBindings) GetModels() (ModelCatalogResponse, error) {
	_, services, err := b.host.BindingContext()
	if err != nil {
		return ModelCatalogResponse{}, err
	}
	catalog := services.Configuration.ModelCatalog()
	return ModelCatalogResponse{
		Models:       publicModelOptions(catalog.Models),
		DefaultModel: ModelSelection(catalog.DefaultModel),
	}, nil
}

// Reload 在全部执行空闲时重载应用配置，加载失败保留当前快照。
func (b *ConfigurationBindings) Reload() error {
	ctx, services, err := b.host.BindingContext()
	if err != nil {
		return err
	}
	return publicError(b.host, "ConfigurationBindings.Reload", services.Configuration.Reload(ctx))
}

func publicModelOptions(models []model.Option) []ModelOption {
	result := make([]ModelOption, 0, len(models))
	for _, option := range models {
		levels := option.ReasoningLevels
		if levels == nil {
			levels = []string{}
		}
		result = append(result, ModelOption{
			ProviderID:            option.ProviderID,
			ModelID:               option.ModelID,
			Label:                 option.Label,
			ProviderName:          option.ProviderName,
			ReasoningLevels:       levels,
			DefaultReasoningLevel: option.DefaultReasoningLevel,
		})
	}
	return result
}
