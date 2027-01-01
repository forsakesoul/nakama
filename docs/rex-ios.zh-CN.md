# 在 iPhone 上用 Rex 操作 Nakama

[English](rex-ios.md)

**在电脑上已经建好组了？** 在 iPhone 上打开 Rex，用电脑上的账号连到同一台 Rex Server。打开原来的会话，点进 `O1` 分屏，就可以继续给 Owner 发任务。只要服务器和成员进程还在运行，就不用重新建组或初始化。

模型配置和编组都保存在服务器上。手机不用安装 Nakama。如果分屏还在，里面却只剩下 shell，先看 [Rex Server 重启后](#rex-server-重启后)。

## 第一次使用

1. **在服务器上配置。** 按 [Rex 安装说明](../README.zh-CN.md#在-rex-中使用)加载 `rex/nakama.lua`，执行 `rex config reload`。手机端不用绑定 Mac 快捷键。
2. **在手机上检查。** 打开这台服务器的 Rex 终端，运行 `rex actions | grep nakama`。能看到 `nakama_pick`、`nakama_panel`、`nakama_init`、`nakama_status` 就可以建组了。如果没有输出，核对服务器、登录账号和该账号的 `~/.config/rex/init.lua`。
3. **按需选择模型。** 可以沿用电脑上的模型。只有部分成员需要走公司网关时，先在服务器上[配置模型别名](guide.zh-CN.md#让部分成员使用公司的模型网关可选)，建组时在手机上填别名即可。

### 要不要打开 Remote Control？

Rex for iOS 把每个分屏和浮窗单独放在一页。默认可以按终端提示，滑到刚打开的浮窗。

如果希望运行 `rex do nakama_…` 后自动跳到浮窗，可以打开 **Settings → General → Remote Control**。**开启后，连到同一台服务器的其他客户端也能在你手机的 Rex 里执行操作。** 不需要自动跳转时可以保持关闭。

## 从手机建组

1. **进入项目目录。** 在空闲分屏里用 `cd` 进入项目目录。保留这个分屏，后面要回到这里初始化和管理编组。下文称它为锚点。
2. **选择成员。** 运行 `rex do nakama_pick`，在浮窗里进入建组，依次为 Owner、Worker 和 Advisor 选择模型，按提示填人数。按回车接受默认值，不需要 Advisor 就填 `none`。核对目录和成员后，输入 `y` 确认。
3. **初始化。** 切到 `O1`、`W1` 等新分屏，处理登录或信任提示。等各成员向 Rex 上报状态后，回到锚点运行 `rex do nakama_init`。如果已经自动初始化，跳过这一步。
4. **开始工作。** 在 `O1` 里给 Owner 发任务。想看进展时，回到锚点运行 `rex do nakama_status`。

要增减或替换成员，回到锚点再运行一次 `rex do nakama_pick`，就是这个编组的管理菜单。请保留 `rex do` 这一步，直接运行 `nakama pick` 会缺少 Rex 传入的锚点信息。

## 用命令面板减少输入

选中原终端，打开 **Command Palette**，搜索 `Nakama`。如果面板显示服务器的自定义动作，可直接点选下表中的条目。找不到时，使用右栏的终端命令。

| 操作 | 命令面板 | 终端命令 |
| --- | --- | --- |
| 建组或管理团队 | Nakama: manage this team (create, add, replace, remove) | `rex do nakama_pick` |
| 打开编组面板 | Nakama: open the team panel | `rex do nakama_panel` |
| 初始化 | Nakama: init | `rex do nakama_init` |
| 查看状态 | Nakama: status | `rex do nakama_status` |

`rex do nakama_panel` 只有在某个 App 正显示锚点分屏时才会自动切过去，iPhone 上还要打开 Remote Control。否则命令会提示面板在名为 `Nakama` 的会话里，请手动切换。

在 **Settings → Keyboard → Command Palette** 查看打开面板的方法。**Shortcut Groups** 可自定义键盘快捷组，能否直接绑定服务器动作尚未在 iPhone 上验证。详见 [Rex iOS 键盘设置](https://www.superlogical.com/rex/docs/reference/ios-settings)。

## Rex Server 重启后

分屏标签还在，成员却退回了 shell 时，先回到锚点运行 `nakama status`，找到编组 ID。把下面的 `<id>` 换成这个 ID，执行只读预检。

```sh
nakama rebind --team <id> --preflight
```

逐项核对会话和锚点。确认无误后，按预检提示给 `nakama rebind --team <id>` 加上确认参数再执行。详见 [Rex 恢复说明](reference.zh-CN.md#在-rex-上运行)。
