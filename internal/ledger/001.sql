-- SPDX-License-Identifier: GPL-3.0-or-later

create table account (
    id text primary key check (char_length(id) between 1 and 128),
    name text not null check (char_length(name) between 1 and 200)
);

create table login_session (
    token_hash text primary key check (char_length(token_hash) between 1 and 256),
    account_id text not null references account (id),
    csrf text not null check (char_length(csrf) between 1 and 256),
    expires_at timestamptz not null
);

create table oauth_state (
    state_hash text primary key check (char_length(state_hash) between 1 and 256),
    expires_at timestamptz not null
);

create table operator_grant (
    account_id text primary key references account (id)
);

create table worker (
    id text primary key check (char_length(id) between 1 and 128),
    environment text not null check (char_length(environment) between 1 and 64),
    token_hash text not null unique check (char_length(token_hash) between 1 and 256),
    last_seen timestamptz not null default now()
);

create table worker_folder (
    worker_id text not null references worker (id),
    id text not null check (char_length(id) between 1 and 128),
    label text not null check (
        char_length(label) between 1 and 120
        and label = btrim(label)
        and label not in ('.', '..')
        and strpos(label, '/') = 0
        and strpos(label, chr(92)) = 0
        and label !~ '[[:cntrl:]]'
    ),
    seen_at timestamptz not null default now(),
    primary key (worker_id, id)
);

create table campaign (
    id text primary key check (char_length(id) between 1 and 128),
    owner_id text not null references account (id),
    name text not null check (char_length(name) between 1 and 200),
    revision bigint not null default 1 check (revision > 0),
    worker_id text not null,
    folder_id text not null,
    foreign key (worker_id, folder_id) references worker_folder (worker_id, id),
    unique (worker_id, folder_id)
);

create table cast_member (
    campaign_id text not null references campaign (id),
    id text not null check (char_length(id) between 1 and 128),
    character text not null check (char_length(character) between 1 and 120),
    discord_id text check (discord_id is null or char_length(discord_id) between 1 and 64),
    primary key (campaign_id, id),
    unique (campaign_id, discord_id)
);

create unique index cast_member_campaign_character_lower_idx
    on cast_member (campaign_id, lower(character));

create table slot (
    campaign_id text primary key references campaign (id),
    id text not null unique check (char_length(id) between 1 and 128),
    number integer not null check (number between 1 and 100000),
    date date not null,
    start_at timestamptz not null,
    duration_minutes integer not null check (duration_minutes between 1 and 1440),
    unique (campaign_id, id)
);

create table audit (
    id bigint generated always as identity primary key,
    campaign_id text not null references campaign (id),
    actor text not null check (char_length(actor) between 1 and 128),
    action text not null check (char_length(action) between 1 and 100),
    recorded_at timestamptz not null default now()
);

create table job (
    id text primary key check (char_length(id) between 1 and 128),
    campaign_id text not null references campaign (id),
    slot_id text not null,
    revision bigint not null check (revision > 0),
    worker_id text not null references worker (id),
    input jsonb not null,
    status text not null check (
        status in ('queued', 'leased', 'running', 'succeeded', 'failed', 'cancelled', 'expired')
    ),
    attempt bigint not null default 0 check (attempt >= 0),
    deadline timestamptz,
    result jsonb,
    created_at timestamptz not null default now(),
    unique (campaign_id, slot_id, revision),
    foreign key (campaign_id, slot_id) references slot (campaign_id, id)
);

create table job_event (
    job_id text not null references job (id),
    attempt bigint not null check (attempt >= 0),
    seq bigint not null check (seq >= 0),
    payload jsonb not null,
    primary key (job_id, attempt, seq)
);

create table claim_receipt (
    worker_id text not null references worker (id),
    request_id text not null check (char_length(request_id) between 1 and 128),
    response jsonb not null,
    primary key (worker_id, request_id)
);

insert into account (id, name)
values ('fixture-operator', 'Fixture Operator')
on conflict (id) do nothing;

insert into operator_grant (account_id)
values ('fixture-operator')
on conflict (account_id) do nothing;

-- fixture-outsider is created by the OAuth callback and intentionally has no grant.
