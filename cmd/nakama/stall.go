package main

import (
	"path/filepath"
	"time"
)

// stallEligible 只决定是否检查停滞：身份漂移或候选绑定时只给既有的 bindingHint，不叠加停滞与恢复建议。
func stallEligible(kind, st, label, mark string, idle bool) bool {
	return idle && (kind == "worker" || kind == "advisor") && (st == "idle" || st == "done") && label == "bound" && mark == ""
}

// stallThreshold 是空闲成员仍有未结请求多久后标为停滞；包级变量以便测试缩短。不做配置键。
var stallThreshold = 10 * time.Minute

// oldestWaiting 返回发给成员 member 的最早未结请求（已送达、需要答复、仍 WAITING），以及它的起算时刻：
// 请求送达时间；若请求已被一次恢复控制推进，则取该已消费恢复控制的送达时间。只读。
// 成员已回过这条或更晚的请求（见 answers.spent）的不算。
func (a *app) oldestWaiting(t *Team, member string) (req string, since time.Time, ok bool) {
	var said answers
	type waiting struct {
		req string
		at  time.Time
	}
	var open []waiting
	for _, task := range a.taskNames(t) {
		rows := a.reads.rows(filepath.Join(t.TaskDir, task))
		at := rowTimes(rows)
		said.read(task, rows, at)
		last, order, delivered := indexLedger(rows)
		for _, r := range order {
			m := last[r].message
			if m.To != member || m.Delivery != "SENT" || m.Fields["reply"] == "" || m.Fields["status"] != "" || m.Fields["resumes"] != "" {
				continue
			}
			state, resume := replyStateResume(r, last, delivered, "WAITING")
			when, row := m.At, last[r].deliveredFrom
			if resume.Req != "" {
				when, row = resume.At, resume.deliveredFrom
			}
			ts, err := time.Parse(time.RFC3339, when)
			if err != nil {
				continue
			}
			said.ask(r, member, ledgerPos{ts, task, row})
			if state == "WAITING" {
				open = append(open, waiting{r, ts})
			}
		}
	}
	spent := said.spent()
	for _, w := range open {
		if !spent[w.req] && (!ok || w.at.Before(since)) {
			req, since, ok = w.req, w.at, true
		}
	}
	return req, since, ok
}

// stalledFor 判定停滞：起点取 max(读数 mtime, 最早未结请求的起算时刻)，mtime 不可得时只用后者。
// 刚派发的新请求不会因为成员早已空闲而误报。
func (a *app) stalledFor(t *Team, member string, mtime, now time.Time) (req string, idle time.Duration, ok bool) {
	req, since, found := a.oldestWaiting(t, member)
	if !found {
		return "", 0, false
	}
	if mtime.After(since) {
		since = mtime
	}
	if d := now.Sub(since); d >= stallThreshold {
		return req, d, true
	}
	return "", 0, false
}
