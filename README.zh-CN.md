<h1 align="center">Nakama</h1>

<p align="center">
  <a href="https://github.com/forsakesoul/nakama/stargazers"><img src="https://img.shields.io/github/stars/forsakesoul/nakama?style=flat&amp;label=%E2%98%85&amp;color=08C" alt="GitHub Star 数" /></a>
  <a href="https://github.com/forsakesoul/nakama/releases/latest"><img src="https://img.shields.io/github/v/release/forsakesoul/nakama?style=flat&amp;color=08C" alt="最新版本" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-08C?style=flat" alt="许可证：MIT" /></a>
  <img src="https://img.shields.io/badge/macOS-4493F8?style=flat" alt="支持的平台：macOS" />
</p>

<p align="center">
  <sub><a href="README.md">English</a> · 简体中文</sub>
</p>

<h2 align="center">让多个 AI 编程助手在同一个项目里分工协作</h2>

<p align="center">
  把需求告诉 Owner，它负责设计方案、拆分任务和验收，Worker 分头实现，需要时再请 Advisor 独立审查。<br />
  你可以在 Herdr、Rex 或 Orca（预览）里使用 Nakama。
</p>

<h3 align="center"><a href="#在-herdr-中使用"><ins>Herdr</ins></a> &nbsp;·&nbsp; <a href="#在-rex-中使用"><ins>Rex</ins></a> &nbsp;·&nbsp; <a href="#在-orca-中使用预览"><ins>Orca</ins></a> &nbsp;·&nbsp; <a href="docs/guide.zh-CN.md"><ins>使用指南</ins></a> &nbsp;·&nbsp; <a href="https://nakama.forsakesoul.cc/"><ins>项目主页</ins></a></h3>

https://github.com/user-attachments/assets/544a21dd-4909-4f8d-86e6-9d06c26cc2ed

▶ 121 秒使用演示 · [English version](https://github.com/user-attachments/assets/bc844c03-a698-421f-832f-380a46a49d62)

## 特性

<table>
<tr>
<td width="50%" valign="middle">

### 角色分工

Owner 设计方案、拆分任务、验收结果。1–4 个 Worker 分头实现，修改范围互不重叠。需要独立审查时，再加 1–4 个 Advisor。

[文档 →](docs/reference.zh-CN.md#引擎选择界面与-up)

</td>
<td width="50%">
  <a href="docs/reference.zh-CN.md#引擎选择界面与-up"><img src="docs/media/feature-roles.jpg" alt="O1 指着分成三块的任务板，W1 和 W2 在各自的区域里工作，A1 拿着放大镜检查" width="100%" /></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 每个角色自选引擎

Owner、Worker 和 Advisor 可以用不同的引擎和模型，也可以只让部分成员走公司网关。

[文档 →](docs/reference.zh-CN.md#选择引擎)

</td>
<td width="50%">
  <a href="docs/reference.zh-CN.md#选择引擎"><img src="docs/media/feature-engines.jpg" alt="O1、W1、A1 各自把不同形状的引擎模块装进自己的电脑" width="100%" /></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 交接与验收

成员之间的消息都有编号和存档，并记录是否送达。交付前用 `accept --strict` 逐项核对证据，任务记录只在你明确同意后清理。

[文档 →](docs/guide.zh-CN.md#任务记录)

</td>
<td width="50%">
  <a href="docs/guide.zh-CN.md#任务记录"><img src="docs/media/feature-handoff.jpg" alt="W1 把盖了章的信封交给拿着验收清单的 O1，两人之间的抽屉里存放着往来消息" width="100%" /></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 中途增减成员

任务进行中也能添加、移除或替换 Worker 和 Advisor。替换 Worker 前，先确认原来的 Worker 已经停止写入。

[文档 →](docs/guide.zh-CN.md#中途增减成员)

</td>
<td width="50%">
  <a href="docs/guide.zh-CN.md#中途增减成员"><img src="docs/media/feature-members.jpg" alt="W1 合上电脑停下工作，W2 带着自己的电脑来接手" width="100%" /></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 重启后恢复

电脑、Herdr 或 Rex 重启后，先运行只读预检，确认后重新绑定原编组，各成员保留原来的对话。Rex 上可用 `nakama rebind --all` 逐组接回；接回后，重启前在后台排队、仍[符合续送条件](docs/reference.zh-CN.md#收件人忙或消息没送达)的消息会自动继续送。Orca 暂不支持。

[文档 →](docs/guide.zh-CN.md#重启后恢复)

</td>
<td width="50%">
  <a href="docs/guide.zh-CN.md#重启后恢复"><img src="docs/media/feature-restore.jpg" alt="重启前断开的三个终端，核对清单后重新亮起，O1、W1、A1 都保留着自己的对话" width="100%" /></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 项目背景与跨仓协作

给仓库登记项目背景，初始化时发给每个成员。关联多个仓库后，建组时在菜单里确认，或使用 `up --related`，就会同时加载直接关联仓库的背景。运行 `nakama project grant` 授权后，两个关联仓库的 Owner 还能[互相同步](docs/reference.zh-CN.md#授权关联仓库跨组同步)。每个编组有一个[短编号](docs/reference.zh-CN.md#编组短编号)，跨组时直接说“跟 12 号组同步”。从非 Git 目录启动的编组可以用 `nakama project bind` [补绑仓库](docs/reference.zh-CN.md#给从非-git-目录启动的编组补绑仓库)。

[文档 →](docs/reference.zh-CN.md#项目上下文与跨仓关联)

</td>
<td width="50%">
  <a href="docs/reference.zh-CN.md#项目上下文与跨仓关联"><img src="docs/media/feature-projects.jpg" alt="两个项目文件夹由锁链桥相连，O1 在桥上把项目笔记递给 W1" width="100%" /></a>
</td>
</tr>
</table>

**还有这些：**

- **[编组面板](docs/guide.zh-CN.md#编组面板)**：第一行先给结论：几组等你、做完了、停住，下面写每组谁在做什么。图标主题和动画可在配置里改或关掉。
- **[已有会话交接](docs/reference.zh-CN.md#用法)**：正在和 Agent 聊的任务，用 `up --roles ow --handoff` 直接交给新编组。
- **[上下文压缩](docs/reference.zh-CN.md#调整上下文压缩阈值)**：能否自动压缩取决于引擎、运行环境和 [long-task](https://github.com/forsakesoul/awesome-skills/tree/main/long-task)。要确认某个 Owner 或 Advisor 能否自动压缩，在它自己的 pane 里运行 `nakama status`，看它那一行的 `auto_compact`。
- **[待处理事项](docs/reference.zh-CN.md#脚本读取与待处理事项)**：消息要送给正等你答复的成员却送不进去、或定时检查发现时弹系统通知（Rex 编组里[能确认你正看着](docs/reference.zh-CN.md#系统通知)那个成员时不弹，macOS），`nakama attention` 汇总所有编组；脚本可读 `status --json`；可选定时检查 `nakama watch install`（macOS，默认不装）。
- **[建组模板](docs/reference.zh-CN.md#用命名模板建组)**：`up --preset` 一条命令建常用组合。
- **[重开关掉的角色](docs/guide.zh-CN.md#重开关掉的角色)**：`nakama reopen` 找回关掉的 pane，接着原来的对话。
- **[任务小结](docs/reference.zh-CN.md#任务小结)**：`nakama report` 汇总一个任务的轮次、审查结论、耗时、token 和估算金额（含每轮花费）；`--findings` 列出过程中出过的问题，`--history` 列出清理过的任务。
- **[公司网关](docs/guide.zh-CN.md#让部分成员使用公司的模型网关可选)**：启动指定成员时加载本机的环境变量文件，密钥留在本机。
- **[在 iPhone 上操作](docs/rex-ios.zh-CN.md)**：用 Rex 手机端建组或继续给 Owner 发任务。
- **[自动初始化](docs/guide.zh-CN.md#配置)**：默认关闭，方便你先核对模型和权限。带 `--handoff` 建组时，这一次会自动初始化。
- **[中英文](docs/guide.zh-CN.md#配置)**：界面和提示词跟随系统语言，也可以用 `NAKAMA_LANG` 指定。
- **[报错反馈](#反馈问题)**：`nakama bug` 把最近的报错整理成脱敏后的 issue 内容，先给你看，不会自动发送。

## 一张图看懂 Nakama

![一个编组有 1 个 Owner、1–4 个 Worker 和 0–4 个 Advisor。选好人数后就能建组、初始化和查看状态，工作中可以增减或替换成员，重启后可以重新绑定编组。](docs/media/nakama-overview-zh.png)

## 支持的引擎和运行环境

<p>
  <a href="https://claude.com/product/claude-code"><kbd><img src="https://www.google.com/s2/favicons?domain=claude.com&amp;sz=64" alt="" width="16" valign="middle" /> Claude Code</kbd></a> &nbsp;
  <a href="https://github.com/openai/codex"><kbd><img src="https://www.google.com/s2/favicons?domain=openai.com&amp;sz=64" alt="" width="16" valign="middle" /> Codex</kbd></a> &nbsp;
  <a href="https://pi.dev"><kbd><img src="https://pi.dev/favicon.svg" alt="" width="16" valign="middle" /> Pi</kbd></a> &nbsp;
  <a href="https://antigravity.google/docs/overview/?tab=cli"><kbd><img src="https://www.google.com/s2/favicons?domain=antigravity.google&amp;sz=64" alt="" width="16" valign="middle" /> agy (Antigravity CLI)</kbd></a> &nbsp;
  <a href="https://qoder.com/cli"><kbd><img src="https://www.google.com/s2/favicons?domain=qoder.com&amp;sz=64" alt="" width="16" valign="middle" /> Qoder</kbd></a>
</p>

能在哪里运行，见下面的[选择运行环境](#选择运行环境)。

## 选择运行环境

选你平时用的那一个，只看它对应的小节就够了。

| 运行环境 | 适合谁 | 支持程度 | 怎么操作 | 限制 |
| --- | --- | --- | --- | --- |
| [Herdr](https://herdr.dev) | 已经用 Herdr 管理终端 | 完整流程，五种引擎 | [插件快捷键](#在-herdr-中使用) | 需要 Herdr 0.9.3 或更高版本 |
| [Rex](https://www.superlogical.com/rex) | 用 Rex，或想在 iPhone 上接着操作 | 完整流程，五种引擎 | [命令面板、快捷键或命令行](#在-rex-中使用) | 没有插件管理器，配置要手动加 |
| [Orca](https://orca.dev) | 已经在 Orca 里开工 | 预览版，只支持 Codex 和 Claude Code | [命令行](#在-orca-中使用预览) | 没有自动压缩和重绑，不能自动中断成员 |

## 快速上手

三种运行环境的流程相同，都是三步。

1. **建组。** 在项目目录里发起建组，选各角色的引擎，以及 Worker 和 Advisor 的人数。
2. **初始化。** 等每个成员的 Agent 启动完成，处理完登录和信任提示，再初始化。每个成员会收到自己的角色说明和协作规则。
3. **交代任务。** 在 Owner 的终端里说清需求和验收条件。Owner 把任务分给 Worker，收到结果后验收，需要时请 Advisor 审查。

引擎名以 `cc` 开头时，Nakama 启动的是名为 `cc` 的命令，而 Mac 自带的 `cc` 是 C 编译器。用 Claude Code 的话，在 shell 配置里加上 `alias cc=claude`；已经有自己的 `cc` 别名或包装脚本就不用加。建组、加人、换人时会先检查，`cc` 还是编译器或根本没有时停下，并告诉你改哪个文件。检查用的是你的 `$SHELL`，而且没有终端；确认成员窗口里 `cc` 能启动 Claude Code 时，在终端里加 `NAKAMA_CC_CHECK=off` 运行。成员只用 `ccenv` 引擎时只提示，不停下。

成员编号是 `O1`、`W1`、`A1` 这样的写法，替换成员时用它指定人选。具体按哪个键、敲什么命令，看你用的环境：[Herdr](#在-herdr-中使用)、[Rex](#在-rex-中使用)、[Orca（预览）](#在-orca-中使用预览)。

### 把已有会话里的任务交给团队

让当前 Agent 把任务整理到 `./task.md`，再运行 `nakama up --roles ow --handoff ./task.md`。Nakama 会建组、初始化，并把这份任务交给 Owner。需要 Advisor 时，把 `ow` 换成 `oaw`，并配置 Advisor 引擎。详见 [`up --roles` 与 `up --handoff`](docs/reference.zh-CN.md#用法)。

## 在 Herdr 中使用

### 安装

Herdr 插件需要 macOS 和 Herdr 0.9.3 或更高版本。先选一种方式安装插件，再配置快捷键。

#### 用 Go 在本机编译

安装命令会按插件清单在本机编译，需要 Go 1.24 或更高版本。

```sh
herdr plugin install forsakesoul/nakama
```

如果你在本地开发 Nakama，在源码目录执行 `go build -trimpath -o bin/nakama ./cmd/nakama`，然后执行 `herdr plugin link "$PWD" --enabled`。每次 `git pull` 后都要重新编译。

#### 不装 Go：用发布包

从 v0.0.3 起，发布包里有编译好的程序。从 v0.2.12 起，发布包在发布后用 Developer ID 签名并经 Apple 公证。下面的命令会按 Mac 的处理器架构下载并解压最新版。要固定版本，把 `latest/download` 换成对应的版本路径，例如 `download/v0.0.3`。

```sh
arch="$(uname -m | sed 's/x86_64/amd64/')"
dir="$HOME/.local/share/herdr-nakama"
mkdir -p "$dir" && curl -fsSL "https://github.com/forsakesoul/nakama/releases/latest/download/nakama-darwin-$arch.tar.gz" | tar -xz -C "$dir" --strip-components=1
```

Herdr 用户接着在同一终端里执行下面的命令，关联刚解压的目录。

```sh
herdr plugin link "$dir" --enabled
```

#### 配置 Herdr 插件和快捷键

两种安装方式共用一份本地配置。下面的命令只在 `config.local.json` 和 `config.json` 都不存在时创建 `config.local.json`，文件权限为 `0600`。建组前，先在[配置](docs/guide.zh-CN.md#配置)里选好本机能用的模型。

```sh
cfg="$(herdr plugin config-dir forsakesoul.nakama)/config.local.json"
[ -e "$cfg" ] || [ -e "${cfg%/*}/config.json" ] || (umask 077 && mkdir -p "${cfg%/*}" && curl -fsSL https://raw.githubusercontent.com/forsakesoul/nakama/main/config.example.json -o "$cfg.tmp" && mv "$cfg.tmp" "$cfg")
```

把下面的快捷键追加到 `~/.config/herdr/config.toml`。

```toml
[[keys.command]]
key = "prefix+u"
type = "plugin_action"
command = "forsakesoul.nakama.pick"
description = "nakama: 管理当前编组（建组、增减与替换成员）"

[[keys.command]]
key = "prefix+m"
type = "plugin_action"
command = "forsakesoul.nakama.panel"
description = "nakama: 打开编组面板"

[[keys.command]]
key = "prefix+i"
type = "plugin_action"
command = "forsakesoul.nakama.init"
description = "nakama: init（初始化当前 anchor 的编组）"
```

保存后重新加载配置，让快捷键生效。

```sh
herdr server reload-config
```

### 日常操作

- **建组**：在一个 pane 里进入项目目录，按 `prefix+u`，在浮窗里选引擎和人数。回车接受默认值，不需要 Advisor 就选 `none`。
- **初始化**：成员在当前标签页的新 pane 里启动。全部就绪后按 `prefix+i`。
- **交代任务**：在 Owner（`O1`）的 pane 里说需求。查看状态运行 `herdr plugin action invoke status --plugin forsakesoul.nakama`。
- **加人换人**：在编组的任一 pane 里按 `prefix+u`，打开管理菜单。见[中途增减成员](docs/guide.zh-CN.md#中途增减成员)。
- **打开面板**：按 `prefix+m`。见[编组面板](docs/guide.zh-CN.md#编组面板)。
- **重启后恢复**：先做只读预检，确认后重绑，各成员保留原来的对话。见[重启后恢复](docs/guide.zh-CN.md#重启后恢复)。

## 在 Rex 中使用

### 安装

需要 macOS 和 [Rex](https://www.superlogical.com/rex)。下载发布包，解压到 `$HOME/.local/share/nakama`，再把程序链接到 `PATH` 里的目录。

```sh
arch="$(uname -m | sed 's/x86_64/amd64/')"
dir="$HOME/.local/share/nakama"
mkdir -p "$dir" "$HOME/.local/bin" && curl -fsSL "https://github.com/forsakesoul/nakama/releases/latest/download/nakama-darwin-$arch.tar.gz" | tar -xz -C "$dir" --strip-components=1
ln -sf "$dir/bin/nakama" "$HOME/.local/bin/nakama"
```

`command -v nakama` 没有输出时，把 `$HOME/.local/bin` 加进 `PATH`。

把动作和三个快捷键追加到 `~/.config/rex/init.lua`，已有内容保持不动，然后重新加载。

```sh
mkdir -p "$HOME/.config/rex" && cat >> "$HOME/.config/rex/init.lua" <<'EOF'
dofile(os.getenv("HOME") .. "/.local/share/nakama/rex/nakama.lua")
rex.bind("shift+cmd+u", "nakama_pick")
rex.bind("shift+cmd+i", "nakama_init")
rex.bind("shift+cmd+j", "nakama_panel")
EOF
rex config reload
```

不绑快捷键也行，在命令面板里搜 `Nakama` 就能找到这些动作。

创建配置文件。已有文件时这条命令不覆盖。

```sh
cfg="${XDG_CONFIG_HOME:-$HOME/.config}/nakama/config.local.json"
[ -e "$cfg" ] || (umask 077 && mkdir -p "${cfg%/*}" && cp "$HOME/.local/share/nakama/config.example.json" "$cfg")
```

建组前打开它，把 `default_profile` 里的 `owner`、`worker`、`advisor` 改成你本机能用的引擎。没有配置文件时没有默认引擎，建组时要逐项手填完整的引擎名，例如 `cc/haiku`。字段说明见[配置](docs/guide.zh-CN.md#配置)。

### 日常操作

- **建组**：在一个 block 里进入项目目录，按 `shift+cmd+u`（`nakama_pick`），在浮窗里选引擎和人数。
- **初始化**：成员在各自的分屏里启动。全部就绪后，回到刚才的 block 按 `shift+cmd+i`。
- **交代任务**：在 `O1` 里说需求。查看状态运行 `rex do nakama_status`。
- **加人换人**：在编组的任一 block 里按 `shift+cmd+u`，打开管理菜单。
- **打开面板**：按 `shift+cmd+j`，切到常驻面板，见[编组面板](docs/guide.zh-CN.md#编组面板)。
- **重启后恢复**：在编组的 block 里运行 `Nakama: rebind`，看过预检再确认。一次接回多组用 `nakama rebind --all`。见 [Rex 重启后怎么恢复](docs/guide.zh-CN.md#rex-重启后怎么恢复)。
- **收起空闲成员**（仅 Claude）：`nakama rest --team <id>` 结束空闲成员的进程、保留对话，按回车或发消息即恢复。`nakama rest auto on` 按空闲时长自动收起（默认关闭，macOS）。见[收起与恢复](docs/reference.zh-CN.md#收起与恢复rex-上的-claude)。

手机上的用法见[在 iPhone 上操作](docs/rex-ios.zh-CN.md)，其余细节见[在 Rex 中运行](docs/guide.zh-CN.md#在-rex-中运行)。

## 在 Orca 中使用（预览）

预览版只支持 Codex 和 Claude Code，操作都在 Orca 终端里用命令行完成。

### 安装

需要 macOS 和 Orca。下载发布包，解压到 `$HOME/.local/share/nakama`，把程序链接到 `$HOME/.local/bin`，并创建配置文件（已有的不覆盖）。Orca 不需要插件和快捷键。

```sh
arch="$(uname -m | sed 's/x86_64/amd64/')"
dir="$HOME/.local/share/nakama"
mkdir -p "$dir" "$HOME/.local/bin" && curl -fsSL "https://github.com/forsakesoul/nakama/releases/latest/download/nakama-darwin-$arch.tar.gz" | tar -xz -C "$dir" --strip-components=1
ln -sf "$dir/bin/nakama" "$HOME/.local/bin/nakama"
cfg="${XDG_CONFIG_HOME:-$HOME/.config}/nakama/config.local.json"
[ -e "$cfg" ] || (umask 077 && mkdir -p "${cfg%/*}" && cp "$dir/config.example.json" "$cfg")
```

`command -v nakama` 没有输出时，把 `$HOME/.local/bin` 加进 `PATH`。把 `${XDG_CONFIG_HOME:-$HOME/.config}/nakama/config.local.json` 里的 `default_profile` 改成你本机能用的引擎；用 `cc/…` 引擎要在 shell 配置里定义 `alias cc=claude`，建组时会检查并提示。

### 日常操作

- **建组**：进入项目目录，运行 `nakama up --owner <cc/模型> --worker <codex/模型:effort>`，换成你能用的引擎和模型。
- **初始化**：成员出现在 Orca 里之后，运行 `nakama init --team <id>`。
- **交代任务**：在 Owner 的终端里说需求。查看状态运行 `nakama status --team <id>`。
- **加人换人**：`nakama add`、`nakama drop`、`nakama swap`，都带 `--team <id>`。见[命令用法](docs/reference.zh-CN.md#用法)。
- **打开面板**：运行 `nakama`，面板开在当前终端。
- **重启后恢复**：不支持。重启后先运行 `nakama down --team <id>`，再重新建组。

需要中断成员时请手动操作。更多限制见[在 Orca 中运行（预览）](docs/guide.zh-CN.md#在-orca-中运行预览)。

## 文档

| 想了解什么 | 看哪里 |
| --- | --- |
| 增减成员、重启恢复、任务记录 | [中途增减成员](docs/guide.zh-CN.md#中途增减成员) · [重启后恢复](docs/guide.zh-CN.md#重启后恢复) · [任务记录](docs/guide.zh-CN.md#任务记录) |
| 在其他环境里运行 | [Rex](docs/guide.zh-CN.md#在-rex-中运行) · [Orca（预览）](docs/guide.zh-CN.md#在-orca-中运行预览) · [iPhone](docs/rex-ios.zh-CN.md) |
| 配置与升级 | [配置](docs/guide.zh-CN.md#配置) · [公司网关](docs/guide.zh-CN.md#让部分成员使用公司的模型网关可选) · [升级](docs/guide.zh-CN.md#升级) · [从 herdr-nakama 迁移](docs/guide.zh-CN.md#从-herdr-nakama-迁移) |
| 全部命令、细则和已知限制 | [参考文档](docs/reference.zh-CN.md) · [命令用法](docs/reference.zh-CN.md#用法) |
| 各角色实际收到的内容 | [共享协议与角色提示词](prompts/zh/) |
| 功能演示 | [项目主页](https://nakama.forsakesoul.cc/) |

## 反馈问题

遇到问题时运行 `nakama bug`。它从本地日志汇总版本、环境和最近的报错，隐去编组、任务、仓库名称、路径和凭据，先把全文显示给你。确认后才打开浏览器进入预填好的 issue 页面，提交由你点。Nakama 不上传任何内容。细则见[参考文档](docs/reference.zh-CN.md#状态与安全)。

## 为什么叫 Nakama

*Nakama*（仲間）是《海贼王》里路飞对船员的称呼，意思是伙伴。Owner 像船长，定方向、交接任务并验收，只在没有其他任务进行时直接改版本号、文档措辞这类琐碎内容。Worker 是船员，负责其余代码改动，完成、受阻或上下文快用完时主动汇报。Advisor 像航海士，独立检查方案和改动，要不要这个角色由你决定。每位成员都有自己的 pane 和引擎，通过 NOTICE 沟通，只代表自己回复。重启后，`nakama rebind` 就像“生命卡”，帮你找回原来的伙伴。项目取名是为了致敬，与《海贼王》、尾田荣一郎、集英社及东映动画均无关联。

## 社区

友链：[LINUX DO](https://linux.do/)

## 致谢

- [Herdr](https://herdr.dev)（[herdrdev/herdr](https://github.com/herdrdev/herdr)，Apache-2.0）：Nakama 通过 Herdr 的 CLI 管理 pane、启动 Agent 和修改标签。
- [Rex](https://www.superlogical.com/rex)：Nakama 通过 Rex 的 CLI 管理 block、查询程序状态和发送输入。
- [Orca](https://orca.dev)（[stablyai/orca](https://github.com/stablyai/orca)，MIT）：Nakama 通过 Orca 的 CLI 操作团队成员，目前处于预览阶段。
- [motion-use](https://github.com/leeguooooo/motion-use)（MIT）：用于编排和渲染使用演示视频，包括字幕、画面文字和旁白的检查。
- [Azure AI 语音](https://azure.microsoft.com/products/ai-services/ai-speech)：用于合成视频旁白。

## 许可证

[MIT](LICENSE)
