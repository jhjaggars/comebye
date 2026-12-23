"""signin.py on made-up sign-ins: python3 -B tools/livecheck/signin_test.py"""
import json, os, stat, subprocess, sys, tempfile, time, unittest

here = os.path.dirname(os.path.abspath(__file__))
sys.dont_write_bytecode = True
sys.path.insert(0, here)
import signin

NOBODY = "http://127.0.0.1:1"  # no hub listens


class SignIn(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.real, self.root = os.path.join(self.tmp.name, "real"), os.path.join(self.tmp.name, "root")
        self.home = os.path.join(self.root, "home")

    def tearDown(self):
        self.tmp.cleanup()

    def signed_in(self, minutes, home=None):
        d = os.path.join(home or self.real, ".claude")
        os.makedirs(d, exist_ok=True)
        with open(os.path.join(d, ".credentials.json"), "w") as f:
            json.dump({"claudeAiOauth": {"accessToken": "made-up-access", "refreshToken": "made-up-renewal",
                                         "refreshTokenExpiresAt": 1, "expiresAt": int((time.time() + minutes * 60) * 1000),
                                         "scopes": ["user:inference"], "accountUuid": "u"},
                       "mcpOAuth": {"x": {"refreshToken": "made-up-other"}}}, f)

    def cli(self, *args):
        return subprocess.run([sys.executable, "-I", os.path.join(here, "signin.py"), *args], capture_output=True, text=True)

    def test_copy_has_no_renewal_token(self):
        self.signed_in(120)
        self.assertEqual(self.cli("copy", self.real, self.home, "30").returncode, 0)
        path = os.path.join(self.home, ".claude", ".credentials.json")
        with open(path) as f:
            text = f.read()
        self.assertEqual(set(json.loads(text)["claudeAiOauth"]), {"accessToken", "expiresAt", "scopes"})
        for left_behind in ("made-up-renewal", "made-up-other", "refresh"):
            self.assertNotIn(left_behind, text)
        self.assertEqual(stat.S_IMODE(os.stat(path).st_mode), 0o600)

    def test_refuses(self):
        for minutes, say in ((10, "has 9 min left"), (-5, "ended 5 min ago")):
            self.signed_in(minutes)
            r = self.cli("copy", self.real, self.home, "30")
            self.assertEqual(r.returncode, 3)
            self.assertIn("refusing to start", r.stderr)
            self.assertIn(say, r.stderr)
            self.assertNotIn("made-up", r.stderr)
            self.assertFalse(os.path.exists(self.home))
        r = self.cli("check", os.path.join(self.tmp.name, "nobody"), "30")
        self.assertIn("not signed in", r.stderr)

    def transcript(self, **record):
        d = os.path.join(self.home, ".claude", "projects", "p")
        os.makedirs(d, exist_ok=True)
        with open(os.path.join(d, "s.jsonl"), "w") as f:
            f.write(json.dumps(record) + "\n")

    def check_that_fails(self):
        return self.cli("run", self.root, NOBODY, "--", sys.executable, "-c",
                        "print('ok: one'); print('FAIL: prompt: no pong'); raise SystemExit(1)")

    def test_a_refused_sign_in_is_not_a_failed_check(self):
        self.signed_in(120, self.home)
        self.transcript(type="assistant", isApiErrorMessage=True, error="authentication_failed", message={
            "role": "assistant", "model": "<synthetic>", "content": [{"type": "text", "text": "Please run /login · API Error: 401"}]})
        r = self.check_that_fails()
        self.assertEqual(r.returncode, 3)
        self.assertIn("ok: one", r.stdout)
        self.assertIn("SIGN-IN FAILED", r.stdout)
        self.assertNotIn("FAIL:", r.stdout)

    def test_a_failed_check_stays_one(self):
        self.signed_in(120, self.home)
        # An agent that only writes about a 401 was not refused.
        self.transcript(type="assistant", message={"role": "assistant", "model": "claude-x", "content": [{"type": "text", "text": "401 Unauthorized"}]})
        r = self.check_that_fails()
        self.assertEqual(r.returncode, 1)
        self.assertIn("FAIL: prompt: no pong", r.stdout)
        self.assertNotIn("SIGN-IN", r.stdout)


if __name__ == "__main__":
    unittest.main()
