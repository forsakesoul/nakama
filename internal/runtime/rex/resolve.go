package rex

import (
	"encoding/json"
	"strings"
)

// resolved 是一次定位的结果；ok 与 gone 都为假表示读不到。
type resolved struct {
	b        block
	ok, gone bool
}

// resolve 用 target.resolve 一次定位一批完整 block ID，命令数与 session 数无关。
// supported=false 表示宿主没有这个方法，调用方退回列举；缺项、歧义和报错都按读不到。
func (r Runtime) resolve(ids []string) (out map[string]resolved, supported bool) {
	req, _ := json.Marshal(map[string]any{"kinds": []string{"session", "block"}, "queries": ids})
	raw, err := r.action("api", "call", "target.resolve", string(req))
	if err != nil {
		return map[string]resolved{}, !strings.Contains(err.Error(), "method_not_found")
	}
	var v struct {
		Results []struct {
			Query  string `json:"query"`
			Status string `json:"status"`
			Target struct {
				Kind    string `json:"kind"`
				Session string `json:"session_id"`
				Window  string `json:"window_id"`
				Block   string `json:"block_id"`
				Label   string `json:"label"`
			} `json:"target"`
		} `json:"results"`
	}
	out = map[string]resolved{}
	if json.Unmarshal(raw, &v) != nil {
		return out, true
	}
	seen := map[string]int{}
	for _, x := range v.Results {
		seen[x.Query]++
	}
	for _, x := range v.Results {
		switch t := x.Target; {
		case seen[x.Query] != 1:
		case x.Status == "not_found":
			out[x.Query] = resolved{gone: true}
		case x.Status == "resolved" && t.Kind == "block" && t.Block == x.Query && t.Session != "":
			out[x.Query] = resolved{b: block{Session: t.Session, ID: t.Block, Window: t.Window, Label: t.Label}, ok: true}
		}
	}
	return out, true
}

// Prime 先批量定位一组 block，之后本副本的查找直接用结果。只给 Memoized 的只读副本用。
func (r Runtime) Prime(ids []string) {
	if r.memo == nil || len(ids) == 0 {
		return
	}
	found, supported := r.resolve(ids)
	if !supported {
		return
	}
	for _, id := range ids {
		r.memo.Store(locateKey(id), found[id])
	}
}

func locateKey(id string) string { return "locate\x00" + id }

// ProgramStates 读一批 block 上报的状态，读不到的不放进结果。定位合成一次查询。
func (r Runtime) ProgramStates(ids []string) map[string]string {
	out := map[string]string{}
	found, supported := r.resolve(ids)
	for _, id := range ids {
		var b block
		var ok bool
		if supported {
			b, ok = found[id].b, found[id].ok
		} else {
			b, ok, _ = r.locate(id)
		}
		if !ok {
			continue
		}
		s, has, read := r.programStatus(b)
		switch {
		case !read:
		case has:
			out[id] = agentStatus(s.State)
		default:
			out[id] = ""
		}
	}
	return out
}
