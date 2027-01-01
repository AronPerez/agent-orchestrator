from contextlib import nullcontext, redirect_stdout
import ctypes
import errno
import fcntl
import hashlib
import io
import itertools
import json
import os
import pathlib
import pwd
import runpy
import shutil
import signal
import socket
import struct
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

SCRIPT = pathlib.Path(__file__).resolve().with_name("ao-lab.sh")
# For tests that start programs and really end them: only on GitHub's throwaway machine.
hosted_only = unittest.skipUnless(os.environ.get("GITHUB_ACTIONS") == "true",
                                  "starts and really ends programs, so it runs on GitHub only")

# end signals real programs on the computer that runs these tests. This starts end and clean with a gate in
# front of every signal: a program that the test did not start gets none, and the command stops there with its
# own exit status. os._exit keeps the command's error handling from turning that into an ordinary refusal.
GATE_CLOSED = 97
GATE = f"""
import os, runpy, subprocess, sys
lab = runpy.run_path(sys.argv[1])["main"].__globals__
stand_ins = set(map(int, sys.argv[2].split()))
send = lab["signal_process"]

def gate(identity, signum):
    if identity["unique"] not in stand_ins:
        print("GATE: this test did not start PID", identity["pid"], "- no signal sent", file=sys.stderr, flush=True)
        os._exit({GATE_CLOSED})
    send(identity, signum)

lab["signal_process"] = gate
try:
    lab["main"](sys.argv[3:])
except (lab["Refused"], OSError, ValueError, TypeError, KeyError, RuntimeError,
        subprocess.SubprocessError) as error:
    print("Refusing:", error, file=sys.stderr)
    sys.exit(1)
"""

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
    target = pathlib.Path(__file__).with_name("codex")
    if target.is_file():
        codex_home = pathlib.Path(os.environ.get("CODEX_HOME", pathlib.Path.home() / ".codex"))
        aliases = codex_home / "tmp" / "arg0-macos"
        first = aliases / "codex-arg0Ab12Cd"
        second = aliases / "codex-arg0Ef34Gh"
        first.mkdir(parents=True)
        second.mkdir()
        (first / "applypatch").symlink_to(target)
        (first / "apply_patch").symlink_to(target.with_name("protected-dir"))
        (second / "applypatch").symlink_to(target.with_name("missing"))
        (second / "apply_patch").write_bytes(b"disposable file")
    if pathlib.Path(__file__).with_name("escape-helper").exists():
        subprocess.run([sys.executable, __file__, "provider", data / "escaped-pids"], check=True)
    if pathlib.Path(__file__).with_name("report-environment").exists():
        (data / "environment").write_text(json.dumps(dict(os.environ)))
    (data / "fixture-pids").write_text(f"{os.getpid()} {host.pid}")
    time.sleep(120)
"""


@unittest.skipUnless(sys.platform == "darwin", "requires macOS process identities")
class OwnedLabTest(unittest.TestCase):
    def setUp(self):
        self.scratch = tempfile.TemporaryDirectory(prefix="ao746-qa-", dir=pathlib.Path("/tmp").resolve())
        self.addCleanup(self.scratch.cleanup)
        self.parent = pathlib.Path(self.scratch.name)
        self.home = self.parent / "simulated-home"
        self.home.mkdir()
        (self.parent / "registry").mkdir(mode=0o700)
        self.env = dict(os.environ, AO_LAB_PARENT=str(self.parent / "registry"), HOME=str(self.home),
                        AO_DATA_DIR=str(self.parent / "data"), AO_RUN_FILE=str(self.parent / "running.json"))
        self.env.pop("AO_SCRATCH_ROOT", None)
        self.fixture = self.parent / "fixture"
        self.fixture.write_text(f"#!{sys.executable}\n{FIXTURE}")
        self.fixture.chmod(0o700)
        identity = runpy.run_path(SCRIPT.with_suffix(".py"))
        self.process = identity["process"]
        self.send_signal = identity["signal_process"]
        self.lab = self.process.__globals__
        self.lab["LIB"] = ctypes.CDLL("/usr/lib/libSystem.B.dylib", use_errno=True)
        self.stand_ins = set()

    def stand_in(self, pid):
        # The only way past the gate: the program runs this test's own fixture.
        command = subprocess.check_output(["/bin/ps", "-ww", "-o", "command=", "-p", str(pid)], text=True)
        self.assertIn(str(self.fixture), command)
        identity = self.process(pid)
        self.assertIsNotNone(identity)
        self.stand_ins.add(identity["unique"])
        return identity

    def call(self, *args, ok=True, registry=None, scratch=None):
        env = self.env if registry is None else dict(self.env, AO_LAB_PARENT=str(registry))
        if scratch is not None:
            env = dict(env, AO_SCRATCH_ROOT=str(scratch))
        command = ["/bin/bash", SCRIPT, *args]
        if args[0] in ("end", "clean"):
            command = [sys.executable, "-I", "-c", GATE, SCRIPT.with_suffix(".py"),
                       " ".join(map(str, self.stand_ins)), *args]
        result = subprocess.run(command, env=env, text=True, capture_output=True, timeout=30)
        self.assertNotEqual(result.returncode, GATE_CLOSED, result.stderr)
        self.assertEqual(result.returncode == 0, ok, result.stdout + result.stderr)
        return result.stdout + result.stderr

    def start_lab(self, registry=None, scratch=None):
        output = self.call("start", "--", self.fixture, "daemon", registry=registry, scratch=scratch)
        return self.adopt(pathlib.Path(output.strip().removeprefix("Registered isolated lab at ")))

    def adopt(self, root):
        pids = root / "data" / "fixture-pids"
        for _ in range(100):
            if pids.is_file():
                break
            time.sleep(0.05)
        daemon, host = map(int, pids.read_text().split())
        identities = [self.stand_in(pid) for pid in (daemon, host)]
        self.assertEqual(identities[1]["parent"], identities[0]["unique"])
        self.addCleanup(self.reap_fixture, identities)
        return root, daemon, host

    def reap_fixture(self, identities):
        for identity in reversed(identities):
            # exec changes the generation but not the unique ID, and Python on macOS starts itself a second time.
            current = self.process(identity["pid"])
            if current and current["unique"] == identity["unique"]:
                self.send_signal(current, signal.SIGKILL)
        deadline = time.monotonic() + 3
        for identity in identities:
            while (current := self.process(identity["pid"])) and current["unique"] == identity["unique"]:
                self.assertLess(time.monotonic(), deadline, "synthetic process survived fixture teardown")
                time.sleep(0.02)

    def outside_root(self):
        # The per-user temp folder is outside /tmp on every Mac. The name is short
        # because the lab's sockets must fit in 103 bytes below it.
        user_temp = subprocess.check_output(["/usr/bin/getconf", "DARWIN_USER_TEMP_DIR"], text=True).strip()
        folder = tempfile.TemporaryDirectory(prefix="", dir=pathlib.Path(user_temp).resolve())
        self.addCleanup(folder.cleanup)
        return pathlib.Path(folder.name)

    def private(self, *parts):
        folder = pathlib.Path(*parts)
        folder.mkdir(mode=0o700)
        return folder

    def assert_running(self, *pids):
        for pid in pids:
            os.kill(pid, 0)

    def test_fixture_cleanup_ends_a_stand_in_that_replaced_itself(self):
        go, done = self.parent / "go", self.parent / "done"
        second = f"import pathlib, time; pathlib.Path({str(done)!r}).touch(); time.sleep(60)"
        first = f"""
import os, pathlib, sys, time
for _ in range(600):
    if pathlib.Path({str(go)!r}).exists():
        os.execv(sys.executable, [sys.executable, "-c", {second!r}])
    time.sleep(0.05)
"""
        child = subprocess.Popen([sys.executable, "-c", first])
        self.addCleanup(child.wait)
        self.addCleanup(child.kill)
        identity = self.process(child.pid)
        go.touch()
        for _ in range(200):
            if done.exists():
                break
            time.sleep(0.05)
        current = self.process(child.pid)
        self.assertEqual(current["unique"], identity["unique"])
        self.assertNotEqual(current["generation"], identity["generation"])
        self.reap_fixture([identity])
        self.assertIsNone(self.process(child.pid))

    def test_gate_stops_end_before_it_signals_a_program_of_somebody_else(self):
        root, daemon, host = self.start_lab()
        # end may begin with either of the two, so neither is on the list.
        self.stand_ins.clear()
        with self.assertRaisesRegex(AssertionError, rf"GATE: this test did not start PID ({daemon}|{host}) "):
            self.call("end", root, ok=False)
        self.assert_running(daemon, host)

    def assert_end_refuses_wrong_record(self, record, message, starter_gone=False):
        """Runs end() on a made-up list of programs. Signals go to a recorder, so no process can get one."""
        # macOS has no PIDs this high. This test's own process is the only real entry.
        service, host, app, child, other = 100060, 100061, 100050, 100051, 100052
        programs = {pid: {"pid": pid, "unique": unique, "parent": parent, "parent_pid": parent_pid,
                          "generation": unique, "original_parent_generation": 0}
                    for pid, unique, parent, parent_pid in (
                        # A program keeps its starter's unique ID when launchd adopts it.
                        (app, 50, 40 if starter_gone else 1, 1), (child, 900, 50, app), (other, 700, 1, 1),
                        (service, 600, 1, 1), (host, 601, 600, service))}
        programs[os.getpid()] = {**self.process(os.getpid()), "parent": 50, "parent_pid": app}
        root = self.parent / "lab-synthetic"
        manifest = {"directory": [1, 2], "sandbox": {}, "owner": "fixture", "tracked": [],
                    "process": programs[service], **record}
        markers = self.lab["launch_markers"](root, manifest)
        recorded = []

        class OutsideTheLab(Exception):
            pass

        def recorder(identity, _):
            recorded.append(identity["pid"])
            if identity["pid"] not in (service, host):
                raise OutsideTheLab

        def made_up_kernel(pid, flavor, _, buf, size):
            launchd = {"unique": 1, "parent": 0, "parent_pid": 0}
            entry = programs.get(pid, launchd)
            if flavor == self.lab["PROC_PIDT_SHORTBSDINFO"]:
                struct.pack_into("=I", buf, 4, entry["parent_pid"])
            else:
                struct.pack_into("=QQ", buf, 16, entry["unique"], entry["parent"])
            return size

        kernel = mock.Mock(proc_pidinfo=made_up_kernel) if starter_gone else self.lab["LIB"]
        refusal = None
        with mock.patch.dict(
            self.lab, LIB=kernel, signal_process=recorder, processes=lambda: (dict(programs), set()),
            process=lambda pid, **_: programs.get(pid), host_records=lambda _: (), save=lambda *_: None,
            launch_environment=lambda pid: markers if pid == service else set(), root_in_use=lambda *_: False,
            lab_lock=lambda *_: nullcontext((None, manifest, None)), private_dir=lambda _: [1, 2],
            sandbox_ids=lambda _: {},
        ), redirect_stdout(io.StringIO()):
            try:
                self.lab["end"](root.parent, root)
            except OutsideTheLab:
                pass
            except self.lab["Refused"] as error:
                refusal = str(error)
        self.assertEqual(recorded, [], "end would have signalled a program outside the lab")
        self.assertIn(message, str(refusal))
        self.assertNotIn("ending", manifest)

    def test_end_refuses_a_record_that_tracks_launchd(self):
        self.assert_end_refuses_wrong_record(
            {"tracked": [{"pid": 1, "unique": 1, "parent": 600}]}, "older than the lab's service")

    def test_end_refuses_a_record_whose_service_is_launchd(self):
        # No program has this PID any more, so the service itself cannot show that the record is wrong.
        self.assert_end_refuses_wrong_record(
            {"process": {"pid": 100070, "unique": 1}}, "this command or a program that started it")

    def test_end_finds_launchd_above_a_program_whose_starter_is_gone(self):
        self.assert_end_refuses_wrong_record(
            {"process": {"pid": 100070, "unique": 1}}, "this command or a program that started it",
            starter_gone=True)

    def test_own_ancestry_reads_launchd_above_a_program_that_it_adopted(self):
        kernel, dead_starter, launchd = self.lab["LIB"], 2**63, 2**63 + 1
        adopted = []

        def answer(pid, flavor, arg, buf, size):
            result = kernel.proc_pidinfo(pid, flavor, arg, buf, size)
            if flavor == self.lab["PROC_PIDUNIQIDENTIFIERINFO"]:
                info = ctypes.create_string_buffer(self.lab["SHORT_INFO_SIZE"])
                kernel.proc_pidinfo(pid, self.lab["PROC_PIDT_SHORTBSDINFO"], arg, info, len(info))
                if pid == 1:
                    # Not its real ID, so only reading PID 1 can find it.
                    struct.pack_into("=Q", buf, 16, launchd)
                elif struct.unpack_from("=I", info, 4) == (1,):
                    # A program keeps its starter's unique ID when launchd adopts it.
                    struct.pack_into("=Q", buf, 24, dead_starter)
                    adopted.append(pid)
            return result

        with mock.patch.dict(self.lab, LIB=mock.Mock(proc_pidinfo=answer)):
            found = self.lab["own_ancestry"]()
        self.assertEqual(len(adopted), 1)
        self.assertIn(launchd, found, "launchd is missing above a program that it adopted")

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
            self.assertIn("unregistered", self.call("clean", "--dry-run", path, ok=False))
        self.assertIn("successfully ended", self.call("clean", "--dry-run", first, ok=False))
        self.assert_running(daemon, host, other_daemon, other_host)

        manifest = first / "lab.json"
        original = manifest.read_text()
        stale = json.loads(original)
        # A finished stand-in. The next number after the service's own could be anybody's program.
        finished = subprocess.Popen([sys.executable, self.fixture, "host"])
        stale["process"]["unique"] = self.stand_in(finished.pid)["unique"]
        finished.kill()
        finished.wait()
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
        self.assertIn("No identified lab process left after at least 15 s.", result)
        for pid in (daemon, host):
            with self.assertRaises(ProcessLookupError):
                os.kill(pid, 0)
        self.assert_running(other_daemon, other_host)
        self.assertEqual((first / "data" / "evidence").read_text(), "keep this evidence")
        self.assertIn(str(second / "data"), self.call("list"))

    def test_clean_requires_current_preview_and_preserves_evidence_and_peer(self):
        root, _, _ = self.start_lab()
        peer, peer_daemon, peer_host = self.start_lab()
        self.call("end", root)
        data = root / "data"
        evidence = root / "evidence"
        evidence.mkdir()
        report = evidence / "report"
        (data / "evidence").rename(report)
        checksum = hashlib.sha256(report.read_bytes()).hexdigest()
        payload = data / "payload"
        payload.write_bytes(b"x" * 65536)
        outside = self.home / ".ao"
        outside.mkdir()
        protected = outside / "protected"
        protected.write_text("protected")
        alias = root.parent / "lab-alias"
        alias.symlink_to(outside, target_is_directory=True)
        self.assertIn("noncanonical", self.call("clean", "--dry-run", alias, ok=False))
        self.assertIn("preview", self.call("clean", root, ok=False))

        link = data / "escape"
        for make_link in (lambda: link.symlink_to(protected), lambda: os.link(protected, link)):
            make_link()
            self.assertIn("unsafe", self.call("clean", "--dry-run", root, ok=False))
            self.assertTrue(payload.is_file())
            link.unlink()

        manifest = root / "lab.json"
        original = manifest.read_text()
        registration = json.loads(original)
        registration["boot"] = "stale"
        manifest.write_text(json.dumps(registration))
        self.assertIn("stale", self.call("clean", "--dry-run", root, ok=False))
        manifest.write_text(original)
        run_file = root / "running.json"
        running = run_file.read_text()
        registration = json.loads(original)
        registration["process"]["pid"] = peer_daemon
        for tracked in registration["tracked"]:
            if tracked["unique"] == registration["process"]["unique"]:
                tracked["pid"] = peer_daemon
        manifest.write_text(json.dumps(registration))
        run_file.write_text(json.dumps({"pid": peer_daemon}))
        self.assertIn("stale", self.call("clean", "--dry-run", root, ok=False))
        manifest.write_text(original)
        run_file.write_text(running)
        hosts = root / "windows-pty-hosts.json"
        original_hosts = hosts.read_text()
        hosts.write_text(json.dumps([{"ptyHostPid": peer_host}]))
        self.assertIn("unverified", self.call("clean", "--dry-run", root, ok=False))
        hosts.write_text(original_hosts)

        with payload.open("rb"):
            self.assertIn("open file or working directory", self.call("clean", "--dry-run", root, ok=False))
        preview = self.call("clean", "--dry-run", root)
        count = sum(item.is_file() or item.is_dir()
                    for name in ("data", "home", "tmp") for item in (root / name).rglob("*"))
        size = sum(item.stat().st_size
                   for name in ("data", "home", "tmp") for item in (root / name).rglob("*")
                   if item.is_file())
        self.assertIn(f"Would remove: {count} paths, {size} bytes", preview)
        self.assertIn("data/payload", preview)
        self.assertIn("Keep:", preview)
        self.assertIn(checksum, preview)
        self.assertTrue(payload.is_file())
        payload.rename(root / "original-payload")
        payload.write_bytes(b"x" * 65536)
        self.assertIn("changed", self.call("clean", root, ok=False))
        self.assertTrue(payload.is_file())
        self.call("clean", "--dry-run", root)
        report.write_text("edited evidence")
        self.assertIn("changed", self.call("clean", root, ok=False))
        self.assertTrue(payload.is_file())
        report.write_text("keep this evidence")
        self.call("clean", "--dry-run", root)
        with (root / "lock").open("rb") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            self.assertIn("locked", self.call("clean", root, ok=False))
        lock_path = root / "lock"
        original_lock = root / "original-lock"
        lock_path.rename(original_lock)
        lock_path.write_text("replacement")
        self.assertIn("enrolled lab lock", self.call("clean", "--dry-run", root, ok=False))
        self.assertEqual(lock_path.read_text(), "replacement")
        original_lock.rename(lock_path)
        with payload.open("rb"):
            self.assertIn("open file or working directory", self.call("clean", root, ok=False))
        original_directory = pathlib.Path.cwd()
        os.chdir(data)
        try:
            self.assertIn("open file or working directory", self.call("clean", root, ok=False))
        finally:
            os.chdir(original_directory)
        self.assertTrue(payload.is_file())
        output = self.call("clean", root)
        self.assertIn(f"Removed: {size} bytes. Evidence kept.", output)
        self.assertFalse(payload.exists())
        self.assertEqual(list(data.iterdir()), [])
        self.assertTrue((root / "original-payload").is_file())
        self.assertTrue((root / "daemon.log").is_file())
        self.assertEqual(hashlib.sha256(report.read_bytes()).hexdigest(), checksum)
        self.assertEqual(protected.read_text(), "protected")
        self.assert_running(peer_daemon, peer_host)
        self.assertTrue((peer / "data" / "fixture-pids").is_file())
        self.assertIn("preview", self.call("clean", root, ok=False))

    def test_clean_after_start_generates_codex_helpers(self):
        target = self.fixture.with_name("codex")
        target.write_bytes(b"synthetic tool")
        protected_dir = target.with_name("protected-dir")
        protected_dir.mkdir()
        protected_file = protected_dir / "marker"
        protected_file.write_bytes(b"synthetic directory target")
        missing = target.with_name("missing")
        root, daemon, host = self.start_lab()
        self.assertIn("No identified lab process left after at least 15 s.", self.call("end", root))
        self.assertIsNone(self.process(daemon))
        self.assertIsNone(self.process(host))
        evidence = root / "evidence"
        evidence.mkdir()
        report = evidence / "report"
        (root / "data" / "evidence").rename(report)
        checksum = hashlib.sha256(report.read_bytes()).hexdigest()

        preview = self.call("clean", "--dry-run", root)
        self.assertIn("Would remove:", preview)
        self.assertIn(checksum, preview)
        home = root / "home"
        aliases = home / ".codex" / "tmp" / "arg0-macos"
        first = aliases / "codex-arg0Ab12Cd"
        second = aliases / "codex-arg0Ef34Gh"
        for path in (first / "applypatch", first / "apply_patch", second / "applypatch"):
            self.assertIn(str(path.relative_to(root)), preview)
            self.assertTrue(path.is_symlink())

        saved_home = self.parent / "saved-home"
        home.rename(saved_home)
        home.symlink_to(saved_home, target_is_directory=True)
        try:
            self.assertIn("noncanonical", self.call("clean", "--dry-run", root, ok=False))
        finally:
            home.unlink()
            saved_home.rename(home)

        saved_parent = self.parent / "saved-parent"
        first.rename(saved_parent)
        first.symlink_to(saved_parent, target_is_directory=True)
        try:
            self.assertIn("unsafe", self.call("clean", "--dry-run", root, ok=False))
        finally:
            first.unlink()
            saved_parent.rename(first)

        untrusted = first / "untrusted"
        untrusted.symlink_to(target)
        try:
            self.assertIn("unsafe", self.call("clean", "--dry-run", root, ok=False))
        finally:
            untrusted.unlink()

        replacement = second / "apply_patch"
        self.call("clean", "--dry-run", root)
        replacement.unlink()
        replacement.symlink_to(target)
        self.assertIn("changed", self.call("clean", root, ok=False))
        self.assertTrue(replacement.is_symlink())
        self.assertTrue((first / "apply_patch").is_symlink())

        self.call("clean", "--dry-run", root)
        self.assertIn("Evidence kept.", self.call("clean", root))
        for name in ("data", "home", "tmp"):
            self.assertEqual(list((root / name).iterdir()), [])
        self.assertEqual(hashlib.sha256(report.read_bytes()).hexdigest(), checksum)
        self.assertEqual(target.read_bytes(), b"synthetic tool")
        self.assertEqual(list(protected_dir.iterdir()), [protected_file])
        self.assertEqual(protected_file.read_bytes(), b"synthetic directory target")
        self.assertFalse(missing.exists())

    def test_clean_retains_a_file_substituted_during_removal(self):
        root = self.parent / "disposable-race"
        root.mkdir(mode=0o700)
        for name in self.lab["STATE_DIRS"]:
            (root / name).mkdir(mode=0o700)
        payload = root / "data" / "payload"
        payload.write_text("original")
        backup = root / "retained-original"
        protected = root / "protected-replacement"
        protected.write_text("replacement")
        move = self.lab["move_exclusive"]
        staged = []

        def substitute(folder, name, pending, slot):
            if name == payload.name:
                os.rename(name, backup, src_dir_fd=folder)
                os.rename(protected, name, dst_dir_fd=folder)
                staged.append(slot)
            move(folder, name, pending, slot)

        with self.lab["open_directory"](root) as folder:
            manifest = {"directory": self.lab["private_dir"](root),
                        "sandbox": self.lab["sandbox_ids"](root)}
            entries = self.lab["inventory"](folder, manifest)
            with mock.patch.dict(self.lab, move_exclusive=substitute):
                with self.assertRaisesRegex(self.lab["Refused"], "replaced during removal"):
                    self.lab["remove_disposable"](folder, entries)
        self.assertEqual(backup.read_text(), "original")
        self.assertEqual(len(staged), 1)
        self.assertEqual((root / ".cleanup-pending" / staged[0]).read_text(), "replacement")
        self.assertEqual(self.lab["sandbox_ids"](root), manifest["sandbox"])

    def test_clean_restores_sandbox_after_child_error_if_name_is_free(self):
        for occupied in (False, True):
            with self.subTest(occupied=occupied):
                root = self.parent / f"failed-removal-{occupied}"
                root.mkdir(mode=0o700)
                for name in self.lab["STATE_DIRS"]:
                    (root / name).mkdir(mode=0o700)
                payload = root / "data" / "payload"
                payload.write_text("retain on failure")
                pending = root / ".cleanup-pending"
                move = self.lab["move_exclusive"]

                def fail_child(source, name, destination, target):
                    if name == payload.name:
                        if occupied:
                            (root / "data").mkdir(mode=0o700)
                            (root / "data" / "protected").write_text("do not overwrite")
                        raise PermissionError(errno.EPERM, "fixture child cannot be moved")
                    move(source, name, destination, target)

                with self.lab["open_directory"](root) as folder:
                    manifest = {"directory": self.lab["private_dir"](root),
                                "sandbox": self.lab["sandbox_ids"](root)}
                    entries = self.lab["inventory"](folder, manifest)
                    with mock.patch.dict(self.lab, move_exclusive=fail_child):
                        with self.assertRaisesRegex(self.lab["Refused"], "cleanup stopped"):
                            self.lab["remove_disposable"](folder, entries)
                if occupied:
                    self.assertEqual((root / "data" / "protected").read_text(), "do not overwrite")
                    self.assertEqual((pending / "data" / "payload").read_text(), "retain on failure")
                    self.assertEqual(self.lab["private_dir"](pending / "data"),
                                     manifest["sandbox"]["data"])
                else:
                    self.assertEqual(self.lab["sandbox_ids"](root), manifest["sandbox"])
                    self.assertEqual(payload.read_text(), "retain on failure")
                    self.assertFalse(pending.exists())

    def test_clean_reports_interrupted_cleanup_before_missing_sandbox(self):
        registry = self.parent / "registry"
        root = registry / "lab-interrupted"
        root.mkdir(mode=0o700)
        for name in self.lab["STATE_DIRS"]:
            (root / name).mkdir(mode=0o700)
        payload = root / "data" / "payload"
        payload.write_text("staged evidence")
        self.lab["save"](root, {"root": str(root), "directory": self.lab["private_dir"](root),
                                "boot": self.lab["boot_id"](), "sandbox": self.lab["sandbox_ids"](root),
                                "ending": True, "ended": True})
        pending = root / ".cleanup-pending"
        pending.mkdir(mode=0o700)
        (root / "data").rename(pending / "data")
        for args in (("clean", "--dry-run"), ("clean",)):
            output = self.call(*args, root, ok=False)
            self.assertIn(".cleanup-pending", output)
            self.assertEqual((pending / "data" / "payload").read_text(), "staged evidence")

    def test_clean_claims_directories_before_an_evidence_collector_can_move_them(self):
        for parts in (("data",), ("data", "run")):
            with self.subTest(parts=parts):
                root = self.parent / ("race-" + "-".join(parts))
                root.mkdir(mode=0o700)
                for name in self.lab["STATE_DIRS"]:
                    (root / name).mkdir(mode=0o700)
                source = root.joinpath(*parts)
                source.mkdir(exist_ok=True)
                (source / "payload").write_text("retain if moved into evidence")
                evidence = root / "evidence"
                evidence.mkdir()
                destination = evidence / "collected"
                inode = source.stat().st_ino
                attempts = []
                listdir = os.listdir

                def collect_before_listing(folder):
                    if not attempts and os.fstat(folder).st_ino == inode:
                        attempts.append(folder)
                        try:
                            source.rename(destination)
                        except FileNotFoundError:
                            pass
                    return listdir(folder)

                with self.lab["open_directory"](root) as folder:
                    manifest = {"directory": self.lab["private_dir"](root),
                                "sandbox": self.lab["sandbox_ids"](root)}
                    entries = self.lab["inventory"](folder, manifest)
                    with mock.patch.object(os, "listdir", collect_before_listing):
                        try:
                            self.lab["remove_disposable"](folder, entries)
                        finally:
                            if destination.exists():
                                self.assertTrue((destination / "payload").is_file(),
                                                "cleanup removed a file after it moved into evidence")
                self.assertEqual(len(attempts), 1)
                self.assertFalse(destination.exists())
                self.assertEqual(self.lab["sandbox_ids"](root), manifest["sandbox"])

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
        self.assertIn("No identified lab process left after at least 15 s.", self.call("end", root))
        self.assertIsNone(self.process(host))
        self.assertEqual((root / "data" / "evidence").read_text(), "keep this evidence")

    def test_end_and_cleanup_refresh_census_after_unrelated_candidate_exits(self):
        root, daemon, host = self.start_lab()
        _, peer_daemon, peer_host = self.start_lab()
        self.exit_daemon(daemon, host)
        self.send_signal(self.process(host), signal.SIGKILL)
        evidence = root / "evidence"
        evidence.mkdir()
        report = evidence / "report"
        (root / "data" / "evidence").rename(report)
        checksum = hashlib.sha256(report.read_bytes()).hexdigest()
        payload = root / "data" / "payload"
        payload.write_bytes(b"x" * 65536)
        record = self.parent / "unrelated-pids"
        subprocess.run([sys.executable, self.fixture, "provider", record], env=self.env, check=True)
        _, pid = map(int, record.read_text().split())
        census = self.lab["processes"]
        found, _ = census()
        candidate = found[pid]
        self.addCleanup(self.reap_fixture, [candidate])
        self.assertEqual(candidate["parent_pid"], 1)
        self.send_signal(candidate, signal.SIGKILL)
        for exited in (daemon, host, pid):
            with self.assertRaises(ProcessLookupError):
                for _ in range(100):
                    os.kill(exited, 0)
                    time.sleep(0.02)
        manifest = self.lab["load"](root.parent, root)
        owned = self.lab["owned"]
        self.assertEqual(owned(root, manifest), ({}, set()))

        def stale_snapshot():
            fresh, unclear = census()
            self.assertNotIn(pid, fresh)
            self.assertNotIn(pid, unclear)
            fresh[pid] = candidate
            return fresh, unclear

        def with_stale_snapshot(*args, **kwargs):
            if self.lab["processes"] is not census:
                return owned(*args, **kwargs)
            replay = True

            def snapshot():
                nonlocal replay
                if replay:
                    replay = False
                    return stale_snapshot()
                return census()

            with mock.patch.dict(self.lab, processes=snapshot):
                return owned(*args, **kwargs)

        self.addCleanup(os.umask, os.umask(0o077))
        with mock.patch.dict(self.lab, owned=with_stale_snapshot, signal_process=self.fail):
            with self.subTest(command="end"), redirect_stdout(io.StringIO()) as output:
                started = time.monotonic()
                self.lab["end"](root.parent, root)
                self.assertGreaterEqual(time.monotonic() - started, 15)
                self.assertIn("No identified lab process left after at least 15 s.", output.getvalue())

        if not self.lab["load"](root.parent, root).get("ended"):
            self.call("end", root)
        manifest = self.lab["load"](root.parent, root)
        self.assertIn("end_record", manifest)
        with self.subTest(command="clean"), mock.patch.dict(self.lab, owned=with_stale_snapshot):
            with redirect_stdout(io.StringIO()) as output:
                self.lab["clean"](root.parent, root, dry_run=True)
                self.assertIn("data/payload", output.getvalue())
                self.assertIn(checksum, output.getvalue())
                preview_size = output.getvalue().splitlines()[0].split(", ")[1]
            with mock.patch.dict(self.lab, processes=stale_snapshot):
                legacy = {key: value for key, value in manifest.items() if key != "end_record"}
                with self.assertRaisesRegex(self.lab["Refused"], "unverified lab process identity"):
                    self.lab["require_ended"](root, legacy)
                marker = next(iter(self.lab["launch_markers"](root, manifest)))
                with mock.patch.dict(self.lab, launch_environment=lambda _: {marker}):
                    with self.assertRaisesRegex(self.lab["Refused"], "lab launch markers"):
                        self.lab["clean"](root.parent, root, dry_run=False)
                with redirect_stdout(io.StringIO()) as output:
                    self.lab["clean"](root.parent, root, dry_run=False)
                self.assertIn("Unattributed processes: 1", output.getvalue())
                self.assertIn(f"Removed: {preview_size}", output.getvalue())
            self.assertFalse(payload.exists())
            self.assertEqual(hashlib.sha256(report.read_bytes()).hexdigest(), checksum)
            self.assert_running(peer_daemon, peer_host)

    def test_recorded_end_rechecks_tracked_generation(self):
        root = self.parent / "lab-synthetic"
        launch = {"pid": 20, "unique": 100}
        tracked = {"pid": 21, "unique": 101}
        manifest = {"ending": True, "ended": True, "boot": self.lab["boot_id"](),
                    "owner": "fixture", "process": launch, "tracked": [tracked]}
        manifest["end_record"] = {"version": 1, "registration": self.lab["content_digest"](manifest),
                                  "unattributed": 0}
        replacement = {"pid": 21, "unique": 102}
        with mock.patch.dict(self.lab, owned=lambda *_: ({}, {21}), host_records=lambda _: (),
                             root_in_use=lambda *_: False, launch_environment=lambda _: set(),
                             process_unique=lambda pid: replacement["unique"] if pid == 21 else None):
            self.assertEqual(self.lab["require_ended"](root, manifest), 1)
            changed = {**manifest, "owner": "substituted"}
            with self.assertRaisesRegex(self.lab["Refused"], "unverified lab process identity"):
                self.lab["require_ended"](root, changed)
            with mock.patch.dict(self.lab, process_unique=lambda pid: tracked["unique"] if pid == 21 else None):
                with self.assertRaisesRegex(self.lab["Refused"], "live registered lab process"):
                    self.lab["require_ended"](root, manifest)

        unique = replacement["unique"]

        def foreign_process(pid, flavor, arg, buf, size):
            if pid != tracked["pid"]:
                ctypes.set_errno(errno.ESRCH)
                return 0
            if flavor != self.lab["PROC_PIDUNIQIDENTIFIERINFO"]:
                ctypes.set_errno(errno.EPERM)
                return 0
            struct.pack_into("=QQII", buf, 16, unique, 1, 2, 1)
            return size

        kernel = mock.Mock(proc_pidinfo=foreign_process)
        with mock.patch.dict(self.lab, LIB=kernel, owned=lambda *_: ({}, set()),
                             host_records=lambda _: (), root_in_use=lambda *_: False):
            with self.assertRaisesRegex(self.lab["Refused"], "unverified process identity"):
                self.process(tracked["pid"])
            self.assertEqual(self.lab["require_ended"](root, manifest), 0)
            unique = tracked["unique"]
            with self.assertRaisesRegex(self.lab["Refused"], "live registered lab process"):
                self.lab["require_ended"](root, manifest)
            kernel.proc_pidinfo = lambda *_: 0
            with self.assertRaisesRegex(self.lab["Refused"], "unverified process identity"):
                self.lab["require_ended"](root, manifest)
    def test_end_rechecks_unattributed_processes_before_recording_success(self):
        root = self.parent / "lab-synthetic"
        launch = {"pid": 20, "unique": 100}
        for case in ("transient", "persistent", "associated", "unreadable", "owned",
                     "unverified-host"):
            with self.subTest(case=case):
                manifest = {"directory": [1, 2], "sandbox": {}, "tracked": [],
                            "process": launch, "owner": "fixture", "boot": "fixture"}
                clock = 0
                observations = []
                signals = []

                def sleep(seconds):
                    nonlocal clock
                    clock += seconds

                def census(*_):
                    live = {20: launch} if case == "owned" else {}
                    return live, set() if case == "transient" and clock >= 2 else {21}

                def environment(_):
                    if case == "unreadable":
                        raise self.lab["Refused"]("unreadable process environment")
                    return set()

                def root_in_use(_, candidates):
                    observations.append(clock)
                    return case == "associated"

                with mock.patch.dict(
                    self.lab, lab_lock=lambda *_: nullcontext((None, manifest, None)),
                    private_dir=lambda _: [1, 2], sandbox_ids=lambda _: {}, owned=census,
                    host_records=lambda _: (21,) if case == "unverified-host" else (),
                    save=lambda *_: None, launch_environment=environment, root_in_use=root_in_use,
                    signal_process=lambda identity, _: signals.append(identity),
                ), mock.patch.object(time, "monotonic", side_effect=lambda: clock), \
                        mock.patch.object(time, "sleep", side_effect=sleep), redirect_stdout(io.StringIO()):
                    if case in ("transient", "persistent"):
                        self.lab["end"](root.parent, root)
                        self.assertEqual(manifest["end_record"]["unattributed"], int(case == "persistent"))
                        self.assertGreater(len(observations), 1)
                        if case == "persistent":
                            self.assertGreaterEqual(observations[-1] - observations[0], 10)
                    else:
                        with self.assertRaises(self.lab["Refused"]):
                            self.lab["end"](root.parent, root)
                        self.assertNotIn("end_record", manifest)
                if case == "owned":
                    self.assertTrue(signals)
                    self.assertTrue(all(identity == launch for identity in signals))
                else:
                    self.assertFalse(signals)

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

        self.assertIn("No identified lab process left after at least 15 s.", self.call("end", first))
        self.assertIsNone(self.process(daemon))
        self.assertIsNone(self.process(host))
        self.assert_running(other_daemon, other_host)

    @hosted_only
    def test_named_scratch_root_runs_a_lab(self):
        scratch = self.outside_root()
        # The longest registry path that start accepts, so the socket below is exactly at the limit.
        registry = self.private(scratch, "r" * (67 - len(os.fsencode(scratch)) - 1))
        far, far_daemon, far_host = self.start_lab(registry, scratch)
        near, near_daemon, near_host = self.start_lab()
        self.assertEqual(far.parent, registry)

        endpoint = far / "data" / "run" / "fx-herdr.sock"
        endpoint.parent.mkdir()
        self.assertEqual(len(os.fsencode(endpoint)), 103)
        with socket.socket(socket.AF_UNIX) as listener:
            listener.bind(str(endpoint))
        endpoint.unlink()

        # Without the root that placed it, no command reaches the lab.
        other_root = self.private(scratch, "other")
        for command in (["list"], ["end", far], ["clean", "--dry-run", far]):
            self.assertEqual(self.call(*command, ok=False, registry=registry),
                             "Refusing: lab registry must be a canonical directory inside system temp\n")
            self.assertIn("AO_SCRATCH_ROOT", self.call(*command, ok=False, registry=registry, scratch=other_root))
        # The registration holds the path as text, so another spelling of the same folder is refused.
        respelled, respelled_root = (pathlib.Path("/System/Volumes/Data") / path.relative_to("/")
                                     for path in (registry, scratch))
        self.assertTrue(os.path.samefile(respelled, registry))
        registration = (far / "lab.json").read_bytes()
        for command in (["end"], ["clean", "--dry-run"], ["clean"]):
            self.assertIn(f"Use the path the lab was started with: {far}", self.call(
                *command, respelled / far.name, ok=False, registry=respelled, scratch=respelled_root))
        self.assertEqual((far / "lab.json").read_bytes(), registration)
        self.assertTrue((far / "data" / "evidence").is_file())
        self.assert_running(far_daemon, far_host)

        self.assertIn(str(far / "data"), self.call("list", registry=registry, scratch=scratch))
        self.assertIn("No identified lab process left", self.call("end", far, registry=registry, scratch=scratch))
        self.assertIsNone(self.process(far_daemon))
        self.assertIsNone(self.process(far_host))
        beside = scratch / "beside"
        beside.write_text("not in a lab")
        self.assertIn("data/evidence", self.call("clean", "--dry-run", far, registry=registry, scratch=scratch))
        self.assertIn("Evidence kept", self.call("clean", far, registry=registry, scratch=scratch))
        self.assertEqual(list((far / "data").iterdir()), [])
        self.assertTrue((far / "daemon.log").is_file())
        self.assertEqual(beside.read_text(), "not in a lab")
        self.assert_running(near_daemon, near_host)

    def start_lab_outside_system_temp(self):
        scratch = self.outside_root()
        return scratch, *self.start_lab(self.private(scratch, "r"), scratch)

    @hosted_only
    def test_end_and_clean_leave_a_lab_under_an_unnamed_root_alone(self):
        near, near_daemon, near_host = self.start_lab()
        _, far, far_daemon, far_host = self.start_lab_outside_system_temp()
        files = {path: path.read_bytes() for path in far.rglob("*") if path.is_file()}
        # These commands do not know the other lab's root.
        self.assertIn("No identified lab process left", self.call("end", near))
        self.assertIsNone(self.process(near_daemon))
        self.assertIsNone(self.process(near_host))
        self.assert_running(far_daemon, far_host)
        self.call("clean", "--dry-run", near)
        self.assertIn("Evidence kept", self.call("clean", near))
        self.assert_running(far_daemon, far_host)
        self.assertEqual({path: path.read_bytes() for path in far.rglob("*") if path.is_file()}, files)

    @hosted_only
    def test_end_refuses_a_false_claim_to_a_lab_outside_system_temp(self):
        near, near_daemon, near_host = self.start_lab()
        scratch, far, far_daemon, far_host = self.start_lab_outside_system_temp()
        running = (near_daemon, near_host, far_daemon, far_host)
        owner = json.loads((far / "lab.json").read_text())["owner"]

        def refused_for(pid):
            refusal = self.call("end", near, ok=False)
            self.assertIn("incomplete process census", refusal)
            unverified = json.loads(refusal.partition("Unverified PIDs: ")[2].partition("]")[0] + "]")
            self.assertIn(pid, unverified)
            self.assert_running(*running, pid)
            return unverified

        # The launcher exits at once, so the claimant has no living ancestor, like a detached lab host.
        launcher = ("import subprocess, sys; print(subprocess.Popen([sys.executable, sys.argv[1], 'host'], "
                    "start_new_session=True, stdout=subprocess.DEVNULL).pid)")
        link = scratch / "link"
        link.symlink_to(far.parent, target_is_directory=True)
        for claim, root, token in (("wrong token", far, "0" * 64), ("copied token", far, owner),
                                   ("no registration", far.with_name("lab-unregistered"), owner),
                                   ("link", link / far.name, owner)):
            with self.subTest(claim=claim):
                claimant = self.process(int(subprocess.check_output(
                    [sys.executable, "-c", launcher, self.fixture], text=True, timeout=30,
                    env={"AO_LAB_OWNER": token, "AO_DATA_DIR": str(root / "data"),
                         "AO_RUN_FILE": str(root / "running.json")})))
                self.addCleanup(self.reap_fixture, [claimant])
                # The real neighbour is still recognised, so only the claim is refused.
                self.assertNotIn(far_daemon, refused_for(claimant["pid"]))
                self.reap_fixture([claimant])

        marker = scratch / ".git"
        for name, spoil, restore in (
            ("other users can write", lambda: scratch.chmod(0o770), lambda: scratch.chmod(0o700)),
            ("repository", marker.mkdir, marker.rmdir),
        ):
            with self.subTest(folder=name):
                spoil()
                refused_for(far_daemon)
                restore()

    @hosted_only
    def test_lab_outside_system_temp_is_recognised_only_on_an_accepted_folder_and_drive(self):
        near, _, _ = self.start_lab()
        scratch, _, far_daemon, _ = self.start_lab_outside_system_temp()
        identity = self.process(far_daemon)

        def recognised(home):
            places = {"HOME": str(home), **{name: self.env[name] for name in ("AO_DATA_DIR", "AO_RUN_FILE")}}
            with mock.patch.dict(os.environ, places):
                return self.lab["registered_elsewhere"](near, identity, {})

        self.assertEqual(recognised(self.home), identity["unique"])
        self.private(scratch, ".ao")
        self.assertIsNone(recognised(scratch))
        ignores_ownership = (0x1000 | 0x200000, "/Volumes/Disk")
        with mock.patch.dict(self.lab, volume=lambda _: ignores_ownership):
            self.assertIsNone(recognised(self.home))
        self.assertEqual(recognised(self.home), identity["unique"])

    @hosted_only
    def test_recognition_refuses_a_claim_that_is_wrong_in_one_thing(self):
        near, _, _ = self.start_lab()
        # The home folder leaves room in the socket paths for one more folder, above the root.
        outer = tempfile.TemporaryDirectory(prefix="", dir=pathlib.Path.home().resolve())
        self.addCleanup(outer.cleanup)
        above = pathlib.Path(outer.name)
        scratch = self.private(above, "s")
        far, far_daemon, _ = self.start_lab(self.private(scratch, "r"), scratch)
        owner = json.loads((far / "lab.json").read_text())["owner"]
        hosts = far / "windows-pty-hosts.json"
        recorded = json.loads(hosts.read_text())
        places = {"HOME": str(self.home), **{name: self.env[name] for name in ("AO_DATA_DIR", "AO_RUN_FILE")}}

        def recognised(root=far, token=owner, host=True):
            # The recognition only reads, so no lab is ended and every claim meets the same two labs.
            with subprocess.Popen(
                [sys.executable, "-c", "import time; print(flush=True); time.sleep(60)"], stdout=subprocess.PIPE,
                env={"AO_LAB_OWNER": token, "AO_DATA_DIR": str(root / "data"),
                     "AO_RUN_FILE": str(root / "running.json")},
            ) as claimant:
                try:
                    # Python on macOS starts itself a second time. Its identity is final once it prints.
                    claimant.stdout.readline()
                    entry = [{"ptyHostPid": claimant.pid, "sessionId": "claim"}] if host else []
                    hosts.write_text(json.dumps(recorded + entry))
                    with mock.patch.dict(os.environ, places), \
                            mock.patch.dict(self.lab, signal_process=self.fail):
                        return self.lab["registered_elsewhere"](near, self.process(claimant.pid), {})
                finally:
                    claimant.kill()

        # Right in everything, so each refusal below comes from the one thing that is wrong.
        self.assertEqual(recognised(), self.process(far_daemon)["unique"])
        link = scratch / "link"
        link.symlink_to(far.parent, target_is_directory=True)
        for wrong, claim in (("path", {"root": link / far.name}), ("token", {"token": "0" * 64}),
                             ("host", {"host": False}),
                             ("registration", {"root": self.private(far.parent, "lab-unregistered")})):
            with self.subTest(wrong=wrong):
                self.assertIsNone(recognised(**claim), "the claim was accepted")

        marker = scratch / ".git"
        for wrong, spoil, restore in (
            ("other users can write", lambda: scratch.chmod(0o770), lambda: scratch.chmod(0o700)),
            ("everyone can write above", lambda: above.chmod(0o777), lambda: above.chmod(0o700)),
            ("repository", marker.mkdir, marker.rmdir),
        ):
            with self.subTest(wrong=wrong):
                spoil()
                try:
                    self.assertIsNone(recognised(), "the claim was accepted")
                finally:
                    restore()

    def recognition_of(self, service):
        # The recognition only compares the path of the lab to end, so that lab need not exist.
        places = {"HOME": str(self.home), **{name: self.env[name] for name in ("AO_DATA_DIR", "AO_RUN_FILE")}}
        with mock.patch.dict(os.environ, places), mock.patch.dict(self.lab, signal_process=self.fail):
            return self.lab["registered_elsewhere"](self.parent / "registry" / "lab-near", service, {})

    @hosted_only
    def test_recognition_refuses_a_process_number_that_was_used_again(self):
        _, _, far_daemon, _ = self.start_lab_outside_system_temp()
        service = self.process(far_daemon)
        self.assertEqual(self.recognition_of(service), service["unique"])
        # service is the first reading, and it was just accepted. The replaced reader answers only the second
        # reading, the one in launch_matches: by then another program has the number.
        another = {**service, "unique": service["unique"] + 1, "generation": service["generation"] + 1}
        with mock.patch.dict(self.lab, process=lambda pid: another):
            self.assertIsNone(self.recognition_of(service), "the process was accepted")

    @hosted_only
    def test_scratch_root_of_another_user_is_refused(self):
        scratch, far, far_daemon, _ = self.start_lab_outside_system_temp()
        service = self.process(far_daemon)
        named = {"HOME": str(self.home), "AO_SCRATCH_ROOT": str(scratch), "AO_LAB_PARENT": str(far.parent)}
        read = pathlib.Path.lstat

        def another_owner(path):
            info = read(path)
            if path != scratch:
                return info
            # Mode, device, inode and every other field stay real, so only the owner can be the reason.
            fields = {name: getattr(info, name) for name in dir(info) if name.startswith("st_")}
            return mock.Mock(**{**fields, "st_uid": info.st_uid + 1})

        def named_root():
            with mock.patch.dict(os.environ, named):
                return self.lab["registry"](create=False)

        self.assertEqual(named_root(), far.parent)
        self.assertEqual(self.recognition_of(service), service["unique"])
        with mock.patch.object(pathlib.Path, "lstat", another_owner):
            with self.subTest(reached_from="named root"), \
                    self.assertRaisesRegex(self.lab["Refused"], "must be a private folder"):
                named_root()
            with self.subTest(reached_from="recognition"):
                self.assertIsNone(self.recognition_of(service), "the lab was accepted")

    def store(self, *args, ok=True, registry=None):
        result = subprocess.run([sys.executable, "-I", SCRIPT.with_name("ao-lab-store.py"), *args],
                                env=self.env if registry is None else dict(self.env, AO_LAB_PARENT=str(registry)),
                                text=True, capture_output=True, timeout=60)
        self.assertEqual(result.returncode == 0, ok, result.stdout + result.stderr)
        return result.stdout + result.stderr

    @hosted_only
    def test_labs_share_one_dependency_store_beside_them_and_nothing_of_the_home(self):
        (self.parent / "report-environment").touch()
        self.env.update(NPM_TOKEN="caller-token", AO_WARM_DIR=str(self.home / "warm"),
                        npm_config_cache=str(self.home / ".npm"), npm_config_userconfig=str(self.home / ".npmrc"))
        store = self.parent / "registry" / "dependencies"
        labs = [self.start_lab()[0] for _ in range(2)]
        for root in labs:
            environment = json.loads((root / "data" / "environment").read_text())
            outside = {name: value for name, value in environment.items()
                       if str(self.parent) in value and not value.startswith(str(root))}
            self.assertEqual(outside, {"AO_WARM_DIR": str(store), "npm_config_cache": str(store / "npm-cache")})
            self.assertNotIn("caller-token", environment.values())
        self.assertEqual(list(self.home.iterdir()), [])

        kept = self.parent / "kept"
        kept.write_text("outside the store")
        (store / "npm-cache" / "link").symlink_to(kept)
        self.assertIn("Nothing deleted", self.store())
        self.assertIn(str(labs[0] / "data"), self.store("delete", ok=False))
        for root in labs:
            self.assertTrue(store.is_dir())
            self.call("end", root)
            self.call("clean", "--dry-run", root)
            self.call("clean", root)
        self.assertTrue((store / "npm-cache" / "link").is_symlink())
        # After a restart a kept record holds an earlier boot, so that lab cannot be verified and still blocks.
        record = labs[0] / "lab.json"
        record.write_text(json.dumps(dict(json.loads(record.read_text()), boot="an earlier boot")))
        refusal = self.store("delete", ok=False)
        self.assertIn(f"{labs[0]}: stale lab boot identity", refusal)
        self.assertIn("move its folder out of the scratch root (never remove it, the evidence is kept)", refusal)
        self.assertIn("End running labs with scripts/ao-lab.sh end", refusal)
        self.assertTrue(store.is_dir())
        # Doing what the refusal says lets the next delete through.
        labs[0].rename(self.parent / "set-aside")
        self.assertIn(f"Deleted {store}", self.store("delete"))
        (self.parent / "set-aside").rename(labs[0])
        self.assertEqual(sorted((self.parent / "registry").iterdir()), sorted(labs))
        self.assertEqual(kept.read_text(), "outside the store")
        self.assertIn("No dependency store", self.store("delete"))

    @hosted_only
    def test_start_refuses_a_store_folder_that_is_a_link_or_not_private(self):
        def link(folder, elsewhere):
            shutil.rmtree(folder)
            folder.symlink_to(elsewhere, target_is_directory=True)

        def mode(folder, _):
            folder.chmod(0o755)

        def owner(folder, _):
            # Given back first, because the temp folder cannot be removed otherwise.
            self.addCleanup(subprocess.run, ["sudo", "-n", "chown", str(os.getuid()), folder], check=True)
            subprocess.run(["sudo", "-n", "chown", "root", folder], check=True)

        folders = ("dependencies", "dependencies/npm-cache", "dependencies/.ao-cache-v2",
                   "dependencies/.ao-cache-v2/node_modules")
        for number, (name, spoil) in enumerate(itertools.product(folders, (link, mode, owner))):
            with self.subTest(folder=name, wrong=spoil.__name__):
                registry = self.private(self.parent, f"registry-{number}")
                elsewhere = self.private(self.parent, f"elsewhere-{number}")
                for folder in folders:
                    self.private(registry, folder)
                spoil(registry / name, elsewhere)
                try:
                    refusal = self.call("start", "--", self.fixture, "daemon", ok=False, registry=registry)
                    self.assertIn(f"unsafe or noncanonical lab directory {registry / name}\n", refusal)
                finally:
                    # Without the check, start runs the stand-in, and only this ends it.
                    for root in registry.glob("lab-*"):
                        self.adopt(root)
                self.assertEqual(list(elsewhere.iterdir()), [])
                if name == "dependencies":
                    for args in ((), ("delete",)):
                        self.assertIn("unsafe or noncanonical", self.store(*args, ok=False, registry=registry))

    def test_system_temp_registry_does_not_depend_on_the_scratch_root(self):
        default = pathlib.Path("/tmp").resolve() / f"ao-labs-{os.getuid()}"
        with mock.patch.dict(os.environ, {"HOME": str(self.home)}):
            for name in ("AO_LAB_PARENT", "AO_SCRATCH_ROOT"):
                os.environ.pop(name, None)
            self.assertEqual(self.lab["registry"](create=False), default)
            os.environ["AO_SCRATCH_ROOT"] = ""
            self.assertEqual(self.lab["registry"](create=False), default)
        for root in ("/", "relative", self.home, self.parent / "not-connected"):
            self.assertIn("PROCESSES", self.call("list", scratch=root))

    def test_scratch_root_names_the_default_registry(self):
        scratch = self.outside_root()
        # The per-user temp folder alone is too long for this registry, so the limit is raised here.
        with mock.patch.dict(os.environ, {"HOME": str(self.home), "AO_SCRATCH_ROOT": str(scratch)}), \
                mock.patch.dict(self.lab, SOCKET_PATH_MAX=200):
            os.environ.pop("AO_LAB_PARENT", None)
            expected = scratch / f"ao-labs-{os.getuid()}"
            self.assertEqual(self.lab["registry"](create=False), expected)
            self.assertFalse(expected.exists())
            self.assertEqual(self.lab["registry"](create=True), expected)
            self.assertEqual(expected.stat().st_mode & 0o777, 0o700)

    def test_refused_scratch_roots(self):
        outside = self.outside_root()
        self.home = self.private(outside, "home")
        self.env["HOME"] = str(self.home)
        state = self.private(self.home, ".ao")
        scratch = self.private(outside, "s")
        registry = self.private(scratch, "r")
        self.assertIn("PROCESSES", self.call("list", registry=registry, scratch=scratch))

        def refused(message, root, parent):
            with self.subTest(message=message, root=str(root), registry=str(parent)):
                for command in (["list"], ["start", "--", self.fixture, "daemon"],
                                ["end", parent / "lab-x"], ["clean", "--dry-run", parent / "lab-x"]):
                    self.assertIn(message, self.call(*command, ok=False, registry=parent, scratch=root))

        overlap = "overlaps real service state"
        refused(overlap, self.home, self.private(self.home, "r"))
        refused(overlap, outside, self.private(outside, "r"))
        refused(overlap, state, self.private(state, "r"))
        refused(overlap, state / "r", self.private(state / "r", "r"))
        refused(overlap, "/", registry)
        refused("canonical", "relative", registry)
        refused("canonical", scratch, scratch)
        refused("canonical", scratch, self.private(outside, "beside"))
        refused("canonical", scratch, scratch / ".." / "s" / "r")

        alias = outside / "alias"
        alias.symlink_to(scratch, target_is_directory=True)
        refused("canonical", alias, alias / "r")
        refused("canonical", alias, registry)
        inner = scratch / "inner"
        inner.symlink_to(registry, target_is_directory=True)
        refused("canonical", scratch, inner)
        # Path.resolve() leaves these two spellings of the state folder as they are.
        firmlink = pathlib.Path("/System/Volumes/Data") / state.relative_to("/")
        refused(overlap, firmlink, firmlink / "r")
        other_case = self.home / ".AO"
        if other_case.exists():
            refused(overlap, other_case, other_case / "r")

        refused("not available", outside / "not-connected", outside / "not-connected" / "r")
        self.assertFalse((outside / "not-connected").exists())
        shared = self.private(scratch, "shared")
        below = self.private(shared, "r")
        for folder, parent in ((scratch, registry), (shared, below)):
            for mode in (0o770, 0o707, 0o777):
                folder.chmod(mode)
                refused("private folder", scratch, parent)
            folder.chmod(0o700)
        for mode, accepted in ((0o770, True), (0o1777, True), (0o777, False)):
            outside.chmod(mode)
            if accepted:
                self.assertIn("PROCESSES", self.call("list", registry=registry, scratch=scratch))
            else:
                refused("everyone can write", scratch, registry)
        outside.chmod(0o700)
        # start checks the path length first, so this registry sits directly below a short root.
        short = self.outside_root()
        unsafe = self.private(short, "r")
        unsafe.chmod(0o755)
        refused("unsafe", short, unsafe)

        self.assertIn("PROCESSES", self.call("list", registry=registry, scratch=scratch))
        self.assertEqual(list(registry.iterdir()), [])

    def test_scratch_root_avoids_service_data_kept_on_the_same_drive(self):
        drive = self.outside_root()
        state = self.private(self.home, ".ao")
        data = self.private(drive, "data")
        worktrees = self.private(drive, "worktrees")
        (state / "data").symlink_to(data, target_is_directory=True)
        (data / "worktrees").symlink_to(worktrees, target_is_directory=True)
        (state / "gone").symlink_to(drive / "gone" / "deep", target_is_directory=True)
        (state / "note").symlink_to(drive / "missing-file")
        scratch = self.private(drive, "s")
        registry = self.private(scratch, "r")
        self.assertIn("PROCESSES", self.call("list", registry=registry, scratch=scratch))
        overlap = "overlaps real service state"
        for root in (data, worktrees, drive, self.private(drive, "gone")):
            with self.subTest(root=root.name):
                inside = self.private(root, "r")
                self.assertIn(overlap, self.call("list", ok=False, registry=inside, scratch=root))

        # The caller's own service paths: a scratch home beside the registry is the normal layout.
        mine = self.private(scratch, "mine")
        labs = self.private(mine, "labs")
        nested = self.private(labs, "data")
        for data_dir, run_file, parent, accepted in (
            (mine / "data", mine / "running.json", labs, True),
            (mine, mine / "running.json", labs, False),
            (nested, mine / "running.json", labs, False),
            (mine / "data", labs / "running.json", labs, False),
            (mine / "data", nested / "running.json", labs, False),
        ):
            with self.subTest(data=str(data_dir), run=str(run_file)):
                self.env.update(AO_DATA_DIR=str(data_dir), AO_RUN_FILE=str(run_file))
                output = self.call("list", ok=accepted, registry=parent, scratch=scratch)
                self.assertIn("PROCESSES" if accepted else overlap, output)

    def test_scratch_root_also_avoids_the_real_home_and_shared_volumes(self):
        outside = self.outside_root()
        account = self.private(outside, "account")
        self.private(account, ".ao")
        registry = self.private(account, "r")
        refusal = self.lab["Refused"]
        with mock.patch.dict(os.environ, {"HOME": str(self.home), "AO_SCRATCH_ROOT": str(account),
                                          "AO_LAB_PARENT": str(registry)}):
            self.assertEqual(self.lab["registry"](create=False), registry)
            drive = subprocess.check_output(["/bin/df", "-P", registry], text=True).splitlines()[1]
            self.assertEqual(self.lab["volume"](registry)[1], drive.split(maxsplit=5)[5])
            # A lab or a test often runs with its own HOME. The account's home still counts.
            entry = mock.Mock(pw_dir=str(account))
            with mock.patch.object(pwd, "getpwuid", return_value=entry), \
                    self.assertRaisesRegex(refusal, "overlaps real service state"):
                self.lab["registry"](create=False)
            for flags, message in ((0x1000 | 0x200000, "/Volumes/Disk ignores file ownership.*Get Info"),
                                   (0, "/Volumes/Disk is not a local drive")):
                with self.subTest(flags=hex(flags)), \
                        mock.patch.dict(self.lab, volume=lambda _: (flags, "/Volumes/Disk")), \
                        self.assertRaisesRegex(refusal, message):
                    self.lab["registry"](create=False)

    def test_start_refuses_a_repository_and_a_path_too_long_for_sockets(self):
        scratch = self.outside_root()
        start = ("start", "--", self.fixture, "daemon")
        registry = self.private(scratch, "r")
        marker = scratch / ".git"
        for make, remove in ((lambda: marker.write_text("gitdir: elsewhere"), marker.unlink),
                             (marker.mkdir, marker.rmdir)):
            make()
            self.assertIn("repository", self.call(*start, ok=False, registry=registry, scratch=scratch))
            self.assertIn("PROCESSES", self.call("list", registry=registry, scratch=scratch))
            remove()
        long = self.private(scratch, "r" * (68 - len(os.fsencode(scratch)) - 1))
        refusal = self.call(*start, ok=False, registry=long, scratch=scratch)
        self.assertIn("103 bytes", refusal)
        self.assertIn("at most 67 bytes", refusal)
        self.assertIn("PROCESSES", self.call("list", registry=long, scratch=scratch))
        self.assertEqual([*registry.iterdir(), *long.iterdir()], [])

    def test_end_excludes_verified_peer_hosts_after_their_daemons_exit(self):
        first, daemon, host = self.start_lab()
        other_registry = self.parent / "other-registry"
        other_registry.mkdir(mode=0o700)
        self.fixture.with_name("peer-workspace").mkdir()
        cross_peer, cross_daemon, cross_host = self.start_lab(other_registry)
        local_peer, local_daemon, local_host = self.start_lab()
        self.exit_daemon(cross_daemon, cross_host)
        self.exit_daemon(local_daemon, local_host)

        manifest = cross_peer / "lab.json"
        original = manifest.read_text()
        invalid = json.loads(original)
        invalid["owner"] = "mismatched launch marker"
        manifest.write_text(json.dumps(invalid))
        try:
            refusal = self.call("end", first, ok=False)
            self.assertRegex(refusal, rf"Unverified PIDs: \[[^\]]*\b{cross_host}\b")
            self.assert_running(daemon, host, cross_host, local_host)
        finally:
            manifest.write_text(original)

        self.assertIn("No identified lab process left after at least 15 s.", self.call("end", first))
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
        self.assertIn("successfully ended", self.call("clean", "--dry-run", root, ok=False))
        self.assertTrue((root / "data" / "evidence").is_file())


if __name__ == "__main__":
    unittest.main()
