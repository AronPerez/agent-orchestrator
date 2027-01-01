"""Show the dependency store of a lab registry. With the word "delete", remove it."""
import ctypes
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import sys

TOOL = Path(__file__).resolve().with_name("ao-lab.py")
LAB = runpy.run_path(str(TOOL))["registry"].__globals__
Refused = LAB["Refused"]


def size_mb(folder):
    return sum(os.lstat(os.path.join(path, name)).st_blocks * 512
               for path, _, names in os.walk(folder) for name in names) // 1_000_000


def refuse_running_labs():
    listing = subprocess.run(["/bin/bash", TOOL.with_suffix(".sh"), "list"], capture_output=True, text=True)
    labs = [*listing.stdout.splitlines()[1:], *listing.stderr.splitlines()]
    if listing.returncode or labs:
        raise Refused("the store is not deleted. End running labs with scripts/ao-lab.sh end. For a lab "
                      "that cannot be verified, check that none of its programs runs, then move its folder "
                      "out of the scratch root (never remove it, the evidence is kept) and run delete again. "
                      "The labs met:\n" + "\n".join(labs))


def main(args):
    if args not in ([], ["delete"]):
        raise Refused("usage: ao-lab-store.py [delete]")
    LAB["LIB"] = ctypes.CDLL("/usr/lib/libSystem.B.dylib", use_errno=True)
    store = LAB["registry"](create=False) / "dependencies"
    # Renamed before removal, so that no install can copy from a store that is half gone.
    doomed = store.with_name("dependencies.deleting")
    found = [folder for folder in (doomed, store) if os.path.lexists(folder)]
    for folder in found:
        LAB["private_dir"](folder)
        print(f"{folder}: {size_mb(folder)} MB in files")
    if not found:
        print(f"No dependency store at {store}")
    elif not args:
        print('Nothing deleted. To delete it, run this again with the word "delete".')
    else:
        refuse_running_labs()
        for folder in found:
            if folder == store:
                store.rename(doomed)
            shutil.rmtree(doomed)
            print(f"Deleted {folder}")


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except (Refused, OSError, subprocess.SubprocessError) as error:
        print(f"Refusing: {error}", file=sys.stderr)
        sys.exit(1)
