# asb M2（Antigravity 读取与 handoff + Codex zstd + M1 审查修复）实现计划

> **给执行代理的说明：** 按任务逐个执行（推荐子代理驱动，任务间由主会话做 `go vet` / `go test` / 交叉编译审查）。步骤用 `- [ ]` 复选框跟踪。
> 规格文档：`docs/superpowers/specs/2026-12-04-agent-session-bridge-design.md`（下文简称"spec"）。

**目标：** 在已有 M1（Claude / Codex / Pi）基础上完成三件事：
1. 修复 M1 Code Review 记入清单的 P2/P3 边界问题。
2. 补齐 Codex `.jsonl.zst`（Zstandard 压缩）rollout 读取，覆盖本机 135/137 个历史 Codex 会话。
3. 实现 Antigravity 桌面版（`agy-desktop`）和 CLI（`agy-cli`）的只读解析（`Detect` / `List` / `Read`）与默认 `handoff` 目标写入，接入注册表、CLI 与 5×5 路由矩阵。

**阶段划分（配合当前环境 Go 依赖拉取边界）：**
- **Phase A（任务 19–21，零新依赖）**：可直接在当前离线/受限代理环境中编码、测试、交叉编译并提交。
- **Phase B（任务 22–25，需新增两个纯 Go 依赖）**：`github.com/klauspost/compress`（zstd 解压）和 `modernc.org/sqlite`（纯 Go SQLite，同时为 M3 和可选任务 18 铺路）。执行 Phase B 前需由用户在可直连 `sum.golang.org` 的终端运行 `go get` 更新 `go.mod` / `go.sum`。

**本机实测确认的 Antigravity 线缆结构（2026-12，桌面版 hub-2.38.0 + CLI agy 1.5.23）：**
- 两变体 SQLite 表完全一致：`trajectory_meta`、`steps`、`trajectory_metadata_blob`、`conversation_summaries`；`steps.step_format = 0`；`user_version` 实测为 `0` 或 `1`。
- `trajectory_metadata_blob`（`id='main'`）：`f7`（优先）和 `f1.f1`（备选）存 `file:///` workspace URI；`f2` 存 Timestamp（`f1`=sec、`f2`=nanos）。
- `steps.step_payload`：
  - `f1`=step_type，`f4`=status（`3`=done，`7`=error），`f5`=metadata（与 `steps.metadata` 相同：`f5.f1`=Timestamp，`f5.f4`=关联 ToolCall 消息 `f1`=id/`f2`=name/`f3`=argsJSON）。
  - `step_type=14`（UserInput）：`f19.f2` 为文本（为空时回退 `f19.f3.f1`）。
  - `step_type=15`（PlannerResponse）：`f20.f1` 为文本（为空时回退 `f20.f8`）；`f20.f3`/`f20.f14`/`f20.f15` 非空时计 `thinking += 1`（绝不拷贝内容）；`f20.f7`（repeated）为 ToolCall（`f1`=id/`f2`=name/`f3`=argsJSON）。
  - `step_type=132`（GenericTool）：`f140.f2.f1` 为工具结果文本，关联调用从 `f5.f4` 取，`IsError = (status == 7)`。
  - 其他类型（实测有 `17`、`23`、`101`）：计入 `opaque:agy-step-<n>`。

**技术栈：** Go ≥ 1.26，`CGO_ENABLED=0`。Phase B 新增依赖：`github.com/klauspost/compress`、`modernc.org/sqlite`（零 CGO）。

---

## 文件结构（新增与修改）

```text
Phase A（零新依赖）：
  修改  internal/pairing/pairing.go, pairing_test.go          防止 _dupN 重名冲突
  修改  internal/adapter/claude/claude.go, write.go, claude_test.go  大首部流式扫 + 零值时间回退
  修改  internal/handoff/handoff.go, handoff_test.go          极小预算防负数提示
  修改  internal/app/app.go, app_test.go                      handoff TargetSHA256 + 稳定源哈希
  修改  cmd/asb/cli.go, cli_test.go                           使用 res.Source.Ref()
  新建  internal/pbwire/pbwire.go, pbwire_test.go             有界 protobuf wire 编解码器（读+写）
  新建  internal/adapter/agy/uri.go, decode.go, decode_test.go  URI 转换 + Step/Metadata 解码（0 SQLite 依赖）

Phase B（需 klauspost/compress + modernc.org/sqlite）：
  修改  go.mod, go.sum
  修改  internal/adapter/codex/codex.go, read.go, codex_test.go  读取 .jsonl.zst
  新建  internal/sqlitex/sqlitex.go, sqlitex_test.go          只读快照（VACUUM INTO）+ 表结构校验
  新建  internal/adapter/agy/agy.go, read.go, agy_test.go     agy-desktop / agy-cli 双变体完整适配器
  修改  internal/registry/registry.go, registry_test.go       注册 agy-desktop / agy-cli + .db 嗅探
  修改  internal/app/app.go, matrix_test.go                   5×5 路由矩阵（agy 目标默认 handoff）
  修改  cmd/asb/cli.go, cli_test.go                           帮助文本更新为 5 端点
```

---

## Phase A：零新依赖任务（立即可执行）

### 任务 19：修复 M1 Code Review 记入清单的 P2/P3 边界项

**文件：**
- 修改：`internal/pairing/pairing.go`、`internal/pairing/pairing_test.go`
- 修改：`internal/adapter/claude/claude.go`、`internal/adapter/claude/write.go`、`internal/adapter/claude/claude_test.go`
- 修改：`internal/handoff/handoff.go`、`internal/handoff/handoff_test.go`
- 修改：`internal/app/app.go`、`internal/app/app_test.go`
- 修改：`cmd/asb/cli.go`、`cmd/asb/cli_test.go`

- [ ] **步骤 1：补充失败测试覆盖全部边界项**
  1. `internal/pairing/pairing_test.go`：新增 `TestRepairAvoidsExistingDupName`，输入 `[user("u"), call("a_dup1"), result("a_dup1"), call("a"), result("a"), call("a"), result("a")]`，断言 `Check(Repair(...)) == nil` 且第二次 `"a"` 被命名为 `"a_dup2"`。
  2. `internal/adapter/claude/claude_test.go`：
     - 新增 `TestListFindsMessagesBeyondHeadWindow`：构造开头填充 >520KB attachment 行、末尾有一条真实 user/assistant 的合成文件，断言 `List` 返回 `Empty=false`、`Cwd` 和 `Title` 均非空。
     - 新增 `TestWriteZeroNowFallsBackToCurrentTime`：直接调用 `Write` 且 `s.CreatedAt` 与 `opt.Now` 均为零值，断言写出年份 ≥ 2020（非 `0001`）。
  3. `internal/handoff/handoff_test.go`：新增 `TestRenderTinyBudgetNeverPrintsNegative`，传 `budget=10`，断言输出不包含 `"-"` 号修饰的负预算（`to fit the -`）。
  4. `internal/app/app_test.go`：在 `TestMigrateFallsBackToHandoffWhenTargetMissing` 增加断言 `res.TargetSHA256 != ""`。
  5. `cmd/asb/cli_test.go`：新增 `TestMigrateFilePathPrintsRealSessionID`：用文件路径参数调用 `migrate --dry-run`，断言终端输出使用真正的 session ID 而不是 `rollout-...` 文件名。

- [ ] **步骤 2：运行测试确认新测试失败**

```powershell
go test ./internal/pairing/ ./internal/adapter/claude/ ./internal/handoff/ ./internal/app/ ./cmd/asb/
```
预期：新增的 6 个断言失败。

- [ ] **步骤 3：逐项实现最小修复**
  1. `internal/pairing/pairing.go`（`repairSegment`）：重命名重复 ID 时循环递增 `n` 直到 `seen[cand] == 0`，并将 `seen[cand]++`。
  2. `internal/adapter/claude/claude.go`（`List`）：若前 512KB 扫描结束后 `info.Empty` 仍为 true 且 `st.Size() > 512<<10`，用 `bufio.Reader`（限单行 16MB）从头流式扫描，直到拿到 `Cwd` 和 `Title` 且 `Empty=false` 即提前终止。
  3. `internal/adapter/claude/write.go`（`Write`）：开头增加 `now := opt.Now; if now.IsZero() { now = time.Now() }`，传 `now` 给 `render`。
  4. `internal/handoff/handoff.go`（`Render`）：`bodyBudget := budget - runes(head); if bodyBudget < 0 { bodyBudget = 0 }`，避免负预算传入 `fit`。
  5. `internal/app/app.go`（`Migrate`）：
     - 在 `mode == ModeHandoff` 且 `!opt.DryRun` 时同样计算 `res.TargetSHA256`（把计算逻辑抽成 `fileSHA256(path string) string`，在 native/handoff 两个分支之后统一计算 `res.TargetSHA256`，且源文件哈希改用 `fsx.ReadStable` 降低竞态）。
  6. `cmd/asb/cli.go`（`migrate` L336）：输出改用 `res.Source.Ref()` 替代 `info.Ref()`。

- [ ] **步骤 4：运行全量验证并提交**

```powershell
gofmt -l .
go vet ./...
go test -count=1 ./...
git add internal/pairing internal/adapter/claude internal/handoff internal/app cmd/asb
git commit -m "fix: resolve M1 review edge cases in pairing, claude list/write, handoff, and cli"
```

---

### 任务 20：有界 protobuf wire 编解码器（`internal/pbwire`）

**文件：**
- 新建：`internal/pbwire/pbwire.go`
- 测试：`internal/pbwire/pbwire_test.go`

设计要求（对齐 spec §6 与参考实现边界约束）：
- 只支持标准 wire type：0（Varint）、1（Fixed64）、2（Bytes/String/Submessage）、5（Fixed32）。拒绝废弃的 group（3、4）与未知 wire type，返回 `errs.ErrUnsupported`。
- 有界解析：单消息最多 `MaxFields = 100000` 个字段、最大输入 `MaxMessageBytes = 64 << 20`（64MB）、嵌套深度由调用方显式迭代，绝不无限递归；拒绝截断或超 10 字节的 varint。
- 提供最小编码辅助（为 M3 写入和本包测试共用）：`AppendVarint`、`AppendString`、`AppendBytes`、`AppendMessage`、`AppendTimestamp`，以及时间戳解码 `DecodeTimestamp(b []byte) (time.Time, error)`。

- [ ] **步骤 1：写失败测试** `internal/pbwire/pbwire_test.go`
  - 覆盖：round-trip（varint、string、bytes、nested message、timestamp）；跳过 fixed32/fixed64；拒绝 field number 0、group wire type (3/4)、截断 length-delimited、varint 溢出、超过 `MaxFields`。

- [ ] **步骤 2：运行确认失败**

```powershell
go test ./internal/pbwire/
```

- [ ] **步骤 3：实现** `internal/pbwire/pbwire.go`
  - 核心类型：
    ```go
    type WireType uint8
    const (
        WireVarint  WireType = 0
        WireFixed64 WireType = 1
        WireBytes   WireType = 2
        WireFixed32 WireType = 5
    )
    type Field struct {
        Num    uint32
        Type   WireType
        Varint uint64
        Bytes  []byte
    }
    func Decode(buf []byte) ([]Field, error)
    func DecodeTimestamp(buf []byte) (time.Time, error)
    func AppendVarint(dst []byte, num uint32, v uint64) []byte
    func AppendBytes(dst []byte, num uint32, b []byte) []byte
    func AppendString(dst []byte, num uint32, s string) []byte
    func AppendTimestamp(dst []byte, num uint32, t time.Time) []byte
    ```

- [ ] **步骤 4：运行测试、vet、跨平台编译并提交**

```powershell
go test ./internal/pbwire/ -v
go vet ./...
git add internal/pbwire
git commit -m "feat(pbwire): add bounded protobuf wire codec"
```

---

### 任务 21：Antigravity 协议解码与 URI 转换（0 SQLite 依赖）

**文件：**
- 新建：`internal/adapter/agy/uri.go`、`internal/adapter/agy/decode.go`
- 测试：`internal/adapter/agy/decode_test.go`

职责边界（纯内存，不 import SQLite）：
- `uri.go`：
  - `FileURIToPath(uri string) string`：处理 `file:///d%3A/Workspace/AGY/%E4%BC%9A%E8%AF%9D` → `d:\Workspace\AGY\会话`、`file:///C:/Users/Komoribi` → `C:\Users\Komoribi`、`file:///home/u/proj` → `/home/u/proj`（在非 Windows 保留前导 `/`）。
  - `ParseWorkspaceURIs(raw string) string`：解析 `conversation_summaries.workspace_uris` 的 JSON 字符串数组，返回第一条合法 URI 转换后的本地路径。
- `decode.go`：
  - 定义 `StepRow{Idx int, StepType int, Status int, StepFormat int, Payload []byte, Metadata []byte}` 与 `TrajMeta{TrajectoryType int, Source int, MainBlob []byte}`。
  - `DecodeTrajectoryBlob(blob []byte) (cwd string, created time.Time, err error)`：从 `f7`（回退 `f1.f1`）取 workspace URI 转路径，从 `f2` 取创建时间。
  - `DecodeSteps(tool, id string, meta TrajMeta, rows []StepRow) (*ir.Session, error)`：
    - 校验 `rows` 的 `Idx` 从 0 开始连续；校验 `StepFormat == 0`；校验 payload 中的 `f1`/`f4` 与 SQLite 列 `StepType`/`Status` 一致（不一致报 `errs.ErrUnsupported`）。
    - `StepType == 14`：从 `f19.f2`（为空则 `f19.f3.f1`）取用户文本，时间戳取 `f5.f1`。
    - `StepType == 15`：从 `f20.f1`（为空则 `f20.f8`）取助手文本；`f20.f3`/`f20.f14`/`f20.f15` 任一非空计 `thinking += 1`（绝不拷贝正文）；每个 `f20.f7` 映射为 `ir.KindToolCall`（`f1`=ID、`f2`=Name、`f3`=ArgsJSON，空则 `"{}"`）。
    - `StepType == 132`：从 `f5.f4`（或 `row.Metadata` 的 `f4`）取关联调用 ID 和工具名，从 `f140.f2.f1` 取结果文本，`IsError = (row.Status == 7)`，映射为 `ir.KindToolResult`。若缺失关联 ID，则跳过并计 `opaque:agy-step-132-unlinked`。
    - 其他 `StepType`（含 `17`、`23`、`101`）：计入 `opaque:agy-step-<n>`，不猜文本。

- [ ] **步骤 1：写合成 protobuf 单元测试** `internal/adapter/agy/decode_test.go`
  - 用 `pbwire` 合成完整 trajectory（含中文 Windows URI、step 14 用户输入、step 15 含 thinking + 文本 + tool call、step 132 含 metadata `f4` 关联 + 正常/错误结果、step 101 opaque），断言解码后的 IR 事件、时间戳、Cwd、`Losses`（含 `thinking=1`、`opaque:agy-step-101=1`），并断言 thinking 原文绝不出现在任何事件中。
  - 异常用例：idx 断层、row/payload step_type 不一致、`step_format != 0`，全部返回 `errs.ErrUnsupported`。
  - URI 测试：中文百分号编码、盘符大写/小写、非 `file://` 字符串容错。

- [ ] **步骤 2：运行确认失败**

```powershell
go test ./internal/adapter/agy/
```

- [ ] **步骤 3：实现 `uri.go` 与 `decode.go`**

- [ ] **步骤 4：运行全量测试、vet、四平台编译并提交**

```powershell
go vet ./...
go test -count=1 ./...
git add internal/adapter/agy
git commit -m "feat(agy): add URI decoding and bounded protobuf step decoder"
```

---

## Phase B：需新增 Go 依赖的任务（前置：拉取依赖）

> **前置条件（需用户在正常网络终端运行一次）：**
> ```powershell
> go get github.com/klauspost/compress@v1.20.0 modernc.org/sqlite@latest
> go mod tidy
> ```
> 完成后再开始任务 22–25。严禁使用 `GOSUMDB=off` / `GONOSUMDB` / `-insecure` 绕过安全校验。

### 任务 22：Codex `.jsonl.zst` 压缩 rollout 读取支持

**文件：**
- 修改：`internal/adapter/codex/codex.go`、`internal/adapter/codex/read.go`、`internal/adapter/codex/codex_test.go`
- 修改：`internal/registry/registry.go`、`internal/registry/registry_test.go`（`Sniff` 支持 `.jsonl.zst`）

- [ ] **步骤 1：写失败测试**
  - 在 `codex_test.go` 中用 `zstd.NewWriter` 将 `testdata/paginated.jsonl` 压缩写成临时 `rollout-...jsonl.zst`，测试 `List`、`Read`（含 `ReadStable` 校验）和 `Sniff` 均正常工作；测试损坏的 `.zst` 和超过 128MB 解压上限（防 zip bomb）返回 `errs.ErrUnsupported`。
- [ ] **步骤 2：实现**
  - `codex.go`：`files()` 同时接受 `.jsonl` 和 `.jsonl.zst`；`List()` 读取首行时对 `.jsonl.zst` 做流式 zstd 解压读取第一行（限制 8MB，避免解压整个大文件！）。
  - `read.go`：`Read()` 对 `.jsonl.zst` 先 `fsx.ReadStable` 读取压缩字节，再用 `zstd.NewReader` 配合 `io.LimitReader(..., 128<<20)` 解压后交给 `parse`。
  - `registry.go`：`Sniff()` 若路径以 `.jsonl.zst` 结尾，解压首行后再走原有 JSON 字段嗅探。
- [ ] **步骤 3：测试与提交**

```powershell
go test ./internal/adapter/codex/ ./internal/registry/ -v
git add go.mod go.sum internal/adapter/codex internal/registry
git commit -m "feat(codex): read zstd-compressed (.jsonl.zst) rollouts"
```

---

### 任务 23：纯 Go SQLite 只读快照与表结构校验（`internal/sqlitex`）

**文件：**
- 新建：`internal/sqlitex/sqlitex.go`、`internal/sqlitex/sqlitex_test.go`

- [ ] **步骤 1：写失败测试**
  - 创建一个带 WAL 模式数据的临时 SQLite 库，验证 `SnapshotReadOnly(path)` 生成一致性副本（包含 WAL 中的已提交数据）、关闭后自动删除 `~/.asb/tmp/` 下的临时快照文件（无残留）、绝不修改源库。
  - 验证 `CheckTables(db, requiredTables)` 对缺表/缺列返回 `errs.ErrUnsupported`，并附带清晰上下文（路径、缺的表明/列名）。
- [ ] **步骤 2：实现**
  - 使用 `modernc.org/sqlite` 以 `mode=ro&_pragma=busy_timeout(3000)` 打开源库，执行 `VACUUM INTO '<tmp>'` 到 `fsx.PrivateDir("tmp")` 下随机文件（若因只读权限导致 `VACUUM INTO` 不可用则回退 SQLite 内存只读或 `immutable` 只读，注意不触碰源文件），返回 `*sql.DB` 和 `cleanup func()`。
  - 校验 `PRAGMA integrity_check` 与必需表/列清单。
- [ ] **步骤 3：测试与提交**

```powershell
go test ./internal/sqlitex/ -v
git add internal/sqlitex
git commit -m "feat(sqlitex): add read-only WAL snapshot and schema checks"
```

---

### 任务 24：Antigravity 桌面版与 CLI 完整适配器（`internal/adapter/agy`）

**文件：**
- 新建：`internal/adapter/agy/agy.go`、`internal/adapter/agy/read.go`、`internal/adapter/agy/agy_test.go`

要点（严格对齐 spec §5.4）：
- 两个变体由 `Variant` 结构区分：
  - `Desktop`: `Name="agy-desktop"`, 默认目录 `~/.gemini/antigravity`, 进程匹配 `%LOCALAPPDATA%\Programs\antigravity\` 下的 `Antigravity.exe` / `language_server.exe`。
  - `CLI`: `Name="agy-cli"`, 默认目录 `~/.gemini/antigravity-cli`, 进程匹配 `%LOCALAPPDATA%\agy\bin\agy.exe`, 版本调用 `proc.Version("agy")`。
- `List`：以 `<home>/conversations/*.db` 为枚举真源；`conversation_summaries.db` 若存在则只读加载 `conversation_id -> (title, workspace_uris, step_count)` 补齐标题与 cwd；无 step 或无 step 14 的会话标记 `Empty: true`。
- `Read`：通过 `sqlitex.SnapshotReadOnly` 打开快照，校验必需表（`trajectory_meta`、`steps`、`trajectory_metadata_blob`）和 `user_version`（仅接受 `0` 或 `1`），校验 `trajectory_meta.trajectory_type == 4` 且 `source` 为 `1` 或 `17`，读出 `StepRow` 交给任务 21 的 `DecodeSteps`；再从 `conversation_summaries.db` 补齐 `Title`（若存在）。
- `Preflight`（M2 阶段）：返回 `errs.ErrUnsupported`（提示"Antigravity 原生写入将在 M3 实验开关下提供；默认已使用 handoff 模式"）。这样：
  - 不传 `--mode` 时，`app.Migrate` 按 spec §4 默认走 `handoff` 模式直接生成 Markdown 交接文件。
  - 显式传 `--mode native` 时，清晰报退出码 4 并建议去掉 `--mode native` 或改用 `--mode handoff`。
- `Write`：M2 不实现原生写入，直接返回 `Preflight` 错误。

- [ ] **步骤 1：写失败测试** `agy_test.go`
  - 用 `modernc.org/sqlite` 在 `t.TempDir()` 构造合成的桌面版与 CLI 会话 `.db` 和 `conversation_summaries.db`（含交叉根目录的 summaries 干扰行、空会话 db、WAL 未 checkpoint 数据），测试 `Detect`、`List`（不把交叉 summaries 误枚举进来、空会话默认隐藏）、`Read`（准确还原用户/助手/工具调用/结果与 `Losses`）和 `Preflight`（返回 `ErrUnsupported`）。
- [ ] **步骤 2：实现 `agy.go` 与 `read.go`**
- [ ] **步骤 3：测试与提交**

```powershell
go test ./internal/adapter/agy/ -v
git add internal/adapter/agy
git commit -m "feat(agy): add read-only desktop and CLI adapters"
```

---

### 任务 25：注册表与 CLI 接入 5 端点 + 5×5 路由矩阵 + 真机只读验证

**文件：**
- 修改：`internal/registry/registry.go`、`internal/registry/registry_test.go`
- 修改：`internal/app/app_test.go`、`internal/app/matrix_test.go`
- 修改：`cmd/asb/cli.go`、`cmd/asb/cli_test.go`

- [ ] **步骤 1：注册表接入**
  - `registry.Names` 扩展为 `[]string{"claude", "codex", "pi", "agy-desktop", "agy-cli"}`。
  - `ResolveHomes` 补全 `ASB_AGY_DESKTOP_HOME`（默认 `~/.gemini/antigravity`）与 `ASB_AGY_CLI_HOME`（默认 `~/.gemini/antigravity-cli`）。
  - `Sniff` 识别 SQLite 魔数头 `"SQLite format 3\x00"`（按父路径包含 `antigravity-cli` 判为 `agy-cli`，否则判为 `agy-desktop`）。
- [ ] **步骤 2：5×5 路由矩阵测试**
  - `matrix_test.go` 覆盖全部 25 条路由：
    - 目标为 `claude`/`codex`/`pi`：验证 native 写入并回读内容一致。
    - 目标为 `agy-desktop`/`agy-cli`：验证默认走 `handoff` 模式生成 Markdown 文件且包含首尾消息与引导语。
- [ ] **步骤 3：CLI 帮助文本更新与全量验证**
  - 更新 `usageText` 中的端点列表。
  - 运行 `gofmt -l .`、`go vet ./...`、`go test -count=1 ./...`、四平台 `CGO_ENABLED=0` 交叉编译。
  - 临时构建 `asb.exe` 执行只读验证：`asb doctor`（5 个端点全部显示，Codex 应能扫到全部 ~137 个会话，桌面版 ~27 个，CLI ~10 个）、`asb list --all --limit 20`、`asb inspect agy-desktop:<id> --json`、`asb migrate agy-desktop:<id> --to claude --dry-run`、`asb migrate claude:<id> --to agy-desktop --dry-run`。验证完删除 `asb.exe`。
- [ ] **步骤 4：提交**

```powershell
git add internal/registry internal/app cmd/asb
git commit -m "feat: wire agy-desktop and agy-cli endpoints and 5x5 matrix tests"
```

---

## 自检记录（计划作者）
- 对照 spec：覆盖 §4（Antigravity 默认 handoff）、§5.2（实测 `.jsonl.zst` 补齐）、§5.4（双变体根目录区分、以 `conversations/*.db` 为真源、WAL 快照、protobuf 有界解码、空会话标记）、§6（`pbwire`/`sqlitex`/`agy`）、§12（5×5 路由矩阵与全合成测试）。
- 不在 M2 范围内：Antigravity 原生 `.db` 写入（M3）、GoReleaser 与 README/LICENSE 发布（M4）、Codex `state_5.sqlite` 主动登记（可选任务 18，可在 M2 完成接入 `modernc.org/sqlite` 后按需追加）。
