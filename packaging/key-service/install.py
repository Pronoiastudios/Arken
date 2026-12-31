#!/usr/bin/python3 -I
"""Install or rotate Arken's system credential service on Linux."""
import argparse
import os
from pathlib import Path
import pwd
import shutil
import subprocess
import tempfile

HERE = Path(__file__).resolve().parent
SECRET = Path("/etc/arken-key/openrouter-key")
UNIT_DIR = Path("/etc/systemd/system")
BINARY = Path("/usr/local/libexec/arken-key-service")
ROTATOR = Path("/usr/local/libexec/arken-key-rotate")
SOCKET = Path("/run/arken-key/provider.sock")


def replace_file(path, source, mode):
    # The temporary and final names share a root-owned directory. A failed
    # update leaves the last complete file in place.
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as out:
        temp = Path(out.name)
    try:
        with temp.open("wb") as out:
            if isinstance(source, bytes):
                out.write(source)
            else:
                shutil.copyfileobj(source, out)
            os.fchmod(out.fileno(), mode)
        temp.replace(path)
    finally:
        temp.unlink(missing_ok=True)


def install_rotator():
    ROTATOR.parent.mkdir(mode=0o755, parents=True, exist_ok=True)
    replace_file(ROTATOR, (HERE / "rotate.py").read_bytes(), 0o755)


def systemctl(*args):
    subprocess.run(["/usr/bin/systemctl", *args], check=True)


def socket_owner():
    try:
        return SOCKET.stat().st_uid
    except FileNotFoundError:
        return None


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    action = parser.add_mutually_exclusive_group()
    action.add_argument("--rotate", action="store_true")
    action.add_argument("--install-rotator", action="store_true",
                        help="add the :key helper without changing the key or restarting the service")
    args = parser.parse_args()
    if os.getuid() != 0:
        parser.error("run with sudo from the desktop account that will use Arken")
    if args.rotate or args.install_rotator:
        if not SECRET.is_file():
            parser.error("install the credential service first")
        install_rotator()
        if args.rotate:
            os.execv(ROTATOR, [str(ROTATOR)])
        return
    uid = int(os.environ.get("SUDO_UID", "0"))
    if uid <= 0:
        parser.error("run with sudo from the desktop account that will use Arken")
    pwd.getpwuid(uid)
    binary = HERE / "arken-key-service"
    socket = (HERE / "arken-key.socket").read_text().replace("@DESKTOP_UID@", str(uid)).encode()
    service = (HERE / "arken-key.service").read_bytes()
    with binary.open("rb") as src:
        SECRET.parent.mkdir(mode=0o700, exist_ok=True)
        install_rotator()
        if not SECRET.exists():
            result = subprocess.run([ROTATOR, "--initial"])
            if result.returncode:
                raise SystemExit(result.returncode)
        replace_file(BINARY, src, 0o755)
    replace_file(UNIT_DIR / "arken-key.service", service, 0o644)
    replace_file(UNIT_DIR / "arken-key.socket", socket, 0o644)
    systemctl("daemon-reload")
    systemctl("enable", "--now", "arken-key.socket")
    # Reloading the unit leaves an already listening socket in place.
    # Check its live owner so a rerun also repairs an interrupted update.
    if socket_owner() != uid:
        systemctl("stop", "arken-key.socket", "arken-key.service")
        systemctl("start", "arken-key.socket")
        if socket_owner() != uid:
            raise SystemExit("Arken's socket is not owned by the installing account.")
    else:
        systemctl("try-restart", "arken-key.service")


if __name__ == "__main__":
    main()
