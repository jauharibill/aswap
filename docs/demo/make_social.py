#!/usr/bin/env python3
"""Draw docs/social-preview.png (1280x640), the image GitHub shows when the
repository link is shared. Upload it in Settings → General → Social preview.

    python3 docs/demo/make_social.py    # needs Pillow and macOS system fonts
"""
from pathlib import Path

from PIL import Image, ImageDraw, ImageFont

W, H = 1280, 640
BG, PANEL, FG, DIM = "#18181b", "#27272a", "#f4f4f5", "#a1a1aa"
YELLOW, RED, GREEN, ACCENT = "#facc15", "#f87171", "#4ade80", "#e3a57c"
SANS = "/System/Library/Fonts/SFNS.ttf"
MONO = "/System/Library/Fonts/SFNSMono.ttf"


def font(path: str, size: int, bold: bool = False) -> ImageFont.FreeTypeFont:
    f = ImageFont.truetype(path, size)
    if bold:
        try:
            f.set_variation_by_name("Bold")
        except (OSError, ValueError):
            pass
    return f


def main() -> None:
    img = Image.new("RGB", (W, H), BG)
    d = ImageDraw.Draw(img)

    d.text((80, 70), "aswap", font=font(SANS, 96, bold=True), fill=FG)
    d.text((80, 190), "Auto-switch Claude Code accounts", font=font(SANS, 44, bold=True), fill=ACCENT)
    d.text((80, 245), "when you hit the 5-hour or weekly usage limit", font=font(SANS, 34), fill=DIM)

    # A small terminal with what aswap prints.
    x, y, w, h = 80, 330, 1120, 220
    d.rounded_rectangle((x, y, x + w, y + h), radius=16, fill=PANEL)
    for i, c in enumerate(("#f87171", "#facc15", "#4ade80")):
        d.ellipse((x + 20 + i * 26, y + 18, x + 36 + i * 26, y + 34), fill=c)
    mono = font(MONO, 26)
    lines = [
        (RED, "You've hit your 5-hour limit · resets 2:10pm"),
        (YELLOW, "[aswap] main: hit its 5-hour limit, resets Sat 14:10"),
        (YELLOW, "[aswap] continuing session 7f3c9a1e… on work…"),
        (GREEN, "● same session, next account. Keep working."),
    ]
    for i, (c, t) in enumerate(lines):
        d.text((x + 28, y + 52 + i * 40), t, font=mono, fill=c)

    d.text((80, 580), "brew install jauharibill/tap/aswap", font=font(MONO, 24), fill=FG)
    d.text((W - 80, 580), "github.com/jauharibill/aswap", font=font(SANS, 24), fill=DIM, anchor="ra")

    out = Path(__file__).resolve().parent.parent / "social-preview.png"
    img.save(out, optimize=True)
    print(f"wrote {out} ({out.stat().st_size} bytes)")


if __name__ == "__main__":
    main()
