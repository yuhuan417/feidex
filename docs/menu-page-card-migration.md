# 菜单页面卡迁移：方案与进度

状态：已完成（所有声明节点页面均走 PageCard / MarkdownPageCard；有意保留的手工卡片见下文）
关联契约：`DEVELOPER.md`（Interaction Constraints、High-Signal Test Guards、When Adding Or Changing A Menu Action）
守卫测试：`internal/feishuapp/menu_graph_guard_test.go`、`internal/application/features/registry_test.go`、`internal/feishuapp/menu_back_button_contract_test.go`

## 背景与目标

菜单卡片的跳转、返回、面包屑历史上靠各渲染器手写字符串串联，四个性质只有抽查式保障。本次改造把它们收敛为"声明树 + 图遍历守卫 + PageCard 构造注入"三层：

| 性质 | 保证手段 | 状态 |
| --- | --- | --- |
| ① 所有菜单能力可用 cmd 实现 | `registry_test.go` 强制每个可见菜单项携带 Slash 且能通过 `HandlesCommand` 路由；豁免：返回项、纯导航分组页 | 完成 |
| ② 所有卡片以 `/menu` 为根可达 | `menu_graph_guard_test.go` 从 `menu.root` BFS，遍历渲染出的真实卡片，声明节点未被渲染/不可达即失败 | 完成 |
| ③ 所有页面卡有返回上一级 | 守卫对每个节点页面断言"恰好一个 `返回上一级` 且在末位"；AST 扫描禁止 `返回` 字面量（扫描根已修正为 `internal/feishuapp` + `internal/adapter/feishu`） | 完成 |
| ④ 统一面包屑 | 守卫断言每个页面卡认领自己的声明面包屑路径；未声明路径的面包屑直接报错；PageCard 从声明树注入 | 完成 |

## 机制分层

1. **声明层** `internal/application/features`：`MenuNodes`（树 + Parent）、`MenuItems`（分组 listing + Slash）、`Commands`、`ActionNames` 是唯一事实源。面包屑（`menuutil.MenuCardBody*`）、返回目标（`features.MenuBackAction` = 节点 Parent）、分组按钮全部由此派生。`menu.*` 前缀保留给声明节点与菜单项；叶子操作按动词命名（如 `thread.new.start`、`review.start.base`）。
2. **守卫层** `menu_graph_guard_test.go`：group/p2p × codex/claude 四种 walk；分发按钮 value（带参数，支持 thread_id/workspace_id/index 等参数化页面）、模拟 select_static 选项（按 action+option 去重）、收割命令回复卡（命令桥接页的真实页面以新消息回复形式到达）。upgrade 三个节点延迟到遍历末尾（其异步检查会短暂使 codex gateway 不可用）。命令桥接页通过 `nodeSlash`（MenuItemSpec 的 Slash）直接走命令入口开页。
3. **构造层** `menuutil.PageCard` / `menuutil.MarkdownPageCard`：渲染器只提供节点、标题、正文、前向控件；面包屑与末位返回键由框架从声明树注入（`BackAction` 可覆盖、`BackParams` 携带返回附加上下文如页码）。运行时对未声明节点优雅回退到根路径，CI 由守卫兜底。

## 已迁移页面卡（走 PageCard / MarkdownPageCard）

- feishuapp：quiet 卡、群工作区管理卡（binding status）、fast 卡、群 Codex/Claude 模型卡、群辅助模型卡、模型配置错误卡（不支持的 backend 分支、刷新失败卡）、status 面板
- adapter/feishu/modelconfig：p2p/全局 Codex 模型卡、Claude 模型卡、Codex 辅助卡、Claude 辅助卡（applyStatusTail 保留在返回键之后）
- adapter/feishu/history：Codex/Claude 历史列表卡、Codex/Claude Turn 详情卡（返回带 `page` 参数，经 `BackParams`）
- adapter/feishu/goalcmd：goal 状态卡、create/edit 表单卡、cleared 卡、replace 确认卡（goalButtons 不再自带返回键）
- adapter/feishu/debugviewcmd：Token Usage 卡、调试日志卡（面包屑从 div 文本提升为 markdown 头部）
- adapter/feishu/reviewcmd：review 菜单卡
- adapter/feishu/workspace：新建表单卡、clone 表单卡、worktree 表单卡、工作区管理卡（p2p）、删除列表卡、删除确认卡
- adapter/feishu/threadview：Codex/Claude 会话卡（并删除了包内重复的 menuBreadcrumbLabelsForBackend/menuNodeLabelForBackend/menuCardBodyForBackend 本地副本）
- adapter/feishu/backend（permission driver）：thread.sandbox.menu、thread.policy.menu、thread.multiagent.menu、thread.permission_mode.menu 四张线程设置页
- adapter/feishu/upgraderender：Codex/Claude/DSH/AGY 管理页的状态卡、升级确认卡、失败卡、升级/重启运行与终态卡（`Node` 由 `Spec.MenuAction` 提供；`menu.dsh_upgrade` 挂在 `menu.dsh_status` 下、`menu.agy_upgrade` 挂在 `menu.agy_status` 下）；preparing 过渡卡保留面包屑、不放返回键
- adapter/feishu/upgradecmd 与 adapter/feishu/maintenance：升级服务的检查失败卡、检查结果卡、升级确认卡、升级中卡、升级成功/失败结果卡（preparing 检查过渡卡保留面包屑、不放返回键）
- adapter/feishu/workspace：新建成功卡、clone/worktree 成功/手动提示/取消卡、工作区已存在切换卡、选择工作区卡（`/workspace choose`）；clone/worktree 进行中卡保留面包屑、不放返回键
- adapter/feishu/goalcmd：Goal saved 结果卡（与 Goal cleared 对齐走 `renderGoalPageCard`）
- adapter/feishu/reviewcmd 与 feishuapp/serverrequest_bindings.go：Review 表单提交后的 `Review 已启动` 卡与取消后的 `Review 已取消` 卡（回 `menu.review`）
- adapter/feishu/debugviewcmd：文件下载就绪/失败结果卡（回 `menu.tools`）；下载准备过渡卡保留面包屑、不放返回键
- feishuapp/path_picker_actions.go：`download_file` / `upgrade_local_binary` 路径选择取消卡（分别回 `menu.tools` / `menu.upgrade`）
- adapter/feishu/servicetier：响应速度卡（menu.fast）
- adapter/feishu/autoretry：自动重试配置卡（menu.auto_retry）
- adapter/feishu/backend/selection：后端选择卡（menu.backend.switch）
- adapter/feishu/skills：技能列表卡（menu.skills）
- feishuapp：`/help` 命令帮助卡（menu.help）

## 迁移中发现并修复的真实缺陷

- thread 卡返回键是英文 `back` 且目标硬编码 → 改为 `feishu.MenuBackButtonText` + 声明树派生目标
- `workspace.new` 卡手写假面包屑 "主菜单 / workspace / new" → 改由声明树生成
- workspace new/clone/worktree 表单卡、goal 表单卡完全没有返回键 → 由 PageCard 注入
- 六个叶子操作挂着 `menu.*` 名字：`menu.new/fork` → `thread.new.start/fork.start`，`menu.review.base/commit/custom/uncommitted` → `review.start.*`
- `menu.goal` 缺 Node 声明；`workspace.binding.unbind`（操作）误声明为 Node（已撤销）
- back-button AST 扫描根仍指向已搬空的 `internal/app` → 改为渲染器实际所在目录
- 群工作区页返回键自环（menu.workspace→menu.workspace）→ 改为声明父级 menu.root（对应测试断言已更新）
- 升级面板返回键硬编码 `menu.group.system` / `menu.group.backend`、`UpgradePanelButtons` 靠 `includeBack` 参数决定是否附返回键 → 改由 PageCard 从声明父级注入，参数与 `upgradeBackButtons` 一并删除
- `skills` 列表卡、`/help` 卡、响应速度卡、自动重试卡、后端选择卡仍在手写面包屑+返回键 → 全部改走 PageCard/MarkdownPageCard
- 模型配置的两个错误分支（不支持的 backend、刷新失败）认领 menu.model 面包屑却手工拼装，而同函数的 Codex/Claude 分支已走 PageCard → 改为 PageCard，返回键由 `MenuBackAction("menu.model")` 派生（与原硬编码的 menu.root 一致）；随之删除无人调用的 `ModelConfigService.backAction`、注入的 `MenuBackAction` 与 `feishuapp.menuBackAction`

## 有意保留手工构造的卡片（非节点页面）

- 根菜单卡（`menu.root`）：无返回键属预期（已是树根）
- 分组菜单卡：返回键来自声明中的 `MenuItemBack` 项，比构造注入更数据驱动
- compaction 三张状态卡、review 目标选择/失败卡、debug 权限不足等错误卡：锚定操作卡或错误对话框，返回目标带请求上下文或锚定在父分组，不是独立节点页面；结构仍由图守卫校验（这些卡仍然手写面包屑，见"遗留"）
- `thread_feature_actions.go` 的中断占位/确认卡：瞬态卡
- 升级/重启的 preparing 过渡卡、daemon 检查中过渡卡、下载准备过渡卡、后端切换互斥卡、可取消的 clone/worktree 进行中卡：属于短瞬态过渡或互斥状态，通过 `PageCard` 传空 `SessionKey` 保留面包屑、不注入返回键，避免用户提前返回后被后台异步 patch 覆盖父菜单。所有停留在菜单槽位的运行态/终态操作与结果卡（含升级/重启运行及终态卡、新建/选择工作区结果卡、Goal 保存卡、Review 启动/取消卡、下载结果卡、路径选择取消卡）均已迁回 `PageCard` / `MarkdownPageCard`，带面包屑与末位 `返回上一级`；契约由 `upgraderender/cards_test.go`、`upgradecmd/upgrade_pure_test.go` 与 `menu_back_button_contract_test.go` 的 `TestMenuWorkflowResultCardsCarryFinalBackControl` 钉住
- 非菜单的对话流/运行时通知卡（turn 输出、审批、补充输入、Plan 确认、自动重试通知、权限错误、Goal continuation）：不认领面包屑，无返回键

## 遗留与后续

- 上述 compaction / review 异步卡 / 错误卡仍然手写面包屑与返回键：它们不认领节点页面，或返回目标按操作上下文而定（compaction 回 menu.tools 分组、review 异步卡回 menu.review、review 表单卡的出口是带 request_id 的「取消」），迁到 PageCard 会用 `MenuBackAction(节点)` 覆盖掉这些目标，反而出错
- 图守卫的命令回复收割依赖 fake client 同步回放；若未来命令回复改为纯异步 effect，需要给 walk 增加排空等待
- 新增菜单页面的工作流：在 `features/data.go` 声明 Node（+MenuItemSpec/Commands）→ 渲染器用 `menuutil.PageCard`/`MarkdownPageCard` 组装 → handler 注册到 action registry → `go test ./internal/feishuapp/ -run TestMenuGraphGuard` 验证

## 验证基线

- `go test ./...` 全绿；`TestMenuGraphGuard` 连续多次运行稳定（无 flake）
- 面包屑认领按"一行可对应多个声明节点"广播（如 `menu.group.model` 分区入口与 `menu.model` 页面渲染同一张卡），消除 map 迭代序导致的偶发失败
