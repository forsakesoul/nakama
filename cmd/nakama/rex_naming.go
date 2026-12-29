package main

// Rex 的 session 命名让 agent 在会话开始与压缩恢复后改 session 名，会盖掉用户起的名字。
// Nakama 只提醒，不改用户的 Rex 设置。

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

// rexHarness 把引擎启动器对应到 rex skill status 里的 agent id；没有对应项的引擎 Rex 不装命名提示。
var rexHarness = map[string]string{"cc": "claude", "ccenv": "claude", "codex": "codex", "pi": "pi"}

// 建组已经完成，提醒读得慢就放弃。测试缩短。
var namingTimeout = 3 * time.Second

// rexNamingHint 读不到设置时安静返回，只写 stderr。
func (a *app) rexNamingHint(t *Team) {
	host, ok := a.rt.(rex.Runtime)
	if !ok {
		return
	}
	on, ok := host.WithDeadline(time.Now().Add(namingTimeout)).SessionNaming()
	if !ok {
		return
	}
	var named []string
	for _, k := range t.members() {
		eng, _ := parseEngine(t.role(k).Engine)
		if id := rexHarness[eng.launcher]; on[id] && !slices.Contains(named, id) {
			named = append(named, id)
		}
	}
	if len(named) > 0 {
		fmt.Fprintf(a.stderr, L("提示：Rex 给 %s 开启了 session 命名，成员可能改掉你起的 session 名。关闭：rex skill setup --session-naming=false\n"), strings.Join(named, ", "))
	}
}
