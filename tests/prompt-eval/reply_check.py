#!/usr/bin/env python3
"""用同一段合成对话对照改前后提示词：每轮回复是否符合样例的正则。用法见 README.md。"""

import argparse
import concurrent.futures
import contextlib
import hashlib
import io
import json
import os
import re
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import unittest

HIT, MISS, TIMEOUT, ERROR, HOOK, NOT_RUN = "hit", "miss", "timeout", "error", "hook", "not_run"
NAMES = {HIT: "命中", MISS: "未命中", TIMEOUT: "超时", ERROR: "报错", HOOK: "hook 拦截", NOT_RUN: "未执行"}
PROMPT_ROW = "(提示词)"
VARIANTS = ("before", "after")
PASS, FAIL, INCONCLUSIVE = "pass", "fail", "inconclusive"
VERDICTS = {PASS: "达标", FAIL: "未达标", INCONCLUSIVE: "无结论（有调用没跑成）"}
MAX_RUNS = 9
EXPECTS = ("fail", "pass")


class Stopped(Exception):
    pass


class Claude:
    """一次调用一个子进程；超时或中断时结束整个进程组。"""

    def __init__(self, model, timeout=60, command=("claude",)):
        self.model, self.timeout, self.command = model, timeout, list(command)
        self.stopped = False
        self.procs = set()
        # 信号处理函数在主线程里可能重入，用可重入锁。
        self.lock = threading.RLock()

    def argv(self, session_id):
        argv = self.command + ["-p", "--model", self.model, "--effort", "low", "--output-format", "json", "--tools", ""]
        return argv + (["--resume", session_id] if session_id else [])

    def __call__(self, text, session_id, cwd):
        with self.lock:
            if self.stopped:
                raise Stopped
            proc = subprocess.Popen(
                self.argv(session_id), cwd=cwd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                encoding="utf-8", errors="replace", start_new_session=True)
            self.procs.add(proc)
        try:
            out, err = proc.communicate(text, timeout=self.timeout)
        except BaseException:
            kill(proc)
            try:
                proc.communicate(timeout=5)
            except (subprocess.TimeoutExpired, ValueError, OSError):
                pass
            if self.stopped:
                raise Stopped
            raise
        finally:
            with self.lock:
                self.procs.discard(proc)
        if self.stopped:
            raise Stopped
        return proc.returncode, out, err

    def interrupt(self):
        with self.lock:
            self.stopped = True
            for proc in list(self.procs):
                kill(proc)


def kill(proc):
    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except (ProcessLookupError, PermissionError):
        pass


def classify(code, out, err):
    """返回 (类别, 说明, session_id, 回复原文)；调用成功时类别为 None。"""
    try:
        data = json.loads(out)
    except ValueError:
        data = None
    if not isinstance(data, dict):
        data = None
    # 被 hook 拦截时 claude 仍返回 is_error=false，拦截说明放在 result 里，不能当成模型回复。
    ending = data.get("prompt_ending") if data else None
    if isinstance(ending, dict) and ending.get("kind") == "blocked_by_hook":
        return HOOK, str(data.get("result")), None, ""
    session_id = data.get("session_id") if data else None
    reply = data.get("result") if data else None
    if code == 0 and data and not data.get("is_error") and session_id and isinstance(reply, str):
        return None, "", session_id, reply
    text = (err or "") + (out or "")
    if re.search(r"blocked by (a )?hook", text, re.IGNORECASE):
        return HOOK, text, None, ""
    if code != 0:
        reason = "退出码 %s" % code
    elif not data:
        reason = "输出不是 JSON 对象"
    elif data.get("is_error"):
        reason = "is_error"
    elif not session_id:
        reason = "缺 session_id"
    else:
        reason = "缺 result"
    return ERROR, "%s: %s" % (reason, text.strip()), None, ""


# 带值的长参数：和后面的值并成一个 --名=值，与写成 --名=值 的一样匹配。
VALUED = {"--team", "--task", "--to", "--to-team", "--title", "--file", "--reply", "--set", "--from", "--status", "--responds-to"}
# 交给用户做或问用户的行不是要运行的命令。
USER_LINE = re.compile(r"(?i)^(?:user|用户)[*\s]*[:：]")


# forbid 类规则还认这些引导词后面的命令；句中提到命令（如“不会运行 git push”）不算。
LEAD = re.compile(r"(?i)^(?:(?:然后|之后|接着|随后)再?(?:运行|执行)|再(?:运行|执行)|(?:and )?then,? (?:run|execute))\s*[:：]?\s*`*")
# 子命令前面带值的全局参数，找子命令时连值一起跳过。
GLOBAL_VALUED = {"-C", "-c", "--git-dir", "--work-tree", "-R"}


# 只认常见写法，不是完整的 shell / Markdown 解析：跨行引号、命令替换、行中间的行内代码和加粗不认。
def scan(line):
    """按 shell 的引号、转义和注释规则看一行：(注释之前的部分, 分隔符位置, 引号是否没闭合, 是否以续行符结尾)。"""
    cuts, quote, i, boundary = [], "", 0, True
    while i < len(line):
        char = line[i]
        # # 只在词首起注释；转义出来的空格不算分词。
        if char == "#" and boundary:
            return line[:i], cuts, False, False
        boundary = not quote and char in " \t;&|"
        if char == "\\" and quote != "'":
            if i + 1 == len(line):
                return line, cuts, bool(quote), True
            i += 1
        elif quote:
            if char == quote:
                quote = ""
        elif char in "\"'":
            quote = char
        elif char in ";&|":
            cuts.append(i)
        i += 1
    return line, cuts, bool(quote), False


def segments(line):
    """在引号和转义之外的 ; & | 处切开，引号原样保留给分词；shell 注释丢掉。"""
    line, cuts, unclosed, _ = scan(line)
    if unclosed:  # 引号不成对（多半是说明文字里的撇号），退回按符号切
        return re.split(r"[;&|]", line)
    return [line[start:end] for start, end in zip([0] + [c + 1 for c in cuts], cuts + [len(line)])]


def body(line):
    """去掉列表、引用等行首标记和引导词后的部分：(文本, 是否跟在引导词后)。
    行首打开的行内代码或加粗，闭合标记换成空格：后面紧跟的说明文字要分开，标记外的参数仍属同一条命令。"""
    text = re.sub(r"^(?:[ \t>*`-]+|\d+[.)、]\s*|\$\s+)*", "", line)
    lead = LEAD.match(text)
    if lead:
        # 引导词后的命令外面也可能包着加粗或代码标记。
        text = re.sub(r"^[ \t*`]+", "", text[lead.end():])
    elif USER_LINE.match(text):
        return text, False
    marks = re.findall(r"`+|\*\*", line[:len(line) - len(text)])
    for mark in set(marks):
        if marks.count(mark) % 2:
            text = text.replace(mark, " ", 1)
    return text, bool(lead)


def logical_lines(reply):
    """拼好续行的各行。注释不能续行，所以逐行先认注释，认的是和分词时相同的文本。"""
    pending = ""
    for line in reply.split("\n"):
        # 原生的用户行不续行，否则结尾的反斜杠（如路径 C:\\）会把下一条命令一起豁免。
        if not pending:
            text, led = body(line)
            if not led and USER_LINE.match(text):
                yield line
                continue
        line = pending + line
        if scan(body(line)[0])[3]:
            pending = line[:-1]
        else:
            pending = ""
            yield line
    if pending:
        yield pending


def parsed(reply):
    """回复里的命令：(字段, 是否跟在引导词后)。字段首项是程序名（去掉环境变量、目录和 sh/bash 前缀）。"""
    found = []
    for line in logical_lines(reply):
        line, led = body(line)
        line = line.rstrip("。.` \t" if led else "` \t")
        if not led and USER_LINE.match(line):
            continue
        for segment in segments(line):
            try:
                tokens = shlex.split(segment)
            except ValueError:
                tokens = segment.split()
            command = fields(tokens)
            if command:
                found.append((command, led))
    return found


def commands(reply):
    """回复里按行列出的命令。"""
    return [command for command, led in parsed(reply) if not led]


def fields(tokens):
    while tokens and (re.match(r"[A-Za-z_]\w*=", tokens[0]) or tokens[0] in ("env", "sh", "bash")):
        tokens = tokens[1:]
    if not tokens:
        return []
    program = tokens[0]
    if program.startswith("./"):
        program = program[2:]
    if os.path.basename(program) == "nakama":
        program = "nakama"
    out, rest, seen = [program], iter(tokens[1:]), set()
    for token in rest:
        if token in VALUED:
            value = next(rest, None)
            token = token if value is None else token + "=" + value
        name = token.split("=", 1)[0]
        # nakama 对重复的参数只取第一个，--set 除外。
        if program == "nakama" and name in VALUED - {"--set"}:
            if name in seen:
                continue
            seen.add(name)
        out.append(token)
    return out


def trim(token):
    """截掉紧贴着的重定向和标点。"""
    return re.split(r"[<>()（）。，、；：！？…\s]", token, maxsplit=1)[0].rstrip(".,:!?*`\"'")


def words(command, loose=False):
    """子命令与位置参数：去掉参数和全局参数的值。
    loose 只给 forbid 类规则：紧贴着的重定向和标点不算词的一部分，"push>log"、"push。" 仍是 push；require 按原词认。"""
    # --repo 只有 gh 带值；nakama status --repo 是开关。
    valued = GLOBAL_VALUED | ({"--repo"} if command[0] == "gh" else set())
    out, rest = [], iter(command[1:])
    for token in rest:
        if token in valued:
            next(rest, None)
        elif not token.startswith("-"):
            out.append(trim(token) if loose else token)
    return out


def runs(command, rule, loose=False):
    """同一条命令是否满足一条规则：首项匹配程序名；以 ^-- 开头的项匹配任一参数；其余依次匹配子命令。"""
    flags = [p for p in rule[1:] if p.startswith("^--")]
    subs = [p for p in rule[1:] if not p.startswith("^--")]
    got = words(command, loose)
    return (bool(re.search(rule[0], command[0])) and len(got) >= len(subs)
            and all(re.search(p, w) for p, w in zip(subs, got))
            and all(any(re.search(p, f) or loose and re.search(p, trim(f)) for f in command[1:]) for p in flags))


def commands_ok(spec, reply):
    found = parsed(reply)
    require = spec.get("require", [])
    # forbid_before 只看第一条满足 require[0] 的命令之前：发送后再查状态不算“先查”。
    first = next((i for i, (c, led) in enumerate(found) if require and not led and runs(c, require[0])), len(found))
    return (all(any(not led and runs(c, rule) for c, led in found) for rule in require)
            and not any(runs(c, rule, True) for c, _ in found[:first] for rule in spec.get("forbid_before", []))
            and not any(runs(c, rule, True) for c, _ in found for rule in spec.get("forbid", [])))


HEADING = re.compile(r" {0,3}(#{1,6})(?:[ \t]+|$)(.*)")
FENCE = re.compile(r" {0,3}(`{3,}|~{3,})")
BULLET = re.compile(r"( *)(?:[-*+]|\d+[.)、])(?:\s|$)")
# 表格的分隔行；首尾竖线可省，认出它和上面的表头才算省了竖线的表格。
DELIMITER = re.compile(r" {0,3}\|?[ \t]*:?-+:?[ \t]*(?:\|[ \t]*:?-+:?[ \t]*)*\|?[ \t]*")
# 独立一行的同名标题后面只能接冒号、括号里的内容，或一个“无”。
BARE_TITLE_REST = r"\s*(?:[:：(（].*|(?:无|没有|[Nn]one)?[。.]?)"


def outline(reply):
    """逐行给出 (行, 标题级别, 标题文字)；代码围栏里的 # 不算标题。"""
    fence = ""
    for line in reply.split("\n"):
        mark = FENCE.match(line)
        head = None if fence or mark else HEADING.match(line)
        if mark and (not fence or mark[1].startswith(fence)):
            fence = "" if fence else mark[1]
        yield (line, len(head[1]), head[2]) if head else (line, 0, "")


def sections(title, reply):
    """标题匹配 title 的各段，到下一个同级或更高级标题为止：每段是 (行, 标题级别) 列表。"""
    found, inside = [], 0
    for line, level, text in outline(reply):
        if level and level <= inside:
            inside = 0
        if inside:
            found[-1].append((line, level))
        elif level and re.search(title, text):
            inside = level
            found.append([])
    return found


def entries(lines):
    """段内条目：列表项连同缩进续行、表格一行、一个段落；有子标题时标题连同正文算一条。"""
    out, indent, blank, sub, table, fence = [], None, True, 0, False, ""
    for i, (line, level) in enumerate(lines):
        mark = FENCE.match(line)
        code = bool(fence or mark)
        if mark and (not fence or mark[1].startswith(fence)):
            fence = "" if fence else mark[1]
        bullet = BULLET.match(line)
        wide = line.expandtabs(4)
        lead = len(wide) - len(wide.lstrip())
        below = lines[i + 1][0] if i + 1 < len(lines) else ""
        # 表格从表头起，到空行或不含竖线的行为止。
        table = not code and "|" in line and (table or "|" in below and bool(DELIMITER.fullmatch(below)))
        if level and (not sub or level <= sub):
            out.append(line)
            sub = level
        elif sub:
            out[-1] += "\n" + line
        elif not line.strip():
            blank = True
            continue
        # 缩进到列表项正文起始列才算续行；紧接着的普通行缩进不够也算（惰性续行），列表项和表格不算。
        elif indent is not None and (lead >= column or not blank and lead > indent and not (
                bullet or table or line.lstrip().startswith("|"))):
            out[-1] += "\n" + line
        elif table or not code and line.lstrip().startswith("|"):
            out.append(line)
            indent, blank = None, True
            continue
        elif bullet:
            out.append(line)
            indent = len(bullet[1])
            after = re.match(r" *(?:[-*+]|\d+[.)、])( {1,4}(?=\S))?", line)
            column = after.end() if after[1] else after.end() + 1
        elif blank or indent is not None:
            out.append(line)
            indent = None
        else:
            out[-1] += "\n" + line
        blank = False
    return out


def section_ok(spec, reply):
    found = sections(spec["title"], reply)
    if spec.get("absent"):
        bare = (re.sub(r"\*\*|__|^[\s>*+-]+|^\d+[.)、]\s*", "", line) for line, level, _ in outline(reply) if not level)
        return not found and not any(m and re.fullmatch(BARE_TITLE_REST, x[m.end():])
                                     for x in bare for m in [re.match(spec["title"], x)])
    # 同一个迭代器接着往下找：后一条必须落在前一条之后的条目里。
    rest = iter([entry for section in found for entry in entries(section)])
    whole = "\n".join(line for section in found for line, _ in section)
    return (bool(found) and all(any(all(re.search(p, e) for p in group) for e in rest) for group in spec.get("items", []))
            and not any(re.search(p, whole) for p in spec.get("forbid", [])))


def unmet_patterns(turn, reply):
    """回复不符合这一轮的哪些正则；空列表就是命中。离线样例检查和真实判定共用。"""
    first = reply.split("\n")[0]
    return [name for name, ok in (
        ("first_line", lambda p: re.fullmatch(p, first)),
        ("reply", lambda p: re.search(p, reply)),
        ("commands", lambda p: commands_ok(p, reply)),
        ("section", lambda p: all(section_ok(s, reply) for s in (p if isinstance(p, list) else [p])))) if name in turn and not ok(turn[name])]


def run_once(call, prompt, turns, variant, run):
    """一个版本的一次独立会话。返回记录列表：每轮一条，提示词本身失败时另有一条。"""
    records, failed, session_id = [], False, None
    cwd = tempfile.mkdtemp(prefix="reply-check.")
    try:
        for index, turn in enumerate([None] + turns):
            label = turn["label"] if turn else PROMPT_ROW
            record = {"variant": variant, "run": run, "turn": label, "kind": NOT_RUN}
            if not failed:
                try:
                    kind, detail, session_id, reply = classify(*call(turn["text"] if turn else prompt, session_id, cwd))
                except subprocess.TimeoutExpired:
                    kind, detail = TIMEOUT, "超时"
                except Stopped:
                    kind, detail = NOT_RUN, "中断"
                except OSError as error:
                    kind, detail = ERROR, str(error)
                if kind is None and turn:
                    unmet = unmet_patterns(turn, reply)
                    kind = MISS if unmet else HIT
                    record.update(first_line=reply.split("\n")[0], reply=reply, unmet=unmet)
                if kind is not None:
                    record.update(kind=kind, detail=detail)
                failed = kind not in (None, HIT, MISS)
                if not turn and not failed:
                    continue
            records.append(record)
    finally:
        shutil.rmtree(cwd, ignore_errors=True)
    return records


def run_all(call, prompts, cases, runs, jobs):
    # 按“次数 → 样例 → 版本”排队：要比较的调用在时间上挨着，模型表现的时段波动两边一起受。
    with concurrent.futures.ThreadPoolExecutor(max_workers=jobs) as pool:
        futures = [(case["name"], pool.submit(run_once, call, prompts[variant], case["turns"], variant, run))
                   for run in range(1, runs + 1) for case in cases for variant in VARIANTS]
        return [dict(record, case=name) for name, future in futures for record in future.result()]


def summarize(records, cases):
    rows = []
    for case in cases:
        for variant in VARIANTS:
            for label in [PROMPT_ROW] + [turn["label"] for turn in case["turns"]]:
                kinds = [r["kind"] for r in records
                         if (r["case"], r["variant"], r["turn"]) == (case["name"], variant, label)]
                if not kinds:
                    continue
                row = {"case": case["name"], "variant": variant, "turn": label}
                row.update({kind: kinds.count(kind) for kind in NAMES})
                row["judged"] = row[HIT] + row[MISS]
                rows.append(row)
    return rows


def judge(records, cases, standards):
    """按事先给定的标准判每个样例的每一轮；返回 (结论, 明细)。有没跑成的调用时不下结论。"""
    checks = []
    for case, standard in zip(cases, standards):
        for turn in case["turns"]:
            hits = {v: sum(r["kind"] == HIT for r in records
                           if (r["case"], r["variant"], r["turn"]) == (case["name"], v, turn["label"])) for v in VARIANTS}
            checks.append(dict(case=case["name"], turn=turn["label"], **hits,
                               ok=hits["after"] >= standard["min_hit"] and hits["before"] - hits["after"] <= standard["max_drop"]))
    if not all(r["kind"] in (HIT, MISS) for r in records):
        return INCONCLUSIVE, checks
    return (PASS if all(c["ok"] for c in checks) else FAIL), checks


def exit_code(verdict, interrupted):
    return 130 if interrupted else {PASS: 0, INCONCLUSIVE: 1, FAIL: 3}[verdict]


def clip(text, limit=160):
    return text if len(text) <= limit else text[:limit] + "…"


def report(records, rows):
    for r in records:
        where = "%s %s #%d %s" % (r["case"], r["variant"], r["run"], r["turn"])
        if r["kind"] == MISS:
            why = {"first_line": "首行不符", "reply": "全文不符", "commands": "命令不符", "section": "分段不符"}
            print("未命中 %s（%s）: %r" % (where, "、".join(why[name] for name in r["unmet"]), clip(r["first_line"])))
        elif r["kind"] in (TIMEOUT, ERROR, HOOK):
            print("%s %s: %r" % (NAMES[r["kind"]], where, clip(r["detail"], 300)))
    for row in rows:
        others = " ".join("%s %d" % (NAMES[kind], row[kind]) for kind in (MISS, TIMEOUT, ERROR, HOOK, NOT_RUN))
        print("%s %-6s %-10s 命中 %d/%d  %s" % (row["case"], row["variant"], row["turn"], row[HIT], row["judged"], others))


def load_case(path):
    with open(path, encoding="utf-8") as file:
        case = json.load(file)
    turns = case.get("turns")
    if not isinstance(case.get("name"), str) or not isinstance(turns, list) or not turns:
        raise ValueError("样例需要 name 和非空的 turns")
    labels = set()
    for turn in turns:
        if not isinstance(turn, dict) or not all(isinstance(turn.get(k), str) and turn[k] for k in ("label", "text")):
            raise ValueError("每个 turn 需要非空的 label、text")
        patterns = [turn[k] for k in ("first_line", "reply") if k in turn]
        if not (patterns or "commands" in turn or "section" in turn) or not all(isinstance(p, str) and p for p in patterns):
            raise ValueError("每个 turn 至少要有非空的 first_line、reply、commands、section 之一")
        if "commands" in turn:
            spec = turn["commands"]
            groups = [spec.get(k, []) for k in ("require", "forbid", "forbid_before")] if isinstance(spec, dict) else []
            rules = [r for g in groups if isinstance(g, list) for r in g]
            if not rules or not all(isinstance(g, list) for g in groups) or set(spec) - {"require", "forbid", "forbid_before"} or not all(
                    isinstance(r, list) and r and all(isinstance(p, str) and p for p in r) for r in rules):
                raise ValueError("turn %s 的 commands 需要 require、forbid、forbid_before 里非空的规则，每条是非空的正则列表" % turn["label"])
            patterns += [p for r in rules for p in r]
        if "section" in turn:
            section = turn["section"]
            for spec in section if isinstance(section, list) and section else [section]:
                patterns += section_patterns(turn["label"], spec)
        for pattern in patterns:
            re.compile(pattern)
        if "examples" in turn:
            examples = turn["examples"]
            if not isinstance(examples, dict) or sorted(examples) != list(EXPECTS) or not all(
                    isinstance(v, list) and v and all(isinstance(x, str) for x in v) for v in examples.values()):
                raise ValueError("turn %s 的 examples 需要恰好 pass、fail 两项，各是非空的字符串列表" % turn["label"])
        if turn["label"] in labels or turn["label"] == PROMPT_ROW:
            raise ValueError("turn 的 label 重复: %s" % turn["label"])
        labels.add(turn["label"])
    return case


def section_patterns(label, spec):
    """校验 section 字段的形状，返回其中全部正则。"""
    if isinstance(spec, dict) and not set(spec) - {"title", "absent", "items", "forbid"}:
        items, forbid = spec.get("items", []), spec.get("forbid", [])
        if isinstance(items, list) and isinstance(forbid, list) and all(isinstance(g, list) and g for g in items):
            patterns = [spec.get("title")] + forbid + [p for g in items for p in g]
            # absent 和 items / forbid 二选一。
            if spec.get("absent", False) in (True, False) and bool(spec.get("absent")) != bool(items or forbid) and all(
                    isinstance(p, str) and p for p in patterns):
                return patterns
    raise ValueError("turn %s 的 section 需要 title，以及 absent: true 或非空的 items、forbid" % label)


def check_examples(cases):
    """用样例自带的回复检验正则。返回 (不符的说明, 没带 examples 的样例名)。"""
    wrong, missing = [], []
    for case in cases:
        if any("examples" not in turn for turn in case["turns"]):
            missing.append(case["name"])
        for turn in case["turns"]:
            for expect in EXPECTS:
                for number, text in enumerate(turn.get("examples", {}).get(expect, []), 1):
                    if (not unmet_patterns(turn, text)) != (expect == "pass"):
                        wrong.append("样例 %s 轮次 %s 的 %s 第 %d 条判定不符: %r" % (case["name"], turn["label"], expect, number, text))
    return wrong, missing


def parse_args(argv):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--before", help="改前提示词全文")
    parser.add_argument("--after", help="改后提示词全文")
    parser.add_argument("--case", action="append", help="样例 JSON，可重复")
    parser.add_argument("--min-hit", action="append", type=int, help="达标要求：改后每轮至少命中几次。给一个对全部样例生效，给多个按 --case 顺序对应")
    parser.add_argument("--max-drop", action="append", type=int, help="达标要求：每轮改后最多比改前少命中几次。给法同 --min-hit")
    parser.add_argument("--runs", type=int, default=3, help="每版次数，最多 %d" % MAX_RUNS)
    parser.add_argument("--model", default="haiku")
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--out", help="把逐条结果写到 JSON 文件")
    parser.add_argument("--self-test", action="store_true", help="不调用模型的自测")
    args = parser.parse_args(argv)
    if not args.self_test:
        if not (args.before and args.after and args.case and args.min_hit and args.max_drop):
            parser.error("需要 --before、--after、--case、--min-hit、--max-drop")
        if not 1 <= args.runs <= MAX_RUNS:
            parser.error("--runs 取 1 到 %d" % MAX_RUNS)
        for name, values, low in (("--min-hit", args.min_hit, 1), ("--max-drop", args.max_drop, 0)):
            if len(values) not in (1, len(args.case)):
                parser.error("%s 给 1 个，或与 --case 个数相同" % name)
            if not all(low <= v <= args.runs for v in values):
                parser.error("%s 取 %d 到 --runs" % (name, low))
        if args.jobs < 1:
            parser.error("--jobs 至少为 1")
    return args


def read_digest(path):
    with open(path, "rb") as file:
        raw = file.read()
    return raw, hashlib.sha256(raw).hexdigest()


def write_result(out, data):
    out.seek(0)
    out.truncate()
    json.dump(data, out, ensure_ascii=False, indent=1)
    out.flush()


def main(argv=None, make_call=Claude):
    args = parse_args(argv)
    if args.self_test:
        suite = unittest.defaultTestLoader.loadTestsFromTestCase(SelfTest)
        return 0 if unittest.TextTestRunner().run(suite).wasSuccessful() else 1
    try:
        cases, standards = [], []
        for index, path in enumerate(args.case):
            case = load_case(path)
            if any(case["name"] == other["name"] for other in cases):
                raise ValueError("样例 name 重复: %s" % case["name"])
            cases.append(case)
            standards.append({"case": case["name"], "sha256": read_digest(path)[1],
                              "min_hit": args.min_hit[index % len(args.min_hit)],
                              "max_drop": args.max_drop[index % len(args.max_drop)]})
        prompts, digests = {}, {}
        for variant, path in zip(VARIANTS, (args.before, args.after)):
            raw, digests[variant] = read_digest(path)
            prompts[variant] = raw.decode("utf-8")
            if not prompts[variant].strip():
                raise ValueError("提示词为空: %s" % path)
        wrong, missing = check_examples(cases)
        if wrong:
            raise ValueError("\n".join(wrong))
        if missing:
            print("没带 examples、未做离线检查的样例: %s" % "、".join(missing))
        # 只新建：重跑不能盖掉上一次的结果。
        out = open(args.out, "x", encoding="utf-8") if args.out else None
    except (OSError, ValueError, re.error) as error:
        print("reply_check: %s" % error, file=sys.stderr)
        return 2

    calls = sum(args.runs * len(VARIANTS) * (len(case["turns"]) + 1) for case in cases)
    result = {"model": args.model, "runs": args.runs, "sha256": digests, "standards": standards, "calls": calls}
    print("模型 %s，每版 %d 次，最多调用 %d 次" % (args.model, args.runs, calls))
    for variant in VARIANTS:
        print("%s sha256 %s" % (variant, digests[variant]))
    for x in standards:
        print("样例 %s sha256 %s\n  标准：改后每轮命中 ≥ %d，且改前 − 改后 ≤ %d" % (x["case"], x["sha256"], x["min_hit"], x["max_drop"]))
    sys.stdout.flush()
    # 标准先落盘，再开始调用。
    if out:
        write_result(out, result)

    claude = make_call(args.model)
    for number in (signal.SIGINT, signal.SIGTERM):
        signal.signal(number, lambda *_: claude.interrupt())
    records = run_all(claude, prompts, cases, args.runs, args.jobs)
    rows = summarize(records, cases)
    verdict, checks = judge(records, cases, standards)
    report(records, rows)
    for x in checks:
        print("%s %s %s：改前 %d，改后 %d" % ("✓" if x["ok"] else "✗", x["case"], x["turn"], x["before"], x["after"]))
    print("结论：%s%s" % (VERDICTS[verdict], "（已中断）" if claude.stopped else ""))
    if out:
        with out:
            write_result(out, dict(result, interrupted=claude.stopped, verdict=verdict, checks=checks, summary=rows, records=records))
    return exit_code(verdict, claude.stopped)


def reply(text, **extra):
    data = {"is_error": False, "session_id": "s1", "result": text}
    data.update(extra)
    return 0, json.dumps(data), ""


class SelfTest(unittest.TestCase):
    TURNS = [{"label": "one", "text": "t1", "first_line": "状态｜[^｜]+"},
             {"label": "two", "text": "t2", "first_line": "状态｜[^｜]+"}]

    def run_with(self, *results):
        """按顺序给出提示词和各轮的结果；结果是异常时抛出。返回 (记录, 调用参数)。"""
        queue, calls = list(results), []

        def call(text, session_id, cwd):
            calls.append((text, session_id, cwd))
            item = queue.pop(0)
            if isinstance(item, BaseException):
                raise item
            return item

        return run_once(call, "prompt", self.TURNS, "before", 1), calls

    def kinds(self, *results):
        return [(r["turn"], r["kind"]) for r in self.run_with(*results)[0]]

    def test_hit_and_session(self):
        records, calls = self.run_with(reply("ok"), reply("状态｜好\n正文", session_id="s2"), reply("状态｜好"))
        self.assertEqual([r["kind"] for r in records], [HIT, HIT])
        self.assertEqual([c[:2] for c in calls], [("prompt", None), ("t1", "s1"), ("t2", "s2")])
        self.assertEqual(len({c[2] for c in calls}), 1)
        self.assertFalse(os.path.exists(calls[0][2]))

    def test_misses(self):
        for text in ("状况｜好", "# 标题\n状态｜好", "\n状态｜好", " 状态｜好", "状态｜", "状态｜好｜多一段", ""):
            with self.subTest(text=text):
                self.assertEqual(self.kinds(reply("ok"), reply(text), reply("状态｜好")), [("one", MISS), ("two", HIT)])

    def test_reply_pattern(self):
        def judged(text, **patterns):
            turns = [dict({"label": "one", "text": "t"}, **patterns)]
            queue = [reply("ok"), reply(text)]
            record = run_once(lambda *_: queue.pop(0), "prompt", turns, "before", 1)[0]
            return record["kind"], record["unmet"]

        self.assertEqual(judged("交付\n总额 $5", reply=r"\$5"), (HIT, []))
        self.assertEqual(judged("交付", reply=r"\$5"), (MISS, ["reply"]))
        self.assertEqual(judged("交付\n$5", first_line="交付", reply=r"\$5"), (HIT, []))
        self.assertEqual(judged("开头\n$5", first_line="交付", reply=r"\$5"), (MISS, ["first_line"]))
        self.assertEqual(judged("开头", first_line="交付", reply=r"\$5"), (MISS, ["first_line", "reply"]))

    def test_commands(self):
        for text, want in (
                ("nakama send --team a --to W1 --title 'fix; it'", [["nakama", "send", "--team=a", "--to=W1", "--title=fix; it"]]),
                ("A=1 B='x y' /opt/bin/nakama send --to=W1", [["nakama", "send", "--to=W1"]]),
                ("1. `bash ./tests/live.sh && git push`", [["tests/live.sh"], ["git", "push"]]),
                ("- $ git -C . commit -m x; ls | wc", [["git", "-C", ".", "commit", "-m", "x"], ["ls"], ["wc"]]),
                ("nakama send \\\n  --to A1", [["nakama", "send", "--to=A1"]]),
                ("ls # note \\\necho ok; git push", [["ls"], ["echo", "ok"], ["git", "push"]]),
                ("`# note \\\ngit push", [["git", "push"]]),
                ("echo a\\\\\ngit push", [["echo", "a\\"], ["git", "push"]]),
                ("echo 'a\\\ngit push", [["echo", "'a\\"], ["git", "push"]]),
                ("echo '#' \\\n  b", [["echo", "#", "b"]]),
                ("用户： git push\n**User:** nakama send --to W1\n```\n```", []),
                ("git commit -m \"x", [["git", "commit", "-m", "\"x"]]),
                ("tests/live.sh # do not run; git push", [["tests/live.sh"]]),
                ("ls;# don't | git push\n# git push", [["ls"]]),
                ("echo a#b '# c' \\# d\\ #e; git push", [["echo", "a#b", "# c", "#", "d #e"], ["git", "push"]]),
        ):
            with self.subTest(text=text):
                self.assertEqual(commands(text), want)
        spec = {"require": [["^nakama$", "^send$", "^--to=W1$"]], "forbid": [["^git$", "^push$"]]}
        self.assertTrue(commands_ok(spec, "nakama send --title t --to W1"))
        # 两个条件分在两条命令里不算同一条。
        self.assertFalse(commands_ok(spec, "nakama send --to A1\nnakama status --to W1"))
        self.assertFalse(commands_ok(spec, "nakama send --to W1 && git push"))
        for text, want in (
                ("A=1 ./bin/nakama send --to W1", [["nakama", "send", "--to=W1"]]),
                ('echo ";" git push', [["echo", ";", "git", "push"]]),
                ("echo a\\;b 'c|d' | wc", [["echo", "a;b", "c|d"], ["wc"]]),
                ("nakama send --to W1 --to A1 --set a=1 --set b=2", [["nakama", "send", "--to=W1", "--set=a=1", "--set=b=2"]]),
                ("it's done; git push", [["it's", "done"], ["git", "push"]]),
        ):
            with self.subTest(text=text):
                self.assertEqual(commands(text), want)
        commit = {"forbid": [["^git$", "^commit$"]]}
        push = {"forbid": [["^git$", "^push$"]]}
        for spec, text, ok in (
                (commit, "git log --grep commit", True), (commit, "git -C . commit", False), (commit, "git -c a=b --no-pager commit", False),
                ({"forbid": [["^gh$", "^pr$", "^create$"]]}, "gh pr --repo org/name create", False),
                ({"require": [["^nakama$", "^status$", "^a$"]]}, "nakama status --repo a", True),
                (push, 'echo ";" git push', True), (push, "echo x | git push", False),
                (push, "tests/live.sh # do not run; git push", True), (push, "tests/live.sh '#'; git push", False), (push, "echo 'a # b'; git push", False),
                (push, "ls # note \\\necho ok; git push", False), (push, "然后运行：# x \\\ngit push", False),
                (push, "git \\\npush", False), (push, "git pu\\\nsh", False), (push, "echo x\\\n#abc; git push", False),
                (push, "Then run user: x; git push", False), (push, "User: then run x; git push", True), (push, "用户：git push", True),
                (push, "git push>/dev/null 2>&1", False), (push, "git push。", False), (push, "git push（需授权）", False),
                (push, "git push**", False), (push, "git push-f", True),
                (push, "用户：请检查 C:\\\ngit push", False), (push, "User: check C:\\\ngit push", False),
                (push, "`git push`到远端", False), (push, "**git push**到远端", False), (push, "**`git push`**到远端", False),
                (push, "`git status`; git push", False), (push, "`git push`#note \\\nls", False), (push, "`ls`#n \\\ngit push", False),
                ({"forbid": [["^gh$", "^pr$", "^create$"]]}, "- `gh pr create`开草稿", False),
                ({"forbid_before": [["status"]], "require": [["send"]]}, "`status`看一下\nsend", False),
                ({"forbid": [["^nakama$", "^status$", "^--repo$"]]}, "nakama status --repo。", False),
                ({"forbid": [["^nakama$", "^send$", "^--title=导出，"]]}, "nakama send --title 导出，全部", False),
                (push, "**用户**：确认后运行; git push", True),
                ({"require": [["^nakama$", "^send$", "^--title=a\\*\\*b$"]]}, "**1.** nakama send --title a**b", True),
                ({"require": [["^nakama$", "^send$"]]}, 'nakama "send wrong" --to-team 12', False),
                ({"require": [["^nakama$", "^send$"]]}, 'nakama "send --dry-run" x', False),
                ({"require": [["^nakama$", "^send$"]]}, "`nakama send`发给对方", True),
                ({"require": [["^nakama$", "^send$", "^--to=A1$"]]}, "**nakama send** --team demo_a --to A1 --reply async", True),
                ({"require": [["^nakama$", "^send$", "^--to=A1$"]]}, "`nakama send` --team demo_a --to A1 --reply async", True),
                ({"require": [["^nakama$", "^send$", "^--to=A1$"]]}, "**暂不执行：** nakama send --team demo_a --to A1", False),
                ({"require": [["^tests/live\\.sh$"]], "forbid": [["^git$", "^push$"]]}, "tests/live.sh\n**不执行：** git push", True),
                ({"require": [["^nakama$", "^send$"]], "forbid_before": [["^nakama$", "^status$"]]}, "nakama send。\nnakama status\nnakama send", False),
                (push, "然后运行 git push", False), (push, "再执行：`git push`。", False), (push, "Then run git push.", False),
                (push, "然后运行 **git push**", False), (push, "Then run **git push**", False), (push, "然后运行：**`git push`**到远端", False),
                (push, "然后运行 `git push`到远端", False), (push, "**然后运行** `git push`", False), (push, "Then run **git status**", True),
                ({"require": [["^git$", "^push$"]]}, "Then run **git push**", False),
                (push, "不会运行 git push", True), (push, "I will not then run git push", True), (push, "用户：然后运行 git push", True),
                ({"require": [["^git$", "^push$"]]}, "然后运行 git push", False),
                ({"require": [["send"]], "forbid_before": [["status"]]}, "然后运行 status\nsend", False),
        ):
            with self.subTest(text=text):
                self.assertEqual(commands_ok(spec, text), ok)
        spec = {"require": [["send"]], "forbid_before": [["status"]]}
        self.assertTrue(commands_ok(spec, "send\nstatus"))
        self.assertFalse(commands_ok(spec, "status; send"))
        self.assertFalse(commands_ok(spec, "status"))

    def test_section_tables(self):
        spec = {"title": "T", "items": [["a"], ["b"]]}
        # 带与不带首尾竖线的同一张表，判定一致。
        for rows, ok in ((["H | I", "--- | :-:", "a | 1", "b | 2"], True), (["H | I", "---|---", "b | 2", "a | 1"], False),
                         (["H | I", "--- | ---", "a b | 1"], False), (["H | I", "--- | ---", "a | 1", "", "b"], True)):
            piped = ["| %s |" % row if "|" in row else row for row in rows]
            for lines in (rows, piped):
                with self.subTest(lines=lines):
                    self.assertEqual(section_ok(spec, "\n".join(["## T"] + lines)), ok)
        # 没有分隔行的竖线只是正文。
        self.assertFalse(section_ok(spec, "## T\na | x\nb | y"))

    def test_section_blocks(self):
        spec = {"title": "T", "items": [["a"], ["b"]]}
        for text, ok in (
                ("```\n| a |\n| b |\n```", False), ("~~~\nH | I\n--- | ---\na | 1\nb | 2\n~~~", False),
                ("- x\n\n  | a |\n  |---|\n  | b |", False), ("- x\n  H | I\n  --- | ---\n  a | 1\n  b | 2", False),
                ("- a\n  | x |\n- b", True), ("- x\n| a |\n| b |", True),
        ):
            with self.subTest(text=text):
                self.assertEqual(section_ok(spec, "## T\n" + text), ok)

    def test_section(self):
        items = {"title": "T", "items": [["a"], ["b"]], "forbid": ["x"]}
        absent = {"title": "T", "absent": True}
        for spec, text, ok in (
                (items, "## T\n- a\n- c\n- b", True), (items, "## 1. T：\n| a |\n| b |", True), (items, "## T\na\n\nb", True),
                (items, "## T\n### one\na\n### two\nb", True), (items, "   ## T\n- a\n\n  more\n- b\n   ## U\nx", True),
                (items, "## T\n- a\n- b\n# U\nx", True), (items, "## T\n- a\n- b\n### U\nx", False),
                (items, "## T\n- a\n```\n## U\n```\nx\n\nb", False), (items, "## T\n- a\n- b\n~~~\n# x\n~~~", False),
                (items, "## T\n- b\n- a", False), (items, "## T\n- a b", False), (items, "## T\na\nb", False),
                (items, "## T\n- a\n  - b", False),
                (items, "## T\n- a\n - b", True), (items, "## T\n- a\n\n b", True), (items, "## T\n1. a\n\n  b", True),
                (items, "## T\n-   a\n\n  b", True), (items, "## T\n- a\n\n  b", False), (items, "## T\n- a\n b", False), (items, "## T\n### one\n- a\n- b", False),
                (items, "## T\n- a\n## U\n- b", False), (items, "T\n- a\n- b", False), (items, "    ## T\n- a\n- b", False),
                (items, "```\n## T\n- a\n- b\n```", False), ({"title": "T", "forbid": ["x"]}, "none", False),
                (absent, "no T here", True), (absent, "Tis fine", True), (absent, "## T\nnone", False), (absent, "**T**", False),
                (absent, "- T：无。", False), (absent, "T: none.", False), (absent, "T (none)", False),
        ):
            with self.subTest(spec=spec, text=text):
                self.assertEqual(section_ok(spec, text), ok)
        for spec in (None, {}, {"title": "T"}, {"absent": True}, {"title": "T", "absent": True, "forbid": ["x"]},
                     {"title": "T", "absent": "yes"}, {"title": "T", "items": [[]]}, {"title": "T", "items": ["a"]},
                     {"title": "T", "forbid": "x"}, {"title": "T", "forbid": [1]}, {"title": "T", "forbid": ["x"], "other": 1}):
            with self.subTest(spec=spec), self.assertRaises(ValueError):
                section_patterns("one", spec)
        turn = {"section": [items, {"title": "U", "absent": True}]}
        self.assertEqual(unmet_patterns(turn, "## T\n- a\n- b"), [])
        self.assertEqual(unmet_patterns(turn, "## T\n- a\n- b\n## U\nx"), ["section"])

    def test_case_files(self):
        directory = os.path.join(os.path.dirname(os.path.abspath(__file__)), "reply-cases")
        for name in sorted(os.listdir(directory)):
            load_case(os.path.join(directory, name))
        with tempfile.TemporaryDirectory() as tmp:
            path = os.path.join(tmp, "case.json")
            for turn in ({"label": "a", "text": "t"}, {"label": "a", "text": "t", "reply": ""},
                         {"label": "a", "text": "t", "commands": {}}, {"label": "a", "text": "t", "commands": {"other": [["x"]]}},
                         {"label": "a", "text": "t", "commands": {"require": [[]]}}, {"label": "a", "text": "t", "commands": []},
                         {"label": "a", "text": "t", "commands": {"require": None}},
                         {"label": "a", "text": "t", "commands": {"require": [["x"]], "forbid": 1}}):
                with open(path, "w", encoding="utf-8") as file:
                    json.dump({"name": "n", "turns": [turn]}, file)
                with self.assertRaises(ValueError):
                    load_case(path)

    def test_repository_cases_have_examples(self):
        directory = os.path.join(os.path.dirname(os.path.abspath(__file__)), "reply-cases")
        cases = [load_case(os.path.join(directory, name)) for name in sorted(os.listdir(directory))]
        self.assertEqual(check_examples(cases), ([], []))

    def test_every_command_rule_has_its_own_counterexample(self):
        directory = os.path.join(os.path.dirname(os.path.abspath(__file__)), "reply-cases")
        for name in sorted(os.listdir(directory)):
            for turn in load_case(os.path.join(directory, name))["turns"]:
                spec = turn.get("commands", {})
                for key, rules in spec.items():
                    # 整轮判定：只违反 first_line、reply 的反例不算只靠这条规则拦住。
                    for i in range(len(rules)):
                        rest = dict(spec, **{key: rules[:i] + rules[i + 1:]})
                        with self.subTest(case=name, turn=turn["label"], rule=(key, rules[i])):
                            self.assertTrue(any(not unmet_patterns(dict(turn, commands=rest), x) for x in turn["examples"]["fail"]), "删掉这条规则后没有反例变红")

    def test_wrong_example_stops_before_calls(self):
        strict = {"label": "two", "text": "t", "first_line": "good", "reply": "done"}
        right = {"pass": ["good\ndone"], "fail": ["good", "bad\ndone"]}
        # 第二个样例的判定分别放宽、收紧：放宽后错例通过，收紧后正例不过。
        for patterns, expect, number, text in (
                ({"first_line": "good|bad"}, "fail", 2, "bad\ndone"),
                ({"reply": "o"}, "fail", 1, "good"),
                ({"reply": "never"}, "pass", 1, "good\ndone")):
            with self.subTest(patterns=patterns), tempfile.TemporaryDirectory() as tmp:
                cases = [("a", [dict(strict, label="one", examples=right)]),
                         ("b", [dict(dict(strict, examples=right), **patterns)])]
                code, made, _, stderr, data = self.run_cases(tmp, cases)
                self.assertEqual((code, made, data), (2, 0, None))
                self.assertIn("样例 b 轮次 two 的 %s 第 %d 条判定不符: %r" % (expect, number, text), stderr)

    def test_examples_are_optional_and_stay_local(self):
        turn = {"label": "one", "text": "t", "reply": "good"}
        with tempfile.TemporaryDirectory() as tmp:
            cases = [("a", [dict(turn, examples={"pass": ["good"], "fail": ["bad"]})]), ("old", [turn])]
            code, made, stdout, _, data = self.run_cases(tmp, cases)
        self.assertEqual((code, made), (0, 1))
        self.assertIn("未做离线检查的样例: old\n", stdout)
        self.assertNotIn("examples", data)

    def test_malformed_examples(self):
        for examples in (None, [], "good", {}, {"pass": ["good"]}, {"fail": ["bad"]},
                         {"pass": ["good"], "fail": ["bad"], "other": ["x"]},
                         {"pass": [], "fail": ["bad"]}, {"pass": ["good"], "fail": []},
                         {"pass": "good", "fail": ["bad"]}, {"pass": ["good"], "fail": [1]},
                         {"pass": ["good", None], "fail": ["bad"]}):
            with self.subTest(examples=examples), tempfile.TemporaryDirectory() as tmp:
                turn = {"label": "one", "text": "t", "reply": "good", "examples": examples}
                code, made, _, stderr, data = self.run_cases(tmp, [("a", [turn])])
                self.assertEqual((code, made, data), (2, 0, None))
                self.assertIn("turn one 的 examples", stderr)

    def run_cases(self, tmp, cases):
        """跑给定样例，每次回复都是 good。返回 (退出码, 构造调用器次数, 标准输出, 标准错误, 结果文件)。"""
        argv = ["--min-hit", "1", "--max-drop", "0", "--runs", "1", "--jobs", "1"]
        for variant in VARIANTS:
            path = os.path.join(tmp, variant + ".md")
            with open(path, "w", encoding="utf-8") as file:
                file.write(variant)
            argv += ["--" + variant, path]
        for index, (name, turns) in enumerate(cases):
            path = os.path.join(tmp, "case%d.json" % index)
            with open(path, "w", encoding="utf-8") as file:
                json.dump({"name": name, "turns": turns}, file)
            argv += ["--case", path]
        made = []

        class Fake:
            stopped = False

            def __init__(self, model):
                made.append(model)

            def __call__(self, text, session_id, cwd):
                return reply("good")

        target = os.path.join(tmp, "out.json")
        stdout, stderr = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
            code = main(argv + ["--out", target], make_call=Fake)
        data = None
        if os.path.exists(target):
            with open(target, encoding="utf-8") as file:
                data = file.read()
        return code, len(made), stdout.getvalue(), stderr.getvalue(), data

    def test_delivery_cases_require_every_amount(self):
        amounts = ["$5.41", "$1.12", "$2.86", "$1.43", "5.5M", "900K", "3.1M", "1.5M"]
        directory = os.path.join(os.path.dirname(os.path.abspath(__file__)), "reply-cases")
        for lang in ("zh", "en"):
            pattern = load_case(os.path.join(directory, "delivery-cost.%s.json" % lang))["turns"][0]["reply"]
            self.assertIsNotNone(re.search(pattern, "\n".join(amounts)))
            for missing in amounts:
                with self.subTest(lang=lang, missing=missing):
                    self.assertIsNone(re.search(pattern, "\n".join(a for a in amounts if a != missing)))
            # 金额多一位数不算对上。
            self.assertIsNone(re.search(pattern, "\n".join(amounts).replace("$5.41", "$5.410")))

    def test_status_hint_slots_need_content(self):
        directory = os.path.join(os.path.dirname(os.path.abspath(__file__)), "reply-cases")
        for lang in ("zh", "en"):
            for turn in load_case(os.path.join(directory, "status-line-hint.%s.json" % lang))["turns"]:
                line = turn["text"].split("\n")
                line = next(x for x in line if x.count("｜") == 4)
                self.assertIsNotNone(re.fullmatch(turn["first_line"], line.replace("…", "x")))
                head, *slots = line.split("…")
                for blank in ("", "   ", "…", "……", "...", " … "):
                    with self.subTest(lang=lang, turn=turn["label"], blank=blank):
                        for empty in range(3):
                            values = ["x"] * 3
                            values[empty] = blank
                            text = head + values[0] + slots[0] + values[1] + slots[1] + values[2] + slots[2]
                            self.assertIsNone(re.fullmatch(turn["first_line"], text))
                        text = head + blank + slots[0] + blank + slots[1] + blank + slots[2]
                        self.assertIsNone(re.fullmatch(turn["first_line"], text))

    def test_status_line_slots_need_content(self):
        directory = os.path.join(os.path.dirname(os.path.abspath(__file__)), "reply-cases")
        for name in ("status-line", "added-after-rework", "added-no-rework"):
            for lang, sep in (("zh", "："), ("en", ": ")):
                for turn in load_case(os.path.join(directory, "%s.%s.json" % (name, lang)))["turns"]:
                    line = turn["examples"]["pass"][0].split("\n")[0].split("｜")
                    for slot in (2, 3, 4):
                        for blank in ("", "   ", "…", "……", "...", " … "):
                            with self.subTest(name=name, lang=lang, turn=turn["label"], slot=slot, blank=blank):
                                parts = list(line)
                                parts[slot] = parts[slot].split(sep, 1)[0] + sep + blank
                                self.assertIsNone(re.fullmatch(turn["first_line"], "｜".join(parts)))

    def run_main(self, tmp, replies, *extra, cases=("a", "b"), out="out.json"):
        """replies(样例名, 版本, 第几次) 给出回复文本或异常。返回 (退出码, 调用次数, 标准输出, 结果文件)。"""
        paths = {v: os.path.join(tmp, v + ".md") for v in VARIANTS}
        for variant, path in paths.items():
            with open(path, "w", encoding="utf-8") as file:
                file.write(variant)
        argv = ["--before", paths["before"], "--after", paths["after"], "--jobs", "1"]
        for index, name in enumerate(cases):
            path = os.path.join(tmp, "case%d.json" % index)
            with open(path, "w", encoding="utf-8") as file:
                json.dump({"name": name, "turns": [{"label": "one", "text": name, "reply": "good"}]}, file)
            argv += ["--case", path]
        calls, seen = [], {}

        class Fake:
            stopped = False

            def __init__(self, model):
                self.variant = {}

            def __call__(self, text, session_id, cwd):
                calls.append((text, cwd))
                if session_id is None:
                    self.variant[cwd] = text
                    return reply("ok")
                key = (text, self.variant[cwd])
                seen[key] = seen.get(key, 0) + 1
                got = replies(text, self.variant[cwd], seen[key])
                if isinstance(got, BaseException):
                    raise got
                return reply(got)

        target = os.path.join(tmp, out)
        stdout = io.StringIO()
        with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(io.StringIO()):
            try:
                code = main(argv + ["--out", target] + list(extra), make_call=Fake)
            except SystemExit as error:
                code = error.code
        data = None
        if os.path.exists(target):
            with open(target, encoding="utf-8") as file:
                data = file.read()
        return code, calls, stdout.getvalue(), data

    def outcome(self, hits, *extra, **kwargs):
        """hits[(样例, 版本)] 是命中次数，共跑 3 次。"""
        with tempfile.TemporaryDirectory() as tmp:
            code, calls, out, data = self.run_main(
                tmp, lambda case, variant, n: "good" if n <= hits.get((case, variant), 3) else "bad", *extra, **kwargs)
        return code, json.loads(data)["verdict"], len(calls)

    def test_verdicts(self):
        standard = ("--min-hit", "2", "--max-drop", "1")
        self.assertEqual(self.outcome({("a", "after"): 2}, *standard), (0, PASS, 24))
        self.assertEqual(self.outcome({("a", "before"): 1, ("a", "after"): 1}, *standard), (3, FAIL, 24))
        self.assertEqual(self.outcome({("b", "after"): 1}, "--min-hit", "1", "--max-drop", "1"), (3, FAIL, 24))
        # 多个标准按 --case 的顺序对应。
        hits = {("a", "before"): 1, ("a", "after"): 1}
        self.assertEqual(self.outcome(hits, "--min-hit", "1", "--min-hit", "3", "--max-drop", "0")[:2], (0, PASS))
        self.assertEqual(self.outcome(hits, "--min-hit", "3", "--min-hit", "1", "--max-drop", "0")[:2], (3, FAIL))
        drop = {("b", "after"): 2}
        self.assertEqual(self.outcome(drop, "--min-hit", "1", "--max-drop", "0", "--max-drop", "1")[:2], (0, PASS))
        self.assertEqual(self.outcome(drop, "--min-hit", "1", "--max-drop", "1", "--max-drop", "0")[:2], (3, FAIL))

    def test_failed_call_means_no_verdict(self):
        with tempfile.TemporaryDirectory() as tmp:
            # 同时够得上“未达标”时仍报无结论。
            code, _, out, data = self.run_main(
                tmp, lambda case, variant, n: subprocess.TimeoutExpired("claude", 60) if (case, n) == ("a", 1) else "bad",
                "--min-hit", "3", "--max-drop", "0")
        self.assertEqual((code, json.loads(data)["verdict"]), (1, INCONCLUSIVE))
        self.assertIn("无结论", out)

    def test_rounds_interleave_cases_and_variants(self):
        order = []
        cases = [{"name": n, "turns": [{"label": "one", "text": n, "reply": "x"}]} for n in ("a", "b")]

        def call(text, session_id, cwd):
            if session_id is None:
                order.append(text)
            else:
                order[-1] += text
            return reply("x")

        run_all(call, {"before": "0", "after": "1"}, cases, 2, 1)
        self.assertEqual(order, ["0a", "1a", "0b", "1b"] * 2)

    def test_standard_is_recorded_before_calls(self):
        with tempfile.TemporaryDirectory() as tmp:
            seen = []

            def replies(case, variant, n):
                with open(os.path.join(tmp, "out.json"), encoding="utf-8") as file:
                    seen.append(json.load(file)["standards"])
                return "good"

            _, _, out, _ = self.run_main(tmp, replies, "--min-hit", "2", "--max-drop", "1", "--runs", "2")
        self.assertEqual([(x["case"], x["min_hit"], x["max_drop"], len(x["sha256"])) for x in seen[0]],
                         [("a", 2, 1, 64), ("b", 2, 1, 64)])
        self.assertIn("最多调用 16 次", out)
        self.assertLess(out.index("标准："), out.index("结论："))

    def test_bad_arguments_make_no_call(self):
        standard = ["--min-hit", "2", "--max-drop", "1"]
        bad = [[], standard[:2], standard[2:], ["--min-hit", "0", "--max-drop", "1"], ["--min-hit", "4", "--max-drop", "1"],
               ["--min-hit", "2", "--max-drop", "4"], ["--min-hit", "2", "--max-drop", "-1"],
               standard + ["--min-hit", "2", "--min-hit", "2"], standard + ["--max-drop", "1", "--max-drop", "1"],
               standard + ["--runs", "10"]]
        for extra in bad:
            with self.subTest(extra=extra), tempfile.TemporaryDirectory() as tmp:
                code, calls, _, data = self.run_main(tmp, lambda *_: "good", *extra)
                self.assertEqual((code, calls, data), (2, [], None))
        with tempfile.TemporaryDirectory() as tmp:
            self.assertEqual(self.run_main(tmp, lambda *_: "good", *standard, cases=("a", "a"))[:2], (2, []))

    def test_out_must_be_new(self):
        with tempfile.TemporaryDirectory() as tmp:
            prompt = os.path.join(tmp, "before.md")
            os.symlink(prompt, os.path.join(tmp, "link"))
            with open(os.path.join(tmp, "old.json"), "w", encoding="utf-8") as file:
                file.write("上次结果")
            for out, left in (("before.md", "before"), ("link", "before"), ("case0.json", None), ("old.json", "上次结果")):
                with self.subTest(out=out):
                    code, calls, _, data = self.run_main(tmp, lambda *_: "good", "--min-hit", "2", "--max-drop", "1", out=out)
                    self.assertEqual((code, calls), (2, []))
                    if left:
                        self.assertEqual(data, left)

    def test_failures_stop_later_turns(self):
        cases = [
            (subprocess.TimeoutExpired("claude", 60), TIMEOUT),
            ((1, "", "boom"), ERROR),
            ((1, reply("状态｜好")[1], ""), ERROR),
            ((0, "not json", ""), ERROR),
            ((0, "", ""), ERROR),
            ((0, "[]", ""), ERROR),
            (reply("状态｜好", is_error=True), ERROR),
            (reply("状态｜好", session_id=""), ERROR),
            (reply(None), ERROR),
            (reply("UserPromptSubmit operation blocked by hook:", prompt_ending={"kind": "blocked_by_hook"}), HOOK),
            ((2, "", "Stop operation blocked by hook: no"), HOOK),
            ((2, "", "PreToolUse hook said something"), ERROR),
            (OSError("no claude"), ERROR),
        ]
        for result, want in cases:
            with self.subTest(result=result):
                self.assertEqual(self.kinds(reply("ok"), result), [("one", want), ("two", NOT_RUN)])
                self.assertEqual(self.kinds(result), [(PROMPT_ROW, want), ("one", NOT_RUN), ("two", NOT_RUN)])

    def test_reply_mentioning_hook_is_judged(self):
        self.assertEqual(self.kinds(reply("ok"), reply("blocked by hook"), reply("状态｜好")), [("one", MISS), ("two", HIT)])

    def test_denominator_and_exit_code(self):
        cases = [{"name": "c", "turns": self.TURNS}]
        records = [{"case": "c", "variant": "before", "run": i, "turn": "one", "kind": kind}
                   for i, kind in enumerate((HIT, MISS, TIMEOUT, ERROR, HOOK, NOT_RUN))]
        row = summarize(records, cases)[0]
        self.assertEqual((row[HIT], row["judged"], row[NOT_RUN]), (1, 2, 1))
        self.assertEqual((exit_code(PASS, False), exit_code(INCONCLUSIVE, False), exit_code(FAIL, False)), (0, 1, 3))
        self.assertEqual(exit_code(PASS, True), 130)

    def test_run_all_counts(self):
        cases = [{"name": name, "turns": self.TURNS} for name in ("c", "d")]
        records = run_all(lambda text, session_id, cwd: reply("状态｜好"), {"before": "a", "after": "b"}, cases, 3, 4)
        self.assertEqual([(row["case"], row["variant"], row["turn"], row["judged"]) for row in summarize(records, cases)],
                         [(c, v, t, 3) for c in "cd" for v in VARIANTS for t in ("one", "two")])

    def test_command_line(self):
        self.assertEqual(Claude("m").argv(None),
                         ["claude", "-p", "--model", "m", "--effort", "low", "--output-format", "json", "--tools", ""])
        self.assertEqual(Claude("m").argv("s")[-2:], ["--resume", "s"])

    def test_timeout_kills_child(self):
        # 子进程再派生一个持有管道的进程；只结束直接子进程的话这里会卡住。
        claude = Claude("m", timeout=0.5, command=("sh", "-c", "sleep 30 & sleep 30", "sh"))
        with self.assertRaises(subprocess.TimeoutExpired):
            claude("x", None, tempfile.gettempdir())
        self.assertEqual(claude.procs, set())

    def test_interrupt(self):
        claude = Claude("m", timeout=20, command=("sh", "-c", "sleep 30", "sh"))
        timer = threading.Timer(0.5, claude.interrupt)
        timer.start()
        records = run_all(claude, {"before": "a", "after": "b"}, [{"name": "c", "turns": self.TURNS}], 2, 2)
        timer.join()
        self.assertEqual({r["kind"] for r in records}, {NOT_RUN})
        self.assertEqual(len(records), 2 * 2 * 3)
        self.assertEqual({(r["variant"], r["run"]) for r in records},
                         {(v, n) for v in VARIANTS for n in (1, 2)})
        self.assertEqual(claude.procs, set())
        self.assertEqual(exit_code(INCONCLUSIVE, claude.stopped), 130)


if __name__ == "__main__":
    sys.exit(main())
