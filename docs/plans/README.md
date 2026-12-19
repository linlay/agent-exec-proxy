# `agent-exec-proxy` 全景架构与四期演进总纲

本规划将 `agent-exec-proxy` 定位为 ZenMind 生态中安装在**远端开发机、桌面电脑与 Linux 服务器**上的独立跨平台代理（Go `1.26.1`、`CGO_ENABLED=0`，支持 Linux / macOS / Windows 的 amd64 与 arm64）：

- **常态零入站端口**：所有控制、文件、远程画面、终端与自动化通道均由代理主动向 `bot-gateway` 发起出站 HTTPS/WSS；
- **原生可安装应用**：按平台打包为标准安装介质并托管为系统服务，不再分发裸二进制或手工 zip；
- **独立标准登录**：完全参考 `zenmind-desktop` 的 Native OIDC 信任模型，主打**标准无头登录（RFC 8628 Device Code）**，**移除旧 `tokenFile`**；
- **默认最小权限、授权先行**：所有高权限能力（写文件、Shell、远程桌面、文件拖拉拽传输、Linux SSH、远程 Browser Use、远程 Computer Use）默认全部关闭，须经本机显式开启与用户授权确认。

## 1. 全景分层架构

```mermaid
flowchart LR
    U["用户 (Web / Desktop / 手机)"] -->|"对话 / 审批 / 远控 / 拖放 / 终端"| G["bot-gateway (账号隔离、路由、一次性票据中继)"]
    U --> A["agent-platform A (模型、Run、HITL、Browser/Computer 租约)"]
    A <-->|"出站 WSS /link/v1"| G
    B["agent-exec-proxy B (纯 Go 1.26 后端)"] <-->|"出站 WSS 控制面"| G
    B <-->|"按需出站二进制/文件票据流 (二~四期)"| G
    B -->|"Native OIDC 无头登录与续期"| IDP["ZenMind 官网 IdP"]

    subgraph BMod["设备 B 分期能力域 (全部默认最小权限)"]
        P1["一期: os.Root 读写 + 受控 Shell + 持久收据"]
        P2["二期: 设备实况 + 完整桌面远控 + 双向文件拖放 + Linux 授权 SSH"]
        P3["三期: 远端 Browser Use (Headless / 授权 Chrome)"]
        P4["四期: 远端 Computer Use (AX / UIA / AT-SPI2 + 视觉)"]
    end

    B --- P1
    B --- P2
    B --- P3
    B --- P4
```

## 2. 四期路线图与分期文档

| 分期 | 主题 | 核心交付范围 | 详细方案 |
| --- | --- | --- | --- |
| **一期** | 原生安装 · 标准无头登录 · Plan B 工具闭环 | Native OIDC + RFC 8628 无头登录与自动续期（移除 `tokenFile`）；并发 Link 调度、持久收据、取消/状态；`file_read`/`file_write`/受控前台 Shell；macOS `.pkg`、Windows `.msi`、Linux `.deb`/`.rpm` 与系统服务 | [phase-1.md](phase-1.md) |
| **二期** | 完整远程控制 · 双向文件拖放 · 设备实况 · Linux 授权 SSH | `/api/device/status` 实况；内置交互式远程桌面控制（含 Windows Session Helper）+ 回环 RFB 桥接；双向文件拖拉拽传输；Linux 授权 SSH/PTY；三层用户确认与一键抢断 | [phase-2.md](phase-2.md) |
| **三期** | 远程 Browser Use | 复用 `agent-platform/internal/browser` 唯一会话/Run 租约契约；远端独立 Headless Worker + 授权本机 Chrome 标签；票据流回传截图与下载、实时接管与排空 | [phase-3.md](phase-3.md) |
| **四期** | 远程 Computer Use | 复用 `builtin.computer-control` 三工具契约；复用二期交互桌面助手接入 macOS AX / Windows UIA / Linux AT-SPI2 + 视觉截图；边看边控、人工输入自动让权与应用白名单 | [phase-4.md](phase-4.md) |

## 3. 一期为后续预留的 4 个核心抽象

1. **能力注册表（`internal/capability`）**：每个能力独立声明协议名、配置开关、健康探针与控制面路由处理器。
2. **控制面 vs 票据数据面边界**：`/link/v1` JSON 帧仅承载轻量控制与有界工具回执；二至四期的大文件、视频帧、SSH 字节流、浏览器/桌面截图走独立同源一次性票据通道。
3. **统一本机策略与脱敏审计（`log/slog`）**：一期即建立结构化脱敏日志与策略否决点，二期接入确认弹窗与临时 `grant`，四期接入应用白名单与抢断锁。
4. **用户会话服务与系统服务分离**：一期 `service` 封装即明确区分用户级与系统级服务，为二期 Windows Session Helper 与 macOS 桌面权限铺路。
