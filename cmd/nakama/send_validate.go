package main

import (
	"fmt"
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
			indexBlocks = append(indexBlocks, b)
			_, es := parseIndexBlock(b, file, seen) // 跨块共用 seen，与 accept 的查重一致
			errs = append(errs, tagBlock("nakama-acceptance", es)...)
		case "declaration":
			declBlocks = append(declBlocks, b)
		}
	}
	// 控制消息（非真实执行交接）不得携带索引块，判定口径与 accept 的 control_block 一致。
	if fields["execution_request"] != "" || fields["resumes"] != "" {
		for _, b := range indexBlocks {
			errs = append(errs, fmt.Sprintf("[nakama-acceptance] %s:%d %s", file, b.start, L("控制消息不得携带索引块")))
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
