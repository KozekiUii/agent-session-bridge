# agent-session-bridge (`asb`) 设计规格

- 日期：2026-12-04
- 状态：草案 v4（已按两轮独立审阅意见修订；v1 范围收窄为 Windows），待用户审阅
- 协议：MIT
- 参考：[xhluca/session-migrate](https://github.com/xhluca/session-migrate)（MIT）。借鉴其架构和公开的格式说明，不复制代码。

## 1. 背景与目标

开发者经常在多个 coding agent 之间切换，比如额度用完、想换模型，或者在桌面端和 CLI 之间来回用。`asb` 是一个轻量的命令行工具，可以随时把一个工具里的历史会话迁移到另一个工具，并在目标工具里接着聊。

**目标**

1. 在以下 5 个端点之间双向迁移：
   - Claude Code（`claude`）
   - Codex（`codex`）
   - Pi（`pi`）
   - Antigravity 桌面版（`agy-desktop`）
   - Antigravity CLI（`agy-cli`）
2. 尽量生成原生、可以直接 resume 的会话。做不到时，生成上下文交接文件（handoff）。
3. Go 单二进制，零运行时依赖，开源到 GitHub。
4. **v1 只验证、只发布 Windows 10/11（amd64、arm64）。**
   - 代码保持可移植：平台相关的实现只放在 `*_windows.go` 里；其他平台只提供桩实现，返回“暂不支持该平台”的错误。
   - CI 对 darwin 和 linux 只做编译检查。
   - macOS / Linux 的实际支持放到 v2。

**成功标准**

- 一条命令完成迁移，并打印在目标工具里继续该会话的方法。
- 迁移后，在目标工具中能看到原会话的用户消息和助手回复，并且可以直接追问。
- 不修改源会话。目标会话一律用新 ID 新建，不覆盖任何已有会话，失败时不留下写了一半的状态。
- 无法迁移的内容（thinking、图片等）在结果清单里计数，不悄悄丢掉。

## 2. 非目标（v1）

- 后台常驻进程或自动双向同步。
- 迁移思维链（thinking / reasoning / signature）。私有推理不在可移植范围内。
- 迁移子代理会话（subagent / sidechain）、图片附件、权限、MCP 状态、记忆、凭证。
- **跨格式时把工具调用映射成目标端的原生工具调用**。v1 跨格式时统一转成文本，同格式时保留原生调用，见第 9 节。
- 通过 Antigravity 本地 API 注入会话。v1 的 Antigravity handoff 只生成 Markdown 文件。
- 上述 5 个端点以外的工具。架构上预留扩展点。
- 跨机器同步。用户可以自己拷贝会话目录，再用 `--home` 指定读取位置。
- 在 macOS / Linux 上运行、测试和发布（整体推迟到 v2）。

## 3. 已确认决策

| 决策 | 结论 |
| --- | --- |
| 迁移深度 | 分级：Claude、Codex、Pi 默认原生写入；Antigravity 默认 handoff，原生写入需显式指定 `--mode native` |
| 技术栈 | Go，`CGO_ENABLED=0`，单二进制 |
| 使用方式 | 按需运行的 CLI，支持交互式选择，也支持全参数非交互调用 |
| 架构 | 以中间表示（IR）为中心：每个端点只实现一对 Reader / Writer |
| Antigravity | 桌面版和 CLI 都支持，都可以作为源和目标 |
| 名称 | 仓库 `agent-session-bridge`，命令 `asb` |
| 平台 | v1 只支持 Windows（amd64 + arm64），代码保持可移植，macOS / Linux 放到 v2 |

## 4. 支持矩阵与默认模式

| 端点 | 作为源 | 默认目标模式 | 原生目标 | handoff 目标 |
| --- | --- | --- | --- | --- |
| `claude` | ✅ | `native` | ✅ | ✅ Markdown |
| `codex` | ✅ | `native` | ✅ | ✅ Markdown |
| `pi` | ✅ | `native` | ✅ | ✅ Markdown |
| `agy-desktop` | ✅ | `handoff` | ⚠️ 需加 `--mode native`；版本未验证时还需加 `--experimental` | ✅ Markdown |
| `agy-cli` | ✅ | `handoff` | ⚠️ 需加 `--mode native`；版本未验证时还需加 `--experimental` | ✅ Markdown |

**`--experimental` 的唯一作用**：放行不在"已验证版本列表"中的版本。不影响其他任何预检项。

**降级规则**（全局统一）

- 用户没有显式传 `--mode` 时：如果原生写入的**预检**失败（表结构不符、版本未验证且没有 `--experimental`、目标应用正在运行），自动降级为 handoff，并在输出里说明原因。
- 用户显式传了 `--mode native` 时：预检失败直接报错，不降级。
- 降级只允许在**任何写入发生之前**进行。只要开始写入，失败就整体回滚，绝不留下写了一半的状态。

同格式迁移（例如 `claude` → `claude`）也走 Reader → IR → Writer，结果是一个新 ID 的规范化副本。

## 5. 各端点格式要点

下面的内容基于本机观察（Windows，2026-12）。默认路径全部由 `os.UserHomeDir()`（即 `%USERPROFILE%`）拼接得到；macOS / Linux 上的路径放到 v2 验证。

**根目录覆盖**：每个端点的根目录都可以覆盖，优先级如下：

1. `--home <端点>=<dir>`
2. `ASB_<端点>_HOME`，即 `ASB_CLAUDE_HOME`、`ASB_CODEX_HOME`、`ASB_PI_HOME`、`ASB_AGY_DESKTOP_HOME`、`ASB_AGY_CLI_HOME`
3. 工具自己文档化的环境变量，如 `CLAUDE_CONFIG_DIR`、`CODEX_HOME`
4. 默认路径

**通用读取规则**

- 不认识的记录类型一律忽略，计入 `ignored:<type>`，不触发"失败即停"。
- `system` 和 `developer` 角色的消息（例如 Claude 的 system 记录、Pi 中 `role=system` 的 message）不进入 IR，计入 `ignored:system`。
- 只有当会话结构本身无法确认时才报错，例如分支链断裂或版本号不受支持。
- cwd 一律从会话记录本身读取，不从目录名反推，因为目录名编码有损，中文路径编码后会冲突。

### 5.1 Claude Code（观察版本 2.1.335）

- **路径**：`~/.claude/projects/<编码目录>/<uuid>.jsonl`。
  - 目录名的编码规则：cwd 中每个非 ASCII 字母数字字符都替换成 `-`。
  - 写入时按此规则生成目录名；读取时不依赖它。
- **读取**：
  - **活跃分支**：取文件中**最后一条** `last-prompt` 的 `leafUuid`，沿 `parentUuid` 回溯。如果没有 `last-prompt`，就以时间戳最新、且不是 sidechain 的叶子节点作为起点。
  - **排除**：`isSidechain=true` 和 `isMeta=true` 的记录。
  - **压缩摘要**：带压缩摘要标记的 user 记录（`isCompactSummary`）映射为 `compaction` 事件。
  - **内容块**：`text`、`tool_use`、`tool_result` 映射到 IR；`thinking` 只计数。
  - **忽略**：`attachment`、`mode`、`permission-mode`、`file-history-snapshot`、`atis-latch`、`api-request*` 等记录。
- **写入**：生成线性的 `parentUuid` 链和 user / assistant 记录（Anthropic message 格式），补齐 `sessionId`、`cwd`、`timestamp`、`uuid`，并在末尾写一条 `last-prompt`。
- **继续会话**：`cd <cwd> && claude --resume <id>`。

### 5.2 Codex（观察版本 codex-cli 0.173）

- **路径**：`~/.codex/sessions/YYYY/MM/DD/rollout-<时间戳>-<uuid>.jsonl`，归档会话在 `~/.codex/archived_sessions/`。
- **读取**：
  - **paginated 格式**（本机全部会话都是这种）：
    - 支持完整的根 rollout：校验 `ordinal` 连续。
    - 可见轮次**只从 `event_msg.item_completed` 取**：用户消息和助手消息映射为 `message`。
    - 工具类 TurnItem（如 `CommandExecution`、`McpToolCall`、`Extension`）在 v1 一律转成文本，计入 `tool_as_text`，即使目标也是 Codex。这类 TurnItem 到 legacy `function_call` 的映射留到 v2。
  - **legacy 格式**：从 `response_item` 回放，包括 `message`、`function_call(_output)`、`custom_tool_call(_output)`。
  - **报错的情况**：存在外部 `history_base`，或者是子代理派生的 rollout（`attached_thread_parent_id` 或 spawn edge 不为空）。
  - **消息过滤**，以下内容不进入 IR：
    - `developer` 和 `system` 角色的消息。
    - 注入型上下文 user 消息：文本以 `<environment_context>`、`<user_instructions>`、`# AGENTS.md`、`<external_codex_apps_open_page>` 等标记开头的。前缀清单在实现阶段对照真实记录补全，计入 `ignored:injected_context`。
    - `reasoning` 只计数。
    - `token_count`、`turn_context`、`world_state` 等运行时记录忽略。
- **写入**：
  - 生成 **legacy** rollout：`session_meta`，加上 `response_item`（message、function_call、function_call_output），再加上界面展示需要的 `event_msg`（`user_message`、`agent_message`）。
  - 在 `session_index.jsonl` 追加一行 `{"id","thread_name","updated_at"}`。`updated_at` 是 RFC3339（UTC）字符串，例如 `2026-11-26T02:55:25.9768693Z`。这个文件没有 `rollout_path` 字段。
  - 在 M1 阶段验证 Codex 是否会从 rollout 自动回填 `state_5.sqlite` 的 `threads` 表：
    - 会：不写 SQLite。
    - 不会：Codex 进程没在运行、且表结构校验通过时，在 `BEGIN IMMEDIATE` 事务里插入，设置 `history_mode='legacy'`；否则按降级规则处理。
- **继续会话**：`codex resume <id>`。

### 5.3 Pi（观察版本 1.8.0，会话格式 v3）

- **路径**：`~/.pi/agent/sessions/<编码目录>/<ISO 时间戳>_<uuid>.jsonl`。
  - 目录名的编码规则：把 cwd 中的 `\`、`/`、`:` 替换成 `-`，首尾各加 `--`。`.`、`_` 和中文等字符保留。
  - 例子：`C:\Users\Komoribi\.orca\bots\bot-2` → `--C--Users-Komoribi-.orca-bots-bot-2--`，`E:\Study\科研` → `--E--Study-科研--`。
  - 在 M1 阶段用更多样本验证这条规则。
- **读取**：
  - 首行必须是 `{"type":"session","version":3,...}`，版本不是 3 就报错。
  - 记录通过 `id` / `parentId` 组成一棵树。取文件中最后一条记录所在的根到叶路径作为活跃分支。
  - `message` 映射到 IR；`model_change`、`thinking_level_change`、`session_info` 忽略。
  - 列表时跳过 `__pi-desktop-usage-bridge__` 这类非对话目录。
- **写入**：v3 头部，加上线性的 `message` 记录（角色为 `user`、`assistant`、`toolResult`，内容块为 `text`、`toolCall`）。
- **继续会话**：在 M1 阶段验证，候选命令是 `pi --session <path>` 或 `pi -r`。

### 5.4 Antigravity（桌面版和 CLI 共用一个适配器）

**变体按根目录区分。** 列表和读取以 `<根目录>/conversations/*.db` 为准。`conversation_summaries` 表在两个根目录之间是交叉的：本机桌面版索引里有指向 CLI 会话的行，CLI 索引里也有指向桌面版的行。所以这张表只用来补标题，不用来枚举会话。

| 参数 | `agy-desktop` | `agy-cli` |
| --- | --- | --- |
| 根目录 | `~/.gemini/antigravity` | `~/.gemini/antigravity-cli` |
| 新建会话时 `trajectory_meta.source` | `1` | `17` |
| 摘要 proto 缓存文件 | `agyhub_summaries_proto.pb` | `jetbox_summaries_proto.pb` |
| summaries 行的 `app_data_dir` | `antigravity` | `antigravity-cli` |
| 运行中检测（按可执行文件路径） | `%LOCALAPPDATA%\Programs\antigravity\` 下的 `Antigravity.exe`、`language_server.exe` | `%LOCALAPPDATA%\agy\bin\agy.exe` |
| 观察版本 | 桌面版 hub-2.38.0 | agy 1.5.23 |

- 读取时，同一根目录下 `trajectory_meta.source` 为 `1` 或 `17` 的会话都接受，因为桌面版目录里实际存在 `source=17` 的会话。
- summaries 行的 `status` 固定写 `CASCADE_RUN_STATUS_IDLE`。`source` 取同根目录下、有对应 db 的现有行里最常见的值，没有样本时写空字符串。

**会话库**

- SQLite 表：`trajectory_meta`、`steps`、`gen_metadata`、`executor_metadata`、`parent_references`、`trajectory_metadata_blob`、`battle_mode_infos`。
- `trajectory_type=4`，`pragma user_version` 接受 `0` 或 `1`。

**读取**

- 先用 `VACUUM INTO` 把会话库快照到私有临时目录（包含已提交的 WAL 数据），校验表结构，然后用最小的 protobuf wire 解码器解析 `steps.step_payload`：
  - `14`（用户输入）：字段 19 → 2 是文本。
  - `15`（模型回复）：字段 20 → 1 是文本，字段 20 → 7 是工具调用（1=ID、2=名称、3=参数 JSON）。
  - `132`（通用工具结果）：字段 140，结果文本在 140 → 2 → 1。
  - 其他类型，包括本机观察到的 `17`、`23`、`101`，计为 `opaque:agy-step-<n>`。
- 没有任何类型 `14` 记录或没有任何 step 的会话（本机 CLI 8 个里有 7 个是这样），在列表中标记为 `empty`，默认隐藏，不报错。
- `brain/<id>/.system_generated/logs/transcript_full.jsonl` 只在测试中用来交叉校验，不作为数据来源，因为覆盖不全。

**原生写入**（实验性，需要 `--mode native`）

预检步骤，任一失败就按第 4 节的规则降级或报错：

1. 目标根目录的 `conversation_summaries` 表结构与已知结构完全一致。
2. 对应变体的进程没在运行。
3. 版本在"已验证版本列表"中，或者用户加了 `--experimental`。这个列表初始为空，M3 在本机的 agy 1.5.23 和桌面版 hub-2.38.0 上做完真实客户端验证后再加入。

生成新的会话库，每个 step 必须同时满足：

- **状态**：`steps.step_type` / `status` 列的值和 payload 里的字段 1（类型）、字段 4（状态，`3`=完成，`7`=错误）一致。
- **模型回复**（类型 15）带新生成的消息 ID（字段 20 → 6）。
- **Step metadata**：字段 5，其中字段 20 存 trajectory UUID（1）、step 索引（2）、会话 UUID（4）。同一份 metadata 也写进 `steps.metadata` 列。
- **工具结果**（类型 132）的 metadata 字段 4 **内嵌完整的工具调用消息**（1=ID、2=名称、3=参数 JSON），和类型 15 中对应的工具调用保持一致。参考文档指出只写 ID 不够，缺少完整内嵌时工具调用和结果会被悄悄丢掉。
- `trajectory_meta` 和 `trajectory_metadata_blob`（`main`）只写最小字段：workspace URI、创建时间、根会话 UUID 等，以参考文档为基准，在本机版本上验证。其余表建成空表。

发布顺序（不是单一事务，每一步都可以回滚）：

1. 把会话库写到私有临时目录，回读校验。
2. 以不覆盖方式发布到 `conversations/<新 uuid>.db`。
3. 在 summaries 库里用 `BEGIN IMMEDIATE` 插入一行并提交。
4. 读取 proto 缓存并记下哈希，加入新条目后写成临时文件；替换前再核对一次哈希：
   - 没变：原子替换。
   - 变了：放弃更新缓存，提示重启应用。
5. 某一步失败时，按逆序撤销：恢复缓存（仅当缓存在我们替换后没有再被改过）、删除 summaries 行、删除新建的 db。

**handoff 写入**：生成 Markdown 交接文件，见第 10 节。

**继续会话**

- `agy-cli`：`agy --conversation <id>`，M3 验证。
- `agy-desktop`：启动应用后在会话列表里打开。
- handoff 模式：打开一个新会话，把交接文件的路径或内容发给 agent。

## 6. 架构

```text
cmd/asb/                 CLI 入口与参数解析
internal/ir/             Session / Event 类型与损耗计数
internal/adapter/        Adapter 接口与注册表
internal/adapter/claude/
internal/adapter/codex/
internal/adapter/pi/
internal/adapter/agy/    桌面版和 CLI 两个变体，用 Variant 参数区分
internal/pairing/        工具调用与结果的配对校验和修复（第 9 节）
internal/handoff/        历史压缩与 Markdown 渲染
internal/fsx/            不覆盖发布、私有目录、快照、清理
internal/sqlitex/        纯 Go SQLite（modernc.org/sqlite）封装和表结构校验
internal/pbwire/         有界的 protobuf wire 编解码（不生成代码）
internal/proc/           进程检测（按可执行文件路径）：proc_windows.go 用 golang.org/x/sys/windows 的
                         Toolhelp32 快照和 QueryFullProcessImageName；proc_other.go 是桩实现，返回 ErrUnsupportedPlatform
testdata/                合成 fixture（禁止放真实会话）
```

**Adapter 接口（示意）**

```go
type Adapter interface {
    Name() string                                    // claude | codex | pi | agy-desktop | agy-cli
    Detect(home string) (Installation, error)        // 路径、版本、是否正在运行
    List(ctx context.Context, f ListFilter) ([]SessionInfo, error)
    Read(ctx context.Context, ref SessionRef) (*ir.Session, error)
    Preflight(ctx context.Context, opt WriteOptions) error // 只检查，不写任何东西
    Write(ctx context.Context, s *ir.Session, opt WriteOptions) (WriteResult, error)
}
```

**IR 模型**

```go
type Session struct {
    SourceTool, SourceID string
    Cwd, Title, Model    string
    CreatedAt, UpdatedAt time.Time
    Events               []Event
    Losses               map[string]int // 如 "thinking": 12、"image": 1、"opaque:agy-step-101": 3
}

type Event struct {
    Kind       Kind   // message | tool_call | tool_result | compaction
    Role       Role   // user | assistant
    Text       string
    ToolCallID string
    ToolName   string // 源端原始工具名
    ArgsJSON   string
    IsError    bool
    Time       time.Time
}
```

thinking、opaque、ignored 都不进入 `Events`，只在 `Losses` 中计数。

## 7. CLI 设计

```text
asb doctor                       检测各端点的路径、版本、是否正在运行
asb list    [--from <端点>] [--cwd <dir> | --all] [--include-empty] [--limit 20] [--json]
asb inspect <会话> [--json]      显示结构统计，不输出正文
asb migrate [<会话>] --to <端点> [--from <端点>] [--latest]
            [--mode native|handoff] [--experimental] [--cwd <dir>]
            [--budget <字符数>] [--dry-run] [--json]
asb export  <会话> --format md|ir [--budget <字符数>] [-o <file>]
asb version
全局参数：--home <端点>=<dir>（可以重复）
```

- **会话引用**：`<端点>:<id>`、唯一的 ID 前缀，或会话文件路径。
- **`--cwd`**：
  - `list`：按这个工作目录过滤，默认是当前目录。
  - `migrate`：指定目标会话记录的工作目录，默认沿用源会话的 cwd。
- **交互**：在 TTY 中省略 `<会话>` 时，列出当前 cwd 下最近的会话（带编号），输入编号选择，不引入 TUI 依赖。非 TTY 环境下必须提供 `<会话>` 或 `--latest`。
- **`--dry-run`**：完整执行读取、转换、预检和校验，但不写任何目标文件和清单。读取快照时会在 `~/.asb/tmp/` 生成临时文件，结束时删除。
- **输出**：新会话 ID 和路径、实际使用的模式（以及降级原因）、损耗摘要、继续会话的方法。`--json` 输出稳定的机器可读结构。
- **退出码**：

| 退出码 | 含义 |
| --- | --- |
| `0` | 成功 |
| `1` | 一般错误 |
| `2` | 参数错误 |
| `3` | 源会话正在被写入，可以重试 |
| `4` | 版本或表结构不受支持 |
| `5` | 目标应用正在运行 |

## 8. 数据流

```text
定位源会话 → 一致性快照读取 → 源端 Reader 生成 IR → 配对校验与修复（第 9 节）
→ 选择模式（含 Preflight 和降级判断） → 目标端 Writer 生成字节 → 回读校验
→ 不覆盖发布 → 登记索引（如果需要） → 写入清单 → 打印继续会话的方法
```

- **清单**：`~/.asb/manifests/<migration-id>.json`。记录源和目标的标识、路径、哈希、版本、事件数和损耗计数，不包含消息正文。
- **不覆盖发布**：
  - 先写到同一目录下的临时文件，然后用 `os.Link` 硬链接到最终文件名。在 NTFS 上，目标已存在时这一步会失败，从而保证不覆盖；macOS 和 Linux 上语义相同，v2 可以直接复用。成功后删除临时文件。
  - 文件系统不支持硬链接时（如 FAT / exFAT），改用 `O_CREATE|O_EXCL` 直接创建最终文件写入，失败就删除。
  - 不使用 `os.Rename` 发布新文件，因为它在 Windows 上会覆盖已有文件。

## 9. 工具调用策略与配对规则

**v1 策略**

- **同格式迁移**：保留原生工具调用和结果，包括原始名称和参数。
- **跨格式迁移**：工具调用和结果都渲染成助手消息里的文本块，例如 `[工具 Bash] {"command":"..."} → 结果（截断到 2000 字符）…`，计入 `tool_as_text`。这样可以避免目标模型因为历史里出现不认识的工具名而报错。
- 跨格式的原生工具映射（例如 Claude `Bash` ⇄ Codex `shell`）留到 v2。

**配对规则**（同格式发布前必须满足）

- 每个工具调用 ID 唯一，结果出现在对应调用之后、下一条用户消息之前。
- **孤儿结果**（找不到对应调用）：转成文本，计入 `orphan_result`。
- **没有结果的调用**：补一条错误结果"（迁移时没有结果）"，计入 `missing_result`。
- **重复 ID**：重新分配 ID，计入 `duplicate_id`。
- **顺序错乱**：能确定调用和结果的对应关系就调整顺序；不能确定就转成文本，计入 `reordered` 或 `orphan_result`。
- 最终产物再做一次配对校验，不通过就不发布。

## 10. handoff 交接文件

- **输出位置**：`~/.asb/handoffs/<migration-id>.md`，或 `export -o` 指定的路径。
- **压缩规则**：
  - 保留所有用户消息和助手回复的文本。
  - 每个工具调用压成一行：`name(参数 ≤200 字符) → 结果 ≤500 字符`。
  - 默认字符预算是 60k，可以用 `--budget` 调整。超出预算时，从中间最早的轮次开始省略，保留第一条用户消息和最近的若干轮，并在被省略的位置插入"已省略 N 轮"。
- **文件头部**：来源端点、源会话 ID、cwd、时间范围，以及一段引导语：请先阅读以下历史，然后等待用户的下一条指令。
- **打印的操作提示**（按目标端点）：
  - `claude` / `codex` / `pi`：给出把文件内容作为第一条消息启动新会话的命令示例。
  - `agy-*`：提示新建会话，并把文件路径发给 agent。

## 11. 安全、隐私与错误处理

- **源只读**：所有源文件都只读打开，SQLite 用 `mode=ro` 加快照。读取前后比对文件的大小和 mtime，发生变化就返回退出码 3。
- **私有目录**：
  - `~/.asb/`（即 `%USERPROFILE%\.asb\`）及其子目录（`manifests`、`handoffs`、`backups`、`tmp`）放在用户目录下，依赖默认继承的 ACL（只有当前用户、SYSTEM 和管理员可以访问），README 中说明这一点。
  - 代码里仍然传 `0700` / `0600`，这两个权限位在 Windows 上无效，v2 在 Unix 上自动生效。
  - 快照等临时文件放在 `~/.asb/tmp/`，进程结束时（包括出错）删除。
  - 索引备份（含标题和预览）只保留最近 5 份。
- **运行中检测**：
  - 写 Codex `state_5.sqlite` 或原生写入 Antigravity 之前，都要检查对应进程，按可执行文件路径区分桌面版和 CLI。
  - 是否使用 `<根目录>/presence/` 下的锁文件辅助判断，在 M3 评估。
- **失败即停**：未知版本、未知表结构、会话结构无法确认时直接报错。错误信息包含端点、路径、期望值和实际值，以及建议的操作（例如去掉 `--mode native`，改用 handoff）。
- **不读凭证**：不读取、不复制 `auth.json`、OAuth token、API key。
- **不脱敏**：会话里如果有密钥等敏感信息，会原样进入目标会话和交接文件。README 中要明确提醒。

## 12. 测试策略

1. **单元测试**：每个 Reader / Writer 都用合成 fixture 做 golden 测试，覆盖文本、工具调用和结果、错误结果、thinking、分支、压缩摘要、注入型上下文、未知记录类型。
2. **路由矩阵**：5×5 所有组合（包括同格式）做往返断言：`Read(Write(IR))` 去掉已计数的损耗后，应与原 IR 语义一致；跨格式时工具调用以文本形式出现。
3. **配对测试**：孤儿结果、缺失结果、重复 ID、顺序错乱四种情况。
4. **Antigravity 结构测试**：生成的会话库通过表结构校验和 protobuf 回读；索引插入、缓存替换、回滚都在临时目录的副本上测试。
5. **故障注入**：源文件被并发写入、目标文件已存在、表结构不符、目标进程正在运行，都要返回预期的退出码；回滚后不能有残留文件。
6. **CI**：GitHub Actions
   - `windows-latest` 上运行 `go vet` 和 `go test ./...`。
   - 另做一步编译检查：`GOOS=windows`（amd64、arm64）、`GOOS=darwin`、`GOOS=linux` 各执行一次 `go build ./...`，确保代码始终可移植。
7. **发布前手动清单**：对每个目标端点，在真实客户端里完成一次"迁移 → 继续会话 → 追问"，并记录各工具的版本。

fixture 只用合成内容，禁止提交真实会话。

## 13. 发布与开源

- **仓库**：`github.com/<账号>/agent-session-bridge`。账号在发布时确认，当前 git 身份是 `KozekiUii`。
- **构建产物**：用 GoReleaser 构建 `windows_amd64.zip` 和 `windows_arm64.zip`，附带 `checksums.txt`。macOS / Linux 产物放到 v2。
- **安装方式**：
  - 从 GitHub Release 下载。
  - `go install github.com/<账号>/agent-session-bridge/cmd/asb@latest`。
  - 以后再考虑 Scoop bucket 和 winget。
- **仓库文件**：`LICENSE`（MIT）；`README`（中文和英文，包括支持矩阵、安全和隐私提示、对 session-migrate 的致谢）。
- **体积**：二进制目标不超过 25MB，体积主要来自纯 Go SQLite 驱动。

## 14. 风险

| 风险 | 影响 | 缓解 |
| --- | --- | --- |
| Antigravity / Codex 的私有格式随版本变化 | 读取或原生写入失效 | 结构校验不通过就停止；Antigravity 默认 handoff；已验证版本列表；fixture 回归测试；`doctor` 报告版本 |
| Antigravity 原生写入字段不全 | 写出损坏或缺内容的会话 | 默认 handoff，原生写入需要显式开启；严格按 §5.4 的字段清单；做真实客户端验证后才把版本加入白名单 |
| proto 缓存更新失败 | 新会话不出现在列表中 | 基于哈希的乐观替换；失败时完整回滚，或提示重启应用 |
| Codex 会话列表依赖 SQLite | 迁入的会话在列表里看不到 | M1 验证回填机制，必要时在预检通过后插入 `threads` 表 |
| 后续扩展到 macOS / Linux 时代码不可移植 | v2 需要重构 | 平台相关代码隔离在 `*_windows.go`；路径一律用 `filepath` 和 `os.UserHomeDir()`；CI 对 darwin / linux 做编译检查 |

## 15. 里程碑

1. **M1 核心**：IR、配对校验、Claude / Codex（paginated 和 legacy）/ Pi 的读写、`list`、`inspect`、`migrate`、`doctor`、`export`，以及路由矩阵测试。
2. **M2 Antigravity 读取与 handoff**：两个变体的读取，以及 Markdown 交接。
3. **M3 Antigravity 原生写入**（实验性）：两个变体，含预检、回滚和真实客户端验证。
4. **M4 发布**：GoReleaser（只发 Windows）、CI、README、LICENSE，推送到 GitHub。

## 16. 实现阶段待验证项

- Pi：继续会话的命令；目录编码规则在更多样本上是否成立。
- Codex：是否会从 rollout 自动回填 `threads` 表；注入型上下文的完整前缀清单；生成 legacy rollout 后能否在列表中看到并继续会话。
- Claude：压缩摘要记录的准确标记；`last-prompt` 缺失时选出的分支是否正确。
- Antigravity：`trajectory_metadata_blob` 的最小字段；proto 缓存条目的格式；`agy --conversation` 能否打开迁入的会话；presence 锁文件能否用来判断应用是否在运行。
- Windows：硬链接在非 NTFS 卷（如 exFAT 移动盘）上的回退路径；中文和含空格的路径。
