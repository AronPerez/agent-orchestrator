import ctypes
import json
import os
import pathlib
import runpy
import signal
import subprocess
import sys
import tempfile
import time
import unittest

SCRIPT = pathlib.Path(__file__).resolve().with_name("ao-lab.sh")

FIXTURE = """
import json
import os
import pathlib
import signal
import subprocess
import sys
import time

if sys.argv[1] == "host":
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    time.sleep(120)
elif sys.argv[1] == "provider":
    helper = subprocess.Popen([sys.executable, __file__, "host"], start_new_session=True, env={})
    pathlib.Path(sys.argv[2]).write_text(f"{os.getpid()} {helper.pid}")
else:
    workspace = pathlib.Path(__file__).with_name("peer-workspace")
    host = subprocess.Popen(
        [sys.executable, __file__, "host"], start_new_session=True,
        cwd=workspace if workspace.is_dir() else None,
    )
    data = pathlib.Path(os.environ["AO_DATA_DIR"])
    run = pathlib.Path(os.environ["AO_RUN_FILE"])
    run.write_text(json.dumps({"pid": os.getpid()}))
    (run.parent / "windows-pty-hosts.json").write_text(json.dumps([
        {"ptyHostPid": host.pid, "sessionId": "fixture"}
    ]))
    chat = data / "chat-hosts" / "fixture"
    chat.mkdir(parents=True)
    (chat / "host.json").write_text(json.dumps({"pid": host.pid}))
    (data / "evidence").write_text("keep this evidence")
    if pathlib.Path(__file__).with_name("escape-helper").exists():
        subprocess.run([sys.executable, __file__, "provider", data / "escaped-pids"], check=True)
    (data / "fixture-pids").write_text(f"{os.getpid()} {host.pid}")
    time.sleep(120)
"""


@unittest.skipUnless(sys.platform == "darwin", "requires macOS process identities")
class OwnedLabTest(unittest.TestCase):
    def setUp(self):
        self.scratch = tempfile.TemporaryDirectory(dir=pathlib.Path("/tmp").resolve())
        self.addCleanup(self.scratch.cleanup)
        self.parent = pathlib.Path(self.scratch.name)
        self.home = self.parent / "simulated-home"
        self.home.mkdir()
        (self.parent / "registry").mkdir(mode=0o700)
        self.env = dict(os.environ, AO_LAB_PARENT=str(self.parent / "registry"), HOME=str(self.home))
        self.fixture = self.parent / "fixture"
        self.fixture.write_text(f"#!{sys.executable}\n{FIXTURE}")
        self.fixture.chmod(0o700)
        identity = runpy.run_path(SCRIPT.with_suffix(".py"))
        self.process = identity["process"]
        self.send_signal = identity["signal_process"]
        self.process.__globals__["LIB"] = ctypes.CDLL("/usr/lib/libSystem.B.dylib", use_errno=True)

    def call(self, *args, ok=True, registry=None):
        env = self.env if registry is None else dict(self.env, AO_LAB_PARENT=str(registry))
        result = subprocess.run(
            ["/bin/bash", SCRIPT, *args], env=env, text=True, capture_output=True, timeout=30
        )
        self.assertEqual(result.returncode == 0, ok, result.stdout + result.stderr)
        return result.stdout + result.stderr

    def start_lab(self, registry=None):
        output = self.call("start", "--", self.fixture, "daemon", registry=registry)
        root = pathlib.Path(output.strip().removeprefix("Registered isolated lab at "))
        pids = root / "data" / "fixture-pids"
        for _ in range(100):
            if pids.is_file():
                break
            time.sleep(0.05)
        daemon, host = map(int, pids.read_text().split())
        identities = [self.process(pid) for pid in (daemon, host)]
        self.assertTrue(all(identities))
        self.assertEqual(identities[1]["parent"], identities[0]["unique"])
        self.addCleanup(self.reap_fixture, identities)
        return root, daemon, host

    def reap_fixture(self, identities):
        for identity in reversed(identities):
            self.send_signal(identity, signal.SIGKILL)

    def assert_running(self, *pids):
        for pid in pids:
            os.kill(pid, 0)

    def test_end_only_verified_lab_with_detached_host(self):
        first, daemon, host = self.start_lab()
        second, other_daemon, other_host = self.start_lab()
        self.assertNotEqual(os.getsid(daemon), os.getsid(host))
        listing = self.call("list")
        self.assertIn(str(first / "data"), listing)
        self.assertIn(str(second / "data"), listing)

        real = self.home / ".ao"
        real.mkdir()
        (real / "running.json").write_text(json.dumps({"pid": other_daemon}))
        alias = self.parent / "alias"
        alias.symlink_to(real, target_is_directory=True)
        alias_of_lab = self.parent / "alias-of-lab"
        alias_of_lab.symlink_to(first, target_is_directory=True)
        unregistered = self.parent / "unregistered"
        unregistered.mkdir()
        for path in (real, alias, alias_of_lab, unregistered):
            self.assertIn("Refusing", self.call("end", path, ok=False))
        self.assert_running(daemon, host, other_daemon, other_host)

        manifest = first / "lab.json"
        original = manifest.read_text()
        stale = json.loads(original)
        stale["process"]["unique"] += 1
        manifest.write_text(json.dumps(stale))
        try:
            self.assertIn("identity", self.call("end", first, ok=False))
            self.assert_running(daemon, host, other_daemon, other_host)
        finally:
            manifest.write_text(original)

        run_file = first / "running.json"
        original_run_file = run_file.read_text()
        foreign = json.loads(original)
        foreign["process"] = json.loads((second / "lab.json").read_text())["process"]
        manifest.write_text(json.dumps(foreign))
        run_file.write_text(json.dumps({"pid": other_daemon}))
        try:
            self.assertIn("launch identity", self.call("end", first, ok=False))
            self.assert_running(daemon, host, other_daemon, other_host)
        finally:
            manifest.write_text(original)
            run_file.write_text(original_run_file)

        data = first / "data"
        renamed_data = first / "evidence-data"
        data.rename(renamed_data)
        data.mkdir(mode=0o700)
        try:
            self.assertIn("sandbox identity", self.call("end", first, ok=False))
            self.assert_running(daemon, host, other_daemon, other_host)
        finally:
            data.rmdir()
            renamed_data.rename(data)

        registry = first / "windows-pty-hosts.json"
        saved_registry = registry.read_text()
        registry.write_text(json.dumps([{"ptyHostPid": other_host, "sessionId": "foreign"}]))
        try:
            self.assertIn("unverified", self.call("end", first, ok=False))
            self.assert_running(daemon, host, other_daemon, other_host)
        finally:
            registry.write_text(saved_registry)

        descriptor = first / "data" / "chat-hosts" / "fixture" / "host.json"
        saved_descriptor = descriptor.read_text()
        descriptor.write_text(json.dumps({"pid": other_host}))
        try:
            self.assertIn("unverified", self.call("end", first, ok=False))
            self.assert_running(daemon, host, other_daemon, other_host)
        finally:
            descriptor.write_text(saved_descriptor)

        for pool in ("claude-servers", "codex-servers"):
            with self.subTest(pool=pool):
                pooled = data / pool / "chat-hosts" / "fixture"
                pooled.mkdir(parents=True)
                record = pooled / "host.json"
                record.write_text(json.dumps({"pid": host, "providerPid": other_host}))
                try:
                    self.assertIn("unverified", self.call("end", first, ok=False))
                    self.assert_running(daemon, host, other_daemon, other_host)
                finally:
                    record.unlink()

        elapsed = time.monotonic()
        result = self.call("end", first)
        self.assertGreaterEqual(time.monotonic() - elapsed, 15)
        self.assertIn("Owned processes after 15 s: 0", result)
        for pid in (daemon, host):
            with self.assertRaises(ProcessLookupError):
                os.kill(pid, 0)
        self.assert_running(other_daemon, other_host)
        self.assertEqual((first / "data" / "evidence").read_text(), "keep this evidence")
        self.assertIn(str(second / "data"), self.call("list"))

    def exit_daemon(self, daemon, host):
        self.send_signal(self.process(daemon), signal.SIGKILL)
        for _ in range(100):
            child = self.process(host)
            if self.process(daemon) is None and child and child["parent_pid"] == 1:
                break
            time.sleep(0.05)
        self.assertIsNone(self.process(daemon))
        child = self.process(host)
        self.assertIsNotNone(child)
        self.assertEqual(child["parent_pid"], 1)

    def test_end_after_registered_daemon_exits(self):
        root, daemon, host = self.start_lab()
        self.exit_daemon(daemon, host)

        self.assertIn(str(root / "data"), self.call("list"))
        self.assertIn("Owned processes after 15 s: 0", self.call("end", root))
        self.assertIsNone(self.process(host))
        self.assertEqual((root / "data" / "evidence").read_text(), "keep this evidence")

    def test_end_only_selected_lab_across_registries(self):
        first, daemon, host = self.start_lab()
        other_registry = self.parent / "other-registry"
        other_registry.mkdir(mode=0o700)
        second, other_daemon, other_host = self.start_lab(other_registry)
        self.assertIn(str(first / "data"), self.call("list"))
        self.assertIn(str(second / "data"), self.call("list", registry=other_registry))

        manifest = second / "lab.json"
        original = manifest.read_text()
        invalid = json.loads(original)
        invalid["owner"] = "mismatched launch marker"
        manifest.write_text(json.dumps(invalid))
        try:
            refusal = self.call("end", first, ok=False)
            self.assertIn("incomplete process census", refusal)
            self.assert_running(daemon, host, other_daemon, other_host)
        finally:
            manifest.write_text(original)

        self.assertIn("Owned processes after 15 s: 0", self.call("end", first))
        self.assertIsNone(self.process(daemon))
        self.assertIsNone(self.process(host))
        self.assert_running(other_daemon, other_host)

    def test_end_excludes_verified_peer_hosts_after_their_daemons_exit(self):
        first, daemon, host = self.start_lab()
        other_registry = self.parent / "other-registry"
        other_registry.mkdir(mode=0o700)
        cross_peer, cross_daemon, cross_host = self.start_lab(other_registry)
        self.fixture.with_name("peer-workspace").mkdir()
        local_peer, local_daemon, local_host = self.start_lab()
        self.exit_daemon(cross_daemon, cross_host)
        self.exit_daemon(local_daemon, local_host)

        manifest = local_peer / "lab.json"
        original = manifest.read_text()
        invalid = json.loads(original)
        invalid["owner"] = "mismatched launch marker"
        manifest.write_text(json.dumps(invalid))
        try:
            refusal = self.call("end", first, ok=False)
            self.assertRegex(refusal, rf"Unverified PIDs: \[[^\]]*\b{local_host}\b")
            self.assert_running(daemon, host, cross_host, local_host)
        finally:
            manifest.write_text(original)

        self.assertIn("Owned processes after 15 s: 0", self.call("end", first))
        self.assertIsNone(self.process(daemon))
        self.assertIsNone(self.process(host))
        self.assert_running(cross_host, local_host)
        for peer in (cross_peer, local_peer):
            self.assertFalse(json.loads((peer / "lab.json").read_text()).get("ended"))

    def test_end_refuses_incomplete_ancestry_of_escaped_helper(self):
        self.fixture.with_name("escape-helper").touch()
        root, daemon, host = self.start_lab()
        provider, helper = map(int, (root / "data" / "escaped-pids").read_text().split())
        identity = self.process(helper)
        self.assertIsNotNone(identity)
        self.addCleanup(self.reap_fixture, [identity])
        self.assertIsNone(self.process(provider))
        self.assertEqual(identity["parent_pid"], 1)
        self.assertNotEqual(os.getsid(daemon), os.getsid(helper))

        refusal = self.call("end", root, ok=False)
        self.assertIn("incomplete process census", refusal)
        self.assertRegex(refusal, rf"Unverified PIDs: \[[^\]]*\b{helper}\b")
        self.assert_running(daemon, host, helper)
        self.assertFalse(json.loads((root / "lab.json").read_text()).get("ended"))


if __name__ == "__main__":
    unittest.main()
