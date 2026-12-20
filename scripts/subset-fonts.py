#!/usr/bin/env python3
"""Writes web/src/assets/fonts/*.woff2: IBM Plex Sans KR cut down to the glyphs the app shows.

    uv run --with fonttools --with brotli scripts/subset-fonts.py DIR

DIR holds the four IBMPlexSansKR-{Regular,Medium,SemiBold,Bold}.ttf of the original release
(https://github.com/IBM/plex). The kept glyphs are Latin, the punctuation and symbols the screens
use, Hangul compatibility jamo, the 2,350 Hangul syllables of KS X 1001 and every other character
written in web/src or in the server's Go sources. Anything else falls back to the system font.

The font is under the SIL OFL 1.1 with the Reserved Font Name "Plex": a subset is a Modified
Version, so it is renamed to "Stocks Sans KR" and keeps IBM's copyright and the license.
"""

import pathlib
import sys

from fontTools import subset
from fontTools.ttLib import TTFont

ROOT = pathlib.Path(__file__).resolve().parent.parent
OUT = ROOT / 'web' / 'src' / 'assets' / 'fonts'
FAMILY = 'Stocks Sans KR'
WEIGHTS = {'Regular': 400, 'Medium': 500, 'SemiBold': 600, 'Bold': 700}


def ks_x_1001_hangul():
    """The 2,350 precomposed syllables of KS X 1001 (EUC-KR rows 0xB0-0xC8)."""
    out = set()
    for lead in range(0xB0, 0xC9):
        for trail in range(0xA1, 0xFF):
            try:
                out.add(ord(bytes([lead, trail]).decode('euc-kr')))
            except UnicodeDecodeError:
                pass
    return out


def source_characters():
    """Every non-ASCII character written in the web app and the server, since both put text on screen."""
    out = set()
    paths = [*(ROOT / 'web' / 'src').rglob('*.ts*'), *(ROOT / 'internal').rglob('*.go'), *(ROOT / 'cmd').rglob('*.go')]
    for path in paths:
        out.update(ord(c) for c in path.read_text(encoding='utf-8') if ord(c) > 0x7E)
    return out


def unicodes():
    ranges = [
        (0x20, 0x7E),  # Basic Latin
        (0xA0, 0xFF),  # Latin-1 punctuation and signs
        (0x2010, 0x2027),  # dashes, quotes, bullets, ellipsis
        (0x2030, 0x203B),  # per mille, primes, angle quotes, reference mark
        (0x20A9, 0x20A9),  # won
        (0x20AC, 0x20AC),  # euro
        (0x2190, 0x2199),  # arrows
        (0x2212, 0x2212),  # minus
        (0x2215, 0x2215),  # division slash
        (0x25A0, 0x25FF),  # geometric shapes (▲▼●)
        (0x2605, 0x2606),  # stars
        (0x3000, 0x303F),  # CJK punctuation
        (0x3131, 0x318E),  # Hangul compatibility jamo
    ]
    out = set()
    for start, end in ranges:
        out.update(range(start, end + 1))
    return out | ks_x_1001_hangul() | source_characters()


def rename(font, style):
    """Replace the primary names (OFL condition 3); copyright, license and credits stay."""
    full = FAMILY if style == 'Regular' else f'{FAMILY} {style}'
    postscript = f'{FAMILY.replace(" ", "")}-{style}'
    ribbi = style in ('Regular', 'Bold')
    names = {
        1: FAMILY if ribbi else full,
        2: style if ribbi else 'Regular',
        3: f'{postscript};derived from IBM Plex Sans KR 1.001',
        4: full,
        6: postscript,
        16: FAMILY,
        17: style,
    }
    table = font['name']
    for record in list(table.names):
        if record.nameID in names or record.nameID in (7, 18, 21, 22):
            table.removeNames(nameID=record.nameID)
    for name_id, text in names.items():
        table.setName(text, name_id, 3, 1, 0x409)
    table.setName(f'{FAMILY} is IBM Plex Sans KR cut down to the glyphs one app uses.', 10, 3, 1, 0x409)


def main():
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    source = pathlib.Path(sys.argv[1])
    keep = unicodes()
    OUT.mkdir(parents=True, exist_ok=True)
    for style in WEIGHTS:
        font = TTFont(source / f'IBMPlexSansKR-{style}.ttf')
        options = subset.Options()
        options.layout_features = ['*']
        options.name_IDs = ['*']
        options.name_languages = ['*']
        options.notdef_outline = True
        options.flavor = 'woff2'
        subsetter = subset.Subsetter(options)
        subsetter.populate(unicodes=keep)
        subsetter.subset(font)
        rename(font, style)
        font.flavor = 'woff2'
        target = OUT / f'StocksSansKR-{style}.woff2'
        font.save(target)
        print(f'{target.relative_to(ROOT)}  {target.stat().st_size // 1024} KiB')


if __name__ == '__main__':
    main()
