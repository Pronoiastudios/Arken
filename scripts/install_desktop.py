#!/usr/bin/env python3
"""Install Arken's desktop entry and original icon for the current user."""

import os
from pathlib import Path
import shutil
import subprocess


def exec_argument(value):
    # Desktop Entry Exec quoting is separate from shell quoting. Percent signs
    # must also be doubled to keep paths from becoming desktop field codes.
    for character in ('\\', '"', '`', '$'):
        value = value.replace(character, '\\' + character)
    return '"' + value.replace('\\', '\\\\').replace('%', '%%') + '"'


def main():
    root = Path(__file__).resolve().parent.parent
    binary = root / 'arken'
    if not binary.is_file() or not os.access(binary, os.X_OK):
        raise SystemExit('Build Arken first: go build -o arken .')
    if not shutil.which('kitty'):
        raise SystemExit('The desktop launcher requires Kitty.')

    data = Path(os.environ.get('XDG_DATA_HOME') or Path.home() / '.local/share')
    if not data.is_absolute():
        raise SystemExit('XDG_DATA_HOME must be an absolute path.')
    applications = data / 'applications'
    icons = data / 'icons'
    applications.mkdir(parents=True, exist_ok=True)
    icons.mkdir(parents=True, exist_ok=True)

    template = (root / 'assets/arken.desktop').read_text()
    entry = applications / 'arken.desktop'
    launcher = root / 'scripts/launch_desktop.sh'
    entry.write_text(template.replace('@ARKEN_LAUNCHER@', exec_argument(str(launcher)))
                             .replace('@ARKEN_BINARY@', exec_argument(str(binary))))
    shutil.copyfile(root / 'assets/arken.png', icons / 'arken.png')

    updater = shutil.which('update-desktop-database')
    if updater:
        subprocess.run([updater, str(applications)], check=True)
    print(f'Installed {entry}')
    print(f'Installed {icons / "arken.png"}')


if __name__ == '__main__':
    main()
