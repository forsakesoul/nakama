package main

// Codex 内部线程也会触发 SessionStart，pane 上报的会话号随之变成一个没有任何记录的值。
// 这里只在能证明该值是误报时放行发件人；任何一项无法核实都按漂移处理。

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

var errRecordUnverifiable = errors.New("session record unverifiable")

// codexRecords 返回会话 s 的原生记录数（含归档与已压缩的）。与 sessionTranscript 的 Glob 不同：
// 任何一层读不了都返回错误，零匹配才能当作“没有记录”。
func codexRecords(s string) (int, error) {
	if s == "" || strings.ContainsAny(s, `/\*?[`) {
		return 0, errRecordUnverifiable
	}
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		home = filepath.Join(os.Getenv("HOME"), ".codex")
	}
	found := 0
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		ents, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range ents {
			path := filepath.Join(dir, e.Name())
			if depth > 0 {
				st, err := os.Stat(path) // 日期目录可能是符号链接
				if err != nil {
					return err
				}
				if st.IsDir() {
					if err := walk(path, depth-1); err != nil {
						return err
					}
				}
				continue
			}
			name := strings.TrimSuffix(e.Name(), ".zst")
			if !strings.HasPrefix(name, "rollout-") || !strings.HasSuffix(name, "-"+s+".jsonl") {
				continue
			}
			if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
				return errRecordUnverifiable
			}
			found++
		}
		return nil
	}
	// 固定先查 sessions：查询途中被归档的记录是从 sessions 移走的，反过来查可能两边都漏掉。
	for _, root := range []struct {
		name  string
		depth int
	}{{"sessions", 3}, {"archived_sessions", 0}} {
		dir := filepath.Join(home, root.name)
		// 只有根目录本身不存在可以跳过；进去之后的任何错误（含列举后消失、失效链接）都让计数不完整。
		if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if walk(dir, root.depth) != nil {
			return 0, errRecordUnverifiable
		}
	}
	return found, nil
}

// misreportedSession：冻结会话有唯一记录，而上报的会话确证没有记录。
func misreportedSession(frozen, reported string) bool {
	if frozen == "" || reported == "" || frozen == reported {
		return false
	}
	if n, err := codexRecords(reported); err != nil || n != 0 {
		return false
	}
	n, err := codexRecords(frozen)
	return err == nil && n == 1
}

func (a *app) codexMember(t *Team, key string) bool {
	r := t.role(key)
	if r == nil || r.Identity == nil || r.Identity.Kind != "codex" {
		return false
	}
	g, ok := parseEngine(r.Engine)
	return ok && g.kind() == "codex"
}

// atOwnPane 要求调用者的实际 pane 就是该成员的：--from 选中的不算。
func (a *app) atOwnPane(t *Team, key string) bool {
	pane := a.callerPane()
	return pane != "" && t.role(key) != nil && pane == string(t.role(key).Pane)
}

// senderMisreported 在已确认仅会话漂移后，判断上报值是否为误报。CODEX_THREAD_ID 可被继承或手设，
// 只在同一宿主信任域内作佐证。
func (a *app) senderMisreported(t *Team, key string, observed Ident) bool {
	if !a.codexMember(t, key) || !a.atOwnPane(t, key) {
		return false
	}
	frozen := t.role(key).Identity.Session
	return os.Getenv("CODEX_THREAD_ID") == frozen && misreportedSession(frozen, observed.Session)
}

// senderDriftHead 返回请求的首个登记行：补投追加的行会覆盖末行 note。
func senderDriftHead(sub, req string) *message { return headOf(readLedger(sub), req) }

// headOf 返回 rows 中 req 的首行。
func headOf(rows []message, req string) *message {
	for _, row := range rows {
		if row.Req == req {
			return &row
		}
	}
	return nil
}

// driftRecoverable：这条漂移登记的消息能否由原作者在自己的 pane 人工补投，而不必先重绑。
// 不看末态，与普通消息的显式 --resend 一致。只看台账、名册与原生记录；调用者是谁由 resend 另行核对。
func (a *app) driftRecoverable(t *Team, sub, req string) bool {
	head := senderDriftHead(sub, req)
	if head == nil || head.Note != "sender_identity_drift" || head.Sender == nil || !a.codexMember(t, head.From) {
		return false
	}
	r := t.role(head.From)
	roster := *r.Identity
	roster.PaneID, roster.Session = string(r.Pane), head.Sender.Session
	return sameIdent(roster, *head.Sender) && misreportedSession(r.Identity.Session, head.Sender.Session)
}

// senderDriftRefusal 是拒绝补投漂移消息时的原因。
func (a *app) senderDriftRefusal(t *Team, sub, req, from string) string {
	if a.driftRecoverable(t, sub, req) {
		return fmt.Sprintf(L("请求 %s 只能由原发件人 %s 在自己的 pane 人工补投：不转交、不改投、不自动补投。"), req, from)
	}
	return a.driftText(t, L("发件人"), from)
}
