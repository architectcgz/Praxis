import type { CancellablePromise } from '@wailsio/runtime'
import type { ModelOption } from '../../bindings/praxis/core'
import {
    ModelBindings,
    type ModelCatalog,
    type RuntimeCatalog,
} from '../../bindings/praxis/wails/bindings'
import { callBinding } from './bindings'

export type { ModelOption } from '../../bindings/praxis/core'
export type { ModelCatalog, ProviderCatalogGroup, RuntimeCatalog } from '../../bindings/praxis/wails/bindings'

/** 读取启动期只读模型分组目录与全局默认审批模式；若启动配置损坏，经 callBinding 抛出结构化 AppError。 */
export function getRuntimeCatalog(): CancellablePromise<RuntimeCatalog> {
    return callBinding(() => ModelBindings.GetRuntimeCatalog())
}

/** 展平全部可选模型列表，供模型选择器与默认回退计算使用。 */
export function flattenCatalogModels(catalog: ModelCatalog | null): ModelOption[] {
    if (!catalog) return []
    return catalog.providers.flatMap((provider) => provider.models)
}
