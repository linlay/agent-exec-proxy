# 执行控制器

`agent-exec-proxy` 是 ZenMind [Plan B](../agent-platform/plans/platform-link-tools.md) 中安装在远端开发机、桌面电脑或 Linux 服务器（设备 B）上的独立执行代理。macOS 提供菜单栏应用和控制面板。Go 1.26 命令行核心可在 Linux、macOS、Windows 的 amd64 和 arm64 架构上独立运行。

代理主动向 `bot-gateway` 建立出站 WSS（`/link/v1`），**常态零入站端口**，不运行模型、不保存 Chat 数据库或 Agent 定义，支持独立的浏览器及无头登录、后台自动续期、系统服务生命周期与三层授权远程控制栈。

完整四期架构与演进路线见 [docs/plans/README.md](docs/plans/README.md)：
- [一期方案 · 原生安装、标准无头登录与 Plan B 工具闭环](docs/plans/phase-1.md)
- [二期方案 · 完整远程桌面控制、双向文件拖拉拽传输、设备实况与 Linux 授权 PTY](docs/plans/phase-2.md)
- [三期方案 · 远程 Browser Use](docs/plans/phase-3.md)
- [四期方案 · 远程 Computer Use](docs/plans/phase-4.md)

---

## 安装

各平台均提供原生系统安装包（安装后自动注册命令路径与系统服务模板）：

| 平台 | 安装包 | 构建入口 | 默认安装与服务托管 |
| --- | --- | --- | --- |
| **macOS 12+** (arm64 / amd64 / Universal) | `.dmg`、`.pkg`、命令行便携版 `.zip` | `make package-macos-pkg` 默认生成通用版 | `/Library/ZenMind/ExecProxy/` + `/usr/local/bin/agent-exec-proxy`，`launchd` |
| **Windows** (amd64 / arm64) | `.msi`（WiX Toolset v4/v5） | `powershell -File packaging/windows/build-msi.ps1 -Arch amd64` | `C:\Program Files\ZenMind\ExecProxy\` + 系统 PATH，内置原生 Windows Service SCM |
| **Linux** (amd64 / arm64) | `.deb` / `.rpm` | `make package-linux-deb`（零外部依赖生成 `.deb`）或 `make package-linux-nfpm`（生成 `.deb` + `.rpm`） | `/usr/bin/agent-exec-proxy` + `/etc/agent-exec-proxy/`，`systemd` |

---

## macOS 图形界面

1. 打开通用版 DMG，将应用拖进「应用程序」。也可使用 PKG 同时安装命令行工具。
2. 打开应用，点击「登录」，ZenMind 会打开系统浏览器，CuteJ 会在应用内打开登录窗口。初次打开没有共享目录，登录不会自动启动代理。
3. 在「工作区」点击「添加文件夹」。可以连续添加多个项目，每个目录都显示对应的远端路径。默认只读。
4. 在「主控设备」查找同账号的设备，核对设备 ID 后授权。所有获准的设备共用同一份工作区列表和访问权限。
5. 在「概览」启动代理。关闭窗口后菜单栏图标仍会保留。更改目录或权限前先暂停。退出应用会停止由本窗口启动的代理。

### 多目录访问

两个项目可以分别挂载为 `@workspace/project` 和 `@workspace/docs`。每个挂载拥有独立目录句柄。添加同名文件夹会分配不同别名。移除目录不删除本地文件，移除最后一个目录会清空设备授权和文件权限。无法打开的目录会阻止启动，可以从列表移除后再选择。

同一个设备绑定的 `/api/tools/describe` 返回 `workspacePaths`。配套的 Agent Platform 在 `device_select` 的 `current.workspacePaths` 中向智能体提供逻辑路径。旧主控可以通过已知逻辑路径访问。读取、预览、写入和编辑都要带上目录名。搜索可以使用 `@workspace` 跨目录查询，或指定某个目录。传输用对应别名作为 `rootId`。

多目录配置在 `workspace` 中用 `folders` 代替旧的 `root`。示例如下。

```json
{
  "id": "default",
  "folders": [
    {"name": "project", "root": "/Users/alex/Projects/client"},
    {"name": "docs", "root": "/Users/alex/Documents/team"}
  ],
  "read": {"enabled": true}
}
```

路径必须是已有的本地目录。禁止父子目录重叠、根目录、个人主目录及包含代理凭据或配置的目录。面板和多目录配置禁止自由命令、整机桌面控制、SSH、远程浏览器、整机遥测和工作区外传输。下文的整机能力仅适用于显式配置的传统单目录命令行部署。

### 命令行登录与分发

安装包和便携包都内置了打包时选择的环境，支持 Apple 芯片和 Intel。无需安装 Go、Desktop 或另行下载环境包。分发时只发送一个包和对应的 `.sha256`。在下载目录运行 `shasum -a 256 -c 文件名.sha256` 可核对摘要。若 macOS 提示无法验证开发者，请先确认来源和完整性，再按 [Apple 说明](https://support.apple.com/zh-cn/102445) 操作。

- 双击 `*-darwin-universal.pkg` 安装，完成后打开终端。若找不到命令，请使用 `/usr/local/bin/agent-exec-proxy`。
- 无管理员权限时可用 `*-darwin-universal-portable.zip`。解压后进入对应的「品牌名 执行控制器」目录，给下文的每条命令加上 `./` 前缀。便携版和安装版共用当前用户的本地配置。

ZenMind 用户运行以下命令，在系统浏览器完成登录，等终端显示 `Signed in successfully`。第二条命令显示 `Status: authenticated` 即可确认账号。

```sh
agent-exec-proxy login
agent-exec-proxy whoami
```

CuteJ 的首次登录需要 macOS 图形应用。登录后，同一环境的命令行工具可以运行 `whoami`，并在后台续期。Windows 和 Linux 目前仅提供命令行版。

首次直接登录会在全新的用户配置目录下创建独立空工作区，默认只读。已有配置继续使用原来的设置。配置、工作区和私有登录状态位于 `~/Library/Application Support/ZenMind/ExecProxy/` 下的 `proxy.json`、`workspace/` 和 `state/`。请勿分发这些文件。登录后其他设备仍没有访问权限，后台服务也需要单独启用。

### 环境配置

控制器从 [internal/config](internal/config) 的公开环境文件读取 `brand`、`auth.authMode` 和 `gatewayUrl`。应用名称为「品牌名 执行控制器」，侧栏固定为「执行控制器」。登录方式取自环境，导入后使用当前环境的品牌登录。安装包名和本机存储位置由构建时的环境决定。

| 构建环境 | 应用 | 登录方式 | 设备网关 |
| --- | --- | --- | --- |
| [zenmind](internal/config/env.zenmind.json) | ZenMind 执行控制器 | 系统浏览器 OIDC + PKCE | `bot-gateway.zenmind.cc` |
| [cutej-dev](internal/config/env.cutej-dev.json) | CuteJ 执行控制器 | 内嵌网页登录，开发环境 | `bot-gateway-dev.cutej.cc` |
| [cutej-prod](internal/config/env.cutej-prod.json) | CuteJ 执行控制器 | 内嵌网页登录，生产环境 | `bot-gateway.cutej.cc` |

### 在 macOS 上开发和打包

环境包使用 Desktop 已有的 `jq` 和 `zip`。构建应用需要 Go、Node.js、npm 和 Apple 命令行开发工具。仓库根目录的 npm 命令自动安装前端依赖并内置 ripgrep。下面以 CuteJ 开发环境为例，两个仓库放在同一个父目录下。

**第一步，生成执行控制器环境包。** 在 `zenmind-env` 根目录执行。

```sh
./package.sh exec-proxy cutej-dev
```

命令打印 ZIP 绝对路径。当前示例为 `dist/exec-proxy-cutej-dev-v0.6.3.zip`。执行控制器只读取包内的 `env/exec-proxy.json`。原有 `./package.sh cutej-dev` 生成的 Desktop 全量包不能用于执行控制器。

**第二步，回到执行控制器仓库启动或打包。** 将 `ENV_ZIP` 指向上一步打印的文件。两条命令共用同一个 ZIP 和全部环境变量，只需将末尾的 `dev` 换成 `dist:mac`。

```sh
cd ../agent-exec-proxy
SKIP_NOTARIZE=1 ENABLE_DEVTOOLS=true BRAND=cutej ENV_ZIP=../zenmind-env/dist/exec-proxy-cutej-dev-v0.6.3.zip npm run dev

# 退出开发版后，构建同时支持 Apple 芯片和 Intel 的安装包
SKIP_NOTARIZE=1 ENABLE_DEVTOOLS=true BRAND=cutej ENV_ZIP=../zenmind-env/dist/exec-proxy-cutej-dev-v0.6.3.zip npm run dist:mac
```

`ENABLE_DEVTOOLS=true` 会把开发者工具编入应用，安装后仍可从菜单栏打开。对外分发时建议设为 `false` 或省略，默认关闭。

也可在 `agent-exec-proxy` 根目录直接选一条命令。每次都用最新的环境配置生成 ZIP，无需手写版本号。以下示例同样可将 `dist:mac` 换成 `dev`。

```sh
SKIP_NOTARIZE=1 BRAND=zenmind ENV_ZIP="$(../zenmind-env/package.sh exec-proxy zenmind)" npm run dist:mac
SKIP_NOTARIZE=1 BRAND=cutej ENV_ZIP="$(../zenmind-env/package.sh exec-proxy cutej-dev)" npm run dist:mac
SKIP_NOTARIZE=1 BRAND=cutej ENV_ZIP="$(../zenmind-env/package.sh exec-proxy cutej-prod)" npm run dist:mac
```

- `npm run dev` 编译并启动本机架构的应用。`ENABLE_DEVTOOLS=true` 时，可从菜单栏图标打开「开发者工具」。关闭窗口会保留菜单栏进程，选择「退出执行控制器」即可结束。
- `npm run build` 只生成本机应用，放在 `build/dev/<环境名>/`。这两个命令使用独立的 `.local` 配置目录，不共用安装版的登录状态和设备授权。
- `npm run dist:mac` 输出通用版 APP、DMG、PKG、命令行便携 ZIP 和校验文件。当前默认跳过 Apple 公证，显式设置 `SKIP_NOTARIZE=0` 会提示暂不支持。环境包使用 `zenmind-env/VERSION`，应用使用本仓库 `VERSION`。
- `BRAND` 用于核对环境包的 `brand`，忽略大小写。指定的品牌不匹配、ZIP 不存在或 `ENV_ZIP` 为空时，构建会中止。没有指定环境时使用内置 ZenMind 配置。

### 使用仓库内置配置

没有相邻环境仓库时，可以使用 `ENV_NAME` 选择已提交的配置。不要同时指定 `ENV_ZIP`。原有 Make 命令仍然可用。

```sh
make package-macos-pkg                       # 默认 zenmind
make package-macos-pkg ENV_NAME=cutej-dev
make package-macos-pkg ENV_NAME=cutej-prod
```

ZenMind 包位于 `dist/packages/`，两个 CuteJ 包分别位于 `dist/packages/cutej-dev/` 和 `dist/packages/cutej-prod/`。两个 CuteJ 应用在 Finder 中同名，安装到同一目录时会互相替换。每个版本独立保存用户配置和授权，CuteJ 的 macOS 用户目录分别为 `~/Library/Application Support/ZenMind/ExecProxy-cutej-dev/` 和 `~/Library/Application Support/ZenMind/ExecProxy-cutej-prod/`。PKG 安装的命令行路径和系统服务名为所有版本共用。

要更新内置配置，可用下列命令读取相邻 Desktop 的 `brands/<品牌>/brand.json` 和环境目录的 `desktop-init.json`。生成工具只提取控制器使用的公开登录参数。网关单独指定。

```sh
go run ./tools/packenv -desktop ../zenmind-env/env.zenmind -gateway https://bot-gateway.zenmind.cc -out internal/config/env.zenmind.json
go run ./tools/packenv -desktop ../zenmind-env/env.cutej-dev -gateway https://bot-gateway-dev.cutej.cc -out internal/config/env.cutej-dev.json
go run ./tools/packenv -desktop ../zenmind-env/env.cutej-prod -gateway https://bot-gateway.cutej.cc -out internal/config/env.cutej-prod.json
```

独立导入包来自 `../zenmind-env/exec-proxy/env.<环境名>.json`。更新内置配置后，同步对应的公开 JSON，在本仓库运行 `../zenmind-env/package.sh exec-proxy zenmind`（也可选 `cutej-dev` 或 `cutej-prod`）。Windows 对应命令为 `..\zenmind-env\package.ps1 exec-proxy zenmind`。ZIP 输出到 `../zenmind-env/dist/`。主控端的设备网关另由 Desktop 环境中的 `platform-configs/device-link.yml` 管理，联调时请确认双方连接同一网关。

ZenMind 使用公开客户端 `zenmind-desktop`。浏览器回调使用随机回环端口，手动流程使用配置中带端口的 `redirectUri`。CuteJ 使用独立的临时 WebKit 会话，在同源回调后检查会话并换票。账号信息由同源 UserInfo 服务确认，后台续期使用独立的刷新端点。应用不读取其他浏览器的 Cookie。

自定义发行包可以用 `ENV_ZIP=/path/to/exec-proxy.zip make package-macos-pkg`，与 `ENV_NAME` 二选一。支持 JSON 或仅含 `env/exec-proxy.json` 的 ZIP。旧包可能还指向以前的设备网关，请核对设置中的实际地址。升级不会自动覆盖原配置。需要切换时先暂停、退出账号，再到「设置 → 环境」选择「恢复内置环境」或导入可信环境包。更换登录服务或网关后须重新登录、授权设备并设置权限。

自有部署可复制这份 JSON 修改，首次初始化时显式指定 `init -env /path/to/env.json -workspace-root /path/to/project`。请仅使用可信环境文件，登录凭据和设备连接将交给其中指定的服务。初始化时将环境设置写入本地配置，后续运行不再读取源文件。已有自定义配置、显式指定的 `-config` 和系统服务配置不会自动切换环境。

## 快速上手（指定工作区、登录、授权主控与后台常驻）

1. **选择工作区**。若要使用已有项目，请在首次登录前初始化。默认配置使用系统标准目录。显式指定 `-config` 或 `-system` 时需先执行 `init`，后续命令带上同样的参数。

```sh
agent-exec-proxy init -workspace-id demo -workspace-root /path/to/project
```

2. **登录**。ZenMind 官网使用系统浏览器和 PKCE。通过 SSH 时可用 `login -manual`，在任意浏览器打开终端给出的链接，完成登录后将完整回调地址粘贴回该终端。手动模式不会启动回环服务，即使浏览器显示连接失败也可以复制地址。支持 RFC 8628 的自有部署可在环境中提供 `deviceAuthorizeUrl` 启用设备码登录。

```sh
agent-exec-proxy login
agent-exec-proxy whoami
```

3. **拉取同账号设备并授权主控设备**：

```sh
agent-exec-proxy devices list
agent-exec-proxy devices allow 1a  # 把 1a 换成主控 Platform 的设备 ID
agent-exec-proxy access show
```

4. **（二～四期可选）签发带过期时间的远端控制授权、查看会话或紧急踢出**：

```sh
agent-exec-proxy grant add -kind desktop -device <controllerDeviceId> -mode control -ttl 4h
agent-exec-proxy grant add -kind transfer -device <controllerDeviceId> -mode both -ttl 4h
agent-exec-proxy grant add -kind ssh -device <controllerDeviceId> -mode pty -user devops -ttl 2h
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

## 工作区授权与撤权

让主控和执行端用同一环境的同一账号登录并连接同一个 `bot-gateway`。登录只建立身份。代理还会核对 Gateway 注入的账号、主控设备 ID、目标、工作区和当前连接的绑定。可用 `expectedSubject` 固定账号。新配置的 `allowedDevices` 为空，`serve` 和 `check` 拒绝空白名单。`devices list -json` 会短暂注册本设备，应在启动前使用。已有运行实例时用 `access show` 离线查看本地授权。

一个连接只提供一个 `workspace.id` 和 `workspace.root`。同一配置中的主控共用这组权限。`access set -tools` **替换完整权限列表**，省略的权限会关闭。

```sh
agent-exec-proxy access show
agent-exec-proxy access set -tools read,search
agent-exec-proxy check
```

| 权限 | 配置 | 工具及影响 | 初始值 |
| --- | --- | --- | --- |
| `read` | `workspace.read.enabled` | `file_read` 分页读取 UTF-8 文件 | 开 |
| `search` | `workspace.search.enabled` | `file_glob`、`file_grep`，关闭 `read` 后仍可查看命中正文和上下文 | 关 |
| `write` | `workspace.write.enabled` | `file_write` 独占新建或整文件覆盖 | 关 |
| `edit` | `workspace.edit.enabled` | `file_edit` 精确替换，也可用空 `oldString` 独占新建或填充已读空文件 | 关 |
| `exec` | `exec.enabled` | 线名 `bash`，对应 Platform 的 `shell`，可读写整个工作区 | 关 |

旧配置未提供 `search`、`edit` 时两项保持关闭。授权普通文件改动可用 `access set -tools read,search,write,edit`。仅在信任主控并确认隔离条件后添加 `exec`。执行 `access set -tools none` 关闭上表全部权限，桌面、传输、SSH 等独立的 `remote` 授权仍按各自配置处理。

**生效时间**　`access set`、`devices allow`、`devices revoke` 和手工改配置都只更新磁盘。进程启动时读取配置，网络重连不会重读。紧急撤权时先停止对应代理，确认已停止，再移除主控。已提交的写入不会回滚。以下以默认用户服务为例，前台实例用 Ctrl+C 停止，系统服务加 `-system`。

```sh
agent-exec-proxy service stop
agent-exec-proxy devices revoke 1a
agent-exec-proxy access show
# 仅在仍有其他授权主控且需要恢复服务时执行
agent-exec-proxy check && agent-exec-proxy service start
```

若不同主控需要不同权限，可分别使用独立配置、私有 `stateDir`、设备注册和进程。不要复制已注册的状态目录。各实例的配置和私有状态都应放在所有导出工作区之外。示例假设项目目录已存在，主控 ID 用实际值替换。两个 `serve` 分别在两个终端运行，或配置独立的服务管理单元。内置 `service install` 在同一作用域使用固定服务名。

```sh
base="$HOME/.config/exec-proxy"
agent-exec-proxy init -config "$base/docs.json" -state-dir "$base/docs-state" -device-name docs-b -workspace-id docs -workspace-root "$HOME/projects/docs"
agent-exec-proxy init -config "$base/code.json" -state-dir "$base/code-state" -device-name code-b -workspace-id code -workspace-root "$HOME/projects/code"
for profile in docs code; do
  agent-exec-proxy login -config "$base/$profile.json"
  agent-exec-proxy devices list -config "$base/$profile.json"
done
agent-exec-proxy devices allow -config "$base/docs.json" 1a
agent-exec-proxy devices allow -config "$base/code.json" 3c
agent-exec-proxy access set -config "$base/docs.json" -tools read,search
agent-exec-proxy access set -config "$base/code.json" -tools read,edit
agent-exec-proxy check -config "$base/docs.json" && agent-exec-proxy serve -config "$base/docs.json"
# 第二个终端
agent-exec-proxy check -config "$HOME/.config/exec-proxy/code.json" && agent-exec-proxy serve -config "$HOME/.config/exec-proxy/code.json"
```

### 工具协商和执行限制

- `workspace-read-v1` 只允许 `file_read`。启用搜索、写入、编辑或命令时请求 `workspace-exec-v1`，启用独立远控能力时沿用 `workspace-remote-v2`。`link.register` 顶层发送 `tools` 数组。代理只开放本地可用且 Gateway 在 `data.tools` 确认的交集，空数组代表没有工作区工具。旧 Gateway 未返回该字段时，仅沿用本地已启用的读取、写入和命令，禁用搜索、编辑和预检。主控先查 `/api/devices`，再用 `/api/tools/describe` 确认实际权限。
- 搜索依赖兼容的 ripgrep。用 `workspace.search.ripgrepPath` 指定工作区外可信的绝对路径，省略时从**代理进程**的 PATH 查找 `rg`。未通过探测时 `check` 报错，`serve` 不声明两项搜索工具，其他权限仍可用。搜索不依赖命令权限。代理用 `rg --files` 枚举含隐藏文件的候选项，不应用忽略文件，再逐个检查常规文件，将通过检查的 UTF-8 内容经标准输入送入 `rg`。结果使用工作区相对路径，搜索不产生读证明。
- 普通调用上限 32 KiB。搜索支持 `offset`、`headLimit`、正则、类型、glob、多行、大小写、行号和上下文，输出模式为 `files_with_matches`、`content` 或 `count`。单次搜索最多 60 秒，候选路径数据最多 8 MiB，内容检索单文件最多 4 MiB、累计最多 128 MiB，单文件原始输出最多 2 MiB。结果数组最多 4096 条，编码预算 256 KiB。即使 `headLimit=0` 也执行这些限制，超出预算返回 `truncated=true`。截断时 `matchCount` 只统计已扫描的可见结果。
- 文件工具允许普通隐藏文件如 `.gitignore`、`.editorconfig`、`.env.example`，拒绝路径逃逸、链接、重解析点、`.git`、`.ssh`、云凭据、私钥、`.env` 及非模板环境文件。项目工作流等高风险配置的审批由主控执行。写入与编辑共用 `workspace.write.maxFileBytes`、`allowCreateParents`、`denyGlobs`，启用开关独立。
- 独占新建传 `ifAbsent=true`，覆盖和编辑传 `expectedFile.path` 与 `sha256`。主控负责整文件覆盖的完整读证明，编辑由代理逐一核对主控提交的 `readRanges`。默认要求唯一命中，`replaceAll` 要求覆盖全部命中，最多 4096 处。提交前复验版本和取消状态。新建通过同目录临时文件的独占硬链接发布，文件系统须支持硬链接。覆盖使用同目录原子替换。结果含快照、行统计和编辑范围变换。
- `/api/tools/preview` 仅用于已协商的写入、编辑。与调用共用工作区、绑定和版本检查，返回变更行、匹配范围及摘要，Diff 限 128 KiB。预检不写文件、不建父目录、不登记收据。新建只传 `checkAbsent=true`，由主控展示正文，代理摘要只绑定目标不存在这一条件。正式提交若携带 `previewDigest`，必须匹配原绑定、主控、运行、调用、路径和预检参数。
- `file_edit` 调用和预检上限 8 MiB。`file_write` 调用和覆盖预检按文件上限的 6 倍加 64 KiB 校验，最大 24 MiB 加 64 KiB，存在性预检为 32 KiB。解码后默认文件上限 1 MiB，可配至 4 MiB。

## Linux 服务与权限

个人开发机优先用 `service install` 安装当前用户的服务。系统安装包会创建专用非 root 账号 `agent-exec-proxy`，并为它准备 `/etc/agent-exec-proxy` 和 `/var/lib/agent-exec-proxy`。使用系统服务时，先让该账号获得所需的工作区权限，再用 `sudo -u agent-exec-proxy agent-exec-proxy` 运行上面的管理命令，在子命令后加 `-system`，例如 `devices allow -system <controllerDeviceId>`。最后用 `sudo systemctl enable --now agent-exec-proxy.service` 启动。直接安装二进制时需先创建同名账号与私有目录。升级时检查已有配置、凭据和工作区的属主与访问权限。

普通服务只允许以自身身份启动 PTY。多用户切换需要独立受管的特权部署，限定允许的非 root 用户并关闭无关能力。PTY 提供相应账号的交互式登录权限，不受工作区 Shell 沙箱限制。Linux 的本地控制套接字始终位于 `stateDir`，无需关闭 `PrivateTmp`。

## 分期能力与安全边界

### 一期：认证、工具执行与原生服务
- **独立 Native OIDC 登录与自动续期**（[internal/identity](internal/identity)）：显式 HTTPS 端点、Public Client（无 `clientSecret`）、禁用重定向与 Cookie；`id_token` RS256 JWKS 验签 + UserInfo `sub` 一致性核对；凭据最小权限落盘 `stateDir/secrets/sso-credentials.json`（Unix `0600` / Windows 当前用户 DACL，不弹系统钥匙串）；到期前单飞续期、轮换 `refresh_token` 先写盘再发布。已移除旧 `tokenFile`。
- **并发 Link 调度与协议分级协商**（[internal/link](internal/link)）：按配置自动请求 `workspace-read-v1`、`workspace-exec-v1` 或 `workspace-remote-v2`，Gateway 必须确认同一协议，否则断开连接。
- **持久收据**（[internal/receipt](internal/receipt)）：副作用前先 `fsync` 落盘 `running`；同键同参共享结果，重启遗留 `unknown` 不重放。显式协商后异参和过期分别返回 `idempotency_conflict`、`request_expired`，旧协议保留原 409 错误。`file_write`、`file_edit` 和 `bash` 的 `payload.issuedAtUnix` 必填，使用首次请求的 Unix 秒数，重试保持原值。代理允许最多 60 秒的未来时钟偏差。启动时和每小时清理过期结果，防重放记录在创建满 7 天加 60 秒后删除。
- **受控工作区读写与前台 Shell**（[internal/workspace](internal/workspace)、[internal/execrunner](internal/execrunner)）：`os.Root` 强边界、`file_write`（默认关闭，互斥 `ifAbsent`/`expectedFile`）、跨平台 Shell 进程树清理（Unix `Setpgid` / Windows Win32 Job Object）与 OS 沙箱（macOS Seatbelt / Linux `bwrap`，默认 `required`）。普通调用载荷上限 32 KiB，写入按 JSON 转义开销单独限流，解码后默认最多 1 MiB，配置上限 4 MiB。

启用 `exec.enabled` 等于授权对整个工作区执行命令，包括读取工作区内的隐藏文件和凭据。不要把个人主目录或保存密钥的目录设为工作区。Linux `bwrap` 和 macOS Seatbelt 限制网络及工作区外的文件读取，保留系统运行库与命令临时目录。显式协商时只开放 `required` 且声明文件读写隔离的 macOS Seatbelt 或 Linux bwrap，命令串行执行，输出最多 256 KiB。Windows Job Object 只负责进程清理，无法满足新协议的隔离要求。旧 Gateway 沿用旧版命令策略，选择 `off` 或在沙箱不可用时选择 `best_effort`，命令会拥有服务账号的文件与网络权限。

### 二期：设备实况、授权中心、双向拖拉拽文件、远程桌面与 Linux PTY
- **三层授权、本地 Kill-Switch 与脱敏审计**（[internal/consent](internal/consent)）：静态默认全关 + 主控白名单 + 会话级显式用户确认或时间受限本地 Grant（`grants.json`）；本地仅属主可访问 AF_UNIX 控制套接字（`stateDir/control.sock`）支持毫秒级 `sessions`/`kick`；脱敏 NDJSON 审计日志（`stateDir/audit/audit.jsonl`）不记录口令、按键或文件内容。日志达到 8 MiB 时轮转，保留上一份，查询按条数跨文件读取。
- **设备实况遥测**（[internal/telemetry](internal/telemetry)）：`/api/device/status` 返回跨平台主机指标（OS/CPU/负载/运行时长/内存/工作区磁盘）、活跃远控会话计数、最近 20 条脱敏工具执行元数据与能力健康度。
- **同源一次性 Ticket 流中继与双向文件传输**（[internal/streamrelay](internal/streamrelay)、[internal/transfer](internal/transfer)）：严格同源 HTTPS/WSS 校验、禁重定向、禁携带账户主 Bearer；支持目录浏览（`/api/transfer/list`）、拖入上传（`/api/transfer/upload`，流式 SHA-256、冲突策略 `rename`/`skip`/`overwrite`、原子提交）、拖出下载（`/api/transfer/download`，支持断点 `offset` 与 SHA-256），根目录限定为 `workspace_only` / `transfer_box` / `custom_roots`（禁止与 `stateDir` 重叠）。
- **交互式远程桌面桥接**（[internal/desktop](internal/desktop)）：仅允许回环 `rfbAddress`（`127.0.0.1` / `::1`）；`view_only` 禁止键鼠输入和双向剪贴板，控制模式需双方明确开启剪贴板。过滤支持 RFB 3.3、3.7、3.8 的 None 和 VNC 认证，遇到无法安全解析的消息会关闭连接；同一时刻仅允许一个 `control` 会话；包含 macOS / Linux / Windows（含 Session 0 隔离探测）平台诊断。
- **Linux 授权终端**（[internal/remotessh](internal/remotessh)）通过 `remote.ssh.allowedUsers` 与按用户名签发的本地授权启动非 root PTY，支持调整窗口大小。断连、超时或踢出后回收终端与并发名额。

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
make package-macos-pkg   # dist/packages/ 下的 Universal .pkg、便携 .zip 和对应校验文件
make package-linux-deb   # 输出带品牌名的 amd64 和 arm64 两个 .deb 文件
```

### 当前验证边界说明

工作区协议的五项文件工具及 `bash` 已有执行端实现。`file_delete` 仍未列入 Platform 的远端工具协议，代理按 `tool_unsupported` 拒绝。审批界面、控制端读证明、模型派发及断线对账由上游组件负责。隔离 TLS 配对测试可验证 Gateway、代理和临时登录凭据的交互，真实账号、真实模型的完整审批链仍需单独验收。运行搜索回归及 TLS 配对时需要可用的 `rg`。

```sh
go test ./...
go test -race ./...
# 相邻 bot-gateway 已有配对用例时
tmp="$(mktemp -d)"
go test -c -o "$tmp/proxy.test" ./internal/link
ZENMIND_LINK_EXEC_PROXY_TEST="$tmp/proxy.test" go test -C ../bot-gateway -mod=readonly ./internal/gateway -run '^TestExecProxyGatewayPair$' -count=1
```

- 已在 **macOS arm64** 本机通过 `go test -race` 全量单测、三平台（`darwin` / `linux` / `windows`）`go vet` 与 6 目标交叉编译，以及 macOS `.pkg` 和 Linux `.deb` 打包检查。
- 以下项目需在对应真实目标环境及对端仓库配套完成后实机验收：
  1. Windows 真机 `.msi` 安装、Win32 SCM 服务运行与 Session 0 交互会话探测；
  2. Linux 真机 `systemd`、`bwrap`、`/dev/ptmx` 降权 PTY 联调；
  3. Phase 4 各平台原生 Accessibility/ScreenCapture 驱动挂载；
  4. `agent-platform` 真实主控端与 `bot-gateway`、代理三方联调。两仓 TLS 配对回归见 [Gateway 协议与测试说明](../bot-gateway/plans/platform-link-tools.md)。
