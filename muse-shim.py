#!/usr/bin/env python3
"""OpenAI-compatible shim over the `muse` CLI (headless `muse exec`).

ARTEX talks to LLM profiles over HTTP (format=openai). This shim lets a
profile use the local Muse CLI subscription instead of an API endpoint:

    profile: format=openai, streaming=false,
             base_url=http://host.docker.internal:8791/v1, model=muse-ember-1.1

Each chat completion becomes one `muse exec --json` subprocess run.
Tool calling: when the request carries tools, the model is instructed to
answer with JSON {"text": ..., "tool_calls": [{"name": ..., "arguments": {...}}]}
and the shim translates that into OpenAI tool_calls. Muse itself must not
execute anything — ARTEX (the caller) executes tools.

Stdlib only. Usage: python3 muse-shim.py [port]   (default 8791, 127.0.0.1)
Env: MUSE_BIN (default "muse"), MUSE_MODEL (default "muse-ember-1.1"),
     MUSE_TIMEOUT (seconds, default 900).
"""

import json
import os
import subprocess
import sys
import tempfile
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HOST = "127.0.0.1"
PORT = int(sys.argv[1]) if len(sys.argv) > 1 else 8791
MUSE_BIN = os.environ.get("MUSE_BIN", "muse")
DEFAULT_MODEL = os.environ.get("MUSE_MODEL", "muse-ember-1.1")
TIMEOUT = int(os.environ.get("MUSE_TIMEOUT", "900"))


def content_text(content):
    if content is None:
        return ""
    if isinstance(content, str):
        return content
    parts = []
    for part in content:
        if isinstance(part, dict):
            if part.get("type") == "text":
                parts.append(part.get("text", ""))
            elif "text" in part:
                parts.append(str(part["text"]))
        else:
            parts.append(str(part))
    return "\n".join(parts)


def build_prompt(body):
    tools = body.get("tools") or []
    lines = []
    if tools:
        tool_defs = []
        for t in tools:
            fn = t.get("function", t)
            tool_defs.append({
                "name": fn.get("name"),
                "description": fn.get("description", ""),
                "parameters": fn.get("parameters", {}),
            })
        lines.append(
            "You are the language-model brain inside an external agent loop (ARTEX). "
            "You do NOT execute anything yourself: no bash, no file edits, no web. "
            "All actions happen outside you via tool calls you emit.\n"
            "Respond with ONLY a JSON object, no prose outside it, shaped exactly:\n"
            '{"text": "<message to the user/harness, or null>", '
            '"tool_calls": [{"name": "<one of the tool names below>", "arguments": {<args object>}}]}\n'
            "Emit a tool_calls entry whenever the next step needs a tool. "
            "If no tool is needed, return tool_calls as an empty list and put your full reply in text.\n"
            "Available tools:\n" + json.dumps(tool_defs) + "\n"
        )
    lines.append("Conversation:\n")
    for msg in body.get("messages", []):
        role = msg.get("role", "user")
        text = content_text(msg.get("content"))
        if role == "system":
            lines.append(f"SYSTEM:\n{text}\n")
        elif role == "assistant":
            lines.append(f"ASSISTANT:\n{text}\n")
            for tc in msg.get("tool_calls") or []:
                fn = tc.get("function", {})
                lines.append(f"ASSISTANT TOOL_CALL {fn.get('name')}: {fn.get('arguments', '')}\n")
        elif role == "tool":
            lines.append(f"TOOL RESULT ({msg.get('tool_call_id', '')}):\n{text}\n")
        else:
            lines.append(f"USER:\n{text}\n")
    if tools:
        lines.append("\nNow emit the JSON response object for the ASSISTANT's next turn.")
    else:
        lines.append("\nNow produce the ASSISTANT's next reply.")
    return "\n".join(lines)


def run_muse(prompt, model):
    with tempfile.NamedTemporaryFile("w", suffix=".md", delete=False) as f:
        f.write(prompt)
        prompt_path = f.name
    try:
        proc = subprocess.run(
            [MUSE_BIN, "exec", "--json", "--preset", "empty",
             "--model", model, "--prompt-file", prompt_path,
             "--disable-web-tools", "--workspace", "/tmp"],
            capture_output=True, text=True, timeout=TIMEOUT, cwd="/tmp",
        )
    finally:
        try:
            os.unlink(prompt_path)
        except OSError:
            pass
    deltas, failed = [], None
    for line in proc.stdout.splitlines():
        line = line.strip()
        if not line.startswith("{"):
            continue
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        payload = event.get("payload", {})
        kind = payload.get("kind", "")
        if kind == "run_output_delta" and payload.get("text"):
            deltas.append(payload["text"])
        elif kind == "run_terminal":
            if payload.get("terminal") != "completed":
                failed = payload.get("reason") or payload.get("text") or "muse run failed"
    if failed and not deltas:
        raise RuntimeError(f"muse exec failed: {failed}")
    text = "".join(deltas).strip()
    if not text and failed:
        raise RuntimeError(f"muse exec failed: {failed}")
    return text


def extract_json_object(text):
    # Muse may prepend reasoning/prose before the JSON envelope. Scan every
    # "{" position, raw-decode candidates, and prefer the last object that
    # carries the ARTEX keys (text/tool_calls).
    decoder = json.JSONDecoder()
    found = None
    fallback = None
    idx = text.find("{")
    while idx >= 0:
        try:
            obj, _ = decoder.raw_decode(text[idx:])
        except json.JSONDecodeError:
            idx = text.find("{", idx + 1)
            continue
        if isinstance(obj, dict):
            fallback = obj
            if "tool_calls" in obj or "text" in obj:
                found = obj
        idx = text.find("{", idx + 1)
    result = found if found is not None else fallback
    if result is None:
        raise ValueError("no JSON object in muse output")
    return result


def chat_completion(body):
    # Only muse-ember-1.1 is served, regardless of the requested model name.
    model = DEFAULT_MODEL
    tools = body.get("tools") or []
    prompt = build_prompt(body)
    raw = run_muse(prompt, model)
    est_prompt = max(1, len(prompt) // 4)
    est_completion = max(1, len(raw) // 4)

    message = {"role": "assistant", "content": raw}
    finish = "stop"
    if tools:
        allowed = {(t.get("function", t).get("name")) for t in tools}
        parsed = extract_json_object(raw)
        if not (parsed.get("tool_calls")):
            # Muse sometimes answers in prose instead of emitting a call.
            # One corrective re-prompt; keep whichever attempt emitted calls.
            retry_prompt = prompt + "\nYour previous reply emitted NO tool call. If the next step needs any action at all, this reply MUST contain a tool_calls entry for it. Emit the JSON object only.\n"
            try:
                retry_raw = run_muse(retry_prompt, model)
                retry_parsed = extract_json_object(retry_raw)
                if retry_parsed.get("tool_calls"):
                    parsed = retry_parsed
                    raw = retry_raw
            except Exception:
                pass
        text = parsed.get("text")
        tool_calls = []
        for i, tc in enumerate(parsed.get("tool_calls") or []):
            name = tc.get("name")
            if name not in allowed:
                raise ValueError(f"muse emitted unknown tool {name!r}")
            args = tc.get("arguments", {})
            if not isinstance(args, dict):
                args = {"value": args}
            tool_calls.append({
                "id": f"call_muse_{i}",
                "type": "function",
                "function": {"name": name, "arguments": json.dumps(args)},
            })
        message = {"role": "assistant", "content": text, "tool_calls": tool_calls}
        if tool_calls:
            finish = "tool_calls"
    return {
        "id": "chatcmpl-muse",
        "object": "chat.completion",
        "model": model,
        "choices": [{
            "index": 0,
            "message": message,
            "finish_reason": finish,
        }],
        "usage": {
            "prompt_tokens": est_prompt,
            "completion_tokens": est_completion,
            "total_tokens": est_prompt + est_completion,
        },
    }


class Handler(BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        sys.stderr.write("[muse-shim] %s\n" % (fmt % args))

    def _json(self, code, obj):
        data = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if self.path in ("/health", "/v1/health", "/"):
            self._json(200, {"ok": True, "provider": "muse-cli"})
        else:
            self._json(404, {"error": "not found"})

    def do_POST(self):
        if self.path.rstrip("/") != "/v1/chat/completions":
            self._json(404, {"error": "not found"})
            return
        length = int(self.headers.get("Content-Length") or 0)
        try:
            body = json.loads(self.rfile.read(length) or b"{}")
            result = chat_completion(body)
            self._json(200, result)
        except subprocess.TimeoutExpired:
            self._json(504, {"error": {"message": f"muse exec timed out after {TIMEOUT}s"}})
        except Exception as exc:  # surface as provider error so ARTEX failover can rotate
            self._json(502, {"error": {"message": str(exc)}})


def main():
    server = ThreadingHTTPServer((HOST, PORT), Handler)
    print(f"muse-shim listening on http://{HOST}:{PORT}/v1 (model default {DEFAULT_MODEL})", flush=True)
    server.serve_forever()


if __name__ == "__main__":
    main()
