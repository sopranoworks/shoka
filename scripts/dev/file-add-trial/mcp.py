"""A minimal MCP (Streamable HTTP) client for the file-add trial: seed a server, read it back.
Runs inside the trial container (python3 only, no packages)."""
import json, sys, urllib.request


class MCP:
    def __init__(self, url):
        self.url, self.sid, self.n = url, None, 0
        self._rpc("initialize", {"protocolVersion": "2025-06-18", "capabilities": {},
                                 "clientInfo": {"name": "file-add-trial", "version": "1"}})
        self._post({"jsonrpc": "2.0", "method": "notifications/initialized"})

    def _post(self, body):
        req = urllib.request.Request(self.url, json.dumps(body).encode(), {
            "Content-Type": "application/json", "Accept": "application/json, text/event-stream",
            **({"Mcp-Session-Id": self.sid} if self.sid else {})})
        with urllib.request.urlopen(req, timeout=30) as r:
            self.sid = r.headers.get("Mcp-Session-Id") or self.sid
            raw = r.read().decode()
            if "data:" in raw and not raw.lstrip().startswith("{"):
                for line in raw.splitlines():
                    if line.startswith("data:"):
                        return json.loads(line[5:])
                return None
            return json.loads(raw) if raw.strip() else None

    def _rpc(self, method, params):
        self.n += 1
        out = self._post({"jsonrpc": "2.0", "id": self.n, "method": method, "params": params})
        if out and "error" in out:
            raise RuntimeError(out["error"])
        return out["result"]

    def call(self, tool, **args):
        res = self._rpc("tools/call", {"name": tool, "arguments": args})
        text = "".join(c.get("text", "") for c in res.get("content", []))
        if res.get("isError"):
            raise RuntimeError(f"{tool}: {text}")
        return text


if __name__ == "__main__":
    # seed: mcp.py URL SEED.json   (the seed is {"projects": [[ns, proj]], "files": [[ns, proj, path, text]]})
    m = MCP(sys.argv[1])
    seed = json.load(open(sys.argv[2]))
    for ns in sorted({p[0] for p in seed["projects"]}):
        try:
            m.call("create_namespace", namespace=ns)
        except RuntimeError as e:
            print("namespace", ns, e, file=sys.stderr)
    for ns, proj in seed["projects"]:
        m.call("create_project", namespace=ns, project_name=proj)
    for ns, proj, path, text in seed["files"]:
        m.call("write_file", namespace=ns, project_name=proj, path=path, content=text)
    print("seeded", len(seed["projects"]), "projects", len(seed["files"]), "files")
