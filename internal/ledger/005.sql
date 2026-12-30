-- SPDX-License-Identifier: GPL-3.0-or-later

alter table editorial_run
    drop constraint editorial_run_reason_check,
    add constraint editorial_run_reason_check check (
        reason is null or reason in (
            'source_rejected', 'model_rejected', 'uncertain', 'state_unavailable'
        )
    );
