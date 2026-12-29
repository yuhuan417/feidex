# Agent Team Design

状态: Draft (待审定)
更新日期: 2026-12-29

本文定义 Feidex 在同一进程多 `[[frontend]]` 架构下实现 Agent Team 的总体架构、领域模型、交互契约、Lead 工具面、终态验收回推以及三级审批漏斗方案。工程分层与仓库约定以 [DEVELOPER.md](../DEVELOPER.md) 和 [架构与开发](architecture.md) 为准；Codex 协议状态机边界仍以 [Codex App Server 状态机审计](codex-app-server-state-machine-audit.md) 为权威契约。

## 1. 背景、目标与非目标

### 1.1 首发场景与通用目标

首发场景非常具体：在同一个 Feidex 进程内配置多个 `[[frontend]]`，**用 `agy` 当 Lead 指挥 `dsh` 当 Worker 干活并验收**，以此显著节约 `agy` 的高成本额度，同时让人类在飞书群里实时看见分工、执行过程、审批决策和验收结果。

虽然首发组合是 `agy -> dsh`，但架构必须保持**完全后端无关**：

- `agy`、`codex`、`claude`、`dsh` 均可互换担任 Lead 或 Worker（例如后续切换为 `codex` 当 Lead、`claude` 当 Worker，或一个 Lead 指挥多个 Worker）。
- 支持飞书群内**显式组队**（命令 + `/menu` 卡片双入口），未组队的群保持现有独立多 Bot 行为。
- **Worker 过程全可见**：Worker 接单后使用自己的飞书 Bot 身份发锚点卡，完整复用现有 Quiet Mode（`工作中` 进度卡 / `verbose` 过程卡）以及人类直接回复卡片 steer 的能力。
- **三级审批漏斗**：成员的常规操作审批与实现细节提问默认由 Lead 代理决策（并通过任务级白名单尽量 0 Token 放行），高危红线强制直达人类，拿不准或超时自动升级飞书群审批卡。

### 1.2 双平面解耦原则

Feidex 的 Agent Team 严格区分两个平面，**Agent 之间绝不通过飞书消息通信**：

- **人类展示与介入平面（Feishu Group）**：承担显式组队管理、进度投影、透明审计、人类随时插话/纠偏/急停以及高危/升级审批兜底。
- **Agent 协作与状态平面（Feidex TeamHub）**：承担成员注册表、任务状态机、异步派单队列、终态验收包组装、审批路由与审计日志。

不依赖飞书群消息做 Bot-to-Bot 通信的硬约束包括：

1. 飞书 `im.message.receive_v1` 不会将 Bot 发送的消息推送给同群其他 Bot，天然无法驱动 Bot-to-Bot 协作闭环。
2. 飞书出站消息存在严格限频（见 [message_rate_limit.go](../internal/feishu/message_rate_limit.go)：create `5 QPS`、patch `4 QPS`、announcement `2 QPS`，超限会被 `230020` 拒绝）。
3. 群聊消息缺少 CAS 乐观锁、事件游标、结构化载荷和单次消费语义，并发协作极易乱序或重复执行。
4. 高频内部交接会迅速刷屏，污染人类观察进度的界面。

### 1.3 外部参考取舍

方案综合了 Raft（`raft.build` / `botiverse/raft-source`）与 DeepSeek Harness（`dsh-agent-team`）的工程经验，并结合 Feidex 轻量单二进制特性做减法：

| 参考来源 | 吸收的设计 | 不照搬的部分 |
| --- | --- | --- |
| **Raft**（多 Runtime Peer 协作） | 每个 Agent 独立身份/Runtime/工作区、本地 scoped proxy + 统一工具面驱动异构后端、Freshness Hold（Phase 3 可选）、Agent Draft Human Commit（高危/升级交由人类拍板） | 不引入 Postgres / Redis / RisingWave / 对象存储等重型外部基础设施 |
| **DeepSeek Harness**（`dsh-agent-team`） | 任务板 `revision` CAS 乐观锁、预留 `blockedBy` DAG 环检测、advisory `writeScopes` 思路、KV-cache 友好（任务状态不硬拼进常驻 System Prompt）、任务状态变更不自动唤醒 idle agent | 不绑死在单进程同 backend 的父子 subagent 树，也不强迫所有 Worker 依赖模型自觉调用“汇报工具” |

Feidex 的关键本土化取舍：

- **Worker 侧零改造、必达汇报**：利用 [FinishTurn](../internal/application/turn/service.go) 作为四后端统一终态汇聚点，自动组装验收包回推给 Lead，避免便宜模型漏调回报工具，也无需修改 [plugins/dsh-feidex-bridge/index.mjs](../plugins/dsh-feidex-bridge/index.mjs)。
- **单 Worker 默认共享群内同一工作区**：首发 `agy -> dsh` 模式下，两者绑定群内同一个本地 workspace 目录，派单期间由任务门禁避免并发修改；Lead 验收时可直接读取本地 `git diff`，省去 worktree 同步开销。

### 1.4 非目标

- v1 不实现跨机器分布式 Hub 服务（但通过 `TeamHub` 抽象端口为 Phase 3 的 `feidex hub serve` 预留无缝替换空间）。
- v1 不做自动 Git merge / 冲突解决。
- 不打破 `frontend` 运行时隔离边界，不改变 `session = frontend_id + chat_id` 的 `SessionKey` 生成规则。
- 不破坏 Codex `SM-01`~`SM-26` 状态机，不引入跳过 `turn/completed` 或 `serverRequest/resolved` 的捷径。
- 不替代后端原生 subagent（单后端、单仓库内的短生命周期并行探索仍可使用各自原生 subagent；两者正交并可嵌套）。

## 2. 总体架构与包分层落点

### 2.1 双平面架构

```text
                ┌────────────────────────────────────────────────────────┐
                │          飞书群（人类展示 / 透明审计 / 干预控制面）         │
                │  · /team 与 /menu 显式组队、换 Lead、调审批策略、暂停/解散 │
                │  · Lead 汇报/决策卡  +  Worker 接单锚点/工作中进度/审批卡  │
                │  · 人类随时 @Bot 对话、回复卡片 steer、/stop、拍板红线审批 │
                └────────────▲──────────────────────────────┬────────────┘
                             │ 进度投影/审计摘要/人类审批卡    │ 消息/卡片回调
          ┌──────────────────┴──────┐              ┌────────▼──────────────────┐
          │ Frontend A (Lead, 如agy)│              │ Frontend B (Worker, 如dsh)│
          │ SessionActor(A, chatID) │              │ SessionActor(B, chatID)   │
          │ MCP / CLI 工具调用       │              │ 接单锚点 -> 标准队列执行    │
          └──────▲────────────┬─────┘              └──────▲─────────────┬──────┘
                 │ 验收包/审批 │ TeamLocalAPI              │ 派单/审批结果 │ FinishTurn 截获
          ┌──────┴────────────▼───────────────────────────┴─────────────▼──────┐
          │              Feidex TeamHub（同进程共享 · 逻辑群作用域）               │
          │  · FrontendRegistry（在线 frontend、实时后端、DisplayName、GroupPrimary）│
          │  · Task Store（revision CAS、轮次上限、预留 DAG、审计日志）            │
          │  · Approval Router（Level 0 规则 -> Level 1 Lead -> Level 2 人类兜底）│
          │  · Persistence: <data_dir>/teams/<chat_id>.json + outputs/*.md     │
          │  · Local API:   <data_dir>/team.sock (0600) + mcpbridge (/mcp)     │
          └────────────────────────────────────────────────────────────────────┘
```

### 2.2 包分层落点

以下落点严格遵循 [DEVELOPER.md](../DEVELOPER.md) 与 [architecture_test.go](../internal/architecture/architecture_test.go) 的依赖方向守卫：

| 路径 | 职责 | 约束 |
| --- | --- | --- |
| `internal/domain/team/` | 纯领域模型与不变量：`Team`、`Member`、`Task`、`ApprovalRule`、`ApprovalAuditEntry`、CAS/状态机转移校验、DAG 环检测、Level 0 红线判定纯函数 | 仅依赖标准库与 `internal/domain/*`；不得导入 adapter、runtime、state、config、feishu 或 RPC 包 |
| `internal/application/team/` | 用例编排：组队/加减人/换 Lead/暂停/解散、派单、终态精简验收包组装、三级审批漏斗调度、Lead 上下文版本管理 | 仅依赖 domain 与 consumer-owned ports；不得持有 SDK、wire DTO 或 `*App` |
| `internal/adapter/teamhub/` | 同进程 `LocalHub` 实现、`<data_dir>/teams/` 原子持久化、`<data_dir>/team.sock`（权限 `0600`）本地 API 服务端与客户端、`git status/diff --stat` 客观证据采集 | 隔离本地文件 I/O、socket transport 和 git 子进程；不持有飞书 SDK 逻辑 |
| `internal/adapter/feishu/mcpbridge/` | 复用现有 [mcpbridge/service.go](../internal/adapter/feishu/mcpbridge/service.go) 的本地 HTTP MCP Server，按 `?session_key=` 作用域暴露 `team_*` 工具 | 与 `feidex team` CLI 共用同一 `TeamLocalAPI`；不复制业务策略 |
| `internal/adapter/feishu/teamcmd/` | `/team` 命令解析与 `menuutil.PageCard` 卡片渲染 | 遵守菜单通用 UI 契约、`feishu.MenuBackButtonText` 末位与快速 callback ack |
| `internal/runtime/team/` | `FrontendOwner` 持有的 Team 订阅器、跨 Frontend 唤醒投递桥接、审批超时定时器与 shutdown 清理 | 经由目标 Frontend 的 `SessionActors` 投递工作，不绕过 actor 改状态 |
| `internal/composition/app.go` | 在 `NewService` 中构造进程级共享 `LocalHub` 与 `FrontendRegistry`，注入每个 `FrontendScope` | 唯一生产组合根；各 Frontend 仍独立拥有自己的 `FrontendOwner` 和 backend runtime |
| `cmd/feidex/team.go` | `feidex team <roster\|dispatch\|status\|complete\|cancel\|approval>` 轻量 CLI 入口 | 无业务逻辑，只通过 `<data_dir>/team.sock` 调用 `TeamLocalAPI` |

现有文件需做的小范围接缝修改：

- [internal/domain/submission/submission.go](../internal/domain/submission/submission.go)：增加 Team 元数据字段（不参与 `SessionKey`）。
- [internal/domain/routing/group_message.go](../internal/domain/routing/group_message.go)：增加多 `@` `/team start` 确定性单一受理者规则。
- [internal/application/features/data.go](../internal/application/features/data.go)：声明 `/team` 群聊菜单节点、命令与唯一 action names。
- [internal/application/turn/stream.go](../internal/application/turn/stream.go) 与 [internal/adapter/feishu/turnstream/service.go](../internal/adapter/feishu/turnstream/service.go)：保留 `DeliveredFinalText`。
- [internal/application/turn/service.go](../internal/application/turn/service.go)：`FinishTurn` 增加 `Team.ObserveTurnCompleted` 窄端口回调。
- [internal/application/interaction/delivery.go](../internal/application/interaction/delivery.go)：支持 mediated delivery（先落盘 `pending`，升级 Level 2 时对同一请求补发飞书卡）。
- [internal/feishuapp/group_primary.go](../internal/feishuapp/group_primary.go) 与 [internal/feishuapp/group_announcement.go](../internal/feishuapp/group_announcement.go)：离群清理联动与群公告可选状态摘要。
- [internal/runtime/frontend_owner.go](../internal/runtime/frontend_owner.go)：挂载 Team runtime bridge 并在 `Shutdown` 时清理。

## 3. 领域模型与持久化 Schema

### 3.1 核心领域结构体

以下结构体定义位于 `internal/domain/team/`（以 Go 语义展示，区分持久化字段与运行期派生信息）：

```go
type TeamState string

const (
	TeamStateActive    TeamState = "active"
	TeamStatePaused    TeamState = "paused"
	TeamStateDisbanded TeamState = "disbanded"
)

type MemberRole string

const (
	RoleLead   MemberRole = "lead"
	RoleWorker MemberRole = "worker"
)

type ApprovalPolicy string

const (
	ApprovalPolicyLead  ApprovalPolicy = "lead"  // 默认：三级审批漏斗
	ApprovalPolicyHuman ApprovalPolicy = "human" // 全部审批直发飞书群由人类批
)

type Team struct {
	ChatID                 string         `json:"chat_id"`
	State                  TeamState      `json:"state"`
	LeadFrontendID         string         `json:"lead_frontend_id"`
	Members                []Member       `json:"members"`
	ApprovalPolicy         ApprovalPolicy `json:"approval_policy"`
	MaxRounds              int            `json:"max_rounds"`                // 默认 3
	LeadApprovalTimeoutSec int            `json:"lead_approval_timeout_sec"` // 默认 90
	ConfigVersion          uint64         `json:"config_version"`            // 每次成员/角色/策略变更单调递增
	NextTaskSeq            uint64         `json:"next_task_seq"`             // 分配 T-1, T-2...
	CreatedAt              int64          `json:"created_at"`
	UpdatedAt              int64          `json:"updated_at"`
}

type Member struct {
	FrontendID   string     `json:"frontend_id"`
	Handle       string     `json:"handle"`        // 群内稳定短名，唯一（如 agy、dsh）
	BotOpenID    string     `json:"bot_open_id"`
	DisplayName  string     `json:"display_name"`
	Role         MemberRole `json:"role"`
	Description  string     `json:"description,omitempty"` // 职责域说明
	WorkspaceID  string     `json:"workspace_id"`
	WorkspaceCwd string     `json:"workspace_cwd"`
	JoinedAt     int64      `json:"joined_at"`

	// Backend 不作为权威静态值落盘，读取视图时从 FrontendRegistry 实时填充
	Backend string `json:"-"`
}
```

任务与审批审计模型：

```go
type TaskStatus string

const (
	TaskPending          TaskStatus = "pending"
	TaskRunning          TaskStatus = "running"
	TaskAwaitingReview   TaskStatus = "awaiting_review"
	TaskCompleted        TaskStatus = "completed"
	TaskFailed           TaskStatus = "failed"
	TaskCancelledByLead  TaskStatus = "cancelled_by_lead"
	TaskCancelledByHuman TaskStatus = "cancelled_by_human"
	TaskPausedRoundLimit TaskStatus = "paused_round_limit"
)

type Task struct {
	ID                 string            `json:"id"`       // T-1, T-2...
	Revision           uint64            `json:"revision"` // CAS 乐观锁，每次写操作 +1
	ChatID             string            `json:"chat_id"`
	Title              string            `json:"title"`
	Instruction        string            `json:"instruction"`
	AcceptanceCriteria string            `json:"acceptance_criteria,omitempty"`
	CreatorFrontendID  string            `json:"creator_frontend_id"`
	AssigneeFrontendID string            `json:"assignee_frontend_id"`
	Status             TaskStatus        `json:"status"`
	Round              int               `json:"round"`
	MaxRounds          int               `json:"max_rounds"`
	BaseGitHead        string            `json:"base_git_head,omitempty"`
	FreshSession       bool              `json:"fresh_session,omitempty"`
	PreapprovedScopes  []string          `json:"preapproved_scopes,omitempty"`
	DynamicRules       []ApprovalRule    `json:"dynamic_rules,omitempty"` // 仅当前 Task 有效
	BlockedBy          []string          `json:"blocked_by,omitempty"`    // 预留 DAG，带环检测
	WorkerSessionKey   string            `json:"worker_session_key,omitempty"`
	WorkerSubmissionID string            `json:"worker_submission_id,omitempty"`
	WorkerAnchorMsgID  string            `json:"worker_anchor_msg_id,omitempty"`
	LastResult         *TaskResult       `json:"last_result,omitempty"`
	History            []TaskRoundRecord `json:"history,omitempty"`
	CreatedAt          int64             `json:"created_at"`
	UpdatedAt          int64             `json:"updated_at"`
}

type TaskResult struct {
	Round          int        `json:"round"`
	Status         TaskStatus `json:"status"`
	DurationSec    int64      `json:"duration_sec"`
	Summary        string     `json:"summary"`          // 截断后 <= 4000 字符
	FullOutputPath string     `json:"full_output_path"` // <data_dir>/teams/<chat_id>/outputs/<task_id>-r<n>.md
	SameWorkspace  bool       `json:"same_workspace"`
	GitStatusShort string     `json:"git_status_short,omitempty"`
	GitDiffStat    string     `json:"git_diff_stat,omitempty"`
	LastError      string     `json:"last_error,omitempty"`
}

type TaskRoundRecord struct {
	Round       int        `json:"round"`
	Instruction string     `json:"instruction"`
	Status      TaskStatus `json:"status"`
	Summary     string     `json:"summary,omitempty"`
	StartedAt   int64      `json:"started_at"`
	FinishedAt  int64      `json:"finished_at"`
}

type ApprovalRule struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`           // command | file
	Scope         string `json:"scope"`          // workspace_read | workspace_edit | run_tests | command_prefix
	Pattern       string `json:"pattern"`        // 例如 "go test" 或 workspace 内相对前缀
	AddedByActor  string `json:"added_by_actor"` // lead:<handle>
	AddedAt       int64  `json:"added_at"`
}

type ApprovalTier string

const (
	TierLevel0Auto  ApprovalTier = "level0_auto"
	TierLevel1Lead  ApprovalTier = "level1_lead"
	TierLevel2Human ApprovalTier = "level2_human"
)

type ApprovalAuditEntry struct {
	RequestID        string       `json:"request_id"`
	TaskID           string       `json:"task_id"`
	WorkerFrontendID string       `json:"worker_frontend_id"`
	Kind             string       `json:"kind"`
	Summary          string       `json:"summary"`
	Tier             ApprovalTier `json:"tier"`
	Decision         string       `json:"decision"` // allow_once | allow_for_task | deny | escalate | answered | timeout_escalated
	Actor            string       `json:"actor"`    // rule:<id> | lead:<handle> | human:<user_id>
	Reason           string       `json:"reason,omitempty"`
	DecidedAt        int64        `json:"decided_at"`
}
```

运行期非持久化字段（仅驻留在 `TeamHub` / `FrontendOwner` 内存）：

- Lead 上下文注入追踪：`map[leadSessionKey]injectedContextState{ConfigVersion, LastInjectedTurnSeq}`（用于避免重复注入保护 KV Cache）。
- 待决策 Level 1 审批定时器及回调通道（以 `PendingRequest.ID` 为键）。
- 各成员实时忙闲态（从目标 Frontend 的 `Session` 与 `Submission` 状态实时查询）。
- 作用域签发凭证：`team.sock` 使用的 opaque scope token 映射（`token -> (chat_id, frontend_id, session_key)`），进程重启后按会话重新签发。

### 3.2 持久化策略

- **按群独立存盘**：每个群独立保存为 `<data_dir>/teams/<chat_id>.json`（包含 `Team`、`Tasks` 和最近有界窗口的 `ApprovalAudit`），**绝不塞入现有单文件 `state.json`**，避免多群/单 frontend 状态耦合与写入放大。
- **完整输出落盘**：每轮 Worker 最终文本完整写入 `<data_dir>/teams/<chat_id>/outputs/<task_id>-r<n>.md`，回推给 Lead 的 `TaskResult.Summary` 截断至 `<= 4000` 字符并附带该文件路径。
- **原子写入与并发控制**：`LocalHub` 按 `chat_id` 持有互斥锁；写入采用同目录临时文件 + `fsync` + `atomic rename`。
- **重启保守恢复**：进程重启后恢复队伍配置、成员、审批策略与任务历史；对于重启前处于 `running` 的任务，启动时统一标记为待对账/中断（`failed` 或 `paused_round_limit` 状态并记录 `LastError = "process restarted while task was running"`），**绝不自动幽灵重派**，由人类或 Lead 显式决定是否继续。

### 3.3 `Submission` 最小元数据扩展

在 [internal/domain/submission/submission.go](../internal/domain/submission/submission.go) 中为 `Submission` 增加 4 个可选元数据字段：

```go
TeamTaskID           string `json:"team_task_id,omitempty"`
TeamChatID           string `json:"team_chat_id,omitempty"`
TeamRound            int    `json:"team_round,omitempty"`
TeamSenderFrontendID string `json:"team_sender_frontend_id,omitempty"`
```

硬约束：这些字段**仅用于派单归属、锚点渲染、审批漏斗判断和 `FinishTurn` 终态回调**，绝不参与 `SessionKey` 生成（`SessionKey` 保持 `feishu:frontend:<frontend_id>:chat:<chat_id>`）。

## 4. 显式组队交互、群路由防重复规则与菜单契约

### 4.1 `/team` 命令表

所有 `/team` 命令**仅群聊可用**，单聊调用时返回明确提示“团队协作仅支持在群聊中使用”。

| 命令 | 作用域与受理者 | 语义 |
| --- | --- | --- |
| `/team` | 无 `@`，Primary 受理 | 打开团队管理卡片（未组队显示“组建团队”引导；已组队显示队伍、任务板与控制按钮） |
| `/team start @Lead @Worker1 [@Worker2 ...]` | 多 `@`，仅首位 `@`（Lead）受理 | 显式组队：第一个 `@` 为 Lead，其余为 Worker；校验所有成员均在本群绑定工作区后同步 `GroupPrimary` |
| `/team add @Bot [职责说明]` | 单 `@`，被 `@` 的 Bot 受理 | 将 Bot 作为 Worker 加入当前群团队 |
| `/team remove @Bot` | 单 `@`，被 `@` 的 Bot 受理 | 从团队移出 Worker；若其有 `running` 任务，先取消其未决请求再中断任务（Lead 不可直接 remove，需先换 Lead 或解散） |
| `/team role @Bot lead\|worker [职责说明]` | 单 `@`，被 `@` 的 Bot 受理 | 修改成员职责说明或切换 Lead；**切换 Lead 为 idle-only**：存在 `running` 的 Team 任务时拒绝 |
| `/team approval lead\|human` | 无 `@`，Primary（Lead）受理 | 切换本群审批策略：`lead`（默认三级漏斗）或 `human`（全人工审批） |
| `/team rounds <N>` | 无 `@`，Primary（Lead）受理 | 设置新任务默认最大验收轮次 `MaxRounds`（合法范围如 `1..10`） |
| `/team pause` / `/team resume` | 无 `@`，Primary（Lead）受理 | 暂停/恢复自动派单、终态回推与 Lead 代理审批（暂停期间已跑 turn 结束不再触发自动循环） |
| `/team disband` | 无 `@`，Primary（Lead）受理 | 解散本群团队，所有 Bot 恢复独立多 Bot 模式；保留各自工作区与会话历史 |
| `/team status` | 无 `@`，Primary（Lead）受理 | 展示成员、实时后端、工作区、审批策略、活跃任务与轮次 |

### 4.2 群消息路由防重复回复规则

现有 [internal/domain/routing/group_message.go](../internal/domain/routing/group_message.go) 的 `AcceptGroupMessage` 在命中 `MentionedSelf == true` 时会返回 `true`。对于多 `@` 命令（如 `/team start @AGY @DSH`），所有被 `@` 的 Bot 都会各自收到飞书消息事件，若不收敛就会导致重复执行、重复建队、在群里回两张卡片。

参照 `@Bot /primary on` 的现有确定性策略，在 `internal/domain/routing/group_message.go` 中为 `/team start` 增加精确路由判定：

1. **多 `@` 命令 `/team start @Lead @Worker...`**：
   - 当文本识别为 `/team start` 且 `len(MentionedOpenIDs) >= 2` 时，**仅 `strings.TrimSpace(MentionedOpenIDs[0]) == strings.TrimSpace(selfOpenID)` 的本地 Frontend 受理执行并回卡**。
   - 其余被 `@` 的同进程 Frontend 在 `DeliverGroupMessage` / `AcceptGroupMessage` 阶段直接返回 `false` 静默忽略。
   - 若首位 `@` 不是有效 Bot（或未匹配到任何本地已在线 Frontend），提示错误并拒绝组队；`start` 本身通过 `LocalHub` 解析全部被 `@` 的同进程成员并原子写入团队配置。
2. **单 `@` 命令（`/team add` / `/team remove` / `/team role`）**：沿用现有 `AcceptGroupMessage`，由被 `@` 的 Bot 受理并操作共享 `LocalHub`。
3. **无 `@` 命令（`/team` / `/team status` / `/team pause` / `/team resume` / `/team disband` / `/team approval` / `/team rounds`）**：由当前群 `GroupPrimary`（组队后即 Lead）受理。

### 4.3 `/menu` 菜单集成与 UI 契约

在 [internal/application/features/data.go](../internal/application/features/data.go) 中注册群聊专属能力节点：

- **节点声明**：`menu.team`（父节点 `menu.tools`），展示文案「团队协作」，对应命令 `/team`。
- **作用域说明（遵循 [DEVELOPER.md](../DEVELOPER.md) 与 `menu_render_parity_test.go` 要求）**：为严格保持 `menu.root` / `menu.tools` 在单聊与群聊中的渲染结构一致，入口在两类会话均可见；群聊打开显示组队/管理页，单聊（`p2p`）打开显示“团队协作仅支持在群聊中使用”的说明页（均带合法面包屑与末位 `返回上一级`）。
- **渲染与导航契约**：
  - 所有 `/team` 管理卡、组队选择卡、任务详情卡均通过 `menuutil.PageCard` 渲染，带面包屑并保证 `feishu.MenuBackButtonText`（`返回上一级`）为最后一个交互元素（代码严禁硬编码“返回”字面量）。
  - 因为同进程共享 `FrontendRegistry`，`/team` 卡片可直接列出本群已在线的本地 Bot（显示名 + 实时后端 + 本群工作区状态），提供选 Lead、勾选 Worker、切换审批策略、调整轮次上限、暂停/恢复、解散、以及超轮次任务的「追加 2 轮 / 终止」按钮。
  - 每个按钮对应的 action name 全局唯一，并严格遵守 **快速 callback ack -> 异步执行 -> card patch**；不得在回调里同步执行中断 turn 或等待 git/IO 操作。
  - 所有菜单可达能力均对应 4.1 中的 `/team` slash 命令入口，确保通过 `menu_graph_guard_test.go` 与 `features/registry_test.go` 守卫。

### 4.4 前置校验与生命周期联动

1. **Workspace 强校验**：组队或加人时，逐个检查目标 Bot 在该群是否已有 `status == "active"` 的 `AgentBinding` workspace。若有成员未绑定，直接拒绝并列出待操作提示（例如 `@DSH /workspace`），**绝不静默回退到 `BotProfile`**。
2. **Primary 自动对齐**：`/team start` 成功或 `/team role @Bot lead` 切换 Lead 后，通过同进程共享 `LocalHub` 协调各 Frontend 更新各自独立的 `GroupPrimary` 记录：新 Lead 设为 `enabled=true`，同群其他本地 Frontend 设为 `enabled=false`（语义等价于人类发送 `@Lead /primary on`）。
3. **成员离群 / 群解散清理**：挂接现有 [handleBotGroupRemoved](../internal/feishuapp/group_primary.go)：
   - Worker 离群或群解散：自动从队伍移出；若该 Worker 有 `running` 任务，按 `cancelled_by_human` / `failed` 收口并清理未决交互。
   - Lead 离群：自动将团队置为 `paused`，停止自动派单/回调/代理审批，并在群内保留提示（待重新指定 Lead 或解散；若群已解散则直接归档/清理团队运行态）。
4. **群公告状态区联动**：复用 [internal/feishuapp/group_announcement.go](../internal/feishuapp/group_announcement.go) 的公共区域（`group_common`），当群内存在活跃或暂停的 Team 时，可选追加一行摘要（例如 `Team: active | Lead: @AGY | Workers: @DSH | Tasks: 1 running`），无需额外飞书权限。

## 5. Lead 工具面、四后端兼容矩阵与实测探针结论

### 5.1 本机 `agy 1.6.4` 实测结论（2026-12-29，Phase 0 完成）

通过本机 `/home/yuhuan/.local/bin/agy`（`1.6.4`）执行 `agy acp --stdio --dangerously-skip-permissions`（`process_per_session = false`），对接完全模拟 [mcpbridge/service.go](../internal/adapter/feishu/mcpbridge/service.go) 行为的本地 HTTP MCP Server 完成实测确认：

- `initialize` 响应包含：
  - `agentCapabilities.mcpCapabilities.http = true`（`mcp_capabilities.http = true`）
  - `agentCapabilities.sessionCapabilities.fork = {}`
  - `_meta.antigravity.systemPrompt.append = true`
- `session/new` 成功接受标准 ACP HTTP MCP Server 配置并返回 `sessionId`：

```json
{
  "type": "http",
  "name": "feidex-team",
  "url": "http://127.0.0.1:<port>/mcp?session_key=<url_escaped_session_key>",
  "headers": [
    {"name": "Authorization", "value": "Bearer <token>"}
  ]
}
```

- **完整端到端 HTTP MCP 链路已打通**：`agy 1.6.4` 首次连接先发 `server/discover`（`id: 1`），在收到 JSON-RPC `-32601 method not found` 后优雅降级，顺序执行 `initialize`（接受 `protocolVersion: "2025-03-26"`，不强依赖 `Mcp-Session-Id`）→ `notifications/initialized` → `tools/list` → `tools/call`。`Authorization: Bearer <token>` 与 `?session_key=<key>` 查询参数在 `tools/list` 和 `tools/call` 全程透传。
- **多群共用单 `agy` 进程严格按 session 隔离**：在同一 `agy acp --stdio` 进程内并发创建 `sidA`（`?session_key=chatA`、`Bearer tokA`、`probe_chat_a`、`_meta.antigravity.systemPrompt.append` 注入 `ALPHA-77`）和 `sidB`（`?session_key=chatB`、`Bearer tokB`、`probe_chat_b`、注入 `BETA-99`），实测返回：
  - `sidA`: `TOOL=PONG path=/mcp?session_key=chatA auth=Bearer tokA note=fromA TAG=ALPHA-77`
  - `sidB`: `TOOL=PONG path=/mcp?session_key=chatB auth=Bearer tokB note=fromB TAG=BETA-99`
  结论：**`mcpServers` 与 `_meta.antigravity.systemPrompt.append` 均为严格 session 级隔离**，在 `process_per_session = false` 下不会跨群串扰。
- **动态 MCP 刷新路径已验证**：同一进程内 `session/close(sidA)` 后立即 `session/resume(sidA, mcpServers=新 URL)`，成功立即重新触发 `initialize` → `notifications/initialized` → `tools/list`，可作为已打开 AGY 会话在空闲边界响应 `/team start` / `/team disband` 刷新工具列表的无损路径。
- **`mcpbridge` 通知兼容已修补**：实测 `agy 1.6.4` 在 turn 期间会向 HTTP MCP 端点发送 `notifications/roots/list_changed`（`id` 为 `null` 或缺省的 JSON-RPC notification）。[mcpbridge/service.go](../internal/adapter/feishu/mcpbridge/service.go) 已扩展为对所有 `notifications/*` 及无有效非 null `id` 的 JSON-RPC 通知统一返回 `202 Accepted` 空响应体，带有效非 null `id` 的未知请求（如 `server/discover`）仍返回 `-32601 method not found`。

关键架构意义：Feidex 当前 [internal/runtime/agy/service.go](../internal/runtime/agy/service.go) 默认 `process_per_session = false`（多群共享同一个 `agy acp` 进程）。把 `session_key` 放在 `session/new` / `session/resume` 传入的 HTTP MCP URL 查询参数里，即可让同一个 `agy` 进程里的不同群会话天然绑定到各自正确的 Team 上下文，避免进程级环境变量串群。

### 5.2 四后端兼容矩阵

| 后端 | 作为 Worker | 作为 Lead（工具接入） | 上下文引导方式 | 备注 |
| --- | --- | --- | --- | --- |
| **AGY** | 100% 统一走 `SessionActors -> SubmissionQueueService -> FinishTurn` | **HTTP MCP 优先**（`mcpServers` 传入 `feidex-team`）+ CLI 保底 | `systemPrompt.append`（已验证 session 级隔离）或首轮/版本变更 prompt 前缀块 | Phase 0 已实测打通 `agy 1.6.4` 真实 HTTP MCP `tools/list`、`tools/call`、双会话隔离及 `session/close + session/resume` 重挂刷新 |
| **Codex** | 同上 | **HTTP MCP 优先**（复用现有 [mcpbridge/service.go](../internal/adapter/feishu/mcpbridge/service.go) 通道）+ CLI 保底 | 首轮/版本变更 prompt 前缀块 | Codex 已原生接入 `feidex-send` HTTP MCP |
| **Claude** | 同上 | **HTTP MCP 优先**（复用现有 `WithMCPConfigPath` 注入）+ CLI 保底 | 首轮/版本变更 prompt 前缀块（或 `system_prompt`） | Claude 已原生接入 `feidex-send` HTTP MCP |
| **DSH** | 同上（**零插件改动**） | **`feidex team` CLI 保底** | 首轮/版本变更 prompt 前缀块 | `dsh web` 为外部共享进程，不改其环境变量和 [plugins/dsh-feidex-bridge/index.mjs](../plugins/dsh-feidex-bridge/index.mjs) |

### 5.3 双适配共享底座：`TeamLocalAPI`

`LocalHub` 同时暴露一个本地 Unix Domain Socket `<data_dir>/team.sock`（权限 `0600`），提供结构化的内部 JSON/HTTP API，并按 `(chat_id, frontend_id, session_key)` 签发 opaque scope token：

- **Token 最小权限**：token 仅授权访问所属群和对应角色允许的操作（例如 Worker token 无权调用 `team_dispatch` 或 `team_approval_decide`），**绝不暴露飞书 `app_secret`**。
- **MCP 适配面**（`internal/adapter/feishu/mcpbridge/`）：为 `feidex-send`（或并列 `feidex-team`）注册 6 个工具，底层直接调用 `TeamLocalAPI`；当会话所在群不是活跃 Team 或当前 Frontend 不是 Lead 时，返回明确的不可用提示或仅暴露只读视图。
- **CLI 适配面**（`cmd/feidex/team.go`）：`feidex team --scope <opaque_token> <subcommand> [flags]` 连接 `<data_dir>/team.sock`，输出紧凑 JSON/文本供任意具备 shell 工具的后端调用。若 `FEIDEX_TEAM_SOCKET` / `FEIDEX_TEAM_TOKEN` 存在（非共享进程后端可按会话注入），支持省略 `--scope`；对于共享进程的 DSH，直接在 Lead 引导块中给出当前会话的 `feidex team --scope <opaque_token> ...` 调用模板。

### 5.4 六个统一工具 / 子命令契约

| 工具名（MCP） | CLI 子命令 | 关键参数 | 返回值与语义 |
| --- | --- | --- | --- |
| `team_roster` | `roster` | 无 | 返回本群 `team_state`、`approval_policy`、`max_rounds` 及所有成员列表（`handle`、`role`、`description`、`backend`、`busy`、`workspace_cwd`、`same_workspace_as_lead`） |
| `team_dispatch` | `dispatch` | `to`（handle，必填）、`title`（新任务必填）、`instruction`（必填）、`acceptance_criteria`、`task_id`（续改打回时传入）、`expected_revision`（可选 CAS）、`fresh_session`（bool，新任务可选）、`preapprove_scopes`（如 `["workspace_read","workspace_edit","run_tests"]`） | 异步派单，**立即返回** `{task_id, revision, round, max_rounds, status: "running", assignee}`；绝不阻塞等待 Worker 完成。打回续改时默认复用 Worker 原会话保留上下文；超过 `max_rounds` 返回 `paused_round_limit` 错误 |
| `team_status` | `status` | `task_id`（可选） | 不传则返回本群活跃与近期任务列表摘要；传 `task_id` 返回任务详情、历史轮次、最近一次 `TaskResult`（含 `full_output_path`）与审批审计摘要 |
| `team_complete` | `complete` | `task_id`（必填）、`expected_revision`（可选）、`summary` | 将任务标记为 `completed`，清空本任务临时 `DynamicRules` 白名单，返回最终修订号 |
| `team_cancel` | `cancel` | `task_id`（必填）、`reason` | 取消任务：先取消 Worker 名下未决 `PendingRequest`，再请求中断 Worker turn，标记为 `cancelled_by_lead` 并清空临时白名单 |
| `team_approval_decide` | `approval decide` | `request_id`（必填）、`decision`（`allow_once\|allow_for_task\|deny\|escalate`）、`rule_pattern`（`allow_for_task` 时可选，限定安全前缀）、`answers`（提问类必填 `map[string][]string`）、`reason` | 仅 Lead 可调用。通过 `Repository.UpdateRequest` 单次 CAS 消费；返回 `{request_id, outcome, applied: bool}`。若已被超时升级/人类抢答/后端撤回，返回 `applied: false` 及原因 |

### 5.5 KV-Cache 友好的 Lead 上下文注入规则

借鉴 `dsh-agent-team` 的前缀缓存友好策略，**绝不把任务板历史或实时变化的状态硬拼进常驻 System Prompt**：

- 仅当群处于 `TeamStateActive` 且当前 Frontend 是 Lead 时生效。
- 触发注入的唯一时机：**新会话首轮**、**`/compact` 后的下一轮**、或 **`Team.ConfigVersion` 变化后的下一轮**（成员增减、角色/职责/策略变更）。普通续聊轮次不重复注入。
- 注入内容是一个约 **250 tokens** 的 `<feidex-team-context>` 引导块，包含：
  1. 当前队伍名单（handle、role、backend、职责边界、是否共享同一工作区）；
  2. 委派准则：**简单问答/纯讨论直接答人类；大面积仓库检索、代码实现、测试编译修补循环优先委派给 Worker**（复杂陌生需求可先派一轮只读调研，拿到文件路径与行号地图后再派修改）；
  3. 验收准则：收到验收包后，只按需抽查关键 `git diff` 或运行必要检查，不把整个仓库重读一遍；
  4. 工具调用说明（MCP 工具名或 `feidex team --scope ...` 用法）以及派单后**立即结束本轮等待回推**的约束。

## 6. 异步派单、Worker 群内可见性与终态回推机制

### 6.1 端到端时序图

```text
人类             Lead Bot (如 AGY)          TeamHub (同进程)          Worker Bot (如 DSH)
 │                      │                         │                          │
 │── 需求消息(未@) ────►│                         │                          │
 │                      │─ [Turn 1] 最小规划       │                          │
 │                      │─ team_dispatch(to=dsh) ►│                          │
 │                      │                         │─ 校验 active/轮次/CAS     │
 │                      │                         │─ 采集 base_git_head       │
 │                      │◄─ {T-1, running} ───────│                          │
 │                      │                         │─ 经 SessionActor 投递 ──►│
 │◄─ "已派给 @DSH T-1" ─│ (Turn 1 结束，休眠 0 空转)│                          │
 │                      │                         │                          │─ 发锚点卡: "接单 [T-1·第1/3轮]"
 │◄───────────────────────────────────────────────┼──────────────────────────│─ 复用现有工作中卡/verbose/审批
 │                      │                         │                          │  (人类可随时回复该卡 steer)
 │                      │                         │◄─ FinishTurn 权威终态 ────│
 │                      │                         │   (跳过 AutoRetry 中间态) │
 │                      │                         │─ 采集 git status/diffStat │
 │                      │                         │─ 落盘全文 + 截断 <=4000字 │
 │                      │◄─ 精简验收包(queued) ────│                          │
 │                      │─ [Turn 2] 抽查关键 diff  │                          │
 │                      │  · 打回: team_dispatch(task_id=T-1) ──► 续原会话改 │
 │                      │  · 通过: team_complete(T-1)                        │
 │◄─ 最终交付总结 ───────│                         │                          │
```

### 6.2 精简验收包（Compact Verification Packet）格式

Worker turn 进入权威终态后，`TeamHub` 零 Token 组装以下文本，投递进 Lead 的 `SessionActor` 启动续接轮次（复用 Lead 原会话 KV Cache）：

```text
[Feidex Team · 任务回调]
Task: T-1 (round 1/3) | Worker: @dsh (dsh) | Status: completed | Duration: 2m14s
Workspace: /home/yuhuan/feidex (same_workspace=true)

## Git Status / Diff Stat (Feidex 本地采集)
M  internal/foo/retry.go      | 42 ++++++++++++------
A  internal/foo/retry_test.go | 88 ++++++++++++++++++++++++++++++++
2 files changed, 118 insertions(+), 12 deletions(-)

## Worker 最终汇报（超 4000 字符已截断，完整原文见 .feidex-data/teams/<chat_id>/outputs/T-1-r1.md）
<Worker DeliveredFinalText or FinalText>

请验收：
- 如需核对细节，仅按需查看关键文件 diff 或执行验证命令；
- 验收通过：调用 team_complete(task_id="T-1") 并向人类输出简洁最终总结；
- 需要修改：调用 team_dispatch(task_id="T-1", instruction="具体修改点...") 打回续改（Worker 保留原上下文），然后结束本轮等待。
```

省 Token 要点：

- 绝不把 Worker 的中间推理、grep 输出、失败编译日志塞进 Lead 上下文。
- 当 `same_workspace == true` 时，本地零 Token 执行 `git status --short` 与 `git diff --stat`（若派单时记录了 `BaseGitHead` 且仍有效，可辅助对比改动范围）。
- Worker 打回续改默认沿用同一个 Worker session（`fresh_session == false`），无需 Worker 重新阅读仓库；新独立任务可在 `team_dispatch` 中传 `fresh_session: true` 开启干净上下文。

### 6.3 关键代码接缝与边界处理

基于现有代码基线，实现时必须精确处理以下 3 个接缝：

1. **`turnstream` 终态文本提取修补**
   - 现状：[internal/adapter/feishu/turnstream/service.go](../internal/adapter/feishu/turnstream/service.go) 的 `FlushTurnStream` 当前仅在 `!stream.SentFinal` 时填充 `result.FinalText`；当正常发送了最终回复卡（`stream.SentFinal == true`）时，`result.FinalText` 为空。
   - 改动方案：在 `turnstream.Stream` 上额外记录已发送的最终文本（例如 `DeliveredFinalText`），并在 [internal/application/turn/stream.go](../internal/application/turn/stream.go) 的 `StreamSummary` 增加 `DeliveredFinalText string` 字段。
   - 收益：既完全不破坏 `FinishTurn` 中 `!flush.SawFinal` 的防重复发卡逻辑，又能保证 Codex / Claude / DSH / AGY 四个后端在 `FinishTurn` 都稳定提取到 Worker 的最终文本。

2. **`FinishTurn` 回调门禁（[internal/application/turn/service.go](../internal/application/turn/service.go)）**
   - 在 `FinishTurn` 末尾（状态落盘、清理 `ActiveOperations` 和 `AutoRetry` 判断完成后）调用可选窄端口 `w.deps.Team.ObserveTurnCompleted(sessionKey, sub, flush)`。
   - 仅当 `sub.TeamTaskID != ""` 时生效。
   - **AutoRetry 门禁**：当 `suppressTerminalCard == true`（说明失败已被自动重试接管）时，**绝不触发回调**，避免把中间失败误回推给 Lead；待重试最终成功或彻底放弃时再回调。
   - **人类 `/stop` 门禁**：若终态为 `interrupted` 且触发源不是 `team_cancel`（即人类显式 `/stop`），将任务置为 `cancelled_by_human` 并**停止自动回推唤醒 Lead**（仅在群内/状态中留痕），防止 Lead 不知情又把任务重新派下去。

3. **并发、异常与人类介入边界**
   - **Worker 执行中人类插话**：人类直接回复 Worker 的接单/进度卡片做 steer 照常生效；该 turn 最终仍按权威终态打包回推 Lead，并在汇报中如实反映最终改动。
   - **Lead 调用 `team_cancel` 或人类执行 `/team remove`**：先对 Worker 名下所有未决 `PendingRequest` 调用 `CancelPending`，再向 Worker 发送中断请求（Codex 仍严格等待 `turn/completed(interrupted)`，Claude/DSH/AGY 按各自权威终态收口）。
   - **Lead 忙时防撞车**：Worker 回调到达时若 Lead 正在处理人类的另一条消息，回调消息作为普通合成 `Submission{Kind: "team_callback"}` 进入 Lead 的 `SessionActor` 队列有序等待，绝不粗暴打断 Lead 当前 turn。
   - **轮次熔断**：`team_dispatch` 发现 `Round >= MaxRounds` 时拒绝继续派单，将任务转为 `paused_round_limit`，并在飞书群发出提示卡提供「追加 2 轮 / 终止任务」按钮（同时对应 `/team rounds` / 命令操作）。
   - **Lead 未显式收口**：若 Lead 在验收回合直接答复人类却忘了调用 `team_complete` 或再次 `team_dispatch`，任务停留在 `awaiting_review` 空闲态，不阻塞后续人类新消息。

## 7. 三级审批漏斗与协议状态机合规

### 7.1 三级漏斗流程

仅当本群 `Team.State == active`、`Team.ApprovalPolicy == lead` 且该请求归属某个运行中的 Team 任务（`sub.TeamTaskID != ""`）时，Worker 发出的审批或提问请求进入三级漏斗；其余请求（含普通对话、`ApprovalPolicy == human`）100% 沿用现有直发飞书人类卡片路径。

```text
Worker 发出审批 / 提问请求
   │
   ▼ （先原子持久化 PendingRequest(status="pending") 与 Submission(waiting_*)）
[Level 0 · 确定性规则门禁（0 Token · 毫秒级）]
   ├─ 命中强制人类红线 ────────────────────────► [Level 2 · 飞书群审批卡（人类批）]
   ├─ 命中本任务 preapprove / DynamicRules ──► 自动写回允许 + 记审计（0 Token，不唤醒 Lead）
   ▼ （灰区审批 / 常规设计提问）
[Level 1 · Lead 代理决策（高优入队 · 默认 90s 超时）]
   ├─ Worker 进度流显示: "⏳ 等待 Lead(@xxx) 审批：..."
   ├─ Lead 调 team_approval_decide:
   │    · allow_once     ──► 写回允许 + 进度流留痕 "✅ Lead 已批准"
   │    · allow_for_task ──► 写回允许 + 追加本任务 DynamicRules（后续 0 Token）+ 留痕
   │    · deny + reason  ──► 写回拒绝 + 进度流留痕 "❌ Lead 已拒绝：<原因>"
   │    · escalate + reason ─► 携带 Lead 分析升级到 Level 2
   └─ 超时 / Lead 暂停或离线 / Lead 异常 ────► 自动降级到 Level 2
                                                     │
                                                     ▼
                                            [Level 2 · 飞书群审批卡（人类兜底）]
```

### 7.2 Level 0：确定性红线与本任务级白名单

**强制人类红线（不可由 Lead 越权批准，强制直达 Level 2）**：

- `mcp_elicitation_url`、`mcp_elicitation_form`、以及任意含 `is_secret == true` 字段的 `tool_request_user_input`。
- `permissions` 提权请求（请求越出当前 workspace 或切换更高危险权限模式）。
- 目标路径越出当前群绑定 `WorkspaceCwd` 边界的文件修改或删除请求（规范化绝对路径并解析符号链接后判定）。
- 命中高危破坏性命令规则（默认清单包括：越界 `rm -rf`、`git push --force` / `--force-with-lease` 强推受保护分支、`git reset --hard`、访问或修改 `~/.ssh` / 系统目录、疑似生产部署/对外发请求写操作等；判定逻辑位于 `internal/domain/team/` 纯函数中，支持后续配置扩展）。

**本任务级白名单（0 Token 瞬批，核心省额度机制）**：

- 来源 1：Lead 派单时显式声明的 `preapprove_scopes`（首期支持语义作用域：`workspace_read`、`workspace_edit`、`run_tests`）。
- 来源 2：Lead 在 Level 1 批复时选择 `allow_for_task` 动态追加的安全匹配规则（例如同命令安全前缀 `go test` 或 workspace 内指定子目录编辑）。
- **严格隔离**：白名单仅挂在当前 `Task.DynamicRules` 上，**绝不跨任务或跨群持久化扩散**；任务进入 `completed` / `failed` / `cancelled_*` 后立刻失效。
- **红线优先**：即使命中了白名单，**确定性红线永远先于白名单检查**，红线请求不可被 `allow_for_task` 绕过。

### 7.3 Level 1：Lead 代理审批与提问

- **覆盖范围**：未命中红线与白名单的灰区 `command` / `file` 审批，以及不含密钥的常规 `tool_request_user_input` / `ask_question` / `claude_exit_plan_mode`。
- **调度优先级与超时兜底**：投递到 Lead 的 `SessionActor` 时，待决审批请求优先于普通任务完成回调，避免排在多个验收包后面导致 Worker 干等。每个 Level 1 请求启动默认 `90s`（可由 `Team.LeadApprovalTimeoutSec` 配置）的超时计时器；超时、Team 被暂停/解散、Lead 离群或投递失败时，立即自动降级到 Level 2 向飞书群补发审批卡。
- **精简请求载荷**：传给 Lead 的内容仅包含 `request_id`、`task_id`、Worker handle、请求类型、关键命令/改动摘要或问题选项，控制在小上下文内；并明确提示 `allow_for_task` 可免除后续同类打扰。
- **飞书透明审计**：等待时在 Worker 进度流展示 `⏳ 等待 Lead(@agy) 审批：<简短摘要>`；决策完成后记录一行 `✅ Lead(@agy) 已批准 / ❌ 已拒绝：<理由>`，并同步写入 `ApprovalAuditEntry`，无需在主群刷出大卡片。

### 7.4 与 Feidex 既有 `interaction` 状态机的精确整合

1. **`DeliveryService.Open` 支持 mediated delivery**
   - 现状：[internal/application/interaction/delivery.go](../internal/application/interaction/delivery.go) 的 `Open` 方法要求 `presenter.DeliverInteraction` 立即返回非空 `FeishuMsgID`，否则报错。
   - 扩展方案：为 `DeliveryInput` 增加可选的 mediated 模式标记（例如 `DeferredCard bool` 或独立的 `MediatedPresenter` 语义分支）：
     - 第一步仍然**先原子持久化 `PendingRequest(status="pending")` 与 `Submission(waiting_*)`**，保留稳定 `ID` 和原始 `ExpiresAt`；
     - 走 Level 0 自动放行或 Level 1 Lead 代理时，允许暂不发送飞书卡片（`FeishuMsgID` 为空，但 `PendingRequest` 已处于权威 `pending` 状态）；
     - 升级到 Level 2 时，复用**同一个 `PendingRequest.ID` 与原始 `ExpiresAt`** 补发飞书审批卡，并回填 `FeishuMsgID` 与 `MessageLink`。

2. **单次决策 CAS 原子性（防重入与竞态）**
   - 所有决策来源（Level 0 自动规则 / Level 1 Lead 工具调用 / Level 2 人类点击卡片）在真正向后端写回前，必须先通过 `Repository.UpdateRequest` 原子检查并认领 `status == "pending"` 状态（或记录单次决策认领标记）。
   - 若 Lead 决策与超时升级到 Level 2、人类同时点击飞书卡（或 DSH Web 端先答）、或后端主动撤回发生并发竞态，**只有一个胜出者能写回后端**，其余安全返回 `applied: false` 并刷新/忽略过期通知，绝不重复回复后端。

3. **四后端权威终态不变量零破坏**
   - 写回动作统一复用 [internal/adapter/backend/interactionreply/adapter.go](../internal/adapter/backend/interactionreply/adapter.go) 与 [internal/application/interaction/service.go](../internal/application/interaction/service.go) 的 `FinalizeReply`：
     - **Codex**：reply 成功后仅推进到 `replied`，严格等待 `serverRequest/resolved` 才推进 `resolved` 并恢复 submission（SM-09 / SM-10 / SM-11 / SM-22 / SM-23 完全不变）。
     - **Claude**：写回 `control_response`，保留 `control_cancel_request` 撤回和 detached pending 生命周期。
     - **DSH**：走 `ResolveApproval` / `ResolveUserInput`，保留与 DSH Web 端“先答者胜出”语义。
     - **AGY**：走 ACP `PermissionResponse` / user input continuation。
   - **合规说明**：进入 Phase 2 实现时，必须同步更新 [codex-app-server-state-machine-audit.md](codex-app-server-state-machine-audit.md)，登记 “Team Lead 代理审批决策路径”，并补齐对应的状态机回归测试。

> **实践提示**：若给 Worker（如 DSH）配置了 `danger-full-access` / `bypassPermissions`，Worker 本身不会触发普通命令/文件审批，此时三级漏斗主要接管其 `ask_question` / `tool_request_user_input` / `plan` 确认；当把 Worker 收紧为 `workspace-write` / `on-request` 时，三级漏斗即可完整发挥“Level 0 零 Token 白名单 + Level 1 Lead 把关 + Level 2 人类红线兜底”的价值。

## 8. 分阶段实施路线、验证计划与开放问题

### 8.1 分阶段实施

- **Phase 0（已完成）：接入探针与基础接缝验证**
  - 已使用模拟 `mcpbridge` 行为的本地测试 MCP HTTP endpoint 实测 `agy 1.6.4`，确认 `server/discover` `-32601` 优雅降级、完整 `initialize -> notifications/initialized -> tools/list -> tools/call` 闭环，以及 Bearer token header 和 `?session_key=` 查询参数全程透传。
  - 已实测确认多群共享同一个 `agy acp` 进程（`process_per_session = false`）时，`_meta.antigravity.systemPrompt.append` 和 `mcpServers` 均严格隔离在各自 session 内；`session/close + session/resume` 可无损重挂新 MCP URL 并立即重新拉取 `tools/list`。
  - 已修补 [mcpbridge/service.go](../internal/adapter/feishu/mcpbridge/service.go) 对 `notifications/roots/list_changed` 等 JSON-RPC 通知统一返回 `202 Accepted`（未知带 `id` 请求仍返回 `-32601`）。
  - 已在 [stream.go](../internal/application/turn/stream.go)、[turnstream/service.go](../internal/adapter/feishu/turnstream/service.go) 和 [clauderuntime_bindings.go](../internal/feishuapp/clauderuntime_bindings.go) 增加 `DeliveredFinalText` 与 `EffectiveFinalText()`，覆盖 Codex、Claude、DSH、AGY 四后端且不影响既有流式渲染与防重复发卡行为。

- **Phase 1（已完成）：同进程组队 + 异步派单 + Worker 可见 + 自动验收闭环**
  - 已新增 `internal/domain/team`、`internal/application/team`、`internal/adapter/teamhub`、`internal/adapter/feishu/teamcmd`、`cmd/feidex/team.go`（并在 `internal/architecture/architecture_test.go` 将 `internal/application/team` 纳入协议独立性守卫）。
  - 已接入 `/team` 全量命令、多 `@` `/team start` 路由防重（仅首位 `@` Lead 受理回卡）、`GroupPrimary` 自动对齐、离群清理及群公告公共块摘要行。
  - 为严格保持 `menu.root` 在单聊/群聊的渲染一致性（`menu_render_parity_test.go`），`menu.team`（「团队协作」）挂在 `menu.tools` 下（`Parent: "menu.tools"`）；群聊打开显示组队/管理页，单聊打开显示“仅支持在群聊中使用”的说明页（均带合法面包屑与末位 `返回上一级`）。
  - 已扩展 `mcpbridge` 按会话暴露 `team_roster/dispatch/status/complete/cancel`（Lead 活跃态可见 8 个工具，其余会话保持 3 个），接入 AGY `PrepareMCPServers` 与空闲态 `RefreshSessionMCP`，并实现 `<data_dir>/team.sock`（`0600`）+ `feidex team` CLI 保底。
  - 已接入 `Submission` Team 元数据、Worker 接单锚点卡、`FinishTurn` 精简验收包回推、轮次上限熔断、`AutoRetry` 屏蔽、人类 `/stop` 标记 `cancelled_by_human` 与 `leadContext` 增量注入；已通过同进程双 Frontend 集成测试（`TestTeamDualFrontendEndToEndAndMCPTools`）。

- **Phase 2（已完成）：三级审批漏斗与提问代理**
  - 已扩展 `interaction.DeliveryService.Open` 支持 `DeferredCard` 先落盘后发卡，并在 `internal/domain/interaction` / `internal/application/interaction` 增加 `pending -> replying -> replied/resolved` 单次决策 CAS（失败回滚 `replying -> pending`），同步保护所有人类点击/文本回复路径与 Lead 代理路径。
  - 已在 `internal/domain/team/approval.go` 实现 Level 0 红线检测（红线永远先于白名单，含 `permissions`、`mcp_elicitation_*`、密钥提问、网络访问、符号链接/越界路径及高危命令）、任务级 `preapprove_scopes` 与 `DynamicRules` 安全前缀白名单及 `DeriveSafeDynamicRule`（任务完成/取消后立即清空）。
  - 已在 `internal/application/team/approval.go`、`internal/adapter/teamhub`、`cmd/feidex/team.go` 与 `internal/feishuapp/team_approval.go` 实现 Level 1 `team_approval_decide` / `feidex team approval decide`、`team_approval` 高优先级入队（插在 `team_callback` 之前）、默认 90s 超时及暂停/解散/离群自动升级 Level 2，并接入 Worker 进度卡 `⏳` / `⚡` / `✅` / `❌` / `📤` 审计行。
  - 已同步更新 [codex-app-server-state-machine-audit.md](codex-app-server-state-machine-audit.md) 并补齐 [team_approval_integration_test.go](../internal/feishuapp/team_approval_integration_test.go)（覆盖红线直达人工、白名单 0 Token 放行、高优入队、`allow_for_task`、提问代理、超时/升级、并发单赢家 CAS、Codex `SM-09`/`SM-10`/`SM-11` 权威终态边界及 `team_cancel`/暂停/解散清理）。

- **Phase 3：多 Worker 并行与跨机演进**
  - 启用 `Task.BlockedBy` DAG 调度与多 Worker 并行派单。
  - 同机多 Worker 协作同一仓库时引导/自动绑定独立 git worktree + advisory `writeScopes` 冲突预警。
  - 可选引入 Raft 风格的 Freshness Hold（并发写前未读新消息拦截）。
  - 在 `TeamHub` 端口下新增远程实现与 `feidex hub serve` 子命令，支持跨机器多 Feidex 实例加入同一飞书群协作。

### 8.2 测试与 CI 对齐清单

- **纯领域与用例单测**：`internal/domain/team` 的 CAS `revision` 冲突、DAG 环检测、红线/白名单匹配顺序（红线优先于白名单）、轮次上限转移。
- **路由与菜单守卫**：
  - 多 `@` `/team start @AGY @DSH` 路由测试，确保只有首位 `@` 的 Frontend 受理回卡、其余静默忽略；
  - 单聊隐藏 `/menu -> 团队协作` 与拒绝 `/team` 命令；
  - 更新并跑通 [menu_graph_guard_test.go](../internal/feishuapp/menu_graph_guard_test.go)、`internal/application/features/registry_test.go` 与 [architecture_test.go](../internal/architecture/architecture_test.go)。
- **同进程多 Frontend 集成测试**：
  - 模拟 Lead + Worker 双 Frontend 闭环：派单 -> Worker 锚点与进度渲染 -> `FinishTurn` 自动回推精简验收包 -> 打回续改（复用 Worker 会话）-> 验收完成；
  - `AutoRetry` 中间失败（`suppressTerminalCard == true`）不提前回推 Lead；
  - 人类 `/stop` 中断 Worker 后标记 `cancelled_by_human`，不触发 Lead 自动重派；
  - 进程重启后 `running` 任务保守标记待对账，不发生幽灵重派。
- **审批漏斗与状态机回归测试**（Phase 2）：
  - 红线直达人类、白名单 0 Token 放行、灰区转 Lead、超时/暂停/离线降级 Level 2；
  - Lead 决策 vs 超时升级 vs 人类抢答并发竞态，保证后端只收到一次回复；
  - Codex Worker 审批经 Lead 批复后仍严格停留在 `replied`，收到 `serverRequest/resolved` 后才恢复 submission。
- **CI 等价校验**：遵循 `AGENTS.md` 执行 `gofmt -l`、`./scripts/with_tmp_go_cache.sh go vet ./...`、`staticcheck ./...` 与 `./scripts/with_tmp_go_cache.sh go test -race -count=1 -shuffle=on ./...`。

### 8.3 开放问题

1. **（已通过 Phase 0 实测关闭）`agy acp` 动态 MCP 工具刷新**：已打开的 `agy` 会话在空闲边界执行 `session/close` 后立即 `session/resume`（携带新 `mcpServers` URL）会重新触发 `initialize` → `notifications/initialized` → `tools/list`，可无损响应 `/team start` / `/team disband` 刷新工具列表。
2. **（已通过 Phase 0 实测关闭）多群共享 `agy` 进程时的 `systemPrompt.append` 隔离粒度**：在 `process_per_session = false` 的同一 `agy 1.6.4` 进程内，`sidA` 与 `sidB` 的 `_meta.antigravity.systemPrompt.append` 与 `mcpServers` 均严格隔离在各自 session 内，不会跨群串扰。
3. **DSH Worker 长任务与 Web 端手动发起 turn 的边界**：当人类直接在 DSH Web 端对同一个已绑定会话手动发起新 turn 时（`AdoptExternalTurn`），该 turn 不带 `TeamTaskID`，不会误触发向 Lead 的任务验收回调；Phase 1 需补用例确认此隔离行为。
4. **`git diff --stat` 对非 Git 工作区的降级**：若群工作区不是 Git 仓库，`TaskResult` 省略 `GitStatusShort` / `GitDiffStat` 并在验收包中明确标注 `(not a git repository)`。
