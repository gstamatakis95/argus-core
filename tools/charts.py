"""Draws the small data charts in docs/ (bars, quadrants, schedules) as SVG files.

D2 draws boxes and arrows but no charts, so the few charts in the docs are YAML files
(``docs/diagrams/<doc>/<NN-name>.chart.yaml``) drawn here into an SVG next to them.
The SVG matches the D2 diagrams: same palette, same font stack, an opaque background,
and a ``prefers-color-scheme: dark`` block with the dark palette, so it reads on GitHub
and in the workbench in both modes. ``tools/diagrams.py`` calls ``render`` for every
chart file; nothing here needs a network or a browser.

Chart kinds and their keys (all text is plain; ``\\n`` breaks a line):

- ``bar``: ``title``, ``unit`` (axis label), ``max`` (optional), ``format`` (``"{:.2f}"``),
  ``bars`` (list of ``[label, value]``). Drawn horizontally, largest first unless
  ``keep_order: true``.
- ``quadrant``: ``title``, ``x`` and ``y`` (``[low label, high label]``), ``quadrants``
  (top right, top left, bottom left, bottom right, as Mermaid numbers them), ``points``
  (list of ``[label, x, y]`` in 0..1).
- ``schedule``: ``title``, ``start`` (ISO date), ``sections`` (list of ``{name, tasks}``),
  each task ``{id, name, days, after}`` or ``{id, name, days, start}``.
"""

from __future__ import annotations

import datetime as dt
import html
import math
from pathlib import Path
from typing import Any

import yaml

FONT = "'Source Sans Pro', 'Source Sans 3', 'Segoe UI', system-ui, -apple-system, sans-serif"

# The same values as docs/diagrams/style.d2 (light, then dark).
CSS = """
.bg { fill: #ffffff; } .ink { fill: #13262c; } .ink2 { fill: #3c5056; } .ink3 { fill: #6a7c80; }
.grid { stroke: #e7ecea; } .axis { stroke: #a3b1b0; } .mark { fill: #2a3fcb; } .wash { fill: #eef0fa; }
.wash2 { fill: #f4f6fc; } .ring { stroke: #ffffff; }
@media (prefers-color-scheme: dark) {
  .bg { fill: #0e191c; } .ink { fill: #e3ebe8; } .ink2 { fill: #bccbc9; } .ink3 { fill: #8ea1a2; }
  .grid { stroke: #1f3138; } .axis { stroke: #4f6469; } .mark { fill: #93a5ff; } .wash { fill: #172038; }
  .wash2 { fill: #131b2f; } .ring { stroke: #0e191c; }
}
text { font-family: FONT; }
""".replace("FONT", FONT)


def _esc(s: Any) -> str:
    """Escapes a value for SVG text.

    Args:
        s: Any value.

    Returns:
        The value as escaped text.
    """
    return html.escape(str(s), quote=True)


def _text(x: float, y: float, s: str, cls: str = "ink", size: float = 13, anchor: str = "start",
          weight: int = 400, lh: float = 1.25) -> str:
    """One text element, with ``\\n`` as line breaks.

    Args:
        x: Left (or anchor) position.
        y: Baseline of the first line.
        s: The text.
        cls: CSS class for its colour.
        size: Font size in pixels.
        anchor: SVG text-anchor.
        weight: Font weight.
        lh: Line height as a multiple of the size.

    Returns:
        SVG markup.
    """
    lines = str(s).split("\n")
    spans = "".join(f'<tspan x="{x:.1f}" dy="{0 if i == 0 else size * lh:.1f}">{_esc(t)}</tspan>'
                    for i, t in enumerate(lines))
    return (f'<text class="{cls}" x="{x:.1f}" y="{y:.1f}" font-size="{size}" font-weight="{weight}" '
            f'text-anchor="{anchor}">{spans}</text>')


def _svg(w: float, h: float, body: list[str], title: str) -> str:
    """Wraps chart elements in a standalone SVG document.

    Args:
        w: Width in pixels.
        h: Height in pixels.
        body: The chart's elements.
        title: Accessible title.

    Returns:
        The SVG document.
    """
    return (f'<svg xmlns="http://www.w3.org/2000/svg" width="{w:.0f}" height="{h:.0f}" '
            f'viewBox="0 0 {w:.0f} {h:.0f}" role="img" aria-label="{_esc(title)}">'
            f"<title>{_esc(title)}</title><style>{CSS}</style>"
            f'<rect class="bg" x="0" y="0" width="{w:.0f}" height="{h:.0f}"/>' + "".join(body) + "</svg>\n")


def _width(s: str, size: float) -> float:
    """Rough width of a text line, enough to lay out labels.

    Args:
        s: The text (longest line counts).
        size: Font size.

    Returns:
        Width in pixels.
    """
    return max(len(t) for t in str(s).split("\n")) * size * 0.52


def _nice(v: float) -> float:
    """A round axis maximum at or above a value.

    Args:
        v: The largest value.

    Returns:
        1, 2, 2.5 or 5 times a power of ten.
    """
    if v <= 0:
        return 1.0
    p = 10 ** len(str(int(v))) / 10 if v >= 1 else 0.1
    while p * 10 < v:
        p *= 10
    for m in (1, 2, 2.5, 5, 10):
        if m * p >= v:
            return m * p
    return 10 * p


def _ticks(top: float) -> int:
    """How many intervals to split an axis into so that every tick is a round number.

    Args:
        top: The axis maximum.

    Returns:
        The number of intervals (2 to 6).
    """
    for n in (5, 4, 6, 3, 2):
        step = top / n
        exp = 10 ** math.floor(math.log10(step)) if step > 0 else 1
        if any(abs(step - m * exp) < 1e-9 * max(top, 1) for m in (1, 2, 2.5, 3, 5)):
            return n
    return 4


def bar(spec: dict[str, Any]) -> str:
    """A horizontal bar chart with one series, values labelled at the bar ends.

    Args:
        spec: The chart file's content.

    Returns:
        The SVG document.
    """
    bars = [(str(a), float(b)) for a, b in spec["bars"]]
    if not spec.get("keep_order"):
        bars.sort(key=lambda t: -t[1])
    fmt = spec.get("format", "{:g}")
    top = float(spec.get("max") or _nice(max(v for _, v in bars)))
    lw = max(_width(a, 13) for a, _ in bars) + 24
    pw, row, x0, y0 = 460.0, 34.0, lw + 16, 58.0
    h = y0 + row * len(bars) + 46
    w = x0 + pw + 70
    out = [_text(16, 28, spec["title"], size=15, weight=600)]
    ticks = _ticks(top)
    for i in range(ticks + 1):
        x = x0 + pw * i / ticks
        out.append(f'<line class="grid" x1="{x:.1f}" y1="{y0 - 6}" x2="{x:.1f}" y2="{y0 + row * len(bars)}" '
                   'stroke-width="1"/>')
        out.append(_text(x, y0 + row * len(bars) + 18, fmt.format(top * i / ticks), "ink3", 11, "middle"))
    out.append(_text(x0 + pw / 2, h - 10, spec.get("unit", ""), "ink3", 12, "middle"))
    for i, (lab, v) in enumerate(bars):
        y = y0 + row * i
        bw = max(pw * v / top, 0)
        out.append(_text(x0 - 10, y + row / 2 + 4, lab, "ink2", 13, "end"))
        if bw > 0:
            out.append(f'<path class="mark" d="M{x0:.1f},{y + 7:.1f} h{max(bw - 4, 0):.1f} '
                       f'a4,4 0 0 1 4,4 v{row - 22:.1f} a4,4 0 0 1 -4,4 h{-max(bw - 4, 0):.1f} z"/>')
        out.append(_text(x0 + bw + 6, y + row / 2 + 4, fmt.format(v), "ink", 12, weight=600))
    out.append(f'<line class="axis" x1="{x0}" y1="{y0 - 6}" x2="{x0}" y2="{y0 + row * len(bars)}" stroke-width="1"/>')
    return _svg(w, h, out, spec["title"])


def quadrant(spec: dict[str, Any]) -> str:
    """A two-by-two plane with named quadrants and labelled points.

    Args:
        spec: The chart file's content.

    Returns:
        The SVG document.
    """
    s, x0, y0 = 520.0, 40.0, 52.0
    w, h = x0 + s + 40, y0 + s + 56
    q = spec.get("quadrants", ["", "", "", ""])
    out = [_text(16, 28, spec["title"], size=15, weight=600)]
    half = s / 2
    for i, (qx, qy) in enumerate([(half, 0), (0, 0), (0, half), (half, half)]):
        cls = "wash" if i in (0, 2) else "wash2"
        out.append(f'<rect class="{cls}" x="{x0 + qx + 1:.1f}" y="{y0 + qy + 1:.1f}" width="{half - 2:.1f}" '
                   f'height="{half - 2:.1f}" rx="6"/>')
        ty = y0 + qy + 24 if qy == 0 else y0 + s - 14  # names sit at the outer edge, away from the midline
        out.append(_text(x0 + qx + half / 2, ty, q[i] if i < len(q) else "", "ink3", 12, "middle", 600))
    lo_x, hi_x = spec["x"]
    lo_y, hi_y = spec["y"]
    out.append(_text(x0, y0 + s + 20, lo_x, "ink3", 12))
    out.append(_text(x0 + s, y0 + s + 20, hi_x + "  →", "ink3", 12, "end"))
    out.append(f'<g transform="translate({x0 - 14:.1f},{y0 + s:.1f}) rotate(-90)">'
               + _text(0, 0, lo_y, "ink3", 12) + _text(s, 0, hi_y + "  →", "ink3", 12, "end") + "</g>")
    for lab, px, py in spec.get("points", []):
        cx, cy = x0 + float(px) * s, y0 + (1 - float(py)) * s
        out.append(f'<circle class="mark ring" cx="{cx:.1f}" cy="{cy:.1f}" r="6" stroke-width="2"/>')
        right = float(px) < 0.72
        out.append(_text(cx + (11 if right else -11), cy + 4, lab, "ink", 12.5, "start" if right else "end", 600))
    return _svg(w, h, out, spec["title"])


def schedule(spec: dict[str, Any]) -> str:
    """A schedule of tasks in sections on a day axis (what Mermaid calls a Gantt chart).

    Args:
        spec: The chart file's content.

    Returns:
        The SVG document.

    Raises:
        ValueError: When a task refers to an unknown task.
    """
    start = dt.date.fromisoformat(str(spec["start"]))
    ends: dict[str, dt.date] = {}
    rows: list[tuple[str, str, dt.date, dt.date]] = []
    for sec in spec["sections"]:
        for t in sec["tasks"]:
            if "after" in t:
                if t["after"] not in ends:
                    raise ValueError(f"task {t.get('id')} comes after unknown task {t['after']}")
                s0 = ends[t["after"]]
            else:
                s0 = dt.date.fromisoformat(str(t.get("start", start)))
            e0 = s0 + dt.timedelta(days=int(t["days"]))
            ends[str(t["id"])] = e0
            rows.append((sec["name"], t["name"], s0, e0))
    first, last = min(r[2] for r in rows), max(r[3] for r in rows)
    span = max((last - first).days, 1)
    lw = max(_width(r[1], 12.5) for r in rows) + 28
    pw, row, sec_h = 560.0, 26.0, 26.0
    x0, y0 = lw + 16, 74.0
    n_sec = len(spec["sections"])
    h = y0 + row * len(rows) + sec_h * n_sec + 24
    w = x0 + pw + 36
    out = [_text(16, 28, spec["title"], size=15, weight=600)]
    day = pw / span
    week = first
    while week <= last:
        x = x0 + (week - first).days * day
        out.append(f'<line class="grid" x1="{x:.1f}" y1="{y0 - 18}" x2="{x:.1f}" y2="{h - 20}" stroke-width="1"/>')
        out.append(_text(x + 3, y0 - 24, week.strftime("%d %b"), "ink3", 11))
        week += dt.timedelta(days=7)
    y = y0
    cur = None
    for sec, name, s0, e0 in rows:
        if sec != cur:
            cur = sec
            out.append(_text(16, y + 17, sec, "ink", 12.5, weight=600))
            y += sec_h
        bx, bw = x0 + (s0 - first).days * day, (e0 - s0).days * day
        out.append(_text(x0 - 10, y + row / 2 + 4, name, "ink2", 12.5, "end"))
        out.append(f'<rect class="mark" x="{bx + 1:.1f}" y="{y + 6:.1f}" width="{max(bw - 2, 2):.1f}" '
                   f'height="{row - 12:.1f}" rx="4"/>')
        out.append(_text(bx + bw + 5, y + row / 2 + 4, f"{(e0 - s0).days} d", "ink3", 11))
        y += row
    return _svg(w, h, out, spec["title"])


KINDS = {"bar": bar, "quadrant": quadrant, "schedule": schedule}


def render(path: Path) -> str:
    """Draws one chart file.

    Args:
        path: A ``.chart.yaml`` file.

    Returns:
        The SVG document.

    Raises:
        ValueError: On an unknown chart kind.
    """
    spec = yaml.safe_load(path.read_text(encoding="utf-8"))
    kind = spec.get("kind")
    if kind not in KINDS:
        raise ValueError(f"{path}: unknown chart kind {kind!r} (one of {', '.join(KINDS)})")
    return KINDS[kind](spec)
