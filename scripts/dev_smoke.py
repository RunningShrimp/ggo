#!/usr/bin/env python3
"""Check an already-running compose.yaml stack via the real stdio MCP transport."""
import json
import select
import subprocess
import sys
import time


def connect(proc):
    def rpc(method, params, seq=None):
        req = dict(jsonrpc="2.0", method=method, params=params)
        if seq is not None:
            req["id"] = seq
        proc.stdin.write(json.dumps(req) + "\n")
        proc.stdin.flush()
        deadline = time.monotonic() + 30
        while seq is not None:
            if not select.select([proc.stdout], [], [], max(0, deadline - time.monotonic()))[0]:
                raise TimeoutError(method)
            line = proc.stdout.readline()
            if not line:
                rc = proc.wait(timeout=2)
                err = proc.stderr.read().strip() if proc.stderr else ""
                raise RuntimeError(f"{method}: MCP server closed stdout (exit={rc}): {err}")
            msg = json.loads(line)
            if msg.get("id") == seq:
                if "error" in msg or msg["result"].get("isError"):
                    raise RuntimeError(msg)
                return msg["result"]

    rpc("initialize", dict(protocolVersion="2025-06-18", capabilities={},
                           clientInfo=dict(name="devshop", version="1")), 1)
    rpc("notifications/initialized", {})
    tools = {t["name"] for t in rpc("tools/list", {}, 2)["tools"]}
    assert "ggo_smoke_call" in tools, tools
    return rpc


def smoke(proc):
    rpc = connect(proc)
    args = dict(url="http://127.0.0.1:28080/v1/orders", method="POST",
                headers={"Content-Type": "application/json"},
                body=json.dumps(dict(sku="shrimp", quantity=2)))
    result = rpc("tools/call", dict(name="ggo_smoke_call", arguments=args), 3)["structuredContent"]
    print(json.dumps(result, indent=2))
    assert result["status"] == 201 and json.loads(result["body_preview"]) == {"accepted": True}
    assert isinstance(result.get("trace_id"), str) and len(result["trace_id"]) == 32
    assert not result.get("contract_issues"), result["contract_issues"]


if __name__ == "__main__":
    with subprocess.Popen([sys.argv[1] if len(sys.argv) > 1 else "ggo", "mcp", "--root", "."],
                          stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True) as p:
        try:
            smoke(p)
        finally:
            p.stdin.close()
            try:
                p.wait(timeout=5)
            except subprocess.TimeoutExpired:
                p.kill()
