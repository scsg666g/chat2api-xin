from collections import defaultdict, deque
import hashlib
from http.cookies import SimpleCookie, CookieError
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import logging
import os
from pathlib import Path
import secrets
import ssl
import threading
import time

from syncer import Client, Syncer, SyncError, read_json


ROOT = Path(__file__).resolve().parent
SESSION_SECONDS = 8 * 3600


class Sessions:
    def __init__(self):
        self.items = {}
        self.attempts = defaultdict(deque)
        self.lock = threading.Lock()

    def allow_login(self, ip):
        now = time.monotonic()
        with self.lock:
            for address, items in list(self.attempts.items()):
                while items and items[0] <= now - 60:
                    items.popleft()
                if not items:
                    del self.attempts[address]
            attempts = self.attempts[ip]
            if len(attempts) >= 8:
                return False
            attempts.append(now)
            return True

    def _prune(self, now):
        self.items = {key: exp for key, exp in self.items.items() if exp > now}

    @staticmethod
    def digest(token):
        return hashlib.sha256(token.encode()).digest()

    def create(self):
        token = secrets.token_urlsafe(32)
        now = time.monotonic()
        with self.lock:
            self._prune(now)
            self.items[self.digest(token)] = now + SESSION_SECONDS
        return token

    def valid(self, token):
        with self.lock:
            return bool(token and self.items.get(self.digest(token), 0) > time.monotonic())

    def delete(self, token):
        with self.lock:
            self.items.pop(self.digest(token), None)


class Server(ThreadingHTTPServer):
    request_queue_size = 32

    def get_request(self):
        socket, address = super().get_request()
        socket.settimeout(8)
        return self.tls.wrap_socket(socket, server_side=True, do_handshake_on_connect=False), address


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server_version = "lq-cpa"

    def log_message(self, *args):
        pass

    def send(self, status, data, content_type="application/json; charset=utf-8", cookie=None):
        if isinstance(data, dict):
            data = json.dumps(data, ensure_ascii=False).encode()
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(data)))
        self.send_header("Cache-Control", "no-store")
        self.send_header("X-Content-Type-Options", "nosniff")
        self.send_header("Referrer-Policy", "no-referrer")
        self.send_header("Content-Security-Policy",
                         "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
        if cookie is not None:
            self.send_header("Set-Cookie", cookie)
        self.end_headers()
        self.wfile.write(data)

    def session_cookie(self):
        cookies = SimpleCookie()
        try:
            cookies.load(self.headers.get("Cookie", ""))
        except CookieError:
            return ""
        session = cookies.get("lqcpa")
        return session.value if session else ""

    def require_admin(self):
        if self.server.sessions.valid(self.session_cookie()):
            return True
        self.send(401, {"error": "请使用 ChatGPT2API 管理员密钥登录"})
        return False

    def do_GET(self):
        assets = {"/": ("index.html", "text/html"), "/app.js": ("app.js", "text/javascript"), "/style.css": ("style.css", "text/css")}
        if self.path in assets:
            name, kind = assets[self.path]
            self.send(200, (ROOT / name).read_bytes(), kind + "; charset=utf-8")
        elif self.path == "/health":
            self.send(200, {"ok": True})
        elif self.path == "/api/status":
            if self.require_admin():
                self.send(200, self.server.syncer.status())
        else:
            self.send(404, {"error": "页面不存在"})

    def read_payload(self):
        origin = self.headers.get("Origin")
        if origin and origin != "https://" + self.headers.get("Host", ""):
            raise SyncError("跨站请求被拒绝")
        if self.headers.get_content_type() != "application/json":
            raise SyncError("请求体须为 JSON")
        try:
            size = int(self.headers.get("Content-Length", "0"))
            if not 0 < size <= 8192:
                raise ValueError
            data = json.loads(self.rfile.read(size))
            if not isinstance(data, dict):
                raise ValueError
            return data
        except (ValueError, UnicodeError, OSError):
            raise SyncError("请求数据格式不正确") from None

    def do_POST(self):
        try:
            body = self.read_payload()
        except SyncError as exc:
            self.close_connection = True
            self.send(400, {"error": str(exc)})
            return
        if self.path == "/api/login":
            self.login(body)
            return
        if not self.require_admin():
            return
        if self.path == "/api/settings":
            try:
                self.server.syncer.settings(body.get("interval"))
            except SyncError as exc:
                self.send(400, {"error": str(exc)})
                return
            except OSError:
                self.send(500, {"error": "无法保存同步间隔"})
                return
            self.send(200, self.server.syncer.status())
        elif self.path in {"/api/compare", "/api/sync"}:
            mode = "compare" if self.path.endswith("/compare") else "manual"
            if self.server.syncer.request(mode):
                self.send(202, self.server.syncer.status())
            else:
                self.send(409, {"error": "已有同步或对比在运行"})
        elif self.path == "/api/logout":
            self.server.sessions.delete(self.session_cookie())
            self.send(200, {"ok": True}, cookie="lqcpa=; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age=0")
        else:
            self.send(404, {"error": "接口不存在"})

    def login(self, body):
        sessions = self.server.sessions
        if not sessions.allow_login(self.client_address[0]):
            self.send(429, {"error": "登录尝试过多，请稍后再试"})
            return
        password = body.get("password")
        if not isinstance(password, str) or not password or len(password) > 512 or not password.isascii() or any(ord(c) < 33 for c in password):
            self.send(401, {"error": "管理员密钥无效"})
            return
        try:
            ok = self.server.client.login(password)
        except SyncError as exc:
            if not str(exc).endswith(("HTTP 401", "HTTP 403")):
                self.send(502, {"error": "8001 管理员验证暂时不可用"})
                return
            ok = False
        if not ok:
            self.send(401, {"error": "管理员密钥无效"})
            return
        sessions.delete(self.session_cookie())
        token = sessions.create()
        self.send(200, {"ok": True}, cookie=f"lqcpa={token}; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age={SESSION_SECONDS}")


def main():
    logging.basicConfig(level=logging.INFO)
    config = Path(os.environ["CREDENTIALS_DIRECTORY"])
    state = Path(os.environ["STATE_DIRECTORY"])
    client = Client()
    syncer = Syncer(read_json(config / "login.json", {}), state / "state.json", client)
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.minimum_version = ssl.TLSVersion.TLSv1_2
    tls.load_cert_chain(ROOT / "server.crt", config / "server.key")
    with Server(("0.0.0.0", 8002), Handler) as server:
        server.client, server.syncer, server.sessions, server.tls = client, syncer, Sessions(), tls
        threading.Thread(target=syncer.run, kwargs={"initial_compare": True}, daemon=True).start()
        logging.info("lq-cpa listening on HTTPS port 8002")
        server.serve_forever()


if __name__ == "__main__":
    main()
