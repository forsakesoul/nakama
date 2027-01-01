package rex

import (
	"encoding/json"
	"strings"
	"testing"
)

func scripted(t *testing.T, calls *[]string, replies map[string]string) Runtime {
	t.Helper()
	return Runtime{Getenv: func(string) string { return "" }, Exec: func(_ []byte, args ...string) ([]byte, int) {
		line := strings.Join(args[1:], " ")
		*calls = append(*calls, line)
		for prefix, out := range replies {
			if strings.HasPrefix(line, prefix) {
				return []byte(out), 0
			}
		}
		if strings.HasPrefix(line, "api call target.resolve ") {
			return []byte(noResolve), exitNotFound
		}
		return []byte("refused: " + line), 1
	}}
}

func TestClients(t *testing.T) {
	var calls []string
	r := scripted(t, &calls, map[string]string{"api call client.list": `{"clients":[
		{"client_id":"a","info":{"kind":"app","platform":"macos","label":"M"},"principal":{"transport":"unix","uid":0,"pid":7}},
		{"client_id":"b","connection_state":"lost","info":{"kind":"app","platform":"ios"},"principal":{"transport":"tailscale"}},
		{"client_id":"c","principal":{"transport":"unix","uid":501}}]}`})
	got, ok := r.Clients()
	if !ok || len(got) != 3 {
		t.Fatalf("Clients = %+v ok=%v", got, ok)
	}
	want := Client{ID: "a", Label: "M", Kind: "app", Platform: "macos", Transport: "unix", UID: 0, PID: 7, Connected: true}
	if got[0] != want || got[1].Connected || got[1].UID != -1 || got[2].Kind != "" {
		t.Fatalf("Clients = %+v", got)
	}
}

func TestSelectAndFocus(t *testing.T) {
	var calls []string
	r := scripted(t, &calls, map[string]string{"api call client.perform": `{"performed_by":"c"}`})
	if err := r.SelectSession("c", "s", "w"); err != nil {
		t.Fatal(err)
	}
	var req struct {
		Client  string            `json:"client_id"`
		Action  string            `json:"action"`
		Args    map[string]string `json:"args"`
		Timeout int               `json:"timeout_ms"`
	}
	body := strings.TrimPrefix(calls[0], "api call client.perform ")
	if json.Unmarshal([]byte(body), &req) != nil || req.Client != "c" || req.Action != "session.select" ||
		req.Args["session_id"] != "s" || req.Args["window_id"] != "w" || req.Timeout <= 0 || req.Timeout >= 10000 {
		t.Fatalf("perform = %s", body)
	}
	if err := r.FocusBlock("s", "b"); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("FocusBlock 应带回原因：%v", err)
	}
}

func TestNewSession(t *testing.T) {
	for _, c := range []struct {
		name, blocks string
		block        string
		fail         bool
	}{
		{"唯一 block", `{"blocks":[{"block_id":"B"}]}`, "B", false},
		{"认不出 block", `{"blocks":[{"block_id":"B"},{"block_id":"C"}]}`, "", true},
	} {
		var calls []string
		r := scripted(t, &calls, map[string]string{"new ": `{"session_id":"S"}`, "api call -s S session.list_blocks": c.blocks})
		session, block, err := r.NewSession("p", "/tmp/p")
		if session != "S" || block != c.block || (err != nil) != c.fail {
			t.Fatalf("%s: %q %q %v", c.name, session, block, err)
		}
		if calls[0] != "new p -c /tmp/p --json" {
			t.Fatalf("new = %q", calls[0])
		}
	}
}

// 空列表可能是 [] 或 null；缺键与读不到不算空。
func TestSessionBlocksEmpty(t *testing.T) {
	for reply, ok := range map[string]bool{`{"blocks":[]}`: true, `{"blocks":null}`: true, `{}`: false, `{"blocks":1}`: false, `nope`: false} {
		var calls []string
		r := scripted(t, &calls, map[string]string{"api call -s S session.list_blocks": reply})
		ids, got := r.SessionBlocks("S")
		if got != ok || len(ids) != 0 {
			t.Fatalf("%s: %v %v", reply, ids, got)
		}
	}
}
