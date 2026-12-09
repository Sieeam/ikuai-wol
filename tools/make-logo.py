#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""生成插件图标 logo.png（纯标准库，无需 Pillow）

图案：深蓝圆角方块 + 白色电源符号（与「开机」语义一致）
"""

import os
import struct
import zlib

W = H = 128
SS = 4  # 超采样倍数（抗锯齿）


def write_png(path, width, height, rgba_rows):
    raw = b"".join(b"\x00" + b"".join(struct.pack("BBBB", *px) for px in row) for row in rgba_rows)

    def chunk(tag, data):
        return (
            struct.pack(">I", len(data))
            + tag
            + data
            + struct.pack(">I", zlib.crc32(tag + data) & 0xFFFFFFFF)
        )

    png = (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 6, 0, 0, 0))
        + chunk(b"IDAT", zlib.compress(raw, 9))
        + chunk(b"IEND", b"")
    )
    with open(path, "wb") as f:
        f.write(png)


def in_rounded_rect(x, y, w, h, r):
    if x < r and y < r:
        return (x - r) ** 2 + (y - r) ** 2 <= r * r
    if x > w - r and y < r:
        return (x - (w - r)) ** 2 + (y - r) ** 2 <= r * r
    if x < r and y > h - r:
        return (x - r) ** 2 + (y - (h - r)) ** 2 <= r * r
    if x > w - r and y > h - r:
        return (x - (w - r)) ** 2 + (y - (h - r)) ** 2 <= r * r
    return 0 <= x <= w and 0 <= y <= h


def in_power_glyph(x, y):
    """电源符号：上方竖线 + 带缺口的圆环"""
    cx, cy, ring_r, stroke = 64.0, 70.0, 27.0, 5.0

    # 竖线（顶部）
    if abs(x - cx) <= stroke and 30.0 <= y <= 58.0:
        return True

    # 圆环（顶部留 64° 缺口）
    d = ((x - cx) ** 2 + (y - cy) ** 2) ** 0.5
    if abs(d - ring_r) <= stroke:
        import math

        ang = math.degrees(math.atan2(cy - y, x - cx))  # 0=右, 90=上
        if not (58.0 <= ang <= 122.0):
            return True
    return False


def main():
    base = os.path.dirname(os.path.abspath(__file__))
    out = os.path.join(base, "..", "plugins", "ikuai-wol", "logo.png")

    rows = []
    for py in range(H):
        row = []
        for px in range(W):
            # 超采样累加
            bg_hit = glyph_hit = 0
            for sy in range(SS):
                for sx in range(SS):
                    x = px + (sx + 0.5) / SS
                    y = py + (sy + 0.5) / SS
                    if in_rounded_rect(x, y, W, H, 26):
                        bg_hit += 1
                        if in_power_glyph(x, y):
                            glyph_hit += 1
            total = SS * SS
            a_bg = bg_hit / total
            a_gl = glyph_hit / total

            if a_bg <= 0:
                row.append((0, 0, 0, 0))
                continue

            # 背景：左上偏亮的蓝色渐变
            t = (px + py) / (W + H)
            bg = (
                int(43 + (26 - 43) * t),
                int(125 + (95 - 125) * t),
                int(233 + (196 - 233) * t),
            )
            # 白色符号覆盖
            r = int(bg[0] * (1 - a_gl) + 255 * a_gl)
            g = int(bg[1] * (1 - a_gl) + 255 * a_gl)
            b = int(bg[2] * (1 - a_gl) + 255 * a_gl)
            row.append((r, g, b, int(255 * a_bg)))
        rows.append(row)

    out = os.path.normpath(out)
    write_png(out, W, H, rows)
    print("已生成图标: %s (%d bytes)" % (out, os.path.getsize(out)))


if __name__ == "__main__":
    main()
