-- SPDX-License-Identifier: GPL-3.0-or-later

create table editorial_run (
    id text primary key check (id ~ '^[0-9a-f]{64}$'),
    campaign_id text not null,
    slot_id text not null,
    revision bigint not null check (revision > 0),
    worker_id text not null references worker (id),
    input jsonb not null check (jsonb_typeof(input) = 'object'),
    status text not null default 'queued' check (
        status in ('queued', 'running', 'ready', 'held')
    ),
    attempt bigint not null default 0 check (attempt >= 0),
    deadline timestamptz,
    reason text check (
        reason is null or reason in ('source_rejected', 'uncertain', 'state_unavailable')
    ),
    created_at timestamptz not null default now(),
    unique (campaign_id, slot_id),
    foreign key (campaign_id, slot_id) references slot (campaign_id, id),
    check (
        (status = 'queued' and attempt = 0 and deadline is null and reason is null)
        or (status = 'running' and attempt > 0 and deadline is not null and reason is null)
        or (status = 'ready' and attempt > 0 and deadline is null and reason is null)
        or (status = 'held' and attempt > 0 and deadline is null and reason is not null)
    )
);
