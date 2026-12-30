package herdr

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeHerdr 按前两个参数返回固定输出，并把全部参数逐行记入返回的日志文件。
func fakeHerdr(t *testing.T, cases string) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s|' \"$a\"; done >>'" + log + "'\necho >>'" + log + "'\ncase \"$1 $2\" in\n" + cases + "\n*) exit 1 ;;\nesac\n"
	bin := filepath.Join(dir, "herdr")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_BIN_PATH", bin)
	return log
}

func logged(t *testing.T, log string) string {
	t.Helper()
	b, _ := os.ReadFile(log)
	return string(b)
}

func TestTabOfAndRename(t *testing.T) {
	log := fakeHerdr(t, `"pane get") echo '{"result":{"pane":{"pane_id":"w1:p3","tab_id":"w1:t3","workspace_id":"w1"}}}' ;;
"tab list") echo '{"result":{"tabs":[{"tab_id":"w1:t1","label":"api"},{"tab_id":"w1:t3","label":"2","number":3}]}}' ;;
"tab rename") : ;;`)
	// 关掉前面的 tab 后，未命名 tab 的默认名是序位而不是 number。
	c, id, label, err := Runtime{}.TabOf("w1:p3")
	if err != nil || c != "" || id != "w1:t3" || label != "" {
		t.Fatalf("TabOf = %q %q %q %v", c, id, label, err)
	}
	for _, bad := range []string{"", "  "} {
		if (Runtime{}).RenameTab("", id, bad) == nil {
			t.Fatalf("空名 %q 应拒绝", bad)
		}
	}
	if err := (Runtime{}).RenameTab("", id, "-x"); err != nil {
		t.Fatal(err)
	}
	if got := logged(t, log); strings.Count(got, "tab|rename|") != 1 || !strings.Contains(got, "tab|rename|w1:t3|-x|\n") {
		t.Fatalf("argv:\n%s", got)
	}
}

func TestWorkspaceOps(t *testing.T) {
	log := fakeHerdr(t, `"workspace create") echo '{"result":{"workspace":{"workspace_id":"w2"},"root_pane":{"pane_id":"w2:p1"}}}' ;;
"pane list") [ "$4" = closed ] && { echo '{"error":{"code":"workspace_not_found"}}' >&2; exit 1; }; [ "$4" = w2 ] || exit 1; echo '{"result":{"panes":[{"pane_id":"w2:p1"}]}}' ;;
"workspace close") echo '{"error":{"code":"workspace_not_found"}}' >&2; exit 1 ;;
"agent focus") : ;;`)
	h := Runtime{}
	ws, pane, err := h.NewWorkspace("", "/x")
	if err != nil || ws != "w2" || pane != "w2:p1" {
		t.Fatalf("NewWorkspace = %q %q %v", ws, pane, err)
	}
	if got := logged(t, log); got != "workspace|create|--cwd|/x|--no-focus|\n" {
		t.Fatalf("argv = %q", got)
	}
	if ids, ok := h.WorkspacePanes("w2"); !ok || !slices.Equal(ids, []string{"w2:p1"}) {
		t.Fatalf("WorkspacePanes = %v %v", ids, ok)
	}
	if _, ok := h.WorkspacePanes("gone"); ok {
		t.Fatal("读不到应为 false")
	}
	if ids, ok := h.WorkspacePanes("closed"); !ok || len(ids) != 0 {
		t.Fatalf("已关掉的应为空且读到：%v %v", ids, ok)
	}
	if err := h.CloseWorkspace("w2"); err == nil || !strings.Contains(err.Error(), "workspace_not_found") {
		t.Fatalf("CloseWorkspace = %v", err)
	}
	if err := h.FocusAgent("a"); err != nil {
		t.Fatal(err)
	}
}

func TestNewWorkspaceHalfKnown(t *testing.T) {
	fakeHerdr(t, `"workspace create") echo '{"result":{"workspace":{"workspace_id":"w9"}}}' ;;`)
	if ws, _, err := (Runtime{}).NewWorkspace("l", "/x"); err == nil || ws != "w9" {
		t.Fatalf("认不全时应带回 workspace 与错误：%q %v", ws, err)
	}
}

func TestWithDeadlineEndsChild(t *testing.T) {
	fakeHerdr(t, `"agent get") sleep 30 ;;`)
	start := time.Now()
	_, ok := Runtime{}.WithDeadline(start.Add(200 * time.Millisecond)).Agent("a")
	if ok || time.Since(start) > 5*time.Second {
		t.Fatalf("ok=%v，用时 %v", ok, time.Since(start))
	}
}
