#!/usr/bin/env python3
"""Generate docs/demo.svg: an animated terminal showing aswap moving a
Claude Code session to another account when the first one hits its limit.

The aswap lines match what aswap prints. The Claude Code part is a
simplified stand-in, and the accounts and session are made up.

    python3 docs/demo/make_demo.py   # writes docs/demo.svg
"""
from pathlib import Path
from xml.sax.saxutils import escape

LOOP = 22.0          # seconds for one cycle
TYPE = 0.055         # seconds per typed character
W, LINE, FONT = 900, 22, 14
TOP, LEFT = 52, 22

COL = {
    "fg": "#d4d4d8", "dim": "#8b8b96", "green": "#4ade80", "blue": "#7dd3fc",
    "yellow": "#facc15", "red": "#f87171", "accent": "#e3a57c", "cyan": "#5eead4",
}

SESSION = "7f3c9a1e-58b2-4c1d-9e0a-2b6d41f0c3a7"

# Each screen: list of (kind, payload, delay-after-previous). kind:
#   "cmd"  typed shell command   "out"  a line of segments [(text, colour)]
#   "type" typed line inside claude   "gap" empty line
SCREENS = [
    {"until": 12.6, "lines": [
        ("cmd", "aswap status", 0.4),
        ("out", [("PROFILE  ACCOUNT           PLAN  LIMIT  CONFIG DIR", "dim")], 0.35),
        ("out", [("main     me@example.com    max   ", "fg"), ("ok", "green"), ("     ~/.claude", "fg")], 0.05),
        ("out", [("work     me@work.example   max   ", "fg"), ("ok", "green"), ("     ~/.aswap/profiles/work", "fg")], 0.05),
        ("gap", None, 0),
        ("cmd", "aswap run", 0.9),
        ("out", [("claude", "accent"), ("  account main (me@example.com)", "dim")], 0.6),
        ("type", "> refactor the payment retry logic", 0.5),
        ("out", [("● ", "accent"), ("Read src/payment/retry.go", "fg")], 0.7),
        ("out", [("● ", "accent"), ("Update src/payment/retry.go, retry_test.go …", "fg")], 0.9),
        ("out", [("  You've hit your 5-hour limit · resets 2:10pm", "red")], 1.1),
        ("gap", None, 0),
        ("out", [("[aswap] main: hit its 5-hour limit, resets Sat 14:10", "yellow")], 1.5),
        ("out", [(f"[aswap] continuing session {SESSION} on work…", "yellow")], 0.15),
    ]},
    {"until": LOOP - 0.6, "lines": [
        ("out", [("claude", "accent"), ("  account work (me@work.example)", "dim"),
                 ("  · resumed ", "dim"), (SESSION[:8], "blue")], 0.4),
        ("type", "> continue", 0.7),
        ("out", [("● ", "accent"), ("Update src/payment/retry.go, retry_test.go", "fg")], 0.8),
        ("out", [("● ", "accent"), ("Bash go test ./...", "fg")], 0.8),
        ("out", [("  ok  ", "green"), ("example.com/shop/payment  0.41s", "dim")], 0.6),
        ("out", [("● ", "accent"), ("Retries now back off 1s → 2s → 4s, capped at 30s.", "fg")], 0.7),
        ("gap", None, 0),
        ("cmd", "aswap status", 0.8),
        ("out", [("PROFILE  ACCOUNT           PLAN  LIMIT                      CONFIG DIR", "dim")], 0.35),
        ("out", [("main     me@example.com    max   ", "fg"), ("five_hour until Sat 14:10", "red"), ("  ~/.claude", "fg")], 0.05),
        ("out", [("work     me@work.example   max   ", "fg"), ("ok", "green"), ("                         ~/.aswap/profiles/work", "fg")], 0.05),
    ]},
]

keyframes: list[str] = []


def window(start: float, end: float) -> str:
    """Class name of an animation that is visible from start to end (s)."""
    name = f"k{len(keyframes)}"
    a = max(0.0, start / LOOP * 100)
    b = min(100.0, end / LOOP * 100)
    keyframes.append(
        f"@keyframes {name}{{0%,{a:.3f}%{{visibility:hidden}}"
        f"{a + 0.001:.3f}%,{b:.3f}%{{visibility:visible}}"
        f"{b + 0.001:.3f}%,100%{{visibility:hidden}}}}"
        f".{name}{{visibility:hidden;animation:{name} {LOOP}s step-end infinite}}"
    )
    return name


def build() -> str:
    body: list[str] = []
    t = 0.3
    for screen in SCREENS:
        y = TOP
        end = screen["until"]
        for kind, payload, delay in screen["lines"]:
            t += delay
            if kind == "gap":
                y += LINE
                continue
            if kind in ("cmd", "type"):
                prefix = [("~/work/shop ", "blue"), ("$ ", "green")] if kind == "cmd" else []
                text = payload
                parts = []
                if prefix:
                    cls = window(t, end)
                    parts += [f'<tspan class="{cls}" fill="{COL[c]}">{escape(s)}</tspan>' for s, c in prefix]
                colour = COL["fg"] if kind == "cmd" else COL["cyan"]
                for ch in text:
                    t += TYPE
                    cls = window(t, end)
                    parts.append(f'<tspan class="{cls}" fill="{colour}">{escape(ch)}</tspan>')
                body.append(f'<text x="{LEFT}" y="{y}" xml:space="preserve">{"".join(parts)}</text>')
                t += 0.25  # the Enter key
            else:
                cls = window(t, end)
                segs = "".join(f'<tspan fill="{COL[c]}">{escape(s)}</tspan>' for s, c in payload)
                body.append(f'<text class="{cls}" x="{LEFT}" y="{y}" xml:space="preserve">{segs}</text>')
            y += LINE
        t = end + 0.3
    lines = max(len(s["lines"]) for s in SCREENS)
    h = TOP + lines * LINE + 10
    return f"""<svg xmlns="http://www.w3.org/2000/svg" width="{W}" height="{h}" viewBox="0 0 {W} {h}" role="img" aria-label="aswap demo: a Claude Code session hits the 5-hour limit on account main and continues on account work">
<title>aswap demo (simulated accounts and session)</title>
<style>
text{{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,"Liberation Mono",monospace;font-size:{FONT}px;fill:{COL['fg']}}}
{''.join(keyframes)}
</style>
<rect width="{W}" height="{h}" rx="10" fill="#18181b"/>
<rect width="{W}" height="30" rx="10" fill="#27272a"/>
<rect y="20" width="{W}" height="10" fill="#27272a"/>
<circle cx="20" cy="15" r="6" fill="#f87171"/><circle cx="40" cy="15" r="6" fill="#facc15"/><circle cx="60" cy="15" r="6" fill="#4ade80"/>
<text x="{W // 2}" y="20" text-anchor="middle" style="font-size:12px;fill:{COL['dim']}">aswap — demo</text>
{chr(10).join(body)}
</svg>
"""


if __name__ == "__main__":
    out = Path(__file__).resolve().parent.parent / "demo.svg"
    out.write_text(build(), encoding="utf-8")
    print(f"wrote {out} ({out.stat().st_size} bytes)")
