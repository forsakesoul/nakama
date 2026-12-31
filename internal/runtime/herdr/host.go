package herdr

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// 面板用的宿主操作。写操作只执行一次：返回错误时可能已经生效，由调用方重读确认。

// action 执行一条命令，失败时带回 Herdr 给出的说明。
func (h Runtime) action(args ...string) ([]byte, error) {
	r := h.Exec(args...)
	if r.OK() {
		return r.Stdout, nil
	}
	if code := errorCode(r.Stderr); code != "" {
		return nil, errors.New("herdr: " + code)
	}
	if msg := strings.TrimSpace(string(r.Stderr)); msg != "" {
		return nil, errors.New("herdr: " + msg)
	}
	return nil, errors.New("herdr: exit " + strconv.Itoa(r.Code))
}

// FocusAgent 切到 agent 所在的 pane；同一 server 的所有客户端会一起切过去。
func (h Runtime) FocusAgent(name string) error {
	_, err := h.action("agent", "focus", name)
	return err
}

// NewWorkspace 建一个带单个 shell pane 的 workspace，不抢焦点。
// 已建出但认不全时返回非空的 workspace 与错误，由调用方决定去留。
func (h Runtime) NewWorkspace(label, cwd string) (workspace, pane string, err error) {
	args := []string{"workspace", "create", "--cwd", cwd, "--no-focus"}
	if label != "" {
		args = append(args, "--label", label)
	}
	out, err := h.action(args...)
	if err != nil {
		return "", "", err
	}
	var v struct {
		Result struct {
			Workspace struct {
				ID string `json:"workspace_id"`
			} `json:"workspace"`
			Pane struct {
				ID string `json:"pane_id"`
			} `json:"root_pane"`
		} `json:"result"`
	}
	_ = json.Unmarshal(out, &v)
	workspace, pane = v.Result.Workspace.ID, v.Result.Pane.ID
	if workspace == "" || pane == "" {
		return workspace, pane, errors.New("herdr workspace create: cannot identify the new workspace")
	}
	return workspace, pane, nil
}

// WorkspacePanes 返回 workspace 里的全部 pane；false 表示读不到。workspace 已不存在时返回空列表与 true。
func (h Runtime) WorkspacePanes(workspace string) ([]string, bool) {
	r := h.Exec("pane", "list", "--workspace", workspace)
	var v struct {
		Result struct {
			Panes *[]struct {
				ID string `json:"pane_id"`
			} `json:"panes"`
		} `json:"result"`
	}
	if !r.OK() {
		return nil, errorCode(r.Stderr) == "workspace_not_found" || errorCode(r.Stdout) == "workspace_not_found"
	}
	if json.Unmarshal(r.Stdout, &v) != nil || v.Result.Panes == nil {
		return nil, false
	}
	var out []string
	for _, p := range *v.Result.Panes {
		out = append(out, p.ID)
	}
	return out, true
}

// CloseWorkspace 结束 workspace 及其中的程序。只用于撤销本次刚建出的 workspace。
func (h Runtime) CloseWorkspace(workspace string) error {
	_, err := h.action("workspace", "close", workspace)
	return err
}

// TabOf 返回 pane 所在的 tab。Herdr 的 tab 不需要容器，container 恒为空串。
// 未命名的 tab 以它当前的序位作 label，这种返回空串。
func (h Runtime) TabOf(pane string) (container, id, label string, err error) {
	p, ok := h.Pane(pane)
	if !ok || p.TabID == "" || p.WorkspaceID == "" {
		return "", "", "", errors.New("herdr: cannot read the tab of pane " + pane)
	}
	out, err := h.action("tab", "list", "--workspace", p.WorkspaceID)
	if err != nil {
		return "", "", "", err
	}
	var v struct {
		Result struct {
			Tabs []struct {
				ID    string `json:"tab_id"`
				Label string `json:"label"`
			} `json:"tabs"`
		} `json:"result"`
	}
	if json.Unmarshal(out, &v) != nil {
		return "", "", "", errors.New("herdr tab list: unreadable output")
	}
	for i, t := range v.Result.Tabs {
		if t.ID != p.TabID {
			continue
		}
		if t.Label == strconv.Itoa(i+1) {
			return "", t.ID, "", nil
		}
		return "", t.ID, t.Label, nil
	}
	return "", "", "", errors.New("herdr: tab of pane " + pane + " is not listed")
}

// RenameTab 改 tab 名。Herdr 把 tab id 之后的参数原样当名字（含以 - 开头的），所以不加 --。
func (h Runtime) RenameTab(_, id, label string) error {
	if strings.TrimSpace(label) == "" {
		return errors.New("herdr: empty tab label")
	}
	_, err := h.action("tab", "rename", id, label)
	return err
}

// FocusWorkspace 切到 workspace；同一 server 的所有客户端会一起切过去。
func (h Runtime) FocusWorkspace(workspace string) error {
	_, err := h.action("workspace", "focus", workspace)
	return err
}

// Panes 返回全部 pane ID；false 表示读不到。
func (h Runtime) Panes() ([]string, bool) {
	r := h.Exec("pane", "list")
	var v struct {
		Result struct {
			Panes *[]struct {
				ID string `json:"pane_id"`
			} `json:"panes"`
		} `json:"result"`
	}
	if !r.OK() || json.Unmarshal(r.Stdout, &v) != nil || v.Result.Panes == nil {
		return nil, false
	}
	var out []string
	for _, p := range *v.Result.Panes {
		out = append(out, p.ID)
	}
	return out, true
}
