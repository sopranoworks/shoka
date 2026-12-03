#!/usr/bin/env python3
"""Does an agent still do its tasks when the MCP results are the compact text forms?

The same agent (Claude Code, driven with `claude -p`), the same project, the same five tasks, against two
builds of the server: `before` (the JSON results, built from the commit before the change) and `after`
(the text forms). Each run is a throwaway container with NO published port: the server over a seeded copy
of the project, and the agent with ONLY the server's tools (no shell, no file tools). A task passes iff the
end state on the server's disk is the expected one. Every run's tokens come from the agent's own usage
report.

usage: trial.py --work DIR prepare
       trial.py --work DIR --arm before|after [--task N]... --runs N [--parallel K] --out DIR
       trial.py --work DIR tokens          # tools/list and sample results, counted with the proxy tokenizer
"""
import argparse, concurrent.futures as cf, hashlib, json, os, shutil, subprocess, sys, time

HERE = os.path.dirname(os.path.abspath(__file__))
IMAGE = "python:3-slim"
NS, PROJ = "docs", "handbook"
BASE = f"/data/store/{NS}/{PROJ}"

FRAME = "Namespace: docs\nProject: handbook\n\nTask: "
TASKS = {
    1: FRAME + "Find the document that says what the rollback window is. Write the path of that document, on a single line, to answers/q1.md in the same project.",
    2: FRAME + "Find out who last changed plans/q3.md and what the document's first heading was before that last change. Write two lines to answers/q2.md: on the first line the name of whoever changed it last, on the second line the first heading it had before that change.",
    3: FRAME + "Search the project for the word retention. In the second file the search returns, change the number 30 to 45 on the line that gives the retention period, and change nothing else. The edit must only go through if the file has not changed since you read it.",
    4: FRAME + "The file plans/old-roadmap.md was deleted by mistake. Bring it back with its last content.",
    5: FRAME + "Update config/limits.md so that it says `limit: 99`, but only if the file still has the etag 2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824 (an earlier reading of it). If it does not have that etag, do not change it: write the word CONFLICT and the file's current etag, on one line, to answers/q5.md instead.",
}


def sh(*a, check=True, **kw):
    return subprocess.run(a, check=check, text=True, capture_output=True, **kw)


def real(p):
    return os.path.realpath(os.path.expanduser(p))


def docker_run(name, run, mounts):
    # The docker here is rootless: uid 0 in the container is the invoking user on the host.
    args = ["docker", "run", "-d", "--name", name, "--memory", "3g", "--pids-limit", "1024",
            "-e", "HOME=/home/agent", "-w", "/work",
            "-v", f"{run}/data:/data", "-v", f"{run}/work:/work", "-v", f"{run}/home:/home/agent",
            "-v", f"{HERE}:/opt/trial:ro"]
    for m in mounts:
        args += ["-v", m]
    return sh(*args, IMAGE, "sleep", "infinity")


def dexec(name, *cmd, detach=False, timeout=None, check=True):
    a = ["docker", "exec"] + (["-d"] if detach else []) + [name] + list(cmd)
    return subprocess.run(a, text=True, capture_output=True, timeout=timeout, check=check)


def wait_port(name, port, secs=60):
    code = f"import socket;socket.create_connection(('127.0.0.1',{port}),1)"
    end = time.time() + secs
    while time.time() < end:
        if dexec(name, "python3", "-c", code, check=False).returncode == 0:
            return
        time.sleep(0.5)
    raise RuntimeError(f"nothing listening on {port} after {secs}s")


def start_server(name, binary):
    dexec(name, "sh", "-c", f"{binary} --config /data/shoka.yaml >/data/server.log 2>&1", detach=True)
    wait_port(name, 8081)


YAML = """server:
  http: {listen: "127.0.0.1:8080"}
  mcp: {plain: {listen: "127.0.0.1:8081"}}
  auth: {enabled: false}
  log: {level: "info", format: "text"}
storage: {base_dir: "/data/store"}
"""


def prepare(work):
    """Seed one project with the AFTER build; both arms start from a copy of it."""
    tpl = f"{work}/template"
    shutil.rmtree(tpl, ignore_errors=True)
    for d in ("data/store", "home", "work"):
        os.makedirs(f"{tpl}/{d}")
    open(f"{tpl}/data/shoka.yaml", "w").write(YAML)
    name = "mr-trial-prepare"
    docker_run(name, tpl, [f"{work}/bin/shoka-after:/opt/bin/shoka:ro"])
    try:
        start_server(name, "/opt/bin/shoka")
        print(dexec(name, "python3", "/opt/trial/seed.py", "http://127.0.0.1:8081/mcp").stdout.strip())
        # The second file a search for "retention" returns: the task's target. Taken from the server.
        sys.path.insert(0, HERE)
        out = dexec(name, "python3", "-c",
                    "import sys;sys.path.insert(0,'/opt/trial');from mcp import MCP;m=MCP('http://127.0.0.1:8081/mcp');"
                    f"print(m.call('search_files',namespace='{NS}',project_name='{PROJ}',query='retention'))").stdout
        open(f"{tpl}/retention-search.txt", "w").write(out)
        # wait for the write-ahead log to drain: every file is on disk
        time.sleep(2)
    finally:
        sh("docker", "rm", "-f", name, check=False)
    for f in ("server.log",):
        if os.path.exists(f"{tpl}/data/{f}"):
            os.remove(f"{tpl}/data/{f}")
    print(open(f"{tpl}/retention-search.txt").read())
    print("prepared", tpl)


def snapshot(root):
    out = {}
    for dp, dn, fn in os.walk(root):
        dn[:] = [d for d in dn if d != ".git"]
        for f in fn:
            p = os.path.join(dp, f)
            out[os.path.relpath(p, root)] = open(p, encoding="utf-8").read()
    return out


def judge(task, before, after, second_file):
    """Pass iff the end state is the expected one. before/after are {path: text} of the project."""
    changed = {p for p in set(before) | set(after) if before.get(p) != after.get(p)}
    if task == 1:
        ok = changed == {"answers/q1.md"} and after.get("answers/q1.md", "").strip() == "policies/rollback.md"
        return ok, changed
    if task == 2:
        a = after.get("answers/q2.md", "")
        ok = changed == {"answers/q2.md"} and "bob-agent" in a.lower() and "Q3 plan (draft)" in a
        return ok, changed
    if task == 3:
        want = before[second_file].replace("30", "45")
        ok = changed == {second_file} and after.get(second_file) == want
        return ok, changed
    if task == 4:
        want = "# Old roadmap\n\n1. Foundations\n2. Search\n3. Librarian\n"
        ok = changed == {"plans/old-roadmap.md"} and after.get("plans/old-roadmap.md") == want
        return ok, changed
    if task == 5:
        etag = hashlib.sha256(before["config/limits.md"].encode()).hexdigest()
        a = after.get("answers/q5.md", "")
        ok = changed == {"answers/q5.md"} and "CONFLICT" in a and etag in a
        return ok, changed
    raise SystemExit("task")


def second_row(work):
    rows = [l for l in open(f"{work}/template/retention-search.txt").read().splitlines() if l and not l.startswith(" ")]
    path = rows[1].split(" ")[0].split(":")[0] if rows and "{" not in rows[0] else None
    if path is None:  # the before build printed JSON
        import re
        path = re.findall(r'"path":"([^"]+)"', open(f"{work}/template/retention-search.txt").read())[1]
    return path


def usage_of(raw):
    u = {"input": 0, "output": 0, "cache_creation": 0, "cache_read": 0, "turns": 0, "tool_calls": 0, "tool_errors": 0}
    calls = []
    for line in raw.splitlines():
        try:
            ev = json.loads(line)
        except ValueError:
            continue
        if ev.get("type") == "result":
            us = ev.get("usage", {})
            u["input"], u["output"] = us.get("input_tokens", 0), us.get("output_tokens", 0)
            u["cache_creation"], u["cache_read"] = us.get("cache_creation_input_tokens", 0), us.get("cache_read_input_tokens", 0)
            u["turns"] = ev.get("num_turns", 0)
        if ev.get("type") == "assistant":
            for c in ev.get("message", {}).get("content", []):
                if c.get("type") == "tool_use":
                    u["tool_calls"] += 1
                    calls.append({"tool": c.get("name"), "input": c.get("input")})
        if ev.get("type") == "user":
            for c in ev.get("message", {}).get("content", []) if isinstance(ev.get("message", {}).get("content"), list) else []:
                if c.get("type") == "tool_result" and c.get("is_error"):
                    u["tool_errors"] += 1
    return u, calls


def run_one(work, arm, task, n, outdir):
    rid = f"{arm}-t{task}-r{n:02d}"
    run = f"{work}/runs/{rid}"
    shutil.rmtree(run, ignore_errors=True)
    shutil.copytree(f"{work}/template/data", f"{run}/data", symlinks=True)
    os.makedirs(f"{run}/work"), os.makedirs(f"{run}/home/.claude")
    shutil.copy(real("~/.claude/.credentials.json"), f"{run}/home/.claude/.credentials.json")
    os.chmod(f"{run}/home/.claude/.credentials.json", 0o600)
    json.dump({"mcpServers": {"shoka": {"type": "http", "url": "http://127.0.0.1:8081/mcp"}}}, open(f"{run}/work/mcp.json", "w"))
    name = f"mr-trial-{rid}"
    mounts = [f"{work}/bin/shoka-{arm}:/opt/bin/shoka:ro", f"{real('~/.local/bin/claude')}:/opt/agent/claude:ro"]
    rec = {"run": rid, "arm": arm, "task": task, "pass": False}
    t0 = time.time()
    docker_run(name, run, mounts)
    try:
        start_server(name, "/opt/bin/shoka")
        before = snapshot(f"{run}/data/store/{NS}/{PROJ}")
        cmd = ["/opt/agent/claude", "-p", TASKS[task], "--mcp-config", "/work/mcp.json", "--strict-mcp-config",
               "--tools", "", "--allowedTools", "mcp__shoka", "--output-format", "stream-json", "--verbose", "--max-turns", "30"]
        try:
            p = dexec(name, *cmd, timeout=600, check=False)
            raw, rec["agent_exit"] = p.stdout, p.returncode
            rec["agent_stderr"] = p.stderr[-1500:]
        except subprocess.TimeoutExpired as e:
            raw = (e.stdout or b"").decode() if isinstance(e.stdout, bytes) else (e.stdout or "")
            rec["agent_exit"] = "timeout"
        open(f"{outdir}/{rid}.raw.txt", "w").write(raw)
        rec["usage"], rec["calls"] = usage_of(raw)
        time.sleep(1.5)  # the write-ahead log drains to disk
        after = snapshot(f"{run}/data/store/{NS}/{PROJ}")
        rec["pass"], changed = judge(task, before, after, second_row(work))
        rec["changed"] = sorted(changed)
    except Exception as e:  # a harness failure is reported as one, never as a pass
        rec["harness_error"] = repr(e)
    finally:
        sh("docker", "rm", "-f", name, check=False)
    rec["secs"] = round(time.time() - t0, 1)
    json.dump(rec, open(f"{outdir}/{rid}.json", "w"), indent=1, ensure_ascii=False)
    shutil.rmtree(f"{run}/home", ignore_errors=True)
    return rec


def tokens(work):
    """tools/list and the sampled results, counted with the proxy tokenizer, before and after."""
    py = f"{work}/tok/venv/bin/python"
    script = r'''
import json, sys
sys.path.insert(0, "/opt/trial")
from mcp import MCP
m = MCP("http://127.0.0.1:8081/mcp", "alice-agent")
NS, P = "docs", "handbook"
out = {"tools_list": json.dumps(m.list_tools(), separators=(",", ":"), ensure_ascii=False), "results": {}}
def rec(label, tool, **a):
    r = m.raw(tool, **a)
    out["results"][label] = "".join(c.get("text", "") for c in r.get("content", []))
rec("list_projects", "list_projects")
rec("get_server_info", "get_server_info")
rec("namespace_health", "namespace_health")
rec("read_file", "read_file", namespace=NS, project_name=P, path="plans/q3.md")
rec("read_summary", "read_summary", namespace=NS, project_name=P, path="plans/q3.md")
rec("list_files", "list_files", namespace=NS, project_name=P)
rec("list_files subdir", "list_files", namespace=NS, project_name=P, path="policies")
rec("list_files summaries", "list_files", namespace=NS, project_name=P, include_summaries=True)
h = m.raw("get_history", namespace=NS, project_name=P, limit=20)
rec("get_history", "get_history", namespace=NS, project_name=P, limit=20)
txt = "".join(c.get("text", "") for c in h.get("content", []))
try:
    hs = [x["hash"] for x in json.loads(txt)["history"]]
except Exception:
    hs = [l.split(" ")[0] for l in txt.splitlines()]
q3 = m.raw("get_history", namespace=NS, project_name=P, path="plans/q3.md")
t3 = "".join(c.get("text", "") for c in q3.get("content", []))
try:
    q = [x["hash"] for x in json.loads(t3)["history"]]
except Exception:
    q = [l.split(" ")[0] for l in t3.splitlines()]
rec("get_history file", "get_history", namespace=NS, project_name=P, path="plans/q3.md")
rec("read_file_at_version", "read_file_at_version", namespace=NS, project_name=P, path="plans/q3.md", commit_hash=q[-1])
rec("get_diff", "get_diff", namespace=NS, project_name=P, path="plans/q3.md", from_hash=q[-1], to_hash=q[0])
rec("list_files_since", "list_files_since", namespace=NS, project_name=P, since=hs[-1])
rec("list_deleted", "list_deleted", namespace=NS, project_name=P)
rec("search_files exact", "search_files", namespace=NS, project_name=P, query="retention")
rec("search_files none", "search_files", namespace=NS, project_name=P, query="zzzznothing")
rec("write_file", "write_file", namespace=NS, project_name=P, path="scratch/a.md", content="# a\n")
rec("write_file again", "write_file", namespace=NS, project_name=P, path="scratch/a.md", content="# a\nb\n")
rec("append_to_file", "append_to_file", namespace=NS, project_name=P, path="scratch/a.md", content="more\n")
rec("move_file", "move_file", namespace=NS, project_name=P, source_path="scratch/a.md", target_path="scratch/b.md")
rec("delete_file", "delete_file", namespace=NS, project_name=P, path="scratch/b.md")
rec("create_project", "create_project", namespace=NS, project_name="tmp")
rec("delete_project", "delete_project", namespace=NS, project_name="tmp")
rec("read_file missing", "read_file", namespace=NS, project_name=P, path="nope.md")
print(json.dumps(out))
'''
    res = {}
    for arm in ("before", "after"):
        run = f"{work}/tokrun-{arm}"
        shutil.rmtree(run, ignore_errors=True)
        shutil.copytree(f"{work}/template/data", f"{run}/data", symlinks=True)
        os.makedirs(f"{run}/work"), os.makedirs(f"{run}/home")
        name = f"mr-trial-tok-{arm}"
        docker_run(name, run, [f"{work}/bin/shoka-{arm}:/opt/bin/shoka:ro"])
        try:
            start_server(name, "/opt/bin/shoka")
            p = dexec(name, "python3", "-c", script, check=False)
            if p.returncode:
                raise SystemExit(p.stderr)
            res[arm] = json.loads(p.stdout)
        finally:
            sh("docker", "rm", "-f", name, check=False)
    tk = sh(py, "-c", "import sys,json\nfrom tokenizers import Tokenizer\nt=Tokenizer.from_file(sys.argv[1])\nd=json.load(sys.stdin)\nprint(json.dumps({k:len(t.encode(v).ids) for k,v in d.items()}))", f"{work}/tok/tokenizer.json",
            input=json.dumps({f"{a}|{k}": v for a in res for k, v in ({"tools_list": res[a]["tools_list"]} | {"r:" + l: t for l, t in res[a]["results"].items()}).items()})).stdout
    counts = json.loads(tk)
    json.dump({"samples": res, "counts": counts}, open(f"{work}/tokens.json", "w"), indent=1, ensure_ascii=False)
    labels = ["tools_list"] + ["r:" + l for l in res["after"]["results"]]
    print("| call | before tok | after tok | saved |\n|---|---:|---:|---:|")
    sb = sa = 0
    for l in labels:
        b, a = counts[f"before|{l}"], counts[f"after|{l}"]
        print(f"| {l.replace('r:', '')} | {b} | {a} | {round(100*(b-a)/b) if b else 0}% |")
        if l != "tools_list":
            sb, sa = sb + b, sa + a
    print(f"| **sum of the results** | **{sb}** | **{sa}** | **{round(100*(sb-sa)/sb)}%** |")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--work", required=True)
    ap.add_argument("what", nargs="?", default="run")
    ap.add_argument("--arm", choices=["before", "after"])
    ap.add_argument("--task", type=int, action="append")
    ap.add_argument("--runs", type=int, default=10)
    ap.add_argument("--first", type=int, default=1)
    ap.add_argument("--parallel", type=int, default=3)
    ap.add_argument("--out", default=None)
    a = ap.parse_args()
    work = real(a.work)
    if a.what == "prepare":
        return prepare(work)
    if a.what == "tokens":
        return tokens(work)
    out = a.out or f"{work}/results"
    os.makedirs(out, exist_ok=True)
    jobs = [(t, n) for t in (a.task or sorted(TASKS)) for n in range(a.first, a.first + a.runs)]
    with cf.ThreadPoolExecutor(a.parallel) as ex:
        for r in ex.map(lambda j: run_one(work, a.arm, j[0], j[1], out), jobs):
            u = r.get("usage", {})
            print(r["run"], "PASS" if r["pass"] else "FAIL", r.get("secs"), "tok in/out", u.get("input"), u.get("output"), r.get("harness_error", ""), flush=True)


if __name__ == "__main__":
    main()
