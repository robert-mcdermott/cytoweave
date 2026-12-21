#!/usr/bin/env python3
"""Package the existing cross-compiled binaries without changing their CLI."""
import plistlib
import re
import shutil
import stat
import struct
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
DIST = ROOT / "dist"


def mac_icon():
    """Reuse the PNG images in the multi-resolution Windows icon."""
    source = (ROOT / "web/favicon.ico").read_bytes()
    reserved, kind, count = struct.unpack_from("<HHH", source)
    if reserved != 0 or kind != 1:
        raise ValueError("Invalid ICO header")
    types = {16: b"icp4", 32: b"icp5", 64: b"icp6", 128: b"ic07", 256: b"ic08"}
    entries = {}
    for i in range(count):
        width, height, _, _, _, _, size, offset = struct.unpack_from(
            "<BBBBHHII", source, 6 + 16 * i
        )
        width, height = width or 256, height or 256
        if width != height or width not in types:
            continue
        png = source[offset : offset + size]
        if len(png) != size or not png.startswith(b"\x89PNG\r\n\x1a\n"):
            raise ValueError(f"Image {width} in ICO is not PNG")
        entries[width] = png
    if entries.keys() != types.keys():
        raise ValueError("Missing icon sizes")
    chunks = b"".join(
        types[size] + struct.pack(">I", 8 + len(entries[size])) + entries[size]
        for size in types
    )
    return b"icns" + struct.pack(">I", 8 + len(chunks)) + chunks


def write_app(arch, icon, version):
    binary = DIST / f"cytoweave-darwin-{arch}"
    name = "CytoWeave.app/Contents"
    plist = plistlib.dumps({
        "CFBundleDevelopmentRegion": "en",
        "CFBundleExecutable": "cytoweave",
        "CFBundleIconFile": "CytoWeave.icns",
        "CFBundleIdentifier": "com.github.cytoweave",
        "CFBundleInfoDictionaryVersion": "6.0",
        "CFBundleName": "CytoWeave",
        "CFBundleDisplayName": "CytoWeave",
        "CFBundlePackageType": "APPL",
        "CFBundleShortVersionString": version,
        "CFBundleVersion": version,
        "NSHighResolutionCapable": True,
    })
    with zipfile.ZipFile(DIST / f"cytoweave-darwin-{arch}.app.zip", "w",
                         compression=zipfile.ZIP_DEFLATED) as archive:
        for path, data, mode in [
            (f"{name}/Info.plist", plist, 0o644),
            (f"{name}/Resources/CytoWeave.icns", icon, 0o644),
            (f"{name}/MacOS/cytoweave", binary.read_bytes(), 0o755),
        ]:
            info = zipfile.ZipInfo(path)
            info.create_system = 3
            info.external_attr = (stat.S_IFREG | mode) << 16
            archive.writestr(info, data, compress_type=zipfile.ZIP_DEFLATED)


def main():
    version = re.search(r'^var version = "(\d+\.\d+\.\d+)', (ROOT / "main.go").read_text(), re.M)[1]
    shutil.copyfile(ROOT / "web/icon-256.png", DIST / "cytoweave-icon.png")
    icon = mac_icon()
    for arch in ("amd64", "arm64"):
        write_app(arch, icon, version)


if __name__ == "__main__":
    main()
