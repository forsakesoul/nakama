package rex

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// waitFake 是一个 block 的 Rex：records 决定每次读状态的结果，nil 表示读不到。
func waitFake(records func(session string) []any) Runtime {
	session := "S1"
	now := time.Unix(1000, 0)
	return Runtime{
		Getenv: func(string) string { return "" },
		Pace:   &Pace{Max: time.Second, Now: func() time.Time { return now }, Sleep: func(d time.Duration) { now = now.Add(d); session = "S2" }},
		Exec: func(_ []byte, args ...string) ([]byte, int) {
			line := strings.Join(args[1:], " ")
			var v any = map[string]any{}
			switch {
			case strings.HasPrefix(line, "api call target.resolve "):
				v = map[string]any{"results": []any{map[string]any{"query": "B1", "status": "resolved",
					"target": map[string]string{"kind": "block", "session_id": session, "window_id": "W1", "block_id": "B1"}}}}
			case strings.HasSuffix(line, " program_status"):
				at := "S1"
				if strings.Contains(line, "-s S2") {
					at = "S2"
				}
				r := records(at)
				if r == nil {
					return nil, 1
				}
				v = map[string]any{"records": r}
			}
			b, _ := json.Marshal(v)
			return b, 0
		},
	}
}

func record(state string) []any {
	return []any{map[string]any{"app": "claude-code", "state": state, "updated_at": "t", "owner": map[string]int{"pid": 1}}}
}

// 读不到时重新定位：block 移走后在新会话读到目标状态。
func TestWaitRelocatesWhenUnreadable(t *testing.T) {
	reads := 0
	r := waitFake(func(session string) []any {
		reads++
		switch {
		case session == "S2":
			return record("done")
		case reads == 1:
			return record("working")
		}
		return nil
	})
	if !r.Wait("B1", time.Minute, "done") {
		t.Fatal("没有跟到新位置")
	}
}

// 连续两次读得到却没有记录就返回，不等到超时。
func TestWaitReturnsWhenRecordGone(t *testing.T) {
	reads := 0
	r := waitFake(func(string) []any {
		if reads++; reads == 1 {
			return record("working")
		}
		return []any{}
	})
	if r.Wait("B1", time.Hour, "done") {
		t.Fatal("没有记录却算到达")
	}
	if reads != 3 {
		t.Fatalf("读了 %d 次", reads)
	}
}
