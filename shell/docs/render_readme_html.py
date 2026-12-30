#!/usr/bin/env python3
"""Render README_SHELL.md into README_SHELL.html.

README_SHELL.html is a hand-designed page (cover, table of contents, themed
sections). This script keeps its shell (styles, header, footer, scripts) and
regenerates only the content: the table of contents and the <main> sections,
from README_SHELL.md. Run it after editing README_SHELL.md (from repo root):

    python3 shell/docs/render_readme_html.py
"""
import html
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SRC = ROOT / "README_SHELL.md"
DST = ROOT / "README_SHELL.html"

# Section title (## in README_SHELL.md) -> anchor id used by the page CSS/JS.
SECTION_IDS = {
    "特性": "features",
    "项目结构": "structure",
    "快速开始": "quickstart",
    "使用方式": "usage",
    "配置说明": "config",
    "钩子说明": "hooks",
    "备份工作流程": "backup-flow",
    "恢复工作流程": "restore-flow",  # prefix match: title also lists the restore flags
    "异常与兜底": "errors",
    "滚动清理": "cleanup",
    "日志": "logs",
    "日志、manifest 与状态": "logs",
    "使用示例": "examples",
    "开发与测试": "dev",
    "兼容性": "compat",
    "常见问题": "faq",
}

# Step strips shown above the two flow sections.
FLOWS = {
    "backup-flow": [
        ("校验", "hi"), ("加锁", ""), ("预检", ""), ("前置钩子", ""), ("预同步", ""), ("停服", "warn"),
        ("打包", "hi"), ("校验", ""), ("落盘", ""), ("启服", ""), ("异地同步", ""), ("后置钩子", ""), ("清理", ""), ("状态", ""),
    ],
    "restore-flow": [
        ("校验归档", "hi"), ("加锁", ""), ("确认恢复", ""), ("选择数据处理", ""),
        ("前置钩子", ""), ("停服", "warn"), ("快照/预检", ""), ("安全换入", "hi"), ("启服", ""), ("后置钩子", ""),
    ],
}

CODE_COMMENT = re.compile(r"^(\s*(?:[^#\n]*\s)?)(#.*)$")


def inline(text: str) -> str:
    """Convert inline markdown (bold, code) to HTML."""
    text = html.escape(text, quote=False)
    text = re.sub(r"`([^`]+)`", r"<code>\1</code>", text)
    text = re.sub(r"\*\*([^*]+)\*\*", r"<strong>\1</strong>", text)
    return text


def code_block(lines, indent="      ") -> str:
    out = []
    for line in lines:
        esc = html.escape(line, quote=False)
        m = CODE_COMMENT.match(esc)
        if m and not line.lstrip().startswith("#!") and "#" in line:
            esc = f"{m.group(1)}<span class=\"c\">{m.group(2)}</span>"
        out.append(esc)
    return f"{indent}<pre><code>" + "\n".join(out) + "</code></pre>\n"


def table_block(rows, indent="      ") -> str:
    head = [c.strip() for c in rows[0].strip().strip("|").split("|")]
    body = []
    for row in rows[2:]:
        cells = [c.strip() for c in row.strip().strip("|").split("|")]
        tds = []
        for c in cells:
            cls = ' class="req"' if c.startswith("是") else ""
            tds.append(f"<td{cls}>{inline(c)}</td>")
        body.append("            <tr>" + "".join(tds) + "</tr>")
    ths = "".join(f"<th>{html.escape(h)}</th>" for h in head)
    return (
        f"{indent[:-2] if len(indent) >= 2 else indent}<div class=\"table-wrap\">\n"
        f"{indent}  <table>\n"
        f"{indent}    <thead><tr>{ths}</tr></thead>\n"
        f"{indent}    <tbody>\n" + "\n".join(body) + f"\n{indent}    </tbody>\n"
        f"{indent}  </table>\n"
        f"{indent[:-2] if len(indent) >= 2 else indent}</div>\n"
    )


def split_list_item(text: str):
    """Split '- **Title**：rest' into (title, rest) or (None, text)."""
    m = re.match(r"^\*\*([^*]+)\*\*(.*)$", text)
    if m:
        rest = m.group(2)
        # "**Title**（note）：desc" or "**Title**：desc"
        note, sep, desc = rest.partition("：")
        if sep:
            return m.group(1), note.rstrip() + "：" + desc.strip()
        return m.group(1), rest
    return None, text


def render_ul(items, indent="      ", features=False, faq=False) -> str:
    """items: list of (text, [nested (text, children) ...], [code lines])."""
    out = [f"{indent}<ul{' class=\"features\"' if features else ''}>"]
    for text, children, code in items:
        if features:
            title, rest = split_list_item(text)
            if title:
                out.append(f"{indent}  <li><span class=\"ft\">{inline(title)}</span>"
                           f"<span class=\"fd\">{inline(rest)}</span></li>")
                continue
        inner = inline(text)
        if code:
            inner += "\n" + code_block(code, indent + "    ").rstrip("\n")
        if children:
            inner += "\n" + render_ul(children, indent + "    ").rstrip("\n")
        if faq:
            m = re.match(r"^(.*?)\*\*(.+?)\*\*(.*)$", text)
            summary = html.escape(m.group(2)) if m else text
            out.append(f"{indent}  <details>")
            out.append(f"{indent}    <summary>{summary}</summary>")
            out.append(f"{indent}    <div class=\"a\">{inline(text.split('：', 1)[1] if '：' in text else text)}</div>")
            out.append(f"{indent}  </details>")
            continue
        out.append(f"{indent}  <li>{inner}</li>")
    out.append(f"{indent}</ul>")
    return "\n".join(out)


def render_ol(items, indent="      ") -> str:
    out = [f"{indent}<ol>"]
    for text, children, code in items:
        inner = inline(text)
        if code:
            inner += "\n" + code_block(code, indent + "      ").rstrip("\n")
        if children:
            inner += "\n" + render_ul(children, indent + "    ").rstrip("\n")
        out.append(f"{indent}  <li>{inner}</li>")
    out.append(f"{indent}</ol>")
    return "\n".join(out)


def parse_blocks(lines):
    """Yield ('p'|'h3'|'code'|'ul'|'ol'|'table', payload) from markdown lines."""
    i, n = 0, len(lines)
    while i < n:
        line = lines[i]
        s = line.strip()
        if not s:
            i += 1
            continue
        if s.startswith("```"):
            i += 1
            buf = []
            while i < n and not lines[i].strip().startswith("```"):
                buf.append(lines[i][3:] if lines[i].startswith("   ") else lines[i])
                i += 1
            i += 1
            yield ("code", buf)
            continue
        if s.startswith("### "):
            yield ("h3", s[4:].strip())
            i += 1
            continue
        if s.startswith("|"):
            rows = []
            while i < n and lines[i].strip().startswith("|"):
                rows.append(lines[i].strip())
                i += 1
            yield ("table", rows)
            continue
        if re.match(r"^[-*] ", s):
            items = []
            while i < n:
                cur = lines[i]
                cs = cur.strip()
                if re.match(r"^[-*] ", cs):
                    text = cs[2:].strip()
                    children, code = [], []
                    i += 1
                    # continuation lines: nested list or fenced block
                    while i < n:
                        nxt = lines[i]
                        ns = nxt.strip()
                        if re.match(r"^\s{2,}[-*] ", nxt):
                            children.append((ns[2:].strip(), [], []))
                            i += 1
                        elif ns.startswith("```"):
                            i += 1
                            while i < n and not lines[i].strip().startswith("```"):
                                code.append(lines[i][3:] if lines[i].startswith("   ") else lines[i])
                                i += 1
                            i += 1
                        else:
                            break
                    items.append((text, children, code))
                else:
                    break
            yield ("ul", items)
            continue
        if re.match(r"^\d+\. ", s):
            items = []
            while i < n:
                cs = lines[i].strip()
                m = re.match(r"^(\d+)\. (.*)$", cs)
                if not m:
                    break
                text = m.group(2).strip()
                children, code = [], []
                i += 1
                while i < n:
                    nxt = lines[i]
                    ns = nxt.strip()
                    if re.match(r"^\s{2,}[-*] ", nxt):
                        sub, subch = ns[2:].strip(), []
                        i += 1
                        # nested bullets may continue with plain text lines
                        while i < n and lines[i].startswith("     ") and not re.match(r"^\s{2,}[-*] ", lines[i]) \
                                and not re.match(r"^\d+\. ", lines[i].strip()):
                            sub += " " + lines[i].strip()
                            i += 1
                        children.append((sub, subch, []))
                    elif ns.startswith("```"):
                        i += 1
                        while i < n and not lines[i].strip().startswith("```"):
                            code.append(lines[i][3:] if lines[i].startswith("   ") else lines[i])
                            i += 1
                        i += 1
                    else:
                        break
                items.append((text, children, code))
            yield ("ol", items)
            continue
        # paragraph: join until blank / special
        buf = [s]
        i += 1
        while i < n:
            t = lines[i].strip()
            if not t or t.startswith(("#", "|", "```")) or re.match(r"^([-*]|\d+\.) ", t):
                break
            buf.append(t)
            i += 1
        yield ("p", " ".join(buf))


def render_section(num, title, body_lines) -> str:
    sid = section_id(title)
    parts = [f'    <section id="{sid}">',
             f'      <h2><span class="num">{num:02d}</span>{inline(title)}</h2>']
    if sid in FLOWS:
        steps = [f'<span class="flow-step{(" " + cls) if cls else ""}">{label}</span>'
                 for label, cls in FLOWS[sid]]
        parts.append('      <div class="flow">\n        ' + '<span class="flow-arrow">→</span>\n        '.join(steps) + "\n      </div>")
    pending_code = None
    for kind, payload in parse_blocks(body_lines):
        if kind == "h3":
            parts.append(f"      <h3>{inline(payload)}</h3>")
        elif kind == "code":
            if sid == "structure":
                parts.append(code_block(payload).rstrip("\n"))
            elif pending_code is not None:
                parts.append(code_block(payload).rstrip("\n"))
            else:
                parts.append(code_block(payload).rstrip("\n"))
        elif kind == "p":
            if sid == "examples":
                label = payload.rstrip("：:")
                parts.append(f"      <h3>{inline(label)}</h3>")
                pending_code = payload
                continue
            if sid == "config" and payload.startswith("**兼容别名**"):
                parts.append(
                    '      <div class="callout">\n        <span class="ct">兼容别名</span>\n        '
                    + inline(re.sub(r"^\*\*兼容别名\*\*[：:]\s*", "", payload)) + "\n      </div>")
                continue
            parts.append(f"      <p>{inline(payload)}</p>")
        elif kind == "table":
            parts.append(table_block(payload).rstrip("\n"))
        elif kind == "ul":
            parts.append(render_ul(payload, features=(sid == "features"), faq=(sid == "faq")).rstrip("\n"))
        elif kind == "ol":
            parts.append(render_ol(payload).rstrip("\n"))
    parts.append("    </section>")
    return "\n".join(parts)


def section_id(title: str):
    """Return the anchor for a section title, matching by prefix."""
    for key, sid in SECTION_IDS.items():
        if title == key or title.startswith(key + "（"):
            return sid
    return None


def main() -> int:
    text = SRC.read_text(encoding="utf-8")
    page = DST.read_text(encoding="utf-8")

    # Split README_SHELL.md into ## sections (skip the intro before the first ##).
    sections = []
    matches = list(re.finditer(r"^## (.+?)\s*$", text, flags=re.M))
    for idx, m in enumerate(matches):
        start = m.end()
        end = matches[idx + 1].start() if idx + 1 < len(matches) else len(text)
        title = m.group(1).strip()
        if section_id(title):
            sections.append((title, text[start:end].splitlines()))

    main_html = "  <main>\n\n" + "\n\n".join(
        render_section(i + 1, title, body) for i, (title, body) in enumerate(sections)) + "\n\n  </main>"

    toc_html = '  <aside class="toc" aria-label="目录">\n    <p class="toc-title">目录</p>\n' + "".join(
        f'    <a href="#{section_id(title)}">{inline(title)}</a>\n' for title, _ in sections
    ) + "  </aside>"

    new_page, count = re.subn(r"  <main>.*?  </main>", lambda m: main_html, page, count=1, flags=re.S)
    if count != 1:
        print("error: <main> block not found in README_SHELL.html", file=sys.stderr)
        return 1
    new_page, count = re.subn(r'  <aside class="toc" aria-label="目录">.*?</aside>', lambda m: toc_html,
                              new_page, count=1, flags=re.S)
    if count != 1:
        print("error: toc block not found in README_SHELL.html", file=sys.stderr)
        return 1
    DST.write_text(new_page, encoding="utf-8")
    print(f"rendered {len(sections)} sections into {DST.name}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
