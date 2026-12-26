package main

import (
	"slices"
	"testing"
)

func crossRowMsg(req, to, toTeam string) message {
	return message{Req: req, From: "O1", To: to, Title: "跨组", Delivery: "SENT", File: req,
		Fields: map[string]string{"reply": "async", "reply_to": "O1", "from_team": "task_a", "to_team": toTeam}}
}

// #200：跨编组发件行不是坏行；形状不符的带冒号收件人仍是坏行。
func TestAcceptStrictCrossTeamRow(t *testing.T) {
	strict := func(extra message) []acceptGap {
		sub, repo, base := acceptFixture(t)
		indexBody(t, sub, "t/O1-001", indexLine("gate", "local", repo, base))
		evBody(t, sub, "t/W1-000", evLine(t, "gate", "pass", "local", gateSnapJSON(t, repo, base, nil), nil))
		acceptRowsFile(t, sub, handoffRow("t/O1-001", "W1", "h1"), replyRow("t/W1-000", "W1", "t/O1-001", "h1"), extra)
		return strictGapsOf(t, sub, takeSnapshot)
	}
	if gs := strict(crossRowMsg("t/O1-002", "task_b:O1", "task_b")); len(gs) != 0 {
		t.Errorf("cross row must not leave gaps: %+v", gs)
	}
	fromWorker := crossRowMsg("t/W1-009", "task_b:O1", "task_b")
	fromWorker.From = "W1"
	for name, m := range map[string]message{
		"to_team 不符":  crossRowMsg("t/O1-002", "task_b:O1", "task_c"),
		"收件人不是 Owner": crossRowMsg("t/O1-002", "task_b:W1", "task_b"),
		"发件人不是 Owner": fromWorker,
		"空编组":         crossRowMsg("t/O1-002", ":O1", ""),
	} {
		if gs := strict(m); !slices.ContainsFunc(gs, func(g acceptGap) bool { return g.Code == "record_errors" }) {
			t.Errorf("%s: want record_errors, got %+v", name, gs)
		}
	}
}
