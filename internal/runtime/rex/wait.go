package rex

import "time"

// paceQuick 是一次等待开头保持灵敏的时长。
const paceQuick = 2 * time.Second

// wakeEvery 是两次问询之间查本地唤醒条件的最长间隔。
const wakeEvery = 2 * time.Second

// Pace 是一次等待的问询节奏，同一次等待里跨多次 Wait 保留。Now、Sleep 为空时用真实时钟。
type Pace struct {
	Max   time.Duration // 开头之后两次问询的最长间隔
	Now   func() time.Time
	Sleep func(time.Duration)
	start time.Time
}

func (p *Pace) now() time.Time {
	if p == nil || p.Now == nil {
		return time.Now()
	}
	return p.Now()
}

// pause 睡到下一次问询，不越过 deadline；wake 命中时提前返回 true。
func (p *Pace) pause(quick time.Duration, deadline time.Time, wake func() bool) bool {
	now, d := p.now(), quick
	if p != nil {
		if p.start.IsZero() {
			p.start = now
		}
		if now.Sub(p.start) >= paceQuick {
			d = max(d, p.Max)
		}
	}
	if d = min(d, deadline.Sub(now)); d <= 0 {
		return false
	}
	sleep := time.Sleep
	if p != nil && p.Sleep != nil {
		sleep = p.Sleep
	}
	if wake == nil {
		sleep(d)
		return false
	}
	for d > 0 {
		step := min(d, wakeEvery)
		sleep(step)
		if d -= step; wake() {
			return true
		}
	}
	return false
}
