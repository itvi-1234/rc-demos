import contextlib
import hashlib
import hmac
import http.client
import http.server
import json
import os
from pathlib import Path
import re
import secrets
import select
import signal
import socket
import socketserver
import ssl
import subprocess
import sys
import tempfile
import threading
from urllib.parse import urlsplit


HERE = Path(__file__).resolve().parent
PLACEHOLDER = "todos-placeholder"
TODO_ID = r"[0-9]{1,9}"


class FulfillmentError(Exception):
    pass


def command(args, *, timeout=20, **kwargs):
    with subprocess.Popen(
        args, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
        start_new_session=True, **kwargs,
    ) as process:
        try:
            stdout, stderr = process.communicate(timeout=timeout)
        except BaseException:
            with contextlib.suppress(ProcessLookupError):
                os.killpg(process.pid, signal.SIGKILL)
            raise
        return subprocess.CompletedProcess(args, process.returncode, stdout, stderr)


@contextlib.contextmanager
def serving(server):
    with server:
        worker = threading.Thread(target=server.serve_forever)
        worker.start()
        try:
            yield server
        finally:
            server.shutdown()
            worker.join()


def api(tls, token):
    class Todos(http.server.BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_GET(self):
            match = re.fullmatch(rf"/todos/({TODO_ID})", self.path)
            auth = self.headers.get("Authorization", "").encode("latin1")
            authenticated = hmac.compare_digest(auth, b"Bearer " + token.encode())
            if self.path == f"/todos/1?token={PLACEHOLDER}":
                # Distinguish the unchanged query alone from unchanged query
                # plus successful header substitution. Never echo either input.
                status, body = 400, {}
                if authenticated:
                    status = 422
                elif auth:
                    status = 401
            elif not match:
                status, body = 404, {}
            elif not authenticated:
                status, body = 401, {}
            else:
                status = 200
                body = {"id": int(match[1]), "title": "Check the logs", "completed": False}
            self.reply(status, body)

        def do_POST(self):
            self.reply(405, {})

        def reply(self, status, body):
            self.server.responses.append(status)
            payload = json.dumps(body).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)

    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Todos)
    server.responses = []
    server.socket = tls.wrap_socket(server.socket, server_side=True)
    return server


def api_tls(private, name="api"):
    leaf, key = private / (name + ".pem"), private / (name + ".key")
    result = command([
        "openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
        "-subj", "/CN=RC demo local API", "-addext", "subjectAltName=IP:127.0.0.1",
        "-addext", "basicConstraints=critical,CA:FALSE", "-keyout", key, "-out", leaf,
    ])
    if result.returncode:
        raise FulfillmentError("could not create local API certificate")
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.minimum_version = ssl.TLSVersion.TLSv1_2
    tls.load_cert_chain(leaf, key)
    return tls, leaf


def gateway(path, endpoint, base_url=None, tls=None):
    class Relay(socketserver.BaseRequestHandler):
        def handle(self):
            try:
                self.request.settimeout(8)
                with socket.create_connection(endpoint, timeout=5) as upstream:
                    peers = {self.request: upstream, upstream: self.request}
                    while ready := select.select(list(peers), [], [], 8)[0]:
                        for source in ready:
                            if not (data := source.recv(65536)):
                                return
                            peers[source].sendall(data)
            except OSError:
                return

    class ProxyGateway(http.server.BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_GET(self):
            self.forward()

        def do_POST(self):
            self.forward()

        def forward(self):
            path = self.requestline.split()[1].partition("?")[0]
            if (self.headers.get_all("Host") != [urlsplit(base_url).netloc]
                    or not re.fullmatch(r"/[a-zA-Z0-9_-]+(?:/[a-zA-Z0-9_-]+)*", path)):
                self.send_error(403)
                return
            # The Varlock glob matches any single segment. Enforce the local
            # API's integer ID policy before the proxy can inject a credential.
            todo = re.fullmatch(r"/todos/([^/]+)", path)
            if todo and not re.fullmatch(TODO_ID, todo[1]):
                self.send_error(403)
                return

            # Varlock matches hosts without ports. Use one fixed absolute-form
            # destination and carry only the header this operation needs.
            proxy = http.client.HTTPConnection(*endpoint, timeout=6)
            try:
                auth = self.headers.get("Authorization")
                headers = {"Authorization": auth} if auth else {}
                proxy.request(self.command, base_url + self.path, headers=headers)
                response = proxy.getresponse()
                body = response.read(8193)
                if len(body) > 8192:
                    self.send_error(502)
                    return
            except (OSError, http.client.HTTPException, ValueError):
                self.send_error(502)
                return
            finally:
                proxy.close()
            self.send_response(response.status)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    server = socketserver.ThreadingUnixStreamServer(str(path), ProxyGateway if tls else Relay)
    path.chmod(0o666)
    if tls:
        server.socket = tls.wrap_socket(server.socket, server_side=True)
    return server


def guest(mode, root, image, base_url, credential_hash, input_names, token):
    base_name, token_name = input_names
    if mode == "varlock":
        proxy = urlsplit(os.environ["HTTPS_PROXY"])
        if proxy.scheme != "http" or proxy.hostname != "127.0.0.1" or not proxy.port:
            raise FulfillmentError("invalid Varlock listener")
        endpoint = proxy.hostname, proxy.port
        tls, ca = api_tls(root, "gateway")
    else:
        endpoint = "127.0.0.1", urlsplit(base_url).port
        tls, ca = None, root / "api.pem"
    public = root / "exchange"
    public.mkdir(mode=0o755)
    (public / "ca.pem").write_bytes(ca.read_bytes())
    (public / "ca.pem").chmod(0o644)
    sock = public / "gateway.sock"
    container = image + "-" + mode
    guest_env = {
        base_name: base_url,
        token_name: token,
        "DEMO_CREDENTIAL_HASH": credential_hash,
        "DEMO_MODE": mode,
    }
    if mode == "varlock" and guest_env[token_name] != PLACEHOLDER:
        raise FulfillmentError("Varlock did not provide the expected placeholder")
    docker = [
        "docker", "create", "--name", container, "--network", "none",
        "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
        "--user", "65534:65534", "--pids-limit", "32", "--log-driver", "none",
        "--mount", f"type=bind,src={public},dst=/exchange,readonly",
    ]
    for name in guest_env:
        docker.extend(["--env", name])
    try:
        with serving(gateway(sock, endpoint, base_url, tls)):
            created = command(docker + [image], env={**os.environ, **guest_env})
            if created.returncode:
                raise FulfillmentError(f"could not create {mode} workload")
            network = command(["docker", "inspect", "--format", "{{.HostConfig.NetworkMode}}", container])
            if network.returncode or network.stdout.strip() != "none":
                raise FulfillmentError("Docker workload requires network mode none")
            result = command(["docker", "start", "--attach", container], timeout=45)
            if result.returncode:
                diagnostics = result.stderr.strip()
                if re.fullmatch(r"fulfillment failure: [a-zA-Z0-9 ,:-]+", diagnostics):
                    raise FulfillmentError(diagnostics.removeprefix("fulfillment failure: "))
                raise FulfillmentError(f"{mode} Docker workload exited {result.returncode}")
    finally:
        command(["docker", "rm", "-f", container])
        sock.unlink(missing_ok=True)
        (public / "ca.pem").unlink(missing_ok=True)
        public.rmdir()


def varlock_schema(binding):
    path = binding["Path"].replace("{id}", "*")
    return (
        '# @proxyConfig={egress="strict"}\n# ---\n'
        '# @required @sensitive\n'
        f'# @proxy(domain="127.0.0.1", path="{path}", method="{binding["Method"]}", '
        'substituteIn="header:authorization")\n'
        f'# @placeholder="{PLACEHOLDER}"\n'
        f'{binding["TokenEnv"]}=\n'
    )


def demo(consumer, workload, rc, profile):
    profile_bytes = profile.read_bytes()
    with tempfile.TemporaryDirectory(prefix="rc-varlock-", dir="/tmp") as directory:
        root = Path(directory)
        snapshot = root / "profile.yaml"
        snapshot.write_bytes(profile_bytes)
        result = command([consumer, rc, snapshot, HERE / "todos.openapi.yaml"], timeout=60)
        if result.returncode:
            raise SystemExit(result.stderr.strip())
        binding = json.loads(result.stdout)
        fingerprint = hashlib.sha256(profile_bytes).hexdigest()

        token = "rc_demo_" + secrets.token_hex(32)
        tls, leaf = api_tls(root)
        input_names = binding["BaseURL"], binding["TokenEnv"]
        credential_hash = hashlib.sha256(token.encode()).hexdigest()
        image = "rc-varlock-" + secrets.token_hex(8)
        build = root / "build"
        build.mkdir()
        (build / "workload").write_bytes(workload.read_bytes())
        (build / "workload").chmod(0o755)
        (build / "Dockerfile").write_text('FROM scratch\nCOPY workload /workload\nENTRYPOINT ["/workload"]\n')

        try:
            if command(["docker", "build", "--network", "none", "-t", image, build], timeout=60).returncode:
                raise FulfillmentError("could not build local scratch image")
            with serving(api(tls, token)) as upstream:
                base_url = f"https://127.0.0.1:{upstream.server_port}"
                args = [str(root), image, base_url, credential_hash, *input_names]
                guest("baseline", root, image, base_url, credential_hash, input_names, token)

                if upstream.responses != [200, 200, 401]:
                    raise FulfillmentError("unexpected baseline requests at the API")
                print(f"baseline: authenticated requests, credential present, HTTP 401 verified [{fingerprint}]")

                schema = root / ".env.schema"
                schema.touch(mode=0o600)
                schema.write_text(varlock_schema(binding))
                varlock_env = {
                    "PATH": os.environ["PATH"], "HOME": str(root),
                    "NODE_EXTRA_CA_CERTS": str(leaf), "NO_PROXY": "*",
                    binding["TokenEnv"]: token,
                }
                result = command([
                    HERE / "node_modules/.bin/varlock", "proxy", "run", "--new",
                    "--no-allow-reload", "--inject", "vars", "--",
                    sys.executable, __file__, "guest", *args,
                ], cwd=root, env=varlock_env, timeout=60)
                if result.returncode:
                    diagnostics = [line for line in result.stderr.splitlines()
                                   if re.fullmatch(r"fulfillment failure: [a-zA-Z0-9 ,:-]+", line)]
                    raise FulfillmentError(diagnostics[-1].split(": ", 1)[1] if diagnostics else
                                           f"Varlock or its workload exited {result.returncode}")
                if upstream.responses[3:] != [200, 200, 401, 400, 422]:
                    raise FulfillmentError(f"unexpected Varlock API statuses: {upstream.responses[3:]}")
                if snapshot.read_bytes() != profile_bytes:
                    raise FulfillmentError("Profile bytes changed during fulfillment")
                print(f"varlock: authenticated requests, placeholder only, HTTP 401 and policy denials verified [{fingerprint}]")
        finally:
            for mode in ("baseline", "varlock"):
                command(["docker", "rm", "-f", f"{image}-{mode}"])
            command(["docker", "image", "rm", "-f", image])
            for resource in (
                ["container", "ls", "-aq", "--filter", f"name=^/{image}-(baseline|varlock)$"],
                ["image", "ls", "-q", image],
            ):
                remaining = command(["docker", *resource])
                if remaining.returncode or remaining.stdout.strip():
                    raise FulfillmentError("could not verify Docker cleanup")


def interrupt(*_):
    raise FulfillmentError("interrupted")


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, interrupt)
    try:
        if sys.argv[1] == "guest":
            root, image, base_url, proof, *names = sys.argv[2:]
            guest("varlock", Path(root), image, base_url, proof, names, os.environ[names[1]])
        else:
            demo(*map(Path, sys.argv[1:]))
    except (FulfillmentError, OSError, subprocess.TimeoutExpired) as error:
        detail = str(error) if isinstance(error, FulfillmentError) else type(error).__name__
        sys.exit(f"fulfillment failure: {detail}")
