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

<h3 align="center"><a href="#安装"><ins>安装</ins></a> &nbsp;·&nbsp; <a href="docs/guide.zh-CN.md"><ins>使用指南</ins></a> &nbsp;·&nbsp; <a href="https://nakama.forsakesoul.cc/"><ins>项目主页</ins></a></h3>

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

电脑、Herdr 或 Rex 重启后，先运行只读预检，确认后重新绑定原编组，各成员保留原来的对话。Rex 上可用 `nakama rebind --all` 逐组接回。Orca 暂不支持。

[文档 →](docs/guide.zh-CN.md#重启后恢复)

</td>
<td width="50%">
  <a href="docs/guide.zh-CN.md#重启后恢复"><img src="docs/media/feature-restore.jpg" alt="重启前断开的三个终端，核对清单后重新亮起，O1、W1、A1 都保留着自己的对话" width="100%" /></a>
</td>
</tr>
<tr>
<td width="50%" valign="middle">

### 项目背景与跨仓协作

给仓库登记项目背景，初始化时发给每个成员。关联多个仓库后，建组时在菜单里确认，或使用 `up --related`，就会同时加载直接关联仓库的背景。

[文档 →](docs/reference.zh-CN.md#项目上下文与跨仓关联)

</td>
<td width="50%">
  <a href="docs/reference.zh-CN.md#项目上下文与跨仓关联"><img src="docs/media/feature-projects.jpg" alt="两个项目文件夹由锁链桥相连，O1 在桥上把项目笔记递给 W1" width="100%" /></a>
</td>
</tr>
</table>

**还有这些：**

- **[已有会话交接](docs/reference.zh-CN.md#用法)**：正在和 Agent 聊的任务，用 `up --roles ow --handoff` 直接交给新编组。
- **[上下文压缩](docs/reference.zh-CN.md#调整上下文压缩阈值)**：能否自动压缩取决于引擎、运行环境和 [long-task](https://github.com/forsakesoul/awesome-skills/tree/main/long-task)。要确认某个 Owner 或 Advisor 能否自动压缩，在它自己的 pane 里运行 `nakama status`，看它那一行的 `auto_compact`。
- **[待处理事项](docs/reference.zh-CN.md#脚本读取与待处理事项)**：需要你时弹系统通知，`nakama attention` 汇总所有编组；脚本可读 `status --json`；可选定时检查 `nakama watch install`（macOS，默认不装）。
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

| 运行环境 | 支持情况 |
| --- | --- |
| [Herdr](https://herdr.dev) | 支持完整流程和全部五种引擎。[安装原生插件](#安装)后用快捷键操作。 |
| [Rex](https://www.superlogical.com/rex) | 支持完整流程和全部五种引擎。用命令面板或命令行操作，见[在 Rex 中运行](docs/guide.zh-CN.md#在-rex-中运行)。 |
| [Orca](https://orca.dev) | 预览版，只支持 Codex 和 Claude Code。没有自动压缩，也不能重绑，重启后要先 `nakama down` 再重新建组。需要中断成员时请手动操作。见[在 Orca 中运行（预览）](docs/guide.zh-CN.md#在-orca-中运行预览)。 |

## 安装

Herdr 插件需要 macOS 和 Herdr 0.9.3 或更高版本。先选一种方式安装插件，再配置快捷键。使用 [Rex](docs/guide.zh-CN.md#在-rex-中运行) 或 [Orca](docs/guide.zh-CN.md#在-orca-中运行预览) 可以跳过这一节。

### 用 Go 在本机编译

安装命令会按插件清单在本机编译，需要 Go 1.24 或更高版本。

```sh
herdr plugin install forsakesoul/nakama
```

如果你在本地开发 Nakama，在源码目录执行 `go build -trimpath -o bin/nakama ./cmd/nakama`，然后执行 `herdr plugin link "$PWD" --enabled`。每次 `git pull` 后都要重新编译。

### 不装 Go：用发布包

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

### 配置 Herdr 插件和快捷键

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

## 快速上手

1. **建组。** 在 Herdr 的一个 pane 里进入项目目录，按 `prefix+u` 打开编组面板，再按 `m`。依次选择各角色的引擎和 Worker、Advisor 的人数。按回车接受默认值，不需要 Advisor 就选 `none`。
2. **初始化。** 插件会在当前标签页为每个成员打开一个 pane 并启动对应的 Agent。等所有 Agent 启动完成，先处理完授权提示，再按 `prefix+i`。每个成员都会收到自己的角色说明和协作规则。
3. **交代任务。** 在 Owner 的 pane 里说清需求和验收条件。Owner 把任务分给 Worker，收到结果后验收，需要时请 Advisor 审查。

pane 标签上会显示成员编号，例如 `O1`、`W1`、`A1`。替换成员时用这个编号指定人选。要查看编组状态，执行 `herdr plugin action invoke status --plugin forsakesoul.nakama`。

在终端里直接运行 `nakama`（Rex 里也可以用命令面板的 *Nakama: teams*）打开编组面板：本机所有编组按“需要你、进行中、空闲”等分组列出，回车跳到对应终端（Rex 和 Herdr），`n` 给选中编组的 Owner 所在标签页改名。面板只开一个，留在名为 Nakama 的 Rex session 或 Herdr 工作区里并自己刷新，再次打开就切回它。用法见[编组面板](docs/guide.zh-CN.md#编组面板)。

### 把已有会话里的任务交给团队

让当前 Agent 把任务整理到 `./task.md`，再运行 `nakama up --roles ow --handoff ./task.md`。Nakama 会建组、初始化，并把这份任务交给 Owner。需要 Advisor 时，把 `ow` 换成 `oaw`，并配置 Advisor 引擎。详见 [`up --roles` 与 `up --handoff`](docs/reference.zh-CN.md#用法)。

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
