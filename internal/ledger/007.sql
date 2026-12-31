-- SPDX-License-Identifier: GPL-3.0-or-later

alter table editorial_recording
    add column part_index integer not null default 0
        check (part_index >= 0 and part_index <= 7),
    add constraint editorial_recording_run_part_key unique (run_id, part_index);
