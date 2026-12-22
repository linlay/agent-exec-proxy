# 三期方案 · 远程 Browser Use（跨设备浏览器自动化）

> 返回总纲：[README.md](README.md)

三期目标是让主控端 `agent-platform A` 上的 Agent，在选中远端设备 B 且获得授权后，复用 Platform 现有的 `browser_*`、`surface_*` 和 `awcp_*` 工具体系操作设备 B 上的浏览器（访问 B 所在内网、调试 B 上 `localhost` 服务）。

## 1. 复用现有契约

严格复用 `agent-platform/internal/browser` 的唯一状态所有权模型：
- `agent-platform A` 保持唯一状态所有者（Chat 会话、Run 租约、连接占用、显式接管与排空）。
- 协议直接沿用 `browser.ProtocolVersion = 1`，保留**相对毫秒超时 `TimeoutMS`**（不跨机比较时钟），严格区分 `NotStarted` / `Complete` / `Unknown`，不自动重放未知写入。
- **绝不在网络或 Link 上暴露原始 CDP 端口**，只接受结构化 `browser.Request` 与已验证的 `surfaceId` / `generation`。

## 2. 远端独立 Headless Worker

`remote.browser.enabled` 要求配置 `headlessDir`。启动前校验 `manifest.json` 中的协议、入口、自带 Node 可执行文件和清单中的每个 SHA-256。按 Chat 隔离会话，同一会话的并发创建只允许一次。租约排空前不交给下一个 Run。

## 3. 控制面与票据数据面协作

- **控制面（`/link/v1`）**：`/api/browser/describe`、`/api/browser/open`、`/api/browser/execute`、`/api/browser/cancel`、`/api/browser/end-lease`、`/api/browser/close-session`，会话在 Link 断开、超时和本地踢出时关闭。
- **票据数据面（复用二期）**：
  - **视口/整页截图**：沿用 PNG 最多 32 MiB、`8,294,400` 像素（`3840 × 2160`）上限，经票据流回传并落盘至 A 的当前 Chat，支持 Set-of-Mark 元素标注（`annotateElements: true`）；
  - **网页上传**：仅将 A 当前 Chat 授权文件副本经票据流投递到 B 的隔离临时目录，动作结束立即销毁，不读取 B 任意磁盘文件；
  - **网页下载**：有界捕获窗口校验大小与 SHA-256 后回传持久化到 A 的 Chat；
  - **AWCP 与凭据**：原生 AWCP 绑定当前租约与页面代次；A 的密码保险库不跨机同步，登录优先由用户经二期远控画面亲自完成。
