#!/usr/bin/env python3
"""Capture the terminal screens the landing page and README show, as PNG.

Every screenshot is a real program run in a pseudo terminal: the agents
really answer through `aswap serve` (running, with `aswap set pi` and
`aswap set opencode` applied), and nothing is retyped by hand.

    pip3 install --user pyte          # terminal emulator
    npm install -g playwright         # drives the machine's Chrome
    aswap serve --daemon              # pi and opencode talk to it
    python3 site/capture.py           # all shots, or name some: pi opencode

Writes docs/screenshots/<name>.png. `sh site/build.sh` makes the WebP
copies the site loads.
"""
import html
import os
import pty
import select
import shutil
import subprocess
import sys
import time
from pathlib import Path

import pyte

ROOT = Path(__file__).resolve().parent.parent
OUT = ROOT / "docs" / "screenshots"
BG, FG = "#18181B", "#E9E9EC"  # the page's background and text colour
PALETTE = {
    "black": "#2a2d36", "red": "#f87171", "green": "#4ade80", "brown": "#e3a57c",
    "blue": "#7dd3fc", "magenta": "#c084fc", "cyan": "#5eead4", "white": "#d4d4d8",
    "brightblack": "#8b8b96", "brightred": "#fca5a5", "brightgreen": "#86efac",
    "brightbrown": "#fcd34d", "brightblue": "#bae6fd", "brightmagenta": "#d8b4fe",
    "brightcyan": "#99f6e4", "brightwhite": "#f4f4f5", "default": "",
}
PROMPT = "Do not run any commands. In one short sentence: say hi and name the model you are."
CMD = 'opencode run -m aswap/round-robin "In one short sentence: which model are you?"'


def colour(c):
    """pyte gives names for the 16 colours and hex for 256/true colour."""
    if c in PALETTE:
        return PALETTE[c]
    if len(c) == 6 and all(ch in "0123456789abcdefABCDEF" for ch in c):
        return "#" + c
    return ""


def capture(argv, steps=(), cols=100, rows=30, env=None, cwd=None, settle=2.0, timeout=240):
    """Run argv in a pty of cols x rows, send each (bytes, wait) step,
    and return the screen once output has been quiet for `settle`
    seconds after the last step (or the program exited)."""
    screen = pyte.Screen(cols, rows)
    stream = pyte.ByteStream(screen)
    pid, fd = pty.fork()
    if pid == 0:  # child
        try:
            if cwd:
                os.chdir(cwd)
            e = dict(env or os.environ, TERM="xterm-256color", COLORTERM="truecolor",
                     COLUMNS=str(cols), LINES=str(rows))
            os.execvpe(argv[0], argv, e)
        except Exception:
            os._exit(127)
    import fcntl
    import struct
    import termios
    fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", rows, cols, 0, 0))

    def pump(seconds):
        """Read for `seconds`; return False once the child is gone."""
        end = time.time() + seconds
        while time.time() < end:
            r, _, _ = select.select([fd], [], [], 0.1)
            if fd in r:
                try:
                    data = os.read(fd, 65536)
                except OSError:
                    return False
                if not data:
                    return False
                stream.feed(data)
                # Answer terminal queries some TUIs wait for.
                if b"\x1b[6n" in data:
                    os.write(fd, ("\x1b[%d;%dR" % (screen.cursor.y + 1, screen.cursor.x + 1)).encode())
                if b"\x1b[c" in data or b"\x1b[0c" in data:
                    os.write(fd, b"\x1b[?62;22c")
        return True

    alive = True
    for data, wait in steps:
        alive = pump(wait) and alive
        if not alive:
            break
        if callable(data):
            # Wait until the screen shows something, up to the timeout.
            end = time.time() + timeout
            while alive and not data(screen) and time.time() < end:
                alive = pump(0.5)
            continue
        os.write(fd, data)
    # Settle: stop once nothing changed for `settle` seconds.
    deadline = time.time() + timeout
    last = None
    quiet_since = time.time()
    while alive and time.time() < deadline:
        alive = pump(0.5)
        snap = "\n".join(screen.display)
        if snap != last:
            last, quiet_since = snap, time.time()
        elif time.time() - quiet_since >= settle:
            break
    # Close the pty first: on macOS a dying child blocks until its tty
    # output drains, so waiting before closing hangs.
    os.close(fd)
    try:
        os.kill(pid, 9)
    except ProcessLookupError:
        pass
    try:
        os.waitpid(pid, 0)
    except ChildProcessError:
        pass
    return screen


def shows(text):
    return lambda screen: any(text in line for line in screen.display)


def render(screen):
    """A pyte screen as HTML spans in the terminal's own colours."""
    out_rows = []
    for y in range(screen.lines):
        line = screen.buffer[y]
        spans, run, key = [], "", None
        for x in range(screen.columns):
            cell = line[x]
            k = (cell.fg, cell.bg, cell.bold, cell.italics, cell.underscore, cell.reverse)
            if k != key:
                if run:
                    spans.append((key, run))
                run, key = "", k
            run += cell.data or " "
        if run:
            spans.append((key, run))
        parts = []
        for (fg, bg, bold, italics, underline, reverse), text in spans:
            c, b = colour(fg), colour(bg)
            if reverse:
                c, b = b or BG, c or FG
            style = []
            if c:
                style.append("color:" + c)
            if b:
                style.append("background:" + b)
            if bold:
                style.append("font-weight:600")
            if italics:
                style.append("font-style:italic")
            if underline:
                style.append("text-decoration:underline")
            parts.append('<span style="%s">%s</span>' % (";".join(style), html.escape(text)))
        out_rows.append("".join(parts))
    # Drop trailing empty rows so the picture ends where the output does.
    while out_rows and not screen.display[len(out_rows) - 1].strip():
        out_rows.pop()
    return "\n".join(out_rows)


PAGE = """<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>{title}</title>
<style>
  html, body {{ margin: 0; padding: 0; background: {bg}; }}
  .term {{ display: inline-block; }}
  .bar {{ display: flex; align-items: center; gap: 8px; padding: 11px 16px;
          background: #1c1f27; border-bottom: 1px solid #2a2d36; }}
  .bar i {{ width: 11px; height: 11px; border-radius: 50%; display: block; }}
  .r {{ background: #f87171; }} .y {{ background: #fcd34d; }} .g {{ background: #4ade80; }}
  .bar span {{ margin-left: 8px; color: #8b8b96; font: 500 12px Menlo, monospace; }}
  pre {{ margin: 0; padding: 16px 18px 18px; color: {fg}; background: {bg};
        font: 13px/1.45 Menlo, ui-monospace, monospace; white-space: pre;
        display: inline-block; min-width: calc(100% - 36px); }}
</style></head><body>
<div class="term"><div class="bar"><i class="r"></i><i class="y"></i><i class="g"></i><span>{title}</span></div>
<pre>{body}</pre></div>
</body></html>
"""


def shoot(name, screen, title):
    src = OUT / (name + ".html")
    dst = OUT / (name + ".png")
    src.write_text(PAGE.format(title=html.escape(title), bg=BG, fg=FG, body=render(screen)))
    subprocess.run(["node", str(ROOT / "site" / "shot.js"), str(src), str(dst)], check=True)
    src.unlink()
    print("%s  %s" % (dst.relative_to(ROOT), title))


def main():
    for tool in ("node", "aswap", "pi", "opencode"):
        if shutil.which(tool) is None:
            sys.exit(tool + " is required")
    OUT.mkdir(parents=True, exist_ok=True)
    only = set(sys.argv[1:])
    work = Path.home() / ".aswap-demo"
    shutil.rmtree(work, ignore_errors=True)
    work.mkdir()
    (work / "README.md").write_text("# demo project\n")

    shots = [
        ("pi", "pi with aswap/round-robin", lambda: capture(
            ["pi", "--no-session", "--provider", "aswap", "--model", "round-robin", PROMPT],
            steps=[(shows("(aswap) round-robin"), 2.0)],
            cols=96, rows=30, cwd=str(work), settle=6.0)),
        ("opencode", "opencode run with aswap/round-robin", lambda: capture(
            ["zsh", "-f", "-i"],
            steps=[(b"", 0.8), ((CMD + "\r").encode(), 1.0)],
            cols=96, rows=20, cwd=str(work), env=dict(os.environ, PS1="demo % "), settle=6.0)),
    ]
    for name, title, build in shots:
        if only and name not in only:
            continue
        shoot(name, build(), title)
    shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    main()
