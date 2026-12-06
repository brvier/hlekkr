#!/usr/bin/env python3
"""Draws the app icon (D48): docs/img/icone.svg, docs/img/logo.svg and the three
layers of the Android adaptive icon, from one geometry, so that they stay identical.

Run from the repository root: `make icon`. The runes spell the project name, read
from core/brand (the only place it is written), with the app's table (ui/Theme.kt).

Units: dp of the adaptive icon (108 dp), origin at its center. Launchers show the
central 72 dp; the stone (radius 33) fits the 66 dp safe zone, so no mask cuts it."""
import os
import re
import unicodedata

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
DRAWABLE = os.path.join(ROOT, "android/app/src/main/res/drawable")
IMG = os.path.join(ROOT, "docs/img")

# Gruvbox, as the author's site.
TILE, STONE, LINE, RUNE = "#282828", "#1D2021", "#504945", "#7C6F64"
YELLOW, YELLOW2, ORANGE, ORANGE2 = "#FABD2F", "#D79921", "#FE8019", "#D65D0E"

R_OUT, R_IN = 33.0, 25.0          # the stone's two circles
RING_W = 0.9                      # their stroke
R_MID = (R_OUT + R_IN) / 2
RUNE_H, RUNE_W, RUNE_S = 4.4, 2.6, 0.85
GLOW_R = 21.0
LINK_R = 22.5                     # radius the links fit in
LINK_SCALE = LINK_R / 282.0       # the logo's links span +-282 units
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

# The logo's two interlocked chain links (logo.svg): ellipses 150x90 whose
# centers are 220 apart, stroke 44; each stops where the other passes over it.
LINK_A = "M-57.3 84.3A150 90 0 1 1 36.3 19.8"
LINK_B = "M57.3 -84.3A150 90 0 1 1 -36.3 -19.8"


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


def f(x):
    return ("%.2f" % x).rstrip("0").rstrip(".")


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


LINK_GRADIENTS = f'''    <linearGradient id="a" gradientUnits="userSpaceOnUse" x1="-282" y1="0" x2="94" y2="0"><stop offset="0" stop-color="{YELLOW}"/><stop offset="1" stop-color="{YELLOW2}"/></linearGradient>
    <linearGradient id="b" gradientUnits="userSpaceOnUse" x1="-94" y1="0" x2="282" y2="0"><stop offset="0" stop-color="{ORANGE}"/><stop offset="1" stop-color="{ORANGE2}"/></linearGradient>'''


def svg_links(scale):
    return f'''  <g transform="translate(256 256) rotate(-45) scale({"%.4f" % scale})" fill="none" stroke-width="44" stroke-linecap="round">
    <path stroke="url(#a)" d="{LINK_A}"/>
    <path stroke="url(#b)" d="{LINK_B}"/>
  </g>
'''


def svg_tile():
    k = 512 / 72.0  # the 72 dp a launcher shows fill the 512 tile
    ring = "".join('<path transform="rotate(%s 256 256)" d="%s"/>' % (f(a), d) for a, d in rune_ring(256, 256, k))
    return f'''<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512">
  <!-- The app icon (D48), drawn by icon.py with the Android layers: the logo's two chain
       links on the rune stone of the author's site, the name in runes between its two
       circles, an orange glow. Gruvbox colors. -->
  <defs>
{LINK_GRADIENTS}
    <radialGradient id="glow" cx="256" cy="256" r="{f(k * GLOW_R)}" gradientUnits="userSpaceOnUse"><stop offset="0" stop-color="{ORANGE}" stop-opacity="0.30"/><stop offset="1" stop-color="{ORANGE}" stop-opacity="0"/></radialGradient>
    <clipPath id="tile"><rect width="512" height="512" rx="112"/></clipPath>
  </defs>
  <g clip-path="url(#tile)">
    <rect width="512" height="512" fill="{TILE}"/>
    <circle cx="256" cy="256" r="{f(k * R_OUT)}" fill="{STONE}" stroke="{LINE}" stroke-width="{f(k * RING_W)}"/>
    <circle cx="256" cy="256" r="{f(k * R_IN)}" fill="none" stroke="{LINE}" stroke-width="{f(k * RING_W)}"/>
    <circle cx="256" cy="256" r="{f(k * GLOW_R)}" fill="url(#glow)"/>
    <g fill="none" stroke="{RUNE}" stroke-width="{f(k * RUNE_S)}" stroke-linecap="round" stroke-linejoin="round">{ring}</g>
  </g>
{svg_links(LINK_SCALE * k)}</svg>
'''


def svg_logo():
    return f'''<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512">
  <!-- Two interlocked chain links (Old Norse "hlekkr": a link of a chain), one per
     device: ellipses 150x90 (semi-axes) whose centers are 220 apart, stroke 44, rotated by
     -45 degrees. Each link stops where the other passes over it. Gruvbox yellow and
     orange (D48); drawn by icon.py. -->
  <defs>
{LINK_GRADIENTS}
  </defs>
{svg_links(0.8369)}</svg>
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
    for d, c in ((LINK_A, colors[0]), (LINK_B, colors[1])):
        if isinstance(c, tuple):
            c1, c2, x1, x2 = c
            out.append(f'''        <path
            android:pathData="{d}"
            android:strokeLineCap="round"
            android:strokeWidth="44">
            <aapt:attr name="android:strokeColor">
                <gradient
                    android:endX="{x2}"
                    android:endY="0"
                    android:startX="{x1}"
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
            android:strokeWidth="44" />
''')
    out.append('    </group>\n')
    return "".join(out)


def vd_foreground():
    return (HEAD % ("The logo's two chain links in Gruvbox yellow and orange, inside the\n"
                    "     stone's inner circle (D48).", AAPT)
            + vd_links([(YELLOW, YELLOW2, -282, 94), (ORANGE, ORANGE2, -94, 282)]) + '</vector>\n')


def vd_monochrome():
    body = "".join(f'    <path android:strokeColor="#FFFFFFFF" android:strokeWidth="{f(RING_W)}"\n'
                   f'        android:pathData="{circle(54, 54, r)}" />\n' for r in (R_OUT, R_IN))
    return (HEAD % ("The icon in one color, for themed icons (Android 13 and later): the\n"
                    "     links and the stone's two circles.", "")
            + body + vd_links(["#FFFFFFFF", "#FFFFFFFF"]) + '</vector>\n')


FILES = {
    os.path.join(IMG, "icone.svg"): svg_tile,
    os.path.join(IMG, "logo.svg"): svg_logo,
    os.path.join(DRAWABLE, "ic_launcher_background.xml"): vd_background,
    os.path.join(DRAWABLE, "ic_launcher_foreground.xml"): vd_foreground,
    os.path.join(DRAWABLE, "ic_launcher_monochrome.xml"): vd_monochrome,
}

if __name__ == "__main__":
    for path, draw in FILES.items():
        with open(path, "w", encoding="utf-8") as fh:
            fh.write(draw())
        print(os.path.relpath(path, ROOT))
