package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// checkSendBlocks 在投递前按 accept 的解析规则校验正文中的结构化块。
// 格式错误的块一旦落台账，accept 会把它记为 record_errors 且无法撤销，所以在 send 分配请求号之前拦截。
// 返回逐条错误（块类型 文件:行 原因）；空切片表示通过。
func checkSendBlocks(text, file, task, from, to string, fields map[string]string) []string {
	var errs []string
	seen := map[string]bool{}
	var indexBlocks, declBlocks []fencedBlock
	for _, b := range extractFenced(text) {
		switch b.kind {
		case "evidence":
			errs = append(errs, checkEvidenceBlock(b, file)...)
		case "acceptance":
			rest, evLine := splitEvidenceLines(b)
			if evLine > 0 {
				errs = append(errs, fmt.Sprintf("[nakama-acceptance] %s:%d %s", file, evLine, L("这是证据行，不是索引行：改放 nakama-evidence 围栏；交接没有索引块时可以不附证据")))
			}
			if evLine == 0 || slices.ContainsFunc(rest.lines, func(l acceptLine) bool { return !blank(l.text) }) {
				indexBlocks = append(indexBlocks, b)
			}
			_, es := parseIndexBlock(rest, file, seen) // 跨块共用 seen，与 accept 的查重一致
			errs = append(errs, tagBlock("nakama-acceptance", es)...)
		case "declaration":
			declBlocks = append(declBlocks, b)
		}
	}
	// 方向错误时只报方向：控制消息那条会让 Worker 以为换个字段就能发。
	why := ""
	switch {
	case kindOf(from) != "owner" || kindOf(to) != "worker":
		why = L("索引块只由 Owner 写在发给 Worker 的交接里；需要引用时改用普通代码围栏")
	case fields["execution_request"] != "" || fields["resumes"] != "":
		// 控制消息（非真实执行交接）不得携带索引块，判定口径与 accept 的 control_block 一致。
		why = L("控制消息不得携带索引块")
	}
	if why != "" {
		for _, b := range indexBlocks {
			errs = append(errs, fmt.Sprintf("[nakama-acceptance] %s:%d %s", file, b.start, why))
		}
	}
	if len(declBlocks) > 0 {
		toWorker := kindOf(from) == "owner" && kindOf(to) == "worker"
		channel := toWorker && fields["handoff"] == "" && fields["reply"] == "" && fields["status"] == ""
		inline := toWorker && fields["handoff"] != "" && fields["reply"] == "async"
		if !channel && !inline {
			for _, b := range declBlocks {
				errs = append(errs, fmt.Sprintf("[nakama-declaration] %s:%d %s", file, b.start, L("声明位置无效：只接受 Owner 发给 Worker 的声明消息或合格交接正文内的 change 声明")))
			}
		} else {
			m := ledgerMessage{message: message{Req: task + "/" + from + "-000"}} // 请求号尚未分配，占位只用于 change 的 target 判定
			for _, b := range declBlocks {
				_, es := parseDeclBlockAt(b, file, m, inline, true)
				for _, e := range es {
					errs = append(errs, "[nakama-declaration] "+e.reason)
				}
			}
		}
	}
	return errs
}

// splitEvidenceLines 从索引块里摘出误放的证据行（有 result、没有 scope 的 JSON 对象），
// 返回剩余部分与首个证据行号（没有为 0）。
func splitEvidenceLines(b fencedBlock) (fencedBlock, int) {
	rest, first := b, 0
	rest.lines = nil
	for _, ln := range b.lines {
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(ln.text), &obj) == nil && obj["result"] != nil && obj["scope"] == nil {
			if first == 0 {
				first = ln.no
			}
			continue
		}
		rest.lines = append(rest.lines, ln)
	}
	return rest, first
}

// checkEvidenceBlock 在 parseEvidenceBlock 之外补齐投递所需的约束：snapshot 必须是完整快照对象，
// local/review 必须带快照，result=pass 必须有 check。send 与 `nakama evidence` 的自检共用。
func checkEvidenceBlock(b fencedBlock, file string) []string {
	evs, es := parseEvidenceBlock(b, file)
	errs := tagBlock("nakama-evidence", es)
	for _, ev := range evs {
		where := fmt.Sprintf("[nakama-evidence] %s:%d", file, ev.Line)
		if ev.Snapshot != nil && strings.TrimSpace(string(ev.Snapshot)) == "null" {
			// 与 accept 一致：显式 null 视为已给出快照（accept 以 != nil 判定），但它不是快照对象。
			errs = append(errs, where+" "+L("snapshot 不得为 null：删掉该字段或给出快照对象"))
			continue
		}
		hasSnap := len(ev.Snapshot) > 0
		if hasSnap {
			if _, why := decodeSnapshot(ev.Snapshot); why != "" {
				errs = append(errs, where+" "+why)
			}
		}
		if (ev.Via == "local" || ev.Via == "review") && !hasSnap {
			errs = append(errs, where+" "+L("local/review 证据行必须带 snapshot 对象"))
		}
		if ev.Result == "pass" && strings.TrimSpace(ev.Check) == "" {
			errs = append(errs, where+" "+L("result=pass 的证据行必须有非空 check"))
		}
	}
	return errs
}

// tagBlock 给解析器返回的 "文件:行 原因" 加上块类型前缀。
func tagBlock(kind string, es []string) []string {
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, "["+kind+"] "+e)
	}
	return out
}

// validReqID 判定完整请求号（任务/实例-序号）格式，与 --responds-to 的校验一致。
func validReqID(s string) bool {
	task, inst, ok := strings.Cut(s, "/")
	return ok && taskNameRe.MatchString(task) && msgIDRe.MatchString(inst)
}
