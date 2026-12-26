import { createRoot } from "react-dom/client"
import { useState, useEffect, useRef, useCallback } from "react"
import { Call, Events } from "/wails/runtime.js"
import {
  LayoutGrid,
  Folder,
  FolderOpen,
  MonitorSmartphone,
  ShieldCheck,
  History,
  Settings,
  UserRound,
  ChevronRight,
  ArrowRight,
  Check,
  RefreshCw,
  Globe2,
  Monitor,
  Laptop,
  Power,
  Pause,
  Play,
  LogOut,
  Plus,
  Trash2,
  Clock,
  SquareTerminal,
  FileText,
  FilePenLine,
  FilePlus2,
  Search,
  Download,
  Upload,
  Activity,
  Radio,
  LockKeyhole,
  Unplug,
  ArrowLeftRight,
  TriangleAlert,
  LoaderCircle,
  X,
  Info,
  PencilLine,
} from "lucide-react"
import "./style.css"

const call = (name, ...args) => Call.ByName("main.Panel." + name, ...args)
const pages = {
  home: ["概览", LayoutGrid],
  workspace: ["工作区", Folder],
  devices: ["主控设备", MonitorSmartphone],
  access: ["访问权限", ShieldCheck],
  remote: ["文件传输", ArrowLeftRight],
  activity: ["活动记录", History],
  settings: ["设置", Settings],
}
const access = [
  ["read", "读取文件", "查看工作区内的文本文件。", FileText],
  ["search", "搜索文件", "按文件名或内容搜索。", Search],
  ["write", "写入文件", "新建文件或覆盖已有文件。", FilePlus2],
  ["edit", "编辑文件", "精确替换已读取的文件内容。", FilePenLine],
]
const remote = [
  ["upload", "接收文件", "允许主控设备上传文件。", Download],
  ["download", "发送文件", "允许主控设备下载文件。", Upload],
]
const modes = {
  view_only: "仅查看屏幕",
  control: "控制桌面",
  upload: "接收文件",
  download: "发送文件",
  both: "双向传输",
  pty: "远程终端",
  headless: "浏览器",
}
const eventNames = {
  device_allow: "授权设备",
  device_revoke: "撤销设备",
  folder_add: "添加工作区",
  folder_remove: "移除工作区",
  scope_restrict: "限制访问范围",
  device_rename: "更新设备名称",
  grant_add: "添加限时授权",
  grant_revoke: "撤销限时授权",
  session_start: "开始会话",
  session_end: "结束会话",
  authorize: "授权检查",
  brand_change: "更新品牌显示",
}
const outcomes = {
  saved: "已保存",
  added: "已添加",
  revoked: "已撤销",
  started: "已开始",
  denied: "已拒绝",
  rejected: "已拒绝",
  grant_approved: "已授权",
  user_approved: "已同意",
  policy_allow: "已允许",
  timeout: "已超时",
  error: "失败",
  success: "成功",
  ok: "成功",
}
const friendly = (e) => String(e?.message || e).replace(/^Error: /, "")
const fmt = (stamp) =>
  new Date(stamp).toLocaleString("zh-CN", {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    hour12: false,
  })
function LinkArt({ online }) {
  return (
    <svg className="art" viewBox="0 0 350 218" fill="none" aria-hidden="true">
      <defs>
        <linearGradient id="screen" x2="1" y2="1">
          <stop stopColor="#85bdff" />
          <stop offset="1" stopColor="#2961e2" />
        </linearGradient>
        <linearGradient id="frame" x1="0" y1="0" x2="0" y2="1">
          <stop stopColor="#fff" />
          <stop offset="1" stopColor="#d7e5fc" />
        </linearGradient>
        <linearGradient id="base" x1="0" y1="0" x2="1" y2=".2">
          <stop stopColor="#adc8f6" />
          <stop offset="1" stopColor="#f9fbff" />
        </linearGradient>
        <pattern id="dots" width="13" height="13" patternUnits="userSpaceOnUse">
          <circle cx="3" cy="3" r="1" fill="#5683d4" opacity=".17" />
        </pattern>
        <filter id="shadow" x="-.5" y="-.6" width="2" height="2.4">
          <feGaussianBlur stdDeviation="7" />
        </filter>
      </defs>
      <path fill="url(#dots)" d="M44 16h298v186H44z" />
      <g stroke="#7eaceb" opacity=".4">
        <ellipse
          cx="188"
          cy="111"
          rx="158"
          ry="55"
          transform="rotate(-23 188 111)"
        />
        <ellipse
          cx="188"
          cy="111"
          rx="170"
          ry="67"
          transform="rotate(-23 188 111)"
          strokeDasharray="3 7"
        />
      </g>
      <path
        d="M74 86C76 29 155 26 179 69Q190 89 216 84M280 111C292 165 225 179 177 152"
        stroke="#719ef5"
        strokeWidth="2"
        strokeDasharray="4 6"
      />
      <g fill="#76acfb">
        <path d="M46 46l3 9 9 3-9 3-3 9-3-9-9-3 9-3zM288 149l3 7 7 3-7 2-3 8-3-8-7-2 7-3z" />
        <circle cx="182" cy="37" r="3" />
        <circle cx="65" cy="182" r="3" />
      </g>
      <ellipse
        cx="255"
        cy="122"
        rx="61"
        ry="10"
        fill="#326dce"
        opacity=".22"
        filter="url(#shadow)"
      />
      <g transform="matrix(.96 .18 0 1 207 27)">
        <path
          d="M44 65v14l-15 5v3h55v-3l-16-5V65"
          fill="#b3cef2"
          stroke="#88aae1"
        />
        <rect x="3" width="110" height="73" rx="9" fill="#759be1" />
        <rect
          width="110"
          height="72"
          rx="9"
          fill="url(#frame)"
          stroke="#a9c9f7"
        />
        <rect x="6" y="6" width="98" height="55" rx="5" fill="#cfe2ff" />
        <path
          d="M6 50Q37 34 66 45T104 38V56Q104 61 99 61H11Q6 61 6 56Z"
          fill="#99c1f9"
        />
        <path
          d="M7 52Q35 71 70 37Q87 21 104 19V56Q104 61 99 61H11Q6 61 6 56Z"
          fill="url(#screen)"
          opacity=".65"
        />
        <circle cx="55" cy="66" r="1.8" fill="#6998e6" />
      </g>
      <ellipse
        cx="128"
        cy="175"
        rx="78"
        ry="13"
        fill="#3d73cd"
        opacity=".23"
        filter="url(#shadow)"
      />
      <g transform="matrix(.99 -.21 0 1 47 102)">
        <rect width="123" height="80" rx="10" fill="#638ed4" />
        <rect
          x="4"
          y="1"
          width="122"
          height="80"
          rx="9"
          fill="url(#frame)"
          stroke="#91b7ed"
        />
        <rect x="10" y="7" width="110" height="67" rx="5" fill="url(#screen)" />
        <path d="M13 12H117L45 72H12Z" fill="#fff" opacity=".08" />
        <path
          d="M48 30l12 10-12 10m20 0h16"
          stroke="#fff"
          strokeWidth="5"
          strokeLinecap="round"
          strokeLinejoin="round"
        />
        <path
          d="M1 80v5l33 19q3 2 9 2h116l3-6-39-20"
          fill="#83a9df"
          stroke="#6f96d8"
        />
        <path
          d="M1 80l34 20q4 2 10 2h113q7 0 1-4l-33-18Z"
          fill="url(#base)"
          stroke="#90b4eb"
        />
        <path d="M22 83l16 9h93l-15-9z" fill="#99b7e8" />
        <path d="M66 94l9 5h30l-10-5Z" fill="#f7faff" />
      </g>
      <circle
        cx="186"
        cy="106"
        r="22"
        fill={online ? "#169575" : "#2663eb"}
        stroke="white"
        strokeWidth="4"
      />
      <path
        d="M176 102h18l-5-5m7 13h-18l5 5"
        stroke="#fff"
        strokeWidth="2.4"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
    </svg>
  )
}
function Button({ icon: I, children, kind = "", ...props }) {
  return (
    <button className={"btn " + kind} {...props}>
      {I && <I size={16} />}
      {children}
    </button>
  )
}
function Row({ icon: I, title, detail, children, onClick, tint = "", badge }) {
  const Tag = onClick ? "button" : "div"
  return (
    <Tag className="row" onClick={onClick}>
      {I && (
        <span className={"ico " + tint}>
          <I size={20} />
        </span>
      )}
      <span className="rowtext">
        <strong>
          {title} {badge}
        </strong>
        {detail && (
          <small title={typeof detail === "string" ? detail : ""}>
            {detail}
          </small>
        )}
      </span>
      {children}
      {onClick && <ChevronRight size={17} color="var(--muted)" />}
    </Tag>
  )
}
function Toggle({ checked, onChange, label, disabled }) {
  return (
    <button
      type="button"
      className={"toggle " + (checked ? "on" : "")}
      role="switch"
      aria-label={label}
      aria-checked={checked}
      disabled={disabled}
      onClick={() => onChange(!checked)}
    >
      <span />
    </button>
  )
}
function Note({ children, warn = false }) {
  const I = warn ? TriangleAlert : Info
  return (
    <div className={"note " + (warn ? "warn" : "")}>
      <I size={16} />
      <span>{children}</span>
    </div>
  )
}
const osName = { darwin: "macOS", linux: "Linux", windows: "Windows" }
function App() {
  const [s, set] = useState(null),
    [page, go] = useState("home"),
    [error, fail] = useState(""),
    [busy, wait] = useState(""),
    [modal, dialog] = useState(null),
    [devices, rows] = useState(null),
    [log, logs] = useState([]),
    [toast, say] = useState("")
  const [mode, scope] = useState(""),
    [device, target] = useState(""),
    [ttl, minutes] = useState(60),
    [name, rename] = useState("")
  const serial = useRef(0)
  const refresh = useCallback(async () => {
    const id = ++serial.current
    try {
      const value = await call("State")
      if (id === serial.current) set(value)
    } catch (e) {
      fail(friendly(e))
    }
  }, [])
  async function act(key, args = [], msg = "") {
    fail("")
    wait(key)
    try {
      const val = await call(key, ...args)
      if (msg) say(msg)
      if (key === "Directory") rows(val || [])
      if (key === "Logout" || key === "ApplyEnvironment" || key === "Login")
        rows(null)
      return val
    } catch (e) {
      fail(friendly(e))
    } finally {
      wait("")
      await refresh()
    }
  }
  useEffect(() => {
    refresh()
    const t = setInterval(refresh, 2400)
    const off = Events.On("navigate", (e) => {
      go(Array.isArray(e.data) ? e.data[0] : e.data)
      refresh()
    })
    return () => {
      clearInterval(t)
      off?.()
    }
  }, [refresh])
  useEffect(() => {
    if (!toast) return
    const t = setTimeout(() => say(""), 2600)
    return () => clearTimeout(t)
  }, [toast])
  useEffect(() => {
    if (!modal) return
    const escape = (e) => {
      if (e.key === "Escape") dialog(null)
    }
    window.addEventListener("keydown", escape)
    return () => window.removeEventListener("keydown", escape)
  }, [modal])
  const loadActivity = () =>
    call("Activity")
      .then((v) => {
        const list = [
          ...(v.events || []).map((e) => ({
            time: Date.parse(e.timestamp),
            event:
              eventNames[e.event] ||
              [...access, ...remote].find(
                (t) => "permission_" + t[0] === e.event,
              )?.[1] ||
              e.event,
            detail: e.deviceId ? "设备 " + e.deviceId : "本机",
            outcome: outcomes[e.outcome] || e.outcome,
          })),
          ...(v.tools || []).map((v) => ({
            time: v.startedAtUnix * 1000,
            event: v.tool,
            detail: v.durationMs + " ms",
            outcome: outcomes[v.status] || v.status,
          })),
        ]
        logs(list.sort((a, b) => b.time - a.time))
      })
      .catch((e) => fail(friendly(e)))
  useEffect(() => {
    if (page === "activity") loadActivity()
  }, [page])
  if (!s)
    return (
      <div className="loading">
        {error ? (
          <>
            <TriangleAlert size={32} />
            <h2>配置暂时不可用</h2>
            <p>{error}</p>
            <Button
              onClick={() => {
                fail("")
                refresh()
              }}
            >
              重新加载
            </Button>
          </>
        ) : (
          <LoaderCircle className="spin" />
        )}
      </div>
    )
  const allowed = s.allowed || [],
    sessions = s.sessions || [],
    grants = s.grants || []
  const signed = !!s.auth.subject,
    online = s.online,
    active = s.running,
    brand = s.brand || "执行控制器",
    embedded = s.authMode === "cookie-exchange",
    waiting = busy === "Login" || s.login
  const user = s.auth.name || s.auth.email || s.auth.subject || "未登录"
  const disabled = !!busy || s.external || active
  const folders = s.folders || [],
    empty = !folders.length,
    expired =
      s.auth.status === "temporarily_unavailable" && !s.auth.hasRefreshToken,
    first = !signed || expired,
    unpaired = allowed.length === 0
  const tip = s.external
    ? "由其他进程托管"
    : waiting
      ? "等待验证"
      : online
        ? "已连接"
        : active
          ? "连接中"
          : signed
            ? "已暂停"
            : "未连接"
  const ask = (title, text, action, ok = "确认", danger = false) =>
    dialog({ title, text, action, ok, danger })
  const grantOptions = Object.keys(modes).filter((m) =>
    m === "both"
      ? s.tools.upload && s.tools.download
      : m !== "pty" &&
        m !== "headless" &&
        s.tools[m === "view_only" ? "view" : m],
  )
  function toggle(item) {
    const [key, label, description] = item
    const change = (on) =>
      act("Permission", [key, on], on ? "已开启" + label : "已关闭" + label)
    return (
      <Row key={key} icon={item[3]} title={label} detail={description}>
        <Toggle
          disabled={disabled}
          label={label}
          checked={!!s.tools[key]}
          onChange={(on) =>
            on && key !== "read"
              ? ask(
                  "允许" + label + "？",
                  description + " 此设置适用于所有已授权主控设备。",
                  () => change(true),
                  "确认开启",
                )
              : change(on)
          }
        />
      </Row>
    )
  }
  const logout = () =>
    ask(
      "退出当前账号？",
      "将清除本机的登录凭据。已保存的工作区和授权设置会保留。",
      () => act("Logout", [], "已退出登录"),
      "退出登录",
      true,
    )
  const login = () => act("Login")
  const start = () => act("Start")
  const stop = () => act("Stop", [], "代理已暂停")
  const control = s.external ? null : waiting ? (
    <Button kind="white" onClick={() => call("CancelLogin")}>
      取消登录
    </Button>
  ) : active ? (
    <Button kind="white" icon={Pause} onClick={stop}>
      暂停代理
    </Button>
  ) : first ? (
    <Button kind="primary" disabled={!!busy} onClick={login}>
      登录 {brand}
      <ArrowRight size={16} />
    </Button>
  ) : empty ? (
    <Button kind="primary" icon={Plus} onClick={() => go("workspace")}>
      添加工作区
    </Button>
  ) : unpaired ? (
    <Button kind="primary" onClick={() => go("devices")}>
      选择主控设备
      <ArrowRight size={16} />
    </Button>
  ) : (
    <Button kind="primary" icon={Play} disabled={!!busy} onClick={start}>
      启动代理
    </Button>
  )
  const title = s.external
    ? "代理已在其他进程运行"
    : waiting
      ? (embedded ? "请在登录窗口完成验证" : "请在浏览器完成登录")
      : online
        ? "这台设备已连接"
        : active
          ? "正在连接设备网关"
          : expired
            ? "登录已过期"
            : first
              ? "连接你的设备"
              : empty
                ? "选择要共享的文件夹"
                : unpaired
                  ? "选择信任的主控设备"
                  : "准备好连接了"
  const desc = s.external
    ? "请先停止其他实例，再通过这里管理代理。"
    : waiting
      ? s.prompt
        ? "在浏览器输入验证码 " + s.prompt
        : "登录完成后会自动返回此窗口。"
      : online
        ? "已授权的设备可以按设置的权限访问工作区。"
        : active
          ? "正在注册本机，网络恢复后会自动重连。"
          : expired
            ? "请重新登录后再连接设备。"
            : first
              ? "登录后，可授权信任的设备访问指定文件夹。"
              : empty
                ? "可以添加多个文件夹。智能体只能操作这些目录内的文件。"
                : unpaired
                  ? "使用同一账号登录其他设备，再选择允许访问本机的主控设备。"
                  : "确认工作区与访问权限后，启动代理即可接受远程请求。"
  const selectEnv = async (builtin) => {
    const v = await act("SelectEnvironment", [builtin])
    if (!v) return
    ask(
      "确认使用此环境？",
      <div>
        请核对来源和服务地址。切换服务后需重新登录、授权设备并设置权限。
        <pre>
          {v.brand || "执行控制器"}
          {"\n"}网关　{v.gatewayUrl}
          {"\n"}方式　{v.auth.authMode === "cookie-exchange" ? "内嵌网页登录" : "OIDC"}
          {"\n"}登录　{v.auth.issuer || v.auth.browserOrigin}
          {"\n"}授权　{v.auth.loginUrl || v.auth.authorizeUrl || v.auth.deviceAuthorizeUrl}
          {"\n"}换票　{v.auth.tokenUrl}
          {"\n"}用户　{v.auth.userInfoUrl}
          {v.auth.authMode === "cookie-exchange" ? (
            <>
              {"\n"}会话　{v.auth.browserSessionUrl}
              {"\n"}回调　{v.auth.loginCompletionUrl}
              {"\n"}续期　{v.auth.tokenRefreshUrl}
              {"\n"}退出　{v.auth.logoutUrl}
            </>
          ) : (
            <>
              {"\n"}验签　{v.auth.jwksUrl || v.auth.wellKnownUrl}
              {"\n"}撤销　{v.auth.revocationUrl || "未配置"}
            </>
          )}
        </pre>
      </div>,
      () => act("ApplyEnvironment", [], "环境已更新"),
      "应用环境",
    )
  }
  const passive =
    page !== "home" && page !== "activity" && (active || s.external)
  const onDevice = s.os === "darwin" ? "Mac" : osName[s.os]
  function nav(id) {
    const [label, I] = pages[id]
    return (
      <button
        key={id}
        className={"nav " + (page === id ? "selected" : "")}
        aria-current={page === id ? "page" : undefined}
        onClick={() => {
          go(id)
          fail("")
        }}
      >
        <I size={16} />
        {label}
        {id === "devices" && allowed.length > 0 && <em>{allowed.length}</em>}
      </button>
    )
  }
  const names = Object.fromEntries(
    (devices || []).map((d) => [
      d.deviceId,
      d.deviceAlias || d.deviceName || d.deviceId,
    ]),
  )
  const home = (
    <>
      <section className="hero">
        <LinkArt online={online} />
        <div className="copy">
          <h2>{title}</h2>
          <p>{desc}</p>
          {control}
        </div>
      </section>
      <h3>本机配置</h3>
      <div className="box">
        <Row
          icon={Folder}
          tint="blue"
          title="工作区"
          detail={
            folders.map((x) => x.root.split(/[\\/]/).pop()).join("、") ||
            "添加允许智能体访问的文件夹"
          }
          onClick={() => go("workspace")}
        >
          <span className="value">{folders.length} 个文件夹</span>
        </Row>
        <Row
          icon={MonitorSmartphone}
          tint="sky"
          title="主控设备"
          detail="可以访问这台电脑的设备"
          onClick={() => go("devices")}
        >
          <span className="value">{allowed.length} 台已授权</span>
        </Row>
        <Row
          icon={ShieldCheck}
          tint="green"
          title="访问权限"
          detail="设置所有工作区的文件操作权限"
          onClick={() => go("access")}
        >
          <span className="value">
            {access.filter((v) => s.tools[v[0]]).length === 1 && s.tools.read
              ? "仅读取"
              : access.filter((v) => s.tools[v[0]]).length + " 项已开启"}
          </span>
        </Row>
      </div>
      <div className="foot">
        <Laptop size={15} />
        <span>{s.device}</span>
        <i /> {onDevice} ·{" "}
        {s.arch === "arm64" ? "ARM64" : s.os === "darwin" ? "Intel" : "x64"}{" "}
        {s.deviceId && " · ID " + s.deviceId}
      </div>
    </>
  )
  const workspace = (
    <>
      <p>已授权的智能体可以同时访问下列所有目录。未添加的目录不会共享。</p>
      <div className="bar">
        <h3>共享文件夹 · {folders.length}</h3>
        <Button
          kind="primary"
          icon={Plus}
          disabled={disabled || s.scopeConflict}
          onClick={() =>
            ask(
              "添加工作区？",
              "你选择的文件夹及其子目录将对所有已授权设备开放，并使用当前访问权限。",
              () => act("AddFolder"),
              "选择文件夹",
            )
          }
        >
          添加文件夹
        </Button>
      </div>
      <div className="box">
        {empty ? (
          <div className="empty">
            <FolderOpen size={36} />
            <strong>尚未共享任何文件夹</strong>
            <small>添加一个或多个项目目录，再启动代理。</small>
          </div>
        ) : (
          folders.map((f) => (
            <Row
              key={f.root}
              icon={Folder}
              tint="blue"
              title={f.root.split(/[\\/]/).pop()}
              detail={
                <>
                  <span className="localpath">{f.root}</span>
                  <code className="mount">
                    @workspace{f.name ? "/" + f.name : ""}
                  </code>
                </>
              }
            >
              <Button
                kind="danger"
                icon={Trash2}
                disabled={disabled}
                onClick={() =>
                  ask(
                    "停止共享此文件夹？",
                    f.root +
                      " 将从工作区移除，本地文件将保留。" +
                      (folders.length === 1
                        ? "移除最后一个目录会同时清空主控设备列表和文件权限。"
                        : ""),
                    () => act("RemoveFolder", [f.name, f.root], "已停止共享"),
                    "移除",
                    true,
                  )
                }
              >
                移除
              </Button>
            </Row>
          ))
        )}
      </div>
      <h3>统一权限</h3>
      <div className="box">
        <Row
          title="文件访问权限"
          icon={ShieldCheck}
          onClick={() => go("access")}
        >
          <span className="value">
            {access
              .filter((v) => s.tools[v[0]])
              .map((v) => v[1])
              .join("、") || "全部关闭"}
          </span>
        </Row>
        <Row
          title="文件传输"
          icon={ArrowLeftRight}
          onClick={() => go("remote")}
        >
          <span className="value">
            {s.tools.upload || s.tools.download ? "已配置" : "关闭"}
          </span>
        </Row>
      </div>
      <Note>
        对端使用 @workspace
        下的路径访问文件。不会开放父目录，也不允许通过链接访问其他位置。
      </Note>
    </>
  )
  const devicePage = (
    <>
      <p>已授权设备按统一权限访问所有工作区，包括以后添加的目录。</p>
      <div className="bar">
        <h3>已授权设备 · {allowed.length}</h3>
        <Button
          icon={busy === "Directory" ? LoaderCircle : RefreshCw}
          disabled={!signed || disabled}
          onClick={() => act("Directory")}
        >
          {devices ? "刷新列表" : "查找设备"}
        </Button>
      </div>
      <div className="box">
        {allowed.length === 0 ? (
          <div className="empty">
            <MonitorSmartphone size={32} />
            <strong>尚未授权设备</strong>
            <small>
              {signed
                ? "点击「查找设备」获取同账号的设备列表。"
                : "先登录账号，再查找主控设备。"}
            </small>
            {!signed && <Button onClick={() => go("home")}>前往登录</Button>}
          </div>
        ) : (
          allowed.map((id) => (
            <Row
              key={id}
              icon={Monitor}
              tint="green"
              title={names[id] || "主控设备"}
              detail={"ID " + id}
            >
              <Button
                kind="danger"
                disabled={disabled}
                onClick={() =>
                  ask(
                    "撤销设备授权？",
                    "设备 " + id + " 将无法再访问本机，相关限时授权也会移除。",
                    () => act("Authorize", [id, false]),
                    "撤销授权",
                    true,
                  )
                }
              >
                撤销授权
              </Button>
            </Row>
          ))
        )}
      </div>
      {devices && (
        <>
          <h3>可授权设备</h3>
          <div className="box">
            {devices
              .filter((d) => !allowed.includes(d.deviceId))
              .map((d) => (
                <Row
                  key={d.deviceId}
                  icon={Monitor}
                  title={names[d.deviceId]}
                  detail={
                    "ID " +
                    d.deviceId +
                    " · " +
                    (d.status === "online" ? "在线" : "离线")
                  }
                >
                  <Button
                    disabled={disabled}
                    icon={Plus}
                    onClick={() =>
                      ask(
                        "允许访问此工作区？",
                        names[d.deviceId] +
                          "（" +
                          d.deviceId +
                          "）将按当前权限访问全部 " +
                          folders.length +
                          " 个工作区，包括之后添加的目录。",
                        () =>
                          act("Authorize", [d.deviceId, true], "设备已授权"),
                        "授权设备",
                      )
                    }
                  >
                    授权
                  </Button>
                </Row>
              ))}
            {!devices.some((d) => !allowed.includes(d.deviceId)) && (
              <p className="padded">
                没有其他可授权设备。请确认主控端已登录并连接同一网关。
              </p>
            )}
          </div>
        </>
      )}
    </>
  )
  const accessPage = (
    <>
      <p>所有工作区共用以下权限。权限变更会应用到每台已授权设备。</p>
      <div className="box">{access.map(toggle)}</div>
      <Note>
        为限制访问范围，面板不开放整机控制或终端。内容搜索和文件传输独立于读取权限。
      </Note>
    </>
  )
  const remotePage = (
    <>
      <p>
        文件只能在已添加的工作区内传输。开启方向后，再为指定设备添加限时授权。
      </p>
      {!s.explicitGrant && (
        <Note warn>
          当前配置未要求限时授权。开启远程能力后，已授权设备即可使用。
        </Note>
      )}
      <div className="box">{remote.map(toggle)}</div>
      <Note>上传或下载能传输完整文件，独立于文本读写权限。</Note>
      <h3>限时授权</h3>
      <div className="box">
        {grants.map((g) => (
          <Row
            key={g.id}
            icon={Clock}
            title={modes[g.mode] || g.kind}
            detail={
              "设备 " +
              g.deviceId +
              " · " +
              fmt(g.expiresAtUnix * 1000) +
              " 到期"
            }
          >
            <Button disabled={disabled} onClick={() => act("Revoke", [g.id])}>
              撤销
            </Button>
          </Row>
        ))}
        {allowed.length > 0 && grantOptions.length > 0 ? (
          <div className="grant">
            <select
              aria-label="主控设备"
              value={device}
              onChange={(e) => target(e.target.value)}
            >
              <option value="">选择设备</option>
              {allowed.map((id) => (
                <option key={id} value={id}>
                  {names[id] || id}
                </option>
              ))}
            </select>
            <select
              aria-label="授权范围"
              value={mode}
              onChange={(e) => scope(e.target.value)}
            >
              <option value="">选择范围</option>
              {grantOptions.map((k) => (
                <option key={k} value={k}>
                  {modes[k]}
                </option>
              ))}
            </select>
            <select
              aria-label="授权期限"
              value={ttl}
              onChange={(e) => minutes(+e.target.value)}
            >
              {[15, 30, 60, 240, 1440].map((n) => (
                <option key={n} value={n}>
                  {n >= 60 ? n / 60 + " 小时" : n + " 分钟"}
                </option>
              ))}
            </select>
            <Button
              disabled={
                disabled ||
                !grantOptions.includes(mode) ||
                !allowed.includes(device)
              }
              onClick={() =>
                ask(
                  "确认添加限时授权？",
                  "允许设备 " +
                    device +
                    " 在 " +
                    ttl +
                    " 分钟内使用「" +
                    modes[mode] +
                    "」。",
                  () => act("Grant", [device, mode, ttl]),
                  "添加授权",
                )
              }
            >
              添加授权
            </Button>
          </div>
        ) : (
          <p className="padded">
            授权主控设备并开启对应的传输权限后，可以添加限时授权。
          </p>
        )}
      </div>
    </>
  )
  const activityPage = (
    <>
      <div className="bar">
        <h3>活跃会话 · {sessions.length}</h3>
        <Button
          icon={Unplug}
          kind="danger"
          disabled={!sessions.length}
          onClick={() =>
            ask(
              "断开全部会话？",
              "立即结束当前所有远程会话。",
              () => act("Kick"),
              "全部断开",
              true,
            )
          }
        >
          全部断开
        </Button>
      </div>
      <div className="box">
        {sessions.map((v) => (
          <Row
            key={v.sessionId}
            icon={Radio}
            title={modes[v.mode] || v.kind}
            detail={
              "主控设备 " + v.deviceId + " · " + fmt(v.startedAtUnix * 1000)
            }
          />
        ))}
        {!sessions.length && (
          <Row icon={ShieldCheck} title="当前没有远程会话" />
        )}
      </div>
      <div className="bar">
        <h3>最近活动</h3>
        <Button icon={RefreshCw} onClick={loadActivity}>
          刷新
        </Button>
      </div>
      <div className="box">
        {log.length ? (
          log.map((v, i) => (
            <div key={i} className="record">
              <span>{fmt(v.time)}</span>
              <strong>{v.event}</strong>
              <span>{v.detail}</span>
              <span>{v.outcome}</span>
            </div>
          ))
        ) : (
          <div className="empty">
            <History size={30} />
            <strong>还没有活动记录</strong>
            <small>访问授权、会话与本次运行的工具活动将显示在这里。</small>
          </div>
        )}
      </div>
    </>
  )
  const settings = (
    <>
      <h3>账号与本机</h3>
      <div className="box">
        <Row
          icon={UserRound}
          title={user}
          detail={signed ? s.auth.email || s.auth.subject : brand}
        >
          {signed ? (
            <Button
              disabled={disabled}
              kind="danger"
              icon={LogOut}
              onClick={logout}
            >
              退出登录
            </Button>
          ) : (
            <Button disabled={disabled} onClick={() => go("home")}>
              前往登录
            </Button>
          )}
        </Row>
        <Row icon={Laptop} title="本机名称" detail={s.device}>
          <Button
            icon={PencilLine}
            disabled={disabled}
            onClick={() => {
              rename(s.device)
              dialog({ edit: true, title: "编辑本机名称", ok: "保存" })
            }}
          >
            编辑
          </Button>
        </Row>
        <Row
          icon={Power}
          title="登录系统时打开"
          detail="只启动管理面板，远程访问仍需手动开启。"
        >
          <Toggle
            checked={s.autoLaunch}
            label="登录系统时打开"
            disabled={!!busy}
            onChange={(v) => act("SetAutoLaunch", [v])}
          />
        </Row>
      </div>
      <h3>环境</h3>
      <div className="box">
        <Row icon={Globe2} title={brand} detail={(embedded ? "内嵌网页登录" : "OIDC 登录") + " · " + s.issuer}>
          <Button
            disabled={disabled}
            icon={Download}
            onClick={() => selectEnv(false)}
          >
            导入环境包
          </Button>
        </Row>
        <Row icon={ArrowLeftRight} title="设备网关" detail={s.gateway}>
          <Button disabled={disabled} onClick={() => selectEnv(true)}>
            恢复内置环境
          </Button>
        </Row>
      </div>
      <Note>
        支持导入执行控制器的 ZIP 或 JSON 环境文件。切换网关或登录服务前请先退出账号。
      </Note>
      <h3>关于</h3>
      <div className="box">
        <Row
          icon={SquareTerminal}
          title={s.brand ? s.brand + " 执行控制器" : "执行控制器"}
          detail={osName[s.os] + " · " + s.arch}
        >
          <code>v{s.version}</code>
        </Row>
      </div>
    </>
  )
  const content = {
    home,
    workspace,
    devices: devicePage,
    access: accessPage,
    remote: remotePage,
    activity: activityPage,
    settings,
  }
  return (
    <div className={"layout " + s.os}>
      <aside>
        <div className="logo">
          <span>
            <SquareTerminal size={19} />
          </span>
          执行控制器
        </div>
        <nav>{Object.keys(pages).slice(0, 6).map(nav)}</nav>
        <div className="spacer" />
        {nav("settings")}
        <button
          className="user"
          onClick={() => go(signed ? "settings" : "home")}
        >
          <span className="avatar">
            {signed ? user.slice(0, 1).toUpperCase() : <UserRound size={19} />}
          </span>
          <div>
            <strong>{user}</strong>
            <small>{brand}</small>
          </div>
          <ChevronRight size={15} />
        </button>
      </aside>
      <main>
        <header>
          <h1>{pages[page]?.[0]}</h1>
          <div
            className={
              "pill " + (online ? "ok" : active || waiting ? "pending" : "")
            }
          >
            <b />
            {tip}
          </div>
        </header>
        <div className="scroll" key={page}>
          {error && (
            <div className="warning">
              {error}
              <button aria-label="关闭提示" onClick={() => fail("")}>
                <X size={16} />
              </button>
            </div>
          )}
          {s.scopeConflict && (
            <div className="paused">
              <TriangleAlert size={16} />
              <span>已有配置包含工作区外的能力，无法从面板启动。</span>
              <Button
                disabled={disabled}
                onClick={() =>
                  ask(
                    "限制为工作区访问？",
                    "将关闭命令执行、桌面、SSH、浏览器、设备状态及文件传输。",
                    () => act("RestrictToFolders"),
                    "关闭并继续",
                  )
                }
              >
                仅限工作区
              </Button>
            </div>
          )}
          {s.notice && <Note warn>{s.notice}</Note>}
          {passive && (
            <div className="paused">
              <LockKeyhole size={15} />
              <span>
                {s.external
                  ? "请先停止其他代理实例。"
                  : "代理运行中，暂停后可更改设置。"}
              </span>
              {active && (
                <Button icon={Pause} onClick={stop}>
                  暂停代理
                </Button>
              )}
            </div>
          )}
          {content[page]}
        </div>
      </main>
      {toast && (
        <div className="toast" role="status">
          <Check size={16} />
          {toast}
        </div>
      )}
      {busy && busy !== "Login" && busy !== "Directory" && (
        <div className="working">
          <LoaderCircle className="spin" size={17} />
        </div>
      )}
      {modal && (
        <div
          className="veil"
          onMouseDown={(e) => {
            if (e.target === e.currentTarget) dialog(null)
          }}
        >
          <div
            className="dialog"
            role="dialog"
            aria-modal="true"
            aria-label={modal.title}
          >
            <h2>{modal.title}</h2>
            {modal.edit ? (
              <input
                autoFocus
                maxLength={128}
                value={name}
                onChange={(e) => rename(e.target.value)}
              />
            ) : (
              <div className="message">{modal.text}</div>
            )}
            <div className="actions">
              <Button onClick={() => dialog(null)}>取消</Button>
              <Button
                kind={modal.danger ? "delete" : "primary"}
                disabled={modal.edit && !name.trim()}
                onClick={() => {
                  dialog(null)
                  if (modal.edit) act("Rename", [name])
                  else modal.action()
                }}
              >
                {modal.ok}
              </Button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
createRoot(document.getElementById("root")).render(<App />)
