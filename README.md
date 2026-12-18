# Praxis

**Praxis** 是面向个人的 **7x24 长驻在线 AI 伴侣与工作助手**。纯 Go 无 CGO 单文件常驻服务，可部署在个人电脑、NAS 或云服务器上，通过 **QQ 官方机器人**（WebSocket 长连接，无需公网 IP/域名）与你随时自然对话、长期记忆偏好与近况、按约定或适时主动发消息，并可受控操作宿主机文件、终端、联网抓取与只读子代理。

- 架构索引：[`.architecture/INDEX.md`](.architecture/INDEX.md)
- 目录映射：[`.architecture/directory.md`](.architecture/directory.md)

## 构建与检查

```sh
cd backend
go build -trimpath -ldflags="-s -w" -o bin/praxis.exe .
go vet ./...
```

交叉编译 Linux 服务器单文件（无 CGO）：

```sh
cd backend
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/praxis-linux-amd64 .
```

## 快速上手

1. **首次启动生成默认配置目录**（默认 `~/.praxis`，可用 `--data-dir` 覆写）：
   - 本地终端调试模式：`./bin/praxis chat`（或 `--console`）
   - 常驻服务模式：`./bin/praxis`（开启 QQ 通道后自动连接 QQ 官方网关）
2. **配置模型与密钥**：编辑 `~/.praxis/config/models.json` 与 `~/.praxis/config/auth.json`（支持 OpenAI Chat、OpenAI Responses 与 Anthropic 协议）。
3. **配置 QQ 官方机器人**：
   - 在 QQ 开放平台注册个人机器人，开通单聊权限，获取 `appId` 与 `clientSecret`；
   - 编辑 `~/.praxis/config/channels.json`（首次启动会自动生成模板）：
     ```json
     {
       "qq": {
         "enabled": true,
         "appId": "你的AppID",
         "clientSecret": "你的ClientSecret",
         "ownerOpenId": "",
         "stream": true,
         "markdown": true,
         "streamIntervalMs": 400,
         "debounceMs": 1200
       }
     }
     ```
   - 主动关怀、免打扰时段、默认工作目录与审批模式位于 `~/.praxis/config/settings.json`：
     ```json
     {
       "approvalMode": "ask",
       "workDir": "",
       "proxyMode": "environment",
       "proactive": {
         "timezone": "Asia/Shanghai",
         "heartbeat": {
           "enabled": true,
           "intervalMinutes": 60,
           "minIdleMinutes": 180,
           "quietHours": "23:00-08:30",
           "maxPerDay": 3
         }
       }
     }
     ```
   - 首次启动若未填 `ownerOpenId`，终端日志会打印 6 位一次性配对码；在 QQ 单聊中向机器人发送 `/bind <配对码>` 即可永久绑定你为唯一主人。
4. **自定义人设与长期记忆**：
   - 人设提示词：`~/.praxis/config/agents/primary/AGENT.md`
   - 核心个人档案：`~/.praxis/memory/profile.md`（人类可读、可随时手改，助手也会主动更新）
   - 专题笔记：`~/.praxis/memory/notes/*.md`

## 常用聊天指令

- `/stop`：中止当前正在执行的任务
- `/new`：开启新对话段（长期记忆保持不变）
- `/cd [路径]`：查看或切换当前工作目录
- `/model [provider/model [推理档位]]`：查看或切换模型
- `/mode [ask|auto|bypass]`：查看或切换高危工具审批模式（待审批时直接回 `同意` / `拒绝`）
- `/compact [关注点]`：手动压缩上下文
- `/schedules`：查看所有定时提醒与周期任务
- `/status`：查看在线状态、模型、目录与统计
- `/help`：显示全部指令
