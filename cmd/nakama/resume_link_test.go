package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const relinked = "已改为原请求"

func (x *fixEnv) sub() string {
	return filepath.Join(mustLoad(x.t, x.id).TaskDir, x.task)
}

// taskBytes 是任务目录的文件名与内容：拒绝时两者都不能变。
func taskBytes(t *testing.T, sub string) string {
	t.Helper()
	ents, err := os.ReadDir(sub)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range ents {
		data, err := os.ReadFile(filepath.Join(sub, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString(e.Name() + "\n" + string(data))
	}
	return b.String()
}

// refused 发一条应被拒绝的回报。
func (x *fixEnv) refused(from, req string, wants []string, args ...string) {
	x.t.Helper()
	before := taskBytes(x.t, x.sub())
	sent, out := x.send(from, "O1", "", append([]string{"--responds-to", req, "--status", "DONE"}, args...)...)
	if sent != "" || !strings.Contains(out, "ERROR") {
		x.t.Fatalf("应拒绝：%s", out)
	}
	for _, w := range wants {
		has(x.t, out, w, "拒绝原因")
	}
	eq(x.t, taskBytes(x.t, x.sub()), before, "拒绝时不留文件、不写台账")
}

func (x *fixEnv) control(to, stop, exec string, args ...string) string {
	x.t.Helper()
	a := []string{"--reply", "async", "--set", "resumes=" + stop}
	if exec != "" {
		a = append(a, "--set", "execution_request="+exec)
		if v := x.version[exec]; v != "" {
			a = append(a, "--set", "handoff="+v)
		}
	}
	return x.must("O1", to, "", append(a, args...)...)
}

func (x *fixEnv) linked(report, orig, control, stop string) {
	x.t.Helper()
	m := lastRow(x.sub(), report)
	eq(x.t, m.Fields["responds_to"], orig, "responds_to")
	eq(x.t, m.Fields["resume_req"], control, "resume_req")
	eq(x.t, m.Fields["resumes"], stop, "resumes")
}

func (x *fixEnv) state(req, want string) {
	x.t.Helper()
	out := x.e.mustRun("status", "--team", x.id)
	open := strings.Contains(out, " "+req+" ")
	if want == "" && open {
		x.t.Fatalf("%s 应已结清：\n%s", req, out)
	}
	if want != "" {
		has(x.t, out, want, "状态")
	}
}

func TestResumeLinkRewritesControlNumber(t *testing.T) {
	x := newFixEnv(t, 1)
	x.scenario("审查请求 BLOCKED，DONE 写成控制号", func() {
		h := x.exec("W1", blockOf(x.item("rv", "review", "")))
		x.report("W1", h, "DONE", "")
		q := x.review("A1", h)
		stop := x.report("A1", q, "BLOCKED", "")
		c := x.control("A1", stop, q)
		done, out := x.send("A1", "O1", evidenceOf(x.ev("rv", "pass", "review")), "--responds-to", c, "--status", "DONE")
		has(t, out, c+" → "+q, "说明改写")
		has(t, out, relinked, "说明改写")
		x.linked(done, q, c, stop)
		x.state(q, "")
		x.clean()
	})
	x.scenario("执行请求 CONTEXT_READY，BLOCKED 再停一次后第一条控制过期", func() {
		h := x.exec("W1", "")
		stop := x.report("W1", h, "CONTEXT_READY", "")
		c := x.control("W1", stop, h)
		again, out := x.send("W1", "O1", "", "--responds-to", c, "--status", "BLOCKED", "--set", "handoff="+x.version[h])
		has(t, out, relinked, "BLOCKED 同样改写")
		x.linked(again, h, c, stop)
		x.state(h, "BLOCKED  "+h)
		x.refused("W1", c, []string{h, "不带 --status", "生效后原请求又已停下"}, "--set", "handoff="+x.version[h])
		c2 := x.control("W1", again, h)
		x.refused("W1", c, []string{h, "当前生效的恢复是 " + c2}, "--set", "handoff="+x.version[h])
		done, _ := x.send("W1", "O1", "", "--responds-to", c2, "--status", "DONE", "--set", "handoff="+x.version[h])
		x.linked(done, h, c2, again)
		x.state(h, "")
		x.refused("W1", c2, []string{h, "原请求已结清"}, "--set", "handoff="+x.version[h])
	})
	x.scenario("版本、方向与显式字段", func() {
		h := x.exec("W1", "")
		stop := x.report("W1", h, "BLOCKED", "")
		c := x.control("W1", stop, h)
		v := "handoff=" + x.version[h]
		x.refused("W1", c, []string{h, "handoff"}, "--set", "handoff=other")
		x.refused("W1", c, []string{h, "handoff"})
		x.refused("W2", c, []string{h, "不是这条请求的收件人"}, "--set", v)
		x.refused("W1", c, []string{h, "resume_req", "op/O1-999"}, "--set", v, "--set", "resume_req=op/O1-999")
		x.refused("W1", c, []string{h, "resumes"}, "--set", v, "--set", "resumes=k/W1-999")
		done, _ := x.send("W1", "O1", "", "--responds-to", c, "--status", "DONE", "--set", v, "--set", "resume_req="+c, "--set", "resumes="+stop)
		x.linked(done, h, c, stop)
	})
	x.scenario("同一停点的重复控制", func() {
		h := x.exec("W1", "")
		stop := x.report("W1", h, "BLOCKED", "")
		c := x.control("W1", stop, h)
		dup := x.control("W1", stop, h)
		x.refused("W1", dup, []string{h, "当前生效的恢复是 " + c}, "--set", "handoff="+x.version[h])
		done, _ := x.send("W1", "O1", "", "--responds-to", c, "--status", "DONE", "--set", "handoff="+x.version[h])
		x.linked(done, h, c, stop)
	})
	x.scenario("后一条控制用 replaces 替换已消费的前一条", func() {
		h := x.exec("W1", "")
		stop := x.report("W1", h, "BLOCKED", "")
		c := x.control("W1", stop, h)
		c2 := x.control("W1", stop, h, "--set", "replaces="+c)
		v := "handoff=" + x.version[h]
		advice := []string{h, c + " 已被 " + c2 + " 替换", "用原请求号回报", "--set resume_req=" + c + " --set resumes=" + stop}
		x.refused("W1", c, advice, "--set", v)
		x.refused("W1", c2, advice, "--set", v)
		done, _ := x.send("W1", "O1", "", "--responds-to", h, "--status", "DONE", "--set", v, "--set", "resume_req="+c, "--set", "resumes="+stop)
		x.linked(done, h, c, stop)
		x.state(h, "")
	})
	x.scenario("替换提示的条件不全时保持原文案", func() {
		start := func() (h, stop, c, v string) {
			h = x.exec("W1", "")
			stop = x.report("W1", h, "BLOCKED", "")
			return h, stop, x.control("W1", stop, h), "handoff=" + x.version[h]
		}
		plain := func(h, report, v string) {
			t := x.t
			t.Helper()
			_, out := x.send("W1", "O1", "", "--responds-to", report, "--status", "DONE", "--set", v)
			has(t, out, "ERROR", "拒绝")
			hasNot(t, out, "用原请求号回报", "不给改号建议")
		}
		h, stop, c, v := start()
		c2 := x.control("W1", stop, h, "--set", "replaces="+c)
		x.must("O1", "W1", "", "--set", "cancels="+h)
		plain(h, c, v)
		plain(h, c2, v)

		h, stop, c, v = start()
		c2 = x.must("O1", "W1", "", "--reply", "async", "--set", "handoff=other", "--set", "execution_request="+h, "--set", "resumes="+stop, "--set", "replaces="+c)
		plain(h, c, v)
		plain(h, c2, v)

		h, stop, c, v = start()
		c2 = x.control("W1", stop, h, "--set", "replaces="+c)
		x.must("O1", "W1", "", "--set", "invalidates="+c)
		plain(h, c, v)
		plain(h, c2, v)

		h, stop, c, v = start()
		x.send("W1", "O1", "", "--responds-to", h, "--status", "BLOCKED", "--set", v)
		c2 = x.control("W1", stop, h, "--set", "replaces="+c)
		plain(h, c, v)
		plain(h, c2, v)
	})
	x.scenario("控制漏带 handoff，从未生效", func() {
		h := x.exec("W1", "")
		stop := x.report("W1", h, "BLOCKED", "")
		c := x.must("O1", "W1", "", "--reply", "async", "--set", "execution_request="+h, "--set", "resumes="+stop)
		x.refused("W1", c, []string{h, "这条控制没有生效，请发件人核对版本与停点"}, "--set", "handoff="+x.version[h])
		x.state(h, "BLOCKED  "+h)
	})
	x.scenario("不带 execution_request 的旧式恢复", func() {
		h := x.exec("W1", "")
		stop := x.report("W1", h, "BLOCKED", "")
		c := x.control("W1", stop, "", "--set", "handoff="+x.version[h])
		done, out := x.send("W1", "O1", "", "--responds-to", c, "--status", "DONE", "--set", "handoff="+x.version[h])
		has(t, out, relinked, "旧式同样改写")
		x.linked(done, h, c, stop)
		x.state(h, "")
	})
	x.scenario("控制指向的停点与 execution_request 对不上", func() {
		h, other := x.exec("W1", ""), x.exec("W1", "")
		stop := x.report("W1", h, "BLOCKED", "")
		c := x.control("W1", stop, other)
		x.refused("W1", c, []string{"无法确定"}, "--set", "handoff="+x.version[h])
	})
	x.scenario("取消待确认与取消确认", func() {
		h := x.exec("W1", "")
		stop := x.report("W1", h, "BLOCKED", "")
		c := x.control("W1", stop, h)
		cancel := x.must("O1", "W1", "", "--reply", "async", "--set", "cancels="+h)
		x.refused("W1", c, []string{h, "取消"}, "--set", "handoff="+x.version[h])
		_, out := x.send("W1", "O1", "", "--responds-to", cancel, "--status", "DONE")
		hasNot(t, out, relinked, "取消确认不改写")
		has(t, out, "delivery=SENT", "取消确认照常投递")
		x.refused("W1", c, []string{h}, "--set", "handoff="+x.version[h])
	})
	x.scenario("同步请求与正确填写", func() {
		h := x.exec("W1", "")
		stop := x.report("W1", h, "BLOCKED", "")
		x.control("W1", stop, h)
		_, out := x.send("W1", "O1", "", "--responds-to", h, "--status", "DONE", "--set", "handoff="+x.version[h])
		hasNot(t, out, relinked, "正确填写没有提示")
		_, out = x.send("O1", "W1", "", "--reply", "sync", "--no-deliver")
		has(t, out, "delivery=SYNC", "同步请求")
		q := x.task + "/O1-002"
		_, out = x.send("W1", "O1", "", "--responds-to", q, "--status", "DONE", "--no-deliver")
		has(t, out, "delivery=SYNC", "同步答复照常登记")
		hasNot(t, out, relinked, "同步答复不改写")
	})
	x.scenario("控制投递结果不明", func() {
		h := x.exec("W1", "")
		stop := x.report("W1", h, "BLOCKED", "")
		c := x.control("W1", stop, h)
		m := *lastRow(x.sub(), c)
		for _, note := range []string{"", "in-flight"} {
			m.Delivery, m.Note = "UNKNOWN", note
			writeLedgerRow(t, x.e, x.id, x.task, m)
			x.refused("W1", c, []string{h, c, "核对"}, "--set", "handoff="+x.version[h])
		}
		// 投递中的控制：等持锁者结束再读，读到 SENT 就照常改写。
		release, ok := (&app{st: newStore()}).lockAttempt(mustLoad(t, x.id), c, inputLockWait)
		if !ok {
			t.Fatal("取不到尝试锁")
		}
		settled := make(chan struct{})
		sent := m
		sent.Delivery, sent.Note = "SENT", ""
		line, _ := json.Marshal(sent)
		ledger := filepath.Join(x.sub(), ledgerName)
		go func() {
			defer close(settled)
			defer release()
			time.Sleep(300 * time.Millisecond)
			if f, err := os.OpenFile(ledger, os.O_APPEND|os.O_WRONLY, 0); err == nil {
				f.Write(append(line, '\n'))
				f.Close()
			}
		}()
		done, out := x.send("W1", "O1", "", "--responds-to", c, "--status", "BLOCKED", "--set", "handoff="+x.version[h])
		<-settled
		has(t, out, relinked, "结算后改写")
		x.linked(done, h, c, stop)
		stop, c = done, x.control("W1", done, h)
		m = *lastRow(x.sub(), c)
		m.Delivery, m.Note = "NOT_SENT", "target_busy"
		writeLedgerRow(t, x.e, x.id, x.task, m)
		x.refused("W1", c, []string{h, "尚未送达"}, "--set", "handoff="+x.version[h])
	})
}

// 恢复控制被 hook 拦下、用户在收件人 pane 按回车送达：回报写成控制号时先补记再结清；控制已过期就什么都不记。
func TestResumeLinkHookBlockedControl(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(map[bool]string{false: "有效", true: "过期"}[expired], func(t *testing.T) {
			h := hookSetup(t)
			send := func(from, to string, flags ...string) (bool, string) {
				return h.run(append([]string{"send", "--team", h.id, "--from", from, "--to", to, "--task", "op", "--file", h.body, "--title", "t"}, flags...)...)
			}
			must := func(from, to string, flags ...string) {
				t.Helper()
				if ok, out := send(from, to, flags...); !ok {
					t.Fatalf("%s", out)
				}
			}
			const req, stop, c = "op/O1-000", "op/W1-000", "op/O1-001"
			resume := []string{"--reply", "async", "--set", "execution_request=" + req, "--set", "resumes=" + stop}
			must("O1", "W1", "--reply", "async")
			must("W1", "O1", "--status", "BLOCKED", "--responds-to", req)
			t.Setenv("NAKAMA_FAKE_RECORD_MODE", "blocked")
			_, out := send("O1", "W1", resume...)
			has(t, out, "hook_blocked", "前置")
			p := h.prompts(h.worker)
			t.Setenv("NAKAMA_FAKE_RECORD_MODE", "")

			// 还没按回车：拒绝。
			sub := filepath.Join(mustLoad(t, h.id).TaskDir, "op")
			before := taskBytes(t, sub)
			ok, out := send("W1", "O1", "--status", "DONE", "--responds-to", c)
			if ok {
				t.Fatalf("应拒绝：%s", out)
			}
			has(t, out, "尚未送达", "原因")
			eq(t, taskBytes(t, sub), before, "不补记")

			appendRecord(h.record, "accepted", p[len(p)-1])
			if expired {
				must("O1", "W1", resume...)
				before = taskBytes(t, sub)
				ok, out = send("W1", "O1", "--status", "DONE", "--responds-to", c)
				if ok {
					t.Fatalf("应拒绝：%s", out)
				}
				has(t, out, req, "写明原请求号")
				eq(t, taskBytes(t, sub), before, "过期控制不补记")
				return
			}
			ok, out = send("W1", "O1", "--status", "DONE", "--responds-to", c)
			if !ok {
				t.Fatalf("%s", out)
			}
			has(t, out, relinked, "说明改写")
			row := lastRow(sub, c)
			eq(t, row.Delivery+" "+row.Note, "SENT "+notePaneSubmitted, "控制补记送达")
			has(t, h.mustRun("status", "--team", h.id), "open=0", "原请求结清")
		})
	}
}
