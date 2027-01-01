package main

// 编组短编号：状态根下的一张表，所有运行时共用。只增不删、编号不复用；
// 长编号仍是编组的身份，短编号只在命令入口换成长编号。

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	numbersName     = "team-numbers.json"
	numbersLockName = "team-numbers.lock" // 单独的固定文件：表本身会被 rename 替换，不能当锁
	numbersSchema   = 1
	numbersWait     = 5 * time.Second
)

type numberTable struct {
	Schema int            `json:"schema"`
	Next   int            `json:"next"`
	Teams  map[string]int `json:"teams"` // <运行时>/<长编号> → 短编号
}

type numberedTeam struct{ runtime, id string }

func (n numberedTeam) key() string { return n.runtime + "/" + n.id }

func isTeamNumber(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// openPlain 只打开普通文件：链接、管道、目录一律拒绝，也不会卡在管道上。
func openPlain(path string, flag int) (*os.File, error) {
	f, err := os.OpenFile(path, flag|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = lerrf(L("不是普通文件：%s"), path)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// encodeNumbers 是表唯一的落盘写法；读的时候要求逐字节一致，重复键和手工改过的内容因此过不了。
func encodeNumbers(t *numberTable) ([]byte, error) {
	b, err := json.MarshalIndent(t, "", "  ")
	return append(b, '\n'), err
}

// loadNumbers 读并校验编号表；只有路径确实不存在才是空表。任何一项不对都整表拒绝，不修、不重建。
func (s store) loadNumbers() (*numberTable, error) {
	path := filepath.Join(s.base().dir, numbersName)
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return &numberTable{Schema: numbersSchema, Next: 1, Teams: map[string]int{}}, nil
	}
	f, err := openPlain(path, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	var t numberTable
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	same, err := encodeNumbers(&t)
	if err != nil {
		return nil, err
	}
	bad := t.Schema != numbersSchema || len(t.Teams) == 0 || t.Next < 1 || !bytes.Equal(same, b)
	seen := map[int]bool{}
	for key, n := range t.Teams {
		rt, id, ok := strings.Cut(key, "/")
		bad = bad || !ok || !slices.Contains(runtimeNames, rt) || !prefixStateRe.MatchString(id) || n < 1 || n >= t.Next || seen[n]
		seen[n] = true
	}
	if bad {
		return nil, lerrf(L("编号表内容不合规或版本不认识：%s"), path)
	}
	return &t, nil
}

// addNumbers 在锁内重读，按给定顺序给还没有编号的组编号，一次原子替换。锁内不取编组锁、不调宿主。
func (s store) addNumbers(teams []numberedTeam) error {
	dir := s.base().dir
	if err := mkdirSecure(dir); err != nil {
		return err
	}
	f, err := openPlain(filepath.Join(dir, numbersLockName), os.O_RDWR|os.O_CREATE)
	if err != nil {
		return err
	}
	defer f.Close() // 关闭即放锁
	if !flockWithin(f, numbersWait) {
		return errors.New(L("编号表被另一个进程占用"))
	}
	t, err := s.loadNumbers()
	if err != nil {
		return err
	}
	added := false
	for _, x := range teams {
		if _, ok := t.Teams[x.key()]; ok || !prefixStateRe.MatchString(x.id) {
			continue
		}
		if t.Next == math.MaxInt {
			return lerrf(L("编号表内容不合规或版本不认识：%s"), filepath.Join(dir, numbersName))
		}
		t.Teams[x.key()], t.Next, added = t.Next, t.Next+1, true
	}
	if !added {
		return nil
	}
	b, err := encodeNumbers(t)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, numbersName), b)
}

// numberTeams 建组后补号。失败只告警：编号只是方便指认，不能让建组失败。
func (a *app) numberTeams(last string) {
	if err := a.st.backfillNumbers(numberedTeam{a.runtimeName(), last}); err != nil {
		a.warnf(L("没能分配编组短编号（长编号照常可用）：%v"), err)
	}
}

// backfillNumbers 给所有还没编号的组补号，只读状态目录，不问宿主：在册的组按状态文件修改时间
// 从新到旧（同时间按长编号），归档的排在后面按长编号；last 非空时是刚建的组，排最后。
// 顺序只影响第一次补号。
func (s store) backfillNumbers(last numberedTeam) error {
	table, err := s.loadNumbers()
	if err != nil {
		return err
	}
	missing := func(x numberedTeam) bool {
		_, ok := table.Teams[x.key()]
		return !ok && x != last
	}
	type liveTeam struct {
		numberedTeam
		mod time.Time
	}
	var live []liveTeam
	var archived []numberedTeam
	for _, rt := range runtimeNames {
		st := s.sub(rt)
		ids, err := st.listChecked()
		if err != nil {
			return err
		}
		for _, id := range ids {
			if x := (numberedTeam{rt, id}); missing(x) {
				var mod time.Time
				if fi, err := os.Stat(st.file(id)); err == nil {
					mod = fi.ModTime()
				}
				live = append(live, liveTeam{x, mod})
			}
		}
		ents, err := os.ReadDir(st.archiveDir())
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, e := range ents {
			if id, ok := strings.CutSuffix(e.Name(), ".json"); ok && e.Type().IsRegular() && missing(numberedTeam{rt, id}) {
				archived = append(archived, numberedTeam{rt, id})
			}
		}
	}
	byID := func(x, y numberedTeam) int { return strings.Compare(x.id+"/"+x.runtime, y.id+"/"+y.runtime) }
	slices.SortFunc(live, func(x, y liveTeam) int {
		return cmp.Or(y.mod.Compare(x.mod), byID(x.numberedTeam, y.numberedTeam))
	})
	slices.SortFunc(archived, byID)
	var all []numberedTeam
	for _, x := range live {
		all = append(all, x.numberedTeam)
	}
	all = append(all, archived...)
	if last.id != "" {
		all = append(all, last)
	}
	if len(all) == 0 {
		return nil
	}
	return s.addNumbers(all)
}

// lookupNumber 把纯数字换成（运行时，长编号）。ok=false 表示没有这个号；非数字原样返回。
func (a *app) lookupNumber(raw string) (id, runtime string, ok bool, err error) {
	if !isTeamNumber(raw) {
		return raw, "", true, nil
	}
	t, err := a.st.loadNumbers()
	if err != nil {
		return "", "", false, err
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return "", "", false, nil
	}
	for key, v := range t.Teams {
		if v == n {
			runtime, id, _ = strings.Cut(key, "/")
			return id, runtime, true, nil
		}
	}
	return "", "", false, nil
}

// teamArg 解析命令里指明编组的参数：短编号换成长编号，并让随后的 bindTeam 只用它所属的运行时。
func (a *app) teamArg(raw string) (string, error) {
	id, rt, ok, err := a.lookupNumber(raw)
	switch {
	case err != nil:
		return "", a.fail(L("编号表读不出，不能按编号找编组（%v）；改用长编组 ID。"), err)
	case !ok:
		return "", a.fail(L("没有 %s 号编组。"), raw)
	case rt == "":
		return id, nil
	}
	if env := os.Getenv("NAKAMA_RUNTIME"); env != "" && env != rt {
		return "", a.fail(L("%s 号是 %s 的编组，与 NAKAMA_RUNTIME=%s 不符。"), raw, rt, env)
	}
	if a.pinned == nil {
		a.pinned = map[string]string{}
	}
	a.pinned[id] = rt
	return id, nil
}

// numberOf 是编组的短编号，没有或读不出是 0；一次命令只读一次表。
func (a *app) numberOf(id string) int {
	if a.numbers == nil {
		t, err := a.st.loadNumbers()
		if err != nil {
			t = &numberTable{}
		}
		a.numbers = t
	}
	return a.numbers.Teams[numberedTeam{a.runtimeName(), id}.key()]
}

// numberText 是给人看的编号（“12 号”），没有编号是空串。
func numberText(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(L("%d 号"), n)
}

// idWithNumber 是长编号后面跟短编号。
func (a *app) idWithNumber(id string) string {
	if n := a.numberOf(id); n > 0 {
		return id + " " + numberText(n)
	}
	return id
}
