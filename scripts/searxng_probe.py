"""Installed Arken + real local SearXNG, with a synthetic free model provider.

Run: python scripts/searxng_probe.py
Only public sample searches leave the machine. No real provider or sessions.
"""
import argparse
import http.server
import json
import os
import re
from pathlib import Path
import shutil
import subprocess
import tempfile
import threading
import urllib.parse
import urllib.request


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--url', default='http://127.0.0.1:8888')
    args = parser.parse_args()
    binary = shutil.which('arken')
    assert binary, 'Installed arken launcher not found'
    root = Path(tempfile.mkdtemp(prefix='arken-searxng-probe-'))
    calls = [
        {'query': 'site:go.dev context cancellation', 'categories': 'general', 'results': 3},
        {'query': 'Nietzsche eternal recurrence', 'categories': 'science', 'results': 3},
        {'query': 'Nietzsche eternal recurrence', 'engines': 'crossref', 'results': 3},
        {'query': 'De expugnatione Lyxbonensi', 'categories': 'books', 'results': 5},
    ]
    searches, results, failures = [], [], []

    class Provider(http.server.BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_GET(self):
            if self.path.startswith('/search?'):
                params = urllib.parse.parse_qs(urllib.parse.urlsplit(self.path).query)
                searches.append(params)
                try:
                    with urllib.request.urlopen(args.url.rstrip('/') + self.path, timeout=135) as response:
                        data = response.read()
                    self.send_response(200)
                except Exception as error:
                    failures.append(str(error))
                    data = b'{"error":"Public search probe failed"}'
                    self.send_response(502)
            else:
                self.send_response(200)
                data = b'{"data":[]}'
            self.send_header('Content-Type', 'application/json')
            self.end_headers()
            self.wfile.write(data)

        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
            tool_results = [m['content'] for m in body['messages'] if m['role'] == 'tool']
            n = len(tool_results)
            if n:
                result = tool_results[-1]
                results.append(result)
                if not re.search(r'^\[s[a-z0-9]+-r1\] ', result, re.M):
                    failures.append(f'Search {n} returned no usable hits: {result[:500]}')
                for line in result.splitlines():
                    if 'engine(s) silent' in line:
                        print(f'Search {n} partial: {line}', flush=True)
            if n < len(calls) and not failures:
                delta = {'tool_calls': [{'index': 0, 'id': f'search-{n}', 'type': 'function',
                         'function': {'name': 'web', 'arguments': json.dumps(calls[n])}}]}
                finish = 'tool_calls'
            else:
                delta = {'content': 'SEARXNG_PROBE_COMPLETE' if not failures else 'SEARXNG_PROBE_FAILED'}
                finish = 'stop'
            self.send_response(200)
            self.send_header('Content-Type', 'text/event-stream')
            self.end_headers()
            event = {'choices': [{'delta': delta, 'finish_reason': finish}]}
            self.wfile.write(('data: ' + json.dumps(event) + '\n\ndata: [DONE]\n\n').encode())

    server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Provider)
    server.daemon_threads = True
    threading.Thread(target=server.serve_forever, daemon=True).start()
    local = f'http://127.0.0.1:{server.server_port}'
    (root / 'config.toml').write_text(
        f'api_key = "synthetic-only"\ndefault_model = "test/searxng"\nbase_url = "{local}"\n'
        f'searxng_url = "{local}"\nweb_search_categories = "science"\ncompact_at_tokens = 1000000\n')
    env = dict(os.environ, ARKEN_HOME=str(root))
    env.pop('OPENROUTER_API_KEY', None)
    env.pop('SEARXNG_URL', None)
    try:
        run = subprocess.run([binary], input='Run the synthetic search verification.\n',
                             text=True, capture_output=True, cwd=root, env=env, timeout=560)
        (root / 'output.txt').write_text(run.stdout + run.stderr)
        (root / 'search-results.json').write_text(json.dumps(results, indent=2))
        assert not failures, failures
        assert run.returncode == 0 and 'SEARXNG_PROBE_COMPLETE' in run.stdout, run.stderr
        assert len(searches) == len(results) == len(calls), (searches, results)
        assert 'go.dev/' in results[0], results[0]
        assert 'Nietzsche' in results[1], results[1]
        assert searches[2]['engines'] == ['crossref'] and 'categories' not in searches[2], searches[2]
        assert '[crossref]' in results[2] and '[google scholar]' not in results[2], results[2]
        assert 'Authors:' in results[2] and 'DOI: https://doi.org/' in results[2], results[2]
        assert 'archive.org/details/' in results[3] and 'Lyxbonensi' in results[3], results[3]
        saved_strings = set()

        def collect(value):
            if isinstance(value, str):
                saved_strings.add(value)
            elif isinstance(value, dict):
                for child in value.values():
                    collect(child)
            elif isinstance(value, list):
                for child in value:
                    collect(child)

        for path in (root / 'sessions').glob('*.jsonl'):
            for line in path.read_text().splitlines():
                collect(json.loads(line))
        assert all(result in saved_strings for result in results), 'Search results missing from saved session'
        assert 'SEARXNG_PROBE_COMPLETE' in saved_strings, 'Completion missing from saved session'
        print('PASS: installed Arken -> real SearXNG -> synthetic provider/session; official docs, scholarship, isolated Crossref routing and books.')
        print(f'Fixture: {root}')
    finally:
        server.shutdown()
        server.server_close()


if __name__ == '__main__':
    main()
