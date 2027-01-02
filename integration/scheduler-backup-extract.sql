-- SPDX-License-Identifier: GPL-3.0-or-later
-- Offline extraction for scheduler-import backup rehearsal.
-- Run only against a trusted restored offline SOURCE database copy reachable
-- through a Unix socket with listen_addresses = '':
--   psql -XqAt -v ON_ERROR_STOP=1 \
--     -v snapshot_at=2026-01-01T00:00:00Z \
--     -v sandbox_env=synthetic-example \
--     -f integration/scheduler-backup-extract.sql
-- The output is one bounded JSON document; no dump, config or credentials.

BEGIN READ ONLY;
SET LOCAL TIME ZONE 'UTC';
SET LOCAL statement_timeout = '30s';
SET LOCAL lock_timeout = '5s';
SET LOCAL ledger_extract.sandbox_env = :'sandbox_env';
SET LOCAL ledger_extract.snapshot_at = :'snapshot_at';

DO $guard$
DECLARE
  v_env text := coalesce(current_setting('ledger_extract.sandbox_env', true), '');
  v_snapshot text := coalesce(current_setting('ledger_extract.snapshot_at', true), '');
  v_pin text;
  v_migrations text[];
BEGIN
  IF v_env !~ '^synthetic-[a-z0-9-]{1,40}$' THEN
    RAISE EXCEPTION 'invalid sandbox_env';
  END IF;
  IF v_snapshot !~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$' THEN
    RAISE EXCEPTION 'invalid snapshot_at';
  END IF;
  PERFORM v_snapshot::timestamptz;

  IF coalesce((SELECT setting FROM pg_settings WHERE name = 'listen_addresses'), '') <> ''
     OR inet_server_addr() IS NOT NULL THEN
    RAISE EXCEPTION 'source database must be socket-only offline copy';
  END IF;

  IF EXISTS (
    SELECT 1
      FROM "_prisma_migrations"
     WHERE finished_at IS NULL AND rolled_back_at IS NULL
  ) THEN
    RAISE EXCEPTION 'in-progress or failed migration row';
  END IF;

  v_migrations := coalesce((
    SELECT array_agg(migration_name::text ORDER BY migration_name)
      FROM "_prisma_migrations"
     WHERE finished_at IS NOT NULL AND rolled_back_at IS NULL
  ), ARRAY[]::text[]);

  IF v_migrations = ARRAY[
    '20261216000000_init',
    '20261218000000_discord_scheduler',
    '20261221000000_chronicler_companion'
  ]::text[] THEN
    v_pin := '90a4ed8047d89ede3b0a17e0453b516b96aaea41';
  ELSIF v_migrations = ARRAY[
    '20261216000000_init',
    '20261218000000_discord_scheduler',
    '20261221000000_chronicler_companion',
    '20261227000000_act_as'
  ]::text[] THEN
    v_pin := 'efbba72d07c04d04c9081a1f47b106ef73111da8';
  ELSE
    RAISE EXCEPTION 'unexpected successful migration set';
  END IF;
  PERFORM set_config('ledger_extract.source_pin', v_pin, true);

  IF EXISTS (SELECT 1 FROM "Absence") THEN
    RAISE EXCEPTION 'Absence must be empty';
  END IF;

  IF EXISTS (
    SELECT 1 FROM "Campaign"
     WHERE "settings" IS NOT NULL
       AND jsonb_typeof("settings"::jsonb) <> 'object'
  ) THEN
    RAISE EXCEPTION 'Campaign settings must be an object';
  END IF;
  IF EXISTS (
    SELECT 1
      FROM "Campaign" c,
           LATERAL jsonb_object_keys(c."settings"::jsonb) AS k
     WHERE c."settings" IS NOT NULL
       AND k NOT IN (
         'mode', 'updateNextTitle', 'updateNextTeaser', 'foundryPosting',
         'prepDelivery', 'notesDelivery', 'titlePrefix', 'generateTeaser', 'fixedTeaser',
         'obsidianFolder', 'documentFolder', 'foundryWorld', 'guildId',
         'schedulingChannelId', 'notesChannelId', 'recordingChannelId'
       )
  ) THEN
    RAISE EXCEPTION 'unknown Campaign settings key';
  END IF;

  IF EXISTS (SELECT 1 FROM "Slot" WHERE "processStatus" IS DISTINCT FROM 'pending') THEN
    RAISE EXCEPTION 'Slot processStatus must be pending';
  END IF;
  IF EXISTS (SELECT 1 FROM "Slot" WHERE "attempts" IS DISTINCT FROM 0) THEN
    RAISE EXCEPTION 'Slot attempts must be zero';
  END IF;
  IF EXISTS (
    SELECT 1 FROM "Slot"
     WHERE "retryRequestedAt" IS NOT NULL
        OR "retryClaimedAt" IS NOT NULL
        OR coalesce("progressSequence", 0) <> 0
        OR "progressStage" IS NOT NULL
        OR "progressState" IS NOT NULL
        OR "lastError" IS NOT NULL
        OR "reason" IS NOT NULL
        OR "processUpdatedAt" IS NOT NULL
  ) THEN
    RAISE EXCEPTION 'Slot retry, progress, lastError, reason or processUpdatedAt must be empty';
  END IF;

  IF EXISTS (
    SELECT 1 FROM "Slot" s
     WHERE s."timeOverride" IS NOT NULL
       AND (
         to_char(s."timeOverride" AT TIME ZONE s."timezone", 'HH24:MI')
           IS DISTINCT FROM to_char(s."startsAt" AT TIME ZONE s."timezone", 'HH24:MI')
         OR date_trunc('minute', s."timeOverride" AT TIME ZONE 'UTC')
           IS DISTINCT FROM date_trunc('minute', s."startsAt" AT TIME ZONE 'UTC')
       )
  ) THEN
    RAISE EXCEPTION 'Slot timeOverride inconsistent with startsAt';
  END IF;
END
$guard$;

WITH campaigns AS (
  SELECT coalesce(jsonb_agg(jsonb_build_object(
    'id', c."id",
    'name', c."name",
    'shortName', coalesce(c."shortName", ''),
    'system', coalesce(c."system", ''),
    'description', coalesce(c."description", ''),
    'status', c."status",
    'statusAt', to_char(
      current_setting('ledger_extract.snapshot_at')::timestamptz AT TIME ZONE 'UTC',
      'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
    'startNumber', coalesce(c."startNumber", 1),
    'gmId', c."gmId",
    'settings', jsonb_strip_nulls(coalesce(c."settings"::jsonb, '{}'::jsonb))
  ) ORDER BY c."id" COLLATE "C"), '[]'::jsonb) AS rows
  FROM "Campaign" c
),
cast_members AS (
  -- Source CastMember only has boolean retired; normalizer requires retiredAt
  -- when true, so use the extraction snapshot instant as a conservative value.
  SELECT coalesce(jsonb_agg(jsonb_build_object(
    'id', m."id",
    'campaignId', m."campaignId",
    'character', m."characterName",
    'discordId', m."discordId",
    'discordName', m."discordName",
    'realName', m."realName",
    'isGm', coalesce(m."isGm", false),
    'companions', coalesce(m."companions", '[]'::jsonb),
    'retired', coalesce(m."retired", false),
    'retiredAt', CASE WHEN coalesce(m."retired", false) THEN to_char(
      current_setting('ledger_extract.snapshot_at')::timestamptz AT TIME ZONE 'UTC',
      'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') ELSE NULL END
  ) ORDER BY m."campaignId" COLLATE "C", m."id" COLLATE "C"), '[]'::jsonb) AS rows
  FROM "CastMember" m
),
rules AS (
  SELECT coalesce(jsonb_agg(jsonb_build_object(
    'id', r."id",
    'campaignId', r."campaignId",
    'effective', to_jsonb(r."effective") #>> '{}',
    'firstDate', to_jsonb(r."firstDate") #>> '{}',
    'localTime', r."localTime",
    'timezone', r."timezone",
    'honorsDst', r."honorsDst",
    'duration', r."duration",
    'pattern', r."pattern",
    'ordinal', r."ordinal"
  ) ORDER BY r."campaignId" COLLATE "C", r."effective", r."id" COLLATE "C"), '[]'::jsonb) AS rows
  FROM "Rule" r
),
slots AS (
  SELECT coalesce(jsonb_agg(jsonb_build_object(
    'id', s."id",
    'campaignId', s."campaignId",
    'date', to_jsonb(s."date") #>> '{}',
    'timezone', s."timezone",
    'startAt', to_char(
      s."startsAt" AT TIME ZONE 'UTC',
      'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
    'duration', s."duration",
    'durationOverride', s."durationOverride",
    'timeOverride', CASE WHEN s."timeOverride" IS NULL THEN NULL ELSE to_char(
      s."timeOverride" AT TIME ZONE s."timezone",
      'HH24:MI') END,
    'extra', coalesce(s."extra", false),
    'sessionZero', coalesce(s."sessionZero", false),
    'cancelled', coalesce(s."cancelled", false),
    'skipped', coalesce(s."skipped", false),
    'number', s."number"
  ) ORDER BY s."campaignId" COLLATE "C", s."startsAt", s."id" COLLATE "C"), '[]'::jsonb) AS rows
  FROM "Slot" s
),
contents AS (
  SELECT coalesce(jsonb_agg(jsonb_build_object(
    'campaignId', t."campaignId",
    'number', t."number",
    'title', t."title",
    'teaser', t."teaser",
    'titleManual', coalesce(t."titleManual", false),
    'teaserManual', coalesce(t."teaserManual", false)
  ) ORDER BY t."campaignId" COLLATE "C", t."number"), '[]'::jsonb) AS rows
  FROM "Content" t
)
SELECT jsonb_build_object(
  'schemaVersion', 1,
  'source', jsonb_build_object(
    'name', 'gm-scheduler',
    'version', current_setting('ledger_extract.source_pin'),
    'pin', current_setting('ledger_extract.source_pin')
  ),
  'environment', current_setting('ledger_extract.sandbox_env'),
  'campaigns', (SELECT rows FROM campaigns),
  'castMembers', (SELECT rows FROM cast_members),
  'rules', (SELECT rows FROM rules),
  'slots', (SELECT rows FROM slots),
  'contents', (SELECT rows FROM contents),
  'absences', '[]'::jsonb
)::text;

COMMIT;
