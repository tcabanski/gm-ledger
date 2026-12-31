#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
"""Disposable loopback fake Chat Completions provider for M3 acceptance."""

import json
import os
import re
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit

MAX_BODY = 16 << 20
PORT_RE = re.compile(r"[1-9][0-9]{0,4}")
DEFAULT_DELAY_SECONDS = 33.0
GATE_TIMEOUT_SECONDS = 90.0

CLEAN_REVIEW = {"verdict": "clean", "findings": []}
CLEAN_VERIFICATION = {
    "drop": [],
    "replace": [],
    "add": [],
    "recap_add": [],
    "recap_remove": [],
    "memory": [],
}
FULL_DRAFT = "The lantern burned blue.\n\nThe iron door opened."
FULL_REVISED = "The lantern burns blue.\n\nThe iron door opened."
FULL_REWRITE = {
    "edits": [
        {
            "before": "The lantern burned blue.",
            "after": "The lantern burns blue.",
        }
    ]
}
MULTIPART_FACTS = (
    "The brass bell rings at dusk.",
    "A hidden staircase opens.",
)
MULTIPART_FULL = "\n\n".join(MULTIPART_FACTS)
LIMERICKS = (
    "A lantern burned blue in the hall\n"
    "An iron door stood sturdy and tall\n"
    "The player walked through\n"
    "To find something new\n"
    "And the blue lantern light covered all",
    "The lantern burned brighter at noon\n"
    "The door opened up very soon\n"
    "One step brought a test\n"
    "Which raised up the rest\n"
    "And the party all laughed at the boon",
    "A lantern once lit up the way\n"
    "An iron door opened that day\n"
    "A choice made in jest\n"
    "Brought more than a test\n"
    "And the blue light invited them stay",
)


def compact(value):
    return json.dumps(value, separators=(",", ":"), ensure_ascii=True)


def truthy_setting(value):
    return value.strip().lower() in ("1", "true", "yes", "on")


def falsey_setting(value):
    return not value.strip() or value.strip().lower() in ("0", "false", "no", "off")


def delay_first_analyst():
    raw = os.environ.get("MODEL_TEST_DELAY", "").strip()
    if falsey_setting(raw):
        return 0.0
    try:
        seconds = float(raw)
    except ValueError:
        return 0.0
    return min(seconds, 300.0) if seconds > 0 else 0.0


def release_gate_settings():
    path = os.environ.get("MODEL_TEST_RELEASE_FILE", "").strip()
    if not path or "\x00" in path:
        return None
    return path


class State:
    def __init__(self, log_path):
        self.log_path = log_path
        self.delay = delay_first_analyst()
        self.delay_lock = threading.Lock()
        self.delay_done = False
        self.release_path = release_gate_settings()
        self.release_lock = threading.Lock()
        self.release_done = False
        self.release_ok = False
        self.log_lock = threading.Lock()
        self.request_log_path = os.environ.get("MODEL_TEST_REQUEST_LOG", "").strip()
        if "\x00" in self.request_log_path:
            self.request_log_path = ""

    def _append_log(self, path, line):
        with self.log_lock:
            if path == "-":
                sys.stdout.write(line)
                sys.stdout.flush()
                return
            try:
                fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o600)
                with os.fdopen(fd, "a", encoding="utf-8") as handle:
                    handle.write(line)
            except OSError:
                pass

    def log_request(self, version, user):
        if not self.request_log_path or not version.startswith("whole-analysis"):
            return
        data = load_object(user) or {}
        turns = []
        dialogue = data.get("dialogue")
        if isinstance(dialogue, list):
            for turn in dialogue:
                if not isinstance(turn, dict):
                    continue
                cue, speaker, text = turn.get("cue"), turn.get("speaker"), turn.get("text")
                if (
                    isinstance(cue, int)
                    and not isinstance(cue, bool)
                    and isinstance(speaker, str)
                    and isinstance(text, str)
                ):
                    turns.append({"cue": cue, "speaker": speaker[:256], "text": text[:4096]})
        record = {"version": str(version)[:512], "dialogue": turns}
        self._append_log(self.request_log_path, compact(record) + "\n")

    def log_call(self, version, model, effort, temperature):
        safe_temperature = None
        if isinstance(temperature, (int, float)) and not isinstance(temperature, bool):
            safe_temperature = temperature
        record = {
            "version": str(version)[:512],
            "model": str(model)[:256],
            "effort": str(effort)[:128],
            "temperature": safe_temperature,
        }
        self._append_log(self.log_path, compact(record) + "\n")

    def maybe_delay(self, version):
        if self.delay <= 0 or not version.startswith("whole-analysis"):
            return
        with self.delay_lock:
            if self.delay_done:
                return
            self.delay_done = True
        time.sleep(self.delay)

    def maybe_gate(self, version):
        if not self.release_path or not version.startswith("compressor"):
            return True
        with self.release_lock:
            if self.release_done:
                return self.release_ok
            self.release_done = True
        deadline = time.monotonic() + GATE_TIMEOUT_SECONDS
        while True:
            try:
                if os.path.exists(self.release_path):
                    with self.release_lock:
                        self.release_ok = True
                    return True
            except OSError:
                pass
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                return False
            time.sleep(min(0.05, remaining))


def load_object(text):
    try:
        value = json.loads(text)
    except (TypeError, ValueError):
        return None
    return value if isinstance(value, dict) else None


def analysis_content(user, multipart=False):
    data = load_object(user) or {}
    dialogue = data.get("dialogue")
    cues = []
    needed = 3 if multipart else 2
    if isinstance(dialogue, list):
        for turn in dialogue:
            if not isinstance(turn, dict):
                continue
            cue = turn.get("cue")
            if isinstance(cue, int) and not isinstance(cue, bool) and cue > 0:
                cues.append(cue)
            if len(cues) == needed:
                break
    while len(cues) < needed:
        cues.append(len(cues) + 1)
    if multipart:
        facts = [
            {"fact": MULTIPART_FACTS[0], "citations": [{"cue": cues[0]}]},
            {"fact": MULTIPART_FACTS[1], "citations": [{"cue": cues[2]}]},
        ]
    else:
        facts = [
            {
                "fact": "The lantern burns blue.",
                "citations": [{"cue": cues[0]}],
            },
            {
                "fact": "The player opens the iron door.",
                "citations": [{"cue": cues[1]}],
            },
        ]
    result = {
        "facts": facts,
        "recap": [],
        "queries": [],
        "memory": [],
    }
    return compact(result)


def outline_content(user):
    data = load_object(user) or {}
    facts = data.get("verified_facts")
    beats = []
    if isinstance(facts, list):
        for fact in facts:
            if not isinstance(fact, dict):
                continue
            citations = fact.get("citations")
            if not isinstance(citations, list) or not citations:
                continue
            citation = citations[0]
            if not isinstance(citation, dict) or not isinstance(citation.get("id"), str):
                continue
            beat = fact.get("fact")
            if not isinstance(beat, str) or not beat.strip():
                continue
            beats.append(
                {
                    "beat": beat,
                    "citations": [{"id": citation["id"]}],
                }
            )
    result = {
        "version": "outline-v2",
        "beats": beats,
        "uncertainty": [],
        "stopping_point": "Verified play stops at the final cited point.",
    }
    return compact(result)


def review_cue(data):
    payload = data.get("input")
    if not isinstance(payload, dict):
        return 1
    for key in ("dialogue", "source_cues"):
        rows = payload.get(key)
        if not isinstance(rows, list):
            continue
        for row in rows:
            if not isinstance(row, dict) or row.get("recap"):
                continue
            cue = row.get("cue", row.get("number"))
            if isinstance(cue, int) and not isinstance(cue, bool) and cue > 0:
                return cue
    return 1


def writer_content(user, multipart=False):
    data = load_object(user)
    if data is None:
        return None
    kind = data.get("kind")
    style = data.get("style")
    previous = data.get("previous")
    if not isinstance(previous, str):
        previous = ""
    if kind == "full" and previous:
        if previous == FULL_DRAFT or previous.count("The lantern burned blue.") == 1:
            return compact(FULL_REWRITE)
        return compact({"edits": []})
    if kind == "full":
        return MULTIPART_FULL if multipart else FULL_DRAFT
    if (kind == "variant" and style == "snarky") or kind == "snarky":
        return "The lantern burned blue, and then the iron door opened."
    if (kind == "variant" and style == "dramatic") or kind == "dramatic":
        return "A blue lantern burned in the dark. Then the iron door opened."
    if kind in ("cumulative", "campaign so far"):
        return "The lantern burned blue and the iron door opened."
    if kind == "teaser":
        return "Beyond the Iron Door\n\nA blue lantern burns while the iron door waits."
    return None


def review_content(user):
    data = load_object(user) or {}
    payload = data.get("input")
    candidate = data.get("candidate")
    if (
        isinstance(payload, dict)
        and payload.get("kind") == "full"
        and candidate == FULL_DRAFT
    ):
        return compact(
            {
                "verdict": "major",
                "findings": [
                    {
                        "severity": "major",
                        "code": "fact",
                        "description": "State that the lantern burns blue, matching the recorded event.",
                        "verified": True,
                        "citations": [{"cue": review_cue(data)}],
                    }
                ],
            }
        )
    return compact(CLEAN_REVIEW)


def limerick_content(system, user):
    if "reversal" in system:
        return LIMERICKS[0]
    if "escalation" in system:
        return LIMERICKS[1]
    return LIMERICKS[2]


def response_content(version, system, user, multipart=False):
    if version.startswith("whole-analysis"):
        return analysis_content(user, multipart)
    if version.startswith("whole-verifier"):
        return compact(CLEAN_VERIFICATION)
    if version.startswith("outline-review"):
        return compact(CLEAN_REVIEW)
    if version.startswith("outline"):
        return outline_content(user)
    if version.startswith("limerick-candidate"):
        return limerick_content(system, user)
    if version.startswith("limerick-selection"):
        return compact({"winner": 1})
    if version.startswith("compressor"):
        return compact({"edits": []})
    if version.startswith("writer"):
        return writer_content(user, multipart)
    if version.startswith("review"):
        return review_content(user)
    return None


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.0"
    timeout = 60

    def log_message(self, format, *args):
        pass

    def _send(self, status, body, content_type="application/json", headers=()):
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.send_header("X-Content-Type-Options", "nosniff")
        for name, value in headers:
            self.send_header(name, value)
        self.end_headers()
        if body:
            try:
                self.wfile.write(body)
            except (BrokenPipeError, ConnectionResetError):
                pass

    def _json(self, status, payload, headers=()):
        self._send(status, compact(payload).encode("utf-8"), headers=headers)

    def _error(self, status, message, headers=()):
        self._json(status, {"error": message}, headers=headers)

    def _path(self):
        try:
            return urlsplit(self.path)
        except ValueError:
            return None

    def _read_json(self):
        lengths = self.headers.get_all("Content-Length") or []
        if (
            self.headers.get("Transfer-Encoding")
            or len(lengths) != 1
            or re.fullmatch(r"[0-9]{1,10}", lengths[0]) is None
        ):
            self._error(400, "invalid_request")
            return None
        length = int(lengths[0])
        if length > MAX_BODY:
            self._error(413, "request_too_large")
            return None
        body = self.rfile.read(length)
        if len(body) != length:
            self._error(400, "invalid_request")
            return None
        try:
            data = json.loads(body.decode("utf-8"))
        except (UnicodeDecodeError, ValueError):
            self._error(400, "invalid_request")
            return None
        if not isinstance(data, dict):
            self._error(400, "invalid_request")
            return None
        return data

    def do_GET(self):
        parts = self._path()
        if parts is None:
            self._error(400, "invalid_request")
            return
        if parts.path == "/health":
            self._json(200, {"status": "ok"})
        elif parts.path.endswith("/chat/completions") or parts.path == "/chat/completions":
            self._error(405, "method_not_allowed", (("Allow", "POST"),))
        else:
            self._error(404, "not_found")

    def do_HEAD(self):
        parts = self._path()
        if parts is None:
            self._send(400, b"", "application/json")
        elif parts.path == "/health":
            self._send(200, b"", "application/json")
        else:
            self._send(404, b"", "application/json")

    def do_POST(self):
        parts = self._path()
        if parts is None:
            self._error(400, "invalid_request")
            return
        if not (parts.path == "/chat/completions" or parts.path.endswith("/chat/completions")):
            if parts.path == "/health":
                self._error(405, "method_not_allowed", (("Allow", "GET"),))
            else:
                self._error(404, "not_found")
            return
        req = self._read_json()
        if req is None:
            return
        messages = req.get("messages")
        if not isinstance(messages, list) or len(messages) != 2:
            self._error(400, "invalid_request")
            return
        system = messages[0].get("content") if isinstance(messages[0], dict) else None
        user = messages[1].get("content") if isinstance(messages[1], dict) else None
        if not isinstance(system, str) or not isinstance(user, str):
            self._error(400, "invalid_request")
            return
        version = system.split("\n", 1)[0]
        model = req.get("model") if isinstance(req.get("model"), str) else ""
        effort = req.get("reasoning_effort")
        if not isinstance(effort, str):
            effort = req.get("effort") if isinstance(req.get("effort"), str) else ""
        self.server.state.log_call(version, model, effort, req.get("temperature"))
        self.server.state.log_request(version, user)
        self.server.state.maybe_delay(version)
        if not self.server.state.maybe_gate(version):
            self._error(503, "gate_timeout")
            return
        content = response_content(version, system, user, bool(self.server.state.request_log_path))
        if content is None:
            self._error(500, "unexpected_request")
            return
        payload = {
            "id": "test-receipt",
            "choices": [
                {
                    "message": {"content": content},
                    "finish_reason": "stop",
                }
            ],
            "usage": {
                "prompt_tokens": 50,
                "completion_tokens": 30,
                "total_tokens": 80,
            },
        }
        self._json(200, payload)


class ProviderServer(ThreadingHTTPServer):
    daemon_threads = True
    allow_reuse_address = True

    def __init__(self, address, log_path):
        super().__init__(address, Handler)
        self.state = State(log_path)

    def handle_error(self, request, client_address):
        pass


def parse_port(raw):
    if PORT_RE.fullmatch(raw) is None:
        raise ValueError
    port = int(raw)
    if not 1 <= port <= 65535:
        raise ValueError
    return port


def main(argv):
    if len(argv) != 3:
        sys.stderr.write("usage: model-provider.py PORT LOG\n")
        return 2
    try:
        port = parse_port(argv[1])
    except ValueError:
        sys.stderr.write("usage: model-provider.py PORT LOG\n")
        return 2
    log_path = argv[2]
    if not log_path or "\x00" in log_path:
        sys.stderr.write("usage: model-provider.py PORT LOG\n")
        return 2
    try:
        server = ProviderServer(("127.0.0.1", port), log_path)
    except OSError:
        sys.stderr.write("model-provider: cannot bind 127.0.0.1:" + str(port) + "\n")
        return 1
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
