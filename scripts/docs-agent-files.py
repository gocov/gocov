#!/usr/bin/env python3
"""Add the docs site's files for AI tools to site/, after `zensical build`.

- site/<page>.md: each page's Markdown source, at the path the source has
  under docs/ (README.md becomes index.md), so an agent can read a page
  without parsing HTML. Relative links in it still resolve: the copies keep
  docs/'s layout, next to the site's assets/.
- site/llms.txt: the index llmstxt.org describes, one line per page in the
  order of the site's navigation, each linking to the page's Markdown copy.
- site/llms-full.txt: every page in one file, links made absolute.
- site/_headers: a canonical Link header on each copy, naming its HTML page,
  so search engines keep indexing the HTML; llms-full.txt is noindex.

Wrangler runs this before it uploads site/ (build.command in wrangler.jsonc),
and CI runs it after the strict build. Nothing here changes docs/.
Standard library only: the build image has Python, not our dependencies.
"""

import pathlib
import re
import sys
import tomllib

ROOT = pathlib.Path(__file__).resolve().parent.parent
DOCS = ROOT / "docs"
SITE = ROOT / "site"

# A Markdown link or image target: ](target) or ](target "title").
LINK = re.compile(r"(\]\()([^)\s]+)((?:\s+\"[^\"]*\")?\))")


def page_url(site_url: str, src: str) -> str:
    """The HTML address of docs/<src>, with zensical's directory URLs."""
    if src == "README.md":
        return site_url
    return site_url + src.removesuffix(".md") + "/"


def copy_path(src: str) -> str:
    return "index.md" if src == "README.md" else src


def walk_nav(nav, section, out):
    """Flatten zensical.toml's nav into (section, source) pairs, in order.
    Top-level pages go under `section`; a group's pages under its name."""
    for entry in nav:
        for name, value in entry.items():
            if isinstance(value, str):
                out.append((section, value))
            else:
                walk_nav(value, name, out)


def title_and_summary(text: str):
    """The page's H1, and the first sentence of its first paragraph."""
    lines = text.splitlines()
    title = next((l[2:].strip() for l in lines if l.startswith("# ")), "")
    para, started = [], False
    for line in lines:
        if not started:
            if line.startswith("# ") or not line.strip():
                continue
            # A list, table, code block or admonition first: no summary.
            if line.startswith(("#", "!!!", "===", "```", "|", "<", "-", "*", ">")) or re.match(r"\d+\.\s", line):
                break
            started = True
        if not line.strip():
            break
        para.append(line.strip())
    summary = " ".join(para)
    summary = re.sub(r"!?\[([^\]]*)\]\([^)]*\)", r"\1", summary)  # links → their text
    summary = re.sub(r"\*\*?([^*]+)\*\*?", r"\1", summary)  # emphasis
    match = re.match(r"(.+?[.!?])(\s|$)", summary)
    summary = match.group(1) if match else summary
    # A sentence that introduces a snippet ends in a colon; as a summary it ends.
    summary = summary.removesuffix(":") + ("." if summary.endswith(":") else "")
    if len(summary) > 200:
        summary = summary[:200].rsplit(" ", 1)[0].rstrip(",;—- ") + "…"
    return title, summary


def absolute_links(text: str, site_url: str, src: str) -> str:
    """Make a page's relative links absolute, for the one-file copy where
    "cli.md" or "#flags" no longer says which page it means."""
    here = page_url(site_url, src)
    base = src.rsplit("/", 1)[0] + "/" if "/" in src else ""

    def fix(m):
        target = m.group(2)
        if re.match(r"^[a-z][a-z0-9+.-]*:", target):  # https:, mailto:, …
            return m.group(0)
        if target.startswith("#"):
            return m.group(1) + here + target + m.group(3)
        path, _, anchor = target.partition("#")
        if path.endswith(".md"):
            url = page_url(site_url, base + path)
        else:
            url = site_url + base + path
        return m.group(1) + url + ("#" + anchor if anchor else "") + m.group(3)

    # Leave code alone: a fenced block's text is shown, not followed.
    parts = re.split(r"(^```.*?^```[^\n]*$)", text, flags=re.S | re.M)
    return "".join(p if p.startswith("```") else LINK.sub(fix, p) for p in parts)


def main() -> int:
    if not (SITE / "index.html").exists():
        print("docs-agent-files: no site/ build; run `zensical build` first", file=sys.stderr)
        return 1
    config = tomllib.loads((ROOT / "zensical.toml").read_text())["project"]
    site_url = config["site_url"].rstrip("/") + "/"
    name, description = config["site_name"], config["site_description"]

    pages = []
    walk_nav(config["nav"], "Start here", pages)
    listed = {src for _, src in pages}
    # Built but not in the navigation (linked from other pages): still pages.
    for path in sorted(DOCS.rglob("*.md")):
        src = path.relative_to(DOCS).as_posix()
        if src not in listed:
            pages.append(("Other pages", src))

    index = [
        f"# {name} docs",
        "",
        f"> {description}",
        "",
        f"The documentation of {name}, from {site_url}, in the order of the site's navigation. "
        "Each link is a page's Markdown source, served next to its HTML page. "
        f"[llms-full.txt]({site_url}llms-full.txt) has every page in one file.",
    ]
    full = [
        f"# {name} docs",
        "",
        f"> {description}",
        "",
        f"Every page of {site_url}, in the order of the site's navigation. Each page starts with its address.",
    ]
    headers = [
        "",
        "# Written by scripts/docs-agent-files.py. Each page's Markdown copy, for AI",
        "# tools: the HTML page is the one search engines should index.",
        "/llms-full.txt",
        "  X-Robots-Tag: noindex",
    ]

    section = None
    for sect, src in pages:
        text = (DOCS / src).read_text()
        title, summary = title_and_summary(text)
        url, copy = page_url(site_url, src), copy_path(src)

        out = SITE / copy
        out.parent.mkdir(parents=True, exist_ok=True)
        out.write_text(text)

        if sect != section:
            index += ["", f"## {sect}", ""]
            section = sect
        index.append(f"- [{title}]({site_url}{copy})" + (f": {summary}" if summary else ""))

        full += ["", "---", "", f"Source: {url}", "", absolute_links(text, site_url, src).rstrip()]
        headers += [f"/{copy}", f'  Link: <{url}>; rel="canonical"']

    (SITE / "llms.txt").write_text("\n".join(index) + "\n")
    (SITE / "llms-full.txt").write_text("\n".join(full) + "\n")
    # Appended to the _headers zensical copied from overrides/, replacing this
    # script's block from an earlier run so a second run does not repeat it.
    theirs = (SITE / "_headers").read_text() if (SITE / "_headers").exists() else ""
    theirs = theirs.split("\n" + headers[1] + "\n")[0].rstrip("\n") + "\n"
    (SITE / "_headers").write_text(theirs + "\n".join(headers) + "\n")
    print(f"docs-agent-files: {len(pages)} pages → llms.txt, llms-full.txt and Markdown copies")
    return 0


if __name__ == "__main__":
    sys.exit(main())
