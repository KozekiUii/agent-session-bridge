# asb M3（Antigravity 实验性原生写入）实现计划

> **给执行代理的说明：** 按任务逐个执行，严格遵守 TDD（先写失败测试 → 验证失败 → 最小实现 → 全量测试 → 提交）。步骤用 `- [ ]` 复选框跟踪。
> 规格文档：`docs/superpowers/specs/2026-12-04-agent-session-bridge-design.md`（§4、§5.4、§7、§8）。

**目标：** 为 `agy-desktop` 和 `agy-cli` 实现受控的实验性原生会话写入（`--mode native --experimental`），保持默认目标模式为安全 `handoff`，具备表结构/进程/版本三道预检门禁、自读校验与全链路逆序回滚能力。

**架构：** 在 `internal/adapter/agy/` 中将协议编码（`uri.go` + `encode.go`，纯内存、零 SQLite 依赖）与存储发布/回滚（`write.go`，负责 SQLite 会话库生成、`PublishNoClobber`、`conversation_summaries.db` `BEGIN IMMEDIATE` 登记、`*_summaries_proto.pb` 保真追加与并发哈希检查）分离；在 `adapter.WriteOptions` / `app.Options` / `cmd/asb/cli.go` 贯通 `--experimental` 开关。跳过可选任务 18（Codex `state_5.sqlite` 登记）。

**技术栈：** Go ≥ 1.26，`CGO_ENABLED=0`，零新增依赖（复用已有 `internal/pbwire`、`internal/sqlitex`、`internal/fsx`、`internal/proc`、`modernc.org/sqlite`）。

---

## 文件结构

```text
修改  internal/fsx/fsx.go, fsx_test.go               新增 ReplaceFile 原子替换辅助（更新 proto 缓存）
修改  internal/adapter/adapter.go                    WriteOptions 新增 Experimental bool
修改  internal/adapter/agy/uri.go, decode_test.go    新增 PathToFileURI（本地路径 -> file:/// URI）
新建  internal/adapter/agy/encode.go, encode_test.go Session -> Step(14/15/132) / MainBlob / RawSummary / Proto 缓存保真追加
修改  internal/adapter/agy/agy.go                    注入运行检测/版本检测钩子（可测试），支持 Preflight/Write 分派
新建  internal/adapter/agy/write.go, write_test.go   三道 Preflight 门禁 + 4 步可逆发布与逆序回滚 + 故障注入单测
修改  internal/app/app.go, matrix_test.go            Options.Experimental 透传 + 5×2 Antigravity 原生路由矩阵测试
修改  cmd/asb/cli.go, cli_test.go                    接通 --experimental 标志与用法说明
```

---

### 任务 26：Antigravity URI 编码与 protobuf 轨迹/摘要编码层（零 SQLite 依赖）

**文件：**
- 修改：`internal/adapter/agy/uri.go`、`internal/adapter/agy/decode_test.go`
- 新建：`internal/adapter/agy/encode.go`、`internal/adapter/agy/encode_test.go`

- [ ] **步骤 1：写失败测试**
  - `decode_test.go`：新增 `TestPathToFileURIRoundTrip`，覆盖 Windows 盘符、中文路径、空格与 `#`、UNC 路径、POSIX 路径、`FileURIToPath(PathToFileURI(p)) == p`。
  - `encode_test.go`：
    - `TestEncodeSessionRoundTrip`：编码含 user/assistant/tool_call/tool_result(ok + error) 的 `ir.Session`，直接喂给任务 21 的 `DecodeSteps` 回读，断言全部事件、Cwd、时间戳、错误状态完整一致，且 `f20.f6` 非空、`steps.metadata == f5`、step 132 metadata `f4` 内嵌完整工具调用、`f140.f1` 保留参数 map、`RawSummary` 字段完整。
    - `TestAppendSummaryProtoEntryPreservesUnknownFields`：构造含既有 `f1` map 项与未知外层字段 `f2`（模拟桌面版 `agyhub_summaries_proto.pb`）的缓存字节，追加新会话条目后校验原有字节逐字节保留、新条目可解码、重复 ID 返回 `errs.ErrExists`、损坏字节返回 `errs.ErrUnsupported`。
- [ ] **步骤 2：运行确认失败** `go test ./internal/adapter/agy/`
- [ ] **步骤 3：实现 `PathToFileURI` 与 `encode.go`**
- [ ] **步骤 4：运行测试、vet 并提交**

```powershell
go test -mod=readonly ./internal/adapter/agy/ -v
git add internal/adapter/agy
git commit -m "feat(agy): add file URI encoder and bounded protobuf trajectory/summary encoder"
```

---

### 任务 27：原子替换辅助 + Antigravity 预检门禁与可逆发布/回滚引擎

**文件：**
- 修改：`internal/fsx/fsx.go`、`internal/fsx/fsx_test.go`
- 修改：`internal/adapter/adapter.go`
- 修改：`internal/adapter/agy/agy.go`
- 新建：`internal/adapter/agy/write.go`、`internal/adapter/agy/write_test.go`

- [ ] **步骤 1：写失败测试**
  - `fsx_test.go`：`TestReplaceFileOverwritesAtomically`（验证新建与覆盖既有文件均原子成功且不留 `.tmp`）。
  - `write_test.go`：
    - `TestPreflightGates`：覆盖家目录不存在（`ErrNotFound`）、缺失或表结构不匹配的 `conversation_summaries.db`（`ErrUnsupported`）、进程运行中（`ErrTargetRunning` 退出码 5）、未验证版本未带 `--experimental`（`ErrUnsupported` 退出码 4）、带 `--experimental` 通过。
    - `TestWriteNativeRoundTripDesktopAndCLI`：分别针对 `agy-desktop`（复用同工作区 `project_id` 并保留 `agyhub_summaries_proto.pb` 外层 `f2`）与 `agy-cli`（`project_id="default-cli-project"`、`jetbox_summaries_proto.pb`、`agy --conversation <id>` 提示）执行写入，验证新建 `.db` 可被 `Read`/`List` 读取、不修改源数据、`conversation_summaries` 新增 1 行、proto 缓存保留旧项并新增 1 项、`DryRun=true` 零落盘。
    - `TestWriteRollsBackOnSummaryFailure`：注入损坏/只读 `conversation_summaries.db` 或冲突触发器，验证失败后新建的 `conversations/<id>.db` 被自动清理。
    - `TestWriteRollsBackOnCorruptProtoCache`：proto 缓存损坏时，验证 `conversation_summaries` 新行被删除且新建 `.db` 被删除。
    - `TestWriteSkipsProtoUpdateWhenConcurrentlyModified`：通过测试钩子在写缓存前修改 proto 文件，验证不覆盖外部变更且在 `ResumeHint` 中提示重启应用，DB 与 summaries 保持一致。
- [ ] **步骤 2：运行确认失败** `go test ./internal/fsx/ ./internal/adapter/agy/`
- [ ] **步骤 3：实现 `fsx.ReplaceFile`、`adapter.WriteOptions.Experimental` 与 `agy/write.go`**
- [ ] **步骤 4：运行测试、vet 并提交**

```powershell
go test -mod=readonly ./internal/fsx/ ./internal/adapter/agy/ -v
git add internal/fsx internal/adapter
git commit -m "feat(agy): add experimental native writer with preflight gates and rollback"
```

---

### 任务 28：CLI/App 贯通 `--experimental` 与 5×5 原生/交接组合测试

**文件：**
- 修改：`internal/app/app.go`、`internal/app/matrix_test.go`
- 修改：`cmd/asb/cli.go`、`cmd/asb/cli_test.go`

- [ ] **步骤 1：写失败测试**
  - `matrix_test.go`：新增 `TestAntigravityNativeMatrix`，覆盖 5 种源（`claude`/`codex`/`pi`/`agy-desktop`/`agy-cli`）→ `agy-desktop` / `agy-cli` 共 10 条 `--mode native --experimental` 路由，验证写入后 `dst.Read` 内容一致且 `List` 可见，同时确认默认模式仍为 `handoff`、不带 `--experimental` 的 `--mode native` 返回 `ErrUnsupported`。
  - `cli_test.go`：新增 `TestMigrateAntigravityNativeExperimentalFlag`，验证 CLI 参数 `--to agy-cli --mode native` 返回退出码 4，加上 `--experimental` 后返回 0 且写入成功。
- [ ] **步骤 2：运行确认失败**
- [ ] **步骤 3：实现 `app.Options.Experimental` 与 `cli.go` 参数贯通**
- [ ] **步骤 4：运行全量测试、四平台交叉编译并提交**

```powershell
go test -mod=readonly -count=1 ./...
git add internal/app cmd/asb
git commit -m "feat: wire --experimental native migration for Antigravity endpoints"
```

---

### 任务 29：隔离临时目录 `agy 1.5.23` 真实客户端验证

- [ ] 在 `%TEMP%\asb-m3-isolated` 中构造全新隔离 `USERPROFILE`（绝不触碰真实 `~/.gemini/antigravity*`），生成合成会话并通过 `asb migrate --to agy-cli --mode native --experimental` 写入隔离目录。
- [ ] 使用本机真实 `agy.exe`（`1.5.23`）在隔离 `USERPROFILE` 下执行 `agy conversations list` 验证冷发现，以及 `agy --conversation <id> --print` 验证加载与数据库完整性。
- [ ] 若发现任何与真实 `agy 1.5.23` 不兼容的字段细节，立即修补并补齐回归单测；验证完毕清理全部临时目录与临时二进制文件。

---

### 任务 30：M3 敏感路径 Code Review 与终验

- [ ] 派发独立只读子代理按 `code-review` skill 对 M3 全部提交执行 P0–P3 审查（重点检查 SQLite 事务、回滚完备性、proto 缓存并发保护、运行中进程拦截、`--experimental` 门禁、thinking 零泄漏）。
- [ ] 修复审查发现的问题并补齐回归测试；执行 `gofmt -l .`、`go vet -mod=readonly ./...`、`go test -mod=readonly -count=1 ./...`、四平台 `CGO_ENABLED=0` 交叉编译，确认 `git status` 干净。
