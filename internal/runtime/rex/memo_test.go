package rex

import "testing"

// 同一次采集里相同的 block 查询只起一个子进程；失败的不记，列举不记。
func TestMemoized(t *testing.T) {
	calls, code := 0, 1
	r := Runtime{Exec: func([]byte, ...string) ([]byte, int) { calls++; return []byte("{}"), code }}.Memoized()
	ask := func(args ...string) { r.run(nil, args...) }
	ask("block", "call", "-b", "B1", "program_status")
	code = 0
	for range 3 {
		ask("block", "call", "-b", "B1", "program_status")
	}
	ask("block", "call", "-b", "B2", "program_status")
	ask("api", "call", "session.list")
	ask("api", "call", "session.list")
	if calls != 5 {
		t.Fatal(calls)
	}
}
