package config

import "time"

// Policy 定义进程级内置默认策略与上限配置，由装配层分发给各子系统。
type Policy struct {
	Logging   LogPolicy
	Model     ModelPolicy
	Lifecycle LifecyclePolicy
	Execution ExecutionPolicy
	Context   ContextPolicy
	Review    ReviewPolicy
	Tools     ToolPolicy
	Pages     PagePolicy
}

// LogPolicy 定义 praxis.log 诊断日志的轮转与单条截断上限。
type LogPolicy struct {
	MaxFileBytes  int64
	MaxBackups    int
	MaxEntryBytes int
}

// ModelPolicy 定义模型网络客户端、流式限制与通用重试默认参数。
type ModelPolicy struct {
	ConnectTimeout        time.Duration
	ConnectionKeepAlive   time.Duration
	IdleConnectionTimeout time.Duration
	ResponseHeaderTimeout time.Duration
	StreamIdleTimeout     time.Duration
	RequestTimeout        time.Duration
	MaxAttempts           int
	RetryBackoffs         []time.Duration
	MaxResponseBytes      int
	Stream                StreamPolicy
}

// StreamPolicy 定义上游 SSE 流解码的进程级资源上限。
type StreamPolicy struct {
	MaxFrameBytes       int
	EventBufferCapacity int
	MaxErrorBodyBytes   int
}

// LifecyclePolicy 定义启动等待、提交落盘与进程停运的超时上限。
type LifecyclePolicy struct {
	StartupWait time.Duration
	Commit      time.Duration
	Shutdown    time.Duration
}

// ExecutionPolicy 定义单轮工具并发与单会话活跃子代理上限。
type ExecutionPolicy struct {
	ReadOnlyParallelism int
	ActiveSubagents     int
}

// ContextPolicy 定义上下文预算评估与 90%->15% 自动摘要压缩默认参数。
type ContextPolicy struct {
	NearLimitPercent     int
	TargetUsagePercent   int
	MaxSummaryTokens     int
	MinMarginTokens      int
	MarginPercent        int
	RequestReserveTokens int
	SummaryTimeout       time.Duration
	ToolResultOverhead   int
	KeepToolResultTokens int
}

// ReviewPolicy 定义 auto 模式非流式风险审核的超时与长度上限。
type ReviewPolicy struct {
	Timeout           time.Duration
	MaxOutputTokens   int
	MaxTextBytes      int
	TargetReasonChars int // 提示词与 Schema 说明中的理由长度目标。
	MaxReasonBytes    int // 接纳理由时按 UTF-8 字节数执行的硬上限。
}

// ToolPolicy 定义各内置工具与超长输出内联截断的默认限制。
type ToolPolicy struct {
	Bash              BashPolicy
	ReadFile          ReadFilePolicy
	SearchFiles       SearchFilesPolicy
	MaxPatchBytes     int
	InlineResultBytes int // 工具结果编码后的内联字节上限，与原文读取上限独立。
}

// BashPolicy 定义 bash 本地命令工具的默认超时、命令上限与进程回收等待。
type BashPolicy struct {
	DefaultTimeoutSeconds int
	MaxTimeoutSeconds     int
	MaxCommandBytes       int
	ExitWait              time.Duration
}

// ReadFilePolicy 定义 read_file 工具的默认与最大单次读取字节数。
type ReadFilePolicy struct {
	DefaultReadBytes int
	MaxReadBytes     int
}

// SearchFilesPolicy 定义 search_files 工具的结果条数上限、超时与进程回收等待。
type SearchFilesPolicy struct {
	DefaultMaxResults int
	MaxResults        int
	Timeout           time.Duration
	ExitWait          time.Duration
}

// PagePolicy 定义历史分页与目录列表默认及最大分页上限。
type PagePolicy struct {
	DefaultHistorySize int
	MaxHistorySize     int
	ListLimit          int
}

const maxHistoryPageSize = 200

// DefaultPolicy 返回进程级内置默认策略与上限配置。
func DefaultPolicy() Policy {
	return Policy{
		Logging: LogPolicy{
			MaxFileBytes:  10 << 20,
			MaxBackups:    3,
			MaxEntryBytes: 64 << 10,
		},
		Model: ModelPolicy{
			ConnectTimeout:        10 * time.Second,
			ConnectionKeepAlive:   30 * time.Second,
			IdleConnectionTimeout: 90 * time.Second,
			ResponseHeaderTimeout: time.Minute,
			StreamIdleTimeout:     time.Minute,
			RequestTimeout:        10 * time.Minute,
			MaxAttempts:           8,
			RetryBackoffs: []time.Duration{
				1 * time.Second,
				3 * time.Second,
				5 * time.Second,
				10 * time.Second,
				30 * time.Second,
			},
			MaxResponseBytes: 4 << 20,
			Stream: StreamPolicy{
				MaxFrameBytes:       2 << 20,
				EventBufferCapacity: 16,
				MaxErrorBodyBytes:   16 << 10,
			},
		},
		Lifecycle: LifecyclePolicy{
			StartupWait: 30 * time.Second,
			Commit:      30 * time.Second,
			Shutdown:    30 * time.Second,
		},
		Execution: ExecutionPolicy{
			ReadOnlyParallelism: 8,
			ActiveSubagents:     10,
		},
		Context: ContextPolicy{
			NearLimitPercent:     90,
			TargetUsagePercent:   15,
			MaxSummaryTokens:     4096,
			MinMarginTokens:      256,
			MarginPercent:        2,
			RequestReserveTokens: 128,
			SummaryTimeout:       2 * time.Minute,
			ToolResultOverhead:   32,
			KeepToolResultTokens: 256,
		},
		Review: ReviewPolicy{
			Timeout:           time.Minute,
			MaxOutputTokens:   512,
			MaxTextBytes:      4096,
			TargetReasonChars: 200,
			MaxReasonBytes:    1000,
		},
		Tools: ToolPolicy{
			Bash: BashPolicy{
				DefaultTimeoutSeconds: 120,
				MaxTimeoutSeconds:     600,
				MaxCommandBytes:       128 * 1024,
				ExitWait:              time.Second,
			},
			ReadFile: ReadFilePolicy{
				DefaultReadBytes: 32 * 1024,
				MaxReadBytes:     50 * 1024,
			},
			SearchFiles: SearchFilesPolicy{
				DefaultMaxResults: 100,
				MaxResults:        500,
				Timeout:           30 * time.Second,
				ExitWait:          time.Second,
			},
			MaxPatchBytes:     512 * 1024,
			InlineResultBytes: 50 * 1024,
		},
		Pages: PagePolicy{
			DefaultHistorySize: min(50, maxHistoryPageSize),
			MaxHistorySize:     maxHistoryPageSize,
			ListLimit:          100,
		},
	}
}
