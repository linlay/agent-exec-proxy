# 三期方案 · 远程 Browser Use（跨设备浏览器自动化）

> 返回总纲：[README.md](README.md)

三期目标是让主控端 `agent-platform A` 上的 Agent，在选中远端设备 B 且获得授权后，复用 Platform 现有的 `browser_*`、`surface_*` 和 `awcp_*` 工具体系操作设备 B 上的浏览器（访问 B 所在内网、调试 B 上 `localhost` 服务、或在用户明确授权下操作 B 的受控 Chrome 标签）。

## 1. 复用现有契约

严格复用 `agent-platform/internal/browser` 的唯一状态所有权模型：
- `agent-platform A` 保持唯一状态所有者（Chat 会话、Run 租约、连接占用、显式接管与排空）。
- 协议直接沿用 `browser.ProtocolVersion = 1`，保留**相对毫秒超时 `TimeoutMS`**（不跨机比较时钟），严格区分 `NotStarted` / `Complete` / `Unknown`，不自动重放未知写入。
- **绝不在网络或 Link 上暴露原始 CDP 端口**，只接受结构化 `browser.Request` 与已验证的 `surfaceId` / `generation`。

## 2. 两种远端浏览器后端

1. **远端独立 Headless Worker（首选，Linux / macOS / Windows 通用）**：
   - `agent-exec-proxy` 保持核心轻量，按需安装经 SHA-256 完整清单校验的独立 `browser-worker` 包（与 `agent-platform` `release-headless` 同源，含锁定 Playwright、Chromium 与自带 Node）。
   - 每 Chat 独立运行期 `BrowserContext`，跨 Chat 隔离，释放或退出即清理进程与临时副本。
2. **远端本机受控 Chrome（桌面端按需授权）**：
   - 由设备 B 本机用户通过配套受控扩展显式批准可操作标签页；
   - 支持设备 B 本地一键停止与主控端 `/api/browser/takeover`（携带 `expectedLeaseId`），均须等待实际排空（`drained: true`）才释放连接，且绝不关闭用户原浏览器窗口。

## 3. 控制面与票据数据面协作

- **控制面（`/link/v1`）**：`/api/browser/describe`、`/api/browser/open`、`/api/browser/execute`、`/api/browser/cancel`、`/api/browser/end-lease`、`/api/browser/close-session`，绑定当前 Link `bindingId`；断线保留占用等待显式排空回收（`ErrSessionCleanupRequired`）。
- **票据数据面（复用二期）**：
  - **视口/整页截图**：沿用 PNG 最多 32 MiB、`8,294,400` 像素（`3840 × 2160`）上限，经票据流回传并落盘至 A 的当前 Chat，支持 Set-of-Mark 元素标注（`annotateElements: true`）；
  - **网页上传**：仅将 A 当前 Chat 授权文件副本经票据流投递到 B 的隔离临时目录，动作结束立即销毁，不读取 B 任意磁盘文件；
  - **网页下载**：有界捕获窗口校验大小与 SHA-256 后回传持久化到 A 的 Chat；
  - **AWCP 与凭据**：原生 AWCP 绑定当前租约与页面代次；A 的密码保险库不跨机同步，登录优先由用户经二期远控画面亲自完成。

## 4. 交付顺序
1. 三期-1：远端独立 Headless Worker 托管、`/api/browser/*` 链路与票据截图/上传/下载闭环；
2. 三期-2：远端受控 Chrome 扩展桥、标签授权与人工实时接管排空联调。
