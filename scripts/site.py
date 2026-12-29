#!/usr/bin/env python3
"""Makes the documentation pages of gocker.org.

    python3 scripts/site.py          writes site/docs/
    python3 scripts/site.py --check  only says whether they are up to date

The texts are the Markdown files in docs/guide, plus docs/APP-FILE.md and docs/BENCHMARK.md. It needs nothing but
Python, and it stops at a link that leads nowhere. Reading images requires directory-relative opens with symlink protection.
"""
import html
import json
import os
import pathlib
import re
import stat
import sys
from contextlib import ExitStack

ROOT = pathlib.Path(__file__).resolve().parent.parent
SITE, GUIDE, IMAGES = ROOT / "site", ROOT / "docs" / "guide", ROOT / "docs" / "img"
URL, CODE = "https://gocker.org", "https://github.com/boracomet/gocker/blob/main/"

# The order of the menu: the group, and its pages with the picture on the ship.
MENU = [
    ("Start", ["install", "first-app", "coolify-dokploy", "kamal"]),
    ("Every day", ["versions", "domains", "backups", "messages"]),
    ("Growing", ["servers", "private-access", "security"]),
    ("Tools", ["command-line", "gocker-yaml", "assistants"]),
    ("Reference", ["configuration", "benchmark", "good-to-know"]),
]
# Pages whose text already exists for people who read the code.
ELSEWHERE = {
    "gocker-yaml": ("docs/APP-FILE.md", "Settings in the code: gocker.yaml", "gocker.yaml",
                    "Keep the build and start command, port, variables and storage of an app in gocker.yaml, next to its code."),
    "benchmark": ("docs/BENCHMARK.md", "What the panel itself costs", "Benchmark",
                  "Memory, processor and disk of Gocker, Dokploy and Coolify at rest, empty and with three apps installed: every number, and how it was measured."),
}
SHIP = {"install": "install", "first-app": "blog", "coolify-dokploy": "moving", "kamal": "kamal", "versions": "v13", "domains": "https", "backups": "backup", "messages": "ntfy", "servers": "server",
        "private-access": "tunnel", "security": "firewall", "command-line": "gocker", "gocker-yaml": "yaml", "assistants": "claude",
        "configuration": "settings", "benchmark": "45 MB", "good-to-know": "notes", "": "docs"}
PAINT = {"Start": "#c4431f", "Every day": "#35558c", "Growing": "#2b7a75", "Tools": "#35558c", "Reference": "#c4431f"}


def slug(text):
    return re.sub(r"[^a-z0-9]+", "-", re.sub(r"<[^>]+>|`", "", text).lower()).strip("-")


def code(text):
    """Cloudflare hides what looks like an e-mail address, also inside a command. A <span> around the @ keeps it readable."""
    return re.sub(r"(?<=[\w.-])@(?=[\w-]+\.\w)", "<span>@</span>", html.escape(text, quote=False))


class Page:
    def __init__(self, name):
        self.name = name
        if name in ELSEWHERE:
            self.source, self.title, self.short, self.description = ELSEWHERE[name]
            text = (ROOT / self.source).read_text()
            text = text.split("\n", 1)[1]  # its heading is the title here
        else:
            self.source = f"docs/guide/{name}.md"
            _, head, text = (ROOT / self.source).read_text().split("---\n", 2)
            fields = dict(line.split(": ", 1) for line in head.strip().split("\n"))
            self.title, self.short, self.description = fields["title"], fields["short"], fields["description"]
        self.text, self.contents, self.links = text, [], []
        self.path = f"/docs/{name}/" if name else "/docs/"

    def link(self, to):
        if re.match(r"https?:|mailto:", to):
            return to
        file, _, part = to.partition("#")
        if not file:
            self.links.append((self.name, part))
            return "#" + part
        if file.endswith(".md") and "/" not in file:
            self.links.append((file[:-3], part))
            return f"/docs/{file[:-3]}/" + (f"#{part}" if part else "")
        return CODE + str((ROOT / self.source).parent.joinpath(file).resolve().relative_to(ROOT))

    def inline(self, text):
        kept = []

        def keep(piece):
            kept.append(piece)
            return f"\0{len(kept) - 1}\0"

        text = re.sub(r"`([^`]+)`", lambda m: keep(f"<code>{code(m[1])}</code>"), text)
        text = html.escape(text, quote=False)
        text = re.sub(r"\[([^\]]+)\]\(([^)]+)\)", lambda m: keep(f'<a href="{html.escape(self.link(html.unescape(m[2])))}">') + m[1] + "</a>", text)
        text = re.sub(r"\*\*(.+?)\*\*", r"<b>\1</b>", text)
        text = re.sub(r"\*(.+?)\*", r"<em>\1</em>", text)
        while "\0" in text:
            text = re.sub(r"\0(\d+)\0", lambda m: kept[int(m[1])], text)
        return text

    def table(self, rows):
        cells = [[c.strip() for c in re.split(r"(?<!\\)\|", r.strip().strip("|"))] for r in rows]
        head, right = cells[0], [c.endswith(":") for c in cells[1]]
        mark = lambda i: ' class="n"' if i < len(right) and right[i] else ""
        out = ['<div class="table" tabindex="0"><table>']
        if any(head):
            cols, i = [], 0
            while i < len(head):  # an empty head belongs to the one before it
                wide = 1
                while head[i] and i and i + wide < len(head) and not head[i + wide]:
                    wide += 1
                span = f' colspan="{wide}"' if wide > 1 else ""
                cols.append(f'<th scope="col{"group" if wide > 1 else ""}"{span}{mark(i)}>{self.inline(head[i])}</th>' if head[i] else "<td></td>")
                i += wide
            out.append("<thead><tr>" + "".join(cols) + "</tr></thead>")
        out.append("<tbody>")
        for row in cells[2:]:
            out.append("<tr>" + "".join((f'<th scope="row">{self.inline(c)}</th>' if i == 0 else f"<td{mark(i)}>{self.inline(c)}</td>") for i, c in enumerate(row)) + "</tr>")
        return "".join(out) + "</tbody></table></div>"

    def body(self, images):
        lines, out, i = self.text.strip().split("\n"), [], 0
        starts = lambda s: re.match(r"#{2,4} |```|> |- |\d+\. |\||!\[", s)
        while i < len(lines):
            line = lines[i]
            if not line.strip():
                i += 1
            elif line.startswith("```"):
                end = next(k for k in range(i + 1, len(lines)) if lines[k].startswith("```"))
                out.append('<div class="code copyable"><pre tabindex="0"><code>' + code("\n".join(lines[i + 1:end])) + "</code></pre></div>")
                i = end + 1
            elif m := re.match(r"(#{2,4}) (.+)", line):
                level, name = len(m[1]), slug(m[2])
                if level == 2:
                    self.contents.append((name, re.sub(r"`", "", m[2])))
                out.append(f'<h{level} id="{name}">{self.inline(m[2])}</h{level}>')
                i += 1
            elif m := re.match(r"!\[([^\]]*)\]\(([^)]+)\)$", line):
                file = m[2].rsplit("/", 1)[-1]
                if file not in images:
                    images[file] = read_image(file)
                _, (width, height) = images[file]
                out.append(f'<figure><img src="/img/docs/{file}" width="{width}" height="{height}" alt="{html.escape(m[1])}" loading="lazy" decoding="async"></figure>')
                i += 1
            elif line.startswith("> "):
                part = []
                while i < len(lines) and lines[i].startswith(">"):
                    part.append(lines[i].lstrip("> "))
                    i += 1
                out.append(f'<aside class="note"><p>{self.inline(" ".join(part))}</p></aside>')
            elif line.startswith("|"):
                part = []
                while i < len(lines) and lines[i].startswith("|"):
                    part.append(lines[i])
                    i += 1
                out.append(self.table(part))
            elif m := re.match(r"(- |(\d+)\. )", line):
                kind, items, first = ("ul", [], None) if line.startswith("- ") else ("ol", [], int(m[2]))
                while i < len(lines) and re.match(r"- " if kind == "ul" else r"\d+\. ", lines[i]):
                    items.append(self.inline(re.sub(r"^(- |\d+\. )", "", lines[i])))
                    i += 1
                start = f' start="{first}"' if first and first > 1 else ""
                out.append(f"<{kind}{start}>" + "".join(f"<li>{x}</li>" for x in items) + f"</{kind}>")
            else:
                part = []
                while i < len(lines) and lines[i].strip() and not (part and starts(lines[i])):
                    part.append(lines[i])
                    i += 1
                out.append(f"<p>{self.inline(' '.join(part))}</p>")
        return "\n".join(out)


def read_image(file):
    if not re.fullmatch(r"[a-zA-Z0-9_.-]+\.webp", file):
        raise ValueError(f"Invalid documentation image name: {file!r}")
    if os.open not in os.supports_dir_fd or not all(
            hasattr(os, flag) for flag in ("O_NOFOLLOW", "O_DIRECTORY", "O_NONBLOCK")):
        raise OSError("This platform cannot open documentation images without following symlinks")

    # Open each directory relative to the last so a symlink cannot redirect even an intermediate component.
    flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
    with ExitStack() as opened:
        directory = os.open(ROOT, flags)
        opened.callback(os.close, directory)
        for part in IMAGES.relative_to(ROOT).parts:
            directory = os.open(part, flags, dir_fd=directory)
            opened.callback(os.close, directory)
        with open(file, "rb", opener=lambda name, mode: os.open(
                name, mode | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=directory)) as image:
            if not stat.S_ISREG(os.fstat(image.fileno()).st_mode):
                raise ValueError(f"Documentation image {file!r} is not a regular file")
            data = image.read()
    return data, size(file, data)


def size(file, b):
    """Read the dimensions from a supported WebP container and image header."""
    def number(start, end):
        return int.from_bytes(b[start:end], "little")

    if len(b) >= 20 and b[:4] == b"RIFF" and b[8:12] == b"WEBP" and number(4, 8) + 8 == len(b):
        kind, length = b[12:16], number(16, 20)
        end = 20 + length + (length & 1)
        if end <= len(b) and len(b) % 2 == 0:
            if kind == b"VP8X" and length >= 10 and end + 8 <= len(b):
                width, height = 1 + number(24, 27), 1 + number(27, 30)
                if width * height < 2**32:
                    return width, height
            if kind == b"VP8L" and length > 5 and b[20] == 0x2F:
                n = number(21, 25)
                if n >> 29 == 0:
                    return 1 + (n & 0x3FFF), 1 + (n >> 14 & 0x3FFF)
            if kind == b"VP8 " and length > 10 and not b[20] & 1 and b[23:26] == b"\x9d\x01\x2a":
                width, height = number(26, 28) & 0x3FFF, number(28, 30) & 0x3FFF
                if width and height:
                    return width, height
    raise ValueError(f"Documentation image {file!r} has an invalid or unsupported WebP header")


def head(path, title, description, data):
    e = html.escape
    return f"""<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{e(title)}</title>
<meta name="description" content="{e(description)}">
<link rel="canonical" href="{URL}{path}">
<meta property="og:type" content="{'article' if path != '/docs/' else 'website'}">
<meta property="og:site_name" content="Gocker">
<meta property="og:url" content="{URL}{path}">
<meta property="og:locale" content="en_US">
<meta property="og:title" content="{e(title)}">
<meta property="og:description" content="{e(description)}">
<meta property="og:image" content="{URL}/img/share.png">
<meta property="og:image:width" content="1200">
<meta property="og:image:height" content="630">
<meta property="og:image:alt" content="Gocker: your apps online, no Docker knowledge needed. A whale pulls three small ships with containers.">
<meta name="twitter:card" content="summary_large_image">
<meta name="theme-color" content="#f9ecdb" media="(prefers-color-scheme: light)">
<meta name="theme-color" content="#14263d" media="(prefers-color-scheme: dark)">
<link rel="icon" href="/img/mark.svg" type="image/svg+xml">
<link rel="preconnect" href="https://fonts.googleapis.com">
<link rel="preconnect" href="https://fonts.gstatic.com" crossorigin>
<link rel="stylesheet" href="https://fonts.googleapis.com/css2?family=Gabarito:wght@600;800&display=swap">
<link rel="stylesheet" href="/style.css">
<link rel="stylesheet" href="/docs.css">
<script type="application/ld+json">{json.dumps(data, ensure_ascii=False)}</script>
</head>"""


def top(title, lead, crumb, label, paint):
    dark = "#16233d" if paint == "#eba25f" else "#fff"
    return f"""<body class="docs">
<a class="skip" href="#content">Skip to the content</a>
<header class="hero">
  <nav class="nav wrap" aria-label="Main menu">
    <a class="brand" href="/"><img src="/img/mark.svg" width="40" height="40" alt="">Gocker</a>
    <div class="nav-links">
      <a href="/#how-it-works">How it works</a>
      <a href="/#features">Features</a>
      <a href="/docs/" aria-current="{'page' if not crumb else 'true'}">Docs</a>
    </div>
    <a class="nav-gh" href="https://github.com/boracomet/gocker">GitHub</a>
  </nav>
  <div class="docs-title wrap">
    {crumb}<h1>{html.escape(title)}</h1>
    <p>{html.escape(lead)}</p>
  </div>
  <div class="scene" aria-hidden="true">
    <i class="wave far"></i>
    <svg class="ship" viewBox="0 -62 160 112"><g class="bob">
      <path d="M8-38h22V2H8Z" fill="#f4e9d8"/><path d="M12-31h14v10H12Z" fill="#7fb4c9"/>
      <path d="M0 0h156c-2 24-12 44-28 48H24C10 44 2 24 0 0Z" fill="#16233d"/><path d="M2 10h152l-2 9H4Z" fill="#f4e9d8"/>
      <rect x="36" y="-54" width="104" height="54" rx="3" fill="{paint}"/>
      <path d="M46-52V-4M58-52V-4M70-52V-4M82-52V-4M94-52V-4M106-52V-4M118-52V-4M130-52V-4" stroke="#000" stroke-opacity=".14" stroke-width="3"/>
      <text x="88" y="-20" fill="{dark}">{html.escape(label)}</text>
    </g></svg>
    <i class="wave mid"></i>
    <i class="wave near"></i>
  </div>
</header>"""


FOOT = """<footer>
  <div class="wrap">
    <a class="brand" href="/"><img src="/img/mark.svg" width="40" height="40" alt="">Gocker</a>
    <nav aria-label="More">
      <a href="/docs/">Documentation</a>
      <a href="https://github.com/boracomet/gocker">GitHub</a>
      <a href="https://github.com/boracomet/gocker/releases">Releases</a>
      <a href="https://github.com/boracomet/gocker/blob/main/docs/API.md">API</a>
      <a href="https://github.com/boracomet/gocker/blob/main/LICENSE">License</a>
    </nav>
    <p>The mascot is an original drawing inspired by the Go gopher designed by Renée French (<a href="https://creativecommons.org/licenses/by/4.0/">CC BY 4.0</a>). Gocker is an independent, open source project (Apache 2.0) and not for profit. It is not affiliated with Docker, Inc. or the Go project.</p>
  </div>
</footer>
<script src="/site.js" defer></script>
</body>
</html>
"""


def menu(pages, now):
    out = []
    for group, names in MENU:
        items = "".join(f'<li><a href="{pages[n].path}"{" aria-current=" + chr(34) + "page" + chr(34) if n == now else ""}>{html.escape(pages[n].short)}</a></li>' for n in names)
        out.append(f"<div><b>{group}</b><ul>{items}</ul></div>")
    return "".join(out)


def crumbs(*steps):
    return {"@type": "BreadcrumbList", "itemListElement": [{"@type": "ListItem", "position": i + 1, "name": n, "item": URL + p} for i, (n, p) in enumerate(steps)]}


def build():
    order = [n for _, names in MENU for n in names]
    group = {n: g for g, names in MENU for n in names}
    pages = {n: Page(n) for n in order}
    images = {}
    bodies = {n: p.body(images) for n, p in pages.items()}
    for n, p in pages.items():
        for to, part in p.links:
            assert to in pages, f"{p.source}: there is no page {to}"
            assert not part or f'id="{part}"' in bodies[to], f"{p.source}: {to} has no part {part}"
    files = {}
    for i, n in enumerate(order):
        p = pages[n]
        contents = "".join(f'<li><a href="#{a}">{html.escape(t)}</a></li>' for a, t in p.contents)
        data = {"@context": "https://schema.org", "@graph": [
            {"@type": "TechArticle", "headline": p.title, "description": p.description, "url": URL + p.path, "inLanguage": "en", "image": f"{URL}/img/share.png",
             "isPartOf": {"@type": "WebSite", "name": "Gocker", "url": URL + "/"}},
            crumbs(("Gocker", "/"), ("Documentation", "/docs/"), (p.title, p.path))]}
        near = ""
        if i > 0:
            near += f'<a rel="prev" href="{pages[order[i - 1]].path}"><span>Before</span>{html.escape(pages[order[i - 1]].title)}</a>'
        if i + 1 < len(order):
            near += f'<a rel="next" href="{pages[order[i + 1]].path}"><span>Next</span>{html.escape(pages[order[i + 1]].title)}</a>'
        files[f"docs/{n}/index.html"] = "\n".join([
            head(p.path, f"{p.title} | Gocker docs", p.description, data),
            top(p.title, p.description, '<p class="crumb"><a href="/docs/">Documentation</a></p>', SHIP[n], PAINT[group[n]]),
            f"""<main class="docs-page wrap" id="content">
  <nav class="docs-menu" aria-label="Documentation"><details open><summary>All pages</summary>{menu(pages, n)}</details></nav>
  <article>
{bodies[n]}
    <p class="edit"><a href="{CODE}{p.source}">See this page on GitHub</a></p>
    <nav class="near" aria-label="More pages">{near}</nav>
  </article>
  <nav class="docs-parts" aria-label="On this page"><b>On this page</b><ul>{contents}</ul></nav>
</main>""", FOOT])
    lead = "Short guides in plain words. Start with the first one, or go straight to what you need."
    cards = "".join(
        f'<section><h2 id="{slug(g)}">{g}</h2><ul>' + "".join(f'<li><a href="{pages[n].path}"><b>{html.escape(pages[n].title)}</b><span>{html.escape(pages[n].description)}</span></a></li>' for n in names) + "</ul></section>"
        for g, names in MENU)
    files["docs/index.html"] = "\n".join([
        head("/docs/", "Gocker documentation: guides in plain words", "Install Gocker, put your first app online, connect a domain, move from Coolify, Dokploy or Kamal, and look up every setting.",
             {"@context": "https://schema.org", "@graph": [{"@type": "CollectionPage", "name": "Gocker documentation", "url": URL + "/docs/", "inLanguage": "en"}, crumbs(("Gocker", "/"), ("Documentation", "/docs/"))]}),
        top("Documentation", lead, "", SHIP[""], PAINT["Start"]),
        f'<main class="docs-start wrap" id="content">{cards}</main>', FOOT])
    return files, images


files, images = build()
if "--check" in sys.argv:
    old = [f for f, text in files.items() if not (SITE / f).exists() or (SITE / f).read_text() != text]
    sys.exit("Run python3 scripts/site.py, these are not up to date: " + ", ".join(old) if old else 0)
for f, text in files.items():
    (SITE / f).parent.mkdir(parents=True, exist_ok=True)
    (SITE / f).write_text(text)
(SITE / "img" / "docs").mkdir(parents=True, exist_ok=True)
for f, (data, _) in images.items():
    (SITE / "img" / "docs" / f).write_bytes(data)
print(f"{len(files)} files, {len(images)} pictures")
