package main

// 常驻面板每分钟调一次的检查入口。面板文件不在这里：接线时传入它缓存的成员状态。

import (
	"errors"
	"os"
	"slices"
	"time"
)

// idleMember 是面板缓存里一个空闲的成员：Since 为面板第一次看到它 idle/done 的时间。
type idleMember struct {
	Team, Member string
	Since        time.Time
}

// autoRestResult 是一次检查的结果。
type autoRestResult struct {
	Prompt    bool         // 开关关着且从没问过：提示“按键打开 / 不再提示”，用 answerRestAutoPrompt 记下
	Reminders []idleMember // 空闲满阈值但不是父进程启动的：提示“手动收起再唤醒一次后支持”
	Tried     *idleMember  // 本次尝试收起的成员
	Err       error        // 没收成的原因
}

const autoRetryAfter = time.Hour

// autoRestCheck：本地缓存里没有候选时不问宿主；一次只收一个，失败的成员 1 小时内不再试。
func (a *app) autoRestCheck(members []idleMember, now time.Time) autoRestResult {
	var out autoRestResult
	s, err := a.readRestAuto()
	if err != nil {
		out.Err = err
		return out
	}
	slices.SortFunc(members, func(x, y idleMember) int { return x.Since.Compare(y.Since) })
	for _, m := range members {
		threshold, wanted := autoThreshold(s, m.Member)
		if !wanted || m.Since.IsZero() || now.Sub(m.Since) < threshold {
			continue
		}
		if !s.Enabled {
			out.Prompt = !s.Asked
			return out
		}
		key := m.Team + "/" + m.Member
		if at, ok := a.autoFailed[key]; ok && now.Sub(at) < autoRetryAfter {
			continue
		}
		t, err := a.st.load(m.Team)
		if err != nil {
			continue
		}
		r := t.role(m.Member)
		if r == nil || r.Rest != nil || r.Identity == nil || !restEngine(r.Engine) || aliasReason(r.Engine) != "" {
			continue
		}
		if _, err := os.Stat(a.engineFile(r.Identity.PaneID, ".json")); errors.Is(err, os.ErrNotExist) || !autoEngine(r.Engine) {
			out.Reminders = append(out.Reminders, m)
			continue
		}
		if out.Tried != nil {
			continue
		}
		out.Tried = &idleMember{m.Team, m.Member, m.Since}
		began := time.Now()
		if out.Err = a.restMemberAs(m.Team, m.Member, true); out.Err != nil {
			if a.autoFailed == nil {
				a.autoFailed = map[string]time.Time{}
			}
			a.autoFailed[key] = now.Add(time.Since(began)) // 从失败那一刻算
		}
	}
	return out
}
