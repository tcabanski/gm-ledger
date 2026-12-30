#!/usr/bin/env python3
# SPDX-License-Identifier: GPL-3.0-or-later
"""Generate the private two-cue ZIP for the LEDGER_CHECK_MODEL check."""

import os
import stat
import sys
import zipfile

INFO = (
    "Recording ID: rec-model-lantern-check\n"
    "Guild: Model Guild (910000000000000008)\n"
    "Channel: Model Channel (910000000000000009)\n"
    "Requester: Model GM (910000000000000001)\n"
    "Start Time: 2026-01-02T19:00:00Z\n"
    "Tracks:\tGM (910000000000000001)\tPlayer (910000000000000002)\n"
)

SRT = (
    "1\n"
    "00:10:00,000 --> 00:10:10,000\n"
    "GM: The lantern burns blue.\n\n"
    "2\n"
    "00:29:00,000 --> 00:29:10,000\n"
    "Player: I open the iron door.\n"
)


def main():
    if len(sys.argv) != 2:
        raise SystemExit("usage: model-fixture.py OUTPUT.zip")
    out = sys.argv[1]
    stamp = (2026, 1, 2, 19, 0, 0)
    fd = os.open(out, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "wb") as raw:
        with zipfile.ZipFile(raw, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=9) as archive:
            for name, text in (
                ("session/info.txt", INFO),
                ("session/captions.srt", SRT),
            ):
                info = zipfile.ZipInfo(name, date_time=stamp)
                info.compress_type = zipfile.ZIP_DEFLATED
                info.create_system = 3
                info.external_attr = (stat.S_IFREG | 0o600) << 16
                archive.writestr(info, text.encode("utf-8"))
    os.chmod(out, 0o600)


if __name__ == "__main__":
    main()
