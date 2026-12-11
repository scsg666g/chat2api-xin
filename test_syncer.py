import base64
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from urllib.parse import parse_qs, urlsplit

from syncer import IMPORT_BATCH_SIZE, Syncer, SyncError, TARGET


def token(email):
    claims = {"https://api.openai.com/profile": {"email": email}, "https://api.openai.com/auth": {}}
    return "h." + base64.urlsafe_b64encode(json.dumps(claims).encode()).decode().rstrip("=") + ".v"


class Fake:
    def __init__(self):
        self.target = {"existing@example.test": {"status": "异常"}}
        self.files = [
            {"name": "existing", "email": "EXISTING@example.test"},
            {"name": "new", "email": "new@example.test"},
            {"name": "duplicate", "email": "NEW@example.test"},
            {"name": "unknown", "modtime": "1"},
            {"name": "another", "email": "another@example.test"},
        ]
        self.payloads = {
            "existing": token("existing@example.test"),
            "new": token("new@example.test"),
            "duplicate": token("new@example.test"),
            "unknown": token("existing@example.test"),
            "another": token("another@example.test"),
        }
        self.calls = []
        self.imports = []
        self.reads = 0
        self.concurrent = None
        self.fail_refresh = False
        self.fail_import = False
        self.partial_import = False

    def accounts(self, key):
        self.reads += 1
        if self.reads == 2 and self.fail_refresh:
            raise SyncError("号池读取失败")
        if self.reads == 2 and self.concurrent:
            self.target[self.concurrent] = {"status": "正常"}
        return self.target.copy()

    def call(self, base, key, path, stage, payload=None, timeout=15):
        self.calls.append(path)
        if path.endswith("auth-files"):
            return {"files": self.files}
        if "/download?" in path:
            name = parse_qs(urlsplit(path).query)["name"][0]
            return {"access_token": self.payloads[name]}
        assert base == TARGET and path == "/api/accounts"
        self.imports.append(payload)
        if self.fail_import:
            raise SyncError("8001 导入连接失败")
        for i, item in enumerate(payload):
            address = self.email_for(item)
            assert address not in self.target
            self.target[address] = {"status": "异常" if self.partial_import and i == 0 else "正常"}
        return {"added": len(payload), "skipped": 0, "refreshed": len(payload) - int(self.partial_import)}

    @staticmethod
    def email_for(item):
        data = item["access_token"].split(".")[1]
        claims = json.loads(base64.urlsafe_b64decode(data + "=" * (-len(data) % 4)))
        return claims["https://api.openai.com/profile"]["email"]


class SyncTests(unittest.TestCase):
    def setUp(self):
        directory = TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.state = Path(directory.name) / "state.json"
        self.credentials = {"admin_key": "test", "sources": [
            {"url": "https://source.example.test", "key": "test", "label": "Test", "id": "test"},
        ]}
        self.client = Fake()
        self.syncer = Syncer(self.credentials, self.state, self.client)

    def test_compare_and_interval_persistence(self):
        self.assertEqual(self.syncer.interval, 0)
        self.assertEqual(self.syncer.sync("compare", {})["comparison"]["missing"], 2)
        self.assertEqual(self.client.calls, ["/v0/management/auth-files"])
        self.syncer.settings(60)
        self.assertEqual(Syncer(self.credentials, self.state, self.client).interval, 60)
        self.syncer.settings(0)
        self.assertEqual(Syncer(self.credentials, self.state, self.client).interval, 0)

    def test_collect_then_push_skipping_existing_and_duplicate_emails(self):
        checkpoints = {}
        first = self.syncer.sync("manual", checkpoints)
        self.assertEqual((first["added"], first["verified"], first["unchanged"], first["failed"]), (2, 2, 3, 0))
        self.assertEqual(first["comparison"]["missing"], 0)
        self.assertEqual(self.client.target["existing@example.test"]["status"], "异常")
        self.assertEqual(len(self.client.imports), 1)
        self.assertEqual(self.client.imports[0], [{"access_token": token("new@example.test")}, {"access_token": token("another@example.test")}])
        self.assertEqual(self.client.calls[-1], "/api/accounts")
        self.assertFalse(any("name=existing" in call or "name=duplicate" in call for call in self.client.calls))
        self.client.calls.clear()
        again = self.syncer.sync("auto", checkpoints)
        self.assertEqual((again["added"], again["unchanged"], again["failed"]), (0, 5, 0))
        self.assertEqual(self.client.calls, ["/v0/management/auth-files"])

    def test_refresh_catches_account_added_during_preparation(self):
        self.client.concurrent = "new@example.test"
        result = self.syncer.sync("auto", {})
        self.assertEqual((result["added"], result["unchanged"]), (1, 4))
        self.assertEqual(self.client.imports, [[{"access_token": token("another@example.test")}]])

    def test_failed_pre_push_read_defers_writes(self):
        self.client.fail_refresh = True
        result = self.syncer.sync("manual", {})
        self.assertEqual(result["deferred"], 2)
        self.assertEqual(result["added"], 0)
        self.assertEqual(self.client.imports, [])
        self.assertIn("号池读取失败", result["errors"])

    def test_records_added_and_validation_failures_separately(self):
        self.client.partial_import = True
        result = self.syncer.sync("manual", {})
        self.assertEqual((result["added"], result["verified"], result["failed"]), (2, 1, 1))
        self.assertEqual(result["comparison"]["abnormal"], 2)

    def test_batch_size_and_failed_batch(self):
        for i in range(IMPORT_BATCH_SIZE):
            email = f"{i}@example.test"
            self.client.files.append({"name": email, "email": email})
            self.client.payloads[email] = token(email)
        self.client.fail_import = True
        result = self.syncer.sync("auto", {})
        self.assertEqual([len(batch) for batch in self.client.imports], [IMPORT_BATCH_SIZE, 2])
        self.assertEqual((result["added"], result["failed"]), (0, IMPORT_BATCH_SIZE + 2))
        self.assertEqual(result["comparison"]["missing"], IMPORT_BATCH_SIZE + 2)


if __name__ == "__main__":
    unittest.main()
