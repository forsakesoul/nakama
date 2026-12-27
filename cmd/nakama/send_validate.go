package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// checkSendBlocks 在投递前按 accept 的解析规则校验正文中的结构化块。
// 格式错误的块一旦落台账，accept 会把它记为 record_errors 且无法撤销，所以在 send 分配请求号之前拦截。
// 返回逐条错误（块类型 文件:行 原因）；空切片表示通过。
// ledger 只在有声明块需要核对引用时调用；返回本任务台账每个请求号的末行。
func checkSendBlocks(text, file, task, from, to string, fields map[string]string, ledger func() (map[string]message, error)) []string {
	var errs []string
	seen := map[string]bool{}
	var indexBlocks, declBlocks []fencedBlock
	items := 0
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
			parsed, es := parseIndexBlock(rest, file, seen) // 跨块共用 seen，与 accept 的查重一致
			items += len(parsed)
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
	if why == "" && len(indexBlocks) > 0 && items == 0 && len(errs) == 0 {
		errs = append(errs, fmt.Sprintf("[nakama-acceptance] %s:%d %s", file, indexBlocks[0].start, L("索引块没有任何有效项：写上索引行，或去掉这个块")))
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
			// 请求号尚未分配：省略 target 的内联 change 解析出占位值，与显式写出的请求号区分开。
			m := ledgerMessage{message: message{Req: selfTarget}}
			var decls []acceptDecl
			for _, b := range declBlocks {
				ds, es := parseDeclBlockAt(b, file, m, inline, true)
				decls = append(decls, ds...)
				for _, e := range es {
					errs = append(errs, "[nakama-declaration] "+e.reason)
				}
			}
			if len(decls) > 0 {
				errs = append(errs, checkDeclRefs(decls, task, from, to, inline, ledger)...)
			}
		}
	}
	if fields["status"] != "" && !isCross(to) {
		for _, no := range bareEvidenceLines(text) {
			errs = append(errs, fmt.Sprintf("[nakama-evidence] %s:%d %s", file, no, L("证据行在代码块外，不会被登记：放进 ```nakama-evidence 块；只是举例时放进普通代码块")))
		}
	}
	return errs
}

const selfTarget = "self"

// isExecRow 判定台账行是否为真实执行交接。Worker 回报也带 handoff，不能只看这一个字段。
func isExecRow(m message) bool {
	return memberKeyRe.MatchString(m.From) && kindOf(m.From) == "owner" && memberKeyRe.MatchString(m.To) && kindOf(m.To) == "worker" &&
		m.Fields["handoff"] != "" && m.Fields["reply"] == "async" && m.Fields["execution_request"] == "" && m.Fields["resumes"] == ""
}

// checkDeclRefs 核对声明引用的请求号。只检查以后不会再变的条件：未送达与已失效留给 accept。
func checkDeclRefs(decls []acceptDecl, task, from, to string, inline bool, ledger func() (map[string]message, error)) []string {
	if ledger == nil {
		return nil
	}
	rows, err := ledger()
	if err != nil {
		return []string{fmt.Sprintf("[nakama-declaration] "+L("无法读取本任务台账，不能核对声明引用的请求号：%v"), err)}
	}
	own := task + "/" + from + "-"
	var errs []string
	bad := func(format string, args ...any) {
		errs = append(errs, "[nakama-declaration] "+fmt.Sprintf(format, args...))
	}
	exec := func(req string) (message, bool) {
		m, ok := rows[req]
		return m, ok && isExecRow(m)
	}
	notHandoff := L("声明 handoff %q 不是本任务台账里的执行交接：要填交接的请求号（如 %sO1-022），不是版本号，也不是回报号")
	for _, d := range decls {
		src, known := rows[d.handoff]
		if inline {
			switch {
			case known && !isExecRow(src):
				bad(notHandoff, d.handoff, task+"/")
			case !known && (d.target != selfTarget && d.target != d.handoff || !validReqID(d.handoff) || !strings.HasPrefix(d.handoff, own)):
				bad(notHandoff, d.handoff, task+"/")
			}
			if d.target != selfTarget {
				if _, exists := rows[d.target]; exists {
					bad(L("内联 change 的 target %q 是已有请求号：省略 target，即指本交接"), d.target)
				} else if !strings.HasPrefix(d.target, own) {
					bad(L("内联 change 的 target %q 不可能是本交接的请求号：省略 target，即指本交接"), d.target)
				}
			}
			continue
		}
		if _, ok := exec(d.handoff); !ok {
			bad(notHandoff, d.handoff, task+"/")
		} else if d.kind != "change" && src.To != to {
			bad(L("声明 handoff %q 是发给 %s 的交接：声明要发给同一个成员"), d.handoff, src.To)
		}
		if d.target != "" {
			if dst, ok := exec(d.target); !ok || dst.To != to {
				bad(L("声明 target %q 须为发给 %s 的执行交接的请求号"), d.target, to)
			}
		}
		if d.evidence != "" {
			if ev, ok := rows[d.evidence]; !ok {
				bad(L("声明 evidence %q 不是本任务台账里的请求号：要填一个回报的请求号"), d.evidence)
			} else if d.kind == "external" && ev.Fields["status"] == "" {
				bad(L("声明 evidence %q 不是回报：external 要填带 --status 的回报请求号"), d.evidence)
			}
		}
	}
	return errs
}

// inlineReqCheck 在请求号分配后核对内联 change 里手写的本交接请求号；猜错的声明落盘后无法改正。
// 第二个返回值只在请求号写错时为真：台账读不到不算发送方写错。
func inlineReqCheck(body, file, from, to string, fields map[string]string, ledger func() (map[string]message, error)) func(string) (string, bool) {
	return func(req string) (string, bool) {
		if ledger == nil || kindOf(from) != "owner" || kindOf(to) != "worker" || fields["handoff"] == "" || fields["reply"] != "async" {
			return "", false
		}
		rows, err := ledger()
		if err != nil {
			return fmt.Sprintf(L("无法读取本任务台账，不能核对声明引用的请求号：%v"), err), false
		}
		for _, b := range extractFenced(body) {
			if b.kind != "declaration" {
				continue
			}
			decls, _ := parseDeclBlockAt(b, file, ledgerMessage{message: message{Req: selfTarget}}, true, true)
			for _, d := range decls {
				guess := d.target
				if _, known := rows[d.handoff]; !known && guess == selfTarget {
					guess = d.handoff
				}
				if guess != selfTarget && guess != req {
					return fmt.Sprintf(L("内联 change 写的请求号 %q 与本交接实际请求号 %s 不符，未投递、未写台账：省略 target，即指本交接"), guess, req), true
				}
			}
		}
		return "", false
	}
}

// checkBackfills 用 accept 的补录规则预检 backfills：把待发交接当作最后一条已送达的行。只读。
func checkBackfills(body, file, sub, task, from, to string, fields map[string]string) []string {
	targets := splitReqs(fields["backfills"])
	if len(targets) == 0 || kindOf(from) != "owner" || kindOf(to) != "worker" {
		return nil
	}
	rows, _, ledgerErr := readOwnedLedger(filepath.Join(sub, ledgerName), task)
	if ledgerErr != "" {
		return []string{fmt.Sprintf(L("无法读取本任务台账，不能核对 backfills：%s"), ledgerErr)}
	}
	rows = slices.DeleteFunc(rows, crossRow)
	last, _, delivered := indexLedger(rows)
	h := &acceptHandoff{m: ledgerMessage{message: message{Req: selfTarget, From: from, To: to, Delivery: "SENT", Fields: fields}, deliveredFrom: len(rows) + 1}}
	h.parse(body, file)
	if fields["handoff"] == "" || fields["reply"] != "async" || !h.isExec() || len(h.items) == 0 {
		return []string{L("backfills 只能写在带有效索引块的真实执行交接上")}
	}
	groups, _ := buildGroups(sub, delivered)
	g := groups[to]
	if g == nil {
		g = &acceptGroup{recipient: to}
		groups[to] = g
	}
	g.handoffs = append(g.handoffs, h)
	v := &acceptView{groups: groups}
	var errs []string
	for _, p := range targets {
		switch row, known := last[p]; {
		case v.backfillable(g, h, p):
		case known && row.Delivery == "UNKNOWN":
			errs = append(errs, fmt.Sprintf(L("backfills %s：该交接的投递结果不明：先核对是否送达、结清后再发"), p))
		case known && row.Delivery != "SENT":
			errs = append(errs, fmt.Sprintf(L("backfills %s：该交接未送达，去掉 backfills"), p))
		default:
			errs = append(errs, fmt.Sprintf(L("backfills %s 不能由本交接补录：目标须是无索引块的执行交接；同组的须更早，其他 Worker 的须由本交接带 replaces 接手其最后一个交接，且不晚于它"), p))
		}
	}
	return errs
}

// bareEvidenceLines 返回不在任何代码围栏内、却能当作证据行解析的 JSON 对象所在行号。
func bareEvidenceLines(text string) []int {
	var out []int
	var fence byte // 当前围栏字符，0 表示不在围栏内
	width := 0
	for i, line := range strings.Split(text, "\n") {
		s := strings.TrimSpace(line)
		n := 0
		if s != "" && (s[0] == '`' || s[0] == '~') {
			n = len(s) - len(strings.TrimLeft(s, s[:1]))
		}
		switch {
		case fence != 0:
			if n >= width && s[0] == fence && n == len(s) {
				fence = 0
			}
		case n >= 3 && (s[0] == '~' || !strings.Contains(s[n:], "`")):
			fence, width = s[0], n
		case strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}"):
			evs, _ := parseEvidenceBlock(fencedBlock{kind: "evidence", closed: true, lines: []acceptLine{{no: i + 1, text: s}}}, "")
			if len(evs) == 1 {
				out = append(out, i+1)
			}
		}
	}
	return out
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
