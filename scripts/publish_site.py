#!/usr/bin/env python3
"""Puts site/ online at gocker.org, which runs on Pursae.

    python3 scripts/publish_site.py            once
    python3 scripts/publish_site.py --watch    again after every change in site/, until you press Ctrl+C

It asks for an application password (Pursae: Users, Profile, Application Passwords) and keeps it only in its memory.
The pages stay editable in Pursae Web Builder; what somebody changed there is replaced by the next run.
"""
import argparse
import base64
import getpass
import json
import pathlib
import re
import select
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

SITE = pathlib.Path(__file__).resolve().parent.parent / "site"
KIT, TITLE, TAGLINE = "gocker", "Gocker", "Put your apps online on your own server"
TEXT = {".css", ".js", ".svg", ".json", ".txt"}
AGENT = "gocker-site-publisher"


class Stop(Exception):
    pass


class Refused(Stop):
    pass


class Pursae:
    """The part of the Model Context Protocol that is needed to call tools."""

    def __init__(self, site, user, password):
        self.url, self.session, self.count = site + "/wp-json/pursae/v1/mcp", "", 0
        self.key = "Basic " + base64.b64encode(f"{user}:{password}".encode()).decode()
        self.ask("initialize", {"protocolVersion": "2025-06-18", "capabilities": {}, "clientInfo": {"name": AGENT, "version": "1"}})
        self.send({"jsonrpc": "2.0", "method": "notifications/initialized"})

    def send(self, message):
        head = {"Authorization": self.key, "Content-Type": "application/json", "Accept": "application/json, text/event-stream", "User-Agent": AGENT}
        if self.session:
            head["Mcp-Session-Id"] = self.session
        try:
            with urllib.request.urlopen(urllib.request.Request(self.url, json.dumps(message).encode(), head), timeout=300) as r:
                self.session = r.headers.get("Mcp-Session-Id") or self.session
                body, kind = r.read().decode(), r.headers.get("Content-Type", "")
        except urllib.error.HTTPError as e:
            if e.code in (401, 403):
                raise Refused("The site does not accept this user name and password.")
            raise Stop(f"The site answered {e.code}: {e.read().decode(errors='replace')[:400]}")
        except OSError as e:
            raise Stop(f"The site cannot be reached: {e}")
        if "event-stream" in kind:
            events = ["".join(x[5:].strip() for x in e.split("\n") if x.startswith("data:")) for e in body.replace("\r", "").split("\n\n")]
            return next((m for m in map(json.loads, filter(None, events)) if m.get("id") == message.get("id")), {})
        return json.loads(body) if body.strip() else {}

    def ask(self, method, params):
        self.count += 1
        answer = self.send({"jsonrpc": "2.0", "id": self.count, "method": method, "params": params})
        if "error" in answer:
            raise Stop(f"{method}: {answer['error'].get('message', answer['error'])}")
        return answer.get("result", {})

    def tool(self, name, /, **arguments):
        got = self.ask("tools/call", {"name": name, "arguments": arguments})
        text = "\n".join(c.get("text", "") for c in got.get("content", []))
        if got.get("isError"):
            raise Stop(f"{name}: {text[:800]}")
        if got.get("structuredContent"):
            return got["structuredContent"]
        try:
            return json.loads(text)
        except ValueError:
            return text


def files():
    kit, pages = [], []
    for f in sorted(SITE.rglob("*")):
        if not f.is_file() or f.name.startswith("."):
            continue
        name = f.relative_to(SITE).as_posix()
        if f.suffix == ".html":
            pages.append({"path": name, "html": f.read_text()})
        elif f.suffix in TEXT:
            kit.append({"path": name, "text": f.read_text()})
        else:
            kit.append({"path": name, "data": base64.b64encode(f.read_bytes()).decode()})
    return kit, pages


def publish(p, site, note):
    kit, pages = files()
    print(f"Sending {len(kit)} files")
    note("kit", p.tool("web_builder_kit_upload", kit=KIT, name=TITLE, files=kit, fresh=True))
    print(f"Publishing {len(pages)} pages")
    note("pages", p.tool("web_builder_import_site", kit=KIT, pages=pages, status="publish", front_page=True, templates=False, menus=False, site_name=TITLE, old_domains=[]))
    note("cache", p.tool("cache_purge", all=True))
    return look(site, pages)


def ready(p, note):
    """The import needs Pursae Web Builder and the theme that leaves the page to the design."""
    try:
        p.tool("web_builder_catalog", kind="hero")
    except Stop as e:
        note("builder", str(e))
        if input("Pursae Web Builder is off. Turn it on? [y/N] ").strip().lower() != "y":
            raise Stop("The site needs it, nothing was done.")
        note("builder on", p.tool("activate_plugin", slug="golementor"))
    themes = p.tool("list_themes")
    note("themes", themes)
    all_themes = themes if isinstance(themes, list) else next((v for v in themes.values() if isinstance(v, list)), []) if isinstance(themes, dict) else []
    name = lambda t: t.get("slug") or t.get("stylesheet") or ""
    hello = next((t for t in all_themes if "hello" in name(t) and "pursae" in name(t)), None)
    if not hello:
        raise Stop("The theme Hello Pursae is not installed on the site.")
    if not (hello.get("active") or hello.get("status") == "active"):
        note("theme", p.tool("activate_theme", slug=name(hello)))
        print("The theme is Hello Pursae now")


def once(p, note):
    """What only has to be done the first time."""
    now = p.tool("get_settings")
    note("settings", now)
    change = {k: v for k, v in {"title": TITLE, "description": TAGLINE}.items() if now.get(k) != v}
    if not now.get("site_icon"):
        icon = p.tool("upload_media", filename="gocker-icon.png", title="Gocker", alt_text="The Gocker gopher on its whale",
                      data_base64=base64.b64encode((SITE / "img" / "icon.png").read_bytes()).decode())
        note("icon", icon)
        if isinstance(icon, dict) and icon.get("id"):
            change["site_icon"] = icon["id"]
    if change:
        note("changed", p.tool("update_settings", **change))
    # The two examples that every new site brings along. They become drafts, nothing is deleted.
    for kind, slug, words in (("page", "sample-page", "This is an example page"), ("post", "hello-world", "Welcome to")):
        got = p.tool(f"list_{kind}s", search="Sample Page" if kind == "page" else "Hello world", per_page=20, context="edit")
        for x in got if isinstance(got, list) else got.get("items", []) if isinstance(got, dict) else []:
            text = x.get("content", {})
            text = text.get("raw") or text.get("rendered", "") if isinstance(text, dict) else str(text)
            if x.get("slug") == slug and x.get("status") == "publish" and words in text:
                p.tool(f"update_{kind}", id=x["id"], status="draft")
                print(f"The example “{slug}” is a draft now")


def look(site, pages):
    """Opens every page the way a visitor does."""
    wrong = []
    for page in pages:
        path = "/" + re.sub(r"(^|/)index\.html$", r"\1", page["path"])
        try:
            with urllib.request.urlopen(urllib.request.Request(site + path, headers={"User-Agent": AGENT, "Cache-Control": "no-cache"}), timeout=30) as r:
                there = r.read().decode()
        except OSError as e:
            wrong.append(f"{path}: {e}")
            continue
        for what, find in (("title", r"<title>(.*?)</title>"), ("heading", r"<h1[^>]*>(.*?)</h1>"), ("description", r'<meta name=["\']description["\'] content=["\'](.*?)["\']\s*/?>')):
            a, b = re.search(find, page["html"], re.S), re.search(find, there, re.S)
            if not b or a[1].strip() != b[1].strip():
                wrong.append(f"{path}: the {what} is {b[1].strip()[:90] if b else 'missing'}")
    for x in wrong:
        print("  !", x)
    print(f"{len(pages)} pages looked at, {len(wrong)} differences")
    return wrong


def ask(prompt):
    """Reads the password without showing it. People paste the whole text for connecting a program, too: then it is taken from
    the line "Application Password: ...", and the other lines do not end up as commands in the shell."""
    try:
        import termios
        fd = sys.stdin.fileno()
        old = termios.tcgetattr(fd)
    except Exception:  # Windows, or no terminal
        return getpass.getpass(prompt).strip()
    silent = old[:3] + [old[3] & ~termios.ECHO] + old[4:]
    termios.tcsetattr(fd, termios.TCSAFLUSH, silent)
    try:
        print(prompt, end="", flush=True)
        while True:
            line = sys.stdin.readline()
            if not line:
                return ""
            line = line.strip()
            named = re.search(r"application password\W*:\s*(.+)$", line, re.I)
            if named or not line or re.fullmatch(r"[A-Za-z0-9 ]{16,80}", line):
                return named[1].strip() if named else line
            if not select.select([sys.stdin], [], [], 1)[0]:
                print("\nThis does not look like the password. Paste only the application password: ", end="", flush=True)
    finally:
        time.sleep(.4)  # the rest of what was pasted
        termios.tcflush(fd, termios.TCIFLUSH)
        termios.tcsetattr(fd, termios.TCSADRAIN, old)
        print()


def main():
    a = argparse.ArgumentParser(description="Puts site/ online at gocker.org.")
    a.add_argument("--site", default="https://gocker.org")
    a.add_argument("--user", default="admin")
    a.add_argument("--watch", action="store_true", help="publish again after every change")
    a.add_argument("--log", help="write the answers of the site into this file")
    a = a.parse_args()
    a.site = a.site.rstrip("/")
    log = open(a.log, "a") if a.log else None

    def note(step, answer):
        if log:
            log.write(json.dumps({"at": time.strftime("%H:%M:%S"), "step": step, "answer": answer}, ensure_ascii=False) + "\n")
            log.flush()

    while True:
        password = ask(f"Application password of “{a.user}” at {a.site} (nothing shows while you paste it): ")
        if not password:
            raise Stop("No password, nothing was done.")
        try:
            p = Pursae(a.site, a.user, password)
            there = p.tool("site_overview")
            break
        except Refused as e:
            print(e, "Try it once more, or press Enter to end.")
    print("Signed in. Putting the site online.", flush=True)
    note("overview", there)
    if urllib.parse.urlsplit(a.site).netloc not in json.dumps(there):
        raise Stop("This is another site, nothing was done.")
    ready(p, note)
    once(p, note)
    publish(p, a.site, note)
    state = lambda: {f: f.stat().st_mtime_ns for f in SITE.rglob("*") if f.is_file()}
    was = state()
    if a.watch:
        print("Online. Waiting for changes in site/, Ctrl+C ends it.", flush=True)
    while a.watch:
        time.sleep(2)
        if (now := state()) != was:
            time.sleep(1)
            was = state()
            try:
                publish(p, a.site, note)
            except Stop as e:
                print(e)
            print("Waiting for changes.", flush=True)


if __name__ == "__main__":
    try:
        main()
    except Stop as e:
        sys.exit(str(e))
    except KeyboardInterrupt:
        print()
