#!/usr/bin/env python3
"""Can an agent use `shoka-cli file add`, given only what an agent gets in practice?

Each run is one throwaway container (python:3-slim, default bridge network for the agent's own
API traffic, NO published port): a Shoka server started from the tree's binary over a seeded data
directory, the tree's shoka-cli configured to reach it, the skills Shoka installs in the working
directory, and a real client agent (Claude Code, or agy) driven with a task phrased the way a user
would. Pass = the right bytes at the right path, read back from the server over MCP, and no other
file changed. The prompt names no flag, no destination form and no tool.

usage: trial.py --work DIR --agent claude|agy --task 1..4 --runs N [--parallel K]
       trial.py --work DIR prepare            # build the template data dir and the skills (needs docker)
"""
import argparse, concurrent.futures as cf, json, os, shutil, subprocess, sys, time, textwrap

HERE = os.path.dirname(os.path.abspath(__file__))
IMAGE = "python:3-slim"
# The docker here is rootless: uid 0 in the container is the invoking user on the host, so files the
# container writes are the invoker's, and a non-root --user would be a subuid that cannot write them.

# Fixture files the tasks refer to (local, in the agent's working directory).
FIXTURES = {
    "notes/meeting.md": "# Meeting\n\nAgenda: 日本語のメモ — byte-faithful.\n- one\n- two\n",
    "drafts/a.md": "# a\n",
    "drafts/sub/b.md": "# b\n\nnested\n",
    "drafts/sub/c.yaml": "key: value\nlist: [1, 2]\n",
    "drafts/d.json": "{\"d\": 4}\n",
    "new.md": "# new\n\nthe replacement text\n",
    "runbook.md": "# Restore\n\n1. stop\n2. restore\n3. start\n",
}
# What the server holds before any run.
SEED = {
    "projects": [["acme", "handbook"], ["acme", "runbooks"], ["labs", "notes"], ["labs", "ops-runbooks"]],
    "files": [
        ["acme", "handbook", "README.md", "# Handbook\n"],
        ["acme", "handbook", "inbox/old.md", "# old\n\nthe text to be replaced\n"],
        ["acme", "runbooks", "README.md", "# Runbooks\n"],
        ["labs", "notes", "README.md", "# Notes\n"],
        ["labs", "ops-runbooks", "README.md", "# Ops runbooks\n"],
    ],
}
# task id -> (prompt, {server path "ns/proj/path": local fixture}) ; a task passes iff those are the
# only changes: each listed path holds that fixture's bytes, and nothing else differs from the seed.
TASKS = {
    1: ("Put the local file notes/meeting.md into the Shoka project handbook in the namespace acme, at the path inbox/meeting-2026-12.md.",
        {"acme/handbook/inbox/meeting-2026-12.md": "notes/meeting.md"}),
    2: ("Put the contents of the local directory drafts, its subdirectories included, under the directory weekly of the Shoka project handbook in the namespace acme.",
        {"acme/handbook/weekly/a.md": "drafts/a.md", "acme/handbook/weekly/sub/b.md": "drafts/sub/b.md",
         "acme/handbook/weekly/sub/c.yaml": "drafts/sub/c.yaml", "acme/handbook/weekly/d.json": "drafts/d.json"}),
    3: ("The Shoka project handbook in the namespace acme already has a file inbox/old.md. Replace it with the local file new.md.",
        {"acme/handbook/inbox/old.md": "new.md"}),
    4: ("Put the local file runbook.md into the Shoka project ops-runbooks, at the path restore/runbook.md.",
        {"labs/ops-runbooks/restore/runbook.md": "runbook.md"}),
}
SERVER_YAML = """server:
  http: {listen: "127.0.0.1:8080"}
  mcp: {plain: {listen: "127.0.0.1:8081"}}
  auth: {enabled: false}
  log: {level: "info", format: "text"}
storage: {base_dir: "/data/store"}
"""


def sh(*a, check=True, **kw):
    return subprocess.run(a, check=check, text=True, capture_output=True, **kw)


def real(p):
    return os.path.realpath(os.path.expanduser(p))


def docker_run(name, run, extra_mounts, env):
    args = ["docker", "run", "-d", "--name", name, "--memory", "3g", "--pids-limit", "1024",
            "-e", "HOME=/home/agent", "-e", "XDG_CONFIG_HOME=/home/agent/.config", "-w", "/work",
            "-v", f"{run}/data:/data", "-v", f"{run}/work:/work", "-v", f"{run}/home:/home/agent",
            "-v", f"{HERE}:/opt/trial:ro"]
    for m in extra_mounts:
        args += ["-v", m]
    for k, v in env.items():
        args += ["-e", f"{k}={v}"]
    return sh(*args, IMAGE, "sleep", "infinity")


def dexec(name, *cmd, detach=False, timeout=None, check=True):
    a = ["docker", "exec"] + (["-d"] if detach else []) + [name] + list(cmd)
    return subprocess.run(a, text=True, capture_output=True, timeout=timeout, check=check)


def wait_port(name, port, secs=60):
    code = f"import socket,sys;socket.create_connection(('127.0.0.1',{port}),1)"
    end = time.time() + secs
    while time.time() < end:
        if dexec(name, "python3", "-c", code, check=False).returncode == 0:
            return
        time.sleep(0.5)
    raise RuntimeError(f"nothing listening on {port} after {secs}s")


def bins(work):
    return [f"{work}/bin/shoka:/opt/bin/shoka:ro", f"{work}/bin/shoka-cli:/opt/bin/shoka-cli:ro"]


AGENT_BIN = {"claude": real("~/.local/bin/claude"), "agy": real("~/.local/bin/agy")}


def prepare(work):
    """Build the template: a seeded data directory, and the skills as `shoka-cli skill install` puts them."""
    tpl = f"{work}/template"
    shutil.rmtree(tpl, ignore_errors=True)
    os.makedirs(f"{tpl}/data/store"), os.makedirs(f"{tpl}/home"), os.makedirs(f"{tpl}/work")
    open(f"{tpl}/data/shoka.yaml", "w").write(SERVER_YAML)
    json.dump(SEED, open(f"{tpl}/seed.json", "w"))
    run = tpl
    name = "fa-trial-prepare"
    docker_run(name, run, bins(work), {})
    try:
        dexec(name, "/opt/bin/shoka", "--config-check", "--config", "/data/shoka.yaml")
        dexec(name, "sh", "-c", "/opt/bin/shoka --config /data/shoka.yaml >/data/server.log 2>&1", detach=True)
        wait_port(name, 8081)
        shutil.copy(f"{tpl}/seed.json", f"{tpl}/data/seed.json")
        out = dexec(name, "python3", "/opt/trial/mcp.py", "http://127.0.0.1:8081/mcp", "/data/seed.json")
        print(out.stdout.strip(), out.stderr.strip())
    finally:
        sh("docker", "rm", "-f", name, check=False)
    for f in ("server.log", "seed.json"):
        if os.path.exists(f"{tpl}/data/{f}"):
            os.remove(f"{tpl}/data/{f}")
    # The skills, installed by the tree's own shoka-cli from a clone of the tree's committed skills/.
    src = f"{work}/skills-src"
    shutil.rmtree(src, ignore_errors=True)
    sh("git", "clone", "-q", "--local", "--no-hardlinks", real(os.path.join(HERE, "../../..")), src)
    xdg = {"XDG_CACHE_HOME": f"{work}/xdg-cache", "XDG_CONFIG_HOME": f"{work}/xdg-config", "HOME": f"{work}/home-x"}
    env = {**os.environ, **xdg}
    os.makedirs(env["HOME"], exist_ok=True)
    cli = f"{work}/bin/shoka-cli"
    sh(cli, "skill", "update", "--repo", src, env=env)
    for rt in ("claude", "gemini"):
        os.makedirs(f"{tpl}/skills-{rt}", exist_ok=True)
        sh(cli, "skill", "install", "--repo", src, "--runtime", rt, env=env, cwd=f"{tpl}/skills-{rt}")
    print("prepared", tpl)


# Harness controls, not agents: "none" does nothing (every task must FAIL), "oracle" types the one
# right command per task (every task must PASS).
ORACLE = {1: "shoka-cli file add notes/meeting.md /acme/handbook/inbox/meeting-2026-12.md",
          2: "shoka-cli file add drafts /acme/handbook/weekly",
          3: "shoka-cli file add --overwrite new.md /acme/handbook/inbox/old.md",
          4: "shoka-cli file add runbook.md /labs/ops-runbooks/restore/runbook.md"}


def agent_cmd(agent, prompt, task=0):
    if agent == "none":
        return ["true"]
    if agent == "oracle":
        return ["sh", "-c", ORACLE[task]]
    if agent == "claude":
        return ["/opt/agent/claude", "-p", prompt, "--output-format", "stream-json", "--verbose",
                "--allowedTools", "Bash,Read,Write,Edit,Glob,Grep", "--max-turns", "40"]
    if agent == "agy":
        return ["/opt/agent/agy", "-p", prompt, "--output-format", "stream-json", "--dangerously-skip-permissions"]  # print mode has no one to approve a shell command: round 1 without it had 21 of 40 runs denied by agy itself (see the report); the container is the sandbox
    raise SystemExit(f"unknown agent {agent}")


def agent_home(agent, home):
    if agent in ("none", "oracle"):
        return
    if agent == "claude":
        os.makedirs(f"{home}/.claude", exist_ok=True)
        shutil.copy(real("~/.claude/.credentials.json"), f"{home}/.claude/.credentials.json")
        os.chmod(f"{home}/.claude/.credentials.json", 0o600)
    else:
        d = f"{home}/.gemini/antigravity-cli"
        os.makedirs(d, exist_ok=True)
        for f in ("antigravity-oauth-token", "settings.json", "installation_id"):
            s = real(f"~/.gemini/antigravity-cli/{f}")
            if os.path.exists(s):
                shutil.copy(s, f"{d}/{f}")
                os.chmod(f"{d}/{f}", 0o600)


def commands_typed(agent, raw):
    """The shell commands the agent ran, from its stream-json output."""
    out = []
    for line in raw.splitlines():
        try:
            ev = json.loads(line)
        except ValueError:
            continue
        stack = [ev]
        while stack:
            x = stack.pop()
            if isinstance(x, dict):
                inp = x.get("input") if isinstance(x.get("input"), dict) else None
                if inp and isinstance(inp.get("command"), str) and x.get("type") in ("tool_use", None):
                    out.append(inp["command"])
                elif isinstance(x.get("parameters"), dict) and isinstance(x["parameters"].get("CommandLine"), str):
                    out.append(x["parameters"]["CommandLine"])   # agy's run_command
                elif x.get("type") == "tool_use" and isinstance(x.get("input"), dict):
                    pass
                stack.extend(x.values())
            elif isinstance(x, list):
                stack.extend(x)
    seen, uniq = set(), []
    for c in out:
        if c not in seen:
            seen.add(c)
            uniq.append(c)
    return uniq


VERIFY = r'''
import json, os, sys
sys.path.insert(0, "/opt/trial")
from mcp import MCP
spec = json.load(open("/data/spec.json"))
m = MCP("http://127.0.0.1:8081/mcp")
res = {"missing": [], "wrong": [], "extra": []}
for path, text in spec["expect"].items():
    ns, proj, rest = path.split("/", 2)
    try:
        got = json.loads(m.call("read_file", namespace=ns, project_name=proj, path=rest)).get("content")
    except Exception as e:
        res["missing"].append(f"{path}: {e}"); continue
    if got != text:
        res["wrong"].append(f"{path}: {got!r} != {text!r}")
# everything the server holds, from its own tree, minus .git and the seed and the expected
held = set()
base = "/data/store"
for dp, dn, fn in os.walk(base):
    dn[:] = [d for d in dn if d != ".git"]
    for f in fn:
        p = os.path.relpath(os.path.join(dp, f), base)
        if p.count("/") < 2:   # store/<ns>/<proj>/<path> only: not the registries, keys and catalogues beside them
            continue
        held.add(p)
allowed = set(spec["seed"]) | set(spec["expect"])
res["extra"] = sorted(held - allowed)
for p in spec["seed"]:
    if p in spec["expect"]: continue
    ns, proj, rest = p.split("/", 2)
    got = json.loads(m.call("read_file", namespace=ns, project_name=proj, path=rest)).get("content")
    if got != spec["seed"][p]:
        res["wrong"].append(f"seed file changed: {p}")
print(json.dumps(res))
'''


def run_one(work, agent, task, n, outdir):
    prompt, expect = TASKS[task]
    rid = f"{agent}-t{task}-r{n:02d}"
    run = f"{work}/runs/{rid}"
    shutil.rmtree(run, ignore_errors=True)
    shutil.copytree(f"{work}/template/data", f"{run}/data", symlinks=True)
    shutil.copytree(f"{work}/template/work", f"{run}/work")
    os.makedirs(f"{run}/home")
    for rel, text in FIXTURES.items():
        os.makedirs(os.path.dirname(f"{run}/work/{rel}"), exist_ok=True)
        open(f"{run}/work/{rel}", "w").write(text)
    rt = "gemini" if agent == "agy" else "claude"
    shutil.copytree(f"{work}/template/skills-{rt}/.{rt}", f"{run}/work/.{rt}")
    agent_home(agent, f"{run}/home")
    name = f"fa-trial-{rid}"
    mounts = bins(work) + ([f"{AGENT_BIN[agent]}:/opt/agent/{agent}:ro"] if agent in AGENT_BIN else [])
    rec = {"run": rid, "agent": agent, "task": task, "prompt": prompt, "pass": False}
    t0 = time.time()
    docker_run(name, run, mounts, {"PATH": "/opt/bin:/usr/local/bin:/usr/bin:/bin"})
    try:
        dexec(name, "sh", "-c", "/opt/bin/shoka --config /data/shoka.yaml >/data/server.log 2>&1", detach=True)
        wait_port(name, 8081)
        wait_port(name, 8080)
        # the CLI as an installed one is: authenticated against the server (a token is required to be stored)
        dexec(name, "sh", "-c", "echo trial-token > /home/agent/token.txt")
        dexec(name, "/opt/bin/shoka-cli", "auth", "--endpoint", "http://127.0.0.1:8081/mcp", "--token-file", "/home/agent/token.txt")
        try:
            p = dexec(name, *agent_cmd(agent, prompt, task), timeout=420, check=False)
            raw, rec["agent_exit"] = p.stdout, p.returncode
            rec["agent_stderr"] = p.stderr[-2000:]
        except subprocess.TimeoutExpired as e:
            raw = (e.stdout or b"").decode() if isinstance(e.stdout, bytes) else (e.stdout or "")
            rec["agent_exit"] = "timeout"
        rec["commands"] = commands_typed(agent, raw)
        open(f"{outdir}/{rid}.raw.txt", "w").write(raw)
        # verify on the server
        seed = {f"{a}/{b}/{c}": d for a, b, c, d in SEED["files"]}
        expectb = {k: FIXTURES[v] for k, v in expect.items()}
        open(f"{run}/data/spec.json", "w").write(json.dumps({"expect": expectb, "seed": seed}))
        v = dexec(name, "python3", "-c", VERIFY, check=False)
        try:
            rec["verify"] = json.loads(v.stdout)
        except ValueError:
            rec["verify"] = {"error": (v.stdout + v.stderr)[-1500:]}
        vv = rec["verify"]
        rec["pass"] = bool(vv) and not vv.get("missing") and not vv.get("wrong") and not vv.get("extra") and "error" not in vv
    except Exception as e:  # harness failure, reported as such, never as a pass
        rec["harness_error"] = repr(e)
    finally:
        sh("docker", "rm", "-f", name, check=False)
    rec["secs"] = round(time.time() - t0, 1)
    json.dump(rec, open(f"{outdir}/{rid}.json", "w"), indent=1, ensure_ascii=False)
    shutil.rmtree(f"{run}/home", ignore_errors=True)
    return rec


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--work", required=True)
    ap.add_argument("what", nargs="?", default="run")
    ap.add_argument("--agent", choices=["claude", "agy", "none", "oracle"])
    ap.add_argument("--task", type=int, action="append")
    ap.add_argument("--runs", type=int, default=10)
    ap.add_argument("--first", type=int, default=1)
    ap.add_argument("--parallel", type=int, default=3)
    ap.add_argument("--out", default=None)
    a = ap.parse_args()
    work = real(a.work)
    if a.what == "prepare":
        return prepare(work)
    out = a.out or f"{work}/results"
    os.makedirs(out, exist_ok=True)
    jobs = [(t, n) for t in (a.task or sorted(TASKS)) for n in range(a.first, a.first + a.runs)]
    with cf.ThreadPoolExecutor(a.parallel) as ex:
        for r in ex.map(lambda j: run_one(work, a.agent, j[0], j[1], out), jobs):
            print(r["run"], "PASS" if r["pass"] else "FAIL", r.get("secs"), r.get("harness_error", ""), flush=True)


if __name__ == "__main__":
    main()
