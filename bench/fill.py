#!/usr/bin/env python3
"""Installs the same apps in a fresh Gocker, Coolify or Dokploy, through the API of each product.

    fill.py gocker|coolify|dokploy  makes an account, installs the apps of bench/apps and waits until they answer
    fill.py check                   only asks whether they answer

Run it as root, on a machine that you throw away afterwards. The passwords and the key are made here and not kept; the
lines that begin with ::add-mask:: show them, and GitHub hides these. Coolify needs its first account from its installer.
Every product gets the same compose files. Each app gets a name under example.test and is visited through the web
server of the product on port 80, as a visitor would.
"""
import base64, json, pathlib, re, secrets, subprocess, sys, time, urllib.error, urllib.parse, urllib.request

APPS = pathlib.Path(__file__).resolve().parent / "apps"
# The file and the name of the service that answers, its port, a page that works only when the app is ready, and what it says.
SET = [
    ("wordpress", 80, "/wp-admin/install.php", "WordPress"),
    ("n8n", 5678, "/healthz/readiness", "ok"),
    ("uptime-kuma", 3001, "/api/entry-page", "entryPage"),
]


def host(app):
    return app + ".example.test"


def hidden(text):
    print(f"::add-mask::{text}", flush=True)  # GitHub writes *** instead of it from now on
    return text


def run(*args):
    r = subprocess.run(args, capture_output=True, text=True)
    if r.returncode:
        raise SystemExit(f"{args[0]}: {r.stdout[-1500:]}{r.stderr[-1500:]}")
    return r.stdout


class Panel:
    def __init__(self, base, **headers):
        self.base, self.headers = base, {"Content-Type": "application/json", "Accept": "application/json", **headers}
        self.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor())

    def __call__(self, method, path, body=None):
        data = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request(self.base + path, data, self.headers, method=method)
        try:
            with self.opener.open(req, timeout=300) as r:
                text = r.read()
        except urllib.error.HTTPError as e:
            raise SystemExit(f"{method} {path}: {e.code} {e.read()[:1500].decode(errors='replace')}")
        try:
            return json.loads(text)
        except ValueError:
            return None  # some answers are empty


def until(what, seconds, ok):
    end = time.time() + seconds
    while not ok():
        if time.time() > end:
            raise SystemExit(f"waited {seconds} seconds for {what}")
        time.sleep(2)


def visit(url, name=None):
    req = urllib.request.Request(url, headers={"Host": name} if name else {})
    try:
        with urllib.request.urlopen(req, timeout=10) as r:
            return r.status, r.read(1 << 20).decode(errors="replace")
    except urllib.error.HTTPError as e:
        return e.code, ""
    except OSError as e:
        return 0, str(e)


def answers(app, path, says):
    code, text = visit("http://127.0.0.1" + path, host(app))
    return code == 200 and says in text


def gocker(files):
    until("Gocker", 120, lambda: visit("http://127.0.0.1:7878/healthz")[0] == 200)
    token = hidden(re.search(r"token=(\S+)", run("gocker", "setup-token"))[1])
    ask = Panel("http://127.0.0.1:7878/api/v1", **{"X-Gocker": "1"})
    ask("POST", "/setup", {"token": token, "name": "maker", "email": "maker@example.com", "password": hidden("Aa1!" + secrets.token_hex(12)), "locale": "en"})
    for app, port, _, _ in SET:
        made = ask("POST", "/apps", {"name": app, "source": "compose", "port": port, "web": True, "compose": {"text": files[app], "service": app}})
        ask("POST", f"/apps/{made['item']['id']}/domains", {"host": host(app), "https": False})


def coolify(files):
    until("Coolify", 300, lambda: visit("http://127.0.0.1:8000/api/health")[0] == 200)
    tinker = lambda code: run("docker", "exec", "coolify", "php", "artisan", "tinker", "--execute", code)
    tinker('App\\Models\\InstanceSettings::first()->update(["is_api_enabled" => true]);')
    said = tinker('$u = App\\Models\\User::first(); session(["currentTeam" => $u->teams()->first()]); echo $u->createToken("bench", ["root"])->plainTextToken;')
    key = hidden(re.findall(r"\d+\|[A-Za-z0-9]+", said)[-1])
    proxy = lambda: run("docker", "ps", "-q", "--filter", "name=coolify-proxy", "--filter", "status=running").strip()
    end = time.time() + 120
    while not proxy() and time.time() < end:  # its web server starts by itself, usually within seconds
        time.sleep(2)
    if not proxy():
        tinker("App\\Actions\\Proxy\\StartProxy::run(App\\Models\\Server::find(0), false, true);")
    ask = Panel("http://127.0.0.1:8000/api/v1", Authorization="Bearer " + key)
    server, project = ask("GET", "/servers")[0]["uuid"], ask("POST", "/projects", {"name": "Bench"})["uuid"]
    for app, _, _, _ in SET:
        made = ask("POST", "/services", {
            "server_uuid": server, "project_uuid": project, "environment_name": "production", "name": app, "instant_deploy": False,
            "docker_compose_raw": base64.b64encode(files[app].encode()).decode(), "urls": [{"name": app, "url": "http://" + host(app)}]})
        ask("POST", f"/services/{made['uuid']}/start")


def dokploy(files):
    at = "http://127.0.0.1:3000"
    until("Dokploy", 300, lambda: visit(at + "/api/health")[0] == 200)
    person = Panel(at + "/api", Origin=at)
    person("POST", "/auth/sign-up/email", {"email": "maker@example.com", "password": hidden("Aa1!" + secrets.token_hex(12)), "name": "maker", "lastName": "bench"})
    org = person("GET", "/auth/organization/list")[0]["id"]
    key = hidden(person("POST", "/user.createApiKey", {"name": "bench", "metadata": {"organizationId": org}, "rateLimitEnabled": False})["key"])
    ask = Panel(at + "/api", **{"x-api-key": key})
    ask("POST", "/project.create", {"name": "Bench"})
    place = ask("GET", "/project.all")[0]["environments"][0]["environmentId"]
    for app, port, _, _ in SET:
        ask("POST", "/compose.create", {"name": app, "environmentId": place, "composeType": "docker-compose", "sourceType": "raw", "composeFile": files[app]})
        there = ask("GET", "/environment.one?" + urllib.parse.urlencode({"environmentId": place}))["compose"]
        made = next(c["composeId"] for c in there if c["name"] == app)
        ask("POST", "/compose.update", {"composeId": made, "sourceType": "raw", "composeFile": files[app]})
        ask("POST", "/domain.create", {"host": host(app), "composeId": made, "serviceName": app, "domainType": "compose", "port": port, "path": "/", "https": False, "certificateType": "none"})
        ask("POST", "/compose.deploy", {"composeId": made})


def main():
    products = {"gocker": gocker, "coolify": coolify, "dokploy": dokploy}
    if len(sys.argv) != 2 or sys.argv[1] not in [*products, "check"]:
        raise SystemExit(__doc__)
    if sys.argv[1] == "check":
        silent = [app for app, _, path, says in SET if not answers(app, path, says)]
        raise SystemExit(f"no answer from {', '.join(silent)}" if silent else print("all apps answer"))
    password = hidden(secrets.token_hex(16))
    start = time.time()
    products[sys.argv[1]]({app: (APPS / f"{app}.yaml").read_text().replace("${DB_PASSWORD}", password) for app, *_ in SET})
    for app, _, path, says in SET:
        until(app, 900, lambda: answers(app, path, says))
        print(f"{app} answers after {time.time() - start:.0f} seconds", flush=True)


main()
