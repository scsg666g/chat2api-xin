import base64
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from syncer import Syncer, TARGET


def token(email, issued):
    claims = {"iat": issued, "https://api.openai.com/profile": {"email": email}, "https://api.openai.com/auth": {}}
    return "h." + base64.urlsafe_b64encode(json.dumps(claims).encode()).decode().rstrip("=") + ".v"


class Fake:
    def __init__(self):
        self.target = {"existing@example.test": {"status": "正常", "access_token": token("existing@example.test", 1)}}
        self.files = [
            {"name": "existing", "email": "existing@example.test", "modtime": "today"},
            {"name": "new", "email": "new@example.test", "modtime": "today"},
        ]
        self.calls = []

    def accounts(self, key):
        return self.target.copy()

    def call(self, base, key, path, stage, payload=None, timeout=15):
        self.calls.append(path)
        if path.endswith("auth-files"):
            return {"files": self.files}
        if "/download?" in path:
            name = path.split("name=")[1]
            return {"access_token": token(name + "@example.test", 2)}
        assert base == TARGET and path == "/api/accounts" and len(payload) == 1
        self.target["new@example.test"] = {"status": "正常", "access_token": payload[0]["access_token"]}
        return {"added": 1, "refreshed": 1, "errors": []}


class SyncTests(unittest.TestCase):
    def test_compare_import_and_skip_unchanged(self):
        with TemporaryDirectory() as work:
            state = Path(work) / "state.json"
            credentials = {"admin_key": "test", "sources": [{"url": "https://source.example.test", "key": "test", "label": "Test", "id": "test"}]}
            client = Fake()
            syncer = Syncer(credentials, state, client)
            self.assertEqual(syncer.interval, 0)
            self.assertEqual(syncer.sync("compare", {})["comparison"]["missing"], 1)
            self.assertEqual(len(client.calls), 1)
            checkpoint = {}
            first = syncer.sync("auto", checkpoint)
            self.assertEqual((first["added"], first["protected"], first["comparison"]["missing"]), (1, 1, 0))
            count = client.calls.count("/api/accounts")
            self.assertEqual(syncer.sync("auto", checkpoint)["unchanged"], 2)
            self.assertEqual(client.calls.count("/api/accounts"), count)
            syncer.settings(60)
            self.assertEqual(Syncer(credentials, state, client).interval, 60)
            syncer.settings(0)
            self.assertEqual(Syncer(credentials, state, client).interval, 0)

if __name__ == "__main__":
    unittest.main()
