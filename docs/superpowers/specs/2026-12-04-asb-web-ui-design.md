# agent-session-bridge（asb）本地可视化 Web UI 设计规格

**日期**：2026-12-04
**状态**：已通过独立规格审查（待用户确认）
**关联主规格**：`docs/superpowers/specs/2026-12-04-agent-session-bridge-design.md`

---

## 1. 目标与非目标

**目标**：在不破坏 `asb` “纯 Go 单二进制、零新增外部依赖、`CGO_ENABLED=0` 跨平台”定位的前提下，提供本地可视化交互界面，让用户在浏览器中直接筛选、搜索、单选/多选勾选历史会话并批量迁移，替代纯终端命令交互。

**非目标**：
- 不引入 Node.js / npm / WebView2 / Wails / Fyne / CGO 或任何外部 CDN 资源。
- 不暴露公网或局域网服务（严格限定本机回环地址）。
- 不在列表或详情界面返回完整对话正文（仅在用户主动点击导出 Markdown 时生成下载）。
- 不修改现有 CLI 子命令（`list` / `inspect` / `migrate` / `export` / `doctor` / `version`）的语义与退出码。

---

## 2. 启动方式与 CLI 集成

1. **新增子命令**：
   ```text
   asb ui [--addr 127.0.0.1:0] [--no-open] [--home <tool>=<dir> ...]
   ```
   - `--addr`：监听地址，默认 `127.0.0.1:0`（自动分配本机空闲端口）。主机部分仅允许以下 3 种显式值：`127.0.0.1`、`localhost`（规范化为 `127.0.0.1` 用于监听、打印 URL、`Host` 与 `Origin` 校验）、`::1`（使用 `netip.ParseAddr` 校验，拒绝带 zone ID、IPv4 映射地址 `::ffff:...`、其他 `127.0.0.0/8` 地址及任何非回环地址；端口须为 `0..65535`）。违规参数返回 `errs.ErrUsage`（退出码 2）。
   - `--no-open`：只启动服务并向 `stdout` 输出带 token 的本机 URL，不自动打开浏览器。
   - 支持全局 `--home <tool>=<dir>`（可重复），**不注册 `--json`**（将 `cmd/asb/cli.go` 的基础标志解析拆分为不含 `--json` 的基础构建器，供 `ui` 复用）；传入多余位置参数返回 `errs.ErrUsage`（退出码 2）。
2. **无参数启动行为（双击 `asb.exe` 支持，防非交互挂起）**：
   - 将终端交互判断升级为检测 **标准输入与标准输出均为真实控制台/终端**：
     - Windows（`cmd/asb/tty_windows.go`）：使用已在 `go.mod` 中的 `golang.org/x/sys/windows` 调用 `windows.GetConsoleMode` 同时检测 `os.Stdin` 与 `os.Stdout`（在资源管理器双击 `asb.exe` 或交互控制台返回 `true`；`asb < NUL`、管道 `asb | ...`、重定向及 CI / `go test` 均返回 `false`，彻底避免 `NUL` 的 `ModeCharDevice` 误判）。
     - Unix（Linux / macOS / BSD）：按 build tag 拆分 OS 专属常量，复用 `cmd/asb/tty_unix.go` 调用 `unix.IoctlGetTermios` 同时检测 `os.Stdin` 与 `os.Stdout`：`cmd/asb/tty_linux.go`（`unix.TCGETS`）、`cmd/asb/tty_bsd.go`（`//go:build darwin || freebsd || openbsd || netbsd`，`unix.TIOCGETA`）；其他平台由 `cmd/asb/tty_other.go` 兜底返回 `false`。
   - `runWith` 先构造 `e := &env{...}`：
     - `len(args) == 0 && e.isTTY`：执行 `err = e.ui(nil)` 并走统一错误处理（`errs.ExitCode(err)`）。
     - `len(args) == 0 && !e.isTTY`：向 `stderr` 打印 `usageText` 并返回退出码 `2`。
3. **浏览器唤起（无命令注入、非阻塞）**：
   - 仅接受通过 `url.Parse` 严格校验的本机启动 URL：`Scheme == "http"`、`User == nil`、`Hostname()` 为 `127.0.0.1` 或 `::1`、端口为纯数字、`Path == "/"`、查询参数仅包含合法 64 位小写十六进制 `token`。
   - Windows（`internal/webui/open_windows.go`）：通过 `windows.GetSystemDirectory()` 解析 `%SystemRoot%\System32\rundll32.exe` 绝对路径（不依赖 `PATH`），以 `exec.Command(rundll32, "url.dll,FileProtocolHandler", rawURL)` 非阻塞启动（`cmd.Start()` + 后台 goroutine `cmd.Wait()` 回收句柄），不经 `cmd.exe /c`。
   - 其他平台（`internal/webui/open_other.go`）：`darwin` 调用 `open`，`linux` 调用 `xdg-open`（均使用 `cmd.Start()` + 异步 `cmd.Wait()`，不阻塞主进程）；其他 `runtime.GOOS` 返回 `errs.ErrUnsupported`。
   - 浏览器唤起失败不中断服务，终端始终输出完整可复制 URL 到 `e.stdout`。
4. **优雅退出**：
   - 使用 `signal.NotifyContext(ctx, os.Interrupt)`（配合 `defer stop()`）监听终端 `Ctrl+C`，同时支持前端 `POST /api/shutdown`。
   - 停服触发通过 `sync.Once` 保证幂等；`POST /api/shutdown` **不等待迁移互斥锁**，立即返回 `200 {"ok": true}` 后在后台关闭触发通道。
   - 主循环收到停服信号后调用 `srv.Shutdown`（带 `30s` 超时，确保正在落盘的 SQLite 写入/回滚完整收尾）；批量迁移在**条目之间**检查停服上下文（不中断单条正在写入的会话）。
   - `http.ErrServerClosed` 视为正常退出（返回 `nil`，退出码 `0`）。

---

## 3. 安全边界

Web UI 直接操作用户本地会话目录，强制落实 6 层防护：

1. **严格回环监听**：仅监听 `127.0.0.1:<port>` 或 `[::1]:<port>`，`http.Server` 固定配置 `ReadHeaderTimeout: 10 * time.Second`。
2. **单次启动随机 256-bit Token + 端口隔离 `sessionStorage` 鉴权（刷新不失效）**：
   - 每次服务启动通过 `ids.Hex(32)` 生成 64 位十六进制随机 token（单进程有效，不跨端口共享 Cookie，避免 RFC 6265 本机跨端口 Cookie 泄漏）。
   - 静态入口 `GET /{$}` 与静态资源 `GET /assets/app.css`、`GET /assets/app.js` **不含任何用户会话数据与密钥**（仅返回 SPA 外壳与注入了经 `html/template` 转义的版本号），按同源/Host/Sec-Fetch-Site 保护后放行。
   - 浏览器打开 `http://<actualAddr>/?token=<token>` 后，`/assets/app.js` 读取 URL 中的 `token` 存入当前 `origin`（含端口隔离）的 `sessionStorage`，立即执行 `history.replaceState(null, "", "/")` 清除地址栏中的 `?token=...`。之后用户按 `F5` / `Ctrl+R` 刷新页面仍可从 `sessionStorage` 恢复 token 正常工作；若无 token（如手工打开裸 URL），页面仅展示“请使用终端输出的完整链接打开或粘贴 Token 解锁”提示，无法访问任何数据。
   - **所有 `/api/*` 接口（无例外）**必须携带请求头 `X-ASB-Token: <token>`，服务端使用 `crypto/subtle.ConstantTimeCompare` 常量时间校验，失败返回 `403 forbidden`。
3. **Host、Origin 与 Fetch Metadata 校验（防 DNS 重绑定与跨站/跨端口探测）**：
   - 解析 `r.Host` 为规范 `(host, port)`（缺省端口按 `80` 处理），必须与实际监听的规范 `(listenHost, listenPort)` 完全一致，否则返回 `403 forbidden`。
   - 所有 `/api/*` 与 `/assets/*` 请求：若携带 `Origin`，解析其规范 `(scheme="http", host, port)` 必须与监听地址完全一致；若携带 `Sec-Fetch-Site`，必须等于 `same-origin`（拒绝本机其他端口发出的 `same-site` 请求）；否则返回 `403 forbidden`。
   - `GET /{$}`：若携带 `Sec-Fetch-Site`，仅允许 `none` 或 `same-origin`。
   - 所有需要 JSON 请求体的 `POST` 接口（`/api/inspect`、`/api/export`、`/api/migrate`）使用 `mime.ParseMediaType(r.Header.Get("Content-Type"))` 校验主类型为 `application/json`（允许带 `; charset=utf-8`），否则返回 `415 unsupported_media_type`。
4. **统一安全响应头与零 XSS**：
   - 所有响应（`/`、`/assets/*`、`/api/*`）统一设置：
     - `Cache-Control: no-store`
     - `Referrer-Policy: no-referrer`
     - `X-Content-Type-Options: nosniff`
     - `Cross-Origin-Resource-Policy: same-origin`
   - `GET /{$}` 额外设置：
     - `Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`
   - `index.html` 使用 `html/template` 渲染版本号（绝不拼接裸字符串）；`app.js` 渲染全部后端数据时**严禁使用 `innerHTML`**，统一使用 `textContent` 与 `document.createElement`。
5. **禁止任意磁盘路径访问（绕开 `reg.Find` 的 `os.Stat` 与前缀匹配）**：
   - `/api/inspect`、`/api/migrate`、`/api/export` 仅接受 `{tool, id}`，**不调用 `reg.Find`**。
   - 服务端封装 `resolveExact(reg, tool, id)`：
     1. 校验 `tool` 存在（`a, err := reg.Get(tool)`，失败返回 `400 usage`）。
     2. 校验 `id` 非空，且不含 `/`、`\`、`\x00` 或任何 ASCII 控制字符（`< 0x20` 或 `0x7f`，失败返回 `400 usage`）。
     3. 调用 `a.List(adapter.ListFilter{IncludeEmpty: true})` 并要求**精确匹配** `s.ID == id`；未命中返回 `404 not_found`。
6. **请求体上限、严格 JSON 解码与迁移互斥**：
   - 所有 `POST` 请求体用 `http.MaxBytesReader(w, r.Body, 1<<20)` 限制为 `1 MiB`（超限返回 `413 payload_too_large`）。
   - JSON 解码统一启用 `dec.DisallowUnknownFields()` 并校验无尾随第二个 JSON 值（防止如 `{"dryRun":true}` 拼写错误被静默当成正式写入！），解码错误返回 `400 usage`。
   - `POST /api/migrate` 使用独占互斥锁 `migrateMu.TryLock()`：若已有迁移在运行中，立刻返回 `409 busy`（避免前端误连击排队重复写入）；只读接口 `/api/doctor`、`/api/sessions`、`/api/inspect`、`/api/export` 与 `/api/shutdown` 不受迁移锁阻塞。

---

## 4. 架构与文件结构

```text
internal/adapter/agy/
  write.go              新增导出 IsVerifiedVersion(tool, version string) bool（复用既有 verifiedVersions）
internal/webui/
  server.go             Server 配置、回环地址规范化、随机 token、安全中间件、路由（GET /{$}）、Serve/Shutdown
  api.go                6 个 API 处理器、resolveExact、严格 JSON 解码、批量迁移调度、HTTP 状态码映射
  open_windows.go       Windows 默认浏览器唤起（GetSystemDirectory + rundll32.exe，非阻塞）
  open_other.go         macOS/Linux 默认浏览器唤起（open/xdg-open，非阻塞；未知 OS 返回 ErrUnsupported）
  static/
    index.html          单页应用骨架（html/template 渲染 {{.Version}}，零外链 CDN）
    app.css             离线响应式工作台样式（浅色护眼、系统字体栈）
    app.js              sessionStorage token 管理、筛选/搜索/全选勾选/详情抽屉/批量演练与迁移/一键复制/关闭服务（零 innerHTML）
  server_test.go        安全边界单测（回环校验、Token/Host/Origin/Sec-Fetch-Site/JSON 严格性/路径注入/文件名净化）+ 全量 API 端到端单测
cmd/asb/
  cli.go                拆分基础 flag（不含 --json）给 `ui`；TTY 下无参默认进入 `ui`；更新 `usageText`
  tty_windows.go        windows.GetConsoleMode 同时校验 stdin 与 stdout
  tty_unix.go           Unix 公共辅助：unix.IoctlGetTermios 同时校验 stdin 与 stdout
  tty_linux.go          Linux ioctlReadTermios = unix.TCGETS
  tty_bsd.go            Darwin/BSD ioctlReadTermios = unix.TIOCGETA
  tty_other.go          其余平台兜底返回 false
  cli_test.go           新增 `ui` 参数校验（非回环拒绝、多余参数拒绝、非 TTY 无参退出码 2）测试
```

---

## 5. HTTP API 契约

路由精确注册（Go 1.26 `http.ServeMux`）：`GET /{$}`、`GET /assets/app.css`、`GET /assets/app.js`、`GET /api/doctor`、`GET /api/sessions`、`POST /api/inspect`、`POST /api/export`、`POST /api/migrate`、`POST /api/shutdown`；其他路径自动返回 `404` / `405`（JSON 错误体）。

错误响应统一 JSON：
```json
{
  "error": "human-readable message",
  "code": "usage|source_changing|unsupported|target_running|not_found|exists|busy|forbidden|method_not_allowed|payload_too_large|unsupported_media_type|internal"
}
```

| 方法与路径 | 用途 | 请求参数 / JSON 体 | 响应 |
| --- | --- | --- | --- |
| `GET /{$}` | SPA 静态外壳 | 可带 `?token=<t>`（前端写入 `sessionStorage` 后擦除） | `200 text/html; charset=utf-8` |
| `GET /assets/app.css` | 样式表 | 无 | `200 text/css; charset=utf-8` |
| `GET /assets/app.js` | 前端脚本 | 无 | `200 application/javascript; charset=utf-8` |
| `GET /api/doctor` | 5 端点状态与能力 | 无 | `200`: `{version, app_dir, tools: ToolStatus[]}` |
| `GET /api/sessions` | 获取会话列表 | `?from=&cwd=&q=&include_empty=0\|1` | `200`: `{sessions: SessionInfo[], cwds: string[], warnings: string[]}` |
| `POST /api/inspect` | 单条结构统计（无正文） | `{tool, id}` | `200`: `app.Stats` |
| `POST /api/export` | 导出 Markdown 下载 | `{tool, id, budget?}` | `200 text/markdown; charset=utf-8` + 安全 `Content-Disposition` |
| `POST /api/migrate` | 单条/批量演练或迁移 | `{items: [{tool, id}], to, mode?, experimental?, cwd?, budget?, dry_run?}` | `200`: `{results: MigrateItemResult[]}` |
| `POST /api/shutdown` | 优雅关闭本地服务 | 允许空体 | `200`: `{ok: true}` |

### 接口细节约定

1. **`GET /api/doctor`**：
   - `ToolStatus` 内嵌 `adapter.Installation` 并补充能力字段，前端不再硬编码：
     ```json
     {
       "tool": "agy-cli",
       "home": "...",
       "home_exists": true,
       "sessions": 10,
       "version": "1.5.23",
       "running": false,
       "default_mode": "handoff",
       "native_verified": true,
       "blocks_when_running": true
     }
     ```
   - `default_mode` 取自 `app.DefaultMode(tool)`；`native_verified` 对 `claude`/`codex`/`pi` 为 `true`，对 `agy-*` 取自 `agy.IsVerifiedVersion(tool, inst.Version)`；`blocks_when_running` 仅对 `agy-desktop`/`agy-cli` 为 `true`（`codex` 运行时不阻止原生写入，故为 `false`）。
2. **`GET /api/sessions`**：
   - 参数校验：`from` 非空时须为合法端点名（否则 `400 usage`）；`include_empty` 仅允许 `""` / `"0"` / `"1"` / `"true"` / `"false"`（否则 `400 usage`）。
   - 先拉取所有目标端点的会话（遵守 `from` 与 `include_empty`），合并后按 `adapter.ApplyFilter` 统一按 `UpdatedAt` 降序排序。
   - **在应用 `cwd` 和 `q` 过滤之前**收集全部唯一 `cwds`（使用 `adapter.SameDir` 在 Windows 大小写不敏感去重，按字母序排序），确保用户选中某个目录后下拉列表不会被清空。
   - 关键词 `q` 按大小写不敏感子串匹配 `Title`、`Cwd`、`ID`、`Tool`。
   - 若单个适配器 `List` 报错，记录到 `warnings` 而不中断其他端点。
   - 空数组字段（`sessions`、`cwds`、`warnings`）始终初始化为非 nil 切片，JSON 序列化为 `[]` 而非 `null`。
3. **`POST /api/export`**：
   - `budget < 0` 返回 `400 usage`。
   - 下载文件名净化：`shortid` 仅保留 ASCII `[A-Za-z0-9._-]` 字符、截断至最多 16 字节，结果为空时回退 `"session"`；通过 `mime.FormatMediaType("attachment", map[string]string{"filename": tool + "-" + shortid + ".md"})` 生成 `Content-Disposition`。
4. **`POST /api/migrate`**：
   - **请求级前置校验（进入循环前全部返回 `400 usage`）**：
     - `len(items) == 0` 或 `len(items) > 100`
     - `to` 不是合法端点（`reg.Get(to)` 失败）
     - `mode` 非 `""` / `"native"` / `"handoff"`
     - `budget < 0`
     - `items` 中任一项 `tool` 非法、`id` 非法或存在重复 `(tool, id)`
   - 串行逐条执行；条目间检查 `ctx.Err() != nil`（若服务正在关闭则停止后续条目并返回已执行结果）。
   - 单条失败不中断其余条目；每条结果 DTO：
     ```json
     {
       "source": { "tool": "...", "id": "...", "title": "..." },
       "ok": true,
       "result": { "...*app.Result (omitempty; 失败时为 nil 省略)..." },
       "error": "",
       "error_code": ""
     }
     ```
5. **HTTP 状态码映射**（用于请求级错误与 `/api/inspect`、`/api/export`）：
   - `errs.ErrUsage` → `400 usage`
   - `errs.ErrNotFound` → `404 not_found`
   - `errs.ErrSourceChanging` → `409 source_changing`
   - `errs.ErrTargetRunning` → `409 target_running`
   - `errs.ErrExists` → `409 exists`
   - `errs.ErrUnsupported` → `422 unsupported`
   - 其他错误 → `500 internal`

---

## 6. 页面布局与交互细节

1. **顶部状态栏**：
   - 左侧：`asb` 标题与版本号。
   - 中间：**5 端点状态胶囊**（来自 `/api/doctor`），展示安装状态、会话数、版本；当 `running=true` 时显示橙色“运行中”徽标（仅当 `blocks_when_running=true` 时提示“原生写入需先关闭该应用”）。
   - 右侧：`刷新` 按钮、`关闭服务` 按钮（点击后停服并在页面显示“服务已关闭，可直接关闭此标签页”）。
2. **筛选工具栏 + 会话勾选表格**：
   - 端点筛选标签（`全部` + 5 端点，带当前计数）、目录筛选下拉（`全部目录` + `cwds`）、关键词搜索框（防抖搜索）、`显示空会话` 复选框。
   - 表格列：全选复选框 | 端点徽章 | 标题（空则显示 `(无标题)`）| 工作目录 | 更新时间 | 短 ID | `详情` 按钮。
   - 点击整行或复选框均可切换勾选；支持跨筛选保留已勾选项并提供“清空已选”。
3. **右侧详情抽屉（点击 `详情`）**：
   - 展示结构统计（`tool:id`、标题、工作目录、模型、时间范围、文件路径、事件数明细、损耗明细）+ `勾选/取消勾选` + `导出 Markdown (.md)`。
4. **底部悬浮迁移栏（勾选数 ≥ 1 时浮出）**：
   - 显示 `已勾选 N 条` + `清空` + 目标端下拉选择器（展示 `default_mode` 说明）+ 模式选择（`默认` / `native` / `handoff`）。
   - 根据 `/api/doctor` 返回的能力动态提示：
     - 目标 `blocks_when_running && running` 且所选模式为 `native`：高亮警告“目标应用正在运行，原生写入会被拦截，请先关闭应用或改用 handoff”。
     - 目标 `!native_verified` 且所选模式为 `native`：显示显式复选框 `允许对未验证版本执行实验性原生写入（--experimental）`。
   - 可折叠“高级选项”：目标工作目录覆盖（`cwd`）、handoff 字符预算（默认 `60000`）。
   - 主操作：**`演练预览 (Dry Run)`** 与 **`开始迁移`**；执行中禁用按钮防止重复点击。
5. **迁移结果面板**：
   - 汇总 `成功 X / 失败 Y`（演练时明确标示“演练模式：未写入任何文件”）。
   - 逐条卡片展示源 → 目标、实际模式（含降级原因）、新 ID/路径、事件数与损耗摘要，以及 **`复制继续命令`** 一键复制按钮（`navigator.clipboard.writeText` + 降级复制）。
   - 正式迁移存在成功项时，关闭面板自动刷新列表与端点状态。

---

## 7. 测试与验收策略

1. **安全与 API 单元测试（`internal/webui/server_test.go`）**：
   - 拒绝非回环与非法 `--addr`（`0.0.0.0:8080`、`127.0.0.2:8080`、`[::ffff:127.0.0.1]:8080`、带 zone IPv6）；允许 `127.0.0.1:0`、`localhost:0`（规范化为 `127.0.0.1`）、`[::1]:0`。
   - 验证静态 SPA 壳返回正确 CSP/nosniff/CORP/no-store 头，不含任何外部 `http://`/`https://` CDN，不含未转义模板，JS 源码不含 `.innerHTML`。
   - 拒绝缺失/错误 `X-ASB-Token`、伪造 `Host`（DNS 重绑定）、跨站/跨端口 `Origin`、`Sec-Fetch-Site: cross-site/same-site`、错误 `Content-Type`、超 1 MiB 请求体、未知 JSON 字段（如 `{"dryRun":true}`）。
   - 拒绝非法 `tool`、含 `/`/`\`/`\x00`/控制字符的 `id` 与前缀匹配（必须精确命中 `s.ID == id`）。
   - 端到端测试 `/api/doctor`（校验 `default_mode`/`native_verified`/`blocks_when_running`）、`/api/sessions`（校验 `cwds` 在过滤前收集、空数组为 `[]`、筛选与搜索）、`/api/inspect`、`/api/export`（含特殊字符 ID 的安全文件名净化）、`/api/migrate`（单条、批量、`dry_run`、重复项 `400`、并发锁 `409 busy`、单条失败隔离、Antigravity `handoff` 与 `--experimental` 原生写入）及 `/api/shutdown` 幂等优雅退出。
2. **CLI 与 TTY 单测（`cmd/asb/cli_test.go`）**：
   - 非 TTY 无参返回退出码 `2` 且打印 `usageText`；`asb ui --addr 0.0.0.0:9999` 和多余位置参数返回退出码 `2`；`asb ui --json` 返回退出码 `2`。
3. **跨平台构建与本机只读实测**：
   - `gofmt -l .`、`go vet -mod=readonly ./...`、`go test -mod=readonly -count=1 ./...` 全部通过。
   - `CGO_ENABLED=0` 四平台交叉编译（`windows/amd64`、`windows/arm64`、`darwin/arm64`、`linux/amd64`）通过。
   - 临时构建验证真实启动 `asb ui --no-open`、拉取 `/api/doctor` 与 `/api/sessions`、`dry_run` 演练与 `/api/shutdown` 优雅退出。
