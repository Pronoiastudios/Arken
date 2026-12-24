"""Install the reviewed local harness overlay, preserving secrets and a backup.

Run with the system Python (PyYAML), as administrator. No network installation.
Validation uses the service's installed SearXNG before replacing its settings.
"""
import copy
import datetime
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
import urllib.request

import yaml

ROOT = Path(__file__).resolve().parents[1]
TARGET = Path('/etc/searxng/settings.yml')
PROFILE = ROOT / 'config/searxng-harness.yml'


def merge_config(current, overlay):
    result = copy.deepcopy(current)
    for key, value in overlay.items():
        if key in ('server', 'search', 'outgoing'):
            result.setdefault(key, {}).update(value)
        else:
            result[key] = copy.deepcopy(value)
    return result


def replace_file(path, data, metadata):
    fd, name = tempfile.mkstemp(prefix='.arken-searxng-', dir=path.parent)
    try:
        with os.fdopen(fd, 'wb') as stream:
            stream.write(data)
            stream.flush()
            os.fchown(stream.fileno(), metadata.st_uid, metadata.st_gid)
            os.fchmod(stream.fileno(), metadata.st_mode & 0o777)
            os.fsync(stream.fileno())
        os.replace(name, path)
    finally:
        Path(name).unlink(missing_ok=True)


def main():
    if os.geteuid() != 0:
        raise SystemExit('Administrator authentication is required to update /etc/searxng/settings.yml.')
    if TARGET.is_symlink() or not TARGET.is_file():
        raise SystemExit('Expected a regular /etc/searxng/settings.yml; no files changed.')
    original = TARGET.read_bytes()
    metadata = TARGET.stat()
    overlay = yaml.safe_load(PROFILE.read_text())
    updated = merge_config(yaml.safe_load(original), overlay)
    candidate = TARGET.with_name('settings.arken-candidate.yml')
    if candidate.exists():
        raise SystemExit(f'Review existing {candidate} before retrying; no files changed.')
    replace_file(candidate, yaml.safe_dump(updated, sort_keys=False).encode(), metadata)
    validation = '''
from searx import settings
from searx.engines import load_engines, engines
load_engines(settings['engines'])
expected = {e['name'] for e in settings['engines']}
assert expected == set(engines), (expected - set(engines))
assert all(e.timeout == 120 for e in engines.values())
assert 'json' in settings['search']['formats']
assert engines['stackoverflow'].api_sort == 'relevance'
assert not settings['valkey']['url'] and not settings['redis']['url']
print('Validated', len(engines), 'engines using the installed SearXNG.')
'''
    try:
        subprocess.run([
            'runuser', '-u', 'searxng', '--', 'env',
            f'SEARXNG_SETTINGS_PATH={candidate}', f'SEARX_SETTINGS_PATH={candidate}',
            '/var/lib/searxng/venv/bin/python', '-c', validation,
        ], check=True)
        stamp = datetime.datetime.now(datetime.timezone.utc).strftime('%Y%m%dT%H%M%S%fZ')
        backup = TARGET.with_name(f'settings.yml.before-arken-{stamp}')
        shutil.copy2(TARGET, backup)
        os.chown(backup, metadata.st_uid, metadata.st_gid)
        # Do not overwrite an administrator's concurrent edit.
        if TARGET.read_bytes() != original:
            raise RuntimeError('Settings changed during validation; installation aborted.')
        os.replace(candidate, TARGET)
        try:
            subprocess.run(['systemctl', 'restart', 'searxng.service'], check=True)
            port = updated.get('server', {}).get('port', 8888)
            expected = set(overlay['use_default_settings']['engines']['keep_only'])
            # A local post-restart verification window, not a search deadline.
            end = time.monotonic() + 60
            last_error = None
            while time.monotonic() < end:
                try:
                    with urllib.request.urlopen(f'http://127.0.0.1:{port}/config', timeout=5) as response:
                        live = json.load(response)
                    actual = {e['name'] for e in live['engines']}
                    assert actual == expected, 'Engine set differs from installed profile'
                    assert all(e['timeout'] == 120 for e in live['engines']), 'Unexpected engine timeout'
                    enabled = {e['name'] for e in live['engines'] if e['enabled']}
                    wanted = {e['name'] for e in overlay['engines'] if not e.get('disabled', False)}
                    assert enabled == wanted, 'Unexpected default engine selection'
                    break
                except Exception as error:
                    last_error = error
                    time.sleep(0.5)
            else:
                raise RuntimeError(f'Updated service did not validate: {last_error}')
        except BaseException:
            replace_file(TARGET, original, metadata)
            subprocess.run(['systemctl', 'restart', 'searxng.service'], check=False)
            raise
        print('Installed and verified local SearXNG harness profile.')
        print(f'Original configuration preserved at {backup}')
    finally:
        candidate.unlink(missing_ok=True)


if __name__ == '__main__':
    main()
