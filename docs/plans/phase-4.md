# 四期方案 · 远程 Computer Use（跨设备桌面级智能体操控）

> 返回总纲：[README.md](README.md)

四期目标是在二期（交互桌面助手 + 实时远控与强断）和三期（跨设备租约与截图回传）的基础上，打通 `agent-platform` 现有的 `builtin.computer-control` 电脑控制契约，让 Agent 在严格授权与人类实时可监看、可随时抢断的前提下，通过**无障碍语义树 + 高清视觉截图**混合感知操作远端设备 B 的桌面应用。

## 1. 对齐 `builtin.computer-control` 契约与核心守卫

- 复用三工具模型：`computer_list_apps`（`list_apps`，只读）、`computer_get_app_state`（`get_app_state`/`query`，无障碍树 + `elementIndex` + 可选截图）、`computer_act`（`batch`，单应用 1–20 步顺序动作）。
- 严格继承不可放宽的安全约束：
  - **仅限个人直接发起的主会话（`main_run_only`）**：严禁子任务、TEAM、Automation、Mailbox 或非用户指令调用；Run 消费非用户指令后余下轮次自动撤销权限；
  - **未知不重放**：超时或断连返回 `unknown`，须重新观察界面状态；
  - **统一截图限制**：原始 PNG 最多 32 MiB、`3840 × 2160` 像素，经票据流回传至 A 的 Chat 落盘并提供 `@chat/` 与 `visionRecognizeImage`。

## 2. 跨平台桌面驱动（复用二期 Interactive Session Helper）

| 平台 | 无障碍树读取 | 画面捕获 | 输入注入 | 前提与约束 |
| --- | --- | --- | --- | --- |
| **macOS** | `AXUIElement`（Accessibility API） | ScreenCaptureKit | Quartz `CGEvent` | GUI LaunchAgent + TCC「辅助功能」与「屏幕录制」授权 |
| **Windows** | Microsoft UI Automation（`IUIAutomation`） | DXGI Desktop Duplication | Win32 `SendInput` | 须在二期活跃用户会话 **Interactive Session Helper** 中执行（不可在 Session 0） |
| **Linux 桌面** | `AT-SPI2`（D-Bus） | X11 / Wayland ScreenCast Portal | XTest / Wayland RemoteDesktop Portal | 仅桌面会话可用；无头 Linux 服务器显式回报不可用 |

## 3. 与二期远控联动：边看边控 + 人工输入自动让权（Human Wins）

1. **实时监看**：Agent 取得设备 B 的 Computer Use 租约时，控制端可一键打开二期只读实况画面实时监看每一步操作。
2. **人工优先抢断**：租约期间只要检测到被控端本机键鼠输入，或远端用户点击「接管」，Session Helper 立即中止 `batch` 剩余步骤、释放按键并返回 `interrupted_by_user`。
3. **应用白名单与敏感窗口保护**：本机可配 `allowedApps` / `blockedApps`（默认屏蔽密码管理器、系统密钥串、安全设置、授权确认弹窗与支付敏感窗口），焦点漂移至非目标/敏感窗口时立即止损。
4. **双重授权与审计**：`remote.computerUse.enabled` 默认 `false`；Run 级独占租约且与人工远控互斥；主控侧高风险批次走 HITL 审批；完整记录应用、步数、截图摘要与中断原因审计日志（不记录敏感输入明文）。

## 4. 交付顺序
1. 四期-1：`/api/computer/*` 跨设备租约协议、`main_run_only` 路由与模拟驱动回归；
2. 四期-2：macOS / Windows / Linux 桌面驱动逐平台实机验收（控件树、截图识图、焦点止损、人工抢断与断线不重放）。
