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
MAX_RUNS = 9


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
                    first = reply.split("\n")[0]
                    unmet = [name for name, ok in (
                        ("first_line", lambda p: re.fullmatch(p, first)),
                        ("reply", lambda p: re.search(p, reply))) if name in turn and not ok(turn[name])]
                    kind = MISS if unmet else HIT
                    record.update(first_line=first, reply=reply, unmet=unmet)
                if kind is not None:
                    record.update(kind=kind, detail=detail)
                failed = kind not in (None, HIT, MISS)
                if not turn and not failed:
                    continue
            records.append(record)
    finally:
        shutil.rmtree(cwd, ignore_errors=True)
    return records


def run_all(call, prompts, turns, runs, jobs):
    with concurrent.futures.ThreadPoolExecutor(max_workers=jobs) as pool:
        futures = [pool.submit(run_once, call, prompts[variant], turns, variant, run)
                   for run in range(1, runs + 1) for variant in VARIANTS]
        return [record for future in futures for record in future.result()]


def summarize(records, turns):
    rows = []
    for variant in VARIANTS:
        for label in [PROMPT_ROW] + [turn["label"] for turn in turns]:
            kinds = [r["kind"] for r in records if r["variant"] == variant and r["turn"] == label]
            if not kinds:
                continue
            row = {"variant": variant, "turn": label}
            row.update({kind: kinds.count(kind) for kind in NAMES})
            row["judged"] = row[HIT] + row[MISS]
            rows.append(row)
    return rows


def exit_code(records, interrupted):
    if interrupted:
        return 130
    return 0 if all(r["kind"] in (HIT, MISS) for r in records) else 1


def clip(text, limit=160):
    return text if len(text) <= limit else text[:limit] + "…"


def report(records, rows):
    for r in records:
        where = "%s #%d %s" % (r["variant"], r["run"], r["turn"])
        if r["kind"] == MISS:
            why = {"first_line": "首行不符", "reply": "全文不符"}
            print("未命中 %s（%s）: %r" % (where, "、".join(why[name] for name in r["unmet"]), clip(r["first_line"])))
        elif r["kind"] in (TIMEOUT, ERROR, HOOK):
            print("%s %s: %r" % (NAMES[r["kind"]], where, clip(r["detail"], 300)))
    for row in rows:
        others = " ".join("%s %d" % (NAMES[kind], row[kind]) for kind in (MISS, TIMEOUT, ERROR, HOOK, NOT_RUN))
        print("%-6s %-10s 命中 %d/%d  %s" % (row["variant"], row["turn"], row[HIT], row["judged"], others))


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
        if not patterns or not all(isinstance(p, str) and p for p in patterns):
            raise ValueError("每个 turn 至少要有非空的 first_line 或 reply 之一")
        for pattern in patterns:
            re.compile(pattern)
        if turn["label"] in labels or turn["label"] == PROMPT_ROW:
            raise ValueError("turn 的 label 重复: %s" % turn["label"])
        labels.add(turn["label"])
    return case


def parse_args(argv):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--before", help="改前提示词全文")
    parser.add_argument("--after", help="改后提示词全文")
    parser.add_argument("--case", help="样例 JSON")
    parser.add_argument("--runs", type=int, default=3, help="每版次数，最多 %d" % MAX_RUNS)
    parser.add_argument("--model", default="haiku")
    parser.add_argument("--jobs", type=int, default=4)
    parser.add_argument("--out", help="把逐条结果写到 JSON 文件")
    parser.add_argument("--self-test", action="store_true", help="不调用模型的自测")
    args = parser.parse_args(argv)
    if not args.self_test:
        if not (args.before and args.after and args.case):
            parser.error("需要 --before、--after、--case")
        if not 1 <= args.runs <= MAX_RUNS:
            parser.error("--runs 取 1 到 %d" % MAX_RUNS)
        if args.jobs < 1:
            parser.error("--jobs 至少为 1")
    return args


def main(argv=None):
    args = parse_args(argv)
    if args.self_test:
        suite = unittest.defaultTestLoader.loadTestsFromTestCase(SelfTest)
        return 0 if unittest.TextTestRunner().run(suite).wasSuccessful() else 1
    try:
        case = load_case(args.case)
        prompts, digests = {}, {}
        for variant, path in zip(VARIANTS, (args.before, args.after)):
            with open(path, "rb") as file:
                raw = file.read()
            prompts[variant], digests[variant] = raw.decode("utf-8"), hashlib.sha256(raw).hexdigest()
            if not prompts[variant].strip():
                raise ValueError("提示词为空: %s" % path)
        # 打开输出会清空文件，先确认它不是任何一个输入。
        if args.out and os.path.exists(args.out) and any(
                os.path.samefile(args.out, path) for path in (args.before, args.after, args.case)):
            raise ValueError("--out 与输入是同一个文件: %s" % args.out)
        out = open(args.out, "w", encoding="utf-8") if args.out else None
    except (OSError, ValueError, re.error) as error:
        print("reply_check: %s" % error, file=sys.stderr)
        return 2

    claude = Claude(args.model)
    for number in (signal.SIGINT, signal.SIGTERM):
        signal.signal(number, lambda *_: claude.interrupt())
    records = run_all(claude, prompts, case["turns"], args.runs, args.jobs)
    rows = summarize(records, case["turns"])
    print("样例 %s，模型 %s，每版 %d 次%s" % (case["name"], args.model, args.runs, "（已中断）" if claude.stopped else ""))
    for variant in VARIANTS:
        print("%s sha256 %s" % (variant, digests[variant]))
    report(records, rows)
    code = exit_code(records, claude.stopped)
    if out:
        with out:
            json.dump({"case": case["name"], "model": args.model, "runs": args.runs, "sha256": digests,
                       "interrupted": claude.stopped, "summary": rows, "records": records},
                      out, ensure_ascii=False, indent=1)
    return code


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

    def test_case_files(self):
        directory = os.path.join(os.path.dirname(os.path.abspath(__file__)), "reply-cases")
        for name in sorted(os.listdir(directory)):
            load_case(os.path.join(directory, name))
        with tempfile.TemporaryDirectory() as tmp:
            path = os.path.join(tmp, "case.json")
            for turn in ({"label": "a", "text": "t"}, {"label": "a", "text": "t", "reply": ""}):
                with open(path, "w", encoding="utf-8") as file:
                    json.dump({"name": "n", "turns": [turn]}, file)
                with self.assertRaises(ValueError):
                    load_case(path)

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

    def test_out_must_not_be_an_input(self):
        with tempfile.TemporaryDirectory() as tmp:
            prompt, case, link = (os.path.join(tmp, name) for name in ("prompt.md", "case.json", "link"))
            with open(prompt, "w", encoding="utf-8") as file:
                file.write("p")
            with open(case, "w", encoding="utf-8") as file:
                json.dump({"name": "n", "turns": [{"label": "a", "text": "t", "reply": "x"}]}, file)
            os.symlink(prompt, link)
            for out in (prompt, case, link):
                with contextlib.redirect_stderr(io.StringIO()):
                    self.assertEqual(main(["--before", prompt, "--after", prompt, "--case", case, "--out", out]), 2)
            with open(prompt, encoding="utf-8") as file:
                self.assertEqual(file.read(), "p")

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
        records = [{"variant": "before", "run": i, "turn": "one", "kind": kind}
                   for i, kind in enumerate((HIT, MISS, TIMEOUT, ERROR, HOOK, NOT_RUN))]
        row = summarize(records, self.TURNS)[0]
        self.assertEqual((row[HIT], row["judged"], row[NOT_RUN]), (1, 2, 1))
        self.assertEqual(exit_code(records[:2], False), 0)
        for record in records[2:]:
            self.assertEqual(exit_code(records[:2] + [record], False), 1)
        self.assertEqual(exit_code(records[:2], True), 130)

    def test_run_all_counts(self):
        records = run_all(lambda text, session_id, cwd: reply("状态｜好"), {"before": "a", "after": "b"}, self.TURNS, 3, 4)
        self.assertEqual([(row["variant"], row["turn"], row["judged"]) for row in summarize(records, self.TURNS)],
                         [("before", "one", 3), ("before", "two", 3), ("after", "one", 3), ("after", "two", 3)])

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
        records = run_all(claude, {"before": "a", "after": "b"}, self.TURNS, 2, 2)
        timer.join()
        self.assertEqual({r["kind"] for r in records}, {NOT_RUN})
        self.assertEqual(len(records), 2 * 2 * 3)
        self.assertEqual({(r["variant"], r["run"]) for r in records},
                         {(v, n) for v in VARIANTS for n in (1, 2)})
        self.assertEqual(claude.procs, set())
        self.assertEqual(exit_code(records, claude.stopped), 130)


if __name__ == "__main__":
    sys.exit(main())
