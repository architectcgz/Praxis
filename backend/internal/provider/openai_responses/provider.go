package openairesponses

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"praxis/internal/provider"
	"praxis/internal/provider/streaming"
	"praxis/internal/tools"
)

type Config struct {
	BaseURL string
	APIKey  string
}

type Dependencies struct {
	HTTPClient   *http.Client
	Warnf        func(string, ...any)
	StreamLimits streaming.Limits
}

type Provider struct {
	baseURL string
	apiKey  string
	client  *http.Client
	decoder decoder
	limits  streaming.Limits
}

// New 使用入口已校验的端点和凭据创建 OpenAI Responses 协议适配器。
func New(config Config, deps Dependencies) *Provider {
	return &Provider{
		baseURL: config.BaseURL,
		apiKey:  config.APIKey,
		client:  deps.HTTPClient,
		decoder: decoder{warnf: deps.Warnf},
		limits:  deps.StreamLimits,
	}
}

var _ provider.Provider = (*Provider)(nil)

// Stream 将一次 provider-neutral 请求编码为 Responses 流并返回事件通道。
func (p *Provider) Stream(
	ctx context.Context,
	request provider.Request,
) (<-chan provider.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	payload, inputItems, err := buildPayload(request)
	if err != nil {
		return nil, err
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/v1/responses", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build openai responses request: %w", err)
	}
	httpRequest.Header.Set("Authorization", "Bearer "+p.apiKey)
	httpRequest.Header.Set("Content-Type", "application/json")
	httpRequest.Header.Set("Accept", "text/event-stream")
	response, err := p.limits.Open(p.client, httpRequest)
	if err != nil {
		return nil, fmt.Errorf(
			"openai responses request (inputItems=%d payloadBytes=%d): %w",
			inputItems, len(payload), streaming.RedactError(err, sensitiveStateValues(request.Context)),
		)
	}
	return p.limits.Start(ctx, response, p.decoder, sensitiveStateValues(request.Context)...), nil
}

func buildPayload(request provider.Request) ([]byte, int, error) {
	deferredByName := make(map[tools.ToolName]tools.ToolDefinition, len(request.DeferredTools))
	for _, tool := range request.DeferredTools {
		deferredByName[tool.Name] = tool
	}
	input, delivered, err := encodeContext(request.Context, request.Model, deferredByName)
	if err != nil {
		return nil, 0, err
	}
	payload := requestPayload{
		Model:           request.Model.ModelID,
		Input:           input,
		Stream:          true,
		Store:           false,
		Include:         []string{"reasoning.encrypted_content"},
		MaxOutputTokens: request.MaxOutputTokens,
		// 同一会话的多轮请求共用路由 key，不能使用每次变化的 Run ID、Request ID 或上下文摘要。
		PromptCacheKey: request.PromptCacheKey,
	}
	if schema := request.OutputSchema; schema != nil {
		payload.Text = &responseTextConfig{
			Format: responseJSONSchema{
				Type:   "json_schema",
				Name:   schema.Name,
				Schema: schema.Schema,
				Strict: true,
			},
		}
	}
	if reasoning := request.Model.ReasoningLevel; reasoning != "" && reasoning != "off" {
		payload.Reasoning = &reasoningConfig{Effort: reasoning, Summary: "auto"}
	}
	if len(request.Tools) > 0 {
		payload.Tools = make([]any, 0, len(request.Tools))
		for _, tool := range request.Tools {
			if len(request.DeferredTools) > 0 && tool.Name == tools.LoadToolsName {
				payload.Tools = append(payload.Tools, responseToolSearch{
					Type:        "tool_search",
					Execution:   "client",
					Description: tool.Description,
					Parameters:  json.RawMessage(tool.InputSchema),
				})
				continue
			}
			payload.Tools = append(payload.Tools, responseTool{
				Type:        "function",
				Name:        string(tool.Name),
				Description: tool.Description,
				Parameters:  json.RawMessage(tool.InputSchema),
			})
		}
	}
	loadedNames := make(map[tools.ToolName]bool, len(request.LoadedTools))
	for _, name := range request.LoadedTools {
		loadedNames[name] = true
	}
	// 历史搜索结果中缺少定义的已加载工具必须在顶层补齐，不依赖初始工具列表非空。
	for _, tool := range request.DeferredTools {
		if !loadedNames[tool.Name] || delivered[tool.Name] {
			continue
		}
		payload.Tools = append(payload.Tools, responseTool{
			Type:        "function",
			Name:        string(tool.Name),
			Description: tool.Description,
			Parameters:  json.RawMessage(tool.InputSchema),
		})
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, fmt.Errorf("encode openai responses request: %w", err)
	}
	if len(input) == 0 {
		return nil, 0, errors.New("openai responses input is required")
	}
	return encoded, len(input), nil
}
