package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"praxis/core"
	"praxis/internal/config"
	"praxis/internal/memory"
	"praxis/internal/platform"
	"praxis/internal/provider"
	"praxis/internal/skill"
	"praxis/internal/storage/sqlite"
	"praxis/internal/tools"
)

// InitReport 描述 praxis init 完成后的本地数据目录与核心模板路径。
type InitReport struct {
	DataRoot        string
	ConfigFile      string
	SecretsFile     string
	PrimaryAgentMD  string
	ProfileMarkdown string
}

// CheckStatus 表示 praxis doctor 单项诊断检查的结果等级（纯 ASCII 标记）。
type CheckStatus string

const (
	CheckPass CheckStatus = "PASS"
	CheckWarn CheckStatus = "WARN"
	CheckFail CheckStatus = "FAIL"
	CheckInfo CheckStatus = "INFO"
)

// CheckItem 表示 praxis doctor 输出的单条环境与配置自检结果。
type CheckItem struct {
	Name   string
	Status CheckStatus
	Detail string
}

// DoctorReport 汇总 praxis doctor 全量自检条目与总体通过状态。
type DoctorReport struct {
	DataRoot string
	Items    []CheckItem
}

// HasFailure 判断自检报告中是否存在任何阻塞级 FAIL 项。
func (r DoctorReport) HasFailure() bool {
	for _, item := range r.Items {
		if item.Status == CheckFail {
			return true
		}
	}
	return false
}

// StatusSummary 汇总 praxis status 只读探查得到的实例运行态、房间、定时与配置概览。
type StatusSummary struct {
	DataRoot        string
	Running         bool
	ConfigValid     bool
	ConfigError     string
	DefaultModel    string
	AgentsCount     int
	TelegramEnabled bool
	QQEnabled       bool
	MCPServersCount int
	RoomsCount      int
	GroupRoomsCount int
	EnabledJobs     int
	TotalJobs       int
	OwnerBound      bool
}

// InitWorkspace 执行 praxis init：解析唯一数据目录并以不覆写方式补齐默认模板与记忆子目录。
func InitWorkspace(ctx context.Context, dataDir string) (InitReport, error) {
	root, err := config.ResolveDataRoot(dataDir)
	if err != nil {
		return InitReport{}, err
	}
	if err := config.EnsureDefaults(ctx, root); err != nil {
		return InitReport{}, err
	}
	if err := memory.NewStore(root.MemoryDir).EnsureInitialized(); err != nil {
		return InitReport{}, err
	}
	return InitReport{
		DataRoot:        root.Root,
		ConfigFile:      root.ConfigFile,
		SecretsFile:     root.SecretsFile,
		PrimaryAgentMD:  filepath.Join(root.AgentsDir, core.AgentPrimaryID, "AGENT.md"),
		ProfileMarkdown: filepath.Join(root.MemoryDir, "profile.md"),
	}, nil
}

// RunDoctor 执行 praxis doctor：在不启动守护进程与外部连接的前提下全面校验目录、配置、模型、人设、技能与数据库。
func RunDoctor(ctx context.Context, dataDir string) DoctorReport {
	var report DoctorReport
	add := func(name string, status CheckStatus, detail string) {
		report.Items = append(report.Items, CheckItem{
			Name:   name,
			Status: status,
			Detail: detail,
		})
	}

	root, err := config.ResolveDataRoot(dataDir)
	if err != nil {
		add("data_root", CheckFail, err.Error())
		return report
	}
	report.DataRoot = root.Root

	if _, err := platform.LstatDir(root.Root); err != nil {
		add("data_root", CheckFail, fmt.Sprintf("%s not ready (run `praxis init`): %v", root.Root, err))
		return report
	}
	add("data_root", CheckPass, root.Root)

	// 检查单实例锁状态（即刻释放，不持有常驻锁）。
	if lock, lockErr := platform.AcquireInstanceLock(root.LockFile); lockErr != nil {
		if errors.Is(lockErr, platform.ErrInstanceAlreadyRunning) {
			add("instance_lock", CheckInfo, "another Praxis instance is currently running")
		} else {
			add("instance_lock", CheckWarn, fmt.Sprintf("unable to test lock file: %v", lockErr))
		}
	} else {
		_ = lock.Release()
		add("instance_lock", CheckPass, "no running instance lock conflict")
	}

	snap, loadErr := config.Load(ctx, root)
	if loadErr != nil {
		add("config", CheckFail, loadErr.Error())
	} else {
		add("config", CheckPass, fmt.Sprintf("loaded %s cleanly", root.ConfigFile))
		inspectLoadedSnapshot(snap, add)
	}

	db, dbErr := sqlite.Open(ctx, root.DatabaseFile)
	if dbErr != nil {
		add("sqlite", CheckFail, dbErr.Error())
	} else {
		rooms, rErr := db.ListRooms(ctx)
		scheds, sErr := db.ListSchedules(ctx)
		_ = db.Close()
		if rErr != nil || sErr != nil {
			add("sqlite", CheckFail, fmt.Sprintf("integrity read failed: rooms=%v schedules=%v", rErr, sErr))
		} else {
			add(
				"sqlite",
				CheckPass,
				fmt.Sprintf("%s ok (rooms=%d, schedules=%d)", root.DatabaseFile, len(rooms), len(scheds)),
			)
		}
	}

	return report
}

func inspectLoadedSnapshot(
	snap *config.Snapshot,
	add func(name string, status CheckStatus, detail string),
) {
	if _, err := platform.LstatDir(snap.WorkDir); err != nil {
		add("work_dir", CheckWarn, fmt.Sprintf("%s not accessible: %v", snap.WorkDir, err))
	} else {
		add("work_dir", CheckPass, snap.WorkDir)
	}

	models := snap.Catalog.List()
	if len(models) == 0 {
		add("models", CheckWarn, "no models configured yet; edit config.yaml and secrets.env")
	} else {
		defChoice := snap.Catalog.DefaultChoice()
		apiKey := snap.Catalog.ProviderAPIKey(defChoice.ProviderID)
		if apiKey == "" {
			add(
				"models",
				CheckWarn,
				fmt.Sprintf("%d model(s); default %s is missing API key", len(models), defChoice.Ref()),
			)
		} else {
			add("models", CheckPass, fmt.Sprintf("%d model(s); default %s ready", len(models), defChoice.Ref()))
		}
	}

	primary := snap.Agents.Primary()
	if primary.ID == "" {
		add("agents", CheckFail, "missing required primary agent (agents/primary/AGENT.md)")
	} else {
		var names []string
		for _, def := range snap.Agents.All() {
			names = append(names, def.ID)
		}
		add("agents", CheckPass, fmt.Sprintf("%d agent(s): %s", len(names), strings.Join(names, ", ")))
	}

	skillStore := skill.NewStore(snap.Root.Root, snap.Skills.TrustedWorkspaces)
	discovered := skillStore.Discover(core.AgentPrimaryID, snap.WorkDir)
	add(
		"skills",
		CheckPass,
		fmt.Sprintf(
			"%d skill(s) visible for primary (trusted workspaces=%d)",
			len(discovered),
			len(snap.Skills.TrustedWorkspaces),
		),
	)

	stickerStore := tools.NewStickerStore(snap.Root.StickersDir, provider.Proxy{}, nil)
	stickerTotal, stickerCats := stickerStore.Stats()
	if stickerTotal > 0 {
		add(
			"stickers",
			CheckPass,
			fmt.Sprintf("%d sticker(s) across %d categories in %s", stickerTotal, stickerCats, snap.Root.StickersDir),
		)
	} else {
		add(
			"stickers",
			CheckInfo,
			fmt.Sprintf("0 stickers in %s (text-only fallback)", snap.Root.StickersDir),
		)
	}

	if snap.HumanLike.Enabled {
		utilRef := snap.HumanLike.UtilityModel
		if utilRef == "" {
			utilRef = "defaultModel"
		}
		add(
			"humanlike",
			CheckPass,
			fmt.Sprintf(
				"enabled (delivery=%s, maxBubbles=%d, mood=%t, utility=%s)",
				snap.HumanLike.Delivery.Mode,
				snap.HumanLike.Delivery.MaxBubbles,
				snap.HumanLike.Mood.Enabled,
				utilRef,
			),
		)
	} else {
		add("humanlike", CheckInfo, "disabled")
	}

	if snap.Telegram.Enabled {
		ownerState := "owner via /bind"
		if snap.Telegram.OwnerUserID != "" {
			ownerState = "owner configured"
		}
		add(
			"telegram",
			CheckPass,
			fmt.Sprintf(
				"enabled (%s, allowed_groups=%d, max_bot_hops=%d)",
				ownerState,
				len(snap.Telegram.AllowedGroupIDs),
				snap.Telegram.GroupMaxBotHops,
			),
		)
	} else {
		add("telegram", CheckInfo, "disabled")
	}

	if snap.QQ.Enabled {
		mode := "prod"
		if snap.QQ.Sandbox {
			mode = "sandbox"
		}
		add("qq", CheckPass, fmt.Sprintf("enabled (single-bot, %s)", mode))
	} else {
		add("qq", CheckInfo, "disabled")
	}

	if !snap.Telegram.Enabled && !snap.QQ.Enabled {
		add("channels", CheckInfo, "no IM channel enabled (serve will fall back to local console)")
	}

	enabledMCP := 0
	for _, srv := range snap.MCP.Servers {
		if srv.Enabled {
			enabledMCP++
		}
	}
	add("mcp", CheckInfo, fmt.Sprintf("%d enabled / %d total MCP server(s)", enabledMCP, len(snap.MCP.Servers)))
}

// ReadStatus 执行 praxis status：只读探查实例锁、房间与定时任务计数及当前配置摘要。
func ReadStatus(ctx context.Context, dataDir string) (StatusSummary, error) {
	root, err := config.ResolveDataRoot(dataDir)
	if err != nil {
		return StatusSummary{}, err
	}
	summary := StatusSummary{
		DataRoot: root.Root,
	}

	if lock, lockErr := platform.AcquireInstanceLock(root.LockFile); lockErr != nil {
		if errors.Is(lockErr, platform.ErrInstanceAlreadyRunning) {
			summary.Running = true
		}
	} else {
		_ = lock.Release()
	}

	if snap, loadErr := config.Load(ctx, root); loadErr != nil {
		summary.ConfigError = loadErr.Error()
	} else {
		summary.ConfigValid = true
		if snap.Catalog != nil {
			summary.DefaultModel = snap.Catalog.DefaultChoice().Ref()
		}
		summary.AgentsCount = snap.Agents.Len()
		summary.TelegramEnabled = snap.Telegram.Enabled
		summary.QQEnabled = snap.QQ.Enabled
		summary.MCPServersCount = len(snap.MCP.Servers)
		if (snap.Telegram.Enabled && strings.TrimSpace(snap.Telegram.OwnerUserID) != "") ||
			(snap.QQ.Enabled && strings.TrimSpace(snap.QQ.OwnerOpenID) != "") {
			summary.OwnerBound = true
		}
	}

	if _, statErr := platform.LstatFile(root.DatabaseFile); statErr == nil {
		if db, dbErr := sqlite.Open(ctx, root.DatabaseFile); dbErr == nil {
			if rooms, err := db.ListRooms(ctx); err == nil {
				summary.RoomsCount = len(rooms)
				for _, r := range rooms {
					if r.Kind == core.RoomGroup {
						summary.GroupRoomsCount++
					}
				}
			}
			if scheds, err := db.ListSchedules(ctx); err == nil {
				summary.TotalJobs = len(scheds)
				for _, item := range scheds {
					if item.Enabled {
						summary.EnabledJobs++
					}
				}
			}
			if !summary.OwnerBound {
				for _, key := range []string{"tg_owner_id", "qq_owner_openid", "owner_openid"} {
					if val, ok, err := db.GetState(ctx, key); err == nil && ok && strings.TrimSpace(val) != "" {
						summary.OwnerBound = true
						break
					}
				}
			}
			_ = db.Close()
		}
	}

	return summary, nil
}
