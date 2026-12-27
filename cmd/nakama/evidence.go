package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// evidenceRow 是 nakama-evidence 块中的一行，字段顺序与 spec/v1/08-acceptance.md 的示例一致。
type evidenceRow struct {
	ID          string    `json:"id"`
	Result      string    `json:"result"`
	Check       string    `json:"check"`
	Env         string    `json:"env"`
	Artifact    string    `json:"artifact,omitempty"`
	ArtifactSHA string    `json:"artifact_sha256,omitempty"`
	Snapshot    *snapshot `json:"snapshot,omitempty"`
}

// cmdEvidence 只读：输出一行合规的证据 JSON，供 nakama-evidence 块使用；输出前按投递校验自检。
func (a *app) cmdEvidence(args []string) error {
	v, help, err := a.parseArgs(args,
		L("用法：nakama evidence --id <id> --result pass|fail|blocked|not_run --check <说明> --env local|ci:<run>|browser[:x]|manual[:x]|review[:x]\n                [--repo <路径> --base <rev> (--paths p1,p2 | --all)] [--artifact <路径>]\n"),
		[]string{"--id", "--result", "--check", "--env", "--repo", "--base", "--paths", "--artifact"}, []string{"--all"})
	if help || err != nil {
		return err
	}
	id, result, check, env := first(v["--id"]), first(v["--result"]), first(v["--check"]), first(v["--env"])
	repo, base, paths, artifact := first(v["--repo"]), first(v["--base"]), first(v["--paths"]), first(v["--artifact"])
	_, all := v["--all"]
	if id == "" {
		return a.fail(L("--id 必须提供。"))
	}
	if !acceptResults[result] {
		return a.fail(L("--result 只能是 pass、fail、blocked 或 not_run。"))
	}
	via, ok := evidenceVia(env)
	if !ok {
		return a.fail(L("--env 取值非法：须为 local、ci:<run>、browser[:x]、manual[:x] 或 review[:x]（ci 必须写明 run）。"))
	}
	ev := evidenceRow{ID: id, Result: result, Check: check, Env: env}
	needSnap := via == "local" || via == "review"
	if needSnap || repo != "" || base != "" || paths != "" || all {
		if repo == "" || base == "" {
			return a.fail(L("local、review 证据与带快照的证据必须同时提供 --repo 与 --base。"))
		}
		if all == (paths != "") {
			return a.fail(L("--paths 与 --all 必须二选一。"))
		}
		var pathspec []string
		if !all {
			for _, p := range strings.Split(paths, ",") {
				if p == "" {
					return a.fail(L("--paths 含空路径。"))
				}
				pathspec = append(pathspec, p)
			}
		}
		s, err := takeSnapshot(repo, base, pathspec)
		if err != nil {
			return a.fail("%v", err)
		}
		ev.Snapshot = &s
	}
	if artifact != "" {
		p, err := filepath.Abs(artifact)
		if err != nil {
			return a.fail(L("产物路径无效：%s"), artifact)
		}
		fi, err := os.Lstat(p)
		if err != nil || !fi.Mode().IsRegular() {
			return a.fail(L("--artifact 须为可读的普通文件：%s"), artifact)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return a.fail(L("--artifact 须为可读的普通文件：%s"), artifact)
		}
		sum := sha256.Sum256(data)
		ev.Artifact, ev.ArtifactSHA = p, hex.EncodeToString(sum[:])
	}
	line, err := json.Marshal(ev)
	if err != nil {
		return a.fail("%v", err)
	}
	// 自检：与 send 对证据块的校验完全相同，保证输出可以直接投递。
	b := fencedBlock{kind: "evidence", start: 1, lines: []acceptLine{{no: 1, text: string(line)}}, closed: true}
	if errs := checkEvidenceBlock(b, "nakama evidence"); len(errs) > 0 {
		return a.fail("%s", L("生成的证据行未通过自检：")+strings.Join(errs, L("；")))
	}
	fmt.Fprintln(a.stdout, string(line))
	return nil
}
