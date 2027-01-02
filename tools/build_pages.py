#!/usr/bin/env python3
"""Build docs/index.html (GitHub Pages) for Nakama.

Edit the copy in T or the styles below, then rerun this script and commit docs/index.html.
`--check` exits non-zero when the committed page is out of date instead of writing it.
Media URLs carry ?v=<first 8 hex of sha256> so a replaced file under the same name is not served from cache.
"""
import hashlib
import html
import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
OUT = ROOT / "docs/index.html"
REPO = "https://github.com/forsakesoul/nakama"
INSTALL = """herdr plugin install forsakesoul/nakama
cfg="$(herdr plugin config-dir forsakesoul.nakama)/config.local.json"
[ -e "$cfg" ] || [ -e "${cfg%/*}/config.json" ] || (umask 077 && mkdir -p "${cfg%/*}" && \\
  curl -fsSL https://raw.githubusercontent.com/forsakesoul/nakama/main/config.example.json -o "$cfg.tmp" && mv "$cfg.tmp" "$cfg")"""
KEYS = """[[keys.command]]
key = "prefix+u"
type = "plugin_action"
command = "forsakesoul.nakama.pick"

[[keys.command]]
key = "prefix+m"
type = "plugin_action"
command = "forsakesoul.nakama.panel"

[[keys.command]]
key = "prefix+i"
type = "plugin_action"
command = "forsakesoul.nakama.init\""""
REBIND = """nakama rebind --team <id> --preflight
nakama rebind --team <id> --confirm-anchor <terminal>"""

RELEASE_INSTALL = """arch="$(uname -m | sed 's/x86_64/amd64/')"
dir="$HOME/.local/share/nakama"
mkdir -p "$dir" "$HOME/.local/bin" && curl -fsSL "https://github.com/forsakesoul/nakama/releases/latest/download/nakama-darwin-$arch.tar.gz" | tar -xz -C "$dir" --strip-components=1
ln -sf "$dir/bin/nakama" "$HOME/.local/bin/nakama"
cfg="${XDG_CONFIG_HOME:-$HOME/.config}/nakama/config.local.json"
[ -e "$cfg" ] || (umask 077 && mkdir -p "${cfg%/*}" && cp "$dir/config.example.json" "$cfg")"""
REX_KEYS = """dofile(os.getenv("HOME") .. "/.local/share/nakama/rex/nakama.lua")
rex.bind("shift+cmd+u", "nakama_pick")
rex.bind("shift+cmd+i", "nakama_init")
rex.bind("shift+cmd+j", "nakama_panel")"""
REX_REBIND = """nakama rebind --all"""
ORCA_UP = """nakama up --owner <cc/model> --worker <codex/model:effort>
nakama init --team <id>"""
ORCA_CHANGE = """nakama add  --team <id> --engine <engine>
nakama swap --team <id> --role worker
nakama drop --team <id> --role worker"""
ORCA_AGAIN = """nakama down --team <id>
nakama up --owner <cc/model> --worker <codex/model:effort>"""
RUNTIMES = (("herdr", "Herdr"), ("rex", "Rex"), ("orca", "Orca"))

CHANGE = """nakama add   --team <id> --engine <engine>
nakama swap  --team <id> --role worker
nakama clean --team <id> --task <task_id>
nakama reopen <team id>
nakama report --team <id> --task <task_id>"""

T = {
"en": dict(
  docs="Docs", readme=f"{REPO}#readme", crumb="Multi-agent orchestration · Owner / Worker / Advisor",
  h1a="One pane.", h1b="A whole crew.", h1c="",
  lead=f"Give the Owner a task. Workers implement it, and Advisors can review the changes. Use Herdr or <a href='{REPO}/blob/main/docs/guide.md#running-on-rex'>Rex</a> for the full workflow. Run <code>nakama</code> to list every team on this machine and jump to one (jumping works on Rex and Herdr). The <a href='{REPO}/blob/main/docs/guide.md#running-on-orca-preview'>Orca preview</a> supports Codex and Claude Code.",
  cta_install="Install", rt_label="Runtime", cta_demo="Watch the demo", nav_restart="After a restart",
  video_note="121-second walkthrough · illustration, not a screen recording",
  steps_h="Install and create a team",
  s1=f"On macOS with Herdr 0.9.3+ and Go 1.24+, install the plugin and create a local config. No Go? Use the <a href='{REPO}#without-go-use-a-release-package'>release package</a>.",
  s2="Bind three keys in <code>~/.config/herdr/config.toml</code> (<code>prefix+m</code> opens the team panel), then <code>herdr server reload-config</code>.",
  s3=f"In a project pane press <kbd>prefix</kbd>+<kbd>u</kbd> and <a href='{REPO}/blob/main/docs/guide.md#configuration'>choose models</a>. Confirm the team, handle any sign-in prompts, then press <kbd>prefix</kbd>+<kbd>i</kbd> and give the Owner a task.",
  panel_h="Team panel", panel_p=f"Open it with <kbd>prefix</kbd>+<kbd>m</kbd> in Herdr or <kbd>shift</kbd>+<kbd>cmd</kbd>+<kbd>j</kbd> in Rex (macOS). It says first whether any team is waiting for you, then what each member is doing; press Enter to jump there. A system notification is raised when a message cannot reach a member because it is waiting for your answer, or by the optional scheduled check (<code>nakama watch install</code>, macOS); not in Rex when Nakama <a href='{REPO}/blob/main/docs/reference.md#system-notifications'>can tell you are looking</a> at that member. To turn off icons or animation, set <code>panel.icons</code> to <code>none</code> or <code>panel.motion</code> to <code>off</code> in your config.",
  bind_h="Teams started outside Git", bind_p="Run <code>nakama project bind --team &lt;ID&gt; --worktree &lt;DIR&gt;</code> yourself, in a terminal that belongs to no team. It shows what will change and asks before writing. Teams in that repository can then message each other and see each other's task names and progress. It grants no access to other repositories; you cannot switch repositories or unbind later.",
  crew_h="Who does what",
  owner_t="Owner · captain", owner_d="Plans the work, assigns each part and checks the results. Only makes small edits such as version or wording changes when no other work is underway.",
  worker_t="Worker · crew", worker_d="One to four Workers implement the changes. Each edits only assigned files and reports completion, blockers or low context.",
  advisor_t="Advisor · navigator", advisor_d="Up to four Advisors independently check the plan and review the changes.", optional="optional",
  rex1="On macOS, unpack the release package and create the config file, then edit <code>default_profile</code> in it to engines you have. <code>cc/…</code> engines need <code>alias cc=claude</code> first; team creation stops when <code>cc</code> is still the compiler or does not exist.",
  rex2="Append these lines to <code>~/.config/rex/init.lua</code> and run <code>rex config reload</code>.",
  rex3=f"In a project block press <kbd>shift</kbd>+<kbd>cmd</kbd>+<kbd>u</kbd> and choose engines. When the members are ready, go back to that block, press <kbd>shift</kbd>+<kbd>cmd</kbd>+<kbd>i</kbd> and give the Owner a task. <a href='{REPO}#use-in-rex'>Full steps</a>",
  orca1="Preview: Codex and Claude Code only. On macOS, unpack the release package and create the config file, then edit <code>default_profile</code> in it to engines you have. <code>cc/…</code> engines need <code>alias cc=claude</code> first; team creation stops when <code>cc</code> is still the compiler or does not exist.",
  orca2="In an Orca terminal, create the team from your project directory. Run the second command once the members appear, then give the Owner a task.",
  restart_h="Resume after a restart",
  rex_restart=f"After Rex restarts, run <code>Nakama: rebind</code> in a block of the team, read the preflight and confirm. Queued messages that <a href='{REPO}/blob/main/docs/reference.md#busy-recipients-and-delivery-status'>still qualify</a> then continue on their own. This restores every team that needs no extra confirmation:",
  orca_restart="The Orca preview cannot rebind. After a restart, take the team down and create it again.",
  rex_change="Press <kbd>shift</kbd>+<kbd>cmd</kbd>+<kbd>u</kbd> in any block of the team to add, remove or replace Workers and Advisors. <kbd>shift</kbd>+<kbd>cmd</kbd>+<kbd>j</kbd> opens the team panel. <code>nakama rest</code> ends idle Claude members and keeps their conversations; <code>nakama rest auto on</code> does it by idle time (off by default, macOS).",
  orca_change="Use the command line, and interrupt members by hand.",
  restart_p="After Herdr or your computer restarts, run the read-only preflight. Check each session and terminal ID. Run the second command with the confirmation arguments the preflight requests.",
  change_h="Change members during a task",
  change_p="Press <kbd>prefix</kbd>+<kbd>u</kbd> in a member pane to add, remove or replace Workers and Advisors. Stop the previous Worker before its replacement edits the same files. New members can read handoffs and reviews in the task directory. Use <code>clean</code> only when you want to delete the records. <code>reopen</code> finds a closed role again, and <code>report</code> sums up a task at delivery, with an estimated cost, a findings list and history. An optional scheduled check, <code>nakama watch install</code>, notifies you about stuck items (macOS).",
  why_h="Why “Nakama”",
  why_p="<em>Nakama</em> (仲間) is what Luffy calls his crew in <em>One Piece</em>: companions who each own part of the voyage. And like a Vivre Card pointing home, <code>nakama rebind</code> finds every member again after a storm.",
  lang_h="Your language", lang_p="CLI output and agent prompts in English and 中文 — set <code>NAKAMA_LANG</code>.",
  thanks="Runs in Herdr, Rex and Orca (preview) · video made with <a href=\"https://github.com/leeguooooo/motion-use\">motion-use</a> and Azure AI Speech · MIT License · not affiliated with <em>One Piece</em>, Eiichiro Oda, Shueisha or Toei Animation",
  copy="Copy", copied="Copied", video="nakama-usage-en"),
"zh": dict(
  docs="文档", readme=f"{REPO}/blob/main/README.zh-CN.md", crumb="AI 编程助手 · Owner / Worker / Advisor",
  h1a="一个项目，", h1b="多个助手分工做", h1c="。",
  lead=f"把需求告诉 Owner，由它拆分任务、验收结果。Worker 分头实现，需要独立审查时再加 Advisor。Herdr 和 <a href='{REPO}/blob/main/docs/guide.zh-CN.md#在-rex-中运行'>Rex</a> 支持完整流程；运行 <code>nakama</code> 可列出本机所有编组并跳过去（跳转支持 Rex 和 Herdr）。<a href='{REPO}/blob/main/docs/guide.zh-CN.md#在-orca-中运行预览'>Orca 预览版</a>只支持 Codex 和 Claude Code。",
  cta_install="安装", rt_label="运行环境", cta_demo="先看演示", nav_restart="重启后恢复",
  video_note="121 秒使用演示 · 动画示意",
  steps_h="安装并建组",
  s1=f"在 macOS 上安装插件并生成本地配置。需要 Herdr 0.9.3 及以上、Go 1.24 及以上。没有 Go 可以用<a href='{REPO}/blob/main/README.zh-CN.md#不装-go用发布包'>发布包</a>。",
  s2="把三个快捷键加到 <code>~/.config/herdr/config.toml</code>，保存后执行 <code>herdr server reload-config</code>（<code>prefix+m</code> 打开编组面板）。",
  s3=f"进入项目目录，按 <kbd>prefix</kbd>+<kbd>u</kbd> 在浮窗里<a href='{REPO}/blob/main/docs/guide.zh-CN.md#配置'>选模型</a>并确认。等成员启动、处理完授权提示后，按 <kbd>prefix</kbd>+<kbd>i</kbd> 初始化，再把任务交给 Owner。",
  panel_h="编组面板", panel_p=f"Herdr 里按 <kbd>prefix</kbd>+<kbd>m</kbd>，Rex 里按 <kbd>shift</kbd>+<kbd>cmd</kbd>+<kbd>j</kbd> 打开（macOS）。最先告诉你有没有编组在等你，再列出每个成员在做什么，回车就能跳过去。只有消息要送给正等你答复的成员、送不进去时，或装了定时检查（<code>nakama watch install</code>，macOS）时才弹系统通知；Rex 里<a href='{REPO}/blob/main/docs/reference.zh-CN.md#系统通知'>能确认你正看着</a>那个成员时不弹。不想要图标或动画，在配置里把 <code>panel.icons</code> 设为 <code>none</code>，或把 <code>panel.motion</code> 设为 <code>off</code>。",
  bind_h="从非 Git 目录启动的编组", bind_p="在不属于任何编组的终端里亲自运行 <code>nakama project bind --team &lt;ID&gt; --worktree &lt;工作树&gt;</code>。它先列出会发生的变化，确认后才写入。之后同一仓库的编组可以互发消息，也能看到彼此的任务名和进度。不授予任何跨仓权限，之后也不能换仓库或解绑。",
  crew_h="团队怎么分工",
  owner_t="Owner · 船长", owner_d="调研方案，给每个 Worker 划定任务范围，最后验收。只有在没有其他任务进行时，才会直接改版本号、文档措辞这类小地方。",
  worker_t="Worker · 船员", worker_d="1–4 个 Worker 分头写代码，各自只改分配给自己的文件。完成任务、遇到阻碍或上下文快用完时，主动向 Owner 汇报。",
  advisor_t="Advisor · 航海士", advisor_d="最多可以加 4 个 Advisor，独立检查方案和代码改动。", optional="可选",
  rex1="在 macOS 上解压发布包并创建配置文件，再把其中的 <code>default_profile</code> 改成你本机能用的引擎。用 <code>cc/…</code> 引擎要先定义 <code>alias cc=claude</code>；<code>cc</code> 仍是编译器或不存在时会停下。",
  rex2="把这几行追加到 <code>~/.config/rex/init.lua</code>，然后执行 <code>rex config reload</code>。",
  rex3=f"在项目 block 里按 <kbd>shift</kbd>+<kbd>cmd</kbd>+<kbd>u</kbd> 选引擎建组。成员就绪后回到这个 block，按 <kbd>shift</kbd>+<kbd>cmd</kbd>+<kbd>i</kbd> 初始化，再把任务交给 Owner。<a href='{REPO}/blob/main/README.zh-CN.md#在-rex-中使用'>完整步骤</a>",
  orca1="预览版，只支持 Codex 和 Claude Code。在 macOS 上解压发布包并创建配置文件，再把其中的 <code>default_profile</code> 改成你本机能用的引擎。用 <code>cc/…</code> 引擎要先定义 <code>alias cc=claude</code>；<code>cc</code> 仍是编译器或不存在时会停下。",
  orca2="在 Orca 终端里进入项目目录建组。成员出现后运行第二条命令，再把任务交给 Owner。",
  restart_h="重启后怎么继续",
  rex_restart=f"Rex 重启后，在编组的 block 里运行 <code>Nakama: rebind</code>，看过预检再确认。接回后，重启前排队、<a href='{REPO}/blob/main/docs/reference.zh-CN.md#收件人忙或消息没送达'>仍符合条件</a>的消息会自动继续送。下面这条命令一次接回所有不需要额外确认的编组：",
  orca_restart="Orca 预览版不支持重绑。重启后先解散编组，再重新建组。",
  rex_change="在编组的任一 block 里按 <kbd>shift</kbd>+<kbd>cmd</kbd>+<kbd>u</kbd>，增减或替换 Worker 和 Advisor。按 <kbd>shift</kbd>+<kbd>cmd</kbd>+<kbd>j</kbd> 打开编组面板。<code>nakama rest</code> 收起空闲的 Claude 成员并保留对话，<code>nakama rest auto on</code> 按空闲时长自动收起（默认关闭，macOS）。",
  orca_change="用命令行操作，需要中断成员时请手动进行。",
  restart_p="电脑或 Herdr 重启后，终端编号会变。先执行第一条命令做只读预检，核对成员会话和终端编号，再按提示补全第二条命令的确认参数，恢复原编组。",
  change_h="中途增减或替换成员",
  change_p="在成员 pane 里按 <kbd>prefix</kbd>+<kbd>u</kbd>，可以增减或替换 Worker 和 Advisor。替换 Worker 前，先确认原成员已经停止写入。新成员可以从任务目录里查看交接包和审查结论。确定要删除记录时才用 <code>clean</code>。关掉的角色用 <code>reopen</code> 找回，交付时用 <code>report</code> 汇总任务，含估算金额、问题清单与历史。需要的话用 <code>nakama watch install</code> 定时检查卡住的事项并通知你（仅 macOS）。",
  why_h="为什么叫 Nakama",
  why_p="<em>Nakama</em>（仲間）是《海贼王》里路飞对船员的称呼，意思是伙伴。船上每个人都有自己的分工，也信得过其他人。重启后，<code>nakama rebind</code> 就像漫画里的生命卡，帮你找回原来的伙伴。",
  lang_h="切换语言", lang_p="命令行和角色提示词默认跟随系统语言。要指定中文或英文，在启动运行环境的终端里设置 <code>NAKAMA_LANG=zh</code> 或 <code>NAKAMA_LANG=en</code>。",
  thanks="运行于 Herdr、Rex 和 Orca（预览） · 视频由 <a href=\"https://github.com/leeguooooo/motion-use\">motion-use</a> 与 Azure AI 语音制作 · MIT 许可证 · 与《海贼王》、尾田荣一郎、集英社及东映动画无关",
  copy="复制", copied="已复制", video="nakama-usage-zh"),
}

FONTS = "family=ZCOOL+KuaiLe&family=Permanent+Marker&family=Noto+Sans+SC:wght@400;700&family=JetBrains+Mono:wght@400;700"

THEME_CSS = """
:root{--bg:#f6eedb;--fg:#1d2a44;--sub:#5a5f6b;--line:#dccfae;--accent:#c8372d;--hi:#f2c230;--card:#fbf6e8;--link:#1f5ea8;--code:#16223b;--codefg:#ebe4d1;
--display:"ZCOOL KuaiLe","Chalkboard SE",cursive;--logo:"Permanent Marker",cursive;--body:"Noto Sans SC",-apple-system,"PingFang SC",sans-serif;--mono:"JetBrains Mono",ui-monospace,Menlo,monospace;--radius:14px}
body{background-image:radial-gradient(circle at 15% 8%,#fbf5e6 0,transparent 42%),radial-gradient(circle at 92% 75%,#eedfbd 0,transparent 46%)}
.brand{font-family:var(--logo);letter-spacing:.5px}.brand b{color:var(--accent);font-weight:400}
h1,h2{font-family:var(--display);font-weight:400}
h2::before{content:"";display:inline-block;width:20px;height:20px;margin-right:12px;border:3px solid var(--accent);border-radius:50%;vertical-align:-1px;box-shadow:inset 0 0 0 3px var(--bg),inset 0 0 0 6px var(--accent)}
.hi{background:linear-gradient(transparent 55%,var(--hi) 55%);padding:0 .1em}
.crumb{color:var(--accent)}
.btn.primary{background:var(--hi);border:2px solid var(--fg);color:var(--fg);box-shadow:3px 3px 0 var(--fg)}
.btn{border:2px solid var(--fg)}
.num{background:var(--accent);color:#fff8e7;border:3px double #fff8e7;box-shadow:0 0 0 2px var(--accent)}
.card{border:2px dashed #cbb98d;background:var(--card)}
.card.why{background:#fffaf0;border:2px solid var(--fg);position:relative;box-shadow:5px 5px 0 var(--hi);transform:rotate(-.6deg)}
.card.why::after{content:"";position:absolute;right:20px;top:-11px;width:72px;height:22px;background:#c8372d55;transform:rotate(4deg)}
.video{border:2px solid var(--fg);box-shadow:6px 6px 0 var(--hi)}
.langs button[aria-pressed=true]{background:var(--fg);color:var(--bg)}
"""

BASE_CSS = """
*{box-sizing:border-box}html{scroll-behavior:smooth}
body{margin:0;background:var(--bg);color:var(--fg);font:17px/1.75 var(--body)}
a{color:var(--link)}
.top{position:sticky;top:0;z-index:5;background:color-mix(in srgb,var(--bg) 88%,transparent);backdrop-filter:blur(8px);border-bottom:1px solid var(--line)}
.top .in{max-width:1200px;margin:0 auto;padding:12px 24px;display:flex;align-items:center;gap:18px}
.brand{font-size:24px;color:var(--fg);text-decoration:none}
.top nav{margin-left:auto;display:flex;align-items:center;gap:10px}
.top nav>a{color:var(--fg);text-decoration:none;font-size:15px;padding:6px 10px}
.langs{display:inline-flex;border:1px solid var(--line);border-radius:999px;overflow:hidden}
.langs button{font:600 13px var(--body);border:0;background:transparent;color:var(--sub);padding:6px 12px;cursor:pointer}
.langs button[aria-pressed=true]{background:var(--fg);color:var(--bg)}
main{max-width:1200px;margin:0 auto;padding:40px 24px 80px}
.hero{display:grid;grid-template-columns:minmax(0,1fr) minmax(0,1fr);gap:54px;align-items:center;padding:30px 0 36px}
.hero-copy{display:grid;gap:26px;min-width:0}
.crumb{font:600 13px var(--mono);text-transform:uppercase;letter-spacing:2px;margin:0}
h1{font-size:clamp(36px,4.5vw,60px);line-height:1.18;margin:6px 0 0}
.lead{font-size:17px;color:var(--sub);max-width:760px;margin:0}
.ctas{display:flex;gap:14px;flex-wrap:wrap}
.btn{display:inline-flex;align-items:center;gap:8px;padding:10px 22px;border-radius:999px;font-weight:700;text-decoration:none;color:var(--fg)}
.video{display:block;width:100%;border-radius:var(--radius);background:#000;margin-top:8px}
.note{color:var(--sub);font-size:14px;margin:10px 0 0}
section{margin-top:72px}
h2{font-size:clamp(26px,3.6vw,36px);margin:0 0 22px}
.steps{list-style:none;padding:0;margin:0;display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:28px}
.steps li{display:grid;grid-template-columns:36px minmax(0,1fr);gap:16px;align-items:start}
.steps li:last-child{grid-column:1/-1;padding:20px;border:1px dashed var(--line);border-radius:var(--radius);background:var(--card)}
.num{width:36px;height:36px;border-radius:50%;display:grid;place-items:center;font:800 17px var(--mono);margin-top:2px}
.steps p{margin:4px 0 12px}
.term{border-radius:12px;overflow:hidden;background:var(--code);color:var(--codefg)}
.term .bar{display:flex;align-items:center;gap:7px;padding:9px 12px;background:#ffffff0d}
.term .bar i{width:11px;height:11px;border-radius:50%;display:inline-block}
.term .bar i:nth-child(1){background:#ff5f57}.term .bar i:nth-child(2){background:#febc2e}.term .bar i:nth-child(3){background:#28c840}
.term .bar span{font:12px var(--mono);opacity:.6;margin-left:6px}
.term .bar button{margin-left:auto;font:12px var(--body);color:inherit;background:#ffffff14;border:1px solid #ffffff26;border-radius:6px;padding:2px 10px;cursor:pointer}
.term pre{margin:0;padding:14px 18px 16px;overflow-x:auto;font:14px/1.65 var(--mono)}
code{font-family:var(--mono);font-size:.9em}
kbd{font:600 .85em var(--mono);border:1px solid #bdb6a3;border-bottom-width:3px;border-radius:6px;padding:1px 7px;background:#fff}
.crew{display:grid;grid-template-columns:minmax(0,1fr);gap:14px}
.crew .card{display:grid;grid-template-columns:36px minmax(0,250px) minmax(0,1fr);align-items:center;gap:20px}
.crew .card h3{margin:0;font-size:17px}
.crew .card p{font-size:15px}
.role-index{font:16px var(--mono);color:var(--accent)}
.card{border-radius:var(--radius);padding:22px}
.card h3{margin:0 0 6px;font-size:19px}
.card p{margin:0;color:var(--sub)}
.tag{display:inline-block;font:600 12px var(--mono);border:1px solid currentColor;border-radius:999px;padding:0 8px;margin-left:6px;color:var(--accent);vertical-align:2px}
.two{display:grid;grid-template-columns:1.1fr 1fr;gap:24px;align-items:start}
.two p{margin:0 0 14px}
footer{margin-top:80px;padding-top:22px;border-top:1px solid var(--line);color:var(--sub);font-size:14px}
[data-l]{display:none}[data-l].on{display:revert}
.tabs{display:flex;gap:8px;flex-wrap:wrap;margin:0 0 22px}.tabs[hidden]{display:none}
.tabs button{font:700 15px var(--body);color:var(--fg);background:transparent;border:2px solid var(--fg);border-radius:999px;padding:6px 20px;cursor:pointer}
.tabs button[aria-selected=true]{background:var(--fg);color:var(--bg)}
.rt-jump{display:flex;gap:6px;align-self:center}.rt-jump a{font-size:14px;font-weight:700;color:var(--fg);text-decoration:none;border:2px solid var(--fg);border-radius:999px;padding:4px 14px}.rt-jump a:hover{color:var(--accent);border-color:var(--accent)}
.rt-name{margin:28px 0 14px;font-size:20px}.rt-panel[hidden]{display:none}.rt.js .rt-name{display:none}
.demo-link{align-self:center;color:var(--fg);font-size:15px;text-underline-offset:5px;padding:10px 0}
.demo-sheet{margin:0;min-width:0;padding:16px;background:var(--card);border:2px solid var(--fg);border-radius:var(--radius);box-shadow:5px 5px 0 var(--hi);transform:rotate(.5deg);position:relative}
.demo-sheet:before{content:"";position:absolute;right:24px;top:-12px;width:72px;height:22px;background:#c8372d55;transform:rotate(-4deg)}
.demo-label{display:flex;justify-content:space-between;font:11px var(--mono);color:var(--accent);letter-spacing:1px;margin:0 0 12px}
.demo-sheet .video{aspect-ratio:16/9;object-fit:contain;margin:0;border:0;box-shadow:none;border-radius:7px}
.demo-sheet .note{font-size:11px;margin:12px 0 0}
.chapter-nav{display:flex;flex-wrap:wrap;gap:10px 28px;border-top:1px solid var(--line);border-bottom:1px solid var(--line);padding:14px 0;margin-top:24px}
.chapter-nav a{font-size:14px;color:var(--fg);text-decoration:none;padding:4px 0}
.chapter-nav a:hover{color:var(--accent)}
.section-heading{display:flex;justify-content:space-between;align-items:baseline;gap:16px;border-bottom:2px solid var(--fg);padding-bottom:16px;margin-bottom:24px}
.section-heading h2{margin:0}.section-heading>span{font:10px var(--mono);color:var(--sub)}
.restart{padding:30px 0;border-top:1px dashed var(--line);border-bottom:1px dashed var(--line)}
.two>*{min-width:0}.two p{overflow-wrap:anywhere}
[id]{scroll-margin-top:90px}
a:focus-visible,button:focus-visible,video:focus-visible{outline:3px solid var(--link);outline-offset:4px}
@media (prefers-reduced-motion:reduce){html{scroll-behavior:auto}}
@media (max-width:900px){
  .hero{grid-template-columns:minmax(0,1fr);gap:32px}.demo-sheet{max-width:700px;width:100%;justify-self:center}
  .steps,.two{grid-template-columns:minmax(0,1fr)}.top nav>a.hide-s{display:none}
  .crew .card{grid-template-columns:28px minmax(0,210px) minmax(0,1fr);gap:16px}
}
@media (max-width:540px){
  main{padding:26px 20px 56px}.top .in{padding:12px 20px}.top nav{gap:4px}.top nav>a{font-size:12px;padding:6px}
  .langs button{padding:7px 9px}.hero{padding-top:12px}.hero-copy{gap:22px}.crumb{font-size:10px;letter-spacing:1px}
  .hero h1{font-size:36px}.demo-sheet{padding:12px}.chapter-nav{gap:10px 22px}
  section{margin-top:48px}.section-heading{display:block}.section-heading>span{display:block;margin-top:10px}
  h2{font-size:28px}.crew .card{grid-template-columns:24px minmax(0,1fr);gap:10px 12px;padding:18px}.crew .card p{grid-column:2}
  .steps li{grid-template-columns:30px minmax(0,1fr);gap:12px}.num{width:30px;height:30px;font-size:14px}
  .steps li:last-child{padding:16px}.term pre{font-size:12px;padding:12px}.two{gap:24px}
}
"""

def term(label, body, t):
    return (f'<div class="term"><div class="bar"><i></i><i></i><i></i><span>{label}</span>'
            f'<button type="button" class="cp">{t["copy"]}</button></div><pre>{html.escape(body)}</pre></div>')

# Content-hash query strings: Pages caches media for 10 min and browsers longer, so a replaced
# file under the same name would otherwise keep showing the old version.
VERSIONS = {}

def asset(media, name):
    v = VERSIONS.get(name)
    return f"{media}/{name}?v={v}" if v else f"{media}/{name}"

def steps(*items):
    return '<ol class="steps">' + "".join(
        f'<li><span class="num">{n}</span><div><p>{text}</p>{code}</div></li>' for n, (text, code) in enumerate(items, 1)) + "</ol>"

def install_panels(t):
    return (steps((t["s1"], term("bash", INSTALL, t)), (t["s2"], term("config.toml", KEYS, t)), (t["s3"], "")),
            steps((t["rex1"], term("bash", RELEASE_INSTALL, t)), (t["rex2"], term("init.lua", REX_KEYS, t)), (t["rex3"], "")),
            steps((t["orca1"], term("bash", RELEASE_INSTALL, t)), (t["orca2"], term("bash", ORCA_UP, t))))

def two(text, code):
    return f'<div class="two"><div><p>{text}</p></div><div>{code}</div></div>'

def restart_panels(t):
    return (two(t["restart_p"], term("bash", REBIND, t)), two(t["rex_restart"], term("bash", REX_REBIND, t)),
            two(t["orca_restart"], term("bash", ORCA_AGAIN, t)))

def change_panels(t):
    return (two(t["change_p"], term("bash", CHANGE, t)), two(t["rex_change"], ""), two(t["orca_change"], term("bash", ORCA_CHANGE, t)))

# 没有 JS 时三份内容带标题依次显示；有 JS 时标题隐藏，改由标签切换。
def runtime_tabs(kind, lang, label, panels):
    tabs = "".join(f'<button type="button" role="tab" id="tab-{kind}-{lang}-{key}" aria-controls="panel-{kind}-{lang}-{key}" data-rt="{key}">{name}</button>'
                   for key, name in RUNTIMES)
    body = "".join(f'<div class="rt-panel" id="panel-{kind}-{lang}-{key}" data-rt="{key}"><h3 class="rt-name">{name}</h3>{content}</div>'
                   for (key, name), content in zip(RUNTIMES, panels))
    return f'<div class="rt"><div class="tabs" role="tablist" aria-label="{label}" hidden>{tabs}</div>{body}</div>'

def runtime_links(lang):
    return "".join(f'<a href="#panel-install-{lang}-{key}">{name}</a>' for key, name in RUNTIMES)

def section_for(lang, t, media):
    return f"""
<div data-l="{lang}">
  <div class="hero">
    <div class="hero-copy">
    <p class="crumb">{t['crumb']}</p>
    <h1>{t['h1a']}<br><span class="hi">{t['h1b']}</span>{t['h1c']}</h1>
    <p class="lead">{t['lead']}</p>
    <div class="ctas"><a class="btn primary" href="#install-{lang}">{t['cta_install']} ↗</a><span class="rt-jump" role="group" aria-label="{t['rt_label']}">{runtime_links(lang)}</span><a class="demo-link" href="#demo-{lang}">{t['cta_demo']} ↓</a></div>
    </div>
    <figure class="demo-sheet" id="demo-{lang}">
    <div class="demo-label"><span>NAKAMA / FIELD LOG</span><span>01</span></div>
    <video class="video" aria-label="{t['cta_demo']}" controls preload="metadata" playsinline poster="{asset(media, t['video'] + '.png')}" src="{asset(media, t['video'] + '.mp4')}"></video>
    <figcaption class="note">{t['video_note']}</figcaption>
    </figure>
  </div>
  <nav class="chapter-nav" aria-label="{t['docs']}">
    <a href="#crew-{lang}">{t['crew_h']}</a>
    <a href="#install-{lang}">{t['cta_install']}</a>
    <a href="#restart-{lang}">{t['nav_restart']}</a>
    <a href="#team-panel-{lang}">{t['panel_h']}</a>
  </nav>
  <section id="crew-{lang}">
    <div class="section-heading"><h2>{t['crew_h']}</h2><span>OWNER / WORKER / ADVISOR</span></div>
    <div class="crew">
      <div class="card"><span class="role-index">01</span><h3>{t['owner_t']}</h3><p>{t['owner_d']}</p></div>
      <div class="card"><span class="role-index">02</span><h3>{t['worker_t']}</h3><p>{t['worker_d']}</p></div>
      <div class="card"><span class="role-index">03</span><h3>{t['advisor_t']}<span class="tag">{t['optional']}</span></h3><p>{t['advisor_d']}</p></div>
    </div>
  </section>
  <section id="install-{lang}" class="installation">
    <h2>{t['steps_h']}</h2>
    {runtime_tabs("install", lang, t["rt_label"], install_panels(t))}
  </section>
  <section class="restart" id="restart-{lang}">
    <h2>{t['restart_h']}</h2>
    {runtime_tabs("restart", lang, t["rt_label"], restart_panels(t))}
  </section>
  <section class="restart" id="change-{lang}">
    <h2>{t['change_h']}</h2>
    {runtime_tabs("change", lang, t["rt_label"], change_panels(t))}
  </section>
  <section class="two" id="team-panel-{lang}">
    <div><h2>{t['panel_h']}</h2><p>{t['panel_p']}</p></div>
    <div id="bind-{lang}"><h2>{t['bind_h']}</h2><p>{t['bind_p']}</p></div>
  </section>
  <section class="two">
    <div class="card why"><h2>{t['why_h']}</h2><p>{t['why_p']}</p></div>
    <div><h2>{t['lang_h']}</h2><p>{t['lang_p']}</p></div>
  </section>
  <footer>{t['thanks']}</footer>
</div>"""

def page(media):
    secs = "".join(section_for(l, T[l], media) for l in ("en", "zh"))
    docs_links = "".join(f'<a class="hide-s" data-l="{l}" href="{T[l]["readme"]}">{T[l]["docs"]}</a>' for l in T)
    copy_txt = json.dumps({l: [T[l]["copy"], T[l]["copied"]] for l in T}, ensure_ascii=False)
    return f"""<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<link rel="canonical" href="https://nakama.forsakesoul.cc/">
<script>location.replace("https://nakama.forsakesoul.cc/" + location.hash)</script>
<noscript><meta http-equiv="refresh" content="0;url=https://nakama.forsakesoul.cc/"></noscript>
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Nakama — role-based multi-agent teams for coding agents</title>
<meta name="description" content="Role-based Owner / Worker / Advisor orchestration for AI coding teams. Runs in Herdr and Rex (supported) and Orca (preview).">
<link rel="preconnect" href="https://fonts.googleapis.com"><link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
<link rel="stylesheet" href="https://fonts.googleapis.com/css2?{FONTS}&display=swap">
<style>{BASE_CSS}{THEME_CSS}</style>
<noscript><style>[data-l="en"]{{display:revert}}</style></noscript>
</head>
<body>
<div class="top"><div class="in">
  <a class="brand" href="#">Naka<b>ma</b></a>
  <nav>{docs_links}<a href="{REPO}">GitHub</a>
    <span class="langs" role="group" aria-label="Language"><button type="button" data-set="en">EN</button><button type="button" data-set="zh">中</button></span>
  </nav>
</div></div>
<main>{secs}</main>
<script>
const COPY = {copy_txt}, langs = ["en", "zh"];
let cur = "en";
function pick(l, keep) {{
  if (!langs.includes(l)) l = "en";
  cur = l;
  document.documentElement.lang = l === "zh" ? "zh-CN" : l;
  document.querySelectorAll("[data-l]").forEach((e) => {{
    const on = e.dataset.l === l;
    e.classList.toggle("on", on);
    if (!on) e.querySelectorAll("video").forEach((v) => v.pause());
  }});
  document.querySelectorAll(".langs button").forEach((b) => b.setAttribute("aria-pressed", String(b.dataset.set === l)));
  if (!keep) history.replaceState(null, "", "#" + l);
}}
document.querySelectorAll(".langs button").forEach((b) => b.addEventListener("click", () => pick(b.dataset.set)));
document.querySelectorAll(".cp").forEach((b) => b.addEventListener("click", async () => {{
  const pre = b.closest(".term").querySelector("pre");
  try {{ await navigator.clipboard.writeText(pre.textContent); }}
  catch {{ getSelection().selectAllChildren(pre); return; }}  // no clipboard access: leave the command selected for manual copy
  b.textContent = COPY[cur][1];
  setTimeout(() => (b.textContent = COPY[cur][0]), 1400);
}}));
// One runtime choice drives all three tab groups. Without JS every panel stays visible.
function runtime(rt) {{
  document.querySelectorAll(".rt [role=tab]").forEach((b) => {{
    const on = b.dataset.rt === rt;
    b.setAttribute("aria-selected", String(on));
    b.tabIndex = on ? 0 : -1;
  }});
  document.querySelectorAll(".rt-panel").forEach((p) => (p.hidden = p.dataset.rt !== rt));
}}
document.querySelectorAll(".rt").forEach((g) => {{
  g.classList.add("js");
  g.querySelector(".tabs").hidden = false;
  g.querySelectorAll(".rt-panel").forEach((p) => {{
    p.setAttribute("role", "tabpanel");
    p.setAttribute("aria-labelledby", p.id.replace("panel-", "tab-"));
  }});
  const tabs = [...g.querySelectorAll("[role=tab]")];
  tabs.forEach((b, i) => {{
    b.addEventListener("click", () => runtime(b.dataset.rt));
    b.addEventListener("keydown", (e) => {{
      const next = {{ ArrowRight: i + 1, ArrowLeft: i - 1, Home: 0, End: tabs.length - 1 }}[e.key];
      if (next === undefined) return;
      e.preventDefault();
      const t = tabs[(next + tabs.length) % tabs.length];
      runtime(t.dataset.rt);
      t.focus();
    }});
  }});
}});
runtime("herdr");
// #panel-install-<lang>-<runtime> opens that language and tab, then shows the install section.
function jump(hash) {{
  const m = hash.match(/^#panel-install-(en|zh)-(herdr|rex|orca)$/);
  if (!m) return false;
  pick(m[1], true);
  runtime(m[2]);
  document.getElementById("install-" + m[1]).scrollIntoView();
  document.getElementById("tab-install-" + m[1] + "-" + m[2]).focus({{ preventScroll: true }});
  return true;
}}
document.querySelectorAll(".rt-jump a").forEach((a) => a.addEventListener("click", (e) => {{
  e.preventDefault();
  history.replaceState(null, "", a.hash);
  jump(a.hash);
}}));
// A fragment is a language code (#zh) or ends with one (#install-zh): show that language and keep the fragment.
function langOf(h) {{ const m = h.match(/(?:^|-)([a-z]{{2}})$/); return m && langs.includes(m[1]) ? m[1] : null; }}
addEventListener("hashchange", () => {{ const h = location.hash.slice(1), l = langOf(h); if (!jump(location.hash) && l) pick(l, h !== l); }});
const h = location.hash.slice(1), hl = langOf(h);
if (!jump(location.hash)) pick(hl || (navigator.language || "en").slice(0, 2).toLowerCase(), !!hl && h !== hl);
// Fonts and the video can move the section after the first scroll. Once the reader has scrolled or clicked, leave them.
else {{
  let touched = false;
  ["wheel", "touchstart", "pointerdown", "keydown"].forEach((t) => addEventListener(t, () => {{ touched = true; }}, {{ once: true, passive: true }}));
  addEventListener("load", () => {{ if (!touched) jump(location.hash); }});
}}
</script>
</body>
</html>
"""

if __name__ == "__main__":
    for f in sorted((OUT.parent / "media").iterdir()):
        VERSIONS[f.name] = hashlib.sha256(f.read_bytes()).hexdigest()[:8]
    html_text = page("media")
    if "--check" in sys.argv:
        if not OUT.exists() or OUT.read_text() != html_text:
            sys.exit("docs/index.html is out of date; run python3 tools/build_pages.py")
        print("docs/index.html is up to date")
    else:
        OUT.write_text(html_text)
        print(f"wrote {OUT.relative_to(ROOT)}")
