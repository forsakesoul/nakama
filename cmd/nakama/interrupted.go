package main

// 接回之后列出被打断的活：这次接回的成员手上已送达、还没回报的请求。只提示，不补发。

// rexReconnected 是这次接回的成员：运行过恢复命令的，加上提交的重绑记录里换了 terminal 的。
func rexReconnected(t *Team, resumed map[string]int, since int) map[string]bool {
	out := map[string]bool{}
	for k := range resumed {
		out[k] = true
	}
	for _, rec := range t.Rebinds[min(since, len(t.Rebinds)):] {
		for _, s := range rec.Steps {
			if rec.Result == "committed" && s.Old.TerminalID != s.New.TerminalID {
				out[s.Role] = true
			}
		}
	}
	return out
}

// reportInterrupted 用面板摘要里归旧折叠之前的 WAITING 集合。
func (a *app) reportInterrupted(t *Team, members map[string]bool) {
	if len(members) == 0 {
		return
	}
	b := a.buildBrief(t)
	head := false
	for _, k := range t.members() {
		if !members[k] {
			continue
		}
		for _, h := range b.waiting[k] {
			if !head {
				head = true
				a.outf("%s", L("接回前已送达、还没回报的请求（成员可能停在半途）：\n"))
			}
			a.outf("  %s  %s  %s\n", k, h.req, h.title)
		}
	}
	if !b.complete {
		a.outf("%s", L("台账没有读全，被打断的请求可能不止这些。\n"))
	}
}
