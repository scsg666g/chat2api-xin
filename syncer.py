import base64
from collections import Counter
from datetime import datetime, timezone
import hashlib
import json
import logging
import os
from pathlib import Path
import re
import tempfile
import threading
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode, urlsplit
from urllib.request import HTTPRedirectHandler, ProxyHandler, Request, build_opener


TARGET = "http://127.0.0.1:8001"
RECHECK_SECONDS = 3600
MAX_DOWNLOADS_PER_RUN = 100
MAX_INTERVAL = 31_536_000
EMAIL = re.compile(r"^[^\s@]+@[^\s@]+$")
log = logging.getLogger("lq-cpa")


class SyncError(Exception):
    pass


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class Client:
    def __init__(self):
        self.opener = build_opener(ProxyHandler({}), NoRedirect())

    def call(self, base, key, path, stage, payload=None, timeout=15):
        headers = {"Authorization": "Bearer " + key, "Accept": "application/json"}
        body = None
        if payload is not None:
            headers["Content-Type"] = "application/json"
            body = json.dumps(payload).encode()
        request = Request(base + path, data=body, headers=headers)
        try:
            with self.opener.open(request, timeout=timeout) as result:
                raw = result.read(16 * 1024 * 1024 + 1)
            if len(raw) > 16 * 1024 * 1024:
                raise SyncError(f"{stage}返回的数据过大")
            return json.loads(raw)
        except HTTPError as exc:
            code = exc.code
            exc.close()
            raise SyncError(f"{stage}返回 HTTP {code}") from None
        except (URLError, TimeoutError, OSError):
            raise SyncError(f"{stage}连接失败或超时") from None
        except (ValueError, UnicodeError):
            raise SyncError(f"{stage}返回了无效数据") from None

    def login(self, password):
        data = self.call(TARGET, password, "/auth/login", "管理员验证", {})
        return isinstance(data, dict) and data.get("ok") is True and data.get("role") == "admin"

    def accounts(self, key):
        accounts = {}
        for page in range(1, 201):
            data = self.call(TARGET, key, f"/api/accounts?page_size=100&page={page}", "读取 8001 号池")
            if not isinstance(data, dict) or not isinstance(data.get("items"), list):
                raise SyncError("8001 号池返回了无效列表")
            items = data["items"]
            for item in items:
                email = email_of(item.get("email"))
                if email:
                    accounts[email] = item
            if len(items) < 100 or (isinstance(data.get("total"), int) and page * 100 >= data["total"]):
                return accounts
        raise SyncError("8001 号池超过单次可读取的数量")


def email_of(value):
    if not isinstance(value, str):
        return ""
    value = value.strip().casefold()
    return value if EMAIL.fullmatch(value) else ""


def token_claims(token):
    if not isinstance(token, str) or len(token) > 32768:
        return {}
    try:
        _, middle, _ = token.split(".")
        claims = json.loads(base64.urlsafe_b64decode(middle + "=" * (-len(middle) % 4)))
        return claims if isinstance(claims, dict) else {}
    except (ValueError, UnicodeError):
        return {}


def token_email(claims):
    profile = claims.get("https://api.openai.com/profile")
    return email_of(profile.get("email")) if isinstance(profile, dict) else ""


def stamp():
    return datetime.now(timezone.utc).isoformat(timespec="seconds")


def read_json(path, default):
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return default


def write_state(path, value):
    with tempfile.NamedTemporaryFile("w", encoding="utf-8", dir=path.parent, delete=False) as file:
        temp = Path(file.name)
        try:
            json.dump(value, file, ensure_ascii=False)
            file.flush()
            os.fsync(file.fileno())
            file.close()
            os.replace(temp, path)
        finally:
            temp.unlink(missing_ok=True)


def difference(entries, accounts):
    emails = {email for _, _, email, _ in entries if email}
    matches = emails & accounts.keys()
    labels = Counter(accounts[email].get("status", "") for email in matches)
    return {
        "files": len(entries),
        "matched": len(matches),
        "missing": len(emails - accounts.keys()),
        "unknown": sum(not email for _, _, email, _ in entries),
        "normal": labels["正常"],
        "limited": labels["限流"],
        "abnormal": labels["异常"],
        "target_total": len(accounts),
    }


class Syncer:
    def __init__(self, credentials, state_path, client):
        self.key = credentials["admin_key"]
        self.sources = credentials["sources"]
        for source in self.sources:
            parsed = urlsplit(source["url"])
            if parsed.scheme not in {"http", "https"} or not parsed.hostname or parsed.username or parsed.query or parsed.fragment:
                raise ValueError("Invalid CPA source URL")
        self.path = state_path
        self.client = client
        self.condition = threading.Condition()
        saved = read_json(state_path, {})
        if not isinstance(saved, dict):
            raise ValueError("Invalid state file")
        self.interval = saved.get("interval", 0)
        self.last = saved.get("last")
        self.checkpoints = saved.get("checkpoints", {})
        self.pending = None
        self.running = False
        self.next_run = time.monotonic() + self.interval

    def save(self, interval, last, checkpoints):
        write_state(self.path, {"interval": interval, "last": last, "checkpoints": checkpoints})

    def settings(self, interval):
        if type(interval) is not int or not 0 <= interval <= MAX_INTERVAL:
            raise SyncError("间隔须为 0 至 31536000 秒的整数")
        with self.condition:
            self.save(interval, self.last, self.checkpoints)
            self.interval = interval
            self.next_run = time.monotonic() + interval
            self.condition.notify()

    def status(self):
        with self.condition:
            return {"interval": self.interval, "last": self.last, "running": self.running or self.pending is not None,
                    "next_seconds": max(0, int(self.next_run - time.monotonic() + .999)) if self.interval and not self.running else None,
                    "sources": len(self.sources)}

    def request(self, mode):
        with self.condition:
            if self.running or self.pending:
                return False
            self.pending = mode
            self.condition.notify()
            return True

    def run(self, initial_compare=False):
        if initial_compare and self.last is None:
            self.request("compare")
        while True:
            with self.condition:
                while self.pending is None:
                    wait = self.next_run - time.monotonic() if self.interval else None
                    if wait is not None and wait <= 0:
                        self.pending = "auto"
                        break
                    self.condition.wait(wait)
                mode, self.pending, self.running = self.pending, None, True
                checkpoints = self.checkpoints.copy()
            try:
                result = self.sync(mode, checkpoints)
            except Exception:
                log.error("Unexpected sync exception")
                result = {"mode": mode, "at": stamp(), "errors": ["同步过程中发生内部错误"]}
            with self.condition:
                try:
                    self.save(self.interval, result, checkpoints)
                except OSError:
                    log.error("Unable to persist sync state")
                    result["errors"].append("同步结果未能写入磁盘")
                self.last, self.checkpoints = result, checkpoints
                self.running = False
                if mode != "compare":
                    self.next_run = time.monotonic() + self.interval

    def source_entries(self, errors):
        result = []
        failed_sources = 0
        for source in self.sources:
            try:
                data = self.client.call(source["url"], source["key"], "/v0/management/auth-files", "CPA 列表")
                if not isinstance(data, dict) or not isinstance(data.get("files"), list):
                    raise SyncError("CPA 返回了无效的文件列表")
            except SyncError as exc:
                errors.append(f"{source['label']}：{exc}")
                failed_sources += 1
                continue
            seen = set()
            for item in data["files"]:
                if not isinstance(item, dict) or item.get("disabled") is True:
                    continue
                name = item.get("name")
                if not isinstance(name, str) or not name or name in seen:
                    continue
                seen.add(name)
                email = email_of(item.get("email")) or email_of(item.get("account"))
                metadata = [item.get(k) for k in ("modtime", "updated_at", "modified_at", "mtime", "etag", "size")]
                revision = hashlib.sha256(json.dumps(metadata).encode()).hexdigest() if any(metadata[:-1]) else ""
                result.append((source, name, email, revision))
        return result, failed_sources

    @staticmethod
    def file_key(source, name):
        return hashlib.sha256((source["id"] + "\0" + name).encode()).hexdigest()

    def sync(self, mode, checkpoints):
        result = {"mode": mode, "at": stamp(), "errors": [], "added": 0, "updated": 0, "failed": 0, "unchanged": 0, "deferred": 0, "protected": 0}
        errors = result["errors"]
        try:
            accounts = self.client.accounts(self.key)
        except SyncError as exc:
            errors.append(str(exc))
            return result
        entries, failed_sources = self.source_entries(errors)
        result["source_errors"] = failed_sources
        entries = [(source, name, email or checkpoints.get(self.file_key(source, name), {}).get("email", ""), revision)
                   for source, name, email, revision in entries]
        result["comparison"] = difference(entries, accounts)
        if mode == "compare" or not self.sources:
            return result

        # Missing accounts and explicitly changed files get priority over periodic rechecks.
        entries.sort(key=lambda entry: bool(entry[2] and entry[2] in accounts))
        downloads = 0
        for source, name, hint, revision in entries:
            key = self.file_key(source, name)
            previous = checkpoints.get(key, {})
            linked = hint or previous.get("email")
            if mode == "auto" and linked and linked in accounts:
                if revision and revision == previous.get("revision"):
                    result["unchanged"] += 1
                    continue
                if not revision and time.time() - previous.get("checked", 0) < RECHECK_SECONDS:
                    result["unchanged"] += 1
                    continue
            if downloads >= MAX_DOWNLOADS_PER_RUN:
                result["deferred"] += 1
                continue
            downloads += 1
            try:
                payload = self.client.call(source["url"], source["key"],
                    "/v0/management/auth-files/download?" + urlencode({"name": name}), "CPA 凭证文件")
                email = self.sync_account(payload, hint, accounts, result)
                if revision or email:
                    checkpoints[key] = {"email": email, "revision": revision, "checked": time.time()}
            except SyncError as exc:
                result["failed"] += 1
                if len(errors) < 8:
                    errors.append(f"{source['label']}：{exc}")
        # Existing entries from unavailable sources still have useful checkpoints.
        cutoff = time.time() - 30 * 86400
        for key, entry in list(checkpoints.items()):
            if entry.get("checked", 0) < cutoff:
                del checkpoints[key]
        if result.get("import_attempts"):
            try:
                accounts = self.client.accounts(self.key)
            except SyncError as exc:
                errors.append(str(exc))
                return result
        entries = [(source, name, email or checkpoints.get(self.file_key(source, name), {}).get("email", ""), revision)
                   for source, name, email, revision in entries]
        result["comparison"] = difference(entries, accounts)
        return result

    def sync_account(self, payload, hint, accounts, result):
        token = payload.get("access_token") if isinstance(payload, dict) else None
        claims = token_claims(token)
        email = token_email(claims)
        if not email or not isinstance(claims.get("https://api.openai.com/auth"), dict):
            raise SyncError("文件中的 Access Token 缺少必要账号信息")
        if hint and hint != email:
            raise SyncError("列表邮箱与凭证邮箱不一致")
        current = accounts.get(email)
        if current:
            old = current.get("access_token")
            old_iat = token_claims(old).get("iat")
            new_iat = claims.get("iat")
            if old == token and (current.get("status") != "异常" and not current.get("last_error")):
                result["unchanged"] += 1
                return email
            # 8001 stores a replacement before checking the credential. Preserve
            # usable records and permit a newer credential to repair invalid ones.
            if current.get("status") != "异常" or type(new_iat) not in (int, float) or (
                type(old_iat) in (int, float) and old_iat >= new_iat
            ):
                result["protected"] += 1
                return email
        # Validate upstream through 8001. Carry only the access token used by its
        # existing CPA import, without importing additional refresh credentials.
        result["import_attempts"] = result.get("import_attempts", 0) + 1
        data = self.client.call(TARGET, self.key, "/api/accounts", "8001 导入", [{"access_token": token}], timeout=45)
        if not isinstance(data, dict) or data.get("refreshed") != 1 or data.get("errors"):
            if not current:
                # 8001 may have created a record before rejecting its validation.
                # Never treat such a record as a successfully compared account.
                result["validation_failed"] = result.get("validation_failed", 0) + 1
            raise SyncError("8001 未确认通过账号验证")
        result["updated" if current else "added"] += 1
        # Reuse its read API to display confirmed statuses once after the batch.
        accounts[email] = {"access_token": token, "status": "正常"}
        return email
