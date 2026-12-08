import argparse
import base64
from datetime import datetime, timezone
import hashlib
import http.server
import io
import json
import os
from pathlib import Path
import socket
import sqlite3
import ssl
import subprocess
import tarfile
import tempfile
import threading
import time
import zipfile

arguments = argparse.ArgumentParser(description="Exercise the published Neptune to Servitor worker handoff.")
arguments.add_argument('assets', type=Path, help='directory containing the three Neptune 0.2.2 release assets')
arguments.add_argument('trust', type=Path, help='pinned Neptune release public key')
arguments.add_argument('candidate', type=Path, help='verified Servitor amd64 payload')
fixture = arguments.parse_args()
assets = fixture.assets
contents = io.BytesIO()
with zipfile.ZipFile(contents, 'w') as archive:
    archive.writestr('database.json', '{"fixture":"persisted"}')
zip_bytes = contents.getvalue()
zip_sha = hashlib.sha256(zip_bytes).hexdigest()
first_offset = 19
client_id = 'client-6134ad28bc10400f81e1005a66345c58'
project, slug, run_id = 'kernel', 'kernel-existing-host', 'legacyRun77'
idempotency = 'neptune-' + hashlib.sha256(f'{client_id}\n{project}\n{run_id}'.encode()).hexdigest()
producer = 'existing-producer-' + 'a' * 32
control = 'existing-control-' + 'a' * 32
kernel_token = 'existing-kernel-' + 'a' * 32
remote = bytearray(zip_bytes[:first_offset])
observed = {'checkin': [], 'create': 0, 'head': 0, 'patches': [], 'complete': 0}
run_url = f'/api/v1/backups/{slug}/runs/existing-id'


class Fixture(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_args):
        pass

    def send(self, body=None, **headers):
        self.send_response(204 if body is None else 200)
        for name, value in headers.items():
            self.send_header(name.replace('_', '-'), str(value))
        if body is not None:
            self.send_header('Content-Type', 'application/json')
        self.end_headers()
        if body is not None:
            self.wfile.write(json.dumps(body).encode())

    def read(self):
        if self.headers.get('Transfer-Encoding', '').lower() == 'chunked':
            chunks = bytearray()
            while True:
                length = int(self.rfile.readline().split(b';')[0].strip(), 16)
                if not length:
                    self.rfile.readline()
                    return bytes(chunks)
                chunks.extend(self.rfile.read(length))
                assert self.rfile.read(2) == b'\r\n'
        return self.rfile.read(int(self.headers.get('Content-Length', '0')))

    def authorize(self, expected):
        assert self.headers['Authorization'] == 'Bearer ' + expected, self.path

    def do_GET(self):
        if self.path == '/api/v1/register/snapshot':
            self.authorize(kernel_token)
            ref = 'volt://11111111-1111-4111-8111-111111111111/1'
            values = {'services': {'saturn': {'sni': ref, 'port': ref, 'paths': {'backup_ingest': ref}}}}
            canonical = json.dumps({'values': values}, separators=(',', ':'), sort_keys=True).encode()
            self.send({'schema': 'exocortex.register.snapshot.v1', 'values': values,
                       'checksum': 'sha256:' + hashlib.sha256(canonical).hexdigest()})
        elif self.path in ('/api/v1/neptune/agent/policy', '/api/v1/servitor/backup-agent/policy'):
            self.authorize(producer)
            self.send({'schema': 'exocortex.backup.policy.v1', 'revision': 11,
                       'archive': {'available': True, 'enabled': False, 'intervalHours': 24}, 'mirror': None})
        else:
            assert self.path == '/api/v1/backups/capabilities', self.path
            self.send({'schema': 'saturn.backup-ingest.capabilities.v1', 'protocolVersion': 1,
                       'resumable': True, 'checksum': 'sha256', 'maxChunkBytes': 1024,
                       'archiveEncryptionDeclaredPerRun': True})

    def do_POST(self):
        body = self.read()
        if self.path == '/api/v1/register/resolve':
            self.authorize(kernel_token)
            values = {'services.saturn.sni': 'localhost', 'services.saturn.port': str(self.server.server_port),
                      'services.saturn.paths.backup_ingest': '/api/v1/backups'}
            self.send({'schema': 'exocortex.register.resolution.v1',
                       'values': {key: {'value': values[key]} for key in json.loads(body)['keys']}})
            return
        self.authorize(producer)
        if self.path in ('/api/v1/neptune/agent/check-in', '/api/v1/servitor/backup-agent/check-in'):
            payload = json.loads(body)
            assert payload['clientInstanceId'] == client_id and payload['projectId'] == project
            observed['checkin'].append(self.path)
            self.send({'schema': 'saturn.neptune.control.v1', 'desired': {'revision': 11, 'archiveEnabled': False,
                      'archiveIntervalHours': 24, 'mirrorEnabled': False, 'mirrorIntervalMinutes': 1440,
                      'paused': False}, 'commands': []})
        elif self.path == f'/api/v1/backups/{slug}/runs':
            assert self.headers['Idempotency-Key'] == idempotency
            assert json.loads(body)['sha256'] == zip_sha
            observed['create'] += 1
            self.send({'id': 'existing-id', 'state': 'uploading', 'receivedSize': len(remote)})
        elif self.path == run_url + '/complete':
            assert remote == zip_bytes
            observed['complete'] += 1
            self.send({'receipt': {'schema': 'fixture.receipt.v1', 'runId': 'existing-id', 'serviceId': 'fixture-service',
                       'serviceSlug': slug, 'logicalPath': f'backups/kernel/{slug}/kernel.zip',
                       'sizeBytes': len(zip_bytes), 'sha256': zip_sha, 'committedAt': datetime.now(timezone.utc).isoformat()}})
        else:
            raise AssertionError(f'unexpected POST {self.path}')

    def do_HEAD(self):
        self.authorize(producer)
        assert self.path == run_url + '/upload'
        observed['head'] += 1
        self.send(Upload_Offset=len(remote))

    def do_PATCH(self):
        self.authorize(producer)
        assert self.path == run_url + '/upload'
        offset = int(self.headers['Upload-Offset'])
        assert offset == len(remote)
        observed['patches'].append(offset)
        remote.extend(self.read())
        self.send(Upload_Offset=len(remote))


def extract_bin(archive, names, target):
    with tarfile.open(archive, 'r:gz') as contents:
        member = next(item for item in contents if item.name in names)
        assert member.isfile()
        target.write_bytes(contents.extractfile(member).read())
        target.chmod(0o755)


def wait_for(function, process):
    for _ in range(200):
        assert process.poll() is None, f'worker exited with {process.returncode}'
        if function():
            return
        time.sleep(.1)
    raise AssertionError('deadline while waiting for worker')


def unix_get(path, route='/v1/health', token=None):
    try:
        with socket.socket(socket.AF_UNIX) as client:
            client.settimeout(1)
            client.connect(str(path))
            auth = f'Authorization: Bearer {token}\r\n' if token else ''
            client.sendall(f'GET {route} HTTP/1.0\r\nHost: local\r\n{auth}\r\n'.encode())
            raw = client.makefile('rb').read()
        return json.loads(raw.split(b'\r\n\r\n', 1)[1])
    except (OSError, IndexError, ValueError):
        return {}


with tempfile.TemporaryDirectory() as scratch:
    root = Path(scratch)
    legacy_manifest = assets / 'neptune-linux-release-linux-x64.json'
    metadata = json.loads(legacy_manifest.read_bytes())
    signature = json.loads((assets / (legacy_manifest.name + '.sig.json')).read_bytes())
    trusted = fixture.trust
    assert hashlib.sha256(subprocess.check_output(['openssl', 'pkey', '-pubin', '-in', trusted, '-outform', 'DER'])).hexdigest() == signature['key_id']
    (root / 'signature').write_bytes(base64.b64decode(signature['signature'], validate=True))
    subprocess.run(['openssl', 'dgst', '-sha256', '-verify', trusted, '-signature', str(root / 'signature'),
                    '-sigopt', 'rsa_padding_mode:pss', '-sigopt', 'rsa_pss_saltlen:32', str(legacy_manifest)], check=True)
    assert (metadata['product'], metadata['version'], metadata['runtime']) == ('neptune-linux', '0.2.2', 'linux-x64')
    legacy_archive = assets / 'neptune-linux-0.2.2-linux-x64.tar.gz'
    assert metadata['artifact'] == legacy_archive.name
    assert metadata['size'] == legacy_archive.stat().st_size
    assert metadata['sha256'] == hashlib.sha256(legacy_archive.read_bytes()).hexdigest()
    old = root / 'neptuned'
    new = root / 'servitor-backupd'
    extract_bin(legacy_archive, ('neptuned', './neptuned'), old)
    extract_bin(fixture.candidate, ('servitor/servitor-backupd',), new)

    cert, key = root / 'fixture.crt', root / 'fixture.key'
    subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-subj', '/CN=localhost',
                    '-addext', 'subjectAltName=DNS:localhost,IP:127.0.0.1', '-days', '1', '-keyout', str(key), '-out', str(cert)],
                   check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Fixture)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(cert, key)
    server.socket = context.wrap_socket(server.socket, server_side=True)
    threading.Thread(target=server.serve_forever, daemon=True).start()

    state = root / 'state'
    spool = state / 'spool'
    spool.mkdir(parents=True)
    (state / 'client-instance-id').write_text(client_id + '\n')
    for name, value in [('kernel.token', kernel_token), ('producer.token', producer), ('control.token', control), ('export.token', 'export-' + 'a' * 32)]:
        (root / name).write_text(value + '\n')
        (root / name).chmod(0o600)
    registry = state / 'projects.json'
    env_file = root / 'project.env'
    env_file.write_text(f'NEPTUNE_REGISTRY_PATH={registry}\nNEPTUNE_BACKUP_EXPORT_URL=http://127.0.0.1:2/test\n'
                        f'NEPTUNE_CONTROL_TOKEN_FILE={root}/control.token\nNEPTUNE_EXPORT_TOKEN_FILE={root}/export.token\n'
                        f'NEPTUNE_SATURN_TOKEN_FILE={root}/producer.token\nNEPTUNE_SATURN_SLUG={slug}\n')
    subprocess.run([old, 'register-project', project, env_file], check=True)
    sock = root / 'worker.sock'
    env = {**os.environ, 'SSL_CERT_FILE': str(cert), 'Neptune__StateDirectory': str(state),
           'Neptune__SocketPath': str(sock), 'Neptune__RegistryPath': str(registry),
           'Neptune__KernelOrigin': f'https://localhost:{server.server_port}',
           'Neptune__KernelTokenFile': str(root / 'kernel.token'), 'Neptune__RemoteControlPollSeconds': '1'}
    for binary in [old, new]:
        with (root / (binary.name + '.log')).open('w+') as log:
            actor = subprocess.Popen([binary, '--contentRoot', root], env=env, stdout=log, stderr=log)
            try:
                wait_for(lambda: unix_get(sock).get('client_instance_id') == client_id, actor)
                if binary == old:
                    wait_for(lambda: '/api/v1/neptune/agent/check-in' in observed['checkin'], actor)
                else:
                    policy = unix_get(sock, f'/v1/projects/{project}/policy', control)
                    assert policy.get('schema') == 'exocortex.backup.policy.v1' and policy.get('revision') == 11, policy
                    def finished():
                        with sqlite3.connect(state / 'neptune.db') as db:
                            return db.execute('SELECT state FROM backup_runs WHERE run_id=?', (run_id,)).fetchone() == ('complete',)
                    wait_for(finished, actor)
                    wait_for(lambda: '/api/v1/servitor/backup-agent/check-in' in observed['checkin'], actor)
            except BaseException:
                log.seek(0)
                print(log.read())
                raise
            finally:
                actor.terminate()
                assert actor.wait(15) == 0
        if binary == old:
            archived = spool / 'existing.zip'
            archived.write_bytes(zip_bytes)
            now = datetime.now(timezone.utc).isoformat()
            with sqlite3.connect(state / 'neptune.db') as db:
                db.execute('INSERT INTO backup_runs(run_id,project_id,client_instance_id,state,spool_path,size,sha256,saturn_run_id,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?,?,?)',
                           (run_id, project, client_id, 'retry-wait', str(archived), len(zip_bytes), zip_sha, 'existing-id', now, now))
            env['Neptune__UseServitorAgentRoutes'] = 'true'
    assert observed['create'] == observed['head'] == observed['complete'] == 1, observed
    assert observed['patches'] == [first_offset], observed
    assert not archived.exists()
    print('PASS published worker -> Servitor migration', json.dumps(observed))
