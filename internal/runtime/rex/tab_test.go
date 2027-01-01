package rex

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTabOfAndRenameTab(t *testing.T) {
	name, sent := "Window 3cfeb9fb", []string{}
	r := Runtime{Getenv: func(string) string { return "" }, Exec: func(_ []byte, args ...string) ([]byte, int) {
		line := strings.Join(args[1:], " ")
		switch {
		case strings.HasPrefix(line, "api call target.resolve "):
			return []byte(noResolve), exitNotFound
		case line == "api call session.list":
			return []byte(`{"sessions":[{"session_id":"session:s"}]}`), 0
		case strings.HasSuffix(line, "session.list_blocks"):
			return []byte(`{"blocks":[{"block_id":"block:b","window_id":"window:0000-3cfeb9fb"}]}`), 0
		case line == "window ls -s session:s --json":
			out, _ := json.Marshal(map[string]any{"windows": []map[string]string{{"window_id": "window:0000-3cfeb9fb", "label": name}}})
			return out, 0
		case strings.Contains(line, "session.set_window_label"):
			sent = append(sent, args[len(args)-1])
			return []byte(`{"revision":1}`), 0
		}
		return nil, 1
	}}
	c, id, label, err := r.TabOf("block:b")
	if err != nil || c != "session:s" || id != "window:0000-3cfeb9fb" || label != "" {
		t.Fatalf("默认名应为空：%q %q %q %v", c, id, label, err)
	}
	name = "api"
	if _, _, label, _ = r.TabOf("block:b"); label != "api" {
		t.Fatalf("label = %q", label)
	}
	if _, _, _, err := r.TabOf("block:none"); err == nil {
		t.Fatal("找不到 block 应报错")
	}
	if r.RenameTab(c, id, " ") == nil {
		t.Fatal("空名应拒绝")
	}
	if err := r.RenameTab(c, id, "-x"); err != nil || len(sent) != 1 || !strings.Contains(sent[0], `"label":"-x"`) {
		t.Fatalf("RenameTab: %v %v", err, sent)
	}
}
