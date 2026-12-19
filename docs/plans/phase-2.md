# 二期方案 · 完整远程控制、双向文件拖拉拽传输、设备实况与 Linux 授权 SSH

> 返回总纲：[README.md](README.md)

二期目标是在一期基础上，让用户在**明确确认授权**后，能够**完完整整地查看并控制另一台电脑**：查看设备实况、交互操作完整桌面画面、把文件直接拖进去也能拖出来，并在 Linux 节点上经显式授权拿到交互式 SSH / 终端权限——全程依然**零入站端口**，经 `bot-gateway` 同源出站 WSS 完成中继。

## 1. 传输与会话架构

- **控制面（`/link/v1`）**：鉴权、能力协商、设备实况查询、远控/文件/SSH 会话授权与强断信号。
- **票据数据面（一次性同源 WSS 票据通道）**：承载远控视频/画面帧流、大文件分片流式传输与 SSH/PTY 字节流，与控制面严格隔离，独立流控、限时回收。
- **跨平台桌面会话分离**：
  - **Windows**：Session 0 Windows Service 负责常驻与监管，用户登录后拉起同版本签名的 **Interactive Session Helper**（命名管道 + SID 核验），解决 Session 0 无法截屏、注入键鼠和交互拖放的系统限制；
  - **macOS**：以用户图形会话 LaunchAgent 运行，`doctor` 引导并校验 TCC「屏幕录制」与「辅助功能」权限；
  - **Linux**：自动探测 X11 / Wayland (`xdg-desktop-portal` ScreenCast + RemoteDesktop) / 无头服务器（无头节点禁用画面远控，保持实况、文件传输与授权 SSH 可用）。

## 2. 三层用户确认授权与安全红线

1. **能力总开关（默认全关）**：`remote.telemetry.enabled`、`remote.desktop.viewEnabled`、`remote.desktop.controlEnabled`、`remote.desktop.clipboardEnabled`、`remote.fileTransfer.uploadEnabled`、`remote.fileTransfer.downloadEnabled`、`remote.ssh.enabled` 均默认 `false`。
2. **会话级显式确认**：
   - **有人值守桌面机（默认）**：发起远控/文件传输时被控机弹出原生确认提示（发起账号、主控设备名、精确权限集合、最长期限、30 秒超时默认拒绝）；
   - **无人值守自有设备/服务器**：需本机用户显式执行带期限的预授权命令（如 `grant desktop --device 1a --mode control --ttl 8h` 或 `grant ssh --device 1a --user dev --ttl 2h`），到期自动失效。
3. **不可隐藏提示与毫秒级抢断**：远控进行中必须显示醒目本机状态提示；本机用户点击断开、触发紧急快捷键或执行 `agent-exec-proxy kick` 立即切断全部会话并释放全部按键状态。

## 3. 核心功能模块

### 3.1 设备实况观测（`/api/device/status`）
- 返回纯元数据快照（无正文/凭据）：OS/版本/架构/主机名/uptime、CPU/内存/磁盘负载、工作区 ID、能力开关态、活跃会话与最近 N 次工具调用元数据、桌面与权限就绪度。

### 3.2 完整交互式远程桌面控制
- **内置原生远控引擎（开箱即用）**：macOS ScreenCaptureKit / Windows DXGI / Linux X11 & Wayland Portal 画面捕获 + 自适应帧流编码；完整键鼠、高 DPI 多显示器坐标映射、Cmd↔Ctrl 映射、UTF-8 文本注入、双向剪贴板（独立开关）。
- **本地回环 RFB(VNC) 桥接（兼容路径）**：纯 Go 隧道桥接 `127.0.0.1` VNC 服务对接 Gateway 现成 `noVNC`，只读模式下协议层过滤键鼠帧。
- 单次会话默认 30 分钟强限时，断连自动释放按键防卡键。

### 3.3 双向文件拖拉拽传输（拖进去 + 拖出来）
- **拖进去（Local → Remote）**：拖入控制窗口/侧边抽屉 → 确认目标目录与大小 → 经一次性票据流式分片上传（SHA-256 校验、断点续传、取消）→ 被控端校验授权目录边界（防符号链接逃逸，禁 `stateDir`/敏感目录）后原子落盘，同名默认不静默覆盖（`rename`/`skip`/`overwrite`）。
- **拖出来（Remote → Local）**：控制窗口内嵌授权目录文件树（ZenMind Desktop 原生 `startDrag` 直接拖入 Finder/资源管理器；Web 端流式/打包下载）+ 被控端快捷传出区/复制即传。
- 目录授权预设档位：`workspace_only`（默认） / `transfer_box` / `user_home` / `custom_roots`，全量审计日志。

### 3.4 Linux 授权 SSH / 交互终端（`//go:build linux`）
- **模式 1 · 本地回环 `sshd` 隧道 + 短期证书/授权**：免开公网 22 端口，桥接 `127.0.0.1:22`，支持 `ssh -o ProxyCommand="agent-exec-proxy ssh-proxy <deviceId>"`，配合 5–30 分钟短期 OpenSSH User Certificate 避免永久公钥残留。
- **模式 2 · 内置受限 PTY 终端**：零 `sshd` 依赖，支持窗口 resize，直连 Web 终端（xterm.js）或 CLI。
- **强约束**：必须显式配置非空 `allowedUsers`、默认硬禁 `root`（`allowRoot: false`）、严禁提权（服务态按白名单 `setuid/setgid` 降权并清洗环境）、须经单次显式授权（主控 HITL 或本机 `ssh grant --ttl`）、会话强限时（默认 30 分钟）与独立审计。

## 4. 交付顺序
1. 二期-1：`/api/device/status` 设备实况；
2. 二期-2：Gateway 票据流中继 + 双向文件拖拉拽传输；
3. 二期-3：完整交互式远程桌面控制（含 Windows Session Helper 与授权弹窗/一键抢断）；
4. 二期-4：Linux 授权 SSH 隧道与内置降权 PTY。
