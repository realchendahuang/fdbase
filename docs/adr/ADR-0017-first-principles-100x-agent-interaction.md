# ADR-0017: FDBase × Alma 百倍第一性原理 Agent 交互与智能体引擎吸收立宪

- **状态**：`Accepted`
- **日期**：2026-12-26
- **参考基线**：`fdbase/fdbase` `v0.10.0`（Go 1.27.3 + PostgreSQL 17.12 + S3 `BlobStore` + Tone UI v1.3）· `yetone/alma`（commit `06174f5` 架构机制洁净室调研 + `postmortem/` 全量 537 份生产事故复盘聚类）
- **决策索引**：[docs/DECISIONS.md](../DECISIONS.md) #44（关联 Issue `#294`）
- **演进关系**：在严格恪守并承接 [ADR-0004](ADR-0004-open-enterprise-ontology.md)（开源企业数据本体与行动基座）、[ADR-0005](ADR-0005-four-species-extensibility-and-repo-topology.md)（四物种正交扩展与多仓拓扑）、[ADR-0006](ADR-0006-workspace-suite-extraction-assessment.md)（办公套件物理拆仓与 `app_<slug>` 隔离）、[ADR-0007](ADR-0007-living-enterprise-kb.md)（可生长知识库与 S1–S5 安全物理铁闸）、[ADR-0009](ADR-0009-100x-tables-official-plugin.md)（Tier 1.5 `trusted_esm` 官方签名 ESM 桥接）、[ADR-0010](ADR-0010-workflow-v2-and-ecosystem-compat.md)（Workflow v2 与 `wazero` QuickJS-NG 32 MiB Wasm 沙箱）、[ADR-0013](ADR-0013-open-office-kit-and-bidirectional-converter.md)（4 步 Clean-Room SOP 与 SPDX 宽松许可白名单）、[ADR-0014](ADR-0014-dual-mode-modular-ai-base.md)（个人 `opc` / 企业 `enterprise` 双模式底座与 Electron `< 3,000 LOC` 薄壳）及 [ADR-0016](ADR-0016-first-principles-100x-performance.md)（512 MB 单二进制 + PG17 + S3 百倍性能宪法）全部边界的前提下，确立 FDBase **人机共驾交互面、跨端流式状态引擎与 Go 智能体运行时内核**的百倍演进宪法
- **影响范围**：
  - 主仓 `fdbase/fdbase`：`server/internal/platform/{qjs,memory,ha}/` · `server/internal/core/{gateway,approvals}/` · `server/internal/ext/{contracts,manifest}/` · `server/internal/runtime/agent/` · `server/internal/api/agent/` · `server/internal/compose/{aiwiring,toolproviders}/` · `server/internal/modules/devstudio/` · `server/internal/server/router_trusted_esm.go` · `web/src/{components/tone,components/ui,components/copilot,shell,lib}/`
  - 外置生态与多端仓：`fdbase/plugins`（`workspace-hub-chat/`）· `fdbase/desktop`（`desktop/src/` + `edge/crates/edge-core/`）· `fdbase/ios`（`Sources/FeatureChat/`）· `fdbase/android`（`feature/chat/`）

---

## 1. 背景与第一性原理诊断：剥离 Agent 交互的 5 层正交浪费

[ADR-0016](ADR-0016-first-principles-100x-performance.md) 已经从第一性原理出发，剥离了 FDBase 数据本体、连接器同步与零信任微核控制面的 5 层后端算力浪费。然而对现网全栈代码（`fdbase` 主仓 + `plugins` + `desktop` + `ios` + `android`）执行逐行实证审计后发现：FDBase 虽已具备行业稀缺的 L1 零信任审批微核、Ontology `ScenarioOverlay` 零写入内存推演与 `web/src/components/tone/ai.tsx` 完整 22 个 Tone UI v1.3 原语，但当前的 **Agent 交互面与运行时执行链路** 本质上仍处于一种结构性断层状态：

> **22 个现代化 AI 原语在生产视图 0 挂载、外置协作台停留在 681 行原生 JS + 4,000 ms 轮询黑盒、每次动态记忆刷新将上游 Prompt Cache 从第 0 字节击穿至 0%、单个纯 Go 协程 Run 误扣 384 MiB 重进程配额锁死并发，外加无子行裁剪与无状态账本护航的裸奔流式状态机。**

这导致人类注意力带宽、端侧渲染帧率、大模型 KV Cache 与 512 MB 容器并发密度有 **90%–99%** 被消耗在无效等待、跨页搬运、误触返工与重复 Prefill 上。所谓「Agent 交互与引擎的百倍跃升」，绝非堆砌花哨动效或引入重型外部中间件，而是精准剥离以下 **5 层正交的人机与系统浪费**：

1. **原语空置与轮询断层浪费（80x–100x 首帧感知延迟浪费）**：
   - 内核 `GatewayRunner.streamChat`（`server/internal/runtime/agent/gateway_runner.go:395`）已逐帧解析上游 SSE，但 `runtime/agent/service.go:825-829` 的 `emit` 回调仅做 `streamedText.WriteString(ev.Delta)`，静默丢弃全部 `thinking_delta`、`tool_start/update/end` 与实时 `text_delta`；`api/agent/routes.go` 缺失 `/events` SSE 出口。
   - 前端 `web/src/components/tone/ai.tsx` 的 22 个官方原语未向 Tier 1.5 暴露按需桥接，主壳无全局伴随 Copilot，而 `workspace-hub-chat/ui/app.js` 以 `setInterval(..., 4000)` 轮询整包 JSON，造成 2–4 秒感知黑盒与跨页跳转割裂。
2. **盲写搬运、焦点断裂与误触返工浪费（4x–20x 人机微交互摩擦浪费）**：
   - `web/src/components/ui/prompt-composer.tsx:144-172` 的 `@`/`/` 仅做平面字符串拼接，不支持 CJK 全角空格 `\u3000`、不支持原子退格与 `fdb://` 发送前物化/编辑反物化、`hub.contextProvider` 仅注册 2 个静态源且 0 宿主挂载。
   - Stop↔Send 同槽位切换无郊狼时间（流结束瞬间点击极易误发草稿）、Safari/WebKit 中文 IME `compositionend` 尾帧 `Enter` 误发、突发审批无 `1500ms` 打字守卫、无运行中 `Steer` 纠偏与轻量结构化澄清卡（`ToneClarificationCard`），迫使用户在多轮纯文本追问与「先点停→重打字」之间反复折返。
3. **流外黑盒审批与盲批风险浪费（10x–20x 治理决策周转浪费）**：
   - 高危动作挂起后需人工切往独立 `ApprovalsView` 翻表核对；`web/src/components/ui/approval-card.tsx` 未打通 FDBase 现成的 `ontology.Service.SimulateScenario`（`< 1 ms`、0 DB 写入 What-If 推演），审批人看不见字段级 Before→After Diff，且缺少 `Deny With Reason` 原地纠偏回流、后台 Sticky 通知与跨端无闪烁消卡。
4. **全量 DOM 挂载、每帧重解析与无账本覆写浪费（15x–300x 渲染与跨端状态浪费）**：
   - `chat-thread.tsx` 单消息内部无子行视口裁剪（1,000–2,000 次工具调用直接挂载 30,000–90,000+ DOM 节点，切会话冻结 3–4.5 秒）；`useToneAiChat` 与 Android `ChatViewModel.kt` 每 token 浅拷贝整条消息数组；`stream-markdown.tsx` 每帧 $O(N^2)$ 全量重解析；每个 `ReasoningPanel` 独立开 `100ms` `setInterval`。
   - 四端均缺乏统一的 `ThreadStateLedger` 墓碑与请求栅栏（弱网过期快照回包直接覆盖实时流导致丢字）、缺乏 `SendKey` 稳态键（乐观 ID 替换引发双次浮入闪跳）、缺乏四元组工具 Key（DeepSeek 等模型跨轮复用 `call_0` 导致工具卡串台）。
5. **零缓存命中、机械多轮拉表与虚高内存准入浪费（10x–64x 算力成本与并发密度浪费）**：
   - `gateway_prompt.go:175-179` 将动态记忆、激活 Skill 与压缩摘要全部塞入 `messages[0]`（`Role: "system"`），且每步动态增删工具定义，导致上游 Prefix KV Cache 命中率恒为 **`0%`**；切换模型或压缩后未剥离失效 Anthropic `thinking.signature` 易触发 `HTTP 400` 线程死锁。
   - 跨表/跨本体分析缺乏进程内受控只读编排沙箱（PTC），迫使 LLM 串行往返 8–15 轮拉取数万 Token 原始 JSON；无流式退化熔断器拦截推理复读与重复报错调用；`runtime/agent/service.go:530` 将纯 Go `GatewayRunner`（实占 `< 1.5 MiB`）统一按 `memory.KindPi`（`384 MiB`，512 MB 容器下钳制为整池 `352 MiB`）扣减，导致 **1 个并发流式 Run 即耗尽整机准入配额**。

### 1.1 实测/量化百倍总账表（FDBase v0.10.0 基线 vs 吸收后物理目标）

以下数据严格基于 FDBase 多仓现网源码审计与 Alma 生产级基准（Apple M5 Pro / 512 MB cgroup 容器口径）交叉核验，剔除一切注水倍率，锁定「单静态 Go 二进制（`CGO_ENABLED=0`，≤ 512 MB RAM）+ 标准 PG17 + 标准 S3」物理边界：

| 维度 | 当前实测基线（FDBase v0.10.0 现况） | 吸收后物理目标（Tone UI v1.3 + L2 流式内核） | 真实加速 / 降噪倍数 | 关键源码证据（FDBase 现网基线） |
| :--- | :--- | :--- | :--- | :--- |
| **1. 首帧流式感知延迟与随行唤起** | `runtime/agent` 丢弃中间流帧；`workspace-hub-chat` **4,000 ms 轮询**；无页面随行副驾驶，需跨路由跳转 | `256 帧 / 256 KiB` `RunEventRing` + L2 `/events` Raw SSE + `⌘J` 懒加载 `CopilotDrawer` + Tier 1.5 直通 SSE：**首帧感知 `< 50 ms`**（Sidecar 链路 `< 150 ms`） | **80x–100x** 首帧响应提速；跨页跳转 **归零** | `server/internal/runtime/agent/service.go:825-829` · `server/internal/api/agent/routes.go:88-93` · `fdbase/plugins/workspace-hub-chat/ui/app.js` |
| **2. 人机上下文挂载、中途纠偏与防误触** | 挂载跨源上下文需 **5–8 步**、全流程纠偏 **9–14 步**；Stop→Send `0ms` 保护、IME 尾帧误发、突发审批 `0ms` 打字守卫、附件误删/提问中止草稿直接丢失 | Type-to-Focus + `@` `120ms` 原子芯片（自动物化/反物化 + `#20` 交集过滤）+ 五源 `/` + 运行中 `/steer` 步间无损折叠：**2–3 步闭环**；`500ms/350ms` 郊狼时间 + 四重 IME 守卫 + `1500ms` 打字守卫 + 20 层 `⌘Z` 附件撤销 | 操作步数削减 **75%–80%（3.5x–5x）**；典型误触率下降 **> 95%（20x+）** | `web/src/components/ui/prompt-composer.tsx:35-55,144-172,396,494-531` · `web/src/components/tone/token-meter.tsx:142-155` |
| **3. 高危 HITL 审批周转与结构化澄清** | 审批周转 **45–120 秒**（后台无感知、切页查表、无 What-If 预览、4s 轮询消卡）；需求澄清靠 2–3 轮纯文本手工打字 | 后台 Sticky 实时通知 + `< 1 ms` 0 写库 `SimulateScenario` What-If 字段级脱敏预览 + `45ms` Hitstop / `Deny With Reason` 直连 `/steer` + `< 200 ms` 全端无闪烁消卡（**3–8 秒**）；`ToneClarificationCard` `1–9` 数字键直答 | 审批周转提速 **10x–20x**；澄清答题耗时下降 **70%–85%** | `web/src/components/ui/approval-card.tsx:146-363` · `server/internal/core/approvals/self_approval.go:44-85` · `server/internal/modules/ontology/scenario.go:151-199` |
| **4. 长轨迹千工具渲染帧率与多流后台 CPU** | 单消息 2,000 工具调用挂载 **60,000–90,000 DOM 节点**（滚动 P95 `> 180 ms`，切会话白屏 **3.0–4.5 s**）；Markdown $O(N^2)$ 重解析；4 并发后台流吃满 **25%–45% CPU** | `SubRowViewportCuller`（`±400px` + `20,000` 高度 LRU + `⌘F` 解裁）压至 **≤ 200 DOM 节点**；滚动 P95 **≤ 8–12 ms**；切会话首帧 **≤ 16 ms**；增量冻结块 $O(1)$ 解析；离屏抑制后台 CPU **≤ 2%** | **300x–450x** DOM 节点削减；**~200x** 切会话首帧提速；**15x–22x** 帧率与后台 CPU 优化 | `web/src/components/tone/chat-thread.tsx` · `web/src/components/tone/ai-stream.tsx` · `web/src/components/tone/stream-markdown.tsx` · `web/src/components/tone/reasoning-panel.tsx` |
| **5. 跨端状态一致性、防丢字与防串台** | Web/iOS/Android `loadMessages()` 硬覆盖实时流，弱网切页丢字率 **3%–12%**；乐观发送 ID 替换 **100% 重建闪跳**；裸 `toolCallId` 遇 DeepSeek `call_0` 跨轮串台 | 四端统一 `ThreadStateLedger`（持证删除 + `entryFence` + 10m `VanishGuard` 自愈）**0.00% 丢字**；`SendKey` 稳态键 **0% 闪跳**；网关 `DedupeToolCallIDs` + 前端四元组 Key **0 串台** | 弱网丢字、重连假完成通知、双次浮入与 `call_0` 串台 **结构性清零（∞）** | `fdbase-ios/Sources/FeatureChat/ChatViewModel.swift` · `fdbase-android/feature/chat/.../ChatViewModel.kt` · `web/src/components/tone/tool-call-card.tsx` |
| **6. Prompt Cache 命中率与跨源聚合推理** | 动态记忆/Skill/摘要拼入 `messages[0]` 致 Prefix Cache 命中率 **`0%`**；跨表/本体分析需 **8–15 轮 / 50k–150k Tokens** 肉眼聚合；Anthropic 签名失配 `400` 死锁 | 四层单调前缀 + `messages.content_json` 原字节重放 + 单调 `activeTools` 自愈：**Cache 命中率 `70%–90%`**；Layer 0 `internal/platform/qjs`（32 MiB Wasm）只读 PTC 压缩至 **1–2 轮 / 5k–15k Tokens**；`ThinkingBindingLedger` **0 死锁** | **5x–10x** 推理轮数与 Token 压缩；单任务综合 API 账单成本下降 **~10x–28x** | `server/internal/runtime/agent/gateway_prompt.go:118-198` · `server/internal/runtime/agent/compaction.go` · `server/internal/modules/workflows/dag_sandbox_qjs.go:1-195` |
| **7. 512 MB 并发流密度与退化死循环止损** | `GatewayRunner` 误扣 `KindPi`（`384 MiB`→独占 `352 MiB` 池），512 MB 容器仅跑 **1 路并发 Run**；推理复读/重复报错工具/16 KiB 参数崩坏烧穿整轮预算 | 拆分 `KindGatewayRun`（`2 MiB`）/ `KindCompaction`（`4 MiB`）/ `KindQJS`（`32 MiB`）：同机承载 **32–50 路并发流 + 100+ SSE 观众**（常态峰值 RSS `≤ 190 MiB`，极限满载 `≤ 302 MiB`）；三大 `0 allocs/op` 纯 Go 熔断器 + 四层看门狗 | **32x–50x** 单机并发流吞吐密度；退化死循环无效 Token 浪费 **拦截 99%+（→ 0）** | `server/internal/runtime/agent/service.go:530` · `server/internal/platform/memory/admission.go:19-25,166-178` · `server/internal/runtime/agent/gateway_runner.go:118-358` |

---

## 2. 决策结论：五大正交吸收支柱

正式确立 FDBase **五大 Agent 交互与智能体引擎正交吸收支柱** 及 **三项显式物理硬预算**（512 MB RAM 并发内存预算、Web 主包 `≤ 200 KB gzip` 预算、Desktop Electron 主进程 `< 3,000 LOC` 预算）。全部吸收项严格遵循 **Spec-Driven 洁净室原创实现（Clean-Room）**，零新增外部有状态中间件（零 Redis / 零 SQLite / 零 Bun / 零 `goja`），零突破 L1–L5 架构棘轮。

---

### 2.1 支柱 1：零摩擦人机共驾交互面

在严守 Tone UI v1.3（100% `--tone-*` 变量、零 `#hex`/`rgba()`、零静息 `infinite` 呼吸动效、零 `@radix-ui`、零 `transition-all`）与 HCI v2.0（S0 零工程黑话、错误统一经 `presentError` 转译）的前提下，将 `TonePromptComposer`、`ToneApprovalCard`、`ToneTokenMeter` 及新增 `ToneClarificationCard` 升级为工业级零摩擦人机共驾界面。

#### 1. 原子级 `@` Ontology/KB/Table 芯片、物化/反物化与 `DECISIONS #20` 最小交集过滤

1. **全领域原子令牌契约（向后兼容扩展 `web/src/components/ui/prompt-composer.tsx`）**：
   - 将 `ToneMentionKind` 从原有 5 类扩展至 10 类企业资产：`"file" | "kb_doc" | "table" | "table_record" | "ontology_type" | "ontology_obj" | "skill" | "command" | "plugin" | "agent"`。
   - 每条会话草稿独立维护原子令牌映射表 `DraftRefToken[]`（字段：`alias`、`kind`、`uri`、`entityId`、`origin: "mention" | "drop" | "quote" | "unmaterialize"`）与 UTF-16 区间索引 `ComposerTokenSegment[]`。
   - **重名消歧（`allocateDraftRefAlias`）**：相同 `uri` 直接复用已有 `alias`；同标签不同 `uri` 自动编号为 `订单表`、`订单表 2`、`订单表 3`，草稿框内**永远只展示清爽人话 `@订单表 `**，绝不在编辑态裸露 `fdb://...` 协议串（S0 零黑话）。
2. **发送前双轨物化（`materializeComposerDraft`）与编辑重发反物化（`unmaterializeDraftForComposer`）**：
   - **发送物化**：按最长前缀优先与词边界校验，将文本层中的 `@alias` 物化为 Markdown 可溯源格式 `@[alias](fdb://...)`，同时在请求体结构化字段 `context_refs: DraftRefToken[]` 中同步提交完整实体载荷，后端直接按结构化字段鉴权拉取，零正则误判。
   - **编辑/回溯反物化**：当用户点击「编辑重发」、按 `ArrowUp` 回溯历史提问或应用提示词优化结果时，自动将 `@[alias](fdb://...)` 还原为 `@alias ` 并重建 `DraftRefToken[]` 映射，杜绝芯片退化为原始链接文本。
3. **零 ContentEditable 的轻量 `<textarea>` 叠层胶囊与原子退格**：
   - 保持纯 `<textarea>` 架构（零富文本编辑器包体积膨胀），通过同字体、同字号、同 `line-height` 的 `aria-hidden="true"` 镜像背景层为 `@alias` 绘制 `--tone-bg-subtle` + `--tone-border` 圆角胶囊与资产图标。
   - 在非 IME 组词且无选区（`selectionStart === selectionEnd`）时拦截 `Backspace`（光标位于 `seg.end` 或紧邻单空格时一次性整枚删除 `[seg.start, seg.end + trailingSpace]`）与 `Delete`（光标位于 `seg.start` 时整枚删除），同步回收孤立 `DraftRefToken`。
4. **`120ms` 防抖跨源检索与公开 `#频道`（`DECISIONS #20`）强制收敛**：
   - 支持 `@关键词` 全源检索与 `@kb:` / `@table:` / `@obj:` / `@skill:` 定向前缀过滤，防抖常量 `MENTION_DEBOUNCE_MS = 120` 配合 `AbortController` 取消在途旧请求；多 Agent 房间内当前房间可用 Agent 自动置顶。
   - **后端 Fail-Closed 权限铁闸**：检索接口 `GET /api/v1/context/refs/search?q=...&space_slug=...&channel_visibility=public|private` 在私有会话按当前 `Principal` 执行 Space ACL + 行级 OSP + 列级 PSP 脱敏；一旦处于**公开 `#频道`（`visibility = 'space'`）**，无论输入者是否为组织 Owner/Admin，后端强制将检索主语收敛为最小公共可见交集 **`$caller_principals = ['space:<space_id>']`**，物理剔除任何仅个人或受限角色可见的私密文档/表/Ontology 实例，并在候选面板顶部温和提示「仅显示本空间全员可见的资料」。

#### 2. 五源合一 `/` 斜杠菜单、O(tail) CJK 扫描与四重 IME 免疫守卫

1. **五源合一分层排序**：单菜单统一聚合 5 类指令源并按优先级稳定排序：
   - Group 1 `builtin`：`/compact`（整理对话记忆）、`/side`（打开只读旁聊）、`/plan`（切换只读规划模式）、`/new`、`/clear`；
   - Group 2 `skill`：当前空间已启用 `SKILL.md`（`/skills:<slug>`）；
   - Group 3 `prompt`：个人与空间高频提示词模板（`/prompts:<name>`）；
   - Group 4 `agent`：当前引擎/协作房间专属指令（`/agent:<cmd>`）；
   - Group 5 `plugin`：`ui-manifest` 已授权扩展命令（`/ext:<slug>:<cmd>`）。
2. **O(tail) 光标尾段触发扫描（兼容 CJK 全角空格 `\u3000`）**：
   - 严禁每次击键对数万字长草稿做全文正则匹配；仅截取光标前最后一个空白符（含 ASCII 空白与中文全角空格 `\u3000` / Unicode `\p{Z}`）之后的尾段 `tail` 匹配 `/(?:^|[\s\u3000\p{Z}])\/(\S*)$/u` 与 `/(?:^|[\s\u3000\p{Z}])@([^\s\u3000/@]*)$/u`。
   - 键盘导航除方向键、`Enter`、`Tab`、`Esc` 外，原生支持 macOS 习惯 `Ctrl+N` / `Ctrl+P` 与 `Shift+Tab`。
3. **四重 CJK / IME 免疫守卫（`useImeGuard`）**：
   - 针对 macOS Safari / Chromium WebKit 中文拼音与日文输入法中 `compositionend` 早于选词确认 `keydown(Enter)` 1 帧到达导致误发消息的顽疾，建立统一 `useImeGuard` Hook，同时检查四项条件：
     ① `composingRef.current === true`；② `e.nativeEvent.isComposing === true`；③ `e.nativeEvent.keyCode === 229`；④ `e.key === "Enter" && performance.now() - lastCompositionEndRef.current <= 16`（`IME_POST_COMPOSITION_GUARD_MS = 16`）。
   - `Enter` 发送、`/` 与 `@` 菜单上屏、原子退格、Ghost `Tab` 上屏、澄清卡 `1–9` 直答与审批拒绝理由回车**全部强制前置 `isBlockedByIme(e)`**，且组词期间暂停远程 `@` 防抖查询。

#### 3. 生成中 Queue / Steer 实时回执与前台子代理让路体验

当会话处于 `STREAMING` 或 `WAITING_APPROVAL` / `WAITING_CLARIFICATION` 时，Composer **永不锁死禁用**，允许用户随时输入并发指令：

- **`Steer`（默认 `Enter`，「立即纠偏」）**：调用 `POST /api/v1/agent/runs/{run_id}/steer`（`mode: "steer"`，携带 `client_send_key` UUID 幂等键）。消息流立即渲染带「纠偏待注入…」微徽章的用户气泡（收到 SSE `steer.queued`），并在当前推理步结束边界平滑转为正式已接纳态（收到 `steer.folded`）；若父 Run 正阻塞等待前台子代理，前端同步收到 `subagent.promoted` 将子代理卡片无缝切换为「已转入后台继续运行」，主对话秒级响应新指令。
- **`Queue`（`Alt+Enter` 或点击发送旁队列按钮，「排队追问」）**：以 `mode: "queue"` 提交，不打断当前工具批次与挂起审批，在 Composer 上方展示紧凑待办队列条（支持拖放重排、撤回编辑或一键升级为立即 Steer），待本回合完整收尾前自动续接。

#### 4. 游戏级微交互防误触状态机与诚实 Context Gauge

全部微交互时序常量唯一收口至 `web/src/lib/tone-ux-timings.ts`，禁止魔法数字散落：

| 常量标识符 | 精确数值 | 状态机语义与防误触机制 |
| :--- | :---: | :--- |
| `STOP_PATIENCE_MS` | `10_000 ms` | 显式点击 `Stop` 或按 `Esc` 后进入 `STOPPING`（「正在停止…」防重复连击），最长等待 10s 超时解锁可重按，配合后端 `CancelRun` 闭环确认。 |
| `STOP_SEND_GUARD_MS` | `500 ms` | 用户显式点击 `Stop` 且流终止变回 `Send` 按钮后的**指针免疫窗口**；500ms 内鼠标/触摸点击 `Send` 静默吞掉，**键盘 `Enter` 不受阻拦**。 |
| `NATURAL_END_GUARD_MS` | `350 ms` | 流自然生成完毕、`Stop` 自动变身 `Send` 后的**指针郊狼时间窗口**；彻底消灭「想点停却在最后一毫秒点成发送草稿」，**键盘 `Enter` 不受阻拦**。 |
| `COMPOSER_TYPING_IDLE_MS` | `1_500 ms` | **双向打字静止守卫**：① 用户正在 Composer 打字（距上次击键 `< 1500ms`）时新弹出的审批卡自动记入 `heldApprovalIds`，此时按 `Enter` 发送消息绝不误触发 Redirect 拒批；② 静止满 `1500ms` 且输入框为空才激活澄清卡 `1–9` 数字键与审批键盘动作。 |
| `HITSTOP_MS` | `45 ms` | 高承诺动作（批准/拒绝审批、提交澄清卡）点击后执行 `45ms` 确认顿挫帧（`prefers-reduced-motion` 下自动 `0ms`），随后平滑收束卡片。 |
| `APPROVAL_RPC_TIMEOUT_MS` | `15_000 ms` | 审批/澄清乐观收束后的 RPC 超时阈值；超时或 `400/403` 自动回滚回待处理态并经 `presentError` 提示，遇 `409 ErrAlreadyDecided` 直接静默对齐终态。 |
| `MENTION_DEBOUNCE_MS` | `120 ms` | `@` 跨源检索输入防抖窗口。 |
| `SUBMENU_COYOTE_GRACE_MS` | `160 ms` | 级联子菜单斜向移动安全三角形宽限期。 |
| `IME_POST_COMPOSITION_GUARD_MS` | `16 ms` | WebKit/Safari `compositionend` 后尾帧选词 `Enter` 拦截窗口。 |

配套四项高频效率微交互：
- **Type-to-Focus + 任意位置粘贴**：无弹窗、无活跃输入焦点、无文本拖选复制动作时，在对话区直接敲击可打印字符或按 `⌘V`/`Ctrl+V`（支持剪贴板截图/文件直传），自动聚焦 Composer 并追加至末尾。
- **20 层 `⌘Z` 附件误删撤销**：每会话维护容量 `20` 的 `removedAttachmentUndoStack`（记录 `{ attachment, index, draftTextSnapshot }`）；仅当草稿文本与删除瞬间快照一致时拦截 `⌘Z` 原位救回误删附件，不干扰原生文本撤销栈。
- **无浏览器冲突的草稿暂存栈（Stash）**：仅当焦点位于 `TonePromptComposer` 内时拦截 `⌘S`/`Ctrl+S`（不污染全局网页快捷键），同时提供零冲突 `Alt+Shift+S` 与工具栏低噪暂存按钮（按组织/用户隔离持久化 `fdbase:composer-stash:v1`，上限 20 条；空草稿且栈内仅 1 条时一键秒回填，多条弹出键盘选择浮层）。
- **Ghost 追问 `Tab ⇥` 上屏与诚实 Context Gauge**：完全空闲态下将首条推荐追问渲染为动态 `placeholder`（`${firstSuggestion}   Tab ⇥`），按 `Tab` 零重排上屏。升级 `ToneTokenMeter` 为诚实触发线公式 `computeHonestCompactTriggerPct = min(configuredCompactPct, floor((contextWindow - outputReserve) / contextWindow * 100), floor(agentCompactWindow / contextWindow * 100))`——**L0**（`< 50%` 默认静默隐藏，`≥ 50%` 仅显露单色圆环与「记忆充足 / 记忆较满 / 即将自动整理」人话，零 `k`/`t/s`/`$`）；**L1** 展示带真实自动整理刻度的进度条与「立即整理对话记忆」按钮；**L2**（`ToneL2Disclosure`）100% 保留分项 Token、Prompt Cache 命中率、吞吐与预估成本。

#### 5. 流内双模式 HITL 审批卡 + Ontology `SimulateScenario` What-If 推演预览

严格对齐 `server/internal/core/approvals/self_approval.go:44-85`、`core/approvals/service.go` 与 `ADR-0014` 个人/企业双模式零信任矩阵：

| 组织模式与角色上下文 | 后端 L1 权威策略（`core/approvals`） | 流内 `ToneApprovalCard` 交互约束 | 绝对禁止红线 |
| :--- | :--- | :--- | :--- |
| **`enterprise` 模式（或活跃审批人 `> 1`）**，当前用户为发起人（`requested_by == actor`），风险 `high`/`critical` | 强制拦截返回 `403 ErrSelfApprovalForbidden` | 禁用批准按钮，L0 显示「需由其他具备审批权限的同事复核确认」；仅开放「提醒审批人 / 复制链接 / 暂缓并指导修改」 | 严禁提供自批绕过入口；严禁渲染 `allow_always` |
| **`enterprise` 模式**，当前用户为合法其他审批人（命中 `approver_roles` / L1 `abac_attrs`） | `WHERE id = $1 AND status = 'pending'` 原子条件更新 + 16 分片同步审计落账 | 展示完整 What-If 影响面预览 + 「批准执行」（`45ms` Hitstop）+「暂缓并指导修改（Deny With Reason）」 | 高危写操作永不支持免审放行 |
| **个人模式（`opc` && `activeApprovers == 1` && `role == "owner"`）** 高危自批 | 未带 `self_confirm_ack: true` 返 `400 ErrSelfApprovalConfirmationRequired`；确认后放行并记 `single_owner_self_approved: true` | 点击「允许执行」后就地展开显式二次确认区，用户主动确认后携带 `self_confirm_ack: true` 提交 | 严禁前端静默默认勾选 `self_confirm_ack`；严禁跨出单人 `opc` 模式 |
| **低/中风险工具调用**（仅 `confirm_write` 会话级确认） | L1 审批或运行时单次确认 | 仅当服务端显式下发 `session_grant_allowed: true` 且非企业高危时可勾选「本次对话内允许此类只读/低险操作」（底层一律按单次可控账本转化，支持随时收回） | 严禁向外部引擎透传全局永久 `allow_always`；严禁放宽 `AgentPolicy` 下限 |

- **零写入 `< 1 ms` Ontology What-If 影响面集成**：创建 Ontology 变更类审批单前，经 L2 依赖倒置接口 `contracts.ApprovalImpactPreviewer` 自动调用 `ontology.Service.SimulateScenario`（内存 `ScenarioOverlay`，0 DB 写入，100% 遵循 OSP/PSP 字段掩码），将预览写入 `approval_requests.context_summary["impact_preview"]` 与 SSE `approval.required` 载荷：
  - **L0**：一句人话影响摘要（「预计更新 **3 条** 客户授信记录，涉及字段：信用额度、风控等级；无数据删除」；若 `valid === false` 直接标红规则冲突并禁用批准）；
  - **L1**：前 3 条对象的 `原值 → 新值` 对比表（PSP 受限列显示「已脱敏保护」）；
  - **L2**：完整 `changes` JSON、`action_slug`、`approver_roles` 与 `simulated_ms`。
- **`Deny With Reason` 纠偏回流与全端无闪烁消卡**：点击「暂缓并指导修改」展开内联输入框（受 `useImeGuard` 保护），提交时同步执行 `POST /api/v1/approvals/{id}/decide`（`decision: "rejected", note: reason`）与 `POST /api/v1/agent/runs/{run_id}/steer` 将拒绝理由直注 Agent 上下文重新规划。后台 Sticky 通知仅由实时 SSE `approval.required` 且当前会话不在可视焦点时触发（重连历史列表零轰炸）；收到跨端 `approval.decided` 时**先写本地 `resolvedByApprovalId[id]` 乐观决议缓存再移除 `pendingApprovals`**，实现全端 `< 200 ms` 零空白闪烁平滑消卡。

#### 6. `ToneClarificationCard`（结构化澄清卡）与 `1–9` 数字键直答

将「业务口径歧义澄清（`ask_user_question`）」与「L1 合规风险审批（`core/approvals`）」彻底物理隔离：澄清状态仅挂在 `runtime/agent` 的 `waiting_clarification` 相位（持久化于 `agent_runs.runner_meta.pending_clarify`），**仅发起该 Run 的用户本人（`caller.UserID == run.TriggeredByUserID`）有权回答**，零审批表污染：

- **推荐项智能徽章与原始值保真**：自动识别并剥离 `"(Recommended)"`、`"(recommended)"`、`"（推荐）"`、`"(推荐)"`、`"（推薦）"`、`"（おすすめ）"` 等后缀渲染为温和 `ToneBadge`，但提交 `answers` 时**逐字回传原始 `option.label` / `option.id`**，确保模型侧精确匹配。
- **`1–9` 零鼠标直答**：当 `composerEmpty === true`、非 IME 组词、无修饰键、焦点不在自定义补充框且距上次 Composer 击键 `≥ 1500ms` 时，按 `1–9` 直接选中对应选项（或跳入最后一项「其他补充…」），按 `Enter` 自动翻至下一题或在末题经 `45ms` Hitstop 提交 `POST /api/v1/agent/runs/{run_id}/clarify/{question_id}`，按 `Esc` 折叠为单行「稍后回答」胶囊。
- **动态视口限高与意外中止草稿自动返还**：卡片贴合放置于 Composer 正上方，选项区限高 `max-height: clamp(132px, min(calc(100vh - 430px), 36vh), 320px)`；若用户在「其他补充…」中填写了半截文字而此时 Run 被中止、超时或被 Steer 覆盖卸载，卡片在 `unmount` 时自动将未提交文本以 `\n\n` 追加返还至主 Composer（绝不覆盖主框已有草稿）并温和提示「提问已结束，已为你保留刚才输入的内容」。

---

### 2.2 支柱 2：60fps 长轨迹渲染管线、旁聊工作台与跨端 `ThreadStateLedger`

#### 1. 单消息子行级视口裁剪（`SubRowViewportCuller`）与 RAF 离屏抑制管线

1. **双层视口裁剪（外层复用既有能力 + 内层零新依赖子行裁剪）**：
   - 外层消息流保持既有窗口化与 `.tone-chat-msg-item` `content-visibility: auto`（多维表等独立大数据视图继续使用仓库已内置的 `@tanstack/react-virtual`，**零新增任何第三方虚拟列表 npm 包**）。
   - 针对包含 100–2,000 个工具调用与 Markdown 块的超长单条 Assistant 消息，新增纯 TypeScript `web/src/components/tone/subrow-viewport-culler.ts`：
     - **核心参数**：视口上下缓冲边距 `SUBROW_CULL_MARGIN_PX = 400`、全局测量高度缓存 `SUBROW_HEIGHT_LRU_MAX = 20_000`（内存 `< 1.5 MB`）、未测量行初始高度预估 `MSG_ROW_ESTIMATE_PX = 240`。
     - **切回尾部首帧零构建（`atEndFreshOpen`）**：当切入历史长会话且视口锚定底部时，对 `lastBottomOffset < -400px` 且容器宽度未变的上方离屏子行，首帧直接按 `SubRowHeightLRU` 缓存高度渲染轻量占位 `<div style={{ height }} data-culled-row={key} />`，将 300 次编辑工具会话的切换耗时从 `3.0–4.5 s` 压至 **`≤ 16 ms`（1 帧直出）**，2,000 次工具调用活跃 DOM 压制在 **`≤ 200` 节点**。
     - **`⌘F` / `Ctrl+F` 页内搜索无缝解裁**：监听 `Mod+F` 与浏览器原生 `beforematch` 事件，置 `findInPageOpen = true` 在 1 帧内解裁保证原生页内查找 100% 命中，关闭搜索后恢复裁剪。
2. **流式缓冲物理隔离、RAF `16.6ms` 合批与三级离屏抑制**：
   - 废除 `useToneAiChat`（`web/src/components/tone/ai-stream.tsx`）与 Android `ChatViewModel.kt` 中每个 Delta 复制整条消息列表的做法，对齐 iOS `StreamingTurnBuffer.swift` 建立独立 `StreamingTurnStore`：流式期间历史消息列表引用恒定不变，历史气泡重渲染次数严格为 **`0`**。
   - **三级刷新节流**：① 前台激活会话按 `requestAnimationFrame`（`16.6ms`）单帧合并所有 `text_delta`/`thinking_delta`/`tool_update`；② 前台非激活后台并发流降频至 **`500ms` 静默合批**（仅更新内存累加器与侧边栏 Working 状态）；③ 浏览器标签页隐藏（`document.visibilityState === "hidden"`）时**完全暂停 DOM Flush**，切回前台瞬间单帧提交最新快照，将 4 路并发后台流单核 CPU 从 `25%–45%` 压至 **`≤ 2%`**。
3. **增量闭合块冻结 Markdown（$O(1)$ 均摊）、共享时钟与节流 Mermaid SVG Morphing**：
   - `stream-markdown.tsx` 拆分为不可变 `frozenBlocks[]`（`React.memo` 永久锁定已闭合段落、围栏代码块与表格）+ 尾部 `< 1 KB` `activeTailRaw`，每次 RAF 仅解析活跃尾段，彻底根治 20 KB 长回复的 $O(N^2)$ 尾段掉帧。
   - 移除 `reasoning-panel.tsx` 中每面板独立的 `setInterval(..., 100)`，统一订阅全局单例 `SharedTickClock`（前台 `250ms` 跳秒，离屏自动挂起）。
   - 流式 Mermaid 图表编译节流至每 **`250ms`** 最多一次（未闭合语法保留上一帧合法 SVG 零红框闪烁），并按顶层 SVG 元素确定性身份键执行 **`200ms` `cubic-bezier(0.33, 1, 0.68, 1)`** 中心位移与等点折线插值过渡（`prefers-reduced-motion` 或节点 `> 120` 自动跳过动画原子替换）。
4. **双端防 `call_0` 串台（网关确定性重命名 + 四元组渲染 Key）**：
   - 针对 DeepSeek 等 OpenAI 兼容模型跨轮从 `call_0` 重新编号引发的卡片互相劫持事故：服务端 `core/gateway` 入站与历史重放统一执行 `DedupeToolCallIDs`（跨轮碰撞确定性重写为 `call_0_dup_N` 并同步绑定 `tool_result`）；四端 UI 统一使用联合键 `buildToolPartKey = "${runId}::${messageId}::${partIndex}::${toolCallId}"`。

#### 2. Activity Rail 5 阶段语义折叠、6 类独立跳出、`150ms` Snap 折叠与 Minimap 沉淀

1. **5 阶段 Activity Rail 语义归组**：将连续思考与常规工具调用自动归并为紧凑可折叠阶段轨，告别几十张散装工具卡刷屏：
   - `thinking`（「思考中…」→「思考了 N 秒」）；
   - `exploring`（`kb_search`/`table_list`/`table_query`/`ontology_graph_query`/`file_read`/`WebSearch` 等 →「查阅了 N 项资料」）；
   - `making`（`file_write`/`table_mutate`/`Edit`/`Write` 等 →「修改了 N 处内容 `+X -Y`」）；
   - `running`（`run_analysis_script`/`sandbox_exec` 等 →「运行了 N 次分析/命令」，终端输出按 `64 KiB` 尾部环形截断）；
   - `generic`（其他 MCP / 插件工具 →「执行了 N 次工具调用」）。
   - **钉开与切分规则**：阶段内含待审批项时强制 `pinned = true` 钉开；遇到中途压缩边界（`context.compacted`）或图片输出时自动切段；携带 `parentToolCallId` 的子代理工具归入父 `spawn_subagent` 卡片内嵌渲染。
2. **6 类高决策块强制独立跳出（Standalone Breakout）**：① `ToneApprovalCard`（L1 HITL 审批卡）；② `ToneClarificationCard`（结构化澄清卡）；③ `spawn_subagent` 子代理任务卡；④ `ToneArtifactCanvas` / L1 `ToneIR` 可视化交付物；⑤ `ToneInlineReview` 行内句级审阅卡；⑥ 崩溃/重启恢复胶囊（`metadata.isRecoveryInjected === true` 折叠为单行「已从上次中断处继续」，绝不渲染为伪造用户气泡）——以上 6 类永不埋入折叠轨。
3. **一键 `150ms` Snap 防雪崩折叠、回合尾栏与时间轴 Minimap**：
   - 点击回合级「全部折叠/展开」时开启 **`150ms` Snap 窗口**（窗口内 `ToneCollapse` 动画时长强制置 `0`），并在 `useLayoutEffect` 中按触发按钮视口 `top` 差值瞬时补偿 `scrollTop`，按钮稳停鼠标正下方零跳动；流式期间折叠自动被本轮后续新到达工具块继承。
   - 回合尾部 `ToneSourcesBar` 自动聚合引用溯源与本轮变更文件 `diffstat`，并在 `hasTool && !isStreaming && wallMs >= 1000` 时提供单行 L1 耗时摘要与 L2（TTFT / 流式耗时 / 阶段分布 / Prompt Cache 命中率）展开明细。
   - 消息数 `> 5` 时右侧浮现轻量时间轴 Minimap（最大高 `320px`，**仅在悬停刻度时懒提取 260px 预览摘要，首帧 0 正则开销**），支持多选回合一键「打包引用」或生成 `LivingKbProposalDraft`（强制锁定 `reviewGate: "ADR-0007-S5"`、`status: "pending_human_review"` 打开人工审阅抽屉，**严禁未经人工确认直写 Living KB**）。

#### 3. `/side` 懒分支只读旁聊工作台与 Attention-First Open Pinning 侧边栏

1. **`/side` 懒分支只读旁聊（Side Chat）**：
   - **三路唤起**：输入框 `/side <问题>`（或 `/btw <问题>`）、快捷键 `⌘⌥S` / `Ctrl+Alt+S`、以及消息划词滚随浮条点击「旁聊追问」（**CJK 友好阈值 `minChars = 1`**，中文单字/双字词即可划词；Diff 选区不含删除行时引用精确新行号 `path:L12-L18`，含删除行时自动提取带 `+`/`-` 的 unified diff；旁聊内部禁用再次开启嵌套旁聊）。
   - **懒分支（Lazy Branch）与视野裁剪（`skipBase`）**：打开旁聊面板仅创建前端虚拟草稿键 `__side__:<parentThreadId>`（0 后端垃圾空分支），直至首次发送时才以主线程当前最新消息作为 `baseMessageId` 原子创建分支会话；列表默认隐藏 `baseMessageId` 之前的主线历史，保持侧栏极简专注。
   - **默认只读安全态（`mode: "plan"`）与一键 `Bring back`**：旁聊默认锁定 FDBase 标准 `mode: "plan"`（只读规划模式，物理拦截一切写表/改本体/外发副作用工具，仅用户显式打开侧栏顶部「允许执行操作」开关才切为 `execute`）；旁聊结论底部提供「带回主对话（Bring back）」，一键封装为结构化引用胶囊插入主会话 Composer。
2. **Attention-First 三分区侧边栏与 Open Pinning 防误点钉住**：
   - 全端会话列表按注意力优先级划分为三区：**`Needs you`**（待审批、待澄清、异常需重试）→ **`Working`**（流式生成中或后台子代理运行中）→ **`Settled`**（已归档静默会话）。
   - **Open Pinning 原地钉住状态机（`resolveDisplaySection`）**：当用户正在阅读的活跃会话位于 `Working` 区且恰好生成结束自然降级为 `Settled` 时，**原地钉在 `Working` 区不移动**，彻底消除列表突然上移塌陷导致的相邻会话误点；待用户主动切换到另一会话时才解除钉住归位（反之若从 `Settled` 升权至 `Working` 或 `Needs you` 则立即上浮生效）。

#### 4. 四端统一防消失状态机 `ThreadStateLedger`（六大黄金不变量）

在 Web（`web/src/components/ui/thread-state-ledger.ts`）、Desktop、iOS（`ChatViewModel.swift`）与 Android（`ChatViewModel.kt`）全面落地完全同构的有界（`LEDGER_MAX_ENTRIES = 1000`）状态对账账本，焊死六条不可违背的黄金不变量：

1. **删除必须持证（Removal With Proof）**：任何 HTTP 历史列表拉取、断线重连快照或缓存刷新，**严禁删掉客户端已有消息**，除非满足二选一：① 该 `messageId` 已登记在 `tombstones`（用户显式删除或撤回）；② 快照的**请求发起时间戳**严格晚于该消息最后一次实时流写入时间（`fetchRequestedAt > liveWriteTime`，必须取请求发出前打点的 `requestedAt` 而非响应到达时间）。违背条件缺失的在途实时消息由 `mergeHeldMessage` 按原相对锚点位置精准插回（绝不盲目追加到正在流式输出的 AI 回复下方），外加 10 分钟窗口 `VanishGuard` 终检自愈与遥测告警。
2. **元数据补丁零碰消息数组（Metadata-Only Patch Isolation）**：会话自动命名、模型切换、未读游标推进等元数据事件仅浅拷贝更新会话头信息，严禁替换或重置 `messages` 列表。
3. **路由进入栅栏（`entryFence`）**：每次切入 `threadId` 立即打点 `entryFence = Date.now()`，任何 `fetchRequestedAt < entryFence` 的跨会话迟到回包直接丢弃，并用 `lastAppliedFetchStamp` 结合 8 行真值表 `decideSnapshotApplication` 阻止陈旧缓存重复覆盖。
4. **一次性新建握手（One-Shot `newChatHandshake`）**：新建会话首条乐观消息保护按 `entryFence` 严格一次性生效，防止切走再切回时锁死单条旧快照。
5. **发送身份稳态键（`SendKey` Identity）**：全端列表渲染 Key 统一绑定 `sendKey(msg) = msg.metadata?.optimisticId || msg.id`（经 4 阶段 `mergeMessageIntoThread`：精确 ID → `optimisticId` 认领 → `(depth, role)` 遗留认领 → `slotId` 分支替换并记入 `pathDropped`），实现乐观气泡转服务端正式 ID **零组件卸载、零双次入场动画**。
6. **`reason: "reset"` 静默同步红线**：WS/SSE 重连状态校准帧携带 `reason: "reset"` 时仅更新运行态布尔集合，**严禁触发**回合完成通知、未读红点、侧边栏活动置顶或自动朗读副作用。

---

### 2.3 支柱 3：L2 实时流式/Steer/Clarify 协议与五段式防退化 Runtime

#### 1. L2 新增 3 个核心流式与交互控制端点完整契约

在现有 `server/internal/api/agent/routes.go` 已注册的 5 个核心端点（`POST /api/v1/agent/runs`、`GET /api/v1/agent/runs`、`GET /api/v1/agent/runs/{run_id}`、`POST /api/v1/agent/runs/{run_id}/cancel`、`POST /api/v1/agent/runs/{run_id}/sync`）及管理端 `kill-switch` 之上，严守 **`arch_boundary_test.go` Rule 8**（`api/agent` 零 `pgx`、零 `internal/modules/*`、零 `internal/compose/*` 导入）新增 **3 个 L2 标准端点** 与 **3 条内部 HA HMAC Peer 路由**：

| 端点方法与路径 | 挂载方式与鉴权门禁 | 请求契约（Query / Header / JSON Body） | 响应与核心状态机语义 |
| :--- | :--- | :--- | :--- |
| **`GET /api/v1/agent/runs/{run_id}/events`** | `Handler.RegisterRaw(r chi.Router, _ httpx.StreamingMounter)` 原生 `http.Flusher` 流（绕过 Huma 整包缓冲）；校验 `requireRunAccess(PermRead)` + 会话可见性 | Header: `Accept: text/event-stream`、可选 `Last-Event-ID: <uint64>`（或 Query `?after_seq=<uint64>`） | Content-Type `text/event-stream`；读取 `OwnerNode` 内存双重有界 `RunEventRing`（`≤ 256 帧` 且 `≤ 256 KiB`）：<br>• `after_seq == 0`：首帧推 `run.snapshot` 后无缝接实时流；<br>• 命中环窗口：零丢失补齐 `(after_seq, newestSeq]`；<br>• 落后超 `256 KiB`：先推 `buffer.gap` + 最新 `run.snapshot` 再续流；<br>• Run 已终态不在内存：回退 PG 合成 `run.snapshot` + `run.done` 闭合；<br>• 每 `15s` 空闲发 `: keepalive <ts_ms>`；跨副本经 `ha.SignRequest` 零缓冲直连 `GET /internal/ha/runs/{run_id}/events`。 |
| **`POST /api/v1/agent/runs/{run_id}/steer`** | `RegisterHuma` OpenAPI 3.1；校验 `requireRunAccess(PermWrite)` + **仅发起人 `TriggeredByUserID` 或 Org Admin 可调用** | `{ "client_send_key": "uuid", "content_md": "...", "mode": "steer" \| "queue", "context_refs": [...], "mentions": [...], "attachments": [...] }` | 返回 `{ run_id, steer_id, message_id, message_seq, mode, deduplicated, queue_depth, cancelled_approval_id, promoted_subagent_ids, disposition }`：<br>• **双层幂等**：会话态写 `external_message_id = "steer:"+run_id+":"+client_send_key` 唯一去重，无头态走 64 槽内存环去重；<br>• **相位 A（流式/单步工具中）**：不强杀在途 HTTP 流，步末跳过同批未启动工具（填入配对合成 `tool_result`）并立即折叠 Steer；<br>• **相位 B（等待前台子代理）**：自动将前台子代理晋升后台（推 `subagent.promoted`），主线程秒级折叠响应；<br>• **相位 C（`waiting_approval`）**：经 `PendingApprovalCanceller` 调 `core/approvals.Service.CancelWithReason` 原子将 `pending` 置为 `status='cancelled'`、`decision_note='cancelled_by_steer'`（**零改 DDL CHECK 约束，且绝不自动批准任何写操作**）；<br>• **相位 D（刚入终态）**：返 `409 Conflict`（`disposition: "run_already_terminal"`），前端复用同一 `client_send_key` 自动转新 Run，零吞消息。 |
| **`POST /api/v1/agent/runs/{run_id}/clarify/{question_id}`** | `RegisterHuma` OpenAPI 3.1；**常量时间严格校验仅发起人本人** `subtle.ConstantTimeCompare(caller.UserID, run.TriggeredByUserID) == 1`（非发起人一律 `403`） | `{ "client_send_key": "uuid", "answers": { "scope": ["q4_east"] }, "custom": { "note": "..." }, "skipped": false }` | 返回 `{ run_id, question_id, status: "answered" \| "already_answered" }`；唤醒 `OwnerNode`（跨副本走 `POST /internal/ha/runs/{run_id}/clarify/{question_id}`）上挂起的 `ask_user_question` 协程，调用 `watchdog.ExitUserWait()` 满血恢复活跃流计时并推送 `clarify.answered` 帧；若发起人在挂起期直接发 `/steer`，自动以 `{"answered_via_steer": true}` 闭合并同歩折叠 Steer。 |

#### 2. 总体架构图与跨副本全链路交互时序图

```mermaid
flowchart TB
  subgraph Clients["四端统一交互层 (共享 ThreadStateLedger 与 SendKey)"]
    WebCopilot["主壳 CopilotDrawer (⌘J 懒加载 · 默认 mode=plan)"]
    HubChat["workspace-hub-chat (Tier 1.5 trusted_esm · Apache-2.0)"]
    DesktopQA["Desktop Quick Ask (Electron < 3,000 LOC + Rust edge-core)"]
    MobileNative["iOS SwiftUI / Android Compose (原生 L1 Tone IR v2)"]
  end

  subgraph L2API["Layer 1/2 HTTP & Raw SSE 协议边界 (server/internal/api/agent · 零 pgx / 零 modules)"]
    EventsEP["GET /api/v1/agent/runs/{run_id}/events (Raw SSE + 15s keepalive)"]
    SteerEP["POST /api/v1/agent/runs/{run_id}/steer (client_send_key 幂等)"]
    ClarifyEP["POST /api/v1/agent/runs/{run_id}/clarify/{question_id} (仅发起人)"]
    HARelay["platform/ha ControlBus (HMAC /internal/ha/runs/* 零 Redis 直连转发)"]
  end

  subgraph AgentKernel["Layer 1.5 智能体运行时内核 (server/internal/runtime/agent · Rule 10 隔离)"]
    EventRing["RunEventRing (256 帧 / 256 KiB 预编码零拷贝多观众共享)"]
    Pipeline["五段式 GatewayRunner (prepare -> prepareReq -> stream -> finalize -> errorHeal)"]
    Guards["0-Alloc 三大退化熔断器 + 四层正交 InactivityWatchdog"]
    CacheEngine["四层单调前缀 + TurnContext 原字节重放 + ThinkingBindingLedger (20k)"]
    SubagentMgr["轻量 spawn_subagent (深度=1 · 并发<=4 · 前台自动晋升后台)"]
  end

  subgraph Wiring["Layer 3.5 依赖倒置装配层 (server/internal/compose/{aiwiring,toolproviders})"]
    ImpactAdapter["ApprovalImpactPreviewer Adapter (< 1ms SimulateScenario 零写库)"]
    CancelAdapter["PendingApprovalCanceller Adapter (CancelWithReason cancelled_by_steer)"]
    PTCProvider["run_analysis_script PTC (透传 ACL + OSP + PSP + #20 公开交集)"]
  end

  subgraph Foundations["Layer 0 平台基础设施 & Layer 1 微核 5 原语 & Layer 3 业务模块"]
    MemAdm["platform/memory Admission (KindGatewayRun=2M · KindCompaction=4M · KindQJS=32M)"]
    QJSWasm["platform/qjs (wazero QuickJS-NG · 32 MiB 硬顶 · 0500 空 WASI)"]
    CoreGateway["core/gateway (8 档 ReasoningEffort + cache_control + DedupeToolCallIDs)"]
    CoreApprovals["core/approvals (双模式 HITL + 16 分片同步审计链)"]
    OntologyMod["modules/ontology & tables & kb & devstudio (MCP 1000 页分页 + RowAAD OAuth)"]
  end

  WebCopilot --> EventsEP
  HubChat --> EventsEP
  DesktopQA --> EventsEP
  MobileNative --> EventsEP
  WebCopilot --> SteerEP
  HubChat --> ClarifyEP

  EventsEP --> HARelay
  SteerEP --> HARelay
  ClarifyEP --> HARelay
  HARelay --> EventRing
  HARelay --> Pipeline

  Pipeline --> EventRing
  Pipeline --> Guards
  Pipeline --> CacheEngine
  Pipeline --> SubagentMgr
  Pipeline --> MemAdm
  Pipeline --> CoreGateway

  Pipeline -. "ext/contracts SPI" .-> ImpactAdapter
  Pipeline -. "ext/contracts SPI" .-> CancelAdapter
  Pipeline -. "ext/contracts ToolExecutor" .-> PTCProvider

  ImpactAdapter --> OntologyMod
  CancelAdapter --> CoreApprovals
  PTCProvider --> QJSWasm
  PTCProvider --> OntologyMod
```

```mermaid
sequenceDiagram
  actor User as "用户 (Web Copilot / Hub Chat / Mobile)"
  participant Ingress as "Node B (API 接入副本 api/agent)"
  participant Owner as "Node A (OwnerNode runtime/agent)"
  participant QJS as "platform/qjs + compose/aiwiring"
  participant Approvals as "L1 core/approvals + PG17"
  participant LLM as "core/gateway (上游 LLM)"

  User->>Ingress: "1. POST /api/v1/agent/runs (含 @[订单表](fdb://...) + context_refs)"
  Ingress->>Owner: "创建 Run (KindGatewayRun=2MiB) 并冻结 StaticSystemPrompt + TurnContext"
  User->>Ingress: "2. GET /api/v1/agent/runs/{run_id}/events (Accept: text/event-stream)"
  Ingress->>Owner: "HMAC 验签转发 GET /internal/ha/runs/{run_id}/events"
  Owner-->>User: "SSE id:1 event:run.snapshot -> event:thinking_delta (< 50ms 首帧)"

  Owner->>LLM: "Phase 2/3 流式请求 (命中 Layer A/B/C Prefix Cache)"
  LLM-->>Owner: "tool_use: ask_user_question (口径确认)"
  Owner->>Owner: "Watchdog.EnterUserWait() 暂停活跃超时计时"
  Owner-->>User: "SSE event:clarify.required (渲染 ToneClarificationCard)"
  User->>Ingress: "3. 按数字键 1+Enter -> POST /runs/{run_id}/clarify/{qid}"
  Ingress->>Owner: "校验 caller == TriggeredByUserID -> 唤醒协程 ExitUserWait()"

  Owner->>LLM: "携带结构化澄清答案继续推理"
  LLM-->>Owner: "tool_use: run_analysis_script (跨 3 表与本体聚合)"
  Owner->>QJS: "申请 KindQJS(32MiB) 执行只读 Wasm 聚合 (透传 ACL/OSP/PSP/#20)"
  QJS-->>Owner: "65ms 返回 Top 5 聚合 JSON (620 Tokens) + CitationRefs"

  Owner->>LLM: "提交精炼聚合结果"
  LLM-->>Owner: "tool_use: ontology_execute_action (高危修改授信额度)"
  Owner->>QJS: "PreviewToolImpact -> ontology.SimulateScenario (< 1ms, 0 DB 写)"
  QJS-->>Owner: "返回 FieldDiffPreview (Before -> After)"
  Owner->>Approvals: "Create pending 审批单 (context_summary 附 impact_preview)"
  Owner->>Owner: "Watchdog.EnterUserWait()"
  Owner-->>User: "SSE event:approval.required (流内展示 What-If 对比卡)"

  User->>Ingress: "4. 发现额度需微调，直接输入纠偏 -> POST /runs/{run_id}/steer"
  Ingress->>Owner: "client_send_key 幂等校验 -> EnqueueSteer"
  Owner->>Approvals: "CancelWithReason(id, actor, cancelled_by_steer) 原子置 status=cancelled"
  Approvals-->>User: "SSE event:approval.decided (全端 < 200ms 无闪烁消卡)"
  Owner->>LLM: "折叠 Steer 指令重新生成新额度提案 -> 审批通过后 event:run.done"
```

#### 3. 22 个官方 Tone UI v1.3 AI 原语（+ `ToneClarificationCard`）与 L2 流协议全量映射表

核查 `web/src/components/tone/ai.tsx` 真实导出的 22 个 `TONE_AI_OFFICIAL_SLUGS` 及本次新增的轻量澄清原语，建立从 L2 `AgentStreamEventType` / `ui_primitive` 到前端组件的 1 对 1 确定性绑定，彻底终结「22 原语 0 生产挂载」的历史断层：

| # | `TONE_AI_OFFICIAL_SLUGS` | 真实导出符号（`web/src/components/tone/ai.tsx`） | 绑定的 L2 SSE 事件 / `ui_primitive` | 核心百倍升级职责 |
| :-: | :--- | :--- | :--- | :--- |
| 1 | `ai` | `TONE_AI_OFFICIAL_SLUGS`, `ToneAiOfficialSlug` | `@fdbase/tone-ui/ai` 二级桥接根入口 | 供 `CopilotDrawer` 与 Tier 1.5 `workspace-hub-chat` 按需懒加载共享 |
| 2 | `ai-stream` | `useAiStream`, `useToneAiChat`, `fromAiSdkMessages` | `run.snapshot`, `buffer.gap`, `run.done` | 升级独立 `StreamingTurnStore` + RAF `16.6ms` + `500ms`/隐藏态三级离屏抑制 |
| 3 | `prompt-composer` | `TonePromptComposer`, `ToneMentionChip`, `ToneSlashCommand` | `POST /runs`, `POST /steer`, `steer.queued` | 原子 `@` 物化/反物化、五源 `/`、四重 `useImeGuard`、`500ms/350ms` 郊狼时间、Stash |
| 4 | `chat-message` | `ToneChatMessage` | `text_delta`, `steer.folded` | 绑定 `sendKey(msg)` 稳态键零闪跳；CJK `≥ 1` 字划词滚随浮条；Recovery Chip 折叠 |
| 5 | `chat-thread` | `ToneChatThread` | `ThreadStateLedger` 快照与增量流 | 单消息 `SubRowViewportCuller`（`±400px` + `20k` LRU + `⌘F` 解裁）+ `150ms` Snap 折叠 + Minimap |
| 6 | `stream-markdown` | `ToneStreamMarkdown`, `healIncompleteStreamMarkdown` | `text_delta` | `frozenBlocks[]` + `activeTailRaw` $O(1)$ 增量冻结解析 + 250ms 节流 Mermaid SVG Morphing |
| 7 | `thinking-shimmer` | `ToneThinkingShimmer` | `status` (`queued`/`running` 首字前) | 仅纯 CSS `opacity` 低频 GPU 合成过渡，响应 `prefers-reduced-motion`，离屏即停 |
| 8 | `reasoning-panel` | `ToneReasoningPanel` | `thinking_delta` | 归入 Activity Rail `thinking` 阶段，移除独立 `100ms` 定时器改用单例 `SharedTickClock` |
| 9 | `tool-call-card` | `ToneToolCallCard` | `tool_start`, `tool_update`, `tool_end` | 四元组 `buildToolPartKey` 防 `call_0` 串台；作为 `HubSlotErrorBoundary` 安全降级兜底卡 |
| 10 | `tool-trace` | `ToneToolTrace` | Activity Rail 5 阶段聚合视图 | 按 `thinking/exploring/making/running/generic` 语义折叠，输出 `64 KiB` 尾部截断 |
| 11 | `sources-bar` | `ToneSourcesBar` | `tool_end.citations`, `run.done` | 回合尾部聚合 `fdb://` 引用溯源、变更文件 `diffstat` 与 `≥ 1s` L1/L2 耗时明细 |
| 12 | `citation-chip` | `ToneCitationChip` | 正文内联 `fdb://` 引用锚点 | S0 展示清爽文档/对象标题，点击打开对应 Space/Table/Ontology 预览抽屉 |
| 13 | `context-tray` | `ToneContextTray` | `HubContextProviderHost` 5 大内置源 | 自动联动当前 `fdb://` 焦点路由点亮 Spaces/Tables/Ontology/Skills/MCP 脱敏胶囊 |
| 14 | `token-meter` | `ToneTokenMeter` | `usage.delta`, `context.compacted` | 升级诚实 Context Gauge（扣除 `outputReserve`），L0 零黑话人话圆环 + L2 完整明细 |
| 15 | `model-switcher` | `ToneModelSwitcher` | `POST /runs` (`model_alias`, `reasoning_effort`) | 支持空间 `SpaceModelPolicy`（含 `local_only`）过滤与 8 档推理强度切换 |
| 16 | `approval-card` | `ToneApprovalCard` | `approval.required`, `approval.decided` | 强制独立跳出；集成 `SimulateScenario` What-If 预览、双模式自批门禁、`Deny With Reason` |
| 17 | `diff-viewer` | `ToneDiffViewer`, `createToneDiffHunks` | `ui_primitive: "diff_preview"` | 承载文件/代码改动预览与 Diff 智能划词引用（区分纯新行号 vs unified diff） |
| 18 | `inline-review` | `ToneInlineReview` | `ui_primitive: "inline_review"` | 强制独立跳出；句级/段落级修改建议逐条接受或打回 |
| 19 | `artifact-canvas` | `ToneArtifactCanvas` | `ui_primitive: "artifact_canvas"` / `ptc_analysis` | 强制独立跳出；承载 `run_analysis_script` 聚合报表、多版本对比与 Living KB S5 提案预览 |
| 20 | `agent-plan-card` | `ToneAgentPlanCard` | `mode: "plan"` / `"deep_plan"` 结构化步骤 | 在主壳 `CopilotDrawer` 与 `/side` 旁聊默认只读规划态下展示可审阅执行蓝图 |
| 21 | `agent-tree` | `ToneAgentTree` | `subagent.event`, `subagent.promoted` | 强制独立跳出；实时渲染 `spawn_subagent`（并发 `≤ 4`）嵌套子轨迹与转后台状态 |
| 22 | `agent-graph` | `ToneAgentGraph`, `computeToneDagLayout` | Workflow v2 DAG / 多 Agent 编排拓扑 | 在 `workspace-hub-chat` 6 模式 AgentRoom 中可视化并发任务依赖图（MIT 纯自研布局，零 `elkjs`） |
| +1 | `clarification-card`（新增） | `ToneClarificationCard` | `clarify.required`, `clarify.answered` | 强制独立跳出；`1–9` 数字键直答、多语种推荐徽章、动态限高与未提交草稿自动返还 |

#### 4. 五段式 `GatewayRunner`、纯 Go `0 allocs/op` 三大流式熔断器与四层看门狗

重构 `server/internal/runtime/agent/gateway_runner.go` 240 行单体循环为 **`prepareTurn` → `prepareTurnRequest` → `streamTurn` → `finalizeTurn` → `finalizeTurnError`** 五段式管线（单活跃 `TurnSession` 内嵌定长熔断器总堆占用 `~96 KiB`），内置四道运行时防退化物理护栏：

1. **`ThinkingLoopGuard`（32 KiB 推理复读熔断器，热路径 `0 allocs/op`）**：
   - 结构体内嵌 `[32768]byte` 定长滑窗，每新增 `512 B` 采样一次，取末尾 `200 B` 探针用 `bytes.Index` 执行非重叠扫描；当精确出现 **`>= 4` 次且首尾跨度 `span >= 4,000 B`** 时立即熔断。
   - **防误重试铁律**：哨兵错误 `ErrThinkingLoop` 文案固定为 `"Model reasoning degenerated into a repetitive loop; stopping generation"`（**严禁包含任何数字如 `429`/`500` 或 `timeout`/`stream`/`connection` 字眼**，杜绝传输重试层误判重发二次烧钱）。
2. **`RepeatedToolCallGuard`（剥离易变时间键的 SHA-256 指纹阶梯熔断器）**：
   - 对工具入参（字典序规范化）与输出递归剥离易变字段（`timestamp`/`ts`/`ts_ms`/`duration`/`duration_ms`/`elapsed_ms`/`took_ms`/`request_id`/`trace_id`/`run_id`/`tool_call_id` 及所有 `*_at`/`*_ms`/`*At`/`*Ms` 时间数字键）后计算栈上 SHA-256 指纹。
   - **两级阶梯处置**：连续相同指纹 **`3 次`**（或 12 步窗内 `4 次`）向 `tool_result` 注入 **第 1 级软纠偏 Nudge**；仍不改弦更张达连续 **`5 次`**（或窗内 `6 次`）直接触发 **第 2 级硬熔断 `ErrRepeatedToolCallAbort`** 并推送 `guard.tripped`。
3. **`RunawayToolInputGuard`（16 KiB 工具参数周期崩坏截断与单次重写自愈）**：
   - 对流式拼接中的 `tool_call.arguments` 维护 `[16384]byte` 尾窗，每 `1,024 B` 检测周期 $p \in [1, 256]$；若末尾 `4,096 B`（且 `>= 16` 个周期）严格满足 `buf[i] == buf[i-p]`，立即掐断该单步上游 HTTP 流（不杀整轮 Run），提取 `<= 80` 字符最小重复单元 `readableUnit`，注入一次紧凑重写提示引导模型改用简洁参数或 `run_analysis_script` 循环一次续写成功。
4. **四层正交 `InactivityWatchdog`（1s 粗粒度 Tick，每 token 零 `time.Timer` 分配）**：
   - **第 1 层 `StreamInactivityTimeout`**：云端模型 **`180s`**，`BillingModeLocalFree` / 本地算力节点放宽至 **`60m`**；**仅真实语义增量（`thinking`/`text`/`tool_call`）调用 `Touch()` 重置，收到上游 `: keepalive` 绝不延长此预算**！
   - **第 2 层 `ChattyDeadSocketWindow`（`45s`）**：仅在收到上游**首帧 `: keepalive`** 后才武装激活（`keepaliveArmed = true`）；一旦平日高频发心跳的网关突然连心跳都静默 `45s`，无需傻等 `180s` 立即判定半开死连接快速重连。
   - **第 3 层 `ToolExecutionTimeout`**：普通内置工具 `120s`、外部 MCP `10m`、`internal/platform/qjs` 只读脚本 **`15s` 硬顶**。
   - **第 4 层 `UserWaitPause`**：进入 L1 HITL 审批或 `ask_user_question` 澄清挂起前调用 `EnterUserWait()` 完全冻结活跃时钟，解除挂起时 `ExitUserWait()` 将时间戳精确平移挂起时长，**100% 根治人工审批期间看门狗误杀正常任务**。

同时在同一内核闭环补齐两项高频企业能力：
- **轻量进程内 `spawn_subagent`**：直接复用 `agent_runs.parent_run_id` 既有列（零 DDL 迁移），硬锁**最大递归深度 `= 1`**（子代理工具集自动剔除 `spawn_subagent`）、单父 Run 并发上限 **`4`** / 累计上限 **`12`**、独立申请 `KindGatewayRun`（`2 MiB`）配额、共享租户 `llm_budget_rollups` 账本、支持 `isolated_context: true` 零历史偏见盲审，并支持父 Run `CancelRun` / `KillSwitchAll` 级联中止与收到 `/steer` 时前台自动晋升后台。
- **外部 MCP 1,000 页游标分页与 Vault `RowAAD` OAuth 2.1 PKCE**：升级 `server/internal/modules/devstudio/mcp.go`，支持 `["2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"]` 协议版本协商回退、Streamable HTTP → Legacy SSE 自动回退、`MaxMCPListPages = 1000`（单服上限 `2,000` 工具，`seenCursors` 防环，默认进 `DeferredCatalog` 不污染前缀缓存）；新增 RFC 9728/8414 自动发现 + S256 PKCE 授权流，全部出站走 `security.NewSSRFSafeClient()`，PKCE `code_verifier` 存既有 PG `auth_challenges` 表（15m TTL，天然支持多副本回调），换取的 Token 100% 复用既有 `mcp_servers.auth_config_enc` 列以 **`crypto.RowAAD("mcp_servers", serverID, "auth_config_enc")`** 信封加密存储（零 SQLite、零新表）。

---

### 2.4 支柱 4：保 Prompt Cache 记忆引擎、签名自愈与 `wazero` 只读 PTC

针对现网 `server/internal/runtime/agent/gateway_prompt.go:118-198` 因把动态记忆、激活 Skill 与压缩摘要塞入 `messages[0]` 导致上游 Prefix KV Cache 命中率恒为 `0%` 的结构性病灶，建立**四层单调前缀缓存体系**与**Layer 0 只读数据聚合沙箱**。

#### 1. 四层单调前缀铁律与 Per-Turn Context 原字节固化重放

将 `GatewayRunner` 发往 `core/gateway` 的消息与工具序列重构为**字节级单调增长的四层前缀**，在 Anthropic / OpenAI / DeepSeek / Gemini 全渠道解锁 `70%–90%` Prefix Cache 命中率：

1. **Layer A：100% 字节恒定的 `StaticSystemPrompt`（Cache Breakpoint #1）**：
   - 仅承载内核安全宪法、AgentProfile 静态 `PersonaMD` 与固定输出契约；**严禁拼入 `time.Now()`、动态记忆、运行时懒初始化状态、激活 `SKILL.md` 正文或压缩摘要**。
   - 计算 `sha256(StaticSystemPrompt)` 做可观测埋点，同一会话内无显式 Profile 变更时前缀哈希抖动次数硬门禁 `== 0`。
2. **Layer B：会话内单调递增字典序 `ActiveToolSet`（Cache Breakpoint #2）**：
   - **三级分层**：`CoreTools`（8–12 个常驻高频工具：`tool_search`、`ask_user_question`、`run_analysis_script`、`spawn_subagent`、空间核心只读工具）+ `DeferredCatalog`（低频工具与大批量外部 MCP 工具，仅在首轮用户环境块以 `~15 Tokens/工具` 的单行摘要列出）。
   - **单调并集与误调原地无感自愈**：工具一旦通过 `tool_search`、Skill `AllowedTools` 伴随展开或模型直接误调而激活，立即并入会话 `loaded_tools`（持久化于 `messages.tool_meta`），**在下次全量压缩前只增不减并保持稳定排序**；当模型未调 `tool_search` 直接裸调 `DeferredCatalog` 中的工具时，`streamTurn` 自动将其 `Promote` 进 `ActiveTools`、向 SSE 推送 `Hidden: true` 静默帧（前端零红框报错闪烁），并在 `tool_result` 内返回完整权威 JSON Schema 触发下一 step 一次调通。
3. **Layer C：固化于 `messages.content_json` 的原字节历史重放（Cache Breakpoint #3）**：
   - 直接复用 `messages` 表既有 `content_json` JSONB 列（零 DDL 改表）持久化不可变 `TurnContextEnvelope`：首轮 User 消息头部固化当时的 `FrozenPrefixBlocks`（工作区快照、空间记忆快照、延迟工具单行目录）；后续轮新激活的完整 `SKILL.md`、新 `@` 的 Ontology 对象详情或记忆版本号递增后的 `<memory_delta version="N">` 统一作为当轮 User 消息的 `OnceBlocks` **仅注入一次**，历史轮重放时 100% 原字节直出，前序数万 Token KV Cache 纹丝不动。
4. **Layer D：动态活跃尾部（Dynamic Tail）**：仅包含当前步新增的 `tool_result` 或最新 User / Steer 消息。

#### 2. 五步无损 4 段锚定语义压缩、`BlobStore` 流式归档与全退出路径防震荡

彻底淘汰 `compaction.go` 旧式 180 字截断摘要，落地预算感知的五步压缩管线：

1. **保缓存边界的历史大输出清理（`toolOutputsClearedThrough`）**：动用 LLM 摘要前，保留最近 `3` 个工具输出不动，将更早且 `>= 600 chars`（累计可省 `>= 8,000 Tokens`）的大输出流式写入 `BlobStore` 并替换为确定性单行 CAS 指针占位符，持久化游标 `toolOutputsClearedThrough` 确保跨轮重放字节 100% 一致；同时强制**收发双端截断对称**——单次工具输出 `> 32 KiB` 在进入 `RunEventRing` 与 PG17 前统一沉底 S3 CAS（仅下发 `cas_ref` + `32 KiB` 头尾预览）。
2. **多副本无状态 `BlobStore` 流式原文归档**：折叠历史消息前经 `io.Pipe`（峰值内存 `< 64 KiB`）流式写入 `compaction/<org_id>/<conv_or_run_id>/checkpoint-<seq>.md`（单文件上限 `10 MiB`），由确定性 Go 代码在摘要末尾追加 `<compaction_archives>` 索引块供 `read_compaction_archive` 按需回查原文。
3. **4 段锚定迭代合并骨架（固化为首对 `user/assistant` 消息，零污染 System Prompt）**：
   - 摘要调用本身强制锁定 `ReasoningEffort = "none"` / `DisableThinking = true`（流式长超时防 30s 网关截断），支持超预算巨型单轮按 `tool-step` 边界内切；若前序已含 `<context_summary>` 则执行 **Anchored Iterative Merge** 增量合并，固定输出 4 个一级标题：
     - `## Active work`（固定 8 字段：`Original request` / `Done` / `In progress` / `Not done (priority order)` / `Promised, not yet delivered` / `Waiting on` / `First next action` / `Hard facts (verbatim)` 反引号逐字符保留所有 UUID、`fdb://` URI、路径、表名与精确报错串）；
     - `## Constraints`（用户长期口径与禁忌原话引号保留）；
     - `## Decisions`（拍板结论及已证伪死路 `- ✗ <方案> — <原因> — don't retry`）；
     - `## Context`（按主题聚合的领域背景）。
4. **Go 正则确定性 Gap Audit 硬事实零丢失保底**：Go 代码用正则扫描被压缩原文中的全部 UUID、`fdb://` URI、文件路径、反引号标识符与否定约束句生成 `gapCandidates`；凡未出现在初版摘要且未被显式证伪完结的硬事实，由 `gapBackstop` 代码层强制保底回填，确保硬事实留存率 **`≥ 95%`（关键 ID 100%）**。
5. **`wireToEstimateRatio` 校准、防震荡熔断与全退出路径守卫**：按实测上游 `PromptTokens` 动态校准 `wireRatio = clamp(measured / estimated, 1.0, 3.0)`；强制 `MIN_STEPS_BETWEEN_COMPACTIONS = 2`，若压缩后体积未缩减至少 `10%` 立即置 `CompactionSuspended = true` 直至下一轮新用户消息；在 `completed` / `aborted` / `watchdog` / `error` / `steer` **全部 5 类退出路径** `defer` 统一落盘压缩快照（`OnlyIfLast` 乐观锁防覆盖新消息）并释放线程压缩锁，彻底封死重复压缩账单爆炸。

#### 3. `ReasoningEffort` 八档透传、`ThinkingBindingLedger` 签名自愈与强流式代理折叠

1. **修复 `ReasoningEffort` 断链**：打通 `api/agent/routes.go` → `runtime/agent/gateway_runner.go` → `core/gateway/client.go` 全链路 `none | minimal | low | medium | high | xhigh | max | adaptive` 八档映射（OpenAI `reasoning_effort`、Anthropic Budget/4.6 Adaptive `effort`、Gemini `thinkingLevel`/`thinkingBudget`），后台辅助调用（标题生成/压缩/Gap Audit）强制锁死 `none`。
2. **`ThinkingBindingLedger`（`20,000` 槽定长 `< 1.8 MiB` 账本）三道防 400 死锁防线**：
   - **防线 1（发包前 Prefix-Intact 预检）**：记录每枚 Anthropic `thinking.signature` 的 `([16]byte sigHash -> [8]byte sysPromptHash8, uint32 compactionEpoch)`；跨模型切换或压缩（`compactionEpoch++`）后，自首个失配位置起自动剥离后续失效签名块（Kimi/Moonshot 等不验签兼容端豁免保留）。
   - **防线 2（未闭合工具循环自动降级）**：若消息队列尾部处于未闭合工具循环（末尾 `assistant` 含 `tool_use` 后跟 `tool_result`）且该 `assistant` 已无合法签名 `thinking` 块，本步自动置 `DisableThinking = true` 顺利闭合工具链，下一轮用户提问自动恢复。
   - **防线 3（`messages.N.content.M` 坐标级外科手术单次自愈）**：若上游仍因冷启动或中转改写返回 `HTTP 400 Invalid signature`，`finalizeTurnError` 正则解析精确坐标 `(msgIdx, contentIdx)` 拉黑并原地剔除坏块，在同一 `RunID` 与 `RunEventRing` 序号连续下无感重试 1 次。
3. **强流式代理折叠降级（`foldSSEToChatResponse`）**：在 `core/gateway/client.go` 非流式 `ChatCompletion` 嗅探响应头 `text/event-stream`（或首字节 `data:`），自动将违规强推 SSE 的第三方 BYOK 网关流无损折叠还原为标准 `ChatResponse`。

#### 4. Layer 0 `internal/platform/qjs` 只读 PTC 与受控提案式记忆治理

1. **下沉复用 `wazero` QuickJS-NG 为 `server/internal/platform/qjs`**：
   - 严禁引入外部 `bun` 子进程（吃 `60–120 MiB` RSS 且破单二进制）或无内存硬顶的 `goja`（`ADR-0010` 已否决）。直接将 `server/internal/modules/workflows/dag_sandbox_qjs.go` 的通用能力下沉至 Layer 0 `internal/platform/qjs`（零 `internal/core|ext|modules|compose` 导入，100% 符合 `arch_boundary_test.go` Rule 2），由 `workflows` 与 `compose/toolproviders` 双向共享。
   - **硬物理围栏**：Wasm 线性内存硬上限 **`32 MiB`**、最大调用栈 **`1 MiB`**、`CloseOnContextDone` **`15s` 抢占式超时**、`0500` 空只读临时目录 WASI 挂载（零宿主 FS、零网络 Socket）、单脚本桥接调用上限 `24` 次、返回摘要上限 `64 KiB`；每次执行前置申请 `memory.Admission(KindQJS, 32)` 信号量并 `defer release()`。
   - **五重零信任透传的只读工具 `run_analysis_script`**：由 `server/internal/compose/toolproviders/ptc_analysis.go` 装配，在沙箱内仅暴露 `Object.freeze` 冻结的 4 个只读宿主函数 `fdb.queryOntology`、`fdb.queryTable`、`fdb.searchKnowledge`、`fdb.cite`（硬阻断 `PTC_TOOL_DENYLIST` 一切写动作与 `spawn_subagent`/`run_analysis_script` 递归）；**每次宿主调用 100% 绑定外层 `CallerIdentity`、Space ACL、行级 OSP、列级 PSP 掩码与 `DECISIONS #20` 公开 `#频道` 最小公共交集**，将 8–15 轮跨表肉眼聚合压缩至 **1–2 轮**、上下文 Token 节省 **85%–94%**。
2. **受控提案式记忆整理（零静默投毒）**：
   - 严守 `ADR-0007` S5 与 `DECISIONS #28`，彻底禁止 Agent 在对话后台静默直写长期指令或空间知识库（防外部脏邮件/文档 Prompt Injection 永久固化）；所有对话提炼知识一律产出结构化提案卡经人类「3 秒确认」后落库，会话内记忆刷新仅以受控只追加 `<memory_delta>` `OnceBlock` 在下一轮生效。

---

### 2.5 支柱 5：四物种正交双入口与端侧协同

严守 `ADR-0005` 四物种正交、`ADR-0006` `WORKSPACE_SUITE_COMPILED_IN = false` 物理拆仓与 `DECISIONS #25` 双轨开源许可边界，打通从主壳微核到外置协作台、桌面薄壳与纯原生移动端的全栈协同。

#### 1. `@fdbase/tone-ui/ai` 二级按需懒加载桥接与受控同源 SSE 门禁

1. **二级桥接隔离**：保持既有 `@fdbase/tone-ui`（`/assets/tone-ui-bridge.js`，4 基础原语）极简零膨胀，在 `web/vite.config.ts` 新增独立 Rollup 入口 `web/src/shell/bridges/tone-ui-ai-bridge.ts` → 固定产物 `/assets/tone-ui-ai-bridge.js`，完整导出 `web/src/components/tone/ai.tsx` 真实 22 个 `TONE_AI_OFFICIAL_SLUGS` 原语/Hooks、新增 `ToneClarificationCard` 以及 `HubContextProviderHost` / `HubToolRendererHost`，并强制校验冻结 `globalThis.__FDBASE_HOST_SDK__` 共享单一 Host React 实例。
2. **CSP Nonce `importmap` 与 Host SDK `v1.2.0`**：在 `server/internal/server/router_trusted_esm.go` 的 `defaultTrustedESMImportMapJSON` 与 `trustedESMBridgeAssets` 中注册 `"@fdbase/tone-ui/ai": "/assets/tone-ui-ai-bridge.js"`（携带每请求随机 CSP Nonce，首屏 `index-*.js` 对其保持 **0 静态导入边**）；同步将 `HOST_SDK_VERSION` 与 `DefaultHostSDKVersion` 升至 `"1.2.0"`，新增受控流式 Facade `api.openEventStream`（仅放行当前插件自身 `/api/v1/ext/routes/<slug>/*` 与 `/api/v1/agent/runs/*`，自动带 `Last-Event-ID` 指数退避重连，收到 `auth_revoked` / `kill_switch` 立即断流登出）。
3. **Fail-Closed 双层 Ed25519 验签与零白屏降级**：`renderMode: "trusted_esm"` 严格仅向 `OfficialRootPublicKeyPEM` 或企业显式配置的 `FDBASE_TRUSTED_ESM_FDE_PUBKEYS`（经离线 TUF-Lite 撤销表核验）开放；验签失败或 `hostSdkRange` 不兼容时服务端拒绝挂载 ESM 资产路由，前端 `trusted-esm-loader.ts` 自动无感回落至 `fallbackRenderTier`（`l2_iframe` 或 `l1_block`），全程零白屏。

#### 2. 全面点亮 `hub.contextProvider`（5 大内置源）与 `hub.toolRenderer` 安全隔离

1. **补齐 5 大内置 `hub.contextProvider`**：在 `web/src/shell/builtin-plugins.ts` 补全 `ctx.spaces.files`（4,000 tokens）、`ctx.tables.records`（3,500 tokens）、`ctx.ontology.graph`（3,000 tokens）、`ctx.skills.catalog`（2,000 tokens）、`ctx.mcp.tools`（2,000 tokens，严格剥离鉴权头与密钥）五大源，单轮总装配硬顶 `12,000 tokens`，自动随当前 `fdb://` 路由焦点点亮于 `ToneContextTray` 并标注脱敏盾牌角标。
2. **`HubSlotErrorBoundary` 与社区插件沙盒红线**：所有 `hub.toolRenderer` 节点包裹独立 `<HubSlotErrorBoundary>`，插件渲染抛错或 Tone IR 校验失败时**绝不中断 SSE 流**，自动降级回宿主内置只读 `<ToneToolCallCard>`；第三方无官方签名社区插件严格锁定 Tier 1 声明式 `l1_block`（Tone IR v2）或 Tier 2 `sandbox="allow-scripts"`（**严禁 `allow-same-origin`**）隔离 iframe。

#### 3. 双入口正交：主壳 `⌘J` 伴随 `CopilotDrawer` × `workspace-hub-chat` 升格 Tier 1.5

| 维度 | 入口 ①：主壳全局伴随 `CopilotDrawer` | 入口 ②：`workspace-hub-chat` 旗舰多 Agent 协作台 |
| :--- | :--- | :--- |
| **所属仓库与许可** | `fdbase/fdbase`（`web/src/components/copilot/CopilotDrawer.tsx`，FDBase Open Source License） | `fdbase/plugins`（`workspace-hub-chat/`，纯 **Apache-2.0**） |
| **唤起与按需加载** | 任意业务页按 `⌘J` / `Ctrl+J` 或顶栏按钮触发 `React.lazy()` 首次挂载（未唤起时 **0 B 下载**） | 导航 `/workspace/hub-chat` 经 `importmap` 加载签名 `dist/index.mjs`（**`≤ 38 KB gzip`**） |
| **核心职责与反膨胀边界** | 单人单线程页面随行副驾驶，`useActiveFdbContext` 自动绑定当前表/文档/本体 `fdb://` URI；**默认锁定 `mode: "plan"` 只读规划**；**严禁塞入群聊、频道、私聊、日历或会议** | 团队频道、私聊 DM、6 模式 AgentRoom 编排室、多人未读与 `ToneAgentTree` / `ToneAgentGraph` 完整协作工作台 |
| **存量兼容与一键跃升** | 顶部提供「在协作台中继续（Promote to Hub Chat）」无缝移交 `conversation_id` | **100% 保留** Go Sidecar、`app_workspace_hub_chat` 独立 Schema（禁 `DROP TABLE`）与 `DECISIONS #20`；砍掉 4s 轮询直连 `ServeSSE`（TTFT `< 150 ms`），保留 `ui/` 作为旧宿主 `l2_iframe` 降级页 |

#### 4. Desktop Quick Ask 下沉 Rust `edge-core`（死守 Electron `< 3,000 LOC`）与 Mobile 纯原生协同

1. **Desktop Quick Ask（`fdbase/desktop`）**：
   - **决不触碰企业 EDR 红线**：明确弃用全局 `CGEventTap` 键盘钩子静默截屏与耗时 1,100ms 的全屏透明飞入悬浮窗；改为系统标准快捷键唤起既有 Quick Capture 窗口，**默认不勾选**「附带前台窗口上下文」。
   - **100% 原生重逻辑下沉 Rust `edge/crates/edge-core/src/quick_ask.rs`**：仅在用户**显式勾选**时非阻塞抓取前台窗口元数据（App 名 / 窗口标题 / 选中文本上限 4,000 字），先经本地 Rust `RedactEngine` 自动掩码 API Key、JWT、私钥、`.env` 与手机号/银行卡并向用户展示明文脱敏预览，确认后复用 `rustls` + SPKI Pinning 同源客户端直连 L2 SSE，并在本地维护 256 帧内存+`0600` 临时环形缓存（关窗重开秒级续看）；Electron 主进程（`desktop/src/*.ts`）仅增 **2 个薄透传 IPC（净增 `≤ 20 LOC`）**。
2. **Mobile 纯原生降级与状态同步（`fdbase/ios` & `fdbase/android`）**：
   - 双端**永不加载 Web `trusted_esm` JS 模块或重型桌面 iframe**；扩展插件 UI 按 `mobileFallback`（`tone_ir_compact` / `summary_card` / `read_only_notice`）100% 走原生 SwiftUI / Jetpack Compose L1 Tone IR v2 渲染；双端 `ChatViewModel` 全面接入 L2 `/events`、`/steer`、`/clarify/{question_id}`、四元组工具 Key 与 `ThreadStateLedger`，实现「桌面端发起任务 → 手机端原生卡片一键点选澄清/审批 → Web 端实时无闪烁收敛」的四端无缝接力。

---

### 2.6 显式物理预算（内存 / Web 主包 / Electron 安全微核）

#### 1. 512 MB RAM 容器并发流式全栈内存预算表（承接 `ADR-0016 §2.6`）

修复 `server/internal/runtime/agent/service.go:530` 误扣 `KindPi`（`384 MiB`）的历史缺陷，在 `server/internal/platform/memory/admission.go`（512 MB 容器下 `GOMEMLIMIT = 400 MiB`、`ControlPlaneReserveMB = 160`、动态重任务准入池 `TotalBudgetMB = 352 MiB`）中精确拆分新增三类准入权重：
- **`KindGatewayRun`（`2 MiB`）**：专供纯 Go `GatewayRunner` 流式会话（`TryAcquire` 非阻塞抢占，512 MB 档硬顶 `50` 路、单租户上限 `15` 路，满载返 `HTTP 429` + `Retry-After: 5`）；保留 `KindPi`（`384 MiB`）仅给外部 CLI 子进程引擎。
- **`KindCompaction`（`4 MiB`）**：限制最多 `4` 路并发流式 4 段压缩（最长排队 `15s`，超时自动降级为仅执行确定性 `toolOutputsClearedThrough` CAS 截断）。
- **`KindQJS`（`32 MiB`）**：限制 512 MB 档最多 `3` 路并发 `internal/platform/qjs` 只读 PTC / Workflow 脚本（最长等待 `10s`），与 `KindRefinery` / `KindExcelize` / `KindDuckDB` **共享同一 `352 MiB` `semaphore.Weighted` 信号量池**，物理杜绝文档精洗与 Wasm 脚本并发叠加击穿容器内存！
- **双水位全局硬背压**：实时监测 `runtime.MemStats.HeapInuse`——达 **`320 MiB`（80% `GOMEMLIMIT`）** 暂停后台预热并将新 Run 事件环收缩至 `64 KiB`；达 **`360 MiB`（90% `GOMEMLIMIT`）** 拒接新 `KindGatewayRun`/`KindQJS`（`503 Service Unavailable`），保在途流与 HITL 安全落盘，**100% 零 OOMKilled**。

| 内存预算域 | 规格与单实例物理硬顶 | 512 MB 容器并发规模 | 显式上限配额 | 物理隔离与防泄漏机制 |
| :--- | :--- | :---: | :---: | :--- |
| **A1. Go 运行时 + 静态二进制 + 16 PG 连接** | `CGO_ENABLED=0` 常驻段 + `pooled=12 / direct=4` | 固定底座 | **45.0 MiB** | 启动锁死 `ApplyProcessMemoryLimit()`（`~400–409 MiB`） |
| **A2. 有界 L1 缓存池 + `ThinkingBindingLedger`** | `ADR-0016` 40M 缓存池（内含 `[20000]bindingEntry` `1.8 MiB` 定长环） | 全局共享 | **40.0 MiB** | 定长槽位覆盖 + 主动 TTL 驱逐 + `strings.Clone` 断大串引用 |
| **A3. `sync.Pool` + 常规 HTTP/同步双缓冲集** | Wire v2 / VM 池（`20 MiB`，`>64 KiB` 不回池）+ 常规请求（`30–45 MiB`） | 常态控制面 | **65.0 MiB** | 控制面稳态底座合计 **`≤ 150.0 MiB`**（对齐 `ADR-0016 ≤ 155 MB`） |
| **B1. 活跃 `RunEventRing` 预编码事件环** | 双重有界：`≤ 256 帧` 且 **`≤ 256 KiB / Run`** | **32–50 路并发 Run** | **8.0–12.5 MiB** | 超 `256 KiB` 立即 FIFO 淘汰置零；`>32 KiB` 工具输出直落 S3 CAS |
| **B2. 五段式 `TurnSession` + 三大 `0-alloc` 熔断器** | `32 KiB` 思考窗 + `16 KiB` 参数窗 + 指纹环 + 消息头 ≈ **`96 KiB / Run`** | **32–50 路并发 Run** | **3.0–4.7 MiB** | 结构体内嵌定长数组，每 token 热路径 `0 allocs/op` |
| **B3. 并发 SSE 客户端 HTTP 订阅连接** | 共享 `RunEventRing` 不可变 `[]byte`，零每观众缓冲队列 ≈ **`12 KiB / 连接`** | **100+ 路 SSE 观众** | **~1.2 MiB** | `close(notifyCh)` 通道旋转广播唤醒，零每观众后台泵协程 |
| **B4. 4 段流式压缩归档工作集** | `io.Pipe` 流式写 `BlobStore` + 摘要流缓冲 ≈ **`4 MiB / 路`** | **`≤ 4` 路并发** (`KindCompaction`) | **≤ 16.0 MiB** | **常态 50 流并发（无 Wasm 突发）峰值 RSS `≤ 184.4 MiB`** |
| **C. `internal/platform/qjs` 只读 Wasm 突发池** | 单例预热模块 `16 MiB` + `32 MiB` Wasm 线性内存硬顶 + `1 MiB` 栈（`<15s` 即销毁） | **`0` 稳态 / `≤ 3` 槽极限突发** (`KindQJS`) | 稳态 **16.0 MiB** / 极限突发 **≤ 112.0 MiB** | **极限全满峰值 RSS `≤ 296.4 MiB`**（低于 `400 MiB` 软护栏 `>103 MiB`，低于 `512 MiB` cgroup `>215 MiB`） |

#### 2. Web 主包 `≤ 200 KB gzip` 体积预算表

| 构建产物 Chunk | 加载时机 | Gzip 体积上限预算 | 自动化静态守卫机制 |
| :--- | :--- | :---: | :--- |
| **`dist/assets/index-[hash].js`（主壳首包）** | **首屏必载** | **`≤ 185 KB`**（硬红线 **`≤ 200 KB`**） | CI 强制校验字节数 `<= 204,800` 且产物内 **`0` 处 `TONE_AI_OFFICIAL_SLUGS` / `ToneAgentGraph` 符号泄漏** |
| `dist/assets/shell-sdk-bridge.js` | Tier 1.5 插件按需加载 | `≤ 5 KB` | 独立 Rollup entry，与 `index.html` 零静态导入边 |
| `dist/assets/tone-ui-bridge.js` | Tier 1.5 基础 UI 按需加载 | `≤ 10 KB` | 仅含 4 基础原语与 Design Tokens，零 AI 渲染依赖 |
| `dist/assets/tone-ui-ai-bridge.js` + `tone-ai-primitives-[hash].js` | **首次按 `⌘J` 或进 `workspace-hub-chat` 时懒加载** | `~45–55 KB` | 承载 22+1 AI 原语、`SubRowViewportCuller`、`ThreadStateLedger`，首屏 **0 B** |
| `dist/assets/CopilotDrawer-[hash].js` | **首次按 `⌘J` 时 `React.lazy()` 加载** | `≤ 14 KB` | 关闭态零网络请求、零内存驻留 |
| `workspace-hub-chat/dist/index.mjs`（外置仓） | 进入协作台路由时加载 | `≤ 38 KB` | Externalize `@fdbase/shell-sdk`、`@fdbase/tone-ui`、`@fdbase/tone-ui/ai` |

#### 3. Desktop Electron 主进程 `< 3,000 LOC` 安全微核预算表

| 仓库与模块路径 | 统计口径（`check-repo-hygiene.py`） | 现网基线 LOC | 本次净增预算 | 升级后总计与硬红线 |
| :--- | :--- | :---: | :---: | :--- |
| `fdbase-desktop/desktop/src/preload-quick-capture.ts` | **计入 Electron 主进程 `< 3,000 LOC` 硬红线** | 存量计入基线 | **`+6 LOC`** | 薄暴露 `captureFrontContext`、`streamQuickAsk` |
| `fdbase-desktop/desktop/src/main.ts` | **计入 Electron 主进程 `< 3,000 LOC` 硬红线** | 存量计入基线 | **`+10 LOC`** | 2 个 `ipcMain.handle` 纯转发 `edgeSupervisor` |
| `fdbase-desktop/desktop/src/edge-supervisor.ts` | **计入 Electron 主进程 `< 3,000 LOC` 硬红线** | 存量计入基线 | **`+4 LOC`** | UDS 流帧透传 |
| **Electron 主进程安全内核总计（`desktop/src/*.ts`）** | **硬上限 `< 3,000 LOC` 且单行 `≤ 120 chars`** | **`~2,930 LOC`** | **`≤ +20 LOC`** | **`≤ 2,950 LOC`（保留 `≥ 50 LOC` 安全余量）** |
| `fdbase-desktop/desktop/src/launcher/quick-capture.ts` | Renderer 独立配额（不占主进程 3,000 LOC） | 独立 | `~180 LOC` | 显式勾选复选框、脱敏预览胶囊、流式与 `/steer` UI |
| `fdbase-desktop/edge/crates/edge-core/src/{quick_ask.rs,ipc.rs}` | Rust `fdbase-edge` 守护进程（无 3,000 LOC 限制） | `0 LOC` | `~455 LOC` | 100% 承载窗口采集、`RedactEngine` 脱敏、SPKI 同源 SSE 与 256 帧缓存 |

---

## 3. Alma 537 份 Postmortem 浓缩的 12 条「免踩坑铁律」

对 Alma `postmortem/` 全量 **537 份文件**（536 份独立生产事故复盘 + `README.md` 索引：C1 工具/MCP/子代理/沙盒 110 份占 `20.5%`、C2 压缩/线程状态/存储 98 份占 `18.2%`、C3 并发死锁/OOM/守护进程 75 份占 `14.0%`、C4 模型协议/Thinking 签名/缓存 72 份占 `13.4%`、C5 UI 掉帧/虚拟列表/永动动画 66 份占 `12.3%`、C6 输入器/Stop 误触/审批焦点 61 份占 `11.4%`、C7 SSE 中断重试 31 份占 `5.8%`、C8 构建主题杂项 24 份占 `4.5%`）执行根因提炼后，确立 FDBase 在设计期即通过物理架构封死的 **12 条「免踩坑铁律」**：

| # | 免踩坑铁律 | 真实事故证据（Alma `postmortem/`） | 事故致命根因剖析 | FDBase 设计期内置物理防线（对应支柱与门禁） |
| :-: | :--- | :--- | :--- | :--- |
| **1** | **线程状态单真源与持证删除铁律** | `PM-011`, `PM-120`, `PM-155`, `PM-162`, `PM-194` | 组件 state、SWR 缓存、流累加器与乐观消息多源无凭证互相整体覆写，弱网迟到快照直接抹掉刚流完的首轮回复或写坏消息树。 | 四端统一唯一 `ThreadStateLedger`（§2.2.4）：无 `tombstone` 且 `fetchRequestedAt <= liveWriteTime` 严禁删消息，`mergeHeldMessage` 原位锚点插回 + 10m `VanishGuard` 自愈（门禁 `G-P1-01`）。 |
| **2** | **终态广播禁止语义复用铁律（`reset` 零副作用）** | `PM-012`, `PM-121`, `PM-162` | 用同一个 `isGenerating: false` 同时表示「回合真实完成」与「重连空闲复位」，导致重连或点击重试 50ms 后误触发完成通知、清空阶段状态并引发列表闪回。 | 状态事件强制携带显式 `reason: "normal" \| "stopped" \| "error" \| "reset"`；客户端完成副作用严格门控于 `wasGenerating && reason !== "reset"`（门禁 `G-P1-01`）。 |
| **3** | **流式热路径零深拷贝与双端截断对称铁律** | `PM-188`, `PM-196`, `PM-197` | 每收到一个 chunk 执行全量 `structuredClone(message)` 产生 `320 MB/s` 分配洪流致 V8 OOM；DB 截断到 50 KB 但活体流仍广播 10 MB 原始 stdout 撑崩前端。 | 服务端 `RunEventRing` 预编码不可变 `[]byte` 多观众零拷贝共享 + 前端独立 `StreamingTurnStore`；`> 32 KiB` 工具输出在进 SSE 与进 PG17 前对称沉底 S3 CAS（门禁 `G-P1-02`）。 |
| **4** | **压缩预算感知、巨型单轮可内切与全退出路径解锁铁律** | `PM-143`, `PM-248`, `PM-358`, `PM-412`, `PM-469`, `PM-470` | 按固定轮数保留忽略 Token 上限，1,678 次工具调用的巨型单轮把上下文从 88%「压」成 513%；30s 短超时或用户点 Stop/Steer 漏落盘导致每次发送无限重复压缩且丢硬事实。 | 按 `wireToEstimateRatio` 校准预算并支持巨型单轮按 `tool-step` 内切；Go 正则 `gapBackstop` 保底硬事实；`completed/aborted/watchdog/error/steer` 全路径 `defer` 落盘解锁 + 不足 10% 收益自动 `CompactionSuspended`（门禁 `G-P1-04`）。 |
| **5** | **跨厂商 `tool_call_id` 去重与 `thinking` 签名协议隔离铁律** | `PM-157`, `PM-225`, `PM-251`, `PM-277` | DeepSeek 等跨轮复用 `call_0` 导致工具卡与 WebView 互相劫持串台；切模型或压缩后原样回传旧 Anthropic `thinking.signature` 触发 `HTTP 400` 永久锁死会话。 | `core/gateway` 入站 `DedupeToolCallIDs` 确定性重写 `call_0_dup_N` + 前端四元组 `buildToolPartKey`；`ThinkingBindingLedger`（20k 槽）Prefix-Intact 预剥离 + 未闭合工具环自动 `DisableThinking` + `messages.N.content.M` 坐标单次自愈（门禁 `G-P1-03`）。 |
| **6** | **千工具单消息子行裁剪与增量闭合块冻结铁律** | `PM-210`, `PM-214`, `PM-323`, `PM-373`, `PM-379` | 把上千次工具调用塞进单一非裁剪尾部容器且每帧全文重跑 Markdown 解析与未读重算，吃满 100% 主线程并触发 iOS `0x8BADF00D` 强杀。 | Activity Rail 5 阶段折叠 + `SubRowViewportCuller`（`±400px` + `20k` 高度 LRU + `⌘F` 解裁，2,000 工具 `≤ 200` DOM 节点）+ Markdown `frozenBlocks[]` $O(1)$ 增量冻结（门禁 `G-P1-06`）。 |
| **7** | **Prompt Cache 前缀字节级确定性零隐式抖动铁律** | `PM-037`, `PM-458`, `PM-464` | 系统提示词依赖进程内 Store 是否已懒加载或拼入动态时间戳/摘要，导致同一对话未改配置却轮轮前缀漂移，KV Cache 命中率归零。 | 四层单调前缀架构（§2.4.1）：`StaticSystemPrompt` 与运行时瞬态物理隔离，动态环境与记忆增量 100% 固化于 `messages.content_json` 原字节重放，前缀 SHA-256 连续 10 轮零抖动（门禁 `G-P2-01`）。 |
| **8** | **停止控制闭环回执与 `500ms/350ms` 双层郊狼时间铁律** | `PM-165`, `PM-456`, `PM-494` | 点 Stop 仅发信号无状态闭环致后台继续烧钱；流恰好自然结束瞬间 Stop 突变为 Send，鼠标落下把半截草稿误发出去。 | 后端 `CancelRun` + HA `EventRunCancel` + 级联子代理 `cancel()` 闭环；前端 `useStopSendCoyoteGuard` 显式停止 `500ms` / 自然结束 `350ms` 指针免疫（不拦键盘 `Enter`）（门禁 `G-P1-05`）。 |
| **9** | **审批作用域严禁外泄 `allow_always` 与 `1500ms` 打字焦点隔离铁律** | `PM-089`, `PM-192`, `PM-411`, `PM-501`, `PM-503` | UI 勾选「仅本对话允许」被透传为底层永久全局放行；用户正在打字时突发弹出审批卡，敲 `Enter` 或普通字母键误触发拒批/放行。 | L1 `core/approvals` 唯一权威真源（严禁向任何引擎透传 `allow_always`，严守 `enterprise` 禁自批 / `opc` 单人二次确认）；`1500ms` `heldApprovalIds` 打字守卫 + 四重 `useImeGuard` 焦点隔离（门禁 `G-P0-03`, `G-P1-05`）。 |
| **10** | **高并发路径单 DB 连接不变量铁律（防连接池互等死锁）** | `PM-415` | 外层 `rows` 游标未 `Close()` 时在循环体内向连接池申请第 2 条连接，4 路以上并发占满池上限后互相等待第 2 条连接导致整服永久死锁。 | Go 数据访问严守「先读完 `rows.Close()` 再发下条查询；事务内 100% 仅用 `tx` 禁穿 `pool`」；核心并发测试强制在 `MaxConns=1` 下全量回归验证零死锁（门禁 `G-P0-02`）。 |
| **11** | **有界缓存主动驱逐、短字段 `strings.Clone` 与 0-RAM 挂起铁律** | `PM-368`, `PM-387`, `PM-519` | Map 只判过期不 `delete`、短子串切片钉住 200 KB 日志底层大数组、424 个休眠会话常驻 `zsh`/`gitstatusd` 耗尽 20 GB RAM 与全部 511 个系统 PTY。 | 全部缓存定长/主动驱逐；流式与日志解析提取短字段强制 `strings.Clone`；HITL/Workflow 挂起坚持 PG17 0-RAM 持久化，**严禁为休眠会话常驻任何 shell/PTY 进程**；心跳帧绝不重置主语义看门狗（门禁 `G-P2-02`）。 |
| **12** | **零永动主线程动画循环铁律（禁思考球与逐帧流光）** | `PM-331`, `PM-371`, `PM-403` | 单颗 Canvas/主线程绘制的「思考小球」每秒吞噬 **53.2M 主线程指令**（500x 开销），120Hz 永动头像与连续流光导致待机滚烫与滚动掉帧。 | 严守 Tone UI v1.3：全局计时收口单一 `SharedTickClock`（离屏即停），状态反馈仅限纯 CSS `opacity`/`transform` GPU 合成且遵守 `prefers-reduced-motion`，永久禁止逐帧 Canvas/WebGL 思考球（门禁 `G-P1-06`）。 |

---

## 4. 被否决的备选方案、不吸收清单（Anti-Goals）与洁净室许可红线

### 4.1 被否决的内部架构备选方案（红队 6 项纠偏记录）

| # | 被否决的备选方案 | 红队识别的致命架构 / 安全缺陷 | 采纳的立宪定案 |
| :-: | :--- | :--- | :--- |
| **1** | 修改 `approval_requests` 表 `status` `CHECK` 约束新增 `'cancelled_by_steer'`，或让 `/steer` 自动批准旧动作后改参 | ① 侵入 L1 核心表枚举破坏既有 `ApprovalCounts` 统计与外部审计消费契约；② 允许 `/steer` 代批高危动作将直接制造企业越权绕审漏洞。 | 100% 复用 `core/approvals.Service.Cancel` 事务机制扩展 `CancelWithReason`，`status` 保持 `'cancelled'`（零 DDL 变更），将 `'cancelled_by_steer'` 记入 `decision_note` 与 `audit_logs.detail.cancel_reason`；新参数动作必须重走完整 HITL。 |
| **2** | 通过 PG `LISTEN/NOTIFY`（`platform/ha` `ControlBus`）广播高频 `text_delta` / `thinking_delta` 跨副本流 | `ha/bus.go` 硬限 `MaxPayloadBytes = 7500` 且显式拦截高频流（`ErrHighFreqStreamBlocked`）；高频 `NOTIFY` 会瞬间锁死 PG17 全局通知队列拖垮业务事务。 | 基于 `agent_runs.owner_node` 走 `ha.SignRequest` HMAC 验签的 `/internal/ha/runs/{id}/events` HTTP 零缓冲直连反向代理（零 Redis、零 PG 通知风暴，`OwnerNode` 失联自动回退 PG 终态快照）。 |
| **3** | 在 `runtime/agent` 内直接 `import internal/modules/ontology` 生成审批 What-If 预览 | 直接违反 `arch_boundary_test.go` **Rule 10**（`runtime/agent` 严禁反向导入 `internal/modules/*` 或 `internal/compose/*`）。 | 在 L2 `internal/ext/contracts` 定义纯 DTO 接口 `ApprovalImpactPreviewer` 与 `PendingApprovalCanceller`（严守 Rule 9b），由 L3.5 `internal/compose/aiwiring` 桥接 `ontology.Service.SimulateScenario`。 |
| **4** | 将 `ask_user_question` 澄清卡写入 L1 `approval_requests` 表复用审批流 | 口径澄清仅限提问发起人本人作答，而企业高危审批往往**禁止发起人自批**（`ErrSelfApprovalForbidden`），混用将导致权限模型死锁并污染合规 ROI 审计账本。 | 物理与权限彻底解耦：澄清挂于 `runtime/agent` `waiting_clarification` 相位并设 `POST /runs/{id}/clarify/{qid}` 常量时间发起人专答校验；高危治理归 L1 `core/approvals`。 |
| **5** | 将 22 个 AI 原语直接并入现有 `@fdbase/tone-ui`（`tone-ui-bridge.ts`）或打入主壳 `index-*.js` | 迫使多维表、看板等非 AI 插件强行下载 Markdown/Diff/DAG 渲染栈，并直接威胁主壳首包 `≤ 200 KB gzip` 宪法红线。 | 新建独立二级按需桥接 `@fdbase/tone-ui/ai`（`/assets/tone-ui-ai-bridge.js`）+ `CopilotDrawer` `React.lazy()` 条件挂载，未唤起时首屏增量 **0 B**。 |
| **6** | 将新增 Agent 流式/压缩回归单测放在 `server/internal/modules/conversations/` 下 | `ADR-0006` Stage 3 已物理切除 `conversations` 业务模块，`arch_boundary_test.go` 的 `TestConversationsModuleExternalImportRatchet` 永久锁定外部引用为 0。 | 服务端无头智能体执行与流式压缩单测/基准 100% 归位 **`server/internal/runtime/agent/`**（及 `core/gateway`、`platform/memory`、`platform/qjs`）。 |

### 4.2 明确不吸收清单（5 大永久 Anti-Goals）

1. **绝不切换 MyGo / WASM 自绘 UI 引擎**：自绘引擎丧失浏览器原生 DOM 可访问性（a11y）、CJK IME 组合态与密码/选区生态，且 5–15 MB 运行时直接违宪击穿 `≤ 200 KB gzip` 红线；FDBase 坚守 React 19 + `@base-ui/react` + Tone UI v1.3 极薄 DOM 壳与纯原生 SwiftUI / Jetpack Compose 双移动端仓（`DECISIONS #34`）。
2. **绝不引入 SQLite / Redis / Bun / `goja` 进入服务端**：严守 `CGO_ENABLED=0` 单静态 Go 二进制 + 标准 PG17 + 标准 S3 宪法（SQLite 引发双方言与多副本脑裂；Redis 违背零新增有状态中间件红线；Bun 破坏单二进制与 512 MB 内存预算；`goja` 无线性内存硬上限存在多租户 OOM 风险，统一采用 `internal/platform/qjs` 32 MiB `wazero` QuickJS-NG）。
3. **绝不照搬无界自主 Swarm / Legion 多 Agent 接龙群聊与休眠常驻 PTY**：Alma `PM-368`/`PM-387`/`PM-415`/`PM-447`/`PM-483` 已充分证伪多 Bot 自由接龙与后台常驻 shell 的资源雪崩与空转烧钱代价；FDBase 坚持受控 `Workflow v2` 确定性并发 DAG（0-RAM PG 挂起）+ 硬限深度 `= 1`、并发 `≤ 4` 的结构化 `spawn_subagent`。
4. **绝不吸收 3D 思考球、120Hz 连续流光、粒子消散、DSP 合成音效、触控板私有驱动及 1100ms 全屏透明穿透飞入窗**：彻底拒绝主线程发热掉帧源（`PM-403`）、企业终端 EDR 告警源（全局 `CGEventTap` 静默截屏）与击穿 Electron `< 3,000 LOC` 安全微核的炫技重壳代码。
5. **绝不提供一键免审 YOLO 模式与后台静默 Auto-Memory 直写**：企业零信任底线永不退让——L1 HITL 不可绕过（`enterprise` 强制异人复核，`opc` 单人强制显式 `self_confirm_ack` 二次确认并记入分片审计链），一切长期记忆与 Living KB 沉淀必须走人类可见可撤回的显式提案确认。

### 4.3 MIT → FDBase 双轨许可 Clean-Room 三级隔离规范与 4 大红牌禁区

衔接 `COMMERCIAL_LICENSE.md`（`DECISIONS #25`：主仓/桌面/双移动端为 **FDBase Open Source License** 商业开源，SDK/`fdbase/plugins` 为纯 **Apache-2.0** 零传染）与 `ADR-0013`（`DECISIONS #36`）4 步洁净室规范：

1. **三级 Clean-Room 准入标准**：
   - **A 级（架构思想与事故反模式）**：状态机不变量、墓碑对账规则、郊狼时间阈值与 537 份复盘教训，100% 自由吸收为 FDBase 原创架构文档。
   - **B 级（Spec-Driven 净室原创实现）**：所有落入 FDBase 各仓的 Go / TypeScript / Rust / Swift / Kotlin 代码严格执行 **「纯契约规格书（零上游代码片段）→ 净室独立原创编码（严禁打开/粘贴/AI 读码改写洗白任何 Alma `.go`/`.ts` 源文件）→ PR 原创血缘声明 → 自动化门禁校验」** 四步闭环，确保 100% 归属宁波星核创智科技有限公司版权体系与纯 Apache-2.0 轨道零外部版权混杂。
   - **C 级（全依赖树 SPDX 6 类宽松许可硬白名单）**：任何新增 npm / Go / Rust / Swift / Gradle 直接与传递依赖，仅准入 **`MIT`、`Apache-2.0`、`BSD-2-Clause`、`BSD-3-Clause`、`ISC`、`0BSD`** 六类纯宽松许可证。
2. **Alma 第三方声明（`THIRD_PARTY_NOTICES.md`）核实出的 4 大「绝不可碰」红牌组件（CI 硬拉黑）**：
   - **红牌 1：`@strudel/web`（`AGPL-3.0-or-later`）**——强网络传染病毒许可，绝对禁止以任何形式接触。
   - **红牌 2：`elkjs`（`EPL-2.0`）**——弱传染与源码可得性披露负担；FDBase 图布局统一采用已有 MIT `@xyflow/react`、按需懒加载 MIT `mermaid`（排除 `elkjs` 插件）及 `computeToneDagLayout` 自研轻量 DAG 布局。
   - **红牌 3：`Twemoji` 图形包（`CC-BY 4.0`）**——强图形署名义务在商业白标交付下构成违约地雷；统一使用系统原生 Emoji + `lucide-react`（ISC）+ 自研静态 `icon.svg`。
   - **红牌 4：ICU `cjdict.txt` / `z6w_cjdict.bin`（Unicode + BSD + Libtabe + IPADIC 四重复合声明 + 8.4 MB 常驻内存）**——统一沿用 `ADR-0011` 纯 Go 轻量 CJK bigram + 英文预分词器（0 外部词典、`< 512 KiB`）。

---

## 5. 架构边界与不变量（8 条红线逐条校验 + CI 自动化棘轮门禁）

### 5.1 八条宪法级架构红线逐条形式化校验

任何 PR 合并前必须通过以下 **8 条架构不变量** 的静态 AST 扫描与运行时回归校验，严禁为追求交互特性突破既有微核宪法：

| 红线编号 | 架构不变量名称与硬性约束 | 本方案设计落点与依赖边校验 | 守护棘轮与形式化判定 |
| :-: | :--- | :--- | :--- |
| **红线 1** | **零新增外部有状态基础设施与单二进制红线**：永久死守「单静态 Go 二进制（`CGO_ENABLED=0`，`≤ 512 MB RAM`）+ 标准 PG17 + 标准 S3 `BlobStore`」，零 Redis、零 SQLite、零 Bun、零 `goja`。 | 跨副本 SSE/Steer/Clarify 走 `platform/ha` HMAC 直连反代；压缩原文走 `BlobStore` 流式归档；MCP PKCE `code_verifier` 复用 PG17 `auth_challenges`，密文 Token 复用 `mcp_servers.auth_config_enc`；只读 PTC 复用纯 Go `wazero` QuickJS-NG（`internal/platform/qjs`）。 | `go.mod` 零新增 CGO/DB 驱动 + `G-P0-01` 512 MB 内存围栏 → **100% PASS** |
| **红线 2** | **L1 安全微核永久 5 子包锁死与 Layer 0 纯净红线**：`server/internal/core/` 永久锁定 `approvals/auth/brand/gateway/ops` 5 子包（`Rule 3`）；`internal/platform/*` 零上层导入（`Rule 2`），`platform/db` 永久仅保留 `manager.go` + `sqlkit.go`。 | `internal/platform/qjs` 仅导标准库与 `github.com/fastschema/qjs`（`Rule 0b` + `Rule 2`）；`core/gateway` 与 `core/approvals`（`CancelWithReason`）均在既有包内演进，零新增 `core/` 子包，零触碰 `platform/db` 文件白名单。 | `TestCoreSubpackageAllowlist` + `TestPlatformDBPureInfraOnly` + `Rule 2/3` → **100% PASS** |
| **红线 3** | **L2 窄协议腰、`api/agent` 与 `runtime/agent` 零反向耦合红线**：`ext/contracts` 禁导 `core/modules/compose`（`Rule 9b`）；`runtime/agent` 禁导 `modules/compose/api/server/huma/chi`（`Rule 10`）；`api/agent` 禁导 `pgx/modules/compose`（`Rule 8`）；永久禁止重导已切除的 `internal/modules/conversations`。 | `AgentStreamEnvelope`、`ApprovalImpactPreviewer`、`PendingApprovalCanceller` 纯 DTO 定义于 `ext/contracts`；`SimulateScenario` 桥接、`CancelWithReason` 桥接与 `run_analysis_script` 统一由 `internal/compose/{aiwiring,toolproviders}` 依赖倒置注入（`Rule 8` 允许 `compose -> modules/core/ext`）；`api/agent` 零 SQL/零 `pgx`，全部单测落位 `runtime/agent`。 | `TestArchitectureBoundaryScan`（`Rule 8/9b/10`）+ `TestConversationsModuleExternalImportRatchet` → **100% PASS** |
| **红线 4** | **L3 零跨模块直连 SQL 与零 DDL 破坏红线**：所有模块严禁直连兄弟模块私有表；新增表必须登记唯一归属，且严禁破坏既有核心表 `CHECK` 约束。 | 本方案 **0 张新增 `public` 业务表**（100% 复用 `agent_runs.parent_run_id`、`agent_runs.runner_meta`、`messages.content_json`/`tool_meta`、`approval_requests.context_summary`/`decision_note`、`mcp_servers.auth_config_enc`、`auth_challenges`），`approval_requests.status` 严格维持既有 5 值 `CHECK`；PTC 跨源查询经 `ext/contracts` 路由至归属模块。 | `sql_ownership_lint_test.go`（`TestModuleSQLTableOwnershipRatchet`）→ **100% PASS** |
| **红线 5** | **零信任安全与 `DECISIONS #20` 公开频道不可降级红线**：个人/企业双模式 HITL、行级 OSP、列级 PSP、公开 `#频道` 最小交集、Vault `RowAAD` 与 SSRF 防护零旁路。 | `@` 检索与 `run_analysis_script` 在公开 `#频道` 强制收敛 `$caller_principals = ['space:<space_id>']`；`enterprise` 自批硬返 `403`、`opc` 单人强制 `self_confirm_ack`；`/steer` 仅可取消不可批准审批；`/clarify` 常量时间锁死发起人；MCP OAuth 走 `SSRFSafeClient` + `crypto.RowAAD`。 | `G-P0-03` 双模式审批与 `#20` 越权拦截矩阵 → **100% PASS** |
| **红线 6** | **四物种正交、办公套件物理切除与永不 `DROP TABLE` 红线**：`WORKSPACE_SUITE_COMPILED_IN = false` 不可回退；主壳 Copilot 禁含群聊/频道/日历/会议；外置插件卸载/降级严禁 `DROP TABLE`。 | 主壳 `CopilotDrawer` 严锁单人随行 `mode: "plan"` 副驾驶；团队多频道与 6 模式 AgentRoom 100% 驻留独立纯 Apache-2.0 仓 `fdbase/plugins/workspace-hub-chat`（保留 `app_workspace_hub_chat` 零 `DROP TABLE`）；`trusted_esm` 强制 Ed25519 / TUF-Lite 验签，第三方社区插件严锁 Tier 1 Tone IR 或零 `allow-same-origin` 沙盒 iframe。 | `TestStage3PhysicalExcisionRatchet` + `manifest/trusted_esm_test.go` → **100% PASS** |
| **红线 7** | **Tone UI v1.3、HCI v2.0、Web 主包 `≤ 200 KB gzip` 与 Electron `< 3,000 LOC` 红线**：100% `--tone-*` 变量、零 `#hex`/`rgba()`、零静息 `infinite` 动效、S0 零黑话、零 `@radix-ui`、零 `transition-all`。 | `@fdbase/tone-ui/ai` 与 `CopilotDrawer` 全异步分包，主包 `index-*.js ≤ 185 KB gzip` 且 0 AI 原语符号泄漏；草稿隐藏 `fdb://`、Context Gauge L0 隐藏 `Token/k/$`；Desktop 原生采集/脱敏/SSE 缓存下沉 Rust `edge-core`，Electron 主进程仅增 `≤ 20 LOC`（总计 `≤ 2,950 < 3,000 LOC`）。 | `G-BASE-04` + `tone.mjs audit` + `check-repo-hygiene.py` → **100% PASS** |
| **红线 8** | **双轨许可隔离与 Clean-Room 零传染红线**：严守宁波星核创智科技有限公司商业开源轨道与纯 Apache-2.0 生态轨道边界，零源码搬运、零病毒/署名传染依赖。 | 全链路执行 4 步 Spec-Driven Clean-Room 原创实现；全依赖树锁定 6 类宽松 SPDX 白名单，CI 硬拉黑 `@strudel/web`（AGPL）、`elkjs`（EPL）、`Twemoji`（CC-BY）与 ICU `cjdict`。 | `G-P0-04` `scripts/check-licenses.sh` SPDX 硬阻断门禁 → **100% PASS** |

---

### 5.2 CI 自动化棘轮门禁清单（全部接入 `.github/workflows/ci.yml` `CI Gate` 必过项）

#### 1. 既有宪法基线门禁（全阶段永久生效，零豁免）

| 门禁编号 | 守护目标 | 测试文件 / 脚本路径 | 可执行验证命令 | 硬阻断阈值 |
| :-: | :--- | :--- | :--- | :--- |
| **G-BASE-01** | Go 微核 AST 单向依赖、L1 5 子包锁死、零 `conversations` 回流 | `server/internal/arch_boundary_test.go` | `cd server && go test -count=1 ./internal -run 'TestArchitectureBoundary\|TestTopLevelInternalAndCmdDirectoryAllowlist\|TestCoreSubpackageAllowlist\|TestPlatformDBPureInfraOnly\|TestL3APICrossModuleImportRatchet\|TestConversationsModuleExternalImportRatchet'` | **0 违规** |
| **G-BASE-02** | L3 零跨模块 SQL、零跨积木 FK、表唯一归属 | `server/internal/sql_ownership_lint_test.go` | `cd server && go test -count=1 ./internal -run 'TestModuleSQLTableOwnershipRatchet\|TestModuleMigrationsZeroCrossBrickForeignKeys\|TestBootstrapZeroDirectDomainSQL'` | **0 违规** |
| **G-BASE-03** | Go 单文件体积上限与办公套件物理切除棘轮 | `server/internal/file_size_ratchet_test.go` · `workspace_decouple_ratchet_test.go` | `cd server && go test -count=1 ./internal -run 'TestProductionGoFileSizeRatchet\|TestStage3PhysicalExcisionRatchet'` | **0 超限 / 0 耦合** |
| **G-BASE-04** | Web 主包 `≤ 200 KB gzip`、Tone UI v1.3 与 HCI v2.0 守卫 | `web/src/__tests__/tone-ui-compliance.test.ts` · `hci-guardrails.test.ts` | `pnpm --dir web check && pnpm --dir web test && pnpm --dir web build` | `index-*.js ≤ 204,800 B` gzip；`MUST: 0, SHOULD: 0` |
| **G-BASE-05** | 文档/ADR/DECISIONS 只追加与部署编排一致性 | `scripts/check-docs.py` · `Makefile` | `make check-docs && make verify-deploy` | **0 断链 / 0 篡改** |

#### 2. 本次新增专项阻断棘轮（随 Phase 0 / 1 / 2 PR 同步入库锁死）

| 门禁编号 | 阶段 | 所防生产事故（对标 §3 铁律） | 新增测试文件 / 脚本路径 | 可执行验证命令 | 硬阻断量化阈值 |
| :-: | :-: | :--- | :--- | :--- | :--- |
| **G-P0-01** | Phase 0 | 512 MB 误扣 `KindPi` 锁死并发与 OOM 悬崖 | `server/internal/platform/memory/admission_budget_test.go` | `cd server && go test -race -count=1 ./internal/platform/memory/...` | 512 MB 模拟 cgroup 下 `TotalBudgetMB == 352`；`KindGatewayRun=2M` 满 50 路返 `429`；`KindQJS=32M` 超 3 槽自动排队互斥 |
| **G-P0-02** | Phase 0 | 铁律 #10：嵌套占连接致连接池永久互等死锁（`PM-415`） | `server/internal/runtime/agent/single_conn_deadlock_test.go` · `server/internal/modules/workflows/single_conn_deadlock_test.go` | `cd server && go test -race -timeout=30s -count=1 -run TestSingleConnNoDeadlock ./internal/runtime/agent/... ./internal/modules/workflows/...` | PG 池强制 `MaxConns=1` 跑完 16 并发 Run / Steer / DAG 读写：**0 超时、0 死锁** |
| **G-P0-03** | Phase 0 | 铁律 #9：双模式自批越权、`#20` 公开泄密与 Steer 绕审 | `server/internal/core/approvals/scope_and_mode_ratchet_test.go` | `cd server && go test -race -count=1 ./internal/core/approvals/...` | `enterprise` 自批与非发起人 `/clarify` 100% 返 `403`；`CancelWithReason` 零改 `CHECK` 约束；严禁外泄 `allow_always` |
| **G-P0-04** | Phase 0 | 红线 8：全依赖树 SPDX 零传染与 4 大红牌组件阻断 | `scripts/check-licenses.sh` | `bash scripts/check-licenses.sh` | 非 6 类宽松 SPDX 许可 **`== 0`**；命中 `AGPL/GPL/EPL/SUL/CC-BY/strudel/elkjs/twemoji` 立即失败 |
| **G-P1-01** | Phase 1 | 铁律 #1 & #2：无证快照丢字与 `reset` 假完成（`PM-011/012`） | `web/src/__tests__/thread-state-ledger.test.ts` | `pnpm --dir web exec node --test src/__tests__/thread-state-ledger.test.ts` | L-01~L-10 全部 10 组不变量 + 20 组乱序回归 **0 丢字**；`reason: "reset"` 完成副作用触发次数 **`== 0`** |
| **G-P1-02** | Phase 1 | 铁律 #3：流式热路径深拷贝风暴与大输出撑爆（`PM-197`） | `server/internal/runtime/agent/stream_alloc_bench_test.go` | `cd server && go test -run=^$ -bench='BenchmarkRunEventRing\|BenchmarkGuardsZeroAlloc' -benchmem ./internal/runtime/agent/...` | 三大熔断器 `Feed` **`0 allocs/op`**；单帧广播堆分配 **`≤ 2 KiB/op`**（50 观众零线性增长）；`>32 KiB` 100% 转 CAS |
| **G-P1-03** | Phase 1 | 铁律 #5：DeepSeek `call_0` 串台与 Anthropic 签名 400 死锁 | `server/internal/core/gateway/provider_compat_golden_test.go` · `server/internal/runtime/agent/thinking_ledger_test.go` | `cd server && go test -race -count=1 ./internal/core/gateway/... ./internal/runtime/agent/...` | 跨轮 `call_0` 100% 重写配对；切模型/压缩/坐标报错 3 类场景 `HTTP 400` 未恢复率 **`== 0%`** |
| **G-P1-04** | Phase 1 | 铁律 #4：巨型轮压缩爆炸、中断漏写与硬事实丢失（`PM-248`） | `server/internal/runtime/agent/compaction_invariants_test.go` | `cd server && go test -race -count=1 -run TestAnchoredCompaction ./internal/runtime/agent/...` | 800-step 巨轮压后 `≤ 50%` 预算；5 类退出路径 100% 落盘解锁；24 项预设 UUID/URI/约束留存率 **`≥ 95%`** |
| **G-P1-05** | Phase 1 | 铁律 #8 & #9：`500ms/350ms` 郊狼时间、IME 尾帧与 `1500ms` 守卫 | `web/src/__tests__/ui/composer-approval-guards.test.tsx` | `pnpm --dir web exec vitest run src/__tests__/ui/composer-approval-guards.test.tsx` | `500ms/350ms` 内指针误发 **`== 0`**（键盘 `Enter` 正常）；IME `16ms` 尾帧误发 **`== 0`**；打字 `<1500ms` 误拒突发审批 **`== 0`** |
| **G-P1-06** | Phase 1 | 铁律 #6 & #12：2,000 工具 DOM 裁剪、零永动动画与首包符号隔离 | `web/src/__tests__/ui/stream-culling-perf.test.tsx` | `pnpm --dir web test && pnpm --dir web build` | 2,000 工具单消息活跃 DOM **`≤ 200`**；流式 Delta 历史气泡重渲染 **`== 0`**；主包 `index-*.js` 含 `TONE_AI_OFFICIAL_SLUGS` **`== 0`** |
| **G-P2-01** | Phase 2 | 铁律 #7：10 轮连续会话（含记忆更新与重启）前缀零抖动 | `server/internal/runtime/agent/prompt_prefix_stability_test.go` | `cd server && go test -count=1 -run TestPromptPrefixDeterminism ./internal/runtime/agent/...` | 连续 10 轮（含激活新 Skill 与记忆版本递增）Layer A `StaticSystemPrompt` SHA-256 一致率 **`100%`** |
| **G-P2-02** | Phase 2 | 512 MB cgroup 真实容器 50 流 + 4 压缩 + 3 QJS 混跑浸泡 | `server/tests/e2e/mem512_agent_stream_soak_test.go` | `docker run --rm --memory=512m --memory-swap=512m fdbase-test-runner go test -tags=e2e -timeout=10m -run Test512MB50ConcurrentStreams ./tests/e2e/...` | 混跑 5 分钟：**0 OOMKilled、峰值 RSS `≤ 320 MiB`、排空回收后稳态 RSS `≤ 165 MiB`** |
| **G-P2-03** | Phase 2 | Desktop `< 3,000 LOC` 硬红线与四端 Wire Golden 契约对齐 | `fdbase-desktop/scripts/check-repo-hygiene.py` · `docs/contracts/mobile/` | `python3 scripts/check-repo-hygiene.py` + 四端 Golden 向量测试 | Electron 主进程 **`< 3,000 LOC`**（本次净增 `≤ 20 LOC`）；Web/Desktop/iOS/Android Ledger 黄金测试 **100% 一致** |

---

## 6. 可执行 PR 栈与分阶段验收路线

全部研发工作按 **Worktree-First & PR-First**（`DECISIONS #31`）拆解为 **12 个职责单一、可独立回归、可秒级无损回滚的原子 PR**，分三个阶段推进：

```mermaid
flowchart TB
  subgraph Phase0["Phase 0: 止血贯通与 L2 流式地基 (Week 1-2)"]
    PR01["PR-01 (fdbase): 512MB 准入拆分 + Layer 0 platform/qjs + SPDX/单连接棘轮"]
    PR02["PR-02 (fdbase): L2 RunEventRing + /events /steer /clarify + What-If 依赖倒置"]
    PR03["PR-03 (fdbase): @fdbase/tone-ui/ai 二级桥接 + 5 大 contextProvider + CopilotDrawer"]
    PR04["PR-04 (fdbase): ThreadStateLedger + SendKey + 四重 IME + 500/350ms 防误触基座"]
  end

  subgraph Phase1["Phase 1: 核心百倍交互与防退化内核跃升 (Week 3-5)"]
    PR05["PR-05 (fdbase): 五段式 GatewayRunner + 0-Alloc 三熔断器 + 四层看门狗"]
    PR06["PR-06 (fdbase): 四层保 Cache 前缀 + 单调 activeTools 自愈 + 4 段 BlobStore 压缩 + ThinkingLedger"]
    PR07["PR-07 (fdbase): 原子 @ 物化/五源 / + 流内 What-If HITL 卡 + ToneClarificationCard 1-9 直答"]
    PR08["PR-08 (fdbase): SubRowViewportCuller + 增量 Markdown/Mermaid + Activity Rail + /side 旁聊"]
    PR09["PR-09 (plugins): workspace-hub-chat 升 Tier 1.5 trusted_esm + 直通 SSE"]
  end

  subgraph Phase2["Phase 2: 高阶护城河与四端大一统 (Week 6-8)"]
    PR10["PR-10 (fdbase): compose 只读 PTC run_analysis_script + 轻量 spawn_subagent + MCP 1000页/OAuth"]
    PR11["PR-11 (desktop): Rust edge-core quick_ask.rs 显式脱敏采集 + 本地 SSE 环 (<3,000 LOC)"]
    PR12["PR-12 (ios + android + fdbase): 移动端原生 ThreadStateLedger/Steer/Clarify + 512MB 50流压测封版"]
  end

  PR01 --> PR02
  PR01 --> PR10
  PR02 --> PR03
  PR02 --> PR05
  PR04 --> PR03
  PR04 --> PR07
  PR04 --> PR08
  PR05 --> PR06
  PR03 --> PR07
  PR03 --> PR09
  PR06 --> PR10
  PR07 --> PR09
  PR08 --> PR09
  PR02 --> PR11
  PR04 --> PR12
  PR02 --> PR12
```

---

### 6.1 Phase 0：止血贯通与 L2 流式地基（1–2 周）

#### `PR-01`：512 MB 内存准入止血、Layer 0 `internal/platform/qjs` 下沉与基础安全棘轮
- **目标仓与精确路径**：`fdbase/fdbase`
  - `server/internal/platform/memory/{admission.go,admission_budget_test.go}`
  - `server/internal/platform/qjs/{sandbox.go,sandbox_test.go}`（从 `server/internal/modules/workflows/dag_sandbox_qjs.go` 提取，`workflows` 改为委托调用）
  - `server/internal/runtime/agent/{service.go,single_conn_deadlock_test.go}`
  - `server/internal/core/approvals/{service.go,scope_and_mode_ratchet_test.go}`（新增 `CancelWithReason`）
  - `scripts/check-licenses.sh` · `.github/workflows/ci.yml`
- **依赖顺序**：无前置依赖（Wave 起点）。
- **量化验收门槛**：
  1. `GatewayRunner` 切换为 `KindGatewayRun`（`2 MiB`），512 MB 预算下可同时准入 `≥ 32` 路纯 Go Run（原仅 1 路）；
  2. `G-P0-01`、`G-P0-02`（`MaxConns=1` 16 并发零死锁）、`G-P0-03`、`G-P0-04`（SPDX 零传染）与 `G-BASE-01~05` 全绿。
- **回滚条件**：纯内部平台重构与向后兼容方法扩展（原 `approvals.Service.Cancel` 签名不变），若异常可单 PR 原子 `git revert`，零数据库 Schema 回滚成本。

#### `PR-02`：L2 流式 `/events`、`/steer`、`/clarify` 三端点、HA HMAC 反代与 What-If 依赖倒置
- **目标仓与精确路径**：`fdbase/fdbase`
  - `server/internal/platform/ha/bus.go`（新增 `InternalRunEventsPath` / `InternalRunSteerPath` / `InternalRunClarifyPath`）
  - `server/internal/ext/contracts/agent_kernel.go`（`AgentStreamEnvelope`、`SteerRunRequest`、`Clarify*`、`ApprovalImpactPreviewer`、`PendingApprovalCanceller`）
  - `server/internal/runtime/agent/{event_ring.go,active_controller.go,service.go}`
  - `server/internal/compose/aiwiring/{impact_previewer.go,ai_wiring.go}`
  - `server/internal/api/agent/routes.go`（`RegisterRaw` 挂载 `/events` + `RegisterHuma` 挂载 `/steer`、`/clarify/{question_id}`）
- **依赖顺序**：依赖 `PR-01`。
- **量化验收门槛**：
  1. 同机/同区 SSE 首帧 `run.snapshot` / `thinking_delta` 延迟 **`< 50 ms`**（相较 4,000 ms 轮询提速 **80x+**）；
  2. `RunEventRing` 严格受限于 `256 帧 / 256 KiB`，50 路并发观众压测单帧广播分配 **`≤ 2 KiB/op`**，断连 `Last-Event-ID` 补齐与 `buffer.gap` 降级 100% 通过；
  3. 双节点 HA 模拟测试下跨副本 SSE / Steer / Clarify 100% 路由命中，`SimulateScenario` What-If 预览耗时 **`< 5 ms`** 且 0 DB 写入；OpenAPI 一致性与 `arch_boundary_test.go` Rule 8/9b/10 全绿。
- **回滚条件**：全部为新增端点与 `context_summary["impact_preview"]` 可选 JSONB 键，既有 `POST /api/v1/agent/runs` 与轮询读取接口 100% 保持原样，前端切回旧调用或 Revert PR 即无损回退。

#### `PR-03`：`@fdbase/tone-ui/ai` 二级懒加载桥接、5 大 `hub.contextProvider` 与主壳 `⌘J` `CopilotDrawer`
- **目标仓与精确路径**：`fdbase/fdbase`
  - `web/vite.config.ts` · `web/src/shell/bridges/tone-ui-ai-bridge.ts`
  - `web/src/shell/{plugin-host-facade.ts,trusted-esm-loader.ts,hub-slot-contracts.ts,builtin-plugins.ts,HubSlotHosts.tsx,ShellWorkspace.tsx,ShellHeader.tsx}`
  - `web/src/components/copilot/{CopilotDrawer.tsx,CopilotStreamClient.ts,useActiveFdbContext.ts}`
  - `server/internal/ext/manifest/trusted_esm.go` · `server/internal/server/router_trusted_esm.go`
- **依赖顺序**：依赖 `PR-02`、`PR-04`（可与 `PR-04` 并行开发后合入）。
- **量化验收门槛**：
  1. `dist/assets/index-*.js` **`≤ 185 KB gzip`**（硬门禁 `≤ 200 KB`）且 0 `TONE_AI_OFFICIAL_SLUGS` 符号；未按 `⌘J` 时首屏 Network **0 请求** `/assets/tone-ui-ai-bridge.js`；
  2. 在 Tables / KB / Ontology 页面按 `⌘J` 自动识别当前 `fdb://` 资源并默认以 `mode: "plan"` 流式响应；插件 `hub.toolRenderer` 故意抛错时 `HubSlotErrorBoundary` 零崩流降级为 `<ToneToolCallCard>`；
  3. `TestStage3PhysicalExcisionRatchet`（`WORKSPACE_SUITE_COMPILED_IN === false`）与 Ed25519 验签拒绝降级单测 100% 绿灯。
- **回滚条件**：设置环境变量 `FDBASE_TRUSTED_ESM_IMPORTMAP=0` 或隐藏 `CopilotDrawer` 入口即可秒级关闭，不影响主壳任何既有业务路由。

#### `PR-04`：跨端 `ThreadStateLedger`、`SendKey`、四重 IME 守卫与 `500ms/350ms` 防误触基座
- **目标仓与精确路径**：`fdbase/fdbase`
  - `web/src/lib/tone-ux-timings.ts`
  - `web/src/components/ui/{thread-state-ledger.ts,use-ime-guard.ts,use-stop-send-coyote-guard.ts,prompt-composer.tsx}`
  - `web/src/__tests__/thread-state-ledger.test.ts` · `web/src/__tests__/ui/composer-approval-guards.test.tsx`
- **依赖顺序**：无后端强阻塞，可与 `PR-01`/`PR-02` 并行开发。
- **量化验收门槛**：
  1. `G-P1-01`（L-01~L-10 全部 10 项账本门禁与 `reason: "reset"` 零副作用）100% 通过；
  2. `G-P1-05`（`500ms/350ms` 指针郊狼时间、Safari/WebKit `16ms` IME 尾帧 `Enter` 拦截、`1500ms` 打字守卫）100% 通过。
- **回滚条件**：纯前端状态对账层与输入守卫 Hook，可独立回退且零持久化数据副作用。

---

### 6.2 Phase 1：核心百倍交互与防退化内核跃升（3–5 周）

#### `PR-05`：五段式 `GatewayRunner` 重构、纯 Go `0-alloc` 三大退化熔断器与四层正交看门狗
- **目标仓与精确路径**：`fdbase/fdbase`
  - `server/internal/runtime/agent/{turn_pipeline.go,watchdog.go,guard_thinking_loop.go,guard_repeat_tool.go,guard_runaway_input.go,gateway_runner.go,stream_alloc_bench_test.go}`
  - `server/internal/core/gateway/{client.go,dedupe_tool_ids.go,provider_compat_golden_test.go}`（含 8 档 `ReasoningEffort`、`foldSSEToChatResponse`、`DedupeToolCallIDs`）
- **依赖顺序**：依赖 `PR-02`。
- **量化验收门槛**：
  1. `G-P1-02` 基准验证 `ThinkingLoopGuard.Feed` / `RunawayToolInputGuard.Feed` **`0 allocs/op`**；`< 4 KiB` 推理复读、连续 3/5 次剥离时间戳重复报错工具、16 KiB 周期失控参数 100% 按预期 Nudge/熔断且**绝不触发外层网络重试**；
  2. 上游持续发送 `: keepalive` 但无语义输出满 `180s` 准时熔断；进入 HITL 审批挂起 30 分钟期间看门狗 **0 误杀**。
- **回滚条件**：各熔断器与看门狗阈值支持配置热降级（设为 `0` 可单独旁路任一熔断器），协议对外完全透明。

#### `PR-06`：四层保 Cache 前缀、单调 `activeTools` 无感自愈、4 段 `BlobStore` 锚定压缩与 `ThinkingBindingLedger`
- **目标仓与精确路径**：`fdbase/fdbase`
  - `server/internal/runtime/agent/{turn_context.go,active_tools.go,compaction_anchored.go,compaction_gaps.go,thinking_ledger.go,gateway_prompt.go}`
  - `server/internal/runtime/agent/{compaction_invariants_test.go,thinking_ledger_test.go,prompt_prefix_stability_test.go}`
- **依赖顺序**：依赖 `PR-05`。
- **量化验收门槛**：
  1. `G-P2-01` 连续 10 轮多步工具与记忆递增场景下 `StaticSystemPrompt` SHA-256 零变化，实测支持 Prefix Cache 的上游渠道缓存命中率达 **`70%–90%`**；
  2. 误调 `DeferredCatalog` 工具时自动激活并在下一 step 调通，前端 SSE `Hidden: true` 零红框报错；
  3. `G-P1-03`（跨模型/压缩后 Anthropic `thinking.signature` 零 400 死锁）与 `G-P1-04`（800-step 巨轮压缩、5 类退出路径解锁、`BlobStore` 流式归档 `< 64 KiB`、硬事实留存 `≥ 95%`）全绿。
- **回滚条件**：`messages.content_json` `TurnContextEnvelope` 向后兼容历史纯文本消息（旧消息无固化块时自动走确定性降级重放），`BlobStore` 归档对象只读无侵入。

#### `PR-07`：零摩擦人机交互全闭环（原子 `@` 物化/五源 `/` + 流内 What-If HITL 卡 + `ToneClarificationCard`）
- **目标仓与精确路径**：`fdbase/fdbase`
  - `web/src/components/ui/{prompt-composer.tsx,composer-tokens.ts,approval-card.tsx,clarification-card.tsx}`
  - `web/src/components/tone/{token-meter.tsx,ai.tsx}`
  - `server/internal/api/spaces/` 或检索聚合路由（`GET /api/v1/context/refs/search` 强制 Space ACL + OSP/PSP + `#20` 公开频道 `['space:<space_id>']` 收敛）
- **依赖顺序**：依赖 `PR-03`、`PR-04`。
- **量化验收门槛**：
  1. 原子 `@` 重名消歧、退格整删、发送物化/编辑反物化、Type-to-Focus、20 层 `⌘Z` 附件撤销、Stash 栈、Ghost `Tab` 上屏与诚实 Context Gauge（L0 零 `Token/k/$` 黑话）全部通过 Vitest 交互单测与 `tone.mjs audit`（`MUST: 0, SHOULD: 0`）；
  2. 公开 `#频道` 下管理员输入 `@` 100% 搜不到私有受限文档/本体对象；
  3. 流内 `ToneApprovalCard` 完整呈现 What-If Diff、`45ms` Hitstop、`15s` 超时回滚、`Deny With Reason` → `/steer` 回流与跨端 `< 200 ms` 无闪烁消卡；`ToneClarificationCard` 支持 `1–9` 直答与中止草稿自动返还。
- **回滚条件**：前端组件级增量升级，`ToneClarificationCard` 仅在收到 `clarify.required` 事件时渲染，旧版纯文本对话 100% 兼容。

#### `PR-08`：60fps 长轨迹渲染管线、Activity Rail、时间轴 Minimap（S5 提案）与 `/side` 只读旁聊
- **目标仓与精确路径**：`fdbase/fdbase`
  - `web/src/components/tone/{subrow-viewport-culler.ts,ai-stream.tsx,stream-markdown.tsx,mermaid-morph.ts,reasoning-panel.tsx,shared-tick-clock.ts,chat-thread.tsx,tool-trace.tsx,sources-bar.tsx}`
  - `web/src/components/copilot/{SideChatPanel.tsx,SelectionFloatingToolbar.tsx,AttentionSidebar.tsx}`
  - `web/src/__tests__/ui/stream-culling-perf.test.tsx`
- **依赖顺序**：依赖 `PR-04`。
- **量化验收门槛**：
  1. `G-P1-06` 压测：单消息 2,000 工具调用活跃 DOM **`≤ 200` 节点**，滚动 P95 **`≤ 12 ms`**，300 Edit 会话互切首帧 **`≤ 16 ms`**，`⌘F` 搜索 1 帧解裁 100% 命中，4 并发后台流 CPU **`≤ 2%`**；
  2. 6 类高决策卡片 100% 独立跳出零误折叠；`150ms` Snap 批量折叠视口零跳动；
  3. Minimap 沉淀 Living KB 100% 锁定 `ADR-0007-S5` `pending_human_review` 零直写；`/side` 旁聊懒分支首次发消息前 0 后端写请求且默认锁定 `mode: "plan"`；Open Pinning 会话完成降权零列表塌陷。
- **回滚条件**：`SubRowViewportCuller` 与 Mermaid Morphing 均带特性开关与 `prefers-reduced-motion` 即时退化分支，异常时可零损降级回原生 `content-visibility: auto`。

#### `PR-09`：外置 `workspace-hub-chat` 平滑升格 Tier 1.5 `trusted_esm` 并直通真实 SSE
- **目标仓与精确路径**：`fdbase/plugins`（纯 **Apache-2.0**）
  - `workspace-hub-chat/fdbase-extension.json`（`renderMode: "trusted_esm"`, `hostSdkRange: ">=1.2.0 <2.0.0"`, `fallbackRenderTier: "l2_iframe"`）
  - `workspace-hub-chat/ui-src/{index.tsx,HubChatWorkspace.tsx,AgentRoomStage.tsx,SseLedgerStore.ts}` → 构建 `dist/index.mjs`（保留 `ui/app.js` 作降级兜底，保留 `sse.go`/`store.go`/`app_workspace_hub_chat` 全部后端与表结构）
- **依赖顺序**：依赖主仓 `PR-03`、`PR-07`、`PR-08`。
- **量化验收门槛**：
  1. 彻底移除 4s 轮询，直通 `ServeSSE` 后协作台首字延迟 **`< 150 ms`**，`dist/index.mjs ≤ 38 KB gzip`；
  2. 6 模式 AgentRoom、`DECISIONS #20` 公开频道守卫、禁用/卸载后 `app_workspace_hub_chat` 全表留存测试 100% 绿灯；模拟签名失效或旧版宿主时 0 白屏自动回落 `ui/index.html`（`l2_iframe`）。
- **回滚条件**：在 `fdbase-extension.json` 将 `renderMode` 切回 `"l2_iframe"` 重新打包 `.fdbpkg` 即可秒级回退至原 `ui/app.js`，后端与数据库零改动。

---

### 6.3 Phase 2：高阶护城河与四端大一统（4–6 周）

#### `PR-10`：只读 PTC `run_analysis_script`、轻量 `spawn_subagent` 与外部 MCP 1,000 页分页/Vault OAuth
- **目标仓与精确路径**：`fdbase/fdbase`
  - `server/internal/compose/toolproviders/ptc_analysis.go`
  - `server/internal/runtime/agent/subagent_tool.go`
  - `server/internal/modules/devstudio/{mcp.go,mcp_pagination.go,mcp_oauth.go,mcp_test.go}`
- **依赖顺序**：依赖 `PR-01`、`PR-06`。
- **量化验收门槛**：
  1. 跨 3 表 + Ontology 聚合基准任务从 8–11 轮降至 **`1–2 轮`**（Token 消耗下降 **`> 85%`**）；越权测试验证 PTC 内访问无权限行、PSP 脱敏列及公开 `#频道` 私有资料 **100% 被拦截/掩码**，恶意死循环或 `new Array(1e8)` 在 `32 MiB / 15s` 内干净熔断且宿主零 panic；
  2. `spawn_subagent` 深度 `> 1` 调用 100% 拒绝，父 Run 收到 `/steer` 时在途前台子代理 100% 无损晋升后台，父 Run `CancelRun` / `KillSwitchAll` 级联中止全部子代理；
  3. 外部 MCP `tools/list` 跨页拉取（上限 1,000 页 / 2,000 工具，`seenCursors` 防死循环）与多副本 `crypto.RowAAD` + `SSRFSafeClient` OAuth 2.1 PKCE 换票续期全链路通过。
- **回滚条件**：`run_analysis_script` 与 `spawn_subagent` 可通过 AgentProfile `DeniedTools` 或服务配置开关一键摘除；MCP OAuth 存储于既有 `auth_config_enc` 列，不影响存量 `bearer`/`header` MCP 服务。

#### `PR-11`：Desktop Quick Ask 下沉 Rust `edge-core`（显式脱敏采集 + 本地 SSE 环，死守 `< 3,000 LOC`）
- **目标仓与精确路径**：`fdbase/desktop`
  - `edge/crates/edge-core/src/{quick_ask.rs,ipc.rs,lib.rs}`
  - `desktop/src/{preload-quick-capture.ts,main.ts,edge-supervisor.ts}`（合计净增 `≤ +20 LOC`）
  - `desktop/src/launcher/quick-capture.ts`
- **依赖顺序**：依赖主仓 `PR-02`。
- **量化验收门槛**：
  1. `python3 scripts/check-repo-hygiene.py` 硬门禁通过：Electron 主进程安全微核总计 **`≤ 2,950 LOC < 3,000 LOC`** 且单行 `≤ 120 chars`；
  2. 默认打开 Quick Ask **0 自动截屏、0 读剪贴板、0 辅助功能弹窗打扰**；显式勾选后 `RedactEngine` 对测试向量中的 Bearer Token / AWS Key / PEM 私钥 / `.env` 脱敏命中率 **`100%`**；窗口关闭重开通过 Rust 256 帧缓存秒级续看流输出。
- **回滚条件**：Quick Ask 勾选框不启用时退化为既有纯文本 Quick Capture，零主窗口回归风险。

#### `PR-12`：iOS / Android 纯原生 `ThreadStateLedger` / Steer / Clarify 对齐与 512 MB 50 并发流浸泡封版
- **目标仓与精确路径**：`fdbase/ios` · `fdbase/android` · `fdbase/fdbase`
  - `fdbase-ios/Sources/FeatureChat/{ChatViewModel.swift,StreamingTurnBuffer.swift,ThreadStateLedger.swift}`
  - `fdbase-android/feature/chat/src/main/kotlin/com/fdbase/mobile/feature/chat/{ChatViewModel.kt,ThreadStateLedger.kt}`
  - `fdbase/docs/contracts/mobile/`（更新跨端 Ledger & Tone IR v2 Golden 校验向量并同步双端 `contracts/upstream-lock.json`）
  - `fdbase/server/tests/e2e/mem512_agent_stream_soak_test.go`
- **依赖顺序**：依赖 `PR-02`、`PR-04`。
- **量化验收门槛**：
  1. `G-P2-03` 四端（Web / Desktop / iOS / Android）共享 Golden 测试向量 100% 通过：弱网切页丢字率 **`0.00%`**，Android 乐观发送 `SendKey` 闪跳率 **`0.00%`**，双端 `call_0` 跨轮零串台，移动端原生 L1 Tone IR 卡片可直答 `/clarify` 并跨端 `< 200 ms` 同步消卡；
  2. `G-P2-02` 真实 `--memory=512m --memory-swap=512m` Docker 容器下 **50 路并发 SSE + 4 路流式压缩 + 3 路 QuickJS Wasm** 持续混跑 5 分钟：**`0` OOMKilled、峰值 RSS `≤ 320 MiB`、负载排空后稳态 RSS `≤ 165 MiB`**，正式达成 `ADR-0017` 百倍立宪封版标准。
- **回滚条件**：移动端通过 `upstream-lock.json` 锁定契约版本，若服务端未升级新端点，客户端在收到 `404` 时自动优雅隐藏内联 Steer/Clarify 控件回退标准消息发送。


