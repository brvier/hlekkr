#!/usr/bin/env python3
"""Draws the app icon (D48, D51): docs/img/icone.svg, docs/img/logo.svg and the three
layers of the Android adaptive icon, from one geometry, so that they stay identical.
The website (D56) takes its stone and its runes from the same geometry:
docs/img/pierre.svg and docs/img/runes.svg. Two pictures need rsvg-convert (librsvg) to be
drawn: the macOS application's icon (D58), the tile inside the margin the icons of a Mac
keep, packaging/macos/app.icns; and the icon of the Android app's page in a store (D59),
the tile as it is, fastlane/metadata/android/en-US/images/icon.png.

Run from the repository root: `make icon`. The runes spell the project name, read
from core/brand (the only place it is written), with the app's table (ui/Theme.kt).

Units: dp of the adaptive icon (108 dp), origin at its center. Launchers show the
central 72 dp; the stone (radius 33) fits the 66 dp safe zone, so no mask cuts it."""
import math
import os
import re
import shutil
import struct
import subprocess
import sys
import unicodedata

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
DRAWABLE = os.path.join(ROOT, "android/app/src/main/res/drawable")
IMG = os.path.join(ROOT, "docs/img")
ICNS = os.path.join(ROOT, "packaging/macos/app.icns")
STORE_ICON = os.path.join(ROOT, "fastlane/metadata/android/en-US/images/icon.png")

# Gruvbox, as the author's site.
TILE, STONE, LINE, RUNE = "#282828", "#1D2021", "#504945", "#7C6F64"
YELLOW, YELLOW2, ORANGE, ORANGE2 = "#FABD2F", "#D79921", "#FE8019", "#D65D0E"
AQUA, AQUA2 = "#8EC07C", "#689D6A"

R_OUT, R_IN = 33.0, 25.0          # the stone's two circles
RING_W = 0.9                      # their stroke
R_MID = (R_OUT + R_IN) / 2
RUNE_H, RUNE_W, RUNE_S = 4.4, 2.6, 0.85
GLOW_R = 21.0
LINK_R = 23.5                     # radius the links fit in
REPEAT = 3                        # the name three times around the stone
SEP = "᛫"

# Latin letters in Elder Futhark, as runes() in ui/Theme.kt.
FUTHARK = dict(zip("abcdefghijklmnopqrstuvwxyz0123456789",
                   "ᚨᛒᚲᛞᛖᚠᚷᚺᛁᛃᚲᛚᛗᚾᛟᛈᚲᚱᛊᛏᚢᚹᚹᛉᛃᛉᛟᛁᛏᚦᚠᚠᛊᛊᛖᚾ"))

# Glyphs as polylines in [-1, 1]^2 (y down). A new name may need more.
GLYPHS = {
    "ᚺ": [[(-1, -1), (-1, 1)], [(1, -1), (1, 1)], [(-1, -0.35), (1, 0.35)]],
    "ᛚ": [[(-0.6, 1), (-0.6, -1), (0.8, -0.3)]],
    "ᛖ": [[(-1, 1), (-1, -1), (0, -0.3), (1, -1), (1, 1)]],
    "ᚲ": [[(0.7, -1), (-0.7, -0.3), (0.7, 0.4)]],
    "ᚱ": [[(-0.8, 1), (-0.8, -1), (0.8, -0.5), (-0.8, 0), (0.8, 1)]],
    SEP: [[(0, -0.04), (0, 0.04)]],
}

def f(x):
    return ("%.2f" % x).rstrip("0").rstrip(".")


# The chain (Old Norse "hlekkr": a link of a chain): links drawn as ellipses
# RX x RY (semi-axes) whose centers are D apart on one axis, stroke W, each
# interrupted where its neighbor passes over it, as in a chain: a link goes
# under the previous one at their upper crossing, under the next at the lower.
LINKS = [(YELLOW, YELLOW2), (ORANGE, ORANGE2), (AQUA, AQUA2)]
RX, RY, D, W = 128.0, 88.0, 180.0, 52.0
CLEAR = 10.0                      # from a link's end to the stroke over it


def _ellipse(cx, t):
    return cx + RX * math.cos(t), RY * math.sin(t)


def _near(cx, p, n=1440):
    """Distance from p to the centerline of the link centered at cx."""
    return min(math.dist(p, _ellipse(cx, 2 * math.pi * k / n)) for k in range(n))


def _chain():
    """(path, x1, x2) per link: its arcs, and the span of its gradient."""
    n = len(LINKS)
    centers = [(i - (n - 1) / 2) * D for i in range(n)]
    steps = 1800
    out = []
    for i, cx in enumerate(centers):
        gap = []
        for k in range(steps):
            x, y = _ellipse(cx, 2 * math.pi * k / steps)
            under = (i > 0 and y < 0 and x < cx and _near(centers[i - 1], (x, y)) < W + CLEAR) or \
                    (i < n - 1 and y > 0 and x > cx and _near(centers[i + 1], (x, y)) < W + CLEAR)
            gap.append(under)
        # The drawn pieces: runs of samples outside the gaps, read around from a gap.
        start = gap.index(True) if any(gap) else 0
        pieces, run = [], None
        for k in range(start, start + steps + 1):
            if not gap[k % steps]:
                run = (run[0], k) if run else (k, k)
            elif run:
                pieces.append(run)
                run = None
        if run:
            pieces.append(run)
        d = []
        for a, b in pieces:
            ta, tb = 2 * math.pi * a / steps, 2 * math.pi * b / steps
            (xa, ya), (xb, yb) = _ellipse(cx, ta), _ellipse(cx, tb)
            if not any(gap):  # a lone link: a whole ellipse, in two halves
                d.append("M%s %sA%s %s 0 1 1 %s %sA%s %s 0 1 1 %s %s" % (
                    f(cx + RX), f(0), f(RX), f(RY), f(cx - RX), f(0), f(RX), f(RY), f(cx + RX), f(0)))
                break
            d.append("M%s %sA%s %s 0 %d 1 %s %s" % (
                f(xa), f(ya), f(RX), f(RY), 1 if tb - ta > math.pi else 0, f(xb), f(yb)))
        out.append(("".join(d), cx - RX - W / 2, cx + RX + W / 2))
    return out


CHAIN = _chain()
# The chain's reach from its center, stroke included (the ends of the end
# links, RX being the longer semi-axis): what must fit.
REACH = (len(LINKS) - 1) / 2 * D + RX + W / 2
LINK_SCALE = LINK_R / REACH


def brand_name():
    src = open(os.path.join(ROOT, "core/brand/brand.go"), encoding="utf-8").read()
    return re.search(r'const Name = "([^"]+)"', src).group(1)


def runes(text):
    plain = "".join(c for c in unicodedata.normalize("NFD", text.lower()) if not unicodedata.combining(c))
    out = ""
    for c in plain:  # other characters become one separator, as in the app
        if c in FUTHARK:
            out += FUTHARK[c]
        elif out and not out.endswith(SEP):
            out += SEP
    out = out.rstrip(SEP)
    missing = sorted(set(out) - set(GLYPHS))
    if missing:
        raise SystemExit("icon.py: no glyph drawn for %s: add it to GLYPHS" % " ".join(missing))
    return out


def rune_ring(cx, cy, k):
    """(angle, path) per rune, drawn upright above the center; k scales dp."""
    text = (runes(brand_name()) + SEP) * REPEAT
    out = []
    for i, ch in enumerate(text):
        d = []
        for line in GLYPHS[ch]:
            pts = [(cx + k * u * RUNE_W / 2, cy - k * R_MID + k * v * RUNE_H / 2) for u, v in line]
            d.append("M" + " L".join("%s,%s" % (f(x), f(y)) for x, y in pts))
        out.append((360.0 * i / len(text), "".join(d)))
    return out


def circle(cx, cy, r):
    return "M%s,%sa%s,%s 0,1 0,%s,0a%s,%s 0,1 0,%s,0" % (
        f(cx - r), f(cy), f(r), f(r), f(2 * r), f(r), f(r), f(-2 * r))


LINK_GRADIENTS = "\n".join(
    f'    <linearGradient id="l{i}" gradientUnits="userSpaceOnUse" x1="{f(x1)}" y1="0" x2="{f(x2)}" y2="0">'
    f'<stop offset="0" stop-color="{c1}"/><stop offset="1" stop-color="{c2}"/></linearGradient>'
    for i, ((c1, c2), (_, x1, x2)) in enumerate(zip(LINKS, CHAIN)))


def svg_links(scale):
    paths = "".join(f'    <path stroke="url(#l{i})" d="{d}"/>\n' for i, (d, _, _) in enumerate(CHAIN))
    return (f'  <g transform="translate(256 256) rotate(-45) scale({"%.4f" % scale})" fill="none" '
            f'stroke-width="{f(W)}" stroke-linecap="round">\n{paths}  </g>\n')


def svg_glow(k):
    return (f'    <radialGradient id="glow" cx="256" cy="256" r="{f(k * GLOW_R)}" gradientUnits="userSpaceOnUse">'
            f'<stop offset="0" stop-color="{ORANGE}" stop-opacity="0.30"/>'
            f'<stop offset="1" stop-color="{ORANGE}" stop-opacity="0"/></radialGradient>\n')


def svg_stone_body(k, indent, ring_class=""):
    """The stone in a 512 box: its two circles, the glow and the rune ring."""
    ring = "".join('<path transform="rotate(%s 256 256)" d="%s"/>' % (f(a), d) for a, d in rune_ring(256, 256, k))
    cls = f' class="{ring_class}"' if ring_class else ""
    return (f'{indent}<circle cx="256" cy="256" r="{f(k * R_OUT)}" fill="{STONE}" stroke="{LINE}" stroke-width="{f(k * RING_W)}"/>\n'
            f'{indent}<circle cx="256" cy="256" r="{f(k * R_IN)}" fill="none" stroke="{LINE}" stroke-width="{f(k * RING_W)}"/>\n'
            f'{indent}<circle cx="256" cy="256" r="{f(k * GLOW_R)}" fill="url(#glow)"/>\n'
            f'{indent}<g{cls} fill="none" stroke="{RUNE}" stroke-width="{f(k * RUNE_S)}" stroke-linecap="round" '
            f'stroke-linejoin="round">{ring}</g>\n')


def svg_tile():
    k = 512 / 72.0  # the 72 dp a launcher shows fill the 512 tile
    return f'''<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512">
  <!-- The app icon (D48, D51), drawn by icon.py with the Android layers: the logo's
       chain on the rune stone of the author's site, the name in runes between its two
       circles, an orange glow. Gruvbox colors. -->
  <defs>
{LINK_GRADIENTS}
{svg_glow(k)}    <clipPath id="tile"><rect width="512" height="512" rx="112"/></clipPath>
  </defs>
  <g clip-path="url(#tile)">
    <rect width="512" height="512" fill="{TILE}"/>
{svg_stone_body(k, "    ")}  </g>
{svg_links(LINK_SCALE * k)}</svg>
'''


def svg_stone():
    k = 512 / 72.0  # the same scale as the tile: the stone fills the box
    return f'''<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512">
  <!-- The icon's stone without its tile, for the website (D56): the name in runes
       between two circles, in a group of its own (class "ring") that a page can turn,
       the orange glow and the logo's chain. Drawn by icon.py. -->
  <defs>
{LINK_GRADIENTS}
{svg_glow(k)}  </defs>
{svg_stone_body(k, "  ", "ring")}{svg_links(LINK_SCALE * k)}</svg>
'''


def svg_runes():
    """One symbol per letter of the name, as the rune the ring draws for it."""
    name = brand_name()
    runes(name)  # stops on a rune that has no glyph
    m = RUNE_S  # room for the stroke and its round ends
    box = "%s %s %s %s" % (f(-RUNE_W / 2 - m), f(-RUNE_H / 2 - m), f(RUNE_W + 2 * m), f(RUNE_H + 2 * m))
    symbols = []
    for c in dict.fromkeys(name.lower()):
        if c not in FUTHARK:
            continue
        d = "".join("M" + " L".join("%s,%s" % (f(u * RUNE_W / 2), f(v * RUNE_H / 2)) for u, v in line)
                    for line in GLYPHS[FUTHARK[c]])
        symbols.append(f'  <symbol id="rune-{c}" viewBox="{box}"><path fill="none" stroke="currentColor" '
                       f'stroke-width="{f(RUNE_S)}" stroke-linecap="round" stroke-linejoin="round" d="{d}"/></symbol>\n')
    return f'''<svg xmlns="http://www.w3.org/2000/svg">
  <!-- The runes of the name, one symbol per letter (rune-<letter>), in the color of the
       text around them: the website's headings (D56). Drawn by icon.py. -->
{"".join(symbols)}</svg>
'''


def svg_logo():
    return f'''<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512">
  <!-- Three interlocked chain links (Old Norse "hlekkr": a link of a chain), rotated by
     -45 degrees, each interrupted where its neighbor passes over it. Gruvbox yellow,
     orange and aqua (D51); drawn by icon.py. -->
  <defs>
{LINK_GRADIENTS}
  </defs>
{svg_links(240 / REACH)}</svg>
'''


HEAD = '''<?xml version="1.0" encoding="utf-8"?>
<!-- %s
     Drawn by docs/img/icon.py (make icon): do not edit by hand. -->
<vector xmlns:android="http://schemas.android.com/apk/res/android"%s
    android:width="108dp"
    android:height="108dp"
    android:viewportWidth="108"
    android:viewportHeight="108">
'''
AAPT = '\n    xmlns:aapt="http://schemas.android.com/aapt"'


def vd_background():
    out = [HEAD % ("The icon's stone (D48): a dark tile, two circles with the name in runes\n"
                   "     between them, and an orange glow.", AAPT)]
    out.append(f'    <path android:fillColor="{TILE}" android:pathData="M0,0h108v108h-108z" />\n')
    out.append(f'    <path android:fillColor="{STONE}" android:strokeColor="{LINE}" android:strokeWidth="{f(RING_W)}"\n'
               f'        android:pathData="{circle(54, 54, R_OUT)}" />\n')
    out.append(f'    <path android:strokeColor="{LINE}" android:strokeWidth="{f(RING_W)}"\n'
               f'        android:pathData="{circle(54, 54, R_IN)}" />\n')
    out.append(f'''    <path android:pathData="{circle(54, 54, GLOW_R)}">
        <aapt:attr name="android:fillColor">
            <gradient
                android:centerX="54"
                android:centerY="54"
                android:gradientRadius="{f(GLOW_R)}"
                android:type="radial">
                <item android:color="#4D{ORANGE[1:]}" android:offset="0" />
                <item android:color="#00{ORANGE[1:]}" android:offset="1" />
            </gradient>
        </aapt:attr>
    </path>
''')
    for a, d in rune_ring(54, 54, 1.0):
        out.append(f'    <group android:pivotX="54" android:pivotY="54" android:rotation="{f(a)}">\n'
                   f'        <path android:strokeColor="{RUNE}" android:strokeWidth="{f(RUNE_S)}"\n'
                   f'            android:strokeLineCap="round" android:strokeLineJoin="round"\n'
                   f'            android:pathData="{d}" />\n    </group>\n')
    out.append('</vector>\n')
    return "".join(out)


def vd_links(colors):
    out = [f'''    <group
        android:rotation="-45"
        android:scaleX="{"%.4f" % LINK_SCALE}"
        android:scaleY="{"%.4f" % LINK_SCALE}"
        android:translateX="54"
        android:translateY="54">
''']
    for (d, x1, x2), c in zip(CHAIN, colors):
        if isinstance(c, tuple):
            c1, c2 = c
            out.append(f'''        <path
            android:pathData="{d}"
            android:strokeLineCap="round"
            android:strokeWidth="{f(W)}">
            <aapt:attr name="android:strokeColor">
                <gradient
                    android:endX="{f(x2)}"
                    android:endY="0"
                    android:startX="{f(x1)}"
                    android:startY="0"
                    android:type="linear">
                    <item android:color="#FF{c1[1:]}" android:offset="0" />
                    <item android:color="#FF{c2[1:]}" android:offset="1" />
                </gradient>
            </aapt:attr>
        </path>
''')
        else:
            out.append(f'''        <path
            android:pathData="{d}"
            android:strokeColor="{c}"
            android:strokeLineCap="round"
            android:strokeWidth="{f(W)}" />
''')
    out.append('    </group>\n')
    return "".join(out)


def vd_foreground():
    return (HEAD % ("The logo's chain in Gruvbox yellow, orange and aqua, inside the\n"
                    "     stone's inner circle (D48, D51).", AAPT)
            + vd_links(LINKS) + '</vector>\n')


def vd_monochrome():
    body = "".join(f'    <path android:strokeColor="#FFFFFFFF" android:strokeWidth="{f(RING_W)}"\n'
                   f'        android:pathData="{circle(54, 54, r)}" />\n' for r in (R_OUT, R_IN))
    return (HEAD % ("The icon in one color, for themed icons (Android 13 and later): the\n"
                    "     links and the stone's two circles.", "")
            + body + vd_links(["#FFFFFFFF"] * len(LINKS)) + '</vector>\n')


# macOS draws an icon in a 1024 px square of which the tile takes 824: one that fills
# the square looks bigger than its neighbours in the Dock.
MAC_TILE = 824 / 1024.0

# The pictures of an .icns file, all PNG: its type, its side in pixels. "ic11" to "ic14"
# are the ones of a dense screen (16, 32, 128 and 256 points); the system scales the two
# smallest down for the others.
ICNS_PICTURES = (("ic11", 32), ("ic12", 64), ("ic07", 128), ("ic13", 256),
                 ("ic08", 256), ("ic14", 512), ("ic09", 512), ("ic10", 1024))


def svg_tile_macos():
    first, rest = svg_tile().split("\n", 1)
    margin = 512 * (1 - MAC_TILE) / 2
    return (f'{first}\n<g transform="translate({margin:.3f} {margin:.3f}) scale({MAC_TILE:.5f})">\n'
            + rest.replace("</svg>", "</g>\n</svg>"))


def png(svg, side):
    return subprocess.run(["rsvg-convert", "-w", str(side), "-h", str(side)],
                          input=svg.encode(), stdout=subprocess.PIPE, check=True).stdout


def icns(svg):
    """The .icns file of a drawing: a header, then each picture with its type and length."""
    pictures, body = {}, b""
    for kind, side in ICNS_PICTURES:
        if side not in pictures:
            pictures[side] = png(svg, side)
        body += kind.encode() + struct.pack(">I", 8 + len(pictures[side])) + pictures[side]
    return b"icns" + struct.pack(">I", 8 + len(body)) + body


# The pictures that are not text: they need rsvg-convert.
PICTURES = {
    ICNS: lambda: icns(svg_tile_macos()),
    STORE_ICON: lambda: png(svg_tile(), 512),
}


FILES = {
    os.path.join(IMG, "icone.svg"): svg_tile,
    os.path.join(IMG, "logo.svg"): svg_logo,
    os.path.join(IMG, "pierre.svg"): svg_stone,
    os.path.join(IMG, "runes.svg"): svg_runes,
    os.path.join(DRAWABLE, "ic_launcher_background.xml"): vd_background,
    os.path.join(DRAWABLE, "ic_launcher_foreground.xml"): vd_foreground,
    os.path.join(DRAWABLE, "ic_launcher_monochrome.xml"): vd_monochrome,
}

if __name__ == "__main__":
    # An optional directory receives the files instead of the repository (to try a change).
    into = sys.argv[1] if len(sys.argv) > 1 else None
    for path, draw in FILES.items():
        if into:
            path = os.path.join(into, os.path.basename(path))
        with open(path, "w", encoding="utf-8") as fh:
            fh.write(draw())
        print(os.path.relpath(path, ROOT))
    if not shutil.which("rsvg-convert"):
        sys.exit("rsvg-convert (librsvg) is missing, not drawn: "
                 + ", ".join(os.path.relpath(path, ROOT) for path in PICTURES))
    for path, draw in PICTURES.items():
        if into:
            path = os.path.join(into, os.path.basename(path))
        with open(path, "wb") as fh:
            fh.write(draw())
        print(os.path.relpath(path, ROOT))
