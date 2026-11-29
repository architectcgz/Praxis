import { Cpu, FileJson, RefreshCw } from 'lucide-react'
import type { ModelOption } from '../../api'

type SettingsPanelProps = {
    models: ModelOption[]
}

const configFiles = [
    { path: '~/.praxis/config/models.json', description: 'Provider、分组、模型目录和全局默认模型（defaultModel）' },
    { path: '~/.praxis/config/auth.json', description: 'Provider API 凭据（仅后端本地读取，不暴露至界面）' },
    { path: '~/.praxis/config/settings.json', description: '全局默认工具审批模式（ask / auto / yolo）' },
    { path: '~/.praxis/config/tools.json', description: '工具启停策略（如按工具名禁用 bash 等内置工具）' },
    { path: '~/.praxis/config/agents/', description: '主代理与自定义子代理角色定义目录' },
] as const

export function SettingsPanel({ models }: SettingsPanelProps) {
    const providerCount = new Set(models.map((item) => item.providerId)).size
    return (
        <section className="region settings-region" aria-labelledby="settings-title">
            <div className="scroll-region">
                <div className="page settings-content">
                    <div className="settings-grid">
                        <section className="settings-card" aria-labelledby="settings-models-title">
                            <div className="settings-card-header">
                                <div className="settings-card-icon is-primary" aria-hidden="true">
                                    <Cpu size={16} strokeWidth={1.8} />
                                </div>
                                <div className="settings-card-header-text">
                                    <h2 id="settings-models-title">已加载模型目录</h2>
                                    <p>模型目录由应用统一加载，无需打开会话；未手动选择时跟随全局默认模型。</p>
                                </div>
                            </div>
                            <div className="settings-card-body">
                                <div className="settings-card-stats">
                                    <div className="settings-stat">
                                        <span className="settings-stat-value">{providerCount}</span>
                                        <span className="settings-stat-label">Provider</span>
                                    </div>
                                    <div className="settings-stat">
                                        <span className="settings-stat-value">{models.length}</span>
                                        <span className="settings-stat-label">可用模型</span>
                                    </div>
                                </div>
                                {models.length > 0 ? (
                                    <ul className="settings-model-list">
                                        {models.map((model) => (
                                            <li className="settings-model-row" key={`${model.providerId}:${model.modelId}`}>
                                                <div className="settings-model-main">
                                                    <strong>{model.label}</strong>
                                                    <code>{model.providerName} / {model.modelId}</code>
                                                </div>
                                                <span className="settings-model-reasoning">
                                                    {model.reasoningLevels.length > 0
                                                        ? `推理: ${model.reasoningLevels.join(' · ')}`
                                                        : '无推理档位'}
                                                </span>
                                            </li>
                                        ))}
                                    </ul>
                                ) : (
                                    <p className="settings-empty-note">应用当前没有可用模型，请检查 models.json 与 auth.json 后执行 <code>/reload</code>。</p>
                                )}
                            </div>
                        </section>

                        <section className="settings-card" aria-labelledby="settings-reload-title">
                            <div className="settings-card-header">
                                <div className="settings-card-icon is-primary" aria-hidden="true">
                                    <RefreshCw size={16} strokeWidth={1.8} />
                                </div>
                                <div className="settings-card-header-text">
                                    <h2 id="settings-reload-title">应用配置与全局重载</h2>
                                    <p>配置统一由应用加载，显式重载后更新全局模型目录与会话审批默认值。</p>
                                </div>
                            </div>
                            <div className="settings-card-body">
                                <ul className="settings-rules-list">
                                    <li>所有会话使用应用当前模型目录、凭据、Agent 定义与工具配置，不各自加载配置。</li>
                                    <li>保存配置文件后，结束全部主、子执行，再输入 <code>/reload</code> 更新应用配置；加载失败时保留当前配置。</li>
                                    <li>任一会话存在主、子执行或待审批调用时拒绝重载；加载成功后发布新的应用配置。</li>
                                    <li>每次发送输入时使用当前选择的 Provider、模型与推理等级。选择可随时调整，只影响下一次 Run，不改变正在进行的执行。</li>
                                    <li>每次只执行一个输入。会话内切换审批模式立即应用于后续工具调用，不影响已经发起的审批。</li>
                                </ul>
                            </div>
                        </section>

                        <section className="settings-info-card" aria-labelledby="settings-files-title">
                            <div className="settings-info-icon" aria-hidden="true">
                                <FileJson size={18} strokeWidth={1.8} />
                            </div>
                            <div className="settings-info-content">
                                <strong id="settings-files-title">本地配置文件位置</strong>
                                <p>所有配置均保存在用户主目录下的 <code>.praxis/config/</code>，可直接使用编辑器维护：</p>
                                <dl className="settings-file-list">
                                    {configFiles.map((file) => (
                                        <div className="settings-file-row" key={file.path}>
                                            <dt><code>{file.path}</code></dt>
                                            <dd>{file.description}</dd>
                                        </div>
                                    ))}
                                </dl>
                            </div>
                        </section>
                    </div>
                </div>
            </div>
        </section>
    )
}
