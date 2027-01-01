# Using Nakama on Rex for iOS

[简体中文](rex-ios.zh-CN.md)

**Already have a team on your computer?** Connect to the same Rex Server with the same account on your iPhone. Open the original session and tap `O1` to give the Owner another task. If the server and member processes are still running, you can skip setup and initialization.

Your team and model settings stay on the server. There's nothing to install on your phone beyond Rex. If the blocks have their labels but only show shells, see [After a Rex Server restart](#after-a-rex-server-restart).

## First-time setup

1. **On the server**, follow the [Rex setup instructions](../README.md#use-in-rex), load `rex/nakama.lua` and run `rex config reload`. Mac keyboard shortcuts are optional.
2. **On your phone**, run `rex actions | grep nakama` in a terminal on that server. Look for `nakama_pick`, `nakama_panel`, `nakama_init` and `nakama_status`. If nothing appears, check the server, account and that account's `~/.config/rex/init.lua`.
3. **Choose your models.** Keep your desktop settings or [configure gateway aliases](guide.md#use-a-company-gateway-for-selected-members) on the server. Enter the alias on your phone for each member that needs it.

### Should you enable Remote Control?

Rex for iOS shows each block and floating terminal on its own page. With Remote Control off, swipe to the new page when prompted.

Enable **Settings → General → Remote Control** if you want `rex do nakama_…` to switch to the new page automatically. **This also lets other clients connected to the same server perform actions in Rex on your phone.** Leave it off if you prefer to swipe.

## Create a team from your phone

1. In an idle terminal block, use `cd` to enter your project directory. Keep this block open for initialization. Nakama calls it the *anchor*.
2. Run `rex do nakama_pick` to open team creation in a floating terminal. Choose models for the Owner, Workers and Advisors and enter the counts when prompted. Press Return to accept a displayed default, or enter `none` to skip Advisors. Check the directory and members, then enter `y` to confirm.
3. Check the new blocks (`O1`, `W1` and others) for sign-in or trust prompts. Once each member reports its status in Rex, return to the terminal from step 1 and run `rex do nakama_init`. Skip this step if initialization already ran automatically.
4. After initialization succeeds, give the Owner a task in `O1`. Run `rex do nakama_status` in the original terminal to check progress.

Running `rex do nakama_pick` again in the original terminal opens the team's management menu. Running `nakama pick` directly leaves out the anchor information supplied by the Rex action.

## Use the command palette to type less

Focus the original terminal, open **Command Palette** and search for `Nakama`. If the palette lists the server's custom actions, tap one below. Otherwise, use the corresponding terminal command.

| Task | Command palette | Terminal command |
| --- | --- | --- |
| Create or manage a team | Nakama: manage this team (create, add, replace, remove) | `rex do nakama_pick` |
| Open the team panel | Nakama: open the team panel | `rex do nakama_panel` |
| Initialize | Nakama: init | `rex do nakama_init` |
| Check status | Nakama: status | `rex do nakama_status` |

`rex do nakama_panel` switches only when an app is showing the original block, and on iPhone that needs Remote Control. Otherwise the command reports that the panel is in the session named `Nakama`; switch to it yourself.

See **Settings → Keyboard → Command Palette** for instructions on opening the palette. **Shortcut Groups** lets you customize the key bar. Direct bindings to server actions are unverified on iPhone. See [Rex iOS keyboard settings](https://www.superlogical.com/rex/docs/reference/ios-settings).

## After a Rex Server restart

If the blocks still have their labels but the members have returned to shells, run `nakama status` in the original terminal to find the team ID. Replace `<id>` below with that ID and run the read-only preflight.

```sh
nakama rebind --team <id> --preflight
```

Check the sessions and anchor, then rebind with the confirmation arguments requested by the preflight. See [Rex recovery details](reference.md#running-on-rex).
