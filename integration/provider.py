#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
"""Disposable loopback OAuth provider for the GM Ledger M1 harness."""

import html
import json
import re
import secrets
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qsl, urlencode, urlsplit

CLIENT_ID = "gm-ledger"
REDIRECT_PATH = "/auth/callback"
ACCOUNTS = {
    "operator": ("fixture-operator", "Fixture Operator"),
    "outsider": ("fixture-outsider", "Fixture Outsider"),
}
PENDING_TTL = 600
CODE_TTL = 300
TOKEN_TTL = 3600
MAX_STORE = 256
MAX_FORM_BYTES = 8192
MAX_FORM_FIELDS = 16
MAX_FIELD = 1024
MAX_STATE = 512
PORT_RE = re.compile(r"[1-9][0-9]{0,4}")
ORIGIN_RE = re.compile(r"http://127\.0\.0\.1:([1-9][0-9]{0,4})")


def parse_pairs(text):
    try:
        pairs = parse_qsl(text, keep_blank_values=True, max_num_fields=MAX_FORM_FIELDS)
    except ValueError:
        return None
    if any(len(k) > MAX_FIELD or len(v) > MAX_FIELD for k, v in pairs):
        return None
    return pairs


def single(pairs, name, required=True):
    values = [v for k, v in pairs if k == name]
    if len(values) > 1 or (required and not values):
        raise ValueError
    return values[0] if values else None


def valid_state(state):
    return (
        bool(state)
        and len(state) <= MAX_STATE
        and all(ord(ch) >= 0x20 and ord(ch) != 0x7F for ch in state)
    )


def validate_authorization(pairs, expected_redirect, require_client=True):
    response_type = single(pairs, "response_type", required=require_client)
    client_id = single(pairs, "client_id", required=require_client)
    redirect_uri = single(pairs, "redirect_uri")
    state = single(pairs, "state")
    if response_type is not None and response_type != "code":
        raise ValueError
    if client_id is not None and client_id != CLIENT_ID:
        raise ValueError
    if redirect_uri != expected_redirect or not valid_state(state):
        raise ValueError
    return redirect_uri, state


def remember(store, key, ttl, value):
    now = time.monotonic()
    for old in [k for k, (expires, _) in store.items() if expires <= now]:
        del store[old]
    if key not in store:
        while len(store) >= MAX_STORE:
            del store[next(iter(store))]
    store[key] = (now + ttl, value)


def parse_origin(raw):
    match = ORIGIN_RE.fullmatch(raw)
    if match is None or not 1 <= int(match.group(1)) <= 65535:
        raise ValueError
    return raw


def parse_port(raw):
    if PORT_RE.fullmatch(raw) is None:
        raise ValueError
    port = int(raw)
    if not 1 <= port <= 65535:
        raise ValueError
    return port


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.0"
    timeout = 15

    def log_message(self, format, *args):
        pass

    def _send(self, status, body=b"", content_type="text/plain; charset=utf-8", headers=()):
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
        body = json.dumps(payload, separators=(",", ":")).encode("utf-8")
        self._send(status, body, "application/json", headers)

    def _text(self, status, message, headers=()):
        self._send(status, (message + "\n").encode("utf-8"), "text/plain; charset=utf-8", headers)

    def _html(self, status, page):
        self._send(
            status,
            page.encode("utf-8"),
            "text/html; charset=utf-8",
            (
                (
                    "Content-Security-Policy",
                    f"default-src 'none'; form-action 'self' {self.server.redirect_origin}; frame-ancestors 'none'",
                ),
            ),
        )

    def _path(self):
        try:
            return urlsplit(self.path)
        except ValueError:
            return None

    def _read_form(self):
        lengths = self.headers.get_all("Content-Length") or []
        if (
            self.headers.get("Transfer-Encoding")
            or len(lengths) != 1
            or re.fullmatch(r"[0-9]{1,10}", lengths[0]) is None
        ):
            self._text(400, "invalid_request")
            return None
        length = int(lengths[0])
        if length > MAX_FORM_BYTES:
            self._json(413, {"error": "request_too_large"})
            return None
        if self.headers.get_content_type() != "application/x-www-form-urlencoded":
            self._text(400, "invalid_request")
            return None
        body = self.rfile.read(length)
        if len(body) != length:
            self._text(400, "invalid_request")
            return None
        try:
            text = body.decode("utf-8")
        except UnicodeDecodeError:
            self._text(400, "invalid_request")
            return None
        pairs = parse_pairs(text)
        if pairs is None:
            self._text(400, "invalid_request")
            return None
        return pairs

    def do_GET(self):
        parts = self._path()
        if parts is None:
            self._json(400, {"error": "invalid_request"})
            return
        if parts.path == "/health":
            self._json(200, {"status": "ok"})
        elif parts.path == "/authorize":
            self._authorize_get(parts.query)
        elif parts.path == "/userinfo":
            self._userinfo()
        elif parts.path == "/token":
            self._text(405, "method_not_allowed", (("Allow", "POST"),))
        else:
            self._text(404, "not_found")

    def do_POST(self):
        parts = self._path()
        if parts is None:
            self._json(400, {"error": "invalid_request"})
            return
        if parts.path == "/authorize":
            self._authorize_post(parts.query)
        elif parts.path == "/token":
            self._token()
        elif parts.path in ("/health", "/userinfo"):
            self._text(405, "method_not_allowed", (("Allow", "GET"),))
        else:
            self._text(404, "not_found")

    def _authorize_get(self, query):
        pairs = parse_pairs(query)
        if pairs is None:
            self._text(400, "invalid_request")
            return
        try:
            redirect_uri, state = validate_authorization(pairs, self.server.redirect_uri)
        except ValueError:
            self._text(400, "invalid_request")
            return
        request_id = secrets.token_urlsafe(24)
        with self.server.lock:
            remember(self.server.pending, request_id, PENDING_TTL, (redirect_uri, state))
        escaped = html.escape(request_id, quote=True)
        page = (
            "<!doctype html>\n"
            "<html lang=\"en\">\n"
            "<meta charset=\"utf-8\">\n"
            "<title>Fake OAuth provider</title>\n"
            "<form method=\"post\" action=\"/authorize\">\n"
            f"<input type=\"hidden\" name=\"request_id\" value=\"{escaped}\">\n"
            "<button type=\"submit\" name=\"choice\" value=\"operator\">Continue as operator</button>\n"
            "<button type=\"submit\" name=\"choice\" value=\"outsider\">Continue as outsider</button>\n"
            "</form>\n"
            "</html>\n"
        )
        self._html(200, page)

    def _authorize_post(self, query):
        pairs = self._read_form()
        if pairs is None:
            return
        try:
            choice = single(pairs, "choice", required=False)
            account = single(pairs, "account", required=False)
            if choice is None:
                choice = account
            elif account is not None and account != choice:
                raise ValueError
            if choice not in ACCOUNTS:
                raise ValueError

            request_id = single(pairs, "request_id", required=False)
            if request_id is not None:
                if not request_id or len(request_id) > 256:
                    raise ValueError
                with self.server.lock:
                    pending = self.server.pending.pop(request_id, None)
                if pending is None or pending[0] <= time.monotonic():
                    raise ValueError
                redirect_uri, state = pending[1]
            elif any(
                k in {"response_type", "client_id", "redirect_uri", "state"}
                for k, _ in pairs
            ):
                redirect_uri, state = validate_authorization(
                    pairs, self.server.redirect_uri, require_client=False
                )
            else:
                query_pairs = parse_pairs(query)
                if query_pairs is None:
                    raise ValueError
                redirect_uri, state = validate_authorization(
                    query_pairs, self.server.redirect_uri
                )
        except ValueError:
            self._text(400, "invalid_request")
            return

        code = secrets.token_urlsafe(32)
        with self.server.lock:
            remember(self.server.codes, code, CODE_TTL, (redirect_uri, choice))
        location = redirect_uri + "?" + urlencode({"code": code, "state": state})
        self._send(302, b"", headers=(("Location", location),))

    def _token(self):
        pairs = self._read_form()
        if pairs is None:
            return
        try:
            grant_type = single(pairs, "grant_type")
            client_id = single(pairs, "client_id")
            redirect_uri = single(pairs, "redirect_uri")
            code = single(pairs, "code")
            if (
                grant_type != "authorization_code"
                or client_id != CLIENT_ID
                or redirect_uri != self.server.redirect_uri
                or not code
                or len(code) > MAX_FIELD
            ):
                raise ValueError
        except ValueError:
            self._json(400, {"error": "invalid_request"})
            return

        with self.server.lock:
            entry = self.server.codes.pop(code, None)
        if entry is None or entry[0] <= time.monotonic() or entry[1][0] != redirect_uri:
            self._json(400, {"error": "invalid_grant"})
            return

        token = secrets.token_urlsafe(32)
        with self.server.lock:
            remember(self.server.tokens, token, TOKEN_TTL, entry[1][1])
        self._json(200, {"access_token": token})

    def _userinfo(self):
        headers = self.headers.get_all("Authorization") or []
        if len(headers) != 1:
            self._unauthorized()
            return
        parts = headers[0].strip().split(None, 1)
        if len(parts) != 2 or parts[0].lower() != "bearer":
            self._unauthorized()
            return
        token = parts[1].strip()
        if not token or len(token) > MAX_FIELD or any(ch.isspace() for ch in token):
            self._unauthorized()
            return
        now = time.monotonic()
        with self.server.lock:
            entry = self.server.tokens.get(token)
            if entry is not None and entry[0] <= now:
                del self.server.tokens[token]
                entry = None
        if entry is None:
            self._unauthorized()
            return
        account_id, name = ACCOUNTS[entry[1]]
        self._json(200, {"id": account_id, "name": name})

    def _unauthorized(self):
        self._json(401, {"error": "invalid_token"}, (("WWW-Authenticate", "Bearer"),))


class ProviderServer(ThreadingHTTPServer):
    def __init__(self, address, redirect_origin):
        super().__init__(address, Handler)
        self.redirect_origin = redirect_origin
        self.redirect_uri = redirect_origin + REDIRECT_PATH
        self.lock = threading.Lock()
        self.pending = {}
        self.codes = {}
        self.tokens = {}

    def handle_error(self, request, client_address):
        pass


def main(argv):
    if len(argv) != 3:
        sys.stderr.write("usage: provider.py SERVER_ORIGIN LISTEN_PORT\n")
        return 2
    try:
        origin = parse_origin(argv[1])
        port = parse_port(argv[2])
    except ValueError:
        sys.stderr.write("usage: provider.py SERVER_ORIGIN LISTEN_PORT\n")
        return 2
    try:
        server = ProviderServer(("127.0.0.1", port), origin)
    except OSError:
        sys.stderr.write("provider: cannot bind 127.0.0.1:" + str(port) + "\n")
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
