# Exec Proxy · 远端执行与控制代理

`agent-exec-proxy` 是 ZenMind [Plan B](../agent-platform/plans/platform-link-tools.md) 中安装在远端开发机、桌面电脑或 Linux 服务器（设备 B）上的独立 **Go 1.26 纯后端应用（`CGO_ENABLED=0`）**，原生支持 **Linux、macOS、Windows（amd64 / arm64）**。

代理主动向 `bot-gateway` 建立出站 WSS（`/link/v1`），**常态零入站端口**，不运行模型、不保存 Chat 数据库或 Agent 定义，拥有独立的标准无头登录、后台自动续期、系统服务生命周期与三层授权远程控制栈。

完整四期架构与演进路线见 [docs/plans/README.md](docs/plans/README.md)：
- [一期方案 · 原生安装、标准无头登录与 Plan B 工具闭环](docs/plans/phase-1.md)
- [二期方案 · 完整远程桌面控制、双向文件拖拉拽传输、设备实况与 Linux 授权 SSH](docs/plans/phase-2.md)
- [三期方案 · 远程 Browser Use](docs/plans/phase-3.md)
- [四期方案 · 远程 Computer Use](docs/plans/phase-4.md)

---

## 安装

各平台均提供原生系统安装包（安装后自动注册命令路径与系统服务模板）：

| 平台 | 安装包 | 构建入口 | 默认安装与服务托管 |
| --- | --- | --- | --- |
| **macOS** (arm64 / amd64 / Universal) | `.pkg`（+ Homebrew Formula） | `make package-macos-pkg`（或 `ARCH=universal bash packaging/macos/build-pkg.sh`） | `/Library/ZenMind/ExecProxy/` + `/usr/local/bin/agent-exec-proxy`，`launchd` |
| **Windows** (amd64 / arm64) | `.msi`（WiX Toolset v4/v5） | `powershell -File packaging/windows/build-msi.ps1 -Arch amd64` | `C:\Program Files\ZenMind\ExecProxy\` + 系统 PATH，内置原生 Windows Service SCM |
| **Linux** (amd64 / arm64) | `.deb` / `.rpm` | `make package-linux-deb`（零外部依赖生成 `.deb`）或 `make package-linux-nfpm`（生成 `.deb` + `.rpm`） | `/usr/bin/agent-exec-proxy` + `/etc/agent-exec-proxy/`，`systemd` |

---

## 快速上手（初始化 → 无头登录 → 授权主控设备 → 后台常驻）

1. **初始化配置与受保护状态目录**（默认路径遵循各 OS 标准目录，也可 `-config` 显式指定）：

```sh
agent-exec-proxy init \
  -gateway https://bot.example.com \
  -issuer https://www.zenmind.cc \
  -client-id zenmind-exec-proxy \
  -workspace-id demo \
  -workspace-root /path/to/project
```

2. **标准无头登录**（参考 `zenmind-desktop` Native OIDC 模型；优先走 **RFC 8628 Device Code** 无头流程，任意设备浏览器输入短码确认即可，也支持 `-browser` 本机 PKCE 与 `-manual` 粘贴回调）：

```sh
agent-exec-proxy login
agent-exec-proxy whoami
```

3. **拉取同账号设备并授权主控设备**：

```sh
agent-exec-proxy devices list
agent-exec-proxy devices allow <controllerDeviceId>
```

4. **（二～四期可选）签发带过期时间的远端控制授权、查看会话或紧急踢出**：

```sh
agent-exec-proxy grant add -kind desktop -device <controllerDeviceId> -mode control -ttl 4h
agent-exec-proxy grant add -kind transfer -device <controllerDeviceId> -mode both -ttl 4h
agent-exec-proxy grant add -kind ssh -device <controllerDeviceId> -mode both -user devops -ttl 2h
agent-exec-proxy grant list
agent-exec-proxy sessions
agent-exec-proxy kick -all -reason "manual_stop"
agent-exec-proxy audit -limit 50
```

5. **离线校验、体检并安装为系统后台服务**：

```sh
agent-exec-proxy check
agent-exec-proxy doctor
agent-exec-proxy service install
agent-exec-proxy service status
```

前台直接运行 / 登出：

```sh
agent-exec-proxy serve
agent-exec-proxy logout
```

---

## 分期能力与安全边界

### 一期：认证、工具执行与原生服务
- **独立 Native OIDC 登录与自动续期**（[internal/identity](internal/identity)）：显式 HTTPS 端点、Public Client（无 `clientSecret`）、禁用重定向与 Cookie；`id_token` RS256 JWKS 验签 + UserInfo `sub` 一致性核对；凭据最小权限落盘 `stateDir/secrets/sso-credentials.json`（Unix `0600` / Windows 当前用户 DACL，不弹系统钥匙串）；到期前单飞续期、轮换 `refresh_token` 先写盘再发布。已移除旧 `tokenFile`。
- **并发 Link 调度与协议分级协商**（[internal/link](internal/link)）：按配置自动请求 `workspace-read-v1`、`workspace-exec-v1` 或 `workspace-remote-v2`，若 Gateway 仅确认低级别协议则严格自动降级，绝不越权执行。
- **持久收据**（[internal/receipt](internal/receipt)）：副作用前先 `fsync` 落盘 `running`；同键同参共享/复放、异参 `409 receipt_conflict`、重启遗留 `unknown`（不重放）、超 TTL `409 receipt_expired`。
- **受控工作区读写与前台 Shell**（[internal/workspace](internal/workspace)、[internal/execrunner](internal/execrunner)）：`os.Root` 强边界、`file_write`（默认关闭，互斥 `ifAbsent`/`expectedFile`）、跨平台 Shell 进程树清理（Unix `Setpgid` / Windows Win32 Job Object）与 OS 沙箱（macOS Seatbelt / Linux `bwrap`，默认 `required`）。

### 二期：设备实况、授权中心、双向拖拉拽文件、远程桌面与 Linux SSH
- **三层授权、本地 Kill-Switch 与脱敏审计**（[internal/consent](internal/consent)）：静态默认全关 + 主控白名单 + 会话级显式用户确认或时间受限本地 Grant（`grants.json`）；本地仅属主可访问 AF_UNIX 控制套接字（`stateDir/control.sock`）支持毫秒级 `sessions`/`kick`；脱敏 NDJSON 审计日志（`stateDir/audit/audit.jsonl`）绝不落盘口令、按键或文件内容。
- **设备实况遥测**（[internal/telemetry](internal/telemetry)）：`/api/device/status` 返回跨平台主机指标（OS/CPU/负载/运行时长/内存/工作区磁盘）、活跃远控会话计数、最近 20 条脱敏工具执行元数据与能力健康度。
- **同源一次性 Ticket 流中继与双向文件传输**（[internal/streamrelay](internal/streamrelay)、[internal/transfer](internal/transfer)）：严格同源 HTTPS/WSS 校验、禁重定向、禁携带账户主 Bearer；支持目录浏览（`/api/transfer/list`）、拖入上传（`/api/transfer/upload`，流式 SHA-256、冲突策略 `rename`/`skip`/`overwrite`、原子提交）、拖出下载（`/api/transfer/download`，支持断点 `offset` 与 SHA-256），根目录限定为 `workspace_only` / `transfer_box` / `custom_roots`（禁止与 `stateDir` 重叠）。
- **交互式远程桌面桥接**（[internal/desktop](internal/desktop)）：仅允许回环 `rfbAddress`（`127.0.0.1` / `::1`）；`view_only` 模式在 RFB 协议层硬丢弃 `KeyEvent(4)`、`PointerEvent(5)` 与 `ClientCutText(6)`；同一时刻仅允许一个 `control` 会话；包含 macOS / Linux / Windows（含 Session 0 隔离探测）平台诊断。
- **Linux 专属授权 SSH / PTY**（[internal/remotessh](internal/remotessh)）：通过 `//go:build linux` 硬编译隔离（macOS/Windows 返回 `ssh_unsupported_platform`）；硬禁止 `root` 登录，仅允许 `allowedUsers` 白名单；支持回环 `sshd` 隧道与纯 Go `/dev/ptmx` 受限非 root PTY（带动态窗口 resize 帧）。

### 三期：远程 Browser Use 宿主
- **协议对齐宿主**（[internal/remotebrowser](internal/remotebrowser)）：完整实现与 `agent-platform/internal/browser` 一致的 `ProtocolVersion=1` 契约（`/api/browser/{describe,open,execute,cancel,end-lease,close-session}`），支持按 Chat 隔离会话、单 Run 租约互斥、相对 `timeoutMs`、真实 drain 等待（未排空不释放占用）、PNG 32 MiB / 8,294,400 像素上限校验与 Ticket 截图回传；Headless Worker 启动前经 `os.Root` 逐文件校验 `manifest.json` SHA-256。

### 四期：远程 Computer Use 宿主
- **受控桌面自动化与“人类优先”抢占**（[internal/remotecomputer](internal/remotecomputer)）：对齐 `agent-platform` `builtin.computer-control` 工具契约（`list_apps`、`get_app_state`、`query`、`batch` 1–20 步与 `^r?[1-9][0-9]*$` 引用校验），强制 `main_run_only` 校验、内置密码管理器/系统安全设置等敏感应用黑名单、独占桌面租约；一旦本机人工或二期远端人工桌面控制介入（或触发 `kick`），立即触发 **Human-Wins 抢占**，中断在途批次并返回 `interrupted_by_user`。
- **驱动接入边界**：原生 OS 无障碍/屏幕采集驱动接口（`Driver`）当前默认挂接诚实报错的 `StubDriver`（`DriverAttached=false`，fail-closed），待按平台接入 macOS AXUIElement/ScreenCaptureKit、Windows UIA/DXGI Interactive Helper 或 Linux AT-SPI2/Portal 后启用。

---

## 本机开发与验证

需要 Go 1.26.1+ 和 Make（测试全部使用本地临时目录、本地 Mock OIDC 与本地 TLS 测试服务，无需联网或访问真实 Gateway）：

```sh
make vet
make test
make test-race
make build
make build-all
```

原生包构建验证：

```sh
make package-macos-pkg   # macOS 产出 dist/packages/agent-exec-proxy-*.pkg
make package-linux-deb   # 产出 dist/packages/agent-exec-proxy_*_linux_{amd64,arm64}.deb
```

### 当前验证边界说明
- 已在 **macOS arm64** 本机通过 `go test -race` 全量单测、三平台（`darwin` / `linux` / `windows`）`go vet` 与 6 目标交叉编译，以及 macOS `.pkg` 和 Linux `.deb` 打包检查。
- 以下项目需在对应真实目标环境及对端仓库配套完成后实机验收：
  1. Windows 真机 `.msi` 安装、Win32 SCM 服务运行与 Session 0 交互会话探测；
  2. Linux 真机 `systemd`、`bwrap`、`/dev/ptmx` 降权 PTY 与回环 `sshd` 联调；
  3. Phase 4 各平台原生 Accessibility/ScreenCapture 驱动挂载；
  4. `bot-gateway` 与 `agent-platform` 对端升级至 `workspace-exec-v1` / `workspace-remote-v2` 路由与 Ticket 签发后的跨仓联调。
