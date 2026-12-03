"""A minimal MCP (Streamable HTTP) client for the MCP-results trial: seed a server, read it back.
Runs inside the trial container (python3 only, no packages)."""
import json, sys, urllib.request


class MCP:
    def __init__(self, url, name="mcp-results-trial"):
        self.url, self.sid, self.n = url, None, 0
        self._rpc("initialize", {"protocolVersion": "2025-06-18", "capabilities": {},
                                 "clientInfo": {"name": name, "version": "1"}})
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

    def raw(self, tool, **args):
        """The whole tools/call result: content blocks, isError, structuredContent."""
        return self._rpc("tools/call", {"name": tool, "arguments": args})

    def list_tools(self):
        return self._rpc("tools/list", {})

    def call(self, tool, **args):
        res = self._rpc("tools/call", {"name": tool, "arguments": args})
        text = "".join(c.get("text", "") for c in res.get("content", []))
        if res.get("isError"):
            raise RuntimeError(f"{tool}: {text}")
        return text
