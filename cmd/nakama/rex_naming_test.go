package main

import "testing"

func TestRexUpSessionNamingHint(t *testing.T) {
	const hint = "rex skill setup --session-naming=false"
	for _, c := range []struct {
		name, status string
		want         bool
	}{
		{"在用引擎开启", `{"harnesses":[{"id":"claude","session_naming":true}]}`, true},
		{"关闭", `{"harnesses":[{"id":"claude","session_naming":false}]}`, false},
		{"只有没用到的引擎开启", `{"harnesses":[{"id":"codex","session_naming":true},{"id":"claude","session_naming":false}]}`, false},
		{"没有字段", `{"harnesses":[{"id":"claude"}]}`, false},
		{"读不到", "", false},
		{"不是 JSON", "boom", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.fakeRexFixture()
			t.Setenv("NAKAMA_FAKE_REX_SKILL", c.status)
			e.rawConfig(`{ "default_profile": { "owner": "cc", "worker": "cc", "advisor": "none" }, "projects": {} }`)
			out := e.mustRun("up")
			if c.want {
				has(t, out, "Rex 给 claude 开启了 session 命名", "提示引擎")
				has(t, out, hint, "给出关闭命令")
			} else {
				hasNot(t, out, hint, "不提示")
			}
		})
	}
}
