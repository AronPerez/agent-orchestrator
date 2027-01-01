import ctypes
from contextlib import contextmanager
import errno
import fcntl
from functools import cache
import hashlib
import json
import os
from pathlib import Path
import pwd
import re
import secrets
import signal
import socket
import stat
import struct
import subprocess
import sys
import tempfile
import time

TEMP = Path("/tmp").resolve()
MANIFEST = "lab.json"
STATE_DIRS = ("data", "home", "tmp")
PENDING = ".cleanup-pending"
DIRECTORY_FLAGS = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
RENAME_EXCL = 0x00000004
WAIT_SECONDS = 15
CENSUS_RECHECK_SECONDS = 1
UNATTRIBUTED_RECHECK_SECONDS = 10
CTL_KERN = 1
KERN_PROCARGS2 = 49
PROC_UID_ONLY = 4
PROC_PIDT_SHORTBSDINFO = 13
PROC_PIDUNIQIDENTIFIERINFO = 17
PROC_PIDT_BSDINFOWITHUNIQID = 18
BSD_INFO_SIZE = 136
UNIQUE_INFO_SIZE = 56
SHORT_INFO_SIZE = 64
SZOMB = 5
SCRATCH_ROOT = "AO_SCRATCH_ROOT"
MNT_LOCAL = 0x00001000
MNT_IGNORE_OWNERSHIP = 0x00200000
# The longest socket that every lab service opens below its registry. Darwin allows 103 bytes and a NUL.
LAB_SOCKET = "/lab-xxxxxxxx/data/run/fx-herdr.sock"
SOCKET_PATH_MAX = 103
LIB = None


class Refused(Exception):
    pass


def process(pid, *, ignore_zombie=True):
    if type(pid) is not int or not 1 < pid <= 2**31 - 1:
        raise Refused("invalid process identity")
    buf = ctypes.create_string_buffer(BSD_INFO_SIZE + UNIQUE_INFO_SIZE)
    ctypes.set_errno(0)
    size = LIB.proc_pidinfo(pid, PROC_PIDT_BSDINFOWITHUNIQID, ctypes.c_uint64(0), buf, len(buf))
    error = ctypes.get_errno()
    if not size and error == errno.ESRCH:
        return None
    if size != len(buf):
        raise Refused(f"unverified process identity for PID {pid}")
    status, parent_pid, uid = struct.unpack_from("=I8xII", buf, 4)
    unique, parent, generation, original_parent_generation = struct.unpack_from(
        "=QQII", buf, BSD_INFO_SIZE + 16
    )
    if status == SZOMB and ignore_zombie:
        return None
    if uid != os.getuid() or not unique or not generation:
        raise Refused(f"unverified process identity for PID {pid}")
    return {"pid": pid, "unique": unique, "parent": parent, "generation": generation,
            "parent_pid": parent_pid, "original_parent_generation": original_parent_generation}


def launch_environment(pid):
    mib = (ctypes.c_int * 3)(CTL_KERN, KERN_PROCARGS2, pid)
    buf = ctypes.create_string_buffer(1024 * 1024)
    size = ctypes.c_size_t(len(buf))
    if LIB.sysctl(mib, len(mib), buf, ctypes.byref(size), None, 0) or size.value < 4:
        raise Refused(f"unverified launch environment for PID {pid}")
    argc, = struct.unpack_from("=i", buf)
    _, _, args = buf.raw[4:size.value].partition(b"\0")
    fields = args.lstrip(b"\0").split(b"\0")
    if not 0 < argc < len(fields):
        raise Refused(f"unverified launch environment for PID {pid}")
    return {
        field for field in fields[argc:]
        if field.startswith((b"AO_LAB_OWNER=", b"AO_DATA_DIR=", b"AO_RUN_FILE="))
    }


def signal_process(identity, signum):
    # Darwin checks the PID generation in the same kernel operation that signals it.
    token = (ctypes.c_uint32 * 8)(0, 0, 0, 0, 0, identity["pid"], 0, identity["generation"])
    result = LIB.proc_signal_with_audittoken(ctypes.byref(token), signum)
    if result < 0:
        result = ctypes.get_errno()
    if result not in (0, errno.ESRCH):
        raise Refused(f"could not signal owned PID {identity['pid']}: {os.strerror(result)}")


def processes():
    # Only kernel identity metadata is collected for the same-user process census.
    needed = LIB.proc_listpids(PROC_UID_ONLY, os.getuid(), None, 0)
    if needed <= 0:
        raise Refused("could not enumerate process identities")
    pids = (ctypes.c_int * (needed // ctypes.sizeof(ctypes.c_int) + 256))()
    size = LIB.proc_listpids(PROC_UID_ONLY, os.getuid(), pids, ctypes.sizeof(pids))
    if not 0 < size < ctypes.sizeof(pids) or size % ctypes.sizeof(ctypes.c_int):
        raise Refused("incomplete process census")
    found = {}
    unclear = set()
    for pid in pids[:size // ctypes.sizeof(ctypes.c_int)]:
        if pid <= 1:
            continue
        try:
            identity = process(pid)
        except Refused:
            unclear.add(pid)
            continue
        if identity:
            found[pid] = identity
    return found, unclear


def private_dir(path):
    info = path.lstat()
    if (path.resolve(strict=True) != path or not stat.S_ISDIR(info.st_mode)
            or info.st_uid != os.getuid() or stat.S_IMODE(info.st_mode) != 0o700):
        raise Refused(f"unsafe or noncanonical lab directory {path}")
    return [info.st_dev, info.st_ino]


def beneath(path, parent):
    return path != parent and parent in path.parents


def validate_registry_path(parent):
    if not beneath(parent, TEMP) or parent.resolve() != parent:
        raise Refused("lab registry must be a canonical directory inside system temp")
    real_state = (Path.home() / ".ao").resolve()
    if parent == real_state or beneath(parent, real_state) or beneath(real_state, parent):
        raise Refused("lab registry overlaps real service state")


def same_folder(first, second):
    try:
        return os.path.samefile(first, second)
    except (FileNotFoundError, NotADirectoryError):
        return first == second


def inside(path, folder):
    # By identity, not text: other letter case and /System/Volumes/Data name the same folder.
    return any(same_folder(entry, folder) for entry in (path, *path.parents))


def service_places():
    # A lab or a test often runs with its own HOME. The account's home still holds the real service.
    for home in {Path.home(), Path(pwd.getpwuid(os.getuid()).pw_dir)}:
        state = home / ".ao"
        yield state.resolve()
        # Service data can be linked to the drive that the scratch root is on.
        for folder in (state, state / "data"):
            if folder.is_dir():
                yield from (entry.resolve() for entry in folder.iterdir() if entry.is_symlink())


def overlaps_service(root, parent):
    if any(inside(root, place) or inside(place, root) for place in service_places()):
        return True
    # Workers keep their own data, run file and registry side by side in the scratch root,
    # so these two are compared with the registry only.
    if data := os.environ.get("AO_DATA_DIR"):
        data = Path(data).resolve()
        if inside(parent, data) or inside(data, parent):
            return True
    run_file = os.environ.get("AO_RUN_FILE")
    return bool(run_file) and inside(Path(run_file).resolve().parent, parent)


def volume(path):
    buf = ctypes.create_string_buffer(4096)
    statfs = getattr(LIB, "statfs$INODE64", None) or LIB.statfs
    if statfs(os.fsencode(path), buf):
        raise Refused(f"could not read the drive of {path}")
    flags, = struct.unpack_from("=I", buf, 64)
    return flags, os.fsdecode(buf.raw[88:88 + 1024].partition(b"\0")[0])


def validate_scratch_registry(root, parent):
    if not beneath(parent, root) or root.resolve() != root or parent.resolve() != parent:
        raise Refused(f"lab registry must be a canonical directory inside system temp or {SCRATCH_ROOT}")
    if not root.is_dir():
        raise Refused(f"{SCRATCH_ROOT} {root} is not available. Connect its drive or name another folder")
    if overlaps_service(root, parent):
        raise Refused("lab registry overlaps real service state")
    for folder in parent.parents:
        info = folder.lstat()
        if inside(folder, root) and (info.st_uid != os.getuid() or info.st_mode & 0o022):
            raise Refused(f"{folder} must be a private folder: yours, and not writable by other users")
        if info.st_mode & stat.S_IWOTH and not info.st_mode & stat.S_ISVTX:
            raise Refused(f"everyone can write to {folder}, which is above {SCRATCH_ROOT}")
    flags, drive = volume(parent if parent.exists() else root)
    if not flags & MNT_LOCAL:
        raise Refused(f"{drive} is not a local drive")
    if flags & MNT_IGNORE_OWNERSHIP:
        raise Refused(f"{drive} ignores file ownership, so a lab there is not private. In Finder, open Get Info "
                      'for that drive and turn off "Ignore ownership on this volume"')


def refuse_repository(parent):
    for folder in (parent, *parent.parents):
        if os.path.lexists(folder / ".git"):
            raise Refused(f"lab registry is inside the repository or worktree {folder}")


def validate_placement(parent):
    refuse_repository(parent)
    limit = SOCKET_PATH_MAX - len(LAB_SOCKET)
    if len(os.fsencode(parent)) > limit:
        raise Refused(f"lab sockets would be longer than {SOCKET_PATH_MAX} bytes. "
                      f"The registry path may have at most {limit} bytes: {parent}")


def registry(create):
    named = os.environ.get(SCRATCH_ROOT)
    default = (Path(named) if named else TEMP) / f"ao-labs-{os.getuid()}"
    parent = Path(os.environ.get("AO_LAB_PARENT", default))
    if named and not beneath(parent, TEMP):
        validate_scratch_registry(Path(named), parent)
        if create:
            validate_placement(parent)
    else:
        validate_registry_path(parent)
    if create and parent == default:
        parent.mkdir(mode=0o700, exist_ok=True)
    if parent.exists() or parent.is_symlink():
        private_dir(parent)
    return parent


def read_json(path):
    if path.resolve() != path:
        raise Refused("noncanonical registration or host record")
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as source:
        info = os.fstat(source.fileno())
        if (not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid()
                or info.st_nlink != 1 or info.st_size > 4 * 1024 * 1024):
            raise Refused("unsafe registration or host record")
        return json.load(source)


def sandbox_ids(root):
    return {name: private_dir(root / name) for name in STATE_DIRS}


def save(root, manifest):
    with tempfile.NamedTemporaryFile(mode="w", dir=root, delete=False) as output:
        json.dump(manifest, output)
        output.flush()
        os.fsync(output.fileno())
    os.replace(output.name, root / MANIFEST)


@cache
def boot_id():
    result = subprocess.check_output(
        ["/usr/sbin/sysctl", "-n", "kern.bootsessionuuid"], text=True
    ).strip()
    if not result:
        raise Refused("could not read the current boot identity")
    return result


def load(parent, root):
    if root.parent != parent or not root.name.startswith("lab-"):
        raise Refused("refusing to end the real service or an unregistered lab")
    try:
        root_id = private_dir(root)
        manifest = read_json(root / MANIFEST)
        if manifest["root"] != str(root) and manifest["directory"] == root_id:
            raise Refused("unverified lab directory identity. "
                          f"Use the path the lab was started with: {manifest['root']}")
        if manifest["root"] != str(root) or manifest["directory"] != root_id:
            raise Refused("unverified lab directory identity")
        if manifest["boot"] != boot_id():
            raise Refused("stale lab boot identity")
        if manifest.get("ended") is True and os.path.lexists(root / PENDING):
            raise Refused(f"cleanup is pending. Inspect {PENDING} after any active cleanup finishes")
        if sandbox_ids(root) != manifest["sandbox"]:
            raise Refused("unverified lab sandbox identity")
        run_file = root / "running.json"
        if run_file.resolve() != run_file:
            raise Refused("noncanonical lab run file")
        try:
            run_pid = read_json(run_file)["pid"]
        except FileNotFoundError:
            pass
        else:
            if type(run_pid) is not int or run_pid != manifest["process"]["pid"]:
                raise Refused("unverified lab run-file identity")
        return manifest
    except FileNotFoundError as error:
        raise Refused("unregistered or incomplete lab") from error


def start(parent, binary):
    path = Path(binary).resolve(strict=True)
    real_state = (Path.home() / ".ao").resolve()
    if beneath(path, real_state) or not path.is_file() or not os.access(path, os.X_OK):
        raise Refused("expected an executable lab binary outside real service state")
    store = parent / "dependencies"
    for folder in (store, store / "npm-cache", store / ".ao-cache-v2", store / ".ao-cache-v2" / "node_modules"):
        folder.mkdir(mode=0o700, exist_ok=True)
        private_dir(folder)
    root = Path(tempfile.mkdtemp(prefix="lab-", dir=parent))
    for name in STATE_DIRS:
        (root / name).mkdir(mode=0o700)
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        port = listener.getsockname()[1]
    owner = secrets.token_hex(32)
    env = {
        "AO_LAB_OWNER": owner,
        "PATH": "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin",
        "HOME": str(root / "home"),
        "TMPDIR": str(root / "tmp"),
        "AO_DATA_DIR": str(root / "data"),
        "AO_RUN_FILE": str(root / "running.json"),
        "AO_PORT": str(port),
        "AO_TELEMETRY_REMOTE": "off",
        "AO_HARNESS_UPDATE_CHECKS": "off",
        "AO_WARM_DIR": str(store),
        "npm_config_cache": str(store / "npm-cache"),
    }
    boot = boot_id()
    lock = os.open(root / "lock", os.O_RDONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(lock, "rb") as handle:
        lock_id = file_id(os.fstat(handle.fileno()))
    with (root / "daemon.log").open("xb") as log:
        # Hold exec until the registration is durable. EOF abandons a failed launch.
        child = subprocess.Popen(
            [sys.executable, "-I", "-c",
             "import os, sys; sys.stdin.buffer.read(1) == b'1' and os.execv(sys.argv[1], sys.argv[1:])",
             str(path), "daemon"],
            cwd=root, env=env, start_new_session=True, stdin=subprocess.PIPE, stdout=log,
            stderr=subprocess.STDOUT,
        )
        with child.stdin as gate:
            identity = process(child.pid)
            if identity is None or identity["parent"] != process(os.getpid())["unique"]:
                raise Refused("could not establish the launched process identity")
            save(root, {"root": str(root), "directory": private_dir(root), "boot": boot,
                        "process": identity, "sandbox": sandbox_ids(root), "owner": owner,
                        "lock": lock_id, "tracked": [], "started": time.time()})
            gate.write(b"1")
    print(f"Registered isolated lab at {root}")


def host_records(root):
    data = root / "data"
    chat_dirs = (
        data / "chat-hosts",
        data / "claude-servers" / "chat-hosts",
        data / "codex-servers" / "chat-hosts",
    )
    for folder in chat_dirs:
        if folder.resolve() != folder:
            raise Refused("noncanonical chat host directory")
        if not folder.exists():
            continue
        for path in folder.iterdir():
            if path.is_symlink():
                raise Refused("noncanonical chat host record")
            if path.is_dir():
                yield from chat_records(path)
            elif path.name.endswith(".ready.json"):
                try:
                    yield read_json(path)["hostPid"]
                except FileNotFoundError:
                    continue
    registry_file = root / "windows-pty-hosts.json"
    try:
        for entry in read_json(registry_file):
            if entry["ptyHostPid"] != 0:
                yield entry["ptyHostPid"]
    except FileNotFoundError:
        pass


def chat_records(folder):
    for path in folder.iterdir():
        if path.name == "host.json":
            try:
                record = read_json(path)
            except FileNotFoundError:
                continue
            yield record["pid"]
            if record.get("providerPid"):
                yield record["providerPid"]
        elif path.name.endswith(".ready.json"):
            try:
                yield read_json(path)["hostPid"]
            except FileNotFoundError:
                continue


def peer_records(root):
    registrations = {}
    for peer in root.parent.glob("lab-*"):
        if peer == root:
            continue
        try:
            registration = load(root.parent, peer)
            if registration.get("ended"):
                continue
            daemon_pid = registration["process"]["pid"]
            registrations.setdefault(daemon_pid, []).append((peer, registration))
            for pid in set(host_records(peer)):
                if type(pid) is int and pid > 1 and pid != daemon_pid:
                    registrations.setdefault(pid, []).append((peer, registration))
        except (Refused, OSError, ValueError, TypeError, KeyError):
            continue
    return registrations


def launch_matches(root, manifest, identity, environment=None):
    expected = launch_markers(root, manifest)
    pid = identity["pid"]
    try:
        if environment is None:
            environment = launch_environment(pid)
        return expected <= environment and process(pid) == identity
    except Refused:
        return False


def launch_markers(root, manifest):
    return {
        os.fsencode(f"AO_LAB_OWNER={manifest['owner']}"),
        os.fsencode(f"AO_DATA_DIR={root / 'data'}"),
        os.fsencode(f"AO_RUN_FILE={root / 'running.json'}"),
    }


def registered_elsewhere(root, identity, peer_processes):
    pid = identity["pid"]
    for peer, registration in peer_processes.get(pid, ()):
        launched = registration["process"]
        if launched["pid"] == pid:
            matches = identity["unique"] == launched["unique"]
        else:
            matches = identity["unique"] > launched["unique"]
        if matches and launch_matches(peer, registration, identity):
            return launched["unique"]

    try:
        environment = launch_environment(pid)
        run_files = [field.removeprefix(b"AO_RUN_FILE=") for field in environment
                     if field.startswith(b"AO_RUN_FILE=")]
        if len(run_files) != 1:
            return None
        peer = Path(os.fsdecode(run_files[0])).parent
        if (root == peer or not peer.name.startswith("lab-")
                or not any(field.startswith(b"AO_LAB_OWNER=") for field in environment)
                or os.fsencode(f"AO_DATA_DIR={peer / 'data'}") not in environment
                or run_files[0] != os.fsencode(peer / "running.json")):
            return None
        if beneath(peer.parent, TEMP):
            validate_registry_path(peer.parent)
        else:
            # Its root may be unknown here. The folder above a registry passes the same checks as the root.
            validate_scratch_registry(peer.parent.parent, peer.parent)
            refuse_repository(peer.parent)
        private_dir(peer.parent)
        registration = load(peer.parent, peer)
        if registration.get("ended") or not launch_matches(peer, registration, identity, environment):
            return None
        launched = registration["process"]
        if launched["pid"] == pid:
            matches = launched["unique"] == identity["unique"]
        else:
            matches = identity["unique"] > launched["unique"] and (
                identity["parent"] == launched["unique"] or pid in host_records(peer)
            )
        if matches:
            return launched["unique"]
    except (Refused, OSError, ValueError, TypeError, KeyError):
        pass
    return None


def owned(root, manifest, verify_launch=True, *, refresh_census=True):
    found, unclear = processes()
    launched = manifest["process"]
    recorded = {launched["unique"]: launched["pid"]}
    for entry in manifest["tracked"]:
        if entry["unique"] == launched["unique"]:
            if entry["pid"] != launched["pid"]:
                raise Refused("unverified tracked launch identity")
        elif entry["parent"] not in recorded:
            raise Refused("unverified tracked process ancestry")
        recorded[entry["unique"]] = entry["pid"]
    current = found.get(launched["pid"])
    if current is None and launched["pid"] not in unclear:
        try:
            current = process(launched["pid"])
        except Refused:
            unclear.add(launched["pid"])
    root_matches = current is not None and current["unique"] == launched["unique"]
    if root_matches:
        found[current["pid"]] = current
    if verify_launch and root_matches and not launch_matches(root, manifest, current):
        raise Refused("unverified lab launch identity")

    hosts = set(host_records(root))
    if any(type(pid) is not int or pid <= 1 for pid in hosts):
        raise Refused("unverified detached host identity")
    peer_processes = peer_records(root)
    peers = set()
    active_ids = {entry["unique"] for entry in found.values()}
    init_info = ctypes.create_string_buffer(UNIQUE_INFO_SIZE)
    if LIB.proc_pidinfo(1, PROC_PIDUNIQIDENTIFIERINFO, ctypes.c_uint64(0),
                        init_info, len(init_info)) != len(init_info):
        raise Refused("incomplete process census; launchd identity is unverified")
    init_generation, = struct.unpack_from("=I", init_info, 32)

    def missing_ancestor(entry):
        if entry["unique"] <= launched["unique"] or entry["unique"] in peers:
            return False
        parent = entry["parent"]
        # An original parent that predates this lab cannot be part of the lab.
        if 1 < parent < launched["unique"]:
            return False
        # Reparented processes can report launchd as their parent but retain the earlier generation.
        if entry["parent_pid"] == 1 and entry["original_parent_generation"] != init_generation:
            return True
        return parent > launched["unique"] and parent not in active_ids and parent not in recorded

    tree = {}
    candidates = list(found.values())
    while True:
        added = []
        for entry in candidates:
            if recorded.get(entry["unique"]) == entry["pid"] or entry["parent"] in recorded:
                added.append(entry)
            elif (entry["pid"] in hosts and missing_ancestor(entry)
                  and launch_matches(root, manifest, entry)):
                added.append({**entry, "parent": launched["unique"]})
        if not added:
            break
        tree.update((entry["pid"], entry) for entry in added)
        recorded.update((entry["unique"], entry["pid"]) for entry in added)
        candidates = [entry for entry in candidates if entry["pid"] not in tree]

    # A lab's programs are always younger than its service, so an older one comes from a wrong record.
    if any(entry["unique"] < launched["unique"] for entry in (*manifest["tracked"], *tree.values())):
        raise Refused("the lab record or process tree holds a program older than the lab's service")

    if launched["pid"] in unclear or (current is not None and not root_matches):
        remaining = sorted(pid for pid in tree if pid != launched["pid"])
        raise Refused(f"stale or unverified lab process identity. Verified remaining PIDs: {remaining}")

    unresolved = []
    for entry in candidates:
        if missing_ancestor(entry):
            peer = registered_elsewhere(root, entry, peer_processes)
            if peer is None:
                unresolved.append(entry)
            else:
                peers.add(peer)
    uncertain = unclear | {
        entry["pid"] for entry in unresolved if entry["parent"] not in peers
    }
    uncertain.update(
        entry["pid"] for entry in tree.values()
        if entry["unique"] != launched["unique"] and (
            entry["unique"] in peers or entry["parent"] in peers
            or registered_elsewhere(root, entry, peer_processes) is not None
        )
    )
    for pid in hosts:
        if pid in tree:
            continue
        try:
            if pid in found or pid in unclear or process(pid) is not None:
                uncertain.add(pid)
        except Refused:
            uncertain.add(pid)
    missing_ancestry = {entry["pid"] for entry in unresolved} - hosts
    if refresh_census and uncertain and uncertain <= missing_ancestry:
        try:
            disappeared = all(process(pid, ignore_zombie=False) is None for pid in uncertain)
        except Refused:
            disappeared = False
        if disappeared:
            return owned(root, manifest, verify_launch, refresh_census=False)
    return tree, uncertain


@contextmanager
def open_directory(path, parent=None):
    fd = os.open(path, DIRECTORY_FLAGS, dir_fd=parent)
    try:
        yield fd
    finally:
        os.close(fd)


def file_id(info):
    return [info.st_dev, info.st_ino]


@contextmanager
def lab_lock(parent, root, writable=False):
    initial = load(parent, root)
    with open_directory(root) as folder:
        if file_id(os.fstat(folder)) != initial["directory"]:
            raise Refused("lab directory identity changed")
        access = os.O_RDWR if writable else os.O_RDONLY
        lock = os.open("lock", access | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=folder)
        with os.fdopen(lock, "r+b" if writable else "rb") as handle:
            info = os.fstat(handle.fileno())
            if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1 or info.st_uid != os.getuid():
                raise Refused("unsafe lab lock")
            try:
                fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError as error:
                raise Refused("lab is locked by another operation") from error
            manifest = load(parent, root)
            if manifest["directory"] != initial["directory"] or file_id(info) != file_id(
                os.stat("lock", dir_fd=folder, follow_symlinks=False)
            ):
                raise Refused("lab directory or lock identity changed")
            yield folder, manifest, handle


def own_ancestry():
    """Unique IDs of this command and every program above it, launchd included, whoever owns them."""
    unique_ids = set()
    pid = os.getpid()
    # Read launchd too: a program that it adopted still names its first parent.
    while pid:
        ids = ctypes.create_string_buffer(UNIQUE_INFO_SIZE)
        info = ctypes.create_string_buffer(SHORT_INFO_SIZE)
        for flavor, buf in ((PROC_PIDUNIQIDENTIFIERINFO, ids), (PROC_PIDT_SHORTBSDINFO, info)):
            if LIB.proc_pidinfo(pid, flavor, ctypes.c_uint64(0), buf, len(buf)) != len(buf):
                raise Refused("could not identify the programs that started this command")
        unique_ids.update(struct.unpack_from("=QQ", ids, 16))
        pid, = struct.unpack_from("=I", info, 4)
    return unique_ids


def end(parent, root):
    with lab_lock(parent, root) as (_, manifest, _):
        if manifest.get("ended"):
            raise Refused("lab has already ended")
        ancestry = own_ancestry()
        captured = {entry["unique"]: entry for entry in manifest["tracked"]}
        deadline = time.monotonic() + WAIT_SECONDS
        verified = {}
        uncertain = set()
        uncertain_since = None
        blocked_since = None
        verify_launch = True
        try:
            while True:
                if private_dir(root) != manifest["directory"] or sandbox_ids(root) != manifest["sandbox"]:
                    raise Refused("lab sandbox identity changed")
                verified, uncertain = owned(root, manifest, verify_launch)
                if any(entry["unique"] in ancestry
                       for entry in (manifest["process"], *manifest["tracked"], *verified.values())):
                    raise Refused("the lab record or process tree holds this command or a program that started it")
                verify_launch = False
                now = time.monotonic()
                if uncertain:
                    try:
                        if uncertain.intersection(verified) or uncertain.intersection(host_records(root)):
                            raise Refused("live or unverified registered lab host")
                        require_no_observed_lab_use(root, manifest, uncertain, teardown=True,
                                                    candidates_only=bool(verified))
                    except Refused as error:
                        uncertain_since = None
                        if blocked_since is None:
                            blocked_since = now
                        if (now - blocked_since >= CENSUS_RECHECK_SECONDS
                                or now >= deadline + UNATTRIBUTED_RECHECK_SECONDS):
                            raise Refused(f"incomplete process census; ownership is unverified: {error}") from error
                        time.sleep(0.25)
                        continue
                blocked_since = None
                if not uncertain or verified:
                    uncertain_since = None
                elif uncertain_since is None:
                    uncertain_since = now
                for entry in verified.values():
                    captured[entry["unique"]] = entry
                if not manifest.get("ending") or len(captured) > len(manifest["tracked"]):
                    manifest["ending"] = True
                    manifest["tracked"] = list(captured.values())
                    save(root, manifest)
                elapsed = WAIT_SECONDS - (deadline - time.monotonic())
                if elapsed >= WAIT_SECONDS:
                    if verified:
                        raise Refused("teardown deadline elapsed")
                    if uncertain and now - uncertain_since < UNATTRIBUTED_RECHECK_SECONDS:
                        if now >= deadline + UNATTRIBUTED_RECHECK_SECONDS:
                            raise Refused("teardown census recheck deadline elapsed")
                        time.sleep(CENSUS_RECHECK_SECONDS)
                        continue
                    manifest["ended"] = True
                    manifest["end_record"] = {
                        "version": 1, "registration": content_digest(manifest), "unattributed": len(uncertain)
                    }
                    save(root, manifest)
                    report_unattributed(len(uncertain))
                    print(f"Lab ended. No identified lab process left after at least {WAIT_SECONDS} s.")
                    return
                for entry in reversed(list(verified.values())):
                    signal_process(entry, signal.SIGTERM if elapsed < 3 else signal.SIGKILL)
                interval = CENSUS_RECHECK_SECONDS if uncertain and not verified else 0.25
                time.sleep(max(0, min(interval, deadline - time.monotonic())))
        except (Refused, OSError, ValueError, TypeError, KeyError) as error:
            raise Refused(
                f"{error}. Last verified PIDs: {sorted(verified)}. "
                f"Unverified PIDs: {sorted(uncertain)}. Lab root kept."
            ) from error


def fingerprint(info):
    return (*file_id(info), info.st_mode, info.st_uid, info.st_nlink,
            info.st_size, info.st_blocks, info.st_mtime_ns, info.st_ctime_ns)


def path_info(folder, name):
    return os.stat(name, dir_fd=folder, follow_symlinks=False)


def codex_alias_path(path):
    return (len(path) == 6 and path[:4] == ("home", ".codex", "tmp", "arg0-macos")
            and re.fullmatch(r"codex-arg0[A-Za-z0-9]+", path[4]) is not None
            and path[5] in ("applypatch", "apply_patch"))


def safe_entry(info, device, path):
    mode = info.st_mode
    if (info.st_dev != device or info.st_uid != os.getuid()
            or not (stat.S_ISDIR(mode) or info.st_nlink == 1
                    and (stat.S_ISREG(mode) or stat.S_ISLNK(mode) and codex_alias_path(path)))):
        raise Refused("unsafe cleanup entry (link, foreign device, owner or file type)")


def evidence_hash(folder, name, expected):
    fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=folder)
    with os.fdopen(fd, "rb") as source:
        if fingerprint(os.fstat(fd)) != expected:
            raise Refused("evidence identity changed")
        digest = hashlib.sha256()
        for chunk in iter(lambda: source.read(1024 * 1024), b""):
            digest.update(chunk)
        if fingerprint(os.fstat(fd)) != expected or fingerprint(path_info(folder, name)) != expected:
            raise Refused("evidence changed while reading")
        return digest.hexdigest()


def inventory_entry(folder, name, path, device, entries, checksums=None):
    info = path_info(folder, name)
    safe_entry(info, device, path)
    expected = entries[path] = fingerprint(info)
    if stat.S_ISDIR(info.st_mode):
        with open_directory(name, folder) as child:
            if fingerprint(os.fstat(child)) != expected:
                raise Refused("directory changed during inventory")
            for entry in sorted(os.listdir(child)):
                inventory_entry(child, entry, (*path, entry), device, entries, checksums)
    elif checksums is not None:
        checksums[path] = evidence_hash(folder, name, expected)
    if fingerprint(path_info(folder, name)) != expected:
        raise Refused("entry changed during inventory")


def evidence(folder, device):
    entries = {}
    checksums = {}
    inventory_entry(folder, "daemon.log", ("daemon.log",), device, entries, checksums)
    if ("daemon.log",) not in checksums:
        raise Refused("daemon log is not readable evidence")
    if "evidence" in os.listdir(folder):
        inventory_entry(folder, "evidence", ("evidence",), device, entries, checksums)
    return entries, checksums


def inventory(folder, manifest):
    entries = {}
    for name in STATE_DIRS:
        if file_id(path_info(folder, name)) != manifest["sandbox"][name]:
            raise Refused("lab sandbox identity changed")
        inventory_entry(folder, name, (name,), manifest["directory"][0], entries)
        if list(entries[(name,)][:2]) != manifest["sandbox"][name]:
            raise Refused("lab sandbox identity changed")
    return entries


def content_digest(value):
    return hashlib.sha256(json.dumps(value, sort_keys=True).encode()).hexdigest()


def save_preview(lock, preview):
    if os.fstat(lock.fileno()).st_nlink != 1:
        raise Refused("unsafe lab lock")
    lock.seek(0)
    lock.write(preview)
    lock.truncate()
    lock.flush()
    os.fsync(lock.fileno())


def move_exclusive(source, name, destination, target):
    if LIB.renameatx_np(source, os.fsencode(name), destination, os.fsencode(target), RENAME_EXCL):
        error = ctypes.get_errno()
        raise OSError(error, os.strerror(error))


def remove_entry(folder, name, path, entries, pending):
    expected = entries.get(path)
    if expected is None or fingerprint(path_info(folder, name)) != expected:
        raise Refused("disposable entry changed after preview")
    directory = stat.S_ISDIR(expected[2])
    sandbox = len(path) == 1
    slot = name if sandbox else f"entry-{secrets.token_hex(16)}"
    move_exclusive(folder, name, pending, slot)
    try:
        # Rename changes ctime. Verify the staged entry before traversing or unlinking it.
        claimed = fingerprint(path_info(pending, slot))
        if claimed[:-1] != expected[:-1]:
            raise Refused("disposable entry was replaced during removal")
        if directory:
            with open_directory(slot, pending) as child:
                if fingerprint(os.fstat(child)) != claimed:
                    raise Refused("disposable directory changed after preview")
                for entry in sorted(os.listdir(child)):
                    remove_entry(child, entry, (*path, entry), entries, pending)
                if os.listdir(child):
                    raise Refused("new disposable entries appeared during removal")
                if fingerprint(path_info(pending, slot))[:4] != claimed[:4]:
                    raise Refused("disposable directory was replaced")
            if not sandbox:
                os.rmdir(slot, dir_fd=pending)
        else:
            os.unlink(slot, dir_fd=pending)
    finally:
        if sandbox:
            if fingerprint(path_info(pending, slot))[:4] != expected[:4]:
                raise Refused("staged sandbox identity changed")
            move_exclusive(pending, slot, folder, name)
    del entries[path]


def remove_disposable(folder, entries):
    os.mkdir(PENDING, 0o700, dir_fd=folder)
    try:
        with open_directory(PENDING, folder) as pending:
            try:
                for name in STATE_DIRS:
                    remove_entry(folder, name, (name,), entries, pending)
                if entries:
                    raise Refused("disposable entries disappeared during removal")
                if os.listdir(pending):
                    raise Refused("unexpected entries in cleanup staging")
            finally:
                if not os.listdir(pending):
                    if file_id(path_info(folder, PENDING)) != file_id(os.fstat(pending)):
                        raise Refused("cleanup staging directory was replaced")
                    os.rmdir(PENDING, dir_fd=folder)
    except (OSError, Refused) as error:
        raise Refused(f"cleanup stopped: {error}. Inspect remaining files and any entries in {PENDING}") from error


def root_in_use(root, candidates=None):
    selection = f"^{os.getpid()}" if candidates is None else ",".join(map(str, sorted(candidates)))
    try:
        result = subprocess.run(
            ["/usr/sbin/lsof", "-nP", "-a", "-p", selection, "-Fp", "+D", str(root)],
            capture_output=True, timeout=WAIT_SECONDS,
        )
    except subprocess.SubprocessError as error:
        raise Refused("could not check for open lab files and working directories") from error
    if result.stdout:
        return True
    if result.returncode != 1 or result.stderr:
        raise Refused("could not check for open lab files and working directories")
    return False


def require_no_observed_lab_use(root, manifest, uncertain, *, teardown=False, candidates_only=False):
    markers = launch_markers(root, manifest)
    for pid in uncertain:
        try:
            environment = launch_environment(pid)
        except Refused:
            if teardown:
                raise
            continue
        if markers & environment:
            raise Refused("observed lab launch markers on an unverified process")
        if teardown and any(field.startswith(b"AO_LAB_OWNER=") for field in environment):
            raise Refused("could not verify another lab's launch markers")
    if root_in_use(root, uncertain if candidates_only else None):
        raise Refused("observed an open file or working directory inside the lab")


def process_unique(pid):
    if type(pid) is not int or not 1 < pid <= 2**31 - 1:
        raise Refused("invalid process identity")
    buf = ctypes.create_string_buffer(UNIQUE_INFO_SIZE)
    ctypes.set_errno(0)
    size = LIB.proc_pidinfo(pid, PROC_PIDUNIQIDENTIFIERINFO, ctypes.c_uint64(0), buf, len(buf))
    if not size and ctypes.get_errno() == errno.ESRCH:
        return None
    unique, = struct.unpack_from("=Q", buf, 16)
    if size != len(buf) or not unique:
        raise Refused(f"unverified process identity for PID {pid}")
    return unique


def require_ended(root, manifest):
    if manifest.get("ended") is not True or manifest.get("ending") is not True:
        raise Refused("disk cleanup requires a successfully ended lab")
    live, uncertain = owned(root, manifest)
    registration = {key: value for key, value in manifest.items() if key != "end_record"}
    record = manifest.get("end_record")
    recorded = (isinstance(record, dict) and record.get("version") == 1
                and record.get("registration") == content_digest(registration)
                and type(record.get("unattributed")) is int and record["unattributed"] >= 0)
    if live or (uncertain and not recorded):
        raise Refused("live or unverified lab process identity")
    if not recorded:
        return None
    if uncertain.intersection(host_records(root)):
        raise Refused("live or unverified registered lab host")
    for entry in [manifest["process"], *manifest["tracked"]]:
        if process_unique(entry["pid"]) == entry["unique"]:
            raise Refused("live registered lab process identity")
    require_no_observed_lab_use(root, manifest, uncertain)
    return len(uncertain)


def report_unattributed(count):
    if count is not None:
        print(f"Unattributed processes: {count}. No lab use was observed for them. Some details may be unreadable.")


def clean(parent, root, dry_run):
    with lab_lock(parent, root, writable=True) as (folder, manifest, lock):
        require_ended(root, manifest)
        if manifest.get("lock") != file_id(os.fstat(lock.fileno())):
            raise Refused("cleanup requires an enrolled lab lock")
        entries = inventory(folder, manifest)
        kept, checksums = evidence(folder, manifest["directory"][0])
        preview = json.dumps({
            "manifest": content_digest(manifest),
            "entries": content_digest(sorted(entries.items())),
            "evidence": content_digest([sorted(kept.items()), sorted(checksums.items())]),
        }, sort_keys=True).encode()
        disposable = {path: info for path, info in entries.items() if len(path) > 1}
        size = sum(info[5] for info in disposable.values() if stat.S_ISREG(info[2]))
        if dry_run:
            unattributed = require_ended(root, manifest)
            print(f"Would remove: {len(disposable)} paths, {size} bytes")
            for path in sorted(disposable):
                print(f"  {'/'.join(path)!r}")
            print("Keep:")
            for path, checksum in sorted(checksums.items()):
                print(f"  {'/'.join(path)!r} SHA-256 {checksum}")
            report_unattributed(unattributed)
            sys.stdout.flush()
            save_preview(lock, preview)
            return
        saved = lock.read(len(preview) + 1)
        if not saved:
            raise Refused("run clean --dry-run to preview cleanup first")
        if saved != preview:
            raise Refused("lab or evidence changed since preview; run clean --dry-run again")
        if load(parent, root) != manifest:
            raise Refused("lab registration changed since preview")
        if file_id(path_info(folder, "lock")) != manifest["lock"]:
            raise Refused("lab lock identity changed since preview")
        if evidence(folder, manifest["directory"][0]) != (kept, checksums):
            raise Refused("evidence changed before removal")
        report_unattributed(require_ended(root, manifest))
        save_preview(lock, b"")
        remove_disposable(folder, entries)
        if evidence(folder, manifest["directory"][0]) != (kept, checksums):
            raise Refused("evidence changed during removal")
        print(f"Removed: {size} bytes. Evidence kept.")


def list_labs(parent):
    print("PID\tAGE(s)\tPROCESSES\tDATA")
    if not parent.exists():
        return
    for root in sorted(parent.glob("lab-*")):
        try:
            manifest = load(parent, root)
            if manifest.get("ended"):
                continue
            tree, uncertain = owned(root, manifest)
            count = str(len(tree)) if not uncertain else f"{len(tree)} + {len(uncertain)} unverified"
            print(f"{manifest['process']['pid']}\t{int(time.time() - manifest['started'])}\t"
                  f"{count}\t{root / 'data'}")
        except (Refused, OSError, ValueError, TypeError, KeyError) as error:
            print(f"{root}: {error}", file=sys.stderr)


def main(args):
    global LIB
    if not (args == ["list"] or len(args) == 2 and args[0] in ("end", "clean")
            or len(args) == 3 and args[:2] == ["clean", "--dry-run"]
            or len(args) == 4 and args[:2] == ["start", "--"] and args[3] == "daemon"):
        raise Refused("usage: ao-lab.sh start -- <binary> daemon | list | end <lab> | "
                      "clean [--dry-run] <lab>")
    if sys.platform != "darwin" or os.getuid() == 0 or os.getuid() != os.geteuid():
        raise Refused("owned labs require a regular macOS user and generation-checked signals")
    LIB = ctypes.CDLL("/usr/lib/libSystem.B.dylib", use_errno=True)
    if not hasattr(LIB, "proc_signal_with_audittoken"):
        raise Refused("generation-checked signals are unavailable")
    if args[0] == "clean" and not hasattr(LIB, "renameatx_np"):
        raise Refused("exclusive cleanup moves are unavailable")
    os.umask(0o077)
    parent = registry(create=args[0] == "start")
    if args[0] == "start":
        start(parent, args[2])
    elif args[0] == "list":
        list_labs(parent)
    elif args[0] == "clean":
        clean(parent, Path(args[-1]), dry_run=len(args) == 3)
    else:
        end(parent, Path(args[1]))


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except (Refused, OSError, ValueError, TypeError, KeyError, RuntimeError,
            subprocess.SubprocessError) as error:
        print(f"Refusing: {error}", file=sys.stderr)
        sys.exit(1)
