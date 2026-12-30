package rex

import (
	"encoding/json"
	"errors"
	"strings"
)

// TabOf 返回 pane 所在的 session 与 window。未命名的 window 带着由 id 生成的默认名，这种返回空 label。
func (r Runtime) TabOf(pane string) (container, id, label string, err error) {
	session, window, ok := r.Locate(pane)
	if !ok || window == "" {
		return "", "", "", errors.New("rex: cannot find the window of " + pane)
	}
	var v struct {
		Windows []struct {
			ID    string `json:"window_id"`
			Label string `json:"label"`
		} `json:"windows"`
	}
	if !r.callJSON(&v, "window", "ls", "-s", session, "--json") {
		return "", "", "", errors.New("rex: cannot list the windows of " + session)
	}
	for _, w := range v.Windows {
		if w.ID != window {
			continue
		}
		if len(window) >= 8 && w.Label == "Window "+window[len(window)-8:] {
			return session, window, "", nil
		}
		return session, window, w.Label, nil
	}
	return "", "", "", errors.New("rex: window of " + pane + " is not listed")
}

// RenameTab 改 window 名，只执行一次。名字走 JSON 参数，以 - 开头也不会被当成选项。
func (r Runtime) RenameTab(container, id, label string) error {
	if strings.TrimSpace(label) == "" {
		return errors.New("rex: empty window label") // 空名会让 server 换回默认名
	}
	req, err := json.Marshal(map[string]string{"session_id": container, "window_id": id, "label": label})
	if err != nil {
		return err
	}
	_, err = r.action("api", "call", "-s", container, "session.set_window_label", string(req))
	return err
}
