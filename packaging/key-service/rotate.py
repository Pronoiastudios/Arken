#!/usr/bin/python3 -I
"""Root-owned terminal prompt for Arken's OpenRouter credential."""
import getpass
import os
from pathlib import Path
import resource
import signal
import subprocess
import sys
import tempfile
import warnings

SECRET = Path("/etc/arken-key/openrouter-key")

# sudo passes these exit codes back to the TUI. Never return the input.
CANCELED, INVALID, SAVE_FAILED, RESTART_FAILED = 10, 11, 12, 13


def fail(code, message):
    print(message, file=sys.stderr)
    raise SystemExit(code)


def save_key(key):
    # Keep both the temporary file and the rename inside the root-only directory.
    out = tempfile.NamedTemporaryFile(dir=SECRET.parent, delete=False)
    temp = Path(out.name)
    try:
        with out:
            os.fchmod(out.fileno(), 0o600)
            out.write(key.encode("ascii"))
        temp.replace(SECRET)
    finally:
        temp.unlink(missing_ok=True)


def main():
    initial = sys.argv[1:] == ["--initial"]
    if os.getuid() != 0 or (sys.argv[1:] and not initial):
        fail(SAVE_FAILED, "Run the installed Arken key helper with sudo.")
    if not sys.stdin.isatty():
        fail(SAVE_FAILED, "Key entry requires an interactive terminal.")
    if initial and SECRET.exists():
        fail(SAVE_FAILED, "The OpenRouter key is already installed.")
    if not initial and not SECRET.is_file():
        fail(SAVE_FAILED, "Check the Arken credential service installation.")
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    warnings.simplefilter("error", getpass.GetPassWarning)
    try:
        key = getpass.getpass("OpenRouter key (hidden, Ctrl+C cancels): ")
    except (KeyboardInterrupt, EOFError):
        fail(CANCELED, "\nKey unchanged.")
    except (OSError, getpass.GetPassWarning):
        fail(SAVE_FAILED, "Hidden input unavailable. Key unchanged.")
    if not key:
        fail(CANCELED, "Key unchanged.")
    if not key.isascii() or not key.isprintable() or " " in key:
        fail(INVALID, "Use printable ASCII without spaces. Key unchanged.")

    # Once submitted, finish the write and reload together even on Ctrl+C.
    signal.signal(signal.SIGINT, signal.SIG_IGN)
    try:
        save_key(key)
    except OSError:
        fail(SAVE_FAILED, "Could not write the OpenRouter key.")
    if not initial:
        try:
            subprocess.run(["/usr/bin/systemctl", "try-restart", "arken-key.service"], check=True)
        except (OSError, subprocess.CalledProcessError):
            fail(RESTART_FAILED, "Key saved. Could not restart arken-key.service.")


if __name__ == "__main__":
    main()
