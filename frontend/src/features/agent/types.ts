import type { Failure, Timing } from '../../api'
import type { AgentStreamingOutput, StreamingOutputs, StreamingSegment, StreamingTurn } from '../run/streaming'
import type { AgentHistory, ReadyAgentHistory, SessionAgent } from '../session/sessionStore'

export type { AgentHistory, AgentStreamingOutput, ReadyAgentHistory, SessionAgent, StreamingOutputs, StreamingSegment, StreamingTurn }

export type PairedToolResult = {
    text: string
    error?: Failure
    timing?: Timing
    loadedTools?: string[]
}

export type AgentDirectoryEntry = {
    name: string
    active: boolean
}

export type AgentDirectory = Record<string, AgentDirectoryEntry>
