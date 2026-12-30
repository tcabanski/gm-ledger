-- SPDX-License-Identifier: GPL-3.0-or-later

alter table editorial_run
    add column stop_requested boolean default false,
    add column resume_requested boolean not null default false,
    drop constraint editorial_run_reason_check,
    add constraint editorial_run_reason_check check (
        reason is null or reason in (
            'source_rejected', 'model_rejected', 'uncertain', 'state_unavailable', 'stopped'
        )
    );

create table editorial_scan (
    id text primary key,
    campaign_id text not null,
    slot_id text not null,
    revision bigint not null check (revision >= 1),
    worker_id text references worker (id),
    day date,
    state text not null default 'queued' check (
        state in ('queued', 'running', 'ready')
    ),
    attempt bigint not null default 0 check (attempt >= 0),
    deadline timestamptz,
    results jsonb,
    created_at timestamptz not null default clock_timestamp(),
    unique (campaign_id, slot_id, revision),
    foreign key (campaign_id, slot_id) references slot (campaign_id, id) on delete cascade,
    check (
        (state = 'running' and deadline is not null)
        or (state <> 'running' and deadline is null)
    ),
    check (
        (state = 'ready' and results is not null)
        or (state <> 'ready' and results is null)
    )
);

create index editorial_scan_queued_idx
    on editorial_scan (created_at, id)
    where state = 'queued';

create table editorial_recording (
    run_id text not null references editorial_run (id) on delete restrict,
    campaign_id text not null,
    slot_id text not null,
    digest text not null check (digest ~ '^[0-9a-f]{64}$'),
    identity text not null check (identity ~ '^[0-9a-f]{64}$'),
    unique (digest),
    unique (identity),
    constraint editorial_recording_digest_identity_check
        check (digest <> identity),
    foreign key (campaign_id, slot_id) references slot (campaign_id, id)
);

create table editorial_scan_policy (
    campaign_id text primary key references campaign (id),
    cutoff timestamptz not null,
    enabled boolean not null default false,
    updated_at timestamptz not null default now()
);

create table editorial_scan_day (
    campaign_id text not null references campaign (id),
    day date not null,
    primary key (campaign_id, day)
);
