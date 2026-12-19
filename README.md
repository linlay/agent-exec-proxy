# Exec Proxy · 远端执行代理

`agent-exec-proxy` 是 ZenMind [Plan B](../agent-platform/plans/platform-link-tools.md) 中安装在远端开发机、桌面电脑或 Linux 服务器（设备 B）上的独立 **Go 1.26 纯后端应用（`CGO_ENABLED=0`）**，原生支持 **Linux、macOS、Windows（amd64 / arm64）**。

代理主动向 `bot-gateway` 建立出站 WSS（`/link/v1`），**常态零入站端口**，不运行模型、不保存 Chat 数据库或 Agent 定义，拥有独立的标准无头登录、后台自动续期与系统服务生命周期。

完整四期架构与演进路线见 [docs/plans/README.md](docs/plans/README.md)：
- [一期方案 · 原生安装、标准无头登录与 Plan B 工具闭环](docs/plans/phase-1.md)（**当前已实现**）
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

4. **离线校验、体检并安装为系统后台服务**：

```sh
agent-exec-proxy check
agent-exec-proxy doctor
agent-exec-proxy service install
agent-exec-proxy service status
```

前台直接运行：

```sh
agent-exec-proxy serve
```

登出并撤销远端 Refresh Token：

```sh
agent-exec-proxy logout
```

---

## 核心能力与安全边界（一期）

- **独立 Native OIDC 登录与自动续期**（[internal/identity](internal/identity)）：
  - 显式 HTTPS 端点、Public Client（无 `clientSecret`）、禁用重定向与 Cookie；
  - `id_token` 通过 JWKS 严格验签 RS256，`access_token` 作为 `/link/v1` Bearer，UserInfo 强核对 `sub` 一致性；
  - 凭据以最小权限保存于 `stateDir/secrets/sso-credentials.json`（Unix `0600` / Windows 当前用户 DACL，不触发系统 Keychain/DPAPI 弹窗）；
  - 到期前 `min(15m, 20%*lifetime)` 单飞续期，轮换后的 `refresh_token` 先原子落盘再验证发布；`400 invalid_grant`/`401` 确定性登出，网络/5xx 保留续期凭据退避恢复。已移除旧 `tokenFile`。
- **并发 Link 调度与协议协商**（[internal/link](internal/link)）：
  - 默认只读模式声明 `workspace-read-v1`（向后兼容既有 Gateway）；开启写入或 Shell 时声明 `workspace-exec-v1`，若 Gateway 仅确认 `workspace-read-v1` 则自动降级只读，绝不越权执行副作用；
  - 有界并发执行池（上限 256）+ 串行帧写队列，支持 `/api/tools/describe`、`/api/tools/invoke`、`/api/tools/cancel`、`/api/tools/status`。
- **持久收据**（[internal/receipt](internal/receipt)）：
  - 副作用前先 `fsync` 落盘 `running`；同键同参在途共享结果、终态复放；同键异参返回 `409 receipt_conflict`；重启遗留 `running` 标记为 `unknown`（禁止重放）；超过 TTL 返回 `409 receipt_expired`。
- **受控工作区读写**（[internal/workspace](internal/workspace)）：
  - `file_read`：基于 `os.Root`，1 MiB 文件 / 64 KiB 单页、UTF-8 与 SHA-256 快照，三平台拒绝点文件、符号链接、NTFS Reparse Point/Junction、多硬链接、UNC 与越界路径；
  - `file_write`（**默认关闭**）：强制互斥 `ifAbsent: true`（独占新建）或 `expectedFile: {path, sha256}`（乐观锁覆盖，冲突返回 `file_modified_since_read`），同目录临时文件 `Sync` + 原子替换。
- **受控前台 Shell**（[internal/execrunner](internal/execrunner)）：
  - **默认关闭**；Unix 探测 `bash`，Windows 探测 `pwsh` / `powershell.exe` 并将方言、版本与二进制 SHA-256 上报给 `describe`；
  - Unix 进程组（`Setpgid` + `-pgid` `SIGTERM`→`SIGKILL`）与 Windows Win32 Job Object（`KILL_ON_JOB_CLOSE`）整棵进程树清理；
  - 最小清洗环境、无交互 stdin、输出截断与 2 分钟超时封顶；OS 沙箱支持 macOS Seatbelt (`sandbox-exec`) 与 Linux `bwrap`，策略默认 `required`（fail-closed）。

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
