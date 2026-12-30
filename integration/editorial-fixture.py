#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
"""Generate the synthetic private-recap ZIP staged for the M3 check."""

import stat
import sys
import zipfile

INFO = (
    "Recording ID: rec-private-recap-fixture\n"
    "Guild: Fictional Guild (900000000000000008)\n"
    "Channel: Fictional Recording (900000000000000009)\n"
    "Requester: Fixture Requester (900000000000000007)\n"
    "Start Time: 2025-01-15T18:30:00Z\n"
    "Tracks:\tLantern Keeper (900000000000000002)\tCartographer (900000000000000003)\t"
    "Fixture GM (900000000000000001)\n"
)

VTT = (
    "WEBVTT\n\n"
    "1\n"
    "00:00:00.000 --> 00:00:05.000\n"
    "Lantern Keeper: The paper beacon is lit.\n\n"
    "2\n"
    "00:00:05.000 --> 00:00:10.000\n"
    "Cartographer: Keep the map dry.\n\n"
    "3\n"
    "01:00:00.000 --> 01:00:05.000\n"
    "Fixture GM: The beacon stays private.\n"
)


def main():
    if len(sys.argv) != 2:
        raise SystemExit("usage: editorial-fixture.py OUTPUT.zip")
    out = sys.argv[1]
    stamp = (2025, 1, 15, 18, 30, 0)
    with zipfile.ZipFile(out, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=9) as archive:
        for name, text in (
            ("private-recap/info.txt", INFO),
            ("private-recap/captions.vtt", VTT),
        ):
            info = zipfile.ZipInfo(name, date_time=stamp)
            info.compress_type = zipfile.ZIP_DEFLATED
            info.create_system = 3
            info.external_attr = (stat.S_IFREG | 0o600) << 16
            archive.writestr(info, text.encode("utf-8"))


if __name__ == "__main__":
    main()
