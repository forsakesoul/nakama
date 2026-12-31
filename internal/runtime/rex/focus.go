package rex

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// 跳转用的客户端与焦点操作。一个 server 上可能同时连着多台电脑和手机：
// 只有 SelectSession 指向某个客户端，其余调用只改 server 自己的状态。

// Client 是连到 server 的一个客户端。
type Client struct {
	ID, Label, Kind, Platform, Transport string
	UID, PID                             int
	Connected                            bool
}

// Clients 列出全部客户端；ok=false 表示读不到。
func (r Runtime) Clients() ([]Client, bool) {
	var v struct {
		Clients []struct {
			ID    string `json:"client_id"`
			State string `json:"connection_state"`
			Info  struct {
				Kind     string `json:"kind"`
				Platform string `json:"platform"`
				Label    string `json:"label"`
			} `json:"info"`
			Principal struct {
				Transport string `json:"transport"`
				UID       *int   `json:"uid"`
				PID       int    `json:"pid"`
			} `json:"principal"`
		} `json:"clients"`
	}
	if !r.callJSON(&v, "api", "call", "client.list") {
		return nil, false
	}
	var out []Client
	for _, c := range v.Clients {
		uid := -1
		if c.Principal.UID != nil {
			uid = *c.Principal.UID
		}
		// 协议要求缺失或未知的 connection_state 按已连接处理。
		out = append(out, Client{ID: c.ID, Label: c.Info.Label, Kind: c.Info.Kind, Platform: c.Info.Platform,
			Transport: c.Principal.Transport, UID: uid, PID: c.Principal.PID, Connected: c.State != "lost"})
	}
	return out, true
}

// Locate 返回 block 当前所在的 session 与 window；window 为空表示它不在任何窗口里。
func (r Runtime) Locate(id string) (session, window string, ok bool) {
	b, ok, _ := r.locate(id)
	return b.Session, b.Window, ok
}

// action 执行一条会改界面的命令，失败时带回 rex 给出的说明。
func (r Runtime) action(args ...string) ([]byte, error) {
	if r.Exec != nil {
		out, code := r.run(nil, args...)
		if code != 0 {
			return nil, errors.New(firstNonEmpty(strings.TrimSpace(string(out)), "rex exit "+strconv.Itoa(code)))
		}
		return out, nil
	}
	calls.Add(1)
	var so, se bytes.Buffer
	c, cancel := r.command(bin(os.Getenv), append([]string{"--autostart=false"}, args...)...)
	defer cancel()
	c.Stdout, c.Stderr = &so, &se
	if err := c.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, errors.New(firstNonEmpty(strings.TrimSpace(se.String()), err.Error()))
		}
		return nil, err
	}
	return so.Bytes(), nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// selectTimeout 短于 rex CLI 默认的 10s，超时由 server 报告而不是 CLI 自己断开。
const selectTimeout = 5 * time.Second

// SelectSession 请一个客户端切到 session 的 window。失败不重试：超时后它仍可能执行。
func (r Runtime) SelectSession(client, session, window string) error {
	req, _ := json.Marshal(map[string]any{
		"client_id": client, "action": "session.select", "session_id": session,
		"args":       map[string]string{"session_id": session, "window_id": window},
		"timeout_ms": int(selectTimeout / time.Millisecond),
	})
	_, err := r.action("api", "call", "client.perform", string(req))
	return err
}

// FocusBlock 让 block 获得焦点。当前窗口与焦点由同一 session 的所有客户端共享。
func (r Runtime) FocusBlock(session, id string) error {
	req, _ := json.Marshal(map[string]string{"session_id": session, "block_id": id})
	_, err := r.action("api", "call", "-s", session, "session.focus_block", string(req))
	return err
}

// SessionLabels 返回已有 session 的名字。
func (r Runtime) SessionLabels() (map[string]bool, bool) {
	var v struct {
		Sessions []struct {
			Label string `json:"label"`
		} `json:"sessions"`
	}
	if !r.callJSON(&v, "api", "call", "session.list") {
		return nil, false
	}
	out := map[string]bool{}
	for _, s := range v.Sessions {
		out[s.Label] = true
	}
	return out, true
}

// SessionBlocks 返回 session 里的全部 block（含脱离窗口的）。ok 且为空表示确实一个都没有：
// 空列表在协议里可能是 null 或 []，只有缺了这个键才算读不到。
func (r Runtime) SessionBlocks(session string) ([]string, bool) {
	var v map[string]json.RawMessage
	if !r.callJSON(&v, "api", "call", "-s", session, "session.list_blocks") {
		return nil, false
	}
	var blocks []struct {
		ID string `json:"block_id"`
	}
	raw, listed := v["blocks"]
	if !listed || json.Unmarshal(raw, &blocks) != nil {
		return nil, false
	}
	var out []string
	for _, b := range blocks {
		out = append(out, b.ID)
	}
	return out, true
}

// NewSession 建一个带单个 shell block 的 session，不切任何客户端的焦点。
// session 已建出但认不出唯一的 block 时，返回 session 与错误，由调用方决定去留。
func (r Runtime) NewSession(label, cwd string) (session, block string, err error) {
	args := []string{"new", label, "-c", cwd, "--json"}
	return r.created(args)
}

func (r Runtime) created(args []string) (session, block string, err error) {
	if r.getenv("REX_SERVER") != "" {
		// 放在 `--` 之前。
		args = append(args[:2:2], append([]string{"--env", "REX_SERVER"}, args[2:]...)...)
	}
	out, err := r.action(args...)
	if err != nil {
		return "", "", err
	}
	var v struct {
		ID string `json:"session_id"`
	}
	if json.Unmarshal(out, &v) != nil || v.ID == "" {
		return "", "", errors.New("rex new: no session_id in output")
	}
	ids, ok := r.SessionBlocks(v.ID)
	if !ok || len(ids) != 1 {
		return v.ID, "", errors.New("rex new: cannot identify the block of the new session")
	}
	return v.ID, ids[0], nil
}

// KillSession 结束 session 及其中的程序。只用于撤销本次刚建出的 session，以及清掉面板自己留下的 session。
func (r Runtime) KillSession(session string) error {
	_, err := r.action("kill", session)
	return err
}

// NewCommandSession 建一个直接运行 argv（不经 shell）的 session；env 是 NAME=VALUE。返回值约定同 NewSession。
func (r Runtime) NewCommandSession(label, cwd string, env, argv []string) (session, block string, err error) {
	args := []string{"new", label, "-c", cwd, "--json", "--shell=none"}
	for _, e := range env {
		args = append(args, "--env", e)
	}
	return r.created(append(append(args, "--"), argv...))
}

// BlockRef 是 block 所在的 session、window 与该 session 的名字。
type BlockRef struct{ Session, Window, SessionLabel string }

// Blocks 列出全部 block；ok=false 表示没列全。
func (r Runtime) Blocks() (map[string]BlockRef, bool) {
	l := r.listed
	if l == nil {
		l = &listing{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	r.fill(l)
	out := map[string]BlockRef{}
	for id, b := range l.blocks {
		out[id] = BlockRef{b.Session, b.Window, b.SessionLabel}
	}
	return out, l.complete
}

// ProgramState 只读一个 block 上报的状态，不查进程与屏幕；没有上报时为空串。
func (r Runtime) ProgramState(id string) (string, bool) {
	b, ok, _ := r.locate(id)
	if !ok {
		return "", false
	}
	s, has, ok := r.programStatus(b)
	if !ok || !has {
		return "", ok
	}
	return agentStatus(s.State), true
}
