#!/usr/bin/env python3
"""Generate isolated routing probes and qualify explicitly selected local aliases."""

import argparse
import hashlib
import http.client
import json
import os
import secrets
from pathlib import Path


def check(ok):
    if not ok:
        raise ValueError("unexpected probe result")


def load_targets(path):
    rows = json.loads(path.read_bytes())
    check(isinstance(rows, list) and rows)
    targets = {}
    for row in rows:
        check(isinstance(row, dict) and row.keys() == {"provider", "auth_index", "model"})
        check(all(isinstance(v, str) and v and v.isprintable() and v.strip() == v
                  for v in row.values()))
        identity = json.dumps(row, sort_keys=True).encode()
        alias = "pool-probe-" + hashlib.sha256(identity).hexdigest()[:20]
        check(alias not in targets)
        targets[alias] = row
    return targets


def generate(targets):
    return {"credential_pools": [
        {"alias": alias, "max_attempts": 1, "targets": [
            {"provider": row["provider"], "auth_index": row["auth_index"],
             "models": [row["model"]]}
        ]} for alias, row in targets.items()
    ]}


def stream_text(response, alias):
    check(response.headers.get_content_type() == "text/event-stream")
    started = ended = stopped = False
    text = ""
    for raw in response:
        line = raw.decode()
        if not line.startswith("data:"):
            continue
        event = json.loads(line[5:])
        kind = event["type"]
        check(kind != "error" and not stopped)
        if kind == "message_start":
            check(not started and event["message"]["model"] == alias)
            started = True
        elif kind == "content_block_delta":
            check(started and not ended)
            if event["delta"]["type"] == "text_delta":
                text += event["delta"]["text"]
        elif kind == "message_delta" and event["delta"].get("stop_reason"):
            check(started and event["delta"]["stop_reason"] == "end_turn")
            ended = True
        elif kind == "message_stop":
            check(ended)
            stopped = True
    check(stopped)
    return text.strip()


def request(port, key, alias, messages, **options):
    payload = {"model": alias, "max_tokens": 512, "messages": messages, **options}
    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=60)
    try:
        conn.request("POST", "/v1/messages", json.dumps(payload), {
            "Content-Type": "application/json", "anthropic-version": "2023-06-01",
            "x-api-key": key,
        })
        response = conn.getresponse()
        check(response.status == 200)
        if options.get("stream"):
            return stream_text(response, alias)
        result = json.loads(response.read())
        check(result["model"] == alias and result["role"] == "assistant")
        return result
    finally:
        conn.close()


def user(content):
    return {"role": "user", "content": content}


def expect_text(message, expected):
    check(message["stop_reason"] == "end_turn")
    check(all(b["type"] in ("text", "thinking", "redacted_thinking")
              for b in message["content"]))
    text = "".join(b["text"] for b in message["content"] if b["type"] == "text")
    check(text.strip() == expected)


def qualify(port, key, alias, target, context_chars):
    report = {"alias": alias, **target, "context_padding_chars": context_chars,
              "passed": [], "eligible": False}

    def send(messages, **options):
        return request(port, key, alias, messages, **options)

    try:
        stage = "stream"
        check(send([user("Reply with exactly OK")], stream=True) == "OK")
        report["passed"].append(stage)

        stage = "tool_call"
        tool = {"name": "lookup_code", "description": "Look up a test code.",
                "input_schema": {"type": "object", "required": ["item"],
                                 "properties": {"item": {"type": "string"}}}}
        history = [user("Call lookup_code once for item blue. Reply only with the returned code.")]
        result = send(history, tools=[tool], tool_choice={"type": "tool", "name": tool["name"]})
        check(result["stop_reason"] == "tool_use")
        call, = [b for b in result["content"] if b["type"] == "tool_use"]
        check(isinstance(call["id"], str) and call["id"] and call["name"] == tool["name"]
              and call["input"] == {"item": "blue"})
        report["passed"].append(stage)

        stage = "tool_result"
        code = secrets.token_hex(6)
        history.extend([{"role": "assistant", "content": result["content"]},
                        user([{"type": "tool_result", "tool_use_id": call["id"], "content": code}])])
        expect_text(send(history, tools=[tool]), code)
        report["passed"].append(stage)

        stage = "context"
        marker = secrets.token_hex(6)
        padding = ("filler " * (context_chars // 7 + 1))[:context_chars]
        prompt = f"Marker: {marker}\n{padding}\nReturn only the marker from the first line."
        expect_text(send([user(prompt)]), marker)
        report["passed"].append(stage)
        report["eligible"] = True
    except (OSError, http.client.HTTPException, ValueError, KeyError, TypeError, AttributeError):
        # Never echo response bodies, headers, provider errors or tool arguments.
        report["failed_at"] = stage
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    for name in ("generate", "run"):
        cmd = commands.add_parser(name, allow_abbrev=False)
        cmd.add_argument("targets", type=Path)
    cmd.add_argument("--allow-inference", action="store_true", required=True)
    cmd.add_argument("--alias", action="append", required=True)
    cmd.add_argument("--port", type=int, required=True)
    cmd.add_argument("--context-chars", type=int, default=8192)
    args = parser.parse_args()
    try:
        targets = load_targets(args.targets)
    except (OSError, ValueError):
        parser.error("invalid targets file or duplicate target")
    if args.action == "generate":
        print(json.dumps(generate(targets), indent=2))
        return 0
    key = os.getenv("CPA_API_KEY")
    if not key or not key.isascii() or not key.isprintable():
        parser.error("set CPA_API_KEY to the local client API key")
    if not (1 <= args.port <= 65535 and 1024 <= args.context_chars <= 1_000_000):
        parser.error("invalid port or context size")
    if set(args.alias) - targets.keys() or len(set(args.alias)) != len(args.alias):
        parser.error("select unique aliases from this manifest")
    reports = [qualify(args.port, key, alias, targets[alias], args.context_chars)
               for alias in args.alias]
    print(json.dumps(reports, indent=2))
    return int(any(not row["eligible"] for row in reports))


if __name__ == "__main__":
    raise SystemExit(main())
