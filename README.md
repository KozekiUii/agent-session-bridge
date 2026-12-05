# Agent Session Bridge (`asb`)

[English](README.en.md) · 简体中文

**`asb`** 是一个零运行时依赖的本地开源工具，用于在 **Claude Code**、**Codex**、**Pi**、**Antigravity Desktop** 与 **Antigravity CLI** 之间安全浏览、预览、导出与迁移历史编程会话。

- **开箱即用**：单文件纯 Go 二进制（`CGO_ENABLED=0`），Windows 下双击 `asb.exe` 即可打开 Apple Liquid Glass 风格的本地可视化工作台。
- **双模式清晰可控**：支持 **直接写入列表（`native`）** 与 **生成交接文档（`handoff`）**，批量勾选、演练预览（`--dry-run`）与一键复制继续命令。
- **隐私与安全优先**：100% 本地离线运行、零遥测；Web UI 仅监听回环地址（`127.0.0.1` / `::1`），每次启动生成 256 位随机令牌，强制 Host / Origin / `Sec-Fetch-Site` / 严格 CSP（`style-src 'self'`）与零 `innerHTML` 渲染；SQLite 读取采用无副作用快照机制，不会产生残留 `-wal`/`-shm` 文件。

---

## 快速开始

### 方式一：下载预编译软件（Windows 推荐）

1. 前往 [GitHub Releases](https://github.com/KozekiUii/agent-session-bridge/releases) 下载 `asb-windows-amd64.exe`（或 `asb_<version>_windows_amd64.zip`）。
2. **直接双击 `asb.exe`**（或在终端运行 `asb` / `asb ui`），程序会自动启动本地回环服务并打开浏览器工作台。
3. 在界面中勾选需要迁移的会话，在底部悬浮操作栏选择**目标工具**与迁移模式：
   - **直接写入列表（`native`）**：直接写入目标工具原生会话存储，打开应用即可在侧边栏继续。
   - **生成交接文档（`handoff`）**：在 `~/.asb/handoffs/` 生成结构化 Markdown 交接文件，在目标工具新建会话并粘贴提示词即可接续（不会直接出现在目标侧边栏）。
4. 完成后点击顶栏「关闭服务」即可安全退出后台进程。

### 方式二：命令行（CLI）

```powershell
# 检测本机各工具路径、版本、会话数量与运行状态
asb doctor

# 列出当前目录（或全部目录）的会话
asb list --all

# 查看单条会话结构统计（不含对话正文）
asb inspect claude:11111111

# 演练预览迁移（不写入磁盘）
asb migrate pi:01a23fd6 --to claude --dry-run

# 执行迁移（指定 native 或 handoff 模式）
asb migrate pi:01a23fd6 --to codex --mode native
asb migrate claude:11111111 --to agy-desktop --mode handoff

# 导出单条会话为 Markdown 或标准 IR JSON
asb export claude:11111111 --format md -o handoff.md

# 启动本地 Web 工作台
asb ui [--addr 127.0.0.1:0] [--no-open]
```

> 所有子命令均支持可重复的 `--home <tool>=<dir>` 覆盖默认路径；支持 `--json` 输出机器可读结果。

---

## 端点支持矩阵（Windows v1）

| 端点 | 工具标识 | 读取 | 写入（`native`） | 写入（`handoff`） | 默认模式 | 备注 |
| :--- | :--- | :---: | :---: | :---: | :---: | :--- |
| **Claude Code** | `claude` | ✅ | ✅ | ✅ | `native` | 原生 JSONL 读写 |
| **Codex** | `codex` | ✅ | ✅ | ✅ | `native` | 支持 `.jsonl` 与 `.jsonl.zst` |
| **Pi** | `pi` | ✅ | ✅ | ✅ | `native` | 原生会话树 JSONL 读写 |
| **Antigravity CLI** | `agy-cli` | ✅ | ✅（1.5.23 已验证） | ✅ | `handoff` | 写入前自动检查进程是否关闭，4 步原子发布+回滚 |
| **Antigravity Desktop** | `agy-desktop` | ✅ | ⚠️ 实验性（`--experimental`） | ✅ | `handoff` | 原生写入前须先关闭应用，自动同步项目注册配置 |

> 说明：v1 版本在 Windows（`amd64` / `arm64`）上完成真实端到端验证；源码采用纯 Go 编写（`modernc.org/sqlite`，零 CGO），同时可交叉编译至 macOS 与 Linux。

---

## 安全与可靠性机制

- **本地 Web UI 防护**：仅允许 `127.0.0.1` / `localhost` / `[::1]` 绑定；通过 256 位一次性 `X-ASB-Token` 鉴权（URL 令牌读取后立即从地址栏清除并存入 `sessionStorage`）；拦截 DNS 重绑定、跨源/跨端口请求与未知 JSON 字段。
- **不污染源存储**：读取 Antigravity SQLite 时采用只读无副作用策略（空闲时 `immutable=1` + 读后校验，活跃时按需隔离快照），不会留下 `-wal`/`-shm` 副作用文件。
- **写入防护与审计**：对 Antigravity 原生写入内置进程运行检测（运行中直接安全阻断并返回退出码 `5`）、版本号校验及 4 步可逆发布与回滚；每次写入在 `~/.asb/manifests/` 留存不含对话正文的结构化清单。

### CLI 退出码

| 退出码 | 含义 |
| :---: | :--- |
| `0` | 成功 |
| `1` | 一般运行时错误 / 未找到目标 |
| `2` | 参数或用法错误 |
| `3` | 源会话正在写入中，请稍后重试 |
| `4` | 不支持的格式或未验证版本（需 `--experimental` 或改用 `handoff`） |
| `5` | 目标应用正在运行，已安全拦截原生写入 |

---

## 从源码构建

需要 Go 1.26+：

```powershell
# 运行全部单元测试
go test -count=1 ./...

# 构建精简版 Windows 可执行文件（无 CGO）
$env:CGO_ENABLED="0"
go build -trimpath -ldflags="-s -w -X main.version=v0.1.0" -o asb.exe ./cmd/asb
```

---

## 贡献者

本项目由人与 AI 协作共同设计、实现与验证：

- **[KozekiUii](https://github.com/KozekiUii)** — 项目发起、产品方向、架构决策与真实环境验证
- **[Gemini (Google Antigravity)](https://github.com/apps/gemini-code-assist)** — 联合开发、适配层与 Web UI 设计实现、自动化测试与代码审查

## 致谢

- 感谢 [xhluca/session-migrate](https://github.com/xhluca/session-migrate)（MIT）在跨编程代理会话格式分析与迁移思路上提供的宝贵启发。
- 本地 Web UI 视觉与交互设计参考了 Apple Liquid Glass 设计规范（`naplesblue/apple-design-skill`、`emilkowalski/skills`）。

## 开源协议

本项目基于 [MIT License](LICENSE) 开源。
