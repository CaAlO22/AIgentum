#!/usr/bin/env python3
"""Generate AIgentum Terminal icon assets (Adobe-style silver Ag badge).

Outputs (under terminal/assets/icon/):
  - aigentum.svg          Vector icon with glyph outlines (no font dependency)
  - aigentum.ico          Multi-size Windows icon (16..256)
  - aigentum-512.png      High-resolution preview PNG
  - icon.go               Go embed wrapper for install/package use

Also writes WezTerm carrier icon copies:
  - wezterm/assets/windows/terminal.ico   Embedded exe icon (build.rs IDI_ICON)
  - wezterm/assets/icon/terminal.png      Runtime window icon (ICON_DATA)

Glyph outlines come from Roboto Bold (wezterm/assets/fonts/Roboto-Bold.ttf),
licensed under Apache License 2.0.
"""

import io
import struct
from pathlib import Path

import numpy as np
from fontTools.pens.boundsPen import BoundsPen
from fontTools.pens.svgPathPen import SVGPathPen
from fontTools.pens.transformPen import TransformPen
from fontTools.ttLib import TTFont
from PIL import Image, ImageDraw, ImageFont

REPO_ROOT = Path(__file__).resolve().parents[2]
OUT_DIR = REPO_ROOT / "terminal" / "assets" / "icon"
FONT_PATH = REPO_ROOT / "wezterm" / "assets" / "fonts" / "Roboto-Bold.ttf"

M = 1024
OUTER_R = 224
INSET = 46
INNER_R = OUTER_R - INSET
TARGET_INK_W = 576.0
TRACKING_EM = -0.016
CENTER_Y = M / 2 - 8.0

BORDER_STOPS = [
    (0.00, (251, 252, 254)),
    (0.25, (231, 235, 240)),
    (0.50, (207, 214, 224)),
    (0.78, (180, 190, 204)),
    (1.00, (214, 221, 231)),
]
BG_STOPS = [
    (0.00, (33, 40, 51)),
    (0.45, (23, 29, 38)),
    (1.00, (15, 20, 27)),
]
TEXT_STOPS = [
    (0.00, (255, 255, 255)),
    (0.28, (248, 250, 252)),
    (0.58, (220, 226, 235)),
    (0.84, (194, 203, 216)),
    (1.00, (230, 236, 243)),
]

ICO_SIZES = [16, 20, 24, 32, 40, 48, 64, 96, 128, 256]


def hex_rgb(c):
    return "#{:02X}{:02X}{:02X}".format(*c)


def svg_linear_gradient(gid, stops):
    lines = [f'<linearGradient id="{gid}" x1="0" y1="0" x2="0" y2="1">']
    for pos, col in stops:
        lines.append(f'  <stop offset="{pos * 100:.0f}%" stop-color="{hex_rgb(col)}"/>')
    lines.append("</linearGradient>")
    return "\n".join(lines)


def vgrad(w, h, stops):
    ys = np.linspace(0.0, 1.0, h)
    row = np.zeros((h, 3), dtype=np.float32)
    for y, t in enumerate(ys):
        col = stops[-1][1]
        for i in range(len(stops) - 1):
            p0, c0 = stops[i]
            p1, c1 = stops[i + 1]
            if p0 <= t <= p1:
                u = 0.0 if p1 == p0 else (t - p0) / (p1 - p0)
                col = tuple(c0[j] + (c1[j] - c0[j]) * u for j in range(3))
                break
        row[y] = col
    arr = np.repeat(row[:, None, :], w, axis=1).astype(np.uint8)
    alpha = np.full((h, w, 1), 255, dtype=np.uint8)
    return Image.fromarray(np.concatenate([arr, alpha], axis=2), "RGBA")


def rounded_mask(w, h, box, radius):
    m = Image.new("L", (w, h), 0)
    ImageDraw.Draw(m).rounded_rectangle(box, radius=radius, fill=255)
    return m


def load_layout():
    tt = TTFont(str(FONT_PATH))
    upem = tt["head"].unitsPerEm
    cmap = tt.getBestCmap()
    gA = cmap[ord("A")]
    gg = cmap[ord("g")]
    gs = tt.getGlyphSet()

    adv_a = tt["hmtx"][gA][0]
    meas = ImageFont.truetype(str(FONT_PATH), 1000)
    kern_ag = (meas.getlength("Ag") - meas.getlength("A") - meas.getlength("g")) * (upem / 1000.0)
    pen_g_units = adv_a + kern_ag + TRACKING_EM * upem

    def glyph_bounds(gname, dx=0.0):
        bp = BoundsPen(gs)
        gs[gname].draw(TransformPen(bp, (1, 0, 0, 1, dx, 0)))
        return bp.bounds

    ax0, ay0, ax1, ay1 = glyph_bounds(gA)
    gx0, gy0, gx1, gy1 = glyph_bounds(gg, pen_g_units)
    ix0, ix1 = min(ax0, gx0), max(ax1, gx1)
    iy0, iy1 = min(ay0, gy0), max(ay1, gy1)

    scale = TARGET_INK_W / (ix1 - ix0)
    w_px = (ix1 - ix0) * scale
    h_px = (iy1 - iy0) * scale
    left_px = M / 2 - w_px / 2 - ix0 * scale
    top_px = CENTER_Y - h_px / 2
    origin_x = left_px - ax0 * scale
    baseline_y = top_px + ay1 * scale

    commands = []
    for gname, dx in ((gA, 0.0), (gg, pen_g_units)):
        sp = SVGPathPen(gs)
        gs[gname].draw(TransformPen(sp, (1, 0, 0, 1, dx, 0)))
        commands.append(sp.getCommands())
    d_attr = " ".join(c for c in commands if c)
    transform = f"translate({origin_x:.4f} {baseline_y:.4f}) scale({scale:.6f} {-scale:.6f})"

    return {
        "upem": upem,
        "scale": scale,
        "origin_x": origin_x,
        "baseline_y": baseline_y,
        "pen_g_units": pen_g_units,
        "iy1": iy1,
        "iy0": iy0,
        "top_screen": baseline_y - iy1 * scale,
        "bot_screen": baseline_y - iy0 * scale,
        "d": d_attr,
        "transform": transform,
    }


def render(size, layout, supersample):
    s = size * supersample
    k = s / M
    inner_inset = INSET
    if size < 24:
        inner_inset = 58
    elif size < 48:
        inner_inset = 52

    img = Image.new("RGBA", (s, s), (0, 0, 0, 0))
    outer_mask = rounded_mask(s, s, (0, 0, s - 1, s - 1), OUTER_R * k)
    img.paste(vgrad(s, s, BORDER_STOPS), (0, 0), outer_mask)

    inner_mask = rounded_mask(
        s,
        s,
        (inner_inset * k, inner_inset * k, s - 1 - inner_inset * k, s - 1 - inner_inset * k),
        (OUTER_R - inner_inset) * k,
    )
    img.paste(vgrad(s, s, BG_STOPS), (0, 0), inner_mask)

    fs = max(8, int(round(layout["scale"] * layout["upem"] * k)))
    font = ImageFont.truetype(str(FONT_PATH), fs)
    ox = layout["origin_x"] * k
    by = layout["baseline_y"] * k
    pen_g_px = layout["pen_g_units"] * layout["scale"] * k
    tm = Image.new("L", (s, s), 0)
    td = ImageDraw.Draw(tm)
    td.text((ox, by), "A", font=font, fill=255, anchor="ls")
    td.text((ox + pen_g_px, by), "g", font=font, fill=255, anchor="ls")

    y0 = int(round(layout["top_screen"] * k))
    y1 = int(round(layout["bot_screen"] * k))
    grad_full = vgrad(s, max(1, y1 - y0), TEXT_STOPS)
    layer = Image.new("RGBA", (s, s), (0, 0, 0, 0))
    layer.paste(grad_full, (0, y0), tm.crop((0, y0, s, y1)))
    out = Image.alpha_composite(img, layer)
    return out.resize((size, size), Image.LANCZOS) if supersample != 1 else out


def png_bytes(img):
    buf = io.BytesIO()
    img.save(buf, format="PNG")
    return buf.getvalue()


def build_ico(frames):
    header_size = 6 + 16 * len(frames)
    offset = header_size
    entries = []
    blobs = []
    for size in ICO_SIZES:
        png = png_bytes(frames[size])
        wh = 0 if size >= 256 else size
        entries.append(struct.pack("<BBBBHHII", wh, wh, 0, 0, 1, 32, len(png), offset))
        blobs.append(png)
        offset += len(png)
    return struct.pack("<HHH", 0, 1, len(frames)) + b"".join(entries) + b"".join(blobs)



def update_pe_icons(exe_path: Path):
    """Update RT_GROUP_ICON 257 (WezTerm IDI_ICON 0x101) inside a built exe on Windows."""
    import ctypes
    import sys
    from ctypes import wintypes as wt

    if sys.platform != "win32" or not exe_path.exists():
        return

    ico = (OUT_DIR / "aigentum.ico").read_bytes()
    count = struct.unpack_from("<H", ico, 4)[0]
    imgs = []
    for i in range(count):
        w, h, cc, res, planes, bpp, sz, off = struct.unpack_from("<BBBBHHII", ico, 6 + 16 * i)
        imgs.append((w, h, cc, res, planes, bpp, ico[off : off + sz]))

    k32 = ctypes.WinDLL("kernel32", use_last_error=True)
    vp = ctypes.c_void_p
    k32.LoadLibraryExW.argtypes = [wt.LPCWSTR, wt.HANDLE, wt.DWORD]
    k32.LoadLibraryExW.restype = wt.HMODULE
    k32.FreeLibrary.argtypes = [wt.HMODULE]
    k32.FindResourceW.argtypes = [wt.HMODULE, vp, vp]
    k32.FindResourceW.restype = wt.HANDLE
    k32.SizeofResource.argtypes = [wt.HMODULE, wt.HANDLE]
    k32.SizeofResource.restype = wt.DWORD
    k32.LockResource.argtypes = [wt.HGLOBAL]
    k32.LockResource.restype = vp
    k32.BeginUpdateResourceW.argtypes = [wt.LPCWSTR, wt.BOOL]
    k32.BeginUpdateResourceW.restype = wt.HANDLE
    k32.UpdateResourceW.argtypes = [wt.HANDLE, vp, vp, wt.WORD, vp, wt.DWORD]
    k32.UpdateResourceW.restype = wt.BOOL
    k32.EndUpdateResourceW.argtypes = [wt.HANDLE, wt.BOOL]
    k32.EndUpdateResourceW.restype = wt.BOOL

    def res_id(v):
        return ctypes.cast(v, vp)

    hmod = k32.LoadLibraryExW(str(exe_path), None, 0x20)
    if not hmod:
        raise OSError(f"LoadLibraryEx failed for {exe_path}")
    lang = 1033
    try:
        grp = k32.FindResourceW(hmod, res_id(257), res_id(14))
        if not grp:
            raise RuntimeError("group icon 257 not found in target exe")
        sz = k32.SizeofResource(hmod, grp)
        ptr = k32.LockResource(grp)
        if not ptr or sz < 6:
            raise RuntimeError(f"invalid group icon resource ptr={ptr} size={sz}")
        raw = ctypes.string_at(ptr, sz)
        _r, _t, old_n = struct.unpack_from("<HHH", raw, 0)
        if old_n == 0:
            raise RuntimeError("empty existing group icon")
    finally:
        k32.FreeLibrary(hmod)

    icon_ids = list(range(1, len(imgs) + 1))
    grp_dir = [struct.pack("<HHH", 0, 1, len(imgs))]
    hupd = k32.BeginUpdateResourceW(str(exe_path), False)
    if not hupd:
        raise OSError(f"BeginUpdateResource failed for {exe_path} (err={ctypes.get_last_error()})")
    ok = False
    try:
        for nid, (w, h, cc, res, planes, bpp, data) in zip(icon_ids, imgs):
            buf = ctypes.create_string_buffer(data, len(data))
            if not k32.UpdateResourceW(hupd, res_id(3), res_id(nid), lang, buf, len(data)):
                raise OSError(f"UpdateResource RT_ICON {nid} failed: {ctypes.get_last_error()}")
            grp_dir.append(struct.pack("<BBBBHHIH", w, h, cc, res, planes, bpp, len(data), nid))
        gbytes = b"".join(grp_dir)
        gbuf = ctypes.create_string_buffer(gbytes, len(gbytes))
        if not k32.UpdateResourceW(hupd, res_id(14), res_id(257), lang, gbuf, len(gbytes)):
            raise OSError(f"UpdateResource RT_GROUP_ICON failed: {ctypes.get_last_error()}")
        ok = True
    finally:
        if not k32.EndUpdateResourceW(hupd, not ok):
            if ok:
                raise OSError(f"EndUpdateResource commit failed: {ctypes.get_last_error()}")
    print("Updated embedded icon in", exe_path)


def write_syso():
    import shutil
    import subprocess
    windres = shutil.which("windres")
    if not windres:
        print("windres not found; skipping .syso regeneration")
        return
    for pkg in ("ag", "agw"):
        cmd_dir = REPO_ROOT / "terminal" / "cmd" / pkg
        rc_path = cmd_dir / "icon.rc"
        syso_path = cmd_dir / "rsrc_windows_amd64.syso"
        rc_path.write_text('1 ICON "../../assets/icon/aigentum.ico"\n', encoding="ascii", newline="\n")
        subprocess.run(
            [windres, "--target=pe-x86-64", "-O", "coff", "-i", "icon.rc", "-o", syso_path.name],
            cwd=str(cmd_dir),
            check=True,
        )
        print("Wrote", syso_path)


def main():
    OUT_DIR.mkdir(parents=True, exist_ok=True)
    layout = load_layout()

    stops_silver = "\n".join(
        f'      <stop offset="{p * 100:.0f}%" stop-color="{hex_rgb(c)}"/>' for p, c in TEXT_STOPS
    )
    svg = f'''<svg xmlns="http://www.w3.org/2000/svg" width="1024" height="1024" viewBox="0 0 {M} {M}">
  <defs>
{svg_linear_gradient("agBorder", BORDER_STOPS)}
{svg_linear_gradient("agBg", BG_STOPS)}
    <linearGradient id="agSilver" gradientUnits="userSpaceOnUse" x1="0" y1="{layout['iy1']}" x2="0" y2="{layout['iy0']}">
{stops_silver}
    </linearGradient>
  </defs>
  <rect x="0" y="0" width="{M}" height="{M}" rx="{OUTER_R}" fill="url(#agBorder)"/>
  <rect x="{INSET}" y="{INSET}" width="{M - 2 * INSET}" height="{M - 2 * INSET}" rx="{INNER_R}" fill="url(#agBg)"/>
  <path d="{layout['d']}" transform="{layout['transform']}" fill="url(#agSilver)"/>
</svg>
'''
    (OUT_DIR / "aigentum.svg").write_text(svg, encoding="utf-8", newline="\n")

    master512 = render(512, layout, supersample=4)
    master512.save(OUT_DIR / "aigentum-512.png")

    frames = {sz: render(sz, layout, supersample=16 if sz <= 32 else 8) for sz in ICO_SIZES}
    ico_bytes = build_ico(frames)
    (OUT_DIR / "aigentum.ico").write_bytes(ico_bytes)

    (REPO_ROOT / "wezterm" / "assets" / "windows" / "terminal.ico").write_bytes(ico_bytes)
    (REPO_ROOT / "wezterm" / "assets" / "icon" / "terminal.png").write_bytes(png_bytes(master512))

    (OUT_DIR / "icon.go").write_text(
        '''// Code generated by terminal/scripts/generate_icon.py. DO NOT EDIT.

// Package icon embeds the AIgentum brand icon assets.
package icon

import _ "embed"

// SVG is the vector Ag badge icon (glyph outlines, no font dependency).
//
//go:embed aigentum.svg
var SVG []byte

// ICO is the multi-size Windows icon.
//
//go:embed aigentum.ico
var ICO []byte
''',
        encoding="utf-8",
        newline="\n",
    )
    write_syso()
    update_pe_icons(REPO_ROOT / "wezterm" / "target" / "release" / "wezterm-gui.exe")
    print("Generated icons in", OUT_DIR)


if __name__ == "__main__":
    main()
