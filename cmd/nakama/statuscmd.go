package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/forsakesoul/nakama/internal/runtime/rex"
)

const jsonSchema = 1

type jsonError struct {
	Code    string `json:"code"`
	Runtime string `json:"runtime"`
	TeamID  string `json:"team_id"`
	Message string `json:"message"`
}

// viewRun 遍历编组并收集错误。错误照常写 stderr；JSON 模式另记入 errors，保证 stdout 始终是一个对象。
type viewRun struct {
	a      *app
	json   bool
	strict bool // 读不出的状态目录记为错误，含空列举的非 Herdr 运行时
	errors []jsonError
}

func (v *viewRun) record(code, id, message string) {
	runtime := ""
	if code == "team_invalid" || code == "team_not_found" || code == "runtime_list" || code == "task_ledger" || code == "task_dir" {
		runtime = v.a.runtimeName()
	}
	v.errors = append(v.errors, jsonError{Code: code, Runtime: runtime, TeamID: id, Message: message})
}

// guard 执行一个会自行打印错误的步骤，失败时把它打印的最后一条 ERROR 记进 errors。
func (v *viewRun) guard(code, id string, fn func() error) error {
	var seen bytes.Buffer
	orig := v.a.stderr
	v.a.stderr = io.MultiWriter(orig, &seen)
	err := fn()
	v.a.stderr = orig
	if err != nil {
		message := err.Error()
		lines := strings.Split(strings.TrimSpace(seen.String()), "\n")
		for _, l := range lines {
			if m, ok := strings.CutPrefix(l, "ERROR: "); ok {
				message = m
			}
		}
		v.record(code, id, message)
	}
	return err
}

func (v *viewRun) emit(body any) {
	enc := json.NewEncoder(v.a.stdout)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(body)
}

// teams 对选中的每个编组调用 visit；调用期间 a.st / a.rt 指向该编组所在运行时。
// cliTeam 非空且不带 --repo 时只看它；--repo 的 --team 只决定同仓基准。
func (v *viewRun) teams(cliTeam string, repo bool, visit func(t *Team)) error {
	a := v.a
	if cliTeam != "" {
		code := "team_ambiguous"
		if rt := os.Getenv("NAKAMA_RUNTIME"); rt != "" && !validRuntime(rt) {
			code = "bad_runtime"
		}
		if err := v.guard(code, cliTeam, func() error { return a.bindTeam(cliTeam) }); err != nil {
			return err
		}
	}
	var repoKey string
	if repo {
		// 不带 --team：先用既有的宿主选择规则定下一个运行时（显式 NAKAMA_RUNTIME 优先），只在该 store 内取基准与枚举。
		if cliTeam == "" {
			code := "host"
			if rt := os.Getenv("NAKAMA_RUNTIME"); rt != "" && !validRuntime(rt) {
				code = "bad_runtime"
			}
			if err := v.guard(code, "", a.selectHost); err != nil {
				return err
			}
		}
		if err := v.guard("repo_base", cliTeam, func() (err error) {
			repoKey, err = a.repoBase(cliTeam)
			return err
		}); err != nil {
			return err
		}
	}
	strict := v.strict || v.json
	list := func() error {
		// 只读采集复用一次列举；本函数之外的发送、输入与决策仍逐次查询。
		if rx, ok := a.rt.(rex.Runtime); ok {
			a.rt = rx.ReadOnlySnapshot()
			defer func() { a.rt = rx }()
		}
		ids, listErr := a.st.listChecked()
		if listErr != nil && strict {
			a.errf("%v", listErr)
			v.record("runtime_list", "", listErr.Error())
		}
		if cliTeam != "" && !repo {
			ids = []string{cliTeam}
		}
		for _, id := range ids {
			if !a.st.exists(id) {
				err := a.st.notFound(id)
				a.errf("%v", err)
				v.record("team_not_found", id, err.Error())
				continue
			}
			// 单个状态文件损坏只报该项，其余编组照常列出；指定 --team 时它就是唯一对象，直接失败。
			t, err := a.st.load(id)
			if err != nil {
				v.record("team_invalid", id, err.Error())
				if id == cliTeam {
					return a.fail("%v", err)
				}
				a.errf("%v", err)
				continue
			}
			if repo {
				if k, _, err := gitProject(t.CWD); err != nil || k != repoKey {
					continue
				}
			}
			// 列举只能回答它开始之前写下的状态（load 之后再取修改时间）。
			if rx, ok := a.rt.(rex.Runtime); ok {
				written := time.Now()
				if fi, err := os.Stat(a.st.file(id)); err == nil {
					written = fi.ModTime()
				}
				rx.ExpireListing(written)
			}
			visit(t)
		}
		return nil
	}
	if cliTeam != "" || repo {
		return list()
	}
	if rt := os.Getenv("NAKAMA_RUNTIME"); rt != "" && !validRuntime(rt) {
		return v.guard("bad_runtime", "", func() error { return a.forEachRuntime(list) })
	}
	if strict {
		return a.forEachRuntimeStrict(list)
	}
	return a.forEachRuntime(list)
}

// ---- status（只读，不取锁）----
func (a *app) cmdStatus(args []string) error {
	v := &viewRun{a: a, json: slices.Contains(args, "--json")}
	teams := []*teamView{}
	var cliTeam string
	repo, peers := false, false
	finish := func(err error) error {
		if v.json {
			v.emit(struct {
				Schema int         `json:"schema"`
				Teams  []*teamView `json:"teams"`
				Errors []jsonError `json:"errors"`
			}{jsonSchema, teams, append([]jsonError{}, v.errors...)})
		}
		return err
	}
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-h" || args[i] == "--help":
			a.outf("%s", L("用法：nakama status [--team <id>] [--repo [--peers]] [--json]\n"))
			return nil
		case args[i] == "--team" && i+1 < len(args):
			i++
			cliTeam = args[i]
		case args[i] == "--repo":
			repo = true
		case args[i] == "--peers":
			peers = true
		case args[i] == "--json":
		default:
			return finish(v.guard("bad_argument", "", func() error { return a.fail(L("未知参数：%s"), args[i]) }))
		}
	}
	if cliTeam != "" {
		if err := v.guard("bad_team_number", cliTeam, func() (err error) {
			cliTeam, err = a.teamArg(cliTeam)
			return err
		}); err != nil {
			return finish(err)
		}
	}
	if peers {
		if !repo {
			return finish(v.guard("bad_argument", "", func() error { return a.fail("%s", L("--peers 须与 --repo 一起使用。")) }))
		}
		return a.statusPeers(cliTeam, v.json)
	}
	progress := repo && !a.callerIsMember()
	if repo && !progress {
		fmt.Fprintln(a.stderr, L("进度只给 Owner 看：当前 pane 是 Worker 或 Advisor，只显示编组摘要。"))
	}
	var blocks []repoTeam
	count := 0
	err := v.teams(cliTeam, repo, func(t *Team) {
		count++
		switch {
		case v.json:
			view := a.collectTeam(t, statusOpts{autoCompact: true, screens: progress})
			if progress {
				problems, _, dirProblem := a.repoProgress(view)
				for _, r := range view.Tasks {
					if problems[r.Name] != "" {
						v.record("task_ledger", t.TeamID, r.Name)
					}
				}
				if dirProblem != "" && view.TaskDir.State != "missing" {
					v.record("task_dir", t.TeamID, dirProblem)
				}
			}
			// 成员看到的 --repo 只有摘要。
			if repo && !progress && view.Inbox != nil {
				view.Inbox.LedgerProblem = nil
			}
			teams = append(teams, view)
			// 告警与文本模式同源：走同一个渲染器，只丢弃 stdout。
			out := a.stdout
			a.stdout = io.Discard
			a.renderTeam(view)
			a.stdout = out
		case progress:
			blocks = append(blocks, a.renderRepoTeam(a.collectTeam(t, statusOpts{screens: true})))
		case repo:
			a.statusRepoLine(t)
		default:
			a.renderTeam(a.collectTeam(t, statusOpts{autoCompact: true}))
		}
	})
	a.printRepoTeams(blocks)
	if err == nil && count == 0 && !v.json {
		a.outf("%s", L("（暂无编组）\n"))
	}
	// 接回提示会写标记文件，--repo 保证只读。
	if !v.json && !repo {
		a.rebindHint()
	}
	return finish(err)
}
