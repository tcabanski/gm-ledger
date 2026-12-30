-- SPDX-License-Identifier: GPL-3.0-or-later

alter table login_session
    add column mode text not null default 'normal'
        check (mode in ('normal', 'player', 'acting')),
    add column acting_account_id text references account (id),
    add constraint login_session_acting_target_check
        check ((mode = 'acting') = (acting_account_id is not null));

alter table oauth_state
    add column player_mode boolean not null default false;

alter table campaign
    add column gm_id text references account (id);

update campaign
set gm_id = owner_id;

create table acting_audit (
    id bigint generated always as identity primary key,
    real_account_id text not null references account (id),
    effective_account_id text not null references account (id),
    action text not null check (char_length(action) between 1 and 100),
    recorded_at timestamptz not null default now()
);
