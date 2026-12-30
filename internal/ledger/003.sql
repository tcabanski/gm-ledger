-- SPDX-License-Identifier: GPL-3.0-or-later

alter table campaign
    alter column worker_id drop not null,
    alter column folder_id drop not null,
    add column status text not null default 'active'
        check (status in ('setup', 'active', 'paused', 'ended')),
    add column system text not null default ''
        check (char_length(system) <= 200),
    add column short_name text not null default ''
        check (char_length(short_name) <= 200),
    add column description text not null default ''
        check (char_length(description) <= 10000),
    add column start_number integer not null default 1
        check (start_number between 1 and 100000),
    add column status_at timestamptz not null default now(),
    add column settings jsonb not null default '{}'::jsonb
        check (jsonb_typeof(settings) = 'object'),
    add constraint campaign_folder_binding_check
        check ((worker_id is null) = (folder_id is null));

create unique index campaign_active_scheduling_channel_key
    on campaign ((btrim(settings->>'schedulingChannelId')))
    where status = 'active'
        and btrim(coalesce(settings->>'schedulingChannelId', '')) <> '';
create unique index campaign_active_recording_channel_key
    on campaign ((btrim(settings->>'recordingChannelId')))
    where status = 'active'
        and btrim(coalesce(settings->>'recordingChannelId', '')) <> '';
create unique index campaign_active_foundry_world_key
    on campaign ((lower(btrim(settings->>'foundryWorld'))))
    where status = 'active'
        and btrim(coalesce(settings->>'foundryWorld', '')) <> '';

alter table cast_member
    add column retired_at timestamptz,
    add column discord_name text check (
        discord_name is null or (
            char_length(discord_name) between 1 and 120
            and discord_name = btrim(discord_name)
        )
    ),
    add column real_name text check (
        real_name is null or (
            char_length(real_name) between 1 and 120
            and real_name = btrim(real_name)
        )
    ),
    add column is_gm boolean not null default false,
    add column companions jsonb not null default '[]'::jsonb check (
        jsonb_typeof(companions) = 'array'
        and jsonb_array_length(companions) <= 8
    );

alter table cast_member
    drop constraint cast_member_campaign_id_discord_id_key;
drop index cast_member_campaign_character_lower_idx;

create unique index cast_member_active_character_key
    on cast_member (campaign_id, lower(character))
    where retired_at is null;
create unique index cast_member_active_discord_id_key
    on cast_member (campaign_id, lower(discord_id))
    where retired_at is null and discord_id is not null;
create unique index cast_member_active_discord_name_key
    on cast_member (campaign_id, lower(discord_name))
    where retired_at is null and discord_name is not null;
create unique index cast_member_active_gm_key
    on cast_member (campaign_id)
    where retired_at is null and is_gm;

alter table slot
    drop constraint slot_pkey;
alter table slot
    add constraint slot_pkey primary key (id);
alter table slot
    alter column number drop not null;
alter table slot
    drop constraint slot_number_check;
alter table slot
    add constraint slot_number_check
        check (number is null or number between 0 and 100000),
    add column time_override text check (
        time_override is null
        or time_override ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$'
    ),
    add column duration_override_minutes integer check (
        duration_override_minutes is null
        or duration_override_minutes between 1 and 1440
    ),
    add column timezone text not null default 'UTC'
        check (char_length(timezone) between 1 and 64),
    add column skipped boolean not null default false,
    add column cancelled boolean not null default false,
    add column extra boolean not null default false,
    add column session_zero boolean not null default false,
    add column m1_manual boolean not null default false,
    add constraint slot_campaign_id_date_key unique (campaign_id, date),
    add constraint slot_campaign_id_number_key unique (campaign_id, number);

update slot set m1_manual = true;

create table recurrence_rule (
    campaign_id text not null references campaign (id),
    effective_date date not null,
    first_date date not null,
    local_time text not null check (
        local_time ~ '^([01][0-9]|2[0-3]):[0-5][0-9]$'
    ),
    timezone text not null check (char_length(timezone) between 1 and 64),
    honors_dst boolean not null default true,
    duration_minutes integer not null check (duration_minutes between 1 and 1440),
    pattern text not null check (
        pattern in ('weekly', 'biweekly', 'monthly', 'manual')
    ),
    monthly_ordinal integer,
    primary key (campaign_id, effective_date),
    check (
        (pattern = 'monthly' and monthly_ordinal in (-1, 1, 2, 3, 4, 5))
        or (pattern <> 'monthly' and monthly_ordinal is null)
    )
);

create table content (
    campaign_id text not null references campaign (id),
    number integer not null check (number between 0 and 100000),
    title text,
    teaser text,
    title_manual boolean not null default false,
    teaser_manual boolean not null default false,
    primary key (campaign_id, number)
);

insert into content (campaign_id, number)
select campaign_id, number
from slot
where number is not null;

create table attendance (
    campaign_id text not null references campaign (id),
    slot_id text not null,
    cast_member_id text not null,
    status text not null default 'in'
        check (status in ('in', 'out')),
    shared_reason text check (
        shared_reason is null or (
            char_length(shared_reason) between 1 and 2000
            and shared_reason = btrim(shared_reason)
        )
    ),
    private_reason text check (
        private_reason is null or (
            char_length(private_reason) between 1 and 2000
            and private_reason = btrim(private_reason)
        )
    ),
    reason_author_id text check (
        reason_author_id is null
        or char_length(reason_author_id) between 1 and 128
    ),
    reason_shared boolean not null default false,
    notes text check (
        notes is null or (
            char_length(notes) between 1 and 10000
            and notes = btrim(notes)
        )
    ),
    updated_by text check (
        updated_by is null
        or char_length(updated_by) between 1 and 128
    ),
    updated_at timestamptz not null default now(),
    primary key (campaign_id, slot_id, cast_member_id),
    foreign key (campaign_id, slot_id) references slot (campaign_id, id),
    foreign key (campaign_id, cast_member_id) references cast_member (campaign_id, id)
);

create table api_key (
    id text primary key check (char_length(id) between 1 and 128),
    name text not null default '' check (char_length(name) <= 200),
    token_hash text not null unique check (token_hash ~ '^[0-9a-f]{64}$'),
    scopes jsonb not null check (
        jsonb_typeof(scopes) = 'array'
        and jsonb_array_length(scopes) between 1 and 5
        and '["schedule:read","workflow:read","processing:write","notes:write","content:write"]'::jsonb @> scopes
    ),
    created_at timestamptz not null default now(),
    expires_at timestamptz,
    revoked_at timestamptz,
    rotated_at timestamptz
);

create table discord_interaction_receipt (
    interaction_id text primary key check (char_length(interaction_id) between 1 and 128),
    payload_digest text not null check (payload_digest ~ '^[0-9a-f]{64}$'),
    response jsonb not null check (jsonb_typeof(response) = 'object'),
    created_at timestamptz not null default now()
);

create table notification_intent (
    idempotency_id text primary key check (char_length(idempotency_id) between 1 and 128),
    campaign_id text not null references campaign (id),
    kind text not null check (
        kind in ('attendance', 'attendance_redaction', 'upcoming_24h', 'upcoming_1h', 'weekly_digest')
    ),
    route_scope text not null check (route_scope in ('campaign', 'global')),
    guild_id text not null check (char_length(guild_id) between 1 and 64),
    channel_id text not null check (char_length(channel_id) between 1 and 64),
    gm_id text not null default '' check (char_length(gm_id) <= 128),
    slot_id text check (slot_id is null or char_length(slot_id) between 1 and 128),
    cast_member_id text check (cast_member_id is null or char_length(cast_member_id) between 1 and 128),
    status text check (status is null or status in ('in', 'out')),
    created_at timestamptz not null default now(),
    check (
        kind not in ('attendance', 'attendance_redaction')
        or (slot_id is not null and cast_member_id is not null and route_scope = 'campaign')
    ),
    foreign key (campaign_id, slot_id) references slot (campaign_id, id),
    foreign key (campaign_id, cast_member_id) references cast_member (campaign_id, id)
);

create table discord_guild (
    guild_id text primary key check (guild_id ~ '^[0-9]{17,20}$'),
    channel_id text not null check (channel_id ~ '^[0-9]{17,20}$'),
    timezone text not null check (char_length(timezone) between 1 and 64),
    digest_hour integer not null check (digest_hour between 0 and 23),
    updated_by text not null references account (id),
    updated_at timestamptz not null default now()
);

create table discord_preference (
    account_id text primary key references account (id),
    dm_opt_in boolean not null default false,
    updated_at timestamptz not null default now()
);

create table notification_job (
    idempotency_id text primary key check (char_length(idempotency_id) between 1 and 128),
    campaign_id text references campaign (id),
    kind text not null check (
        kind in ('attendance', 'attendance_redaction', 'upcoming_24h', 'upcoming_1h', 'weekly_digest')
    ),
    route_scope text not null check (route_scope in ('campaign', 'global')),
    guild_id text not null check (char_length(guild_id) between 1 and 64),
    channel_id text not null check (char_length(channel_id) between 1 and 64),
    gm_id text not null default '' check (char_length(gm_id) <= 128),
    slot_id text check (slot_id is null or char_length(slot_id) between 1 and 128),
    cast_member_id text check (cast_member_id is null or char_length(cast_member_id) between 1 and 128),
    attendance_status text check (attendance_status is null or attendance_status in ('in', 'out')),
    payload jsonb not null default '{}'::jsonb check (jsonb_typeof(payload) = 'object'),
    state text not null default 'pending' check (
        state in ('pending', 'claimed', 'partial', 'sent', 'failed', 'held', 'cancelled')
    ),
    created_at timestamptz not null default now(),
    updated_at timestamptz not null default now(),
    check (
        kind not in ('attendance', 'attendance_redaction')
        or (
            campaign_id is not null
            and slot_id is not null
            and cast_member_id is not null
            and route_scope = 'campaign'
        )
    ),
    foreign key (campaign_id, slot_id) references slot (campaign_id, id),
    foreign key (campaign_id, cast_member_id) references cast_member (campaign_id, id)
);

create table notification_delivery (
    job_id text not null references notification_job (idempotency_id),
    destination_kind text not null check (destination_kind in ('channel', 'dm')),
    destination_id text not null check (char_length(destination_id) between 1 and 128),
    state text not null default 'pending' check (
        state in ('pending', 'claimed', 'sent', 'failed', 'held', 'skipped')
    ),
    attempts integer not null default 0 check (attempts >= 0),
    claim_token text check (claim_token is null or char_length(claim_token) between 1 and 128),
    claimed_at timestamptz,
    message_id text check (message_id is null or char_length(message_id) between 1 and 128),
    error_code text check (error_code is null or char_length(error_code) between 1 and 100),
    updated_at timestamptz not null default now(),
    primary key (job_id, destination_kind, destination_id),
    check ((state = 'claimed') = (claim_token is not null)),
    check (state <> 'sent' or message_id is not null)
);

create table notification_redaction_target (
    redaction_job_id text not null references notification_job (idempotency_id),
    target_job_id text not null references notification_job (idempotency_id),
    channel_id text not null check (char_length(channel_id) between 1 and 64),
    message_id text not null check (char_length(message_id) between 1 and 128),
    state text not null default 'pending' check (
        state in ('pending', 'claimed', 'sent', 'failed', 'held', 'skipped')
    ),
    attempts integer not null default 0 check (attempts >= 0),
    claim_token text check (claim_token is null or char_length(claim_token) between 1 and 128),
    claimed_at timestamptz,
    error_code text check (error_code is null or char_length(error_code) between 1 and 100),
    updated_at timestamptz not null default now(),
    primary key (redaction_job_id, target_job_id),
    check ((state = 'claimed') = (claim_token is not null))
);

insert into notification_job (
    idempotency_id, campaign_id, kind, route_scope, guild_id, channel_id,
    gm_id, slot_id, cast_member_id, attendance_status, payload, state
)
select idempotency_id, campaign_id, kind, route_scope, guild_id, channel_id,
    gm_id, slot_id, cast_member_id, status, '{}'::jsonb, 'pending'
from notification_intent
on conflict (idempotency_id) do nothing;

insert into notification_delivery (job_id, destination_kind, destination_id)
select idempotency_id, 'channel', channel_id
from notification_job
on conflict (job_id, destination_kind, destination_id) do nothing;
