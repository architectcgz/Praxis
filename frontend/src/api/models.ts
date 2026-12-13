import { ModelBindings } from '../../bindings/praxis/wails/bindings'
import { callBinding } from './bindings'

/** Go 的可空切片只在桥接入口归一，界面始终遍历真实目录数组。 */
export function getRuntimeCatalog() {
    return callBinding(() => ModelBindings.GetRuntimeCatalog()).then(({ catalog, defaultApprovalMode }) => ({
        defaultApprovalMode,
        catalog: {
            ...catalog,
            groups: catalog.groups ?? [],
            providers: (catalog.providers ?? []).map((provider) => ({
                ...provider,
                models: (provider.models ?? []).map((model) => ({
                    ...model,
                    reasoningLevels: model.reasoningLevels ?? [],
                })),
            })),
        },
    }))
}

export type RuntimeCatalog = Awaited<ReturnType<typeof getRuntimeCatalog>>
export type ModelCatalog = RuntimeCatalog['catalog']
export type ProviderCatalogGroup = ModelCatalog['providers'][number]
export type ModelOption = ProviderCatalogGroup['models'][number]

export function flattenCatalogModels(catalog: ModelCatalog | null): ModelOption[] {
    return catalog?.providers.flatMap((provider) => provider.models) ?? []
}
