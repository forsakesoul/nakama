package main

// agy 的用量在会话库里：steps.metadata 的字段 9 是用量、字段 8 是时间，gen_metadata 只提供模型名。
// 经系统 sqlite3 只读打开，不复制库、不加 nolock，任何异常都丢弃整批。
// 库是 WAL 模式，agy 退出后 -wal、-shm 都删掉，普通只读打不开：只在这时加 immutable，并在读后核对没人动过。

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// agyPanelEvery 是面板里同一个一直在变的库两次读取的最短间隔；每次都是整库重读。
const agyPanelEvery = 5 * time.Minute

const (
	agyTimeout = 2 * time.Second
	agyMaxOut  = 256 << 20
	// 步骤与生成在同一个读事务里取；末行哨兵用来发现截断。
	agySQL = `PRAGMA query_only=1; BEGIN;
SELECT 's', idx, hex(metadata) FROM steps WHERE status = 3 ORDER BY idx;
SELECT 'g', idx, hex(data) FROM gen_metadata ORDER BY idx;
COMMIT; SELECT 'end';`
)

var sqliteBin = "/usr/bin/sqlite3"

// agyRan 在每次起 sqlite3 前调用；测试用它模拟读的过程中库被改写。
var agyRan = func(path string) {}

// agyIdle：没有连接开着这个库（-wal 与 -shm 都不在）。
func agyIdle(path string) bool {
	_, wal := os.Stat(path + "-wal")
	_, shm := os.Stat(path + "-shm")
	return errors.Is(wal, fs.ErrNotExist) && errors.Is(shm, fs.ErrNotExist)
}

var agyURIEscape = strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23", " ", "%20")

// agyState 是库与 -wal 的 inode、大小、纳秒 mtime；-shm 读的时候就会被改，只看在不在。
func agyState(path string) string {
	var b strings.Builder
	for _, p := range []string{path, path + "-wal"} {
		if fi, err := os.Stat(p); err == nil {
			ino := uint64(0)
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				ino = st.Ino
			}
			fmt.Fprintf(&b, "%d.%d.%d;", ino, fi.ModTime().UnixNano(), fi.Size())
		} else {
			b.WriteString("-;")
		}
	}
	_, err := os.Stat(path + "-shm")
	fmt.Fprint(&b, err == nil)
	return b.String()
}

// usageError 是带稳定原因码的读取失败。
type usageError string

func (e usageError) Error() string { return string(e) }

// usageWhy 返回读取失败的原因码。
func usageWhy(err error) string {
	var why usageError
	if errors.As(err, &why) {
		return string(why)
	}
	return "transcript_unreadable"
}

// agyDB 返回会话库路径；会话号不合法或库不存在时为空。
func agyDB(session string) string {
	if !agyUUIDRe.MatchString(session) {
		return ""
	}
	path := filepath.Join(os.Getenv("HOME"), ".gemini", "antigravity-cli", "conversations", session+".db")
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return path
}

type cappedBuffer struct {
	bytes.Buffer
	over bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > agyMaxOut {
		b.over = true
		return 0, usageError("db_truncated")
	}
	return b.Buffer.Write(p)
}

// readAgy 读出整个库的用量事件。
func readAgy(ctx context.Context, path string) (*parsedTranscript, error) {
	if _, err := os.Stat(sqliteBin); err != nil {
		return nil, usageError("no_sqlite")
	}
	ctx, cancel := context.WithTimeout(ctx, agyTimeout)
	defer cancel()
	target, idle, before := path, agyIdle(path), agyState(path)
	if idle {
		target = "file:" + agyURIEscape.Replace(path) + "?immutable=1"
	}
	cmd := exec.CommandContext(ctx, sqliteBin, "-init", os.DevNull, "-batch", "-bail", "-readonly", "-cmd", ".timeout 100", target, agySQL)
	var out, diag cappedBuffer
	cmd.Stdout, cmd.Stderr = &out, &diag
	agyRan(path)
	err := cmd.Run()
	_, noShm := os.Stat(path + "-shm")
	_, hasWal := os.Stat(path + "-wal")
	switch {
	// immutable 读到的内容在有人写过之后可能是拼凑的。
	case idle && agyState(path) != before:
		return nil, usageError("db_changing")
	case ctx.Err() != nil:
		return nil, usageError("db_timeout")
	case out.over:
		return nil, usageError("db_truncated")
	case err != nil && strings.Contains(diag.String(), "locked"):
		return nil, usageError("db_busy")
	// 只剩 -wal（agy 异常退出）：不能加 immutable，否则漏掉还没并入库的用量。
	case err != nil && hasWal == nil && noShm != nil:
		return nil, usageError("db_wal_only")
	case err != nil:
		return nil, usageError("transcript_unreadable")
	}
	return parseAgyDump(path, out.Bytes())
}

// parseAgyDump 把查询结果换成逐请求事件。认不出的记录与没有时间的记录计入坏行。
func parseAgyDump(path string, dump []byte) (*parsedTranscript, error) {
	p := &parsedTranscript{kind: "agy", path: path}
	type step struct {
		idx  uint64
		meta []byte
	}
	var steps []step
	models := map[uint64]string{} // 首个步骤索引 → 模型
	ended := false
	// 十六进制原地解码，dump 之后不再当文本用。
	for len(dump) > 0 {
		var line []byte
		line, dump, _ = bytes.Cut(dump, []byte("\n"))
		tag, rest, _ := bytes.Cut(line, []byte("|"))
		if string(tag) == "end" {
			ended = true
			continue
		}
		if string(tag) != "s" && string(tag) != "g" {
			continue
		}
		num, blob, _ := bytes.Cut(rest, []byte("|"))
		idx, e1 := strconv.ParseUint(string(num), 10, 64)
		n, e2 := hex.Decode(blob, blob)
		if e1 != nil || e2 != nil {
			return nil, usageError("db_truncated")
		}
		b := blob[:n]
		if string(tag) == "s" {
			steps = append(steps, step{idx, b})
			continue
		}
		top, ok := protoFields(b)
		if !ok {
			continue
		}
		first, ok := top.firstIndex(2)
		inner, ok2 := protoFields(top.bytes(1))
		if ok && ok2 {
			if name := string(inner.bytes(19)); name != "" {
				models[first] = name
			}
		}
	}
	if !ended {
		return nil, usageError("db_truncated")
	}
	firsts := slices.Sorted(maps.Keys(models))
	model, next := "", 0
	for _, st := range steps {
		p.lines++
		meta, ok := protoFields(st.meta)
		if !ok {
			p.bad++
			continue
		}
		// 取首个索引不大于本步骤的最近一条生成：生成的首个步骤可能没有完成。
		for ; next < len(firsts) && firsts[next] <= st.idx; next++ {
			model = models[firsts[next]]
		}
		raw := meta.bytes(9)
		if raw == nil {
			continue
		}
		usage, ok := protoFields(raw)
		ts, ok2 := protoFields(meta.bytes(8))
		sec, hasSec := ts.number(1)
		nanos, _ := ts.number(2)
		input, has2 := usage.number(2)
		output, has3 := usage.number(3)
		read, has5 := usage.number(5)
		if !ok || !ok2 || !hasSec || !has2 && !has3 && !has5 {
			p.bad++
			continue
		}
		name := model
		if name == "" {
			name = unknownModel
		}
		at := time.Unix(int64(sec), int64(nanos)).UTC()
		id := "agy:" + filepath.Base(path) + ":" + strconv.FormatUint(st.idx, 10)
		p.claude = append(p.claude, claudeEvent{at, usageRecord{id: id, at: at, model: name,
			u: tokenUsage{Input: int64(input), CacheRead: int64(read), Output: int64(output)}}})
	}
	return p, nil
}

type protoField struct {
	num    uint64
	varint uint64
	data   []byte // 长度前缀字段的内容；其余类型为 nil
}

type protoMessage []protoField

// protoFields 解析一层 protobuf；只认 varint、定长与长度前缀。
func protoFields(b []byte) (protoMessage, bool) {
	var out protoMessage
	for len(b) > 0 {
		key, n := binary.Uvarint(b)
		if n <= 0 {
			return nil, false
		}
		b = b[n:]
		f := protoField{num: key >> 3}
		var size uint64
		switch key & 7 {
		case 0:
			v, n := binary.Uvarint(b)
			if n <= 0 {
				return nil, false
			}
			f.varint, size = v, uint64(n)
		case 1:
			size = 8
		case 5:
			size = 4
		case 2:
			l, n := binary.Uvarint(b)
			if n <= 0 || l > uint64(len(b)-n) {
				return nil, false
			}
			b = b[n:]
			f.data, size = b[:l:l], l
		default:
			return nil, false
		}
		if size > uint64(len(b)) {
			return nil, false
		}
		b = b[size:]
		out = append(out, f)
	}
	return out, true
}

func (m protoMessage) bytes(num uint64) []byte {
	for _, f := range m {
		if f.num == num {
			return f.data
		}
	}
	return nil
}

func (m protoMessage) number(num uint64) (uint64, bool) {
	for _, f := range m {
		if f.num == num && f.data == nil {
			return f.varint, true
		}
	}
	return 0, false
}

// firstIndex 取 repeated 整数字段的首个值，打包与不打包两种写法都认。
func (m protoMessage) firstIndex(num uint64) (uint64, bool) {
	for _, f := range m {
		if f.num != num {
			continue
		}
		if f.data == nil {
			return f.varint, true
		}
		v, n := binary.Uvarint(f.data)
		return v, n > 0
	}
	return 0, false
}
