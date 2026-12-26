# 一期方案 · 原生可安装代理、标准无头登录与 Plan B 工具闭环

> 返回总纲：[README.md](README.md)

一期目标是将 `agent-exec-proxy` 升级为**可在 Linux / macOS / Windows 上正式安装、独立登录、后台常驻运行，并完整承接 Plan B 读写与受控 Shell 工具调用**的纯 Go 1.26 后端产品，同时在架构上为二、三、四期的流通道、会话授权与远端 Worker 留好稳定接口。

## 1. 模块边界与目录布局

全程保持 Go `1.26.1`、`CGO_ENABLED=0`，无 C 依赖，不跨仓 import `agent-platform` 或 `bot-gateway` 的 `internal` 包。

```text
agent-exec-proxy/
├── cmd/agent-exec-proxy/        # CLI 入口（init/login/logout/whoami/devices/check/doctor/service/serve/status/version）
├── configs/
│   └── proxy.example.json       # 默认最小权限配置样例（无 tokenFile）
├── docs/plans/                  # 总纲与四期分期方案文档
├── internal/
│   ├── buildinfo/               # 版本、Commit、构建时间与平台信息
│   ├── config/                  # 严格配置解码、三平台默认目录解析、路径隔离校验
│   ├── state/                   # stateDir 单实例锁（flock/LockFileEx）、登记状态、跨平台原子写与 ACL
│   ├── identity/                # 对齐 zenmind-desktop 的 Native OIDC + RFC 8628 无头登录、凭据库与单飞续期
│   ├── capability/              # 统一能力注册表（一期工具能力；预留二~四期扩展注册位）
│   ├── receipt/                 # 持久收据账本（前置落盘、并发合并、异参冲突、重启 unknown、TTL 防重放）
│   ├── workspace/               # os.Root 受控读取、搜索、写入、编辑与只读预检
│   ├── execrunner/              # 受控前台 Shell：Bash/PowerShell 探测、进程组/Job Object 整树强杀、最小环境与 OS 沙箱
│   ├── link/                    # 出站 WSS 控制面、协议协商、并发工作池、串行帧写、活跃调用表（describe/invoke/cancel/status）
│   └── service/                 # 跨平台后台服务管理（macOS launchd / Windows Service SCM / Linux systemd）
├── packaging/
│   ├── macos/                   # pkgbuild / productbuild 脚本、launchd plist、卸载脚本、Homebrew Formula 模板
│   ├── windows/                 # WiX v4/v5 .wxs 定义、MSI 打包脚本、winget 清单模板
│   └── linux/                   # nfpm.yaml（产出 .deb / .rpm）、systemd system/user unit、postinst/prerm
├── Makefile                     # 兼容 Unix shell 与 Windows PowerShell
└── VERSION
```

## 2. 身份认证与标准无头登录（对齐 `zenmind-desktop`，移除旧 `tokenFile`）

- 正式移除外部 `tokenFile`，由代理自身完成登录、验签、持久化、自动续期与登出撤销，`subject` 由验签后的账号身份自动绑定（支持可选 `expectedSubject` 额外锁死账号）。
- **显式 HTTPS 端点与安全约束**：显式配置 `issuer`、`deviceAuthorizeUrl`、`authorizeUrl`、`tokenUrl`、`jwksUrl`（或仅用于校验 `issuer` 与取 `jwks_uri` 的 `wellKnownUrl`）、`userInfoUrl`、可选 `revocationUrl` 及公开 `clientId`（无 `clientSecret`）；禁用重定向与 Cookie。
- **标准无头登录主路径（RFC 8628 Device Authorization Grant）**：`POST deviceAuthorizeUrl` 获取 `device_code`、`user_code`、`verification_uri` 与 `interval`，终端展示短码与链接，用户可在任意设备浏览器确认；代理按 `interval` 轮询 `tokenUrl`（正确处理 `authorization_pending`、`slow_down`、`expired_token`、`access_denied`）。
- **辅助/兼容路径**：支持 `--browser`（与 `zenmind-desktop` 完全一致的 Authorization Code + S256 PKCE + `nonce` + 登录期临时回环回调 `127.0.0.1:<ephemeral>/api/auth/oidc/callback`）与 `--manual`（无头粘贴回调 URL/Code 兜底）。若配置了 `deviceAuthorizeUrl`，默认执行 RFC 8628 无头登录；否则回退 PKCE。
- **双令牌验签与 UserInfo 核对**：`id_token` 通过 `jwksUrl` RSA 公钥按 `kid` 验签 RS256（校验 `iss`/`aud`/`azp`/`iat`/`exp`/`nonce`）；`access_token` 须为 Bearer JWT 且不同于 `id_token`/`refresh_token`；请求 `userInfoUrl` 强制核对 `sub == id_token.sub`。
- **凭据存储与单飞续期**：落盘至 `stateDir/secrets/sso-credentials.json`（Unix `0700`/`0600`、Windows 当前用户 DACL，不触发 OS Keychain/DPAPI）；到期前 `min(15m, 0.2*lifetime)` 单飞续期，轮换后的 `refresh_token` 先原子落盘再验证发布；`400 invalid_grant`/`401` 确定性清理并登出，网络/5xx 保留 `refresh_token` 并在 `access_token` 过期后断开退避恢复；`logout` 优先调用 `revocationUrl` 再清空本地凭据。

## 3. Plan B 远端工具执行闭环

- **并发调度与协议协商（`internal/link`）**：
  - [工作区授权与撤权](../../README.md#工作区授权与撤权) 说明同账号登录、单连接单工作区、独立权限开关和多实例隔离。注册帧顶层 `tools` 与回执 `data.tools` 取交集。未返回列表时禁用新增搜索、编辑及预检。
  - 只读、执行和远控分别声明 `workspace-read-v1`、`workspace-exec-v1` 和 `workspace-remote-v2`，只接受 Gateway 对同一协议的确认。
  - 读循环仅做校验派发；有界并发执行池（总并发默认 256，写入和编辑共用单路径锁，显式协商的 Shell 串行运行）+ 单一串行 WebSocket writer。
  - 支持 `/api/tools/describe`（含 OS/Arch/Shell/Sandbox/Limits 事实，绝不暴露宿主绝对路径）、`/api/tools/invoke`（普通载荷上限 32 KiB，`file_write` 按文件上限的 6 倍加 64 KiB 校验 JSON、绑定/账号/白名单/非自调用核验）、`/api/tools/preview`（写入或编辑共用预检与执行引擎，不写盘、不登记收据）、`/api/tools/cancel`、`/api/tools/status`。
- **持久收据（`internal/receipt`）**：
  - 唯一键 `sha256(gateway, subject, sourceDevice, targetDevice, workspaceId, runId, toolCallId)` + 规范参数摘要 `argsSha256`。
  - 副作用前先 `fsync` 落盘 `running`；同键同参在途共享结果、终态直接复放；同键异参返回 `idempotency_conflict`（旧版 `409 receipt_conflict`）；进程重启将遗留 `running` 标为 `unknown`（禁止重放）；超过 TTL 拒绝过期重放（`request_expired`，旧版 `409 receipt_expired`）。
  - `file_write`、`file_edit` 和 `bash` 必须携带首次调用的 `issuedAtUnix`（Unix 秒）。启动时和每小时清理过期结果，7 天加 60 秒后回收防重放记录。
- **受控工作区读写（`internal/workspace`）**：
  - `file_read`：保持 `os.Root` 边界、1 MiB 文件 / 64 KiB 单页、UTF-8 与 SHA-256 快照；补齐 Windows Reparse Point/Junction 检测、UNC 路径与保留设备名拒绝。
  - `file_glob`、`file_grep` 由 `workspace.search.enabled` 控制，使用代理探测的 ripgrep。只检索已过滤的工作区文件，结果受分页和传输预算限制。
  - `file_edit` 由 `workspace.edit.enabled` 控制。预检和调用最多 8 MiB。核对目标 SHA-256、原文匹配及 `readRanges`，结果提供 `lineEdits` 和 `lineStats`。
  - `file_write`（默认关闭）：强制互斥 `ifAbsent: true`（独占新建，可选安全建父目录）或 `expectedFile: {path, sha256}`（临写复验，冲突返回 `file_modified_since_read`）；同目录临时文件 `Sync` + 跨平台原子替换，返回新 `fileSnapshot`。
- **受控前台 Shell（`internal/execrunner`）**：
  - 默认关闭；Linux/macOS 探测 `bash`（`--noprofile --norc -o pipefail -c`），Windows 探测 `pwsh` 7.4+ / `powershell.exe` 5.1，`describe` 上报解释器名称与 SHA-256。显式协商只允许 `required` 且文件系统读写隔离的 macOS / Linux 后端，Windows 不声明命令能力。
  - Unix 使用独立进程组 `Setpgid` + `-pgid` (`SIGTERM` → 宽限 → `SIGKILL`)；Windows 使用 Win32 Job Object (`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`) 强制终结整棵进程树。
  - 非交互 stdin、最小清洗环境（不透传主控 env/凭据、隐藏 `stateDir`/配置）、相对 `@workspace` CWD、输出硬上限 UTF-8 安全截断、超时对齐 Gateway 2 分钟上限。
  - OS 沙箱：macOS `sandbox-exec`（Seatbelt）、Linux `bwrap`、Windows Job Object + 隔离临时目录；策略 `required`（默认 fail-closed） / `best_effort` / `off`。

## 4. 多平台原生安装与系统服务

- **6 平台编译矩阵（`CGO_ENABLED=0`）**：`linux/{amd64,arm64}`、`darwin/{amd64,arm64}`、`windows/{amd64,arm64}`。
- **原生安装包**：
  - macOS：`.pkg`（`pkgbuild` + `productbuild`，含 `launchd` 与卸载脚本）+ Homebrew Formula；
  - Windows：`.msi`（WiX Toolset v4/v5，含 PATH 与内置原生 Windows Service SCM）；
  - Linux：`.deb` & `.rpm`（`nfpm` 配置 + `systemd` system/user unit + 生命周期钩子）。
- **CLI 命令面**：`init`、`login`、`logout`、`whoami`、`devices list|allow|revoke`、`check`、`doctor`、`service install|uninstall|start|stop|restart|status`、`serve`、`status`、`version`。

## 5. 一期验证验收清单

- M1：三平台路径与单实例锁单测、`-race`、6 平台交叉编译；
- M2：本地 Mock OIDC 全链路单测（RFC 8628 轮询/`slow_down`/超时、PKCE、JWKS 验签、`refresh_token` 轮换、`invalid_grant` 撤销、5xx 恢复、脱敏断言）；
- M3：本地 Mock TLS Gateway 并发调用、取消、状态查询、持久收据幂等/异参冲突/重启 `unknown`/TTL 过期；
- M4：`file_read`/`file_write` 越界/竞争/版本冲突测试；前台 Shell 进程树强杀、输出截断、超时与沙箱 fail-closed 测试；
- M5：三平台服务管理单测；本机生成 macOS `.pkg` 与 Linux 包产物校验、Windows WiX `.msi` 工程检查。
