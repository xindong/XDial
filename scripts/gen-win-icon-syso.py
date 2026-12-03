#!/usr/bin/env python3
"""Generate Windows multi-resolution .ico and PE/COFF .syso icon resource
directly from the official iOS AppIcon-1024.png.

Produces:
  - A multi-size .ico (16, 24, 32, 48, 64, 128 as 32-bit BGRA BMP DIB + 256 as PNG)
    with smooth anti-aliased iOS rounded corners.
  - A spec-compliant COFF .syso object file containing a .rsrc section with
    RT_ICON (3) and RT_GROUP_ICON (14, ID=1) so `go build` embeds the app icon
    natively into XDial.exe and XDial-Setup-amd64.exe.
"""

from __future__ import annotations

import argparse
import io
import os
import struct
import sys
from PIL import Image, ImageDraw

SIZES = [16, 24, 32, 48, 64, 128, 256]

MACHINE_BY_ARCH = {
    "amd64": (0x8664, 0x0003),  # IMAGE_FILE_MACHINE_AMD64, IMAGE_REL_AMD64_ADDR32NB
    "arm64": (0xAA64, 0x0002),  # IMAGE_FILE_MACHINE_ARM64, IMAGE_REL_ARM64_ADDR32NB
    "386":   (0x014C, 0x0007),  # IMAGE_FILE_MACHINE_I386,  IMAGE_REL_I386_DIR32NB
}


def apply_ios_rounded_mask(src: Image.Image) -> Image.Image:
    """Apply smooth anti-aliased iOS rounded-square mask to a 1024x1024 RGB icon."""
    base = src.convert("RGBA")
    w, h = base.size
    scale = 2
    mw, mh = w * scale, h * scale
    # Subtle 3% inset so the icon breathes nicely in Windows Start Menu & Desktop
    pad = int(round(mw * 0.03))
    inner = mw - 2 * pad
    # iOS app icon corner radius ratio (~22.37% of icon width)
    radius = int(round(inner * 0.2237))

    mask_hi = Image.new("L", (mw, mh), 0)
    draw = ImageDraw.Draw(mask_hi)
    draw.rounded_rectangle(
        [pad, pad, mw - pad - 1, mh - pad - 1],
        radius=radius,
        fill=255,
    )
    mask = mask_hi.resize((w, h), Image.Resampling.LANCZOS)

    # Fit source cleanly into the padded inner box
    inner_px = w - 2 * (pad // scale)
    resized = base.resize((inner_px, inner_px), Image.Resampling.LANCZOS)
    canvas = Image.new("RGBA", (w, h), (0, 0, 0, 0))
    offset = pad // scale
    canvas.paste(resized, (offset, offset))
    canvas.putalpha(mask)
    return canvas


def encode_dib_32bpp(img: Image.Image) -> bytes:
    """Encode an RGBA image as a Windows ICO 32-bit BGRA BITMAPINFOHEADER + XOR + AND mask."""
    rgba = img.convert("RGBA")
    w, h = rgba.size
    # BITMAPINFOHEADER: height is doubled (XOR + AND masks)
    header = struct.pack(
        "<IiiHHIIiiII",
        40,          # biSize
        w,           # biWidth
        h * 2,       # biHeight (XOR + AND)
        1,           # biPlanes
        32,          # biBitCount
        0,           # biCompression (BI_RGB)
        w * h * 4,   # biSizeImage
        0,           # biXPelsPerMeter
        0,           # biYPelsPerMeter
        0,           # biClrUsed
        0,           # biClrImportant
    )
    pixels = rgba.tobytes()
    xor_rows = bytearray()
    # Bottom-up BGRA rows
    for y in range(h - 1, -1, -1):
        row_start = y * w * 4
        for x in range(w):
            p = row_start + x * 4
            r, g, b, a = pixels[p], pixels[p + 1], pixels[p + 2], pixels[p + 3]
            xor_rows.extend((b, g, r, a))

    # 1-bpp AND mask, bottom-up, each row padded to 4-byte boundary
    and_stride = ((w + 31) // 32) * 4
    and_rows = bytearray(and_stride * h)
    for y in range(h):
        src_y = h - 1 - y
        row_start = src_y * w * 4
        for x in range(w):
            a = pixels[row_start + x * 4 + 3]
            if a == 0:
                and_rows[y * and_stride + (x >> 3)] |= 0x80 >> (x & 7)

    return header + bytes(xor_rows) + bytes(and_rows)


def encode_png(img: Image.Image) -> bytes:
    buf = io.BytesIO()
    img.convert("RGBA").save(buf, format="PNG", optimize=True)
    return buf.getvalue()


def build_icon_frames(master: Image.Image) -> list[tuple[int, bytes]]:
    frames: list[tuple[int, bytes]] = []
    for sz in SIZES:
        resized = master.resize((sz, sz), Image.Resampling.LANCZOS)
        if sz >= 256:
            data = encode_png(resized)
        else:
            data = encode_dib_32bpp(resized)
        frames.append((sz, data))
    return frames


def write_ico(path: str, frames: list[tuple[int, bytes]]) -> None:
    count = len(frames)
    header = struct.pack("<HHH", 0, 1, count)
    offset = 6 + count * 16
    entries = bytearray()
    payload = bytearray()
    for sz, data in frames:
        b = 0 if sz >= 256 else sz
        entries.extend(struct.pack("<BBBBHHII", b, b, 0, 0, 1, 32, len(data), offset))
        payload.extend(data)
        offset += len(data)
    os.makedirs(os.path.dirname(os.path.abspath(path)), exist_ok=True)
    with open(path, "wb") as f:
        f.write(header + bytes(entries) + bytes(payload))


def build_group_icon_data(frames: list[tuple[int, bytes]]) -> bytes:
    header = struct.pack("<HHH", 0, 1, len(frames))
    entries = bytearray()
    for idx, (sz, data) in enumerate(frames, start=1):
        b = 0 if sz >= 256 else sz
        # GRPICONDIRENTRY is 14 bytes (ends with WORD nID)
        entries.extend(struct.pack("<BBBBHHIH", b, b, 0, 0, 1, 32, len(data), idx))
    return header + bytes(entries)


def align4(n: int) -> int:
    return (n + 3) & ~3


def build_rsrc_section(frames: list[tuple[int, bytes]]) -> tuple[bytes, list[int]]:
    """Build a 3-level Windows .rsrc directory for RT_ICON (3) and RT_GROUP_ICON (14).

    Returns (rsrc_bytes, data_entry_rva_field_offsets).
    """
    RT_ICON = 3
    RT_GROUP_ICON = 14
    LANG_EN_US = 0x0409

    # Tree: type_id -> [(res_id, data_bytes), ...]
    tree = [
        (RT_ICON, [(i + 1, data) for i, (_, data) in enumerate(frames)]),
        (RT_GROUP_ICON, [(1, build_group_icon_data(frames))]),
    ]

    # Layout calculation:
    # 1. Root directory (16 + 2*8 = 32 bytes)
    # 2. Level-2 directories (one per type)
    # 3. Level-3 directories (one per resource item)
    # 4. IMAGE_RESOURCE_DATA_ENTRY entries (16 bytes each)
    # 5. Raw resource data blobs (4-byte aligned)

    dir_hdr_size = 16
    dir_entry_size = 8
    data_entry_size = 16

    root_size = dir_hdr_size + len(tree) * dir_entry_size

    l2_offsets: list[int] = []
    cursor = root_size
    for _, items in tree:
        l2_offsets.append(cursor)
        cursor += dir_hdr_size + len(items) * dir_entry_size

    l3_offsets: list[list[int]] = []
    for _, items in tree:
        offs: list[int] = []
        for _ in items:
            offs.append(cursor)
            cursor += dir_hdr_size + 1 * dir_entry_size
        l3_offsets.append(offs)

    de_offsets: list[list[int]] = []
    for _, items in tree:
        offs = []
        for _ in items:
            offs.append(cursor)
            cursor += data_entry_size
        de_offsets.append(offs)

    cursor = align4(cursor)
    blob_offsets: list[list[int]] = []
    for _, items in tree:
        offs = []
        for _, blob in items:
            offs.append(cursor)
            cursor = align4(cursor + len(blob))
        blob_offsets.append(offs)

    total_size = cursor
    buf = bytearray(total_size)
    reloc_offsets: list[int] = []

    def write_dir_header(pos: int, num_id: int) -> None:
        struct.pack_into("<IIHHHH", buf, pos, 0, 0, 0, 0, 0, num_id)

    # Root directory
    write_dir_header(0, len(tree))
    for t_idx, (type_id, _) in enumerate(tree):
        struct.pack_into(
            "<II",
            buf,
            dir_hdr_size + t_idx * dir_entry_size,
            type_id,
            0x80000000 | l2_offsets[t_idx],
        )

    # Level-2 directories (resource IDs)
    for t_idx, (_, items) in enumerate(tree):
        pos = l2_offsets[t_idx]
        write_dir_header(pos, len(items))
        for i_idx, (res_id, _) in enumerate(items):
            struct.pack_into(
                "<II",
                buf,
                pos + dir_hdr_size + i_idx * dir_entry_size,
                res_id,
                0x80000000 | l3_offsets[t_idx][i_idx],
            )

    # Level-3 directories (language = 0x0409)
    for t_idx, (_, items) in enumerate(tree):
        for i_idx, _ in enumerate(items):
            pos = l3_offsets[t_idx][i_idx]
            write_dir_header(pos, 1)
            struct.pack_into(
                "<II",
                buf,
                pos + dir_hdr_size,
                LANG_EN_US,
                de_offsets[t_idx][i_idx],
            )

    # Data entries + blobs
    for t_idx, (_, items) in enumerate(tree):
        for i_idx, (_, blob) in enumerate(items):
            de_pos = de_offsets[t_idx][i_idx]
            blob_pos = blob_offsets[t_idx][i_idx]
            struct.pack_into("<IIII", buf, de_pos, blob_pos, len(blob), 0, 0)
            reloc_offsets.append(de_pos)
            buf[blob_pos : blob_pos + len(blob)] = blob

    return bytes(buf), reloc_offsets


def write_syso(path: str, arch: str, frames: list[tuple[int, bytes]]) -> None:
    if arch not in MACHINE_BY_ARCH:
        raise ValueError(f"unsupported arch: {arch}")
    machine, reloc_type = MACHINE_BY_ARCH[arch]

    rsrc_data, reloc_offsets = build_rsrc_section(frames)

    file_hdr_size = 20
    sec_hdr_size = 40
    raw_ptr = file_hdr_size + sec_hdr_size
    reloc_ptr = raw_ptr + len(rsrc_data)
    symtab_ptr = reloc_ptr + len(reloc_offsets) * 10

    # COFF file header (20 bytes)
    file_hdr = struct.pack(
        "<HHIIIHH",
        machine,
        1,           # NumberOfSections
        0,           # TimeDateStamp
        symtab_ptr,  # PointerToSymbolTable
        1,           # NumberOfSymbols (.rsrc)
        0,           # SizeOfOptionalHeader
        0,           # Characteristics
    )

    # Section header (40 bytes)
    sec_hdr = struct.pack(
        "<8sIIIIIIHHI",
        b".rsrc\x00\x00\x00",
        0,                    # VirtualSize
        0,                    # VirtualAddress
        len(rsrc_data),       # SizeOfRawData
        raw_ptr,              # PointerToRawData
        reloc_ptr,            # PointerToRelocations
        0,                    # PointerToLinenumbers
        len(reloc_offsets),   # NumberOfRelocations
        0,                    # NumberOfLinenumbers
        0x40000040,           # IMAGE_SCN_CNT_INITIALIZED_DATA | IMAGE_SCN_MEM_READ
    )

    # Relocations (10 bytes each): VirtualAddress, SymbolTableIndex=0, Type
    relocs = bytearray()
    for va in reloc_offsets:
        relocs.extend(struct.pack("<IIH", va, 0, reloc_type))

    # Symbol table: 1 section symbol for .rsrc (18 bytes) + empty string table (4 bytes)
    sym = struct.pack(
        "<8sIhHBB",
        b".rsrc\x00\x00\x00",
        0,  # Value
        1,  # SectionNumber (1-based)
        0,  # Type
        3,  # IMAGE_SYM_CLASS_STATIC
        0,  # NumberOfAuxSymbols
    )
    strtab = struct.pack("<I", 4)

    os.makedirs(os.path.dirname(os.path.abspath(path)), exist_ok=True)
    with open(path, "wb") as f:
        f.write(file_hdr + sec_hdr + rsrc_data + bytes(relocs) + sym + strtab)


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--src", required=True, help="Source PNG (e.g. AppIcon-1024.png)")
    ap.add_argument("--ico", help="Optional output .ico path")
    ap.add_argument("--arch", default="amd64", choices=sorted(MACHINE_BY_ARCH.keys()))
    ap.add_argument("--syso", action="append", default=[], help="Output .syso path(s)")
    args = ap.parse_args()

    src_img = Image.open(args.src)
    master = apply_ios_rounded_mask(src_img)
    frames = build_icon_frames(master)

    if args.ico:
        write_ico(args.ico, frames)
        print(f"Wrote ICO: {args.ico} ({os.path.getsize(args.ico)} bytes)")

    for syso_path in args.syso:
        write_syso(syso_path, args.arch, frames)
        print(f"Wrote SYSO ({args.arch}): {syso_path} ({os.path.getsize(syso_path)} bytes)")

    return 0


if __name__ == "__main__":
    sys.exit(main())
