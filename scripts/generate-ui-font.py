#!/usr/bin/env python3
"""Rebuild the Analytics CJK subset with fonttools==4.69.1 and brotli==1.2.1.

Run without arguments to compare against the checked-in asset. After changing
UI text, use --write, update the font URL in theme-base.css to the printed URL,
run make generate-styles and remove the superseded subset. Keep the full font
for user-provided text. No font tooling is needed to build or serve the app.
"""

import argparse
import hashlib
import io
from pathlib import Path

from fontTools import subset
from fontTools.ttLib import TTFont


ROOT = Path(__file__).resolve().parents[1]
ANALYTICS = ROOT / "frontend/analytics"
FONTS = ANALYTICS / "fonts"
SOURCE = FONTS / "noto-sans-sc-93311179c3016470.woff2"


def ui_codepoints():
    """Printable ASCII plus non-ASCII literals in the shipped UI and server."""
    sources = [ANALYTICS / "theme.css"]
    sources.extend((ROOT / "frontend").glob("*.html"))
    for directory in (ANALYTICS, ROOT / "frontend/modules"):
        sources.extend(directory.glob("*.js"))
    for package in ("core", "api", "store", "serverconfig"):
        directory = ROOT / "internal" / package
        sources.extend(path for path in directory.glob("*.go") if not path.name.endswith("_test.go"))
    points = set(range(32, 127))
    for path in sources:
        points.update(ord(char) for char in path.read_text(encoding="utf-8") if not char.isascii())
    return points


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--write", action="store_true", help="write the content-addressed subset")
    args = parser.parse_args()
    options = subset.Options()
    options.name_IDs = ["*"]
    options.layout_features = ["*"]
    subsetter = subset.Subsetter(options)
    subsetter.populate(unicodes=ui_codepoints())
    output = io.BytesIO()
    with TTFont(SOURCE, recalcTimestamp=False) as font:
        subsetter.subset(font)
        font.flavor = "woff2"
        font.save(output)
    data = output.getvalue()
    digest = hashlib.sha256(data).hexdigest()[:16]
    target = FONTS / f"noto-sans-sc-ui-{digest}.woff2"
    url = f"./fonts/{target.name}?v={digest}"
    print(f"{url} ({len(data)} bytes)")
    if args.write:
        target.write_bytes(data)
    elif not target.is_file() or target.read_bytes() != data or url not in (ANALYTICS / "theme-base.css").read_text(encoding="utf-8"):
        raise SystemExit("UI font differs; check the pinned tool versions or regenerate with --write.")


if __name__ == "__main__":
    main()
