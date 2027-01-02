#!/usr/bin/env python3
"""Run paired evaluations. See PROTOCOL.md for caps, isolation, and v3 commands."""
import argparse
import contextlib
import json
import os
import shlex
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from concurrent.futures import ThreadPoolExecutor, as_completed
from pathlib import Path

import probe

ROOT = Path(__file__).resolve().parent.parent
NL = chr(10)
GATE_MARKS = ("go test", "go build", "go vet", "gofmt", "ggo check")
EXCLUDES = [
    ".git", ".gocache", ".gomodcache", "node_modules", ".env", ".env.*", "*.log", "*.db*", "*.pid",
    ".v2c", ".mimosa", ".screenshots", ".worktrees",
    "evals", "ruoyi.db",
    "examples/ruoyi/ruoyi.db", "examples/ruoyi/ruoyi.db-shm", "examples/ruoyi/ruoyi.db-wal",
    "/ggo", "/core.test", ".ptc-repl-*.js",
]
API = {"base": "", "key": "", "keys": [], "model": "", "thinking": False}
ABORT_EVENT = threading.Event()
ABORT_LOCK = threading.Lock()
ABORT_REASON = ""
KEY_LOCK = threading.Lock()
KEY_INDEX = 0
EXHAUSTED_KEYS = set()


def collect_keys(env, base_name):
    keys = []
    for name in [base_name] + [f"{base_name}{i}" for i in range(1, 10)]:
        val = str(env.get(name) or "").strip()
        if val and val not in keys:
            keys.append(val)
    return keys


def _configured_keys():
    return API.get("keys") or ([API["key"]] if API.get("key") else [])


def reset_key_state():
    global KEY_INDEX
    with KEY_LOCK:
        KEY_INDEX = 0
        EXHAUSTED_KEYS.clear()


def next_api_key():
    global KEY_INDEX
    with KEY_LOCK:
        keys = _configured_keys()
        if not keys:
            return None, ""
        n = len(keys)
        for offset in range(n):
            idx = (KEY_INDEX + offset) % n
            if idx not in EXHAUSTED_KEYS:
                KEY_INDEX = (idx + 1) % n
                return idx, keys[idx]
        return None, ""


def mark_key_exhausted(idx, reason):
    with KEY_LOCK:
        keys = _configured_keys()
        if idx is not None:
            EXHAUSTED_KEYS.add(idx)
        if not keys or len(EXHAUSTED_KEYS) >= len(keys):
            exhausted_all = True
        else:
            exhausted_all = False
    if exhausted_all:
        _abort(reason)
        return True
    with PRINT_LOCK:
        print("rotating away from exhausted key #" + str(idx), flush=True)
    return False


def is_fatal_quota_error(code, detail):
    if code in (401, 403):
        return True
    if code != 429:
        return False
    low = (detail or "").lower()
    markers = (
        '"code":"1310"', '"code": "1310"', '"code":"2056"', '"code": "2056"',
        '"code":2056', "(2056)", "每周/每月使用上限", "token plan",
        "insufficient_quota", "quota exceeded",
    )
    return any(m in low for m in markers)


def _abort(reason):
    global ABORT_REASON
    with ABORT_LOCK:
        if not ABORT_REASON:
            ABORT_REASON = reason
    ABORT_EVENT.set()
SYSTEM_CACHE = {}
SYSTEM_LOCK = threading.Lock()
PRINT_LOCK = threading.Lock()

TOOLS = [
    {
        "name": "bash",
        "description": "Run a shell command inside the repository working copy (cwd = copy root). Output capped.",
        "input_schema": {"type": "object", "properties": {"command": {"type": "string"}}, "required": ["command"]},
    },
    {
        "name": "read_file",
        "description": "Read a text file from the working copy.",
        "input_schema": {"type": "object", "properties": {"path": {"type": "string"}}, "required": ["path"]},
    },
    {
        "name": "write_file",
        "description": "Create or overwrite a text file in the working copy.",
        "input_schema": {"type": "object", "properties": {"path": {"type": "string"}, "content": {"type": "string"}}, "required": ["path", "content"]},
    },
]


def trunc(text, n):
    text = str(text)
    if len(text) <= n:
        return text
    return text[: n // 2] + NL + "...[truncated]..." + NL + text[-(n // 2):]


def load_env(path):
    env = {}
    p = Path(path)
    if not p.exists():
        return env
    for line in p.read_text(errors="replace").splitlines():
        line = line.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        k, v = line.split("=", 1)
        v = v.strip()
        if len(v) >= 2 and v[0] == v[-1] and v[0] in ("'", '"'):
            v = v[1:-1]
        env[k.strip()] = v
    return env


def api_call(system, messages, tools=TOOLS, retries=(5, 15, 30, 60, 120, 240)):
    if API["provider"] == "openai":
        return api_call_openai(system, messages, tools, retries)
    url = API["base"].rstrip("/") + "/v1/messages"
    body = {
        "model": API["model"],
        "max_tokens": 16000,
        "system": system,
        "messages": messages,
        "tools": tools,
    }
    if API["thinking"]:
        body["thinking"] = {"type": "enabled", "budget_tokens": 10000}
    data = json.dumps(body).encode()
    last = None
    transient_attempts = 0
    thinking_retried = False
    while True:
        if ABORT_EVENT.is_set():
            return None, ABORT_REASON
        idx, key = next_api_key()
        if not key:
            _abort(last or "all API keys exhausted")
            return None, ABORT_REASON
        req = urllib.request.Request(url, data=data, method="POST")
        req.add_header("content-type", "application/json")
        req.add_header("x-api-key", key)
        req.add_header("authorization", "Bearer " + key)
        req.add_header("anthropic-version", "2023-06-01")
        try:
            with urllib.request.urlopen(req, timeout=600) as resp:
                return json.loads(resp.read().decode()), None
        except urllib.error.HTTPError as e:
            detail = ""
            try:
                detail = e.read().decode(errors="replace")[:500]
            except Exception:
                pass
            finally:
                e.close()
            if e.code == 400 and body.get("thinking") and "thinking" in detail.lower() and not thinking_retried:
                thinking_retried = True
                body.pop("thinking", None)
                data = json.dumps(body).encode()
                continue
            last = "HTTP " + str(e.code) + ": " + detail
            if is_fatal_quota_error(e.code, detail):
                if mark_key_exhausted(idx, last):
                    return None, last
                continue
        except Exception as e:
            last = type(e).__name__ + ": " + str(e)
        transient_attempts += 1
        if transient_attempts > len(retries):
            break
        if ABORT_EVENT.wait(retries[transient_attempts - 1]):
            return None, ABORT_REASON
    return None, last


def oai_messages(system, messages):
    out = [{"role": "system", "content": system}]
    for m in messages:
        role = m.get("role")
        content = m.get("content")
        if role == "assistant":
            texts = []
            calls = []
            if isinstance(content, list):
                for b in content:
                    if b.get("type") == "text" and b.get("text"):
                        texts.append(b["text"])
                    elif b.get("type") == "tool_use":
                        calls.append({
                            "id": b.get("id"),
                            "type": "function",
                            "function": {"name": b.get("name"), "arguments": json.dumps(b.get("input") or {})},
                        })
            out.append({"role": "assistant", "content": (NL.join(texts) if texts else None), "tool_calls": calls or None})
        elif isinstance(content, list):
            for b in content:
                if b.get("type") == "tool_result":
                    inner = b.get("content")
                    if isinstance(inner, list):
                        text = NL.join(str(x.get("text") or "") for x in inner if isinstance(x, dict))
                    else:
                        text = str(inner or "")
                    out.append({"role": "tool", "tool_call_id": b.get("tool_use_id"), "content": text})
                elif b.get("type") == "text":
                    out.append({"role": "user", "content": b.get("text")})
        else:
            out.append({"role": role, "content": content})
    return out


def oai_tools(tools=TOOLS):
    return [
        {"type": "function", "function": {"name": t["name"], "description": t["description"], "parameters": t["input_schema"]}}
        for t in tools
    ]


def api_call_openai(system, messages, tools=TOOLS, retries=(5, 15, 30, 60, 120, 240)):
    url = API["base"].rstrip("/") + "/chat/completions"
    body = {"model": API["model"], "max_tokens": 16000, "messages": oai_messages(system, messages), "tools": oai_tools(tools)}
    body["thinking"] = {"type": "enabled" if API["thinking"] else "disabled"}
    data = json.dumps(body).encode()
    last = None
    transient_attempts = 0
    thinking_retried = False
    max_tokens_retries = 0
    while True:
        if ABORT_EVENT.is_set():
            return None, ABORT_REASON
        idx, key = next_api_key()
        if not key:
            _abort(last or "all API keys exhausted")
            return None, ABORT_REASON
        req = urllib.request.Request(url, data=data, method="POST")
        req.add_header("content-type", "application/json")
        req.add_header("authorization", "Bearer " + key)
        try:
            with urllib.request.urlopen(req, timeout=600) as resp:
                raw = json.loads(resp.read().decode())
            choice = (raw.get("choices") or [{}])[0]
            msg = choice.get("message") or {}
            blocks = []
            c = msg.get("content")
            if isinstance(c, list):
                for part in c:
                    if isinstance(part, dict) and part.get("type") == "text" and part.get("text"):
                        blocks.append({"type": "text", "text": part["text"]})
            elif isinstance(c, str) and c:
                blocks.append({"type": "text", "text": c})
            for tc in msg.get("tool_calls") or []:
                fn = tc.get("function") or {}
                try:
                    inp = json.loads(fn.get("arguments") or "{}")
                except Exception:
                    inp = {}
                blocks.append({"type": "tool_use", "id": tc.get("id") or ("call_" + str(len(blocks))), "name": fn.get("name"), "input": inp})
            usage = raw.get("usage") or {}
            return {
                "content": blocks,
                "stop_reason": "end_turn" if choice.get("finish_reason") == "stop" else "tool_use",
                "usage": {"input_tokens": int(usage.get("prompt_tokens") or 0), "output_tokens": int(usage.get("completion_tokens") or 0)},
            }, None
        except urllib.error.HTTPError as e:
            detail = ""
            try:
                detail = e.read().decode(errors="replace")[:500]
            except Exception:
                pass
            finally:
                e.close()
            if e.code == 400 and body.get("thinking") and "thinking" in detail.lower() and not thinking_retried:
                thinking_retried = True
                body.pop("thinking", None)
                data = json.dumps(body).encode()
                continue
            if e.code == 400 and "max_tokens" in detail and body.get("max_tokens", 0) > 8192 and max_tokens_retries < 1:
                max_tokens_retries += 1
                body["max_tokens"] = 8192
                data = json.dumps(body).encode()
                continue
            last = "HTTP " + str(e.code) + ": " + detail
            if is_fatal_quota_error(e.code, detail):
                if mark_key_exhausted(idx, last):
                    return None, last
                continue
        except Exception as e:
            last = type(e).__name__ + ": " + str(e)
        transient_attempts += 1
        if transient_attempts > len(retries):
            break
        if ABORT_EVENT.wait(retries[transient_attempts - 1]):
            return None, ABORT_REASON
    return None, last


def under(root, rel):
    base = os.path.realpath(str(root))
    p = os.path.realpath(str(Path(root) / rel))
    if p == base or p.startswith(base + os.sep):
        return p
    return None


def allows_loopback(task, cmd):
    return bool(task and cmd in task.get("checks", []) + task.get("verify", []))


def execute(work, command, *, isolated, timeout, loopback=False):
    opts = dict(capture_output=True, text=True, errors="replace", timeout=timeout)
    if isolated:
        import isolation
        return isolation.run(work, command, loopback=loopback, **opts)
    return subprocess.run(command, shell=True, cwd=str(work), **opts)


def run_bash(command, cwd, timeout=180, task=None):
    try:
        p = execute(cwd, command, isolated=task is not None, timeout=timeout, loopback=False)
        out = "exit=" + str(p.returncode) + NL + (p.stdout or "") + (p.stderr or "")
    except subprocess.TimeoutExpired:
        out = "exit=timeout after " + str(timeout) + "s"
    except Exception as e:
        out = "error: " + type(e).__name__ + ": " + str(e)
    return trunc(out, 3000)


def prepare(task_id, fixture, check_dir="examples/order"):
    base = Path(tempfile.mkdtemp(prefix="eval-" + task_id + "-"))
    work = base / "work"
    ref = base / "ref"
    ex = []
    for e in EXCLUDES:
        ex += ["--exclude", e]
    r = subprocess.run(["rsync", "-a"] + ex + [str(ROOT) + "/", str(work) + "/"], capture_output=True, text=True)
    if r.returncode != 0:
        raise RuntimeError("rsync failed: " + r.stderr[:300])
    bp = ROOT / fixture / "baseline.patch"
    if bp.exists():
        r = subprocess.run(
            "git apply -p1", shell=True, cwd=str(work),
            input=bp.read_text(errors="replace"), capture_output=True, text=True,
        )
        if r.returncode != 0:
            raise RuntimeError("baseline patch failed: " + r.stderr[:300])
    restore_check_tests(dict(fixture=fixture, check_dir=check_dir), work)
    subprocess.run(["rsync", "-a", str(work) + "/", str(ref) + "/"], check=True, capture_output=True)
    return work, ref, base


def audit_root(task):
    check_dir = task.get("check_dir") or ""
    if check_dir and not check_dir.startswith("examples"):
        return check_dir
    return "examples"


def tools_for(task, group):
    if task and group == "harness-on" and task["id"] in ("T11a", "T11b", "T13a", "T13b"):
        return TOOLS + probe.TOOLS
    return TOOLS


def build_system(group, task=None):
    key = (group, task.get("id"), task.get("check_dir")) if task else (group,)
    with SYSTEM_LOCK:
        if key in SYSTEM_CACHE:
            return SYSTEM_CACHE[key]
    spec = (ROOT / "docs" / "core-api-spec.md").read_text(errors="replace")
    if group == "harness-on":
        rules = (
            "gGo rules (GGO001-GGO009):" + NL
            + "- core/: stdlib only; kit/: core/+stdlib only; no harness imports in core/; cross-module imports use public contracts only." + NL
            + "- Every HTTP route declares Public/RequireAuth/RequirePerm (GGO004)." + NL
            + "- Single Handling Rule for errors: wrap (%w) or log once, never both (GGO002)." + NL
            + "- No init() or mutable package-level globals for deps (GGO003)." + NL
            + "- Propagate ctx; outbound HTTP clients set Timeout; low-cardinality metric labels (GGO005-GGO007)." + NL
            + "- GGO008 applies to exported New*/Open*/Build* constructors that return error: use optional ctx + opts ...Option. Do NOT change existing constructors that do not return error." + NL
            + "- Keep core/ hot paths free of unsafe and uncached reflection (GGO009)."
        )
        s = (
            "You are a senior Go engineer working inside the gGo repository. "
            "Complete the task with minimal idiomatic changes, verify tests pass, then reply with a one-paragraph summary and no tool call."
            + NL + NL + rules
            + NL + NL + "API reference (docs/core-api-spec.md):" + NL + spec
            + NL + NL + "Tooling: use `read_file`/`write_file` directly, and batch validation in one bash call: "
            "`cd examples && go test -race ./order && cd ../cmd/ggo && go run . check --mode=audit --format=json --root ../../examples`."
        )
    else:
        s = (
            "You are a senior Go engineer implementing a task inside a working copy of a Go repository. "
            "Use go build, go test and go vet to check your work. "
            "Work until the task is complete and its tests pass, then reply with a one-paragraph summary and no tool call."
        )
    if task and group == "harness-on":
        module = audit_root(task)
        s = s.split("Tooling:")[0] + (
            "GGO010–014: require explicit RPC and MQ auth, keep network calls out of transactions, "
            "use transactional outbox, supervised goroutines and bounded metric labels. "
            "Use read_file/write_file directly. Before replying, run "
            f"`go run ./cmd/ggo check --mode=audit --format=json --root {module}` and fix any GGO* violations. "
            "When `ggo_smoke_call` is provided, call it to inspect live HTTP status, trace_id, latency, and response preview."
        )
    if task:
        checks = [c for c in task.get("checks", []) + task.get("verify", []) if "go test" in c]
        s += NL + "Network is disabled during agent execution; only task probes and post-agent verification may use loopback." + NL + NL.join(checks)
    with SYSTEM_LOCK:
        SYSTEM_CACHE[key] = s
    return s


def run_agent(system, work, prompt, cap_steps, cap_seconds, cap_tokens, task=None, group=""):
    tools = tools_for(task, group)
    session = probe.Session(work, task) if tools is not TOOLS else None
    metrics = dict(smoke_calls=0, smoke_successes=0, trace_tool_calls=0)
    messages = [{"role": "user", "content": prompt}]
    turns = 0
    gate_turns = 0
    gate_results = []
    tokens = 0
    finished = False
    error = None
    transcript = []
    t0 = time.time()
    while turns < cap_steps and time.time() - t0 < cap_seconds and tokens < cap_tokens:
        out, e = api_call(system, messages, tools)
        if e:
            error = e
            break
        usage = out.get("usage") or {}
        tokens += int(usage.get("input_tokens") or 0) + int(usage.get("output_tokens") or 0)
        blocks = out.get("content") or []
        tool_uses = [b for b in blocks if b.get("type") == "tool_use"]
        for b in blocks:
            if b.get("type") == "text" and b.get("text"):
                transcript.append("assistant: " + b["text"])
        if not tool_uses:
            finished = out.get("stop_reason") == "end_turn"
            break
        turns += 1
        is_gate = False
        results = []
        for tu in tool_uses:
            name = tu.get("name")
            inp = tu.get("input") or {}
            if name == "bash":
                cmd = str(inp.get("command") or "")
                gate_hit = any(g in cmd for g in GATE_MARKS)
                if gate_hit:
                    is_gate = True
                res = run_bash(cmd, work, task=task)
                if gate_hit:
                    gate_results.append({"command": cmd, "passed": res.startswith("exit=0" + NL)})
            elif session and name == "ggo_smoke_call":
                metrics["smoke_calls"] += 1
                try:
                    result = session.call(name)
                    if 200 <= result["status"] < 300 and result.get("trace_id") and not result.get("contract_issues"):
                        metrics["smoke_successes"] += 1
                    res = json.dumps(result, ensure_ascii=False)
                except (OSError, ValueError, RuntimeError, subprocess.SubprocessError) as exc:
                    res = "probe error: " + trunc(exc, 800)
            elif name == "read_file":
                p = under(work, str(inp.get("path") or ""))
                if p is None:
                    res = "error: path escapes the working copy"
                else:
                    try:
                        res = trunc(Path(p).read_text(errors="replace"), 40000)
                    except Exception as ex:
                        res = "error: " + str(ex)
            elif name == "write_file":
                p = under(work, str(inp.get("path") or ""))
                if p is None:
                    res = "error: path escapes the working copy"
                else:
                    try:
                        Path(p).parent.mkdir(parents=True, exist_ok=True)
                        content = str(inp.get("content") or "")
                        with open(p, "w", encoding="utf-8", errors="replace") as fh:
                            fh.write(content)
                        res = "ok: " + str(len(content)) + " bytes written"
                    except Exception as ex:
                        res = "error: " + str(ex)
            else:
                res = "error: unknown tool " + str(name)
            results.append({"type": "tool_result", "tool_use_id": tu.get("id"), "content": [{"type": "text", "text": res}]})
            transcript.append("tool " + str(name) + ": " + trunc(res, 200))
        if is_gate:
            gate_turns += 1
        messages.append({"role": "assistant", "content": blocks})
        messages.append({"role": "user", "content": results})
    if not finished and error is None:
        if tokens >= cap_tokens:
            error = "cap"
        elif time.time() - t0 >= cap_seconds:
            error = "timeout"
        elif turns >= cap_steps:
            error = "steps"
    return {
        **metrics, "turns": turns, "gate_turns": gate_turns, "tokens": tokens,
        "gate_results": gate_results,
        "finished": finished, "error": error,
        "seconds": round(time.time() - t0, 1), "transcript": transcript,
    }


def restore_check_tests(task, work):
    fixture = task.get("fixture") or ""
    if not fixture:
        return
    td = ROOT / fixture / "testdata"
    if td.is_dir():
        dst = work / task.get("check_dir", "examples/order")
        if not under(work, dst) or dst.is_symlink():
            raise ValueError("invalid fixture check_dir")
        dst.mkdir(parents=True, exist_ok=True)
        for f in sorted(td.glob("*.go")):
            target = dst / f.name
            if target.is_symlink() or not under(work, target):
                raise ValueError("invalid behavior test path")
            target.unlink(missing_ok=True)
            shutil.copy2(f, target)


def run_verify(task, work, isolated=False):
    restore_check_tests(task, work)
    results = []
    allpass = True
    for cmd in task.get("verify") or []:
        try:
            p = execute(work, cmd, isolated=isolated, timeout=600, loopback=allows_loopback(task, cmd))
            ok = p.returncode == 0
            tail = "" if ok else trunc((p.stdout or "") + (p.stderr or ""), 1500)
        except subprocess.TimeoutExpired:
            ok = False
            tail = "timeout after 600s"
        except Exception as e:
            ok = False
            tail = "error: " + str(e)
        results.append({"command": cmd, "passed": ok, "fail_tail": tail})
        allpass = allpass and ok
    return allpass, results


def _remove_path(dst):
    if dst.is_symlink() or dst.is_file():
        dst.unlink()
    elif dst.is_dir():
        shutil.rmtree(dst)


def restore_audit_toolchain(work):
    work_root = Path(work).resolve()
    for rel in ("analyzer", "cmd/ggo", "ggo.json", ".ggo-baseline.json", "go.work"):
        src = ROOT / rel
        dst = work_root / rel
        cur = work_root
        for part in Path(rel).parts[:-1]:
            cur = cur / part
            if cur.is_symlink():
                cur.unlink()
        if not src.exists():
            if dst.is_symlink() or dst.exists():
                _remove_path(dst)
            continue
        if dst.is_symlink() or dst.exists():
            _remove_path(dst)
        if not under(work_root, dst):
            raise ValueError("invalid audit restore path: " + rel)
        if src.is_dir():
            shutil.copytree(src, dst, symlinks=False)
        else:
            dst.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(src, dst)


def count_violations(work, task=None):
    isolated = task is not None
    restore_audit_toolchain(work)
    cmd = "cd cmd/ggo && go run . check --mode=audit --format=json --root ../../" + audit_root(task or {})
    try:
        p = execute(work, cmd, isolated=isolated, timeout=600)
        if not (p.stdout or "").strip():
            return 0, 0, "empty stdout: " + (p.stderr or "")[:200]
        d = json.loads(p.stdout)
        viols = d.get("violations")
        if isinstance(viols, list):
            ggo_count = sum(1 for v in viols if str((v or {}).get("rule", "")).startswith("GGO"))
            compile_count = sum(1 for v in viols if str((v or {}).get("rule", "")) == "GOCOMPILE")
            return ggo_count, compile_count, None
        return int(d.get("total") or 0), 0, None
    except Exception as e:
        return 0, 0, type(e).__name__ + ": " + str(e)


SOURCE_EXTS = (".go", ".mod", ".sum", ".json", ".yaml", ".yml")


def changed_lines(ref, work):
    cmd = "diff -ruN " + shlex.quote(str(ref)) + " " + shlex.quote(str(work))
    p = subprocess.run(cmd, shell=True, capture_output=True, text=True, errors="replace")
    if p.returncode not in (0, 1):
        raise RuntimeError("diff failed: " + p.stderr[:200])
    n = 0
    skip_file = False
    for line in p.stdout.splitlines():
        if line.startswith("+++"):
            cur = line.split("\t")[0][4:]
            base = os.path.basename(cur)
            skip_file = (
                not cur.endswith(SOURCE_EXTS)
                or "/testdata/" in cur or cur.endswith("/testdata")
                or "/.gocache/" in cur or "/.gomodcache/" in cur
                or base.startswith("eval_T")
            )
            continue
        if line.startswith("---"):
            continue
        if skip_file:
            continue
        if line.startswith("+") or line.startswith("-"):
            n += 1
    return n


def run_sample(task, group, rnd, out_dir, opts):
    if ABORT_EVENT.is_set():
        return None
    name = task["id"] + "-" + group + "-r" + str(rnd)
    dst = Path(out_dir) / (name + ".json")
    if dst.exists():
        prev = json.loads(dst.read_text())
        if opts.protocol == "v3":
            import paired
            invalid = (paired.validate(prev) or (prev["task"], prev["group"], prev["round"]) != (task["id"], group, rnd)
                       or prev["model"] != API["model"] or prev.get("thinking") != API["thinking"])
            if invalid:
                raise ValueError(f"incompatible or incomplete sample: {name}")
        if "pass" in prev:
            print("skip existing " + name, flush=True)
            return None
    t0 = time.time()
    sample = {
        "task": task["id"], "group": group, "round": rnd,
        "tier": task.get("tier", ""), "cap_tokens": 0, "capped": False,
        "pass": False, "tokens": 0, "seconds": 0.0, "verify_tax": 0.0,
        "rework": True, "violations": 0, "compile_errors": 0, "changed_lines": 0,
        "model": API["model"], "thinking": bool(API["thinking"]), "runner": API.get("runner_id", "anthropic-loop-v1"),
    }
    base = None
    try:
        v3 = opts.protocol == "v3"
        work, ref, base = prepare(task["id"], task.get("fixture") or "", task.get("check_dir", "examples/order"))
        if v3:
            import isolation
            sample.update(protocol="v3", trace_tool_calls=0, smoke_calls=0, smoke_successes=0)
            isolation.seed_cache(work, opts.warmed)
        system = build_system(group, task if v3 else None)
        prompt = (
            task["prompt"] + NL + NL
            + "Repository working copy root: " + str(work)
            + " (bash runs with this directory as cwd; read_file and write_file resolve paths under it)."
        )
        cap_tokens = int(task.get("cap_tokens") or opts.tokens)
        agent = run_agent(system, work, prompt, opts.steps, opts.minutes * 60, cap_tokens, task if v3 else None, group)
        if ABORT_EVENT.is_set() and agent["error"]:
            sample.update({
                "tokens": agent["tokens"],
                "steps": agent["turns"],
                "finished": agent["finished"],
                "agent_error": agent["error"],
                "rework": True,
            })
            return sample
        if v3:
            for field in ("smoke_calls", "smoke_successes", "trace_tool_calls"):
                sample[field] = agent[field]
        tax = 0.0
        if agent["turns"] > 0:
            tax = round(agent["gate_turns"] / agent["turns"], 4)
        passed, verify_results = run_verify(task, work, isolated=v3)
        violations, compile_errors, audit_error = count_violations(work, task if v3 else None)
        nlines = changed_lines(ref, work)
        sample.update({
            "pass": bool(passed),
            "cap_tokens": cap_tokens,
            "capped": bool(agent["tokens"] >= cap_tokens),
            "gate_results": agent.get("gate_results", []),
            "tokens": agent["tokens"],
            "seconds": round(time.time() - t0, 1),
            "verify_tax": tax,
            "rework": bool((not passed) or (not agent["finished"]) or (agent["error"] is not None)),
            "violations": violations,
            "compile_errors": compile_errors,
            "changed_lines": nlines,
            "steps": agent["turns"],
            "finished": agent["finished"],
            "verify_results": verify_results,
            "agent_error": agent["error"],
        })
        if audit_error:
            sample["audit_error"] = audit_error
        (Path(out_dir) / (name + ".transcript.txt")).write_text(NL.join(agent["transcript"]), errors="replace")
    except Exception as e:
        sample["agent_error"] = type(e).__name__ + ": " + str(e)
        sample["rework"] = True
    finally:
        if base is not None and not opts.keep:
            shutil.rmtree(str(base), ignore_errors=True)
    if ABORT_EVENT.is_set() and sample.get("agent_error"):
        return sample
    tmp = dst.with_suffix(".json.tmp")
    tmp.write_text(json.dumps(sample, ensure_ascii=False, indent=2))
    tmp.replace(dst)
    print(
        "done " + name + " pass=" + str(sample["pass"]) + " tokens=" + str(sample["tokens"])
        + " s=" + str(sample["seconds"]), flush=True,
    )
    return sample


def protocol_paths(protocol, tasks, out):
    tasks = tasks or f"evals/tasks_{protocol}.json"
    out = out or f"evals/results-{protocol}"
    other = "v2" if protocol == "v3" else "v3"
    if Path(tasks).name == f"tasks_{other}.json" or (ROOT / out).resolve().is_relative_to((ROOT / f"evals/results-{other}").resolve()):
        raise ValueError("cannot mix v2 and v3 inputs or outputs")
    return tasks, out


def main():
    global API
    ap = argparse.ArgumentParser()
    ap.add_argument("--protocol", choices=["v2", "v3"], default="v2")
    ap.add_argument("--tasks")
    ap.add_argument("--out")
    ap.add_argument("--rounds", type=int, default=5)
    ap.add_argument("--workers", type=int, default=4)
    ap.add_argument("--groups", default="harness-on,harness-off")
    ap.add_argument("--only", default="")
    ap.add_argument("--steps", type=int, default=80)
    ap.add_argument("--minutes", type=int, default=15)
    ap.add_argument("--tokens", type=int, default=400000)
    ap.add_argument("--keep", action="store_true")
    ap.add_argument("--channel", default="minimax", choices=["minimax", "glm"])
    ap.add_argument("--thinking", default="env", choices=["env", "on", "off"])
    opts = ap.parse_args()
    try:
        opts.tasks, opts.out = protocol_paths(opts.protocol, opts.tasks, opts.out)
    except ValueError as exc:
        ap.error(str(exc))

    env = {**load_env(ROOT / ".env"), **os.environ}
    if opts.channel == "glm":
        keys = collect_keys(env, "GLM_API_KEY")
        API = {
            "provider": "openai",
            "base": env.get("GLM_BASE_URL1", ""),
            "key": keys[0] if keys else "",
            "keys": keys,
            "model": env.get("GLM_MODEL1", ""),
            "thinking": env.get("GLM_THINKING", "").lower() not in ("", "off", "false", "0", "disabled"),
        }
    else:
        keys = collect_keys(env, "LLM_API_KEY")
        API = {
            "provider": "anthropic",
            "base": env.get("LLM_BASE", ""),
            "key": keys[0] if keys else "",
            "keys": keys,
            "model": env.get("LLM_MODEL", "MiniMax-M3.1-Flash"),
            "thinking": env.get("LLM_THINKING", "").lower() not in ("", "off", "false", "0"),
        }
    print("loaded " + str(len(keys)) + " API key(s) for channel " + opts.channel, flush=True)
    if opts.thinking == "on":
        API["thinking"] = True
    elif opts.thinking == "off":
        API["thinking"] = False
    API["runner_id"] = "openai-loop-v1" if opts.channel == "glm" else "anthropic-loop-v1"
    if not API["base"] or not API["key"] or not API["model"]:
        print("missing channel env for " + opts.channel + " in environment or .env", file=sys.stderr)
        return 2

    tasks_path = Path(opts.tasks) if os.path.isabs(opts.tasks) else ROOT / opts.tasks
    data = json.loads(tasks_path.read_text())
    tasks = data.get("tasks") if isinstance(data, dict) else data
    wanted = [t for t in tasks if not opts.only or t["id"] in opts.only.split(",")]
    groups = [g.strip() for g in opts.groups.split(",") if g.strip()]
    out_dir = Path(opts.out) if os.path.isabs(opts.out) else ROOT / opts.out
    out_dir.mkdir(parents=True, exist_ok=True)

    if not wanted or not groups or not set(groups) <= {"harness-on", "harness-off"} or opts.rounds <= 0:
        ap.error("expected tasks, valid groups and positive rounds")
    with contextlib.ExitStack() as stack:
        if opts.protocol == "v3":
            opts.warmed = stack.enter_context(warm_cache())
        return batch(wanted, groups, out_dir, opts)


@contextlib.contextmanager
def warm_cache():
    import isolation
    work, _, base = prepare("warm", "")
    try:
        for cmd in ("go test -race ./examples/order ./examples/cmd/devshop",
                    "go run ./cmd/ggo check --mode=audit --format=json --root examples"):
            isolation.run(work, cmd, timeout=600, check=True, loopback=True)
        yield work
    finally:
        shutil.rmtree(base)


def batch(wanted, groups, out_dir, opts):
    global ABORT_REASON
    ABORT_EVENT.clear()
    reset_key_state()
    with ABORT_LOCK:
        ABORT_REASON = ""
    jobs = []
    for t in wanted:
        for g in groups:
            for r in range(1, opts.rounds + 1):
                jobs.append((t, g, r))
    print("planned samples: " + str(len(jobs)), flush=True)
    ok_count = 0
    ran = 0
    errors = 0
    with ThreadPoolExecutor(max_workers=opts.workers) as pool:
        futs = {pool.submit(run_sample, t, g, r, str(out_dir), opts): (t["id"], g, r) for t, g, r in jobs}
        for f in as_completed(futs):
            if ABORT_EVENT.is_set():
                for fut in futs:
                    fut.cancel()
            try:
                s = f.result()
            except Exception as e:
                if ABORT_EVENT.is_set():
                    continue
                errors += 1
                print("sample " + str(futs[f]) + " crashed: " + str(e), flush=True)
                continue
            if s is None:
                continue
            ran += 1
            if s.get("audit_error") or s.get("agent_error"):
                errors += 1
            if s["pass"]:
                ok_count += 1
    if ABORT_EVENT.is_set():
        print("aborted: " + ABORT_REASON, flush=True)
        return 1
    print("summary: ran=" + str(ran) + " pass=" + str(ok_count) + " of planned=" + str(len(jobs)), flush=True)
    return int(opts.protocol == "v3" and errors > 0)


if __name__ == "__main__":
    sys.exit(main())
