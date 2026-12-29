#!/usr/bin/env python3
"""Puts site/ online at gocker.org, which runs on Pursae.

    python3 scripts/publish_site.py            once
    python3 scripts/publish_site.py --watch    again after every change in site/, until you press Ctrl+C

It asks for an application password (Pursae: Users, Profile, Application Passwords) and keeps it only in its memory.
The pages stay editable in Pursae Web Builder; what somebody changed there is replaced by the next run.
Publishing requires directory-relative file opens with symlink protection.
"""
import argparse
import base64
from contextlib import ExitStack, contextmanager
import getpass
import html
import importlib.util
import json
import os
import pathlib
import re
import select
import stat
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

SITE = pathlib.Path(__file__).resolve().parent.parent / "site"
KIT, TITLE, TAGLINE = "gocker", "Gocker", "Put your apps online on your own server"
TEXT = {".css", ".js", ".svg", ".json", ".txt"}
AGENT = "gocker-site-publisher"
PART = 700_000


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


@contextmanager
def site_root():
    if os.open not in os.supports_dir_fd or not all(
        hasattr(os, flag) for flag in ("O_DIRECTORY", "O_NOFOLLOW", "O_NONBLOCK")
    ):
        raise Stop("Publishing requires an operating system that can open site files without following symlinks.")
    try:
        fd = os.open(SITE, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    except OSError as e:
        raise Stop(f"Cannot open the site directory: {e}") from e
    try:
        yield fd
    finally:
        os.close(fd)


def read_site_file(root, path, mode):
    """Open each path component relative to the directory we already opened."""
    if path.anchor or not path.parts or ".." in path.parts:
        raise Stop(f"Invalid site file path: {path}")
    try:
        with ExitStack() as opened:
            parent = root
            for name in path.parts[:-1]:
                parent = os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent)
                opened.callback(os.close, parent)
            # A file could become a FIFO after discovery. Do not block before checking its type.
            fd = os.open(path.name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=parent)
            opened.callback(os.close, fd)
            if not stat.S_ISREG(os.fstat(fd).st_mode):
                raise Stop(f"Not a regular site file: {path}")
            with open(fd, mode, closefd=False) as f:
                return f.read()
    except OSError as e:
        raise Stop(f"Cannot read site file {path}: {e}") from e


def files():
    kit, pages = [], []
    with site_root() as root:
        for f in sorted(SITE.rglob("*")):
            if f.name.startswith("."):
                continue
            path = f.relative_to(SITE)
            kind = f.lstat().st_mode
            if stat.S_ISLNK(kind):
                raise Stop(f"Symlinks are not allowed in site files: {path}")
            if not stat.S_ISREG(kind):
                continue
            name = path.as_posix()
            if f.suffix == ".html":
                pages.append({"path": name, "html": read_site_file(root, path, "r")})
            elif f.suffix in TEXT:
                kit.append({"path": name, "text": read_site_file(root, path, "r")})
            else:
                kit.append({"path": name, "data": base64.b64encode(read_site_file(root, path, "rb")).decode()})
    return kit, pages


def publish(p, site, note, confirm):
    kit, pages = files()
    parts, size = [[]], 0
    for f in kit:  # in parts, because a server may refuse a large request
        n = len(json.dumps(f))
        if parts[-1] and size + n > PART:
            parts, size = parts + [[]], 0
        parts[-1].append(f)
        size += n
    print(f"Sending {len(kit)} files", flush=True)
    for i, part in enumerate(parts):
        note("kit", p.tool("web_builder_kit_upload", kit=KIT, name=TITLE, files=part, fresh=i == 0, commit=i == len(parts) - 1))
    print(f"Publishing {len(pages)} pages")
    imported = p.tool("web_builder_import_site", kit=KIT, pages=pages, status="publish", front_page=True, templates=False, menus=False, site_name=TITLE, old_domains=[])
    note("pages", imported)
    seo(p, site, pages, imported, note, confirm)
    note("cache", p.tool("cache_purge", all=True))
    return look(site, pages)


def ready(p, there, note, confirm):
    """The import needs Pursae Web Builder and the theme that leaves the page to the design."""
    if not there.get("web_builder", {}).get("active"):
        if not confirm("Pursae Web Builder is off on the site, and the pages need it. Turn it on?"):
            raise Stop("The pages need Pursae Web Builder, nothing was done.")
        note("builder on", p.tool("activate_plugin", slug=there.get("web_builder", {}).get("plugin_slug") or "golementor"))
        print("Pursae Web Builder is on now", flush=True)
    listed = lambda x: x if isinstance(x, list) else next((v for v in x.values() if isinstance(v, list)), []) if isinstance(x, dict) else []
    slug = lambda t: t.get("slug") or t.get("stylesheet") or ""
    find = lambda x: next((t for t in listed(x) if slug(t) == "hello-pursae"), None)
    themes = p.tool("list_themes")
    note("themes", themes)
    hello = find(themes)
    if not hello:
        library = p.tool("list_theme_library", search="hello")
        note("library", library)
        if not find(library):
            raise Stop("The theme Hello Pursae is neither installed nor in the library of the site.")
        note("theme installed", p.tool("install_theme", slug="hello-pursae"))
        hello = {}
    if not (hello.get("active") or hello.get("status") == "active"):
        note("theme", p.tool("activate_theme", slug="hello-pursae"))
        print("The theme is Hello Pursae now", flush=True)


def once(p, note):
    """What only has to be done the first time."""
    now = p.tool("get_settings")
    note("settings", now)
    change = {k: v for k, v in {"title": TITLE, "description": TAGLINE}.items() if now.get(k) != v}
    if not now.get("site_icon"):
        with site_root() as root:
            data = read_site_file(root, pathlib.Path("img/icon.png"), "rb")
        icon = p.tool("upload_media", filename="gocker-icon.png", title="Gocker", alt_text="The Gocker gopher on its whale",
                      data_base64=base64.b64encode(data).decode())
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


def seo(p, site, pages, imported, note, confirm):
    """Titles, descriptions and share pictures: Pursae SEO writes them into the pages, and only while it is on."""
    there = p.tool("site_overview").get("plugins", {})
    if not any(str(x).startswith("seo-go") for x in there.get("active", [])):
        if not confirm("Pursae SEO is off on the site. Without it search engines and shared links show no description and no picture. Turn it on?"):
            print("Pursae SEO stays off: the pages have no description and no share picture", flush=True)
            return
        note("seo on", p.tool("activate_plugin", slug="seo-go"))
        print("Pursae SEO is on now", flush=True)
    note("seo settings", p.tool("seo_update_settings", settings={k: site + "/img/share.png" for k in ("default_image", "home_og_image")}))
    number = {x["path"]: x["post_id"] for x in imported["pages"] if x.get("post_id")}
    for page in pages:
        head = page["html"].split("<body")[0]
        meta = lambda name: next((html.unescape(x) for x in re.findall(rf'<meta (?:name|property)="{name}" content="(.*?)"', head)), "")
        want = {"title": html.unescape(re.search(r"<title>(.*?)</title>", head, re.S)[1]).strip(), "description": meta("description"),
                "og_title": meta("og:title"), "og_description": meta("og:description"), "og_image": meta("og:image")}
        now = p.tool("seo_get_meta", id=number[page["path"]]).get("fields", {})
        if change := {k: v for k, v in want.items() if now.get(k) != v}:
            note("seo", p.tool("seo_update_meta", id=number[page["path"]], fields=change))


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
        for what, find in (("title", r"<title>(.*?)</title>"), ("heading", r"<h1[^>]*>(.*?)</h1>"), ("description", r'<meta name=["\']description["\'] content=["\'](.*?)["\']\s*/?>'), ("share title", r'<meta property=["\']og:title["\'] content=["\'](.*?)["\']\s*/?>')):
            a, b = re.search(find, page["html"], re.S), re.search(find, there, re.S)
            if not b or html.unescape(a[1]).strip() != html.unescape(b[1]).strip():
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


def confirm(question):
    return input(question + " [y/N] ").strip().lower() == "y"


def online(site, user, password, note, confirm):
    """Everything between the password and the finished site."""
    p = Pursae(site, user, password)
    there = p.tool("site_overview")
    note("overview", there)
    if urllib.parse.urlsplit(site).netloc not in json.dumps(there):
        raise Stop("This is another site, nothing was done.")
    ready(p, there, note, confirm)
    once(p, note)
    return publish(p, site, note, confirm)


def newest():
    """This program as the file says it now: with --watch a repair counts at once, without typing the password again."""
    spec = importlib.util.spec_from_file_location("publish_site_now", __file__)
    m = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(m)
    return m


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
            Pursae(a.site, a.user, password).tool("get_me")
            break
        except Refused as e:
            print(e, "Try it once more, or press Enter to end.")
    print("Signed in. Putting the site online.", flush=True)
    note("signed in", "")
    if not a.watch:
        online(a.site, a.user, password, note, confirm)
        return
    state = lambda: {f: f.stat().st_mtime_ns for f in [pathlib.Path(__file__), *SITE.rglob("*")] if f.is_file() and not f.name.startswith(".")}
    while True:
        was = state()
        try:
            newest().online(a.site, a.user, password, note, confirm)
            note("done", "")
            print("Online. Waiting for changes in site/, Ctrl+C ends it.", flush=True)
        except Exception as e:  # also one of the newer program: the password stays, the next change starts it again
            note("stopped", f"{type(e).__name__}: {e}")
            print(f"{e}\nWaiting for a repair, leave this open.", flush=True)
        while state() == was:
            time.sleep(2)
        time.sleep(1)


if __name__ == "__main__":
    try:
        main()
    except Stop as e:
        sys.exit(str(e))
    except KeyboardInterrupt:
        print()
