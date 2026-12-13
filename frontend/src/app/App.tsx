import '../styles/workspace.css'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { ProjectWorkspace } from '../features/workspace'
import { WorkspaceErrorBoundary } from './WorkspaceErrorBoundary'

// 本地桥接不依赖网络；目录由写操作和业务事件显式失效，不在切回窗口时重放调用。
const client = new QueryClient({
    defaultOptions: {
        queries: {
            networkMode: 'always',
            retry: false,
            staleTime: Infinity,
            refetchOnWindowFocus: false,
            refetchOnReconnect: false,
        },
        mutations: { networkMode: 'always', retry: false, gcTime: 0 },
    },
})

// 未点开的活动子代理也在持续接收历史；页签数据只由显式关闭、删除和代理释放回收。
client.setQueryDefaults(['session'], { gcTime: Infinity })

function App() {
    return (
        <WorkspaceErrorBoundary>
            <QueryClientProvider client={client}>
                <ProjectWorkspace />
            </QueryClientProvider>
        </WorkspaceErrorBoundary>
    )
}

export default App
