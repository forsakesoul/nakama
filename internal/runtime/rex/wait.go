package rex

import "time"

// paceQuick 是一次等待开头保持灵敏的时长。
const paceQuick = 2 * time.Second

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

// pause 睡到下一次问询，不越过 deadline。
func (p *Pace) pause(quick time.Duration, deadline time.Time) {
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
		return
	}
	if p != nil && p.Sleep != nil {
		p.Sleep(d)
		return
	}
	time.Sleep(d)
}
