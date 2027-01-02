// SPDX-License-Identifier: GPL-3.0-or-later

import React, { useCallback, useEffect, useId, useMemo, useState } from 'react';

export class ScheduleActionError extends Error {
  constructor(status, code) {
    super(code || `HTTP ${status}`);
    this.name = 'ScheduleActionError';
    this.status = status;
    this.code = code;
  }
}

export async function scheduleRequest(path, { method = 'GET', body, csrf, revision, signal } = {}) {
  const headers = { Accept: 'application/json' };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  if (csrf) headers['X-CSRF-Token'] = csrf;
  if (revision !== undefined) headers['If-Match'] = `"${revision}"`;
  const response = await fetch(path, {
    method,
    headers,
    signal,
    credentials: 'same-origin',
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  let data = null;
  const text = await response.text();
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = null;
    }
  }
  if (!response.ok) {
    throw new ScheduleActionError(
      response.status,
      data && typeof data.error === 'string' ? data.error : '',
    );
  }
  return data;
}

export function actionErrorMessage(err) {
  if (!(err instanceof ScheduleActionError)) {
    return 'Network error. Check your connection and try again.';
  }
  if (err.status === 401) return 'Your session has ended. Sign in again to continue.';
  if (err.status === 403) return 'Access denied. You do not have permission to do that.';
  if (err.status === 404) return 'That schedule item was not found. It may have been removed.';
  const messages = {
    stale_revision: 'This schedule changed since it was loaded. Your draft is still here. Reload the latest schedule before trying again.',
    stale_preview: 'The restore preview is stale because the schedule changed. Request a fresh preview before restoring.',
    invalid_if_match: 'The schedule revision is invalid. Reload the latest schedule before trying again.',
    slot_conflict: 'That change conflicts with the current schedule. The session may be locked, started, cancelled, or the timing may be invalid.',
    invalid_transition: 'That action is not allowed for the campaign’s current status.',
    cast_conflict: 'That cast change conflicts with an active cast member. Character, Discord ID, and Discord name must be unique among active cast.',
    gm_reserved: 'The GM seat follows the campaign GM assignment and cannot be edited here.',
    settings_conflict: 'That settings change conflicts with another campaign routing change. Check the Discord channels and document folder, then try again.',
    start_number_locked: 'Start number cannot be changed after sessions exist.',
    rule_required: 'Add and save a recurrence rule in Recurrence rule before launching the campaign.',
    workflow_required: 'Save Campaign settings before activating: full processing and notes delivery are required.',
    notes_delivery_required: 'Save Campaign settings with notes delivery enabled before activating again.',
    guild_required: 'Add the Discord server (guild) ID in Campaign settings, save settings, then activate again.',
    voice_route_required: 'Add the recording voice channel ID in Campaign settings, save settings, then activate again.',
    text_route_required: 'Add the scheduling channel ID in Campaign settings, save settings, then activate again.',
    notes_route_required: 'Add the session recap (notes) channel ID in Campaign settings, save settings, then activate again.',
    route_conflict: 'The recording voice channel ID must be different from the scheduling and session recap channel IDs. Update Campaign settings, save, then try again.',
    gm_required: 'Assign a valid GM account under Campaign metadata, save metadata, then try again.',
    cast_required: 'Add the GM seat and at least one player under Configure cast, then try again.',
    schedule_required: 'Add a recurrence rule or a future one-off session date before activating.',
    folder_required: 'Choose an available document folder under Campaign settings, save, then try again.',
    folder_unavailable: 'That document folder is not available to the worker. Refresh folders, choose an available folder under Campaign settings, save, then try again.',
    worker_offline: 'The document worker is offline. Reconnect the worker, refresh folders, save Campaign settings, then activate again.',
    invalid_folder: 'Choose an exact available folder from the document folder list, then save Campaign settings again. Your draft is still here.',
    folder_conflict: 'That document folder is already assigned to another campaign. Choose a different folder under Campaign settings. Your draft is still here.',
    calendar_binding_required: 'Calendar posting needs both a calendar ID and a calendar series ID. Fill both under Campaign settings or turn calendar posting off.',
    invalid_request: 'Check the form values and try again.',
    forbidden: 'Access denied. You do not have permission to do that.',
    unauthorized: 'Your session has ended. Sign in again to continue.',
    not_found: 'That schedule item was not found. It may have been removed.',
  };
  if (err.code && messages[err.code]) return messages[err.code];
  if (err.status === 409) return 'That change conflicts with the saved schedule.';
  if (err.status === 422) return 'Check the form values and try again.';
  return `The schedule request failed (${err.status}). Try again.`;
}

export function needsReload(err) {
  return (
    err instanceof ScheduleActionError &&
    (err.code === 'stale_revision' ||
      err.code === 'stale_preview' ||
      err.code === 'invalid_if_match')
  );
}

function campaignPatch(data) {
  if (!data || typeof data !== 'object') return null;
  const patch = {};
  for (const key of [
    'id',
    'name',
    'shortName',
    'system',
    'description',
    'status',
    'statusAt',
    'startNumber',
    'gmId',
    'revision',
  ]) {
    if (Object.hasOwn(data, key)) patch[key] = data[key];
  }
  return typeof patch.id === 'string' && typeof patch.revision === 'number' ? patch : null;
}

export function isScheduleAdminUser(me) {
  return Boolean(
    me &&
      me.mode === 'normal' &&
      me.liveGrant &&
      me.operator &&
      me.account?.operator,
  );
}

export function canManageSchedule(campaign, me) {
  if (!campaign || !me) return false;
  if (isScheduleAdminUser(me)) return true;
  if (me.mode === 'player') return false;
  const accountId = me.account?.id || me.effectiveAccountId || '';
  return Boolean(accountId && campaign.gmId && accountId === campaign.gmId);
}

function localZone() {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC';
  } catch {
    return 'UTC';
  }
}

function zoneParts(start, timezone) {
  if (!start || !timezone) return null;
  const date = new Date(start);
  if (Number.isNaN(date.getTime())) return null;
  try {
    const parts = new Intl.DateTimeFormat('en-GB', {
      timeZone: timezone,
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      hourCycle: 'h23',
    }).formatToParts(date);
    const get = (type) => (parts.find((part) => part.type === type)?.value || '');
    return {
      date: `${get('year')}-${get('month')}-${get('day')}`,
      time: `${get('hour')}:${get('minute')}`,
    };
  } catch {
    return null;
  }
}

function slotLocalTime(slot) {
  return (
    zoneParts(slot.start, slot.timezone)?.time ||
    slot.timeOverride ||
    (typeof slot.start === 'string' && slot.start.length >= 16 ? slot.start.slice(11, 16) : '')
  );
}

function numberLabel(number) {
  return number === null || number === undefined ? 'Unnumbered' : `Session ${number}`;
}

function slotName(slot) {
  if (slot.sessionZero) return 'Session 0';
  if (slot.number !== null && slot.number !== undefined) return `Session ${slot.number}`;
  if (slot.skipped) return 'Skipped session';
  if (slot.cancelled) return 'Cancelled session';
  if (slot.extra) return 'Extra session';
  return 'Unnumbered session';
}

function todayDate() {
  return new Date().toISOString().slice(0, 10);
}

export function ReloadAlert({ message, conflict, onReloadLatest }) {
  if (!message) return null;
  return (
    <div role="alert" className="error">
      <p>{message}</p>
      {conflict && (
        <button type="button" onClick={onReloadLatest}>
          Reload latest schedule
        </button>
      )}
    </div>
  );
}

function ruleFormFromRule(rule) {
  return {
    effective: rule.effective || todayDate(),
    firstDate: rule.firstDate || rule.effective || todayDate(),
    localTime: rule.localTime || '19:00',
    timezone: rule.timezone || 'UTC',
    honorsDst: rule.honorsDst !== false,
    pattern: rule.pattern || 'weekly',
    monthlyOrdinal: String(rule.monthlyOrdinal ?? 1),
    duration: String(rule.duration ?? 180),
  };
}

function emptyRuleForm() {
  return ruleFormFromRule({});
}

function RulePanel({ campaign, me, csrf, onUnauthorized, onCampaignPatch, onReloadLatest }) {
  const canManage = canManageSchedule(campaign, me);
  const [loadState, setLoadState] = useState({ loading: true, error: '' });
  const [rules, setRules] = useState([]);
  const [form, setForm] = useState(emptyRuleForm);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const [conflict, setConflict] = useState(false);
  const [status, setStatus] = useState('');

  const loadRules = useCallback(
    async (signal) => {
      setLoadState({ loading: true, error: '' });
      try {
        const data = await scheduleRequest(
          `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}/rules`,
          { signal },
        );
        const list = (Array.isArray(data) ? [...data] : []).sort((a, b) =>
          (a.effective || '').localeCompare(b.effective || ''),
        );
        setRules(list);
        setForm(list.length > 0 ? ruleFormFromRule(list[list.length - 1]) : emptyRuleForm());
        setLoadState({ loading: false, error: '' });
      } catch (err) {
        if (err?.name === 'AbortError') return;
        if (err instanceof ScheduleActionError && err.status === 401) {
          onUnauthorized();
          return;
        }
        setLoadState({ loading: false, error: actionErrorMessage(err) });
      }
    },
    [campaign.id, onUnauthorized],
  );

  useEffect(() => {
    const controller = new AbortController();
    loadRules(controller.signal);
    return () => controller.abort();
  }, [loadRules]);

  const locked = !canManage || campaign.status === 'ended';
  const formDisabled = locked || saving || loadState.loading || conflict;

  function update(field, value) {
    setForm((previous) => ({ ...previous, [field]: value }));
  }

  async function handleSubmit(event) {
    event.preventDefault();
    if (formDisabled) return;
    setSaving(true);
    setError('');
    setConflict(false);
    setStatus('');
    const body = {
      effective: form.effective,
      firstDate: form.firstDate,
      localTime: form.localTime,
      timezone: form.timezone.trim(),
      honorsDst: Boolean(form.honorsDst),
      pattern: form.pattern,
      duration: Number(form.duration),
    };
    if (form.pattern === 'monthly') body.monthlyOrdinal = Number(form.monthlyOrdinal);
    try {
      const data = await scheduleRequest(
        `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}/rules`,
        { method: 'PUT', body, csrf, revision: campaign.revision },
      );
      const patch = campaignPatch(data);
      if (patch) onCampaignPatch(patch);
      const savedRule = { ...body };
      if (savedRule.pattern !== 'monthly') delete savedRule.monthlyOrdinal;
      setRules((previous) => {
        const next = previous.filter((rule) => rule.effective !== savedRule.effective);
        next.push(savedRule);
        return next.sort((a, b) => (a.effective || '').localeCompare(b.effective || ''));
      });
      setStatus('Recurrence rule saved.');
    } catch (err) {
      if (err instanceof ScheduleActionError && err.status === 401) {
        onUnauthorized();
        return;
      }
      if (needsReload(err)) setConflict(true);
      setError(actionErrorMessage(err));
    } finally {
      setSaving(false);
    }
  }

  return (
    <section className="schedule-action" aria-labelledby={`rule-heading-${campaign.id}`}>
      <h3 id={`rule-heading-${campaign.id}`}>Recurrence rule</h3>
      {!canManage && (
        <p className="hint">
          Only the assigned GM or a live normal super administrator can change recurrence rules.
        </p>
      )}
      {campaign.status === 'ended' && (
        <p className="hint">Ended campaigns cannot change their recurrence rule.</p>
      )}
      {loadState.loading && <p role="status">Loading recurrence rules…</p>}
      {loadState.error && (
        <div role="alert" className="error">
          <p>{loadState.error}</p>
          <button type="button" onClick={() => loadRules()}>
            Retry rules
          </button>
        </div>
      )}
      {!loadState.loading && !loadState.error && rules.length > 0 && (
        <ul className="schedule-rule-list" aria-label="Saved recurrence rules">
          {rules.map((rule) => (
            <li key={rule.effective}>
              {rule.effective}: {rule.pattern}
              {rule.pattern === 'monthly'
                ? ` (${rule.monthlyOrdinal === -1 ? 'last' : rule.monthlyOrdinal})`
                : ''},{' '}
              {rule.localTime} {rule.timezone}, {rule.duration} min{' '}
              <button
                type="button"
                onClick={() => {
                  setForm(ruleFormFromRule(rule));
                  setError('');
                  setConflict(false);
                  setStatus(`Loaded rule effective ${rule.effective}.`);
                }}
                disabled={saving}
                aria-label={`Edit rule effective ${rule.effective}`}
              >
                Edit
              </button>
            </li>
          ))}
        </ul>
      )}
      {!loadState.loading && !loadState.error && (
        <form onSubmit={handleSubmit} aria-label="Recurrence rule form">
          <div className="schedule-action-grid">
            <div className="field">
              <label htmlFor="rule-effective">Effective date</label>
              <input
                id="rule-effective"
                type="date"
                value={form.effective}
                onChange={(event) => update('effective', event.target.value)}
                disabled={formDisabled}
                required
              />
            </div>
            <div className="field">
              <label htmlFor="rule-first-date">First occurrence date</label>
              <input
                id="rule-first-date"
                type="date"
                value={form.firstDate}
                onChange={(event) => update('firstDate', event.target.value)}
                disabled={formDisabled}
                required
              />
            </div>
            <div className="field">
              <label htmlFor="rule-local-time">Local time</label>
              <input
                id="rule-local-time"
                type="time"
                value={form.localTime}
                onChange={(event) => update('localTime', event.target.value)}
                disabled={formDisabled}
                required
              />
            </div>
            <div className="field">
              <label htmlFor="rule-timezone">Timezone</label>
              <input
                id="rule-timezone"
                type="text"
                value={form.timezone}
                onChange={(event) => update('timezone', event.target.value)}
                disabled={formDisabled}
                maxLength={64}
                placeholder="America/Chicago"
                required
              />
            </div>
            <div className="field">
              <label htmlFor="rule-pattern">Pattern</label>
              <select
                id="rule-pattern"
                value={form.pattern}
                onChange={(event) => update('pattern', event.target.value)}
                disabled={formDisabled}
              >
                <option value="weekly">Weekly</option>
                <option value="biweekly">Biweekly</option>
                <option value="monthly">Monthly</option>
                <option value="manual">Manual</option>
              </select>
            </div>
            {form.pattern === 'monthly' && (
              <div className="field">
                <label htmlFor="rule-ordinal">Monthly ordinal</label>
                <select
                  id="rule-ordinal"
                  value={form.monthlyOrdinal}
                  onChange={(event) => update('monthlyOrdinal', event.target.value)}
                  disabled={formDisabled}
                >
                  <option value="1">First</option>
                  <option value="2">Second</option>
                  <option value="3">Third</option>
                  <option value="4">Fourth</option>
                  <option value="5">Fifth</option>
                  <option value="-1">Last</option>
                </select>
              </div>
            )}
            <div className="field">
              <label htmlFor="rule-duration">Duration (minutes)</label>
              <input
                id="rule-duration"
                type="number"
                min={1}
                max={1440}
                step={1}
                value={form.duration}
                onChange={(event) => update('duration', event.target.value)}
                disabled={formDisabled}
                required
              />
            </div>
          </div>
          <label className="schedule-choice">
            <input
              type="checkbox"
              checked={Boolean(form.honorsDst)}
              onChange={(event) => update('honorsDst', event.target.checked)}
              disabled={formDisabled}
            />
            Honor daylight saving time
          </label>
          {error && (
            <ReloadAlert message={error} conflict={conflict} onReloadLatest={onReloadLatest} />
          )}
          {status && (
            <p role="status" className="status">
              {status}
            </p>
          )}
          <div className="actions">
            <button type="submit" disabled={formDisabled}>
              {saving ? 'Saving…' : 'Save rule'}
            </button>
          </div>
        </form>
      )}
    </section>
  );
}

const STATUS_LABELS = {
  setup: 'Setup',
  active: 'Active',
  paused: 'Paused',
  ended: 'Ended',
};

function lifecycleOptions(status) {
  const launch = {
    action: 'launch',
    label: 'Launch campaign',
    confirmLabel: 'Confirm launch',
    text: 'Launch this campaign? It will become Active and generated sessions can be scheduled.',
  };
  const pause = {
    action: 'pause',
    label: 'Pause campaign',
    confirmLabel: 'Confirm pause',
    text: 'Pause this campaign? It stays Paused until it is activated again.',
  };
  const activate = {
    action: 'activate',
    label: 'Activate campaign',
    confirmLabel: 'Confirm activate',
    text: 'Activate this campaign? It will return to Active.',
  };
  const end = {
    action: 'end',
    label: 'End campaign',
    confirmLabel: 'Confirm end',
    text: 'End this campaign? This is permanent and cannot be undone.',
  };
  if (status === 'setup') return [launch, end];
  if (status === 'active') return [pause, end];
  if (status === 'paused') return [activate, end];
  return [];
}

function LifecyclePanel({ campaign, csrf, onUnauthorized, onCampaignPatch, onReloadLatest }) {
  const [confirmAction, setConfirmAction] = useState('');
  const [busyAction, setBusyAction] = useState('');
  const [error, setError] = useState('');
  const [conflict, setConflict] = useState(false);
  const [status, setStatus] = useState('');
  const options = lifecycleOptions(campaign.status);
  const pending = busyAction !== '';
  const confirmDef = options.find((option) => option.action === confirmAction) || null;

  async function runAction(action) {
    if (pending || conflict) return;
    setBusyAction(action);
    setError('');
    setConflict(false);
    setStatus('');
    try {
      const data = await scheduleRequest(
        `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}/status`,
        { method: 'POST', body: { action }, csrf, revision: campaign.revision },
      );
      const patch = campaignPatch(data);
      if (patch) onCampaignPatch(patch);
      setConfirmAction('');
      setStatus(
        `Campaign is now ${STATUS_LABELS[patch?.status || data?.status] || 'updated'}.`,
      );
    } catch (err) {
      if (err instanceof ScheduleActionError && err.status === 401) {
        onUnauthorized();
        return;
      }
      if (needsReload(err)) setConflict(true);
      setError(actionErrorMessage(err));
    } finally {
      setBusyAction('');
    }
  }

  return (
    <section className="schedule-action" aria-labelledby={`lifecycle-heading-${campaign.id}`}>
      <h3 id={`lifecycle-heading-${campaign.id}`}>Campaign lifecycle</h3>
      <p className="hint">
        Current status: <strong>{STATUS_LABELS[campaign.status] || campaign.status}</strong>.
        Lifecycle changes are confirmed separately and do not save rule or session drafts.
      </p>
      {options.length === 0 ? (
        <p className="hint">Ended campaigns cannot change lifecycle status.</p>
      ) : (
        <div className="actions">
          {options.map((option) => (
            <button
              key={option.action}
              type="button"
              onClick={() => {
                setConfirmAction(option.action);
                setError('');
                setStatus('');
              }}
              disabled={pending || Boolean(conflict) || confirmAction === option.action}
            >
              {option.label}
            </button>
          ))}
        </div>
      )}
      {confirmDef && (
        <div className="confirm-box" role="group" aria-label={`Confirm ${confirmDef.label}`}>
          <p>{confirmDef.text}</p>
          <div className="actions">
            <button
              type="button"
              onClick={() => runAction(confirmDef.action)}
              disabled={pending || Boolean(conflict)}
            >
              {pending ? 'Working…' : confirmDef.confirmLabel}
            </button>
            <button type="button" onClick={() => setConfirmAction('')} disabled={pending}>
              Cancel
            </button>
          </div>
        </div>
      )}
      {error && <ReloadAlert message={error} conflict={conflict} onReloadLatest={onReloadLatest} />}
      {status && (
        <p role="status" className="status">
          {status}
        </p>
      )}
    </section>
  );
}

function AddSessionPanel({
  campaign,
  isAdmin,
  csrf,
  viewerTz,
  onUnauthorized,
  onRevision,
  onSlotsRefresh,
  onReloadLatest,
}) {
  const [form, setForm] = useState(() => ({
    date: '',
    localTime: '19:00',
    timezone: viewerTz || 'UTC',
    duration: '120',
    kind: 'oneOff',
    title: '',
    teaser: '',
  }));
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const [conflict, setConflict] = useState(false);
  const [status, setStatus] = useState('');
  const ended = campaign.status === 'ended';
  const disabled = ended || saving || Boolean(conflict);

  function update(field, value) {
    setForm((previous) => ({ ...previous, [field]: value }));
  }

  async function handleSubmit(event) {
    event.preventDefault();
    if (disabled) return;
    setSaving(true);
    setError('');
    setConflict(false);
    setStatus('');
    const body = {
      date: form.date,
      localTime: form.localTime,
      timezone: form.timezone.trim(),
      durationMinutes: Number(form.duration),
      sessionZero: form.kind === 'zero',
      oneOff: form.kind === 'oneOff',
    };
    if (isAdmin && form.title.trim()) body.title = form.title;
    if (isAdmin && form.teaser.trim()) body.teaser = form.teaser;
    try {
      const data = await scheduleRequest(
        `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}/slots`,
        { method: 'POST', body, csrf, revision: campaign.revision },
      );
      if (typeof data?.revision === 'number') onRevision(data.revision);
      onSlotsRefresh();
      setForm((previous) => ({ ...previous, date: '', title: '', teaser: '' }));
      setStatus('Session added.');
    } catch (err) {
      if (err instanceof ScheduleActionError && err.status === 401) {
        onUnauthorized();
        return;
      }
      if (needsReload(err)) setConflict(true);
      setError(actionErrorMessage(err));
    } finally {
      setSaving(false);
    }
  }

  return (
    <section className="schedule-action" aria-labelledby={`add-session-heading-${campaign.id}`}>
      <h3 id={`add-session-heading-${campaign.id}`}>Add one-off or Session 0</h3>
      {ended && <p className="hint">Ended campaigns cannot add sessions.</p>}
      <form onSubmit={handleSubmit} aria-label="Add one-off or Session 0 form">
        <div className="schedule-action-grid">
          <div className="field">
            <label htmlFor="add-session-date">Session date</label>
            <input
              id="add-session-date"
              type="date"
              value={form.date}
              onChange={(event) => update('date', event.target.value)}
              disabled={disabled}
              required
            />
          </div>
          <div className="field">
            <label htmlFor="add-session-time">Start time (local)</label>
            <input
              id="add-session-time"
              type="time"
              value={form.localTime}
              onChange={(event) => update('localTime', event.target.value)}
              disabled={disabled}
              required
            />
          </div>
          <div className="field">
            <label htmlFor="add-session-timezone">Timezone</label>
            <input
              id="add-session-timezone"
              type="text"
              value={form.timezone}
              onChange={(event) => update('timezone', event.target.value)}
              disabled={disabled}
              maxLength={64}
              placeholder="America/Chicago"
              required
            />
          </div>
          <div className="field">
            <label htmlFor="add-session-duration">Duration (minutes)</label>
            <input
              id="add-session-duration"
              type="number"
              min={1}
              max={1440}
              step={1}
              value={form.duration}
              onChange={(event) => update('duration', event.target.value)}
              disabled={disabled}
              required
            />
          </div>
          <div className="field">
            <label htmlFor="add-session-kind">Session type</label>
            <select
              id="add-session-kind"
              value={form.kind}
              onChange={(event) => update('kind', event.target.value)}
              disabled={disabled}
            >
              <option value="oneOff">One-off session</option>
              <option value="zero">Session 0</option>
            </select>
          </div>
          {isAdmin && (
            <div className="field">
              <label htmlFor="add-session-title">Title (optional)</label>
              <input
                id="add-session-title"
                type="text"
                value={form.title}
                onChange={(event) => update('title', event.target.value)}
                disabled={disabled}
                maxLength={200}
              />
            </div>
          )}
        </div>
        {isAdmin && (
          <div className="field">
            <label htmlFor="add-session-teaser">Teaser (optional)</label>
            <textarea
              id="add-session-teaser"
              value={form.teaser}
              onChange={(event) => update('teaser', event.target.value)}
              disabled={disabled}
              maxLength={10000}
              rows={3}
            />
          </div>
        )}
        <p className="hint">
          One-off sessions are extra sessions. Session 0 must start before regular sessions.
        </p>
        {!isAdmin && (
          <p className="hint">
            Session titles and teasers are content metadata; only a live normal super administrator
            can set them.
          </p>
        )}
        {error && <ReloadAlert message={error} conflict={conflict} onReloadLatest={onReloadLatest} />}
        {status && (
          <p role="status" className="status">
            {status}
          </p>
        )}
        <div className="actions">
          <button type="submit" disabled={disabled}>
            {saving ? 'Adding…' : 'Add session'}
          </button>
        </div>
      </form>
    </section>
  );
}

export function ScheduleManagement({
  campaign,
  me,
  csrf,
  viewerTz,
  onUnauthorized,
  onCampaignPatch,
  onRevision,
  onSlotsRefresh,
  onReloadLatest,
}) {
  const isAdmin = isScheduleAdminUser(me);
  return (
    <>
      <RulePanel
        campaign={campaign}
        me={me}
        csrf={csrf}
        onUnauthorized={onUnauthorized}
        onCampaignPatch={onCampaignPatch}
        onReloadLatest={onReloadLatest}
      />
      {isAdmin ? (
        <LifecyclePanel
          campaign={campaign}
          csrf={csrf}
          onUnauthorized={onUnauthorized}
          onCampaignPatch={onCampaignPatch}
          onReloadLatest={onReloadLatest}
        />
      ) : (
        <section className="schedule-action">
          <h3>Campaign lifecycle</h3>
          <p className="hint">
            Only a live normal super administrator can launch, pause, activate, or end a campaign.
          </p>
        </section>
      )}
      <AddSessionPanel
        campaign={campaign}
        isAdmin={isAdmin}
        csrf={csrf}
        viewerTz={viewerTz}
        onUnauthorized={onUnauthorized}
        onRevision={onRevision}
        onSlotsRefresh={onSlotsRefresh}
        onReloadLatest={onReloadLatest}
      />
    </>
  );
}

export function SlotRowActions({
  campaign,
  slot,
  allSlots,
  me,
  csrf,
  viewerTz,
  canEdit,
  onUnauthorized,
  onRevision,
  onSlotsRefresh,
  onReloadLatest,
}) {
  const prefix = useId();
  const isAdmin = isScheduleAdminUser(me);
  const [editOpen, setEditOpen] = useState(false);
  const [editForm, setEditForm] = useState({
    title: slot.title || '',
    teaser: slot.teaser || '',
    localTime: slotLocalTime(slot),
    duration: String(slot.duration ?? ''),
  });
  const [editSaving, setEditSaving] = useState(false);
  const [editError, setEditError] = useState('');
  const [editConflict, setEditConflict] = useState(false);
  const [editStatus, setEditStatus] = useState('');
  const [skipConfirm, setSkipConfirm] = useState(false);
  const [skipSaving, setSkipSaving] = useState(false);
  const [actionError, setActionError] = useState('');
  const [actionConflict, setActionConflict] = useState(false);
  const [actionStatus, setActionStatus] = useState('');
  const [preview, setPreview] = useState(null);
  const [previewLoading, setPreviewLoading] = useState(false);
  const [restoring, setRestoring] = useState(false);

  const ended = campaign.status === 'ended';
  const started = !(Date.parse(slot.start) > Date.now());
  const frozen = Boolean(slot.manual || slot.locked || slot.cancelled || slot.skipped || started);
  const editDisabled = ended || frozen;
  const skipDisabled =
    ended || started || Boolean(slot.manual || slot.locked || slot.cancelled);
  const restoreDisabled =
    ended ||
    !slot.skipped ||
    Boolean(slot.manual || slot.locked || slot.cancelled) ||
    (!isAdmin && started);
  const editDisabledReason = ended
    ? 'This campaign has ended, so sessions are read-only.'
    : frozen
      ? 'This session is read-only because it is started, skipped, locked, cancelled, or manual.'
      : '';
  const previewStale = Boolean(
    preview && (preview.revision !== campaign.revision || preview.slotId !== slot.id),
  );
  const slotMap = useMemo(
    () => new Map((Array.isArray(allSlots) ? allSlots : [slot]).map((item) => [item.id, item])),
    [allSlots, slot],
  );
  const orderedMoves = useMemo(() => {
    const moves = Array.isArray(preview?.moves) ? [...preview.moves] : [];
    return moves.sort((a, b) => {
      const slotA = slotMap.get(a.slotId);
      const slotB = slotMap.get(b.slotId);
      const byStart = String(slotA?.start || '').localeCompare(String(slotB?.start || ''));
      return byStart || String(a.slotId).localeCompare(String(b.slotId));
    });
  }, [preview, slotMap]);

  if (!canEdit) return null;

  function openEdit() {
    setEditForm({
      title: slot.title || '',
      teaser: slot.teaser || '',
      localTime: slotLocalTime(slot),
      duration: String(slot.duration ?? ''),
    });
    setEditOpen(true);
    setEditError('');
    setEditConflict(false);
    setEditStatus('');
  }

  async function handleEditSubmit(event) {
    event.preventDefault();
    if (editSaving || editDisabled || editConflict) return;
    setEditError('');
    setEditConflict(false);
    setEditStatus('');
    const patch = {};
    if (isAdmin && editForm.title !== (slot.title || '')) patch.title = editForm.title;
    if (isAdmin && editForm.teaser !== (slot.teaser || '')) patch.teaser = editForm.teaser;
    if (editForm.localTime !== slotLocalTime(slot)) {
      patch.localTime = editForm.localTime;
      patch.timezone = slot.timezone;
    }
    if (Number(editForm.duration) !== Number(slot.duration)) {
      patch.durationMinutes = Number(editForm.duration);
    }
    if (Object.keys(patch).length === 0) {
      setEditStatus('No changes to save.');
      return;
    }
    setEditSaving(true);
    try {
      const data = await scheduleRequest(
        `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}/slots/${encodeURIComponent(slot.id)}`,
        { method: 'PATCH', body: patch, csrf, revision: campaign.revision },
      );
      if (typeof data?.revision === 'number') onRevision(data.revision);
      onSlotsRefresh();
      setEditOpen(false);
      setEditStatus('Session saved.');
    } catch (err) {
      if (err instanceof ScheduleActionError && err.status === 401) {
        onUnauthorized();
        return;
      }
      if (needsReload(err)) setEditConflict(true);
      setEditError(actionErrorMessage(err));
    } finally {
      setEditSaving(false);
    }
  }

  async function handleSkip() {
    if (skipSaving || actionConflict) return;
    setSkipSaving(true);
    setActionError('');
    setActionConflict(false);
    setActionStatus('');
    try {
      const data = await scheduleRequest(
        `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}/slots/${encodeURIComponent(slot.id)}/skip`,
        { method: 'POST', csrf, revision: campaign.revision },
      );
      if (typeof data?.revision === 'number') onRevision(data.revision);
      onSlotsRefresh();
      setSkipConfirm(false);
      setActionStatus('Session skipped.');
    } catch (err) {
      if (err instanceof ScheduleActionError && err.status === 401) {
        onUnauthorized();
        return;
      }
      setSkipConfirm(false);
      if (needsReload(err)) setActionConflict(true);
      setActionError(actionErrorMessage(err));
    } finally {
      setSkipSaving(false);
    }
  }

  async function requestPreview() {
    if (previewLoading || actionConflict) return;
    setPreviewLoading(true);
    setPreview(null);
    setActionError('');
    setActionConflict(false);
    setActionStatus('');
    try {
      const data = await scheduleRequest(
        `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}/slots/${encodeURIComponent(slot.id)}/restore-preview`,
        { method: 'POST', csrf, revision: campaign.revision },
      );
      setPreview(data);
      setActionStatus('Restore preview ready. Review the numbering changes before confirming.');
    } catch (err) {
      if (err instanceof ScheduleActionError && err.status === 401) {
        onUnauthorized();
        return;
      }
      if (needsReload(err)) setActionConflict(true);
      setActionError(actionErrorMessage(err));
    } finally {
      setPreviewLoading(false);
    }
  }

  async function handleRestore() {
    if (!preview || previewStale || restoring || actionConflict) return;
    setRestoring(true);
    setActionError('');
    setActionConflict(false);
    setActionStatus('');
    try {
      const body = {
        slotId: slot.id,
        revision: preview.revision,
        moves: preview.moves,
      };
      const data = await scheduleRequest(
        `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}/slots/${encodeURIComponent(slot.id)}/restore`,
        { method: 'POST', body, csrf, revision: campaign.revision },
      );
      if (typeof data?.revision === 'number') onRevision(data.revision);
      onSlotsRefresh();
      setPreview(null);
      setActionStatus('Session restored.');
    } catch (err) {
      if (err instanceof ScheduleActionError && err.status === 401) {
        onUnauthorized();
        return;
      }
      if (err instanceof ScheduleActionError && err.code === 'stale_preview') {
        setPreview(null);
      }
      if (needsReload(err)) setActionConflict(true);
      setActionError(actionErrorMessage(err));
    } finally {
      setRestoring(false);
    }
  }

  return (
    <div className="schedule-slot-actions">
      <div className="actions">
        {!editOpen && (
          <button
            type="button"
            onClick={openEdit}
            disabled={editDisabled}
            aria-describedby={editDisabled && editDisabledReason ? `${prefix}-edit-reason` : undefined}
          >
            Edit session
          </button>
        )}
        {!slot.skipped && (
          <button
            type="button"
            onClick={() => {
              setSkipConfirm(true);
              setActionError('');
              setActionConflict(false);
              setActionStatus('');
            }}
            disabled={skipDisabled || skipSaving || Boolean(actionConflict)}
          >
            Skip session
          </button>
        )}
        {slot.skipped && (
          <button
            type="button"
            onClick={requestPreview}
            disabled={restoreDisabled || previewLoading || Boolean(actionConflict)}
          >
            {previewLoading ? 'Loading preview…' : 'Preview restore'}
          </button>
        )}
      </div>

      {editDisabled && !editOpen && editDisabledReason && (
        <p id={`${prefix}-edit-reason`} className="hint">
          {editDisabledReason}
        </p>
      )}
      {slot.skipped && !isAdmin && started && (
        <p className="hint">
          Only a live normal super administrator can restore a past session.
        </p>
      )}

      {skipConfirm && (
        <div className="confirm-box" role="group" aria-label="Confirm skipping session">
          <p>
            Skip this session? It will be removed from numbering; content stays attached to the
            session number.
          </p>
          <div className="actions">
            <button type="button" onClick={handleSkip} disabled={skipSaving || Boolean(actionConflict)}>
              {skipSaving ? 'Skipping…' : 'Confirm skip'}
            </button>
            <button type="button" onClick={() => setSkipConfirm(false)} disabled={skipSaving}>
              Cancel
            </button>
          </div>
        </div>
      )}

      {editOpen && (
        <form
          className="schedule-slot-editor"
          onSubmit={handleEditSubmit}
          aria-label={`Edit ${slotName(slot)}`}
        >
          {isAdmin && (
            <>
              <div className="field">
                <label htmlFor={`${prefix}-title`}>Title</label>
                <input
                  id={`${prefix}-title`}
                  type="text"
                  value={editForm.title}
                  onChange={(event) =>
                    setEditForm((previous) => ({ ...previous, title: event.target.value }))
                  }
                  disabled={editSaving || editConflict}
                  maxLength={200}
                />
              </div>
              <div className="field">
                <label htmlFor={`${prefix}-teaser`}>Teaser</label>
                <textarea
                  id={`${prefix}-teaser`}
                  value={editForm.teaser}
                  onChange={(event) =>
                    setEditForm((previous) => ({ ...previous, teaser: event.target.value }))
                  }
                  disabled={editSaving || editConflict}
                  maxLength={10000}
                  rows={3}
                />
              </div>
            </>
          )}
          {!isAdmin && (
            <p className="hint">
              Session titles and teasers are content metadata; only a live normal super
              administrator can change them.
            </p>
          )}
          <div className="schedule-action-grid">
            <div className="field">
              <label htmlFor={`${prefix}-time`}>Start time (local, {slot.timezone})</label>
              <input
                id={`${prefix}-time`}
                type="time"
                value={editForm.localTime}
                onChange={(event) =>
                  setEditForm((previous) => ({ ...previous, localTime: event.target.value }))
                }
                disabled={editSaving || editConflict}
                required
              />
            </div>
            <div className="field">
              <label htmlFor={`${prefix}-duration`}>Duration (minutes)</label>
              <input
                id={`${prefix}-duration`}
                type="number"
                min={1}
                max={1440}
                step={1}
                value={editForm.duration}
                onChange={(event) =>
                  setEditForm((previous) => ({ ...previous, duration: event.target.value }))
                }
                disabled={editSaving || editConflict}
                required
              />
            </div>
          </div>
          <div className="actions">
            <button type="submit" disabled={editSaving || editConflict}>
              {editSaving ? 'Saving…' : 'Save session'}
            </button>
            <button type="button" onClick={() => setEditOpen(false)} disabled={editSaving}>
              Cancel
            </button>
          </div>
        </form>
      )}

      {preview && (
        <div className="confirm-box" role="group" aria-label="Restore preview">
          <p>
            <strong>Restore preview</strong>
            {previewStale ? ' (stale)' : ''}
          </p>
          {previewStale ? (
            <p role="alert">
              This preview is stale because the schedule changed. Request a fresh preview before
              restoring.
            </p>
          ) : orderedMoves.length > 0 ? (
            <ul className="schedule-move-list">
              {orderedMoves.map((move) => {
                const moved = slotMap.get(move.slotId);
                const when =
                  zoneParts(moved?.start, viewerTz)?.date ||
                  moved?.date ||
                  String(move.slotId).slice(0, 8);
                return (
                  <li key={move.slotId}>
                    {when}: {numberLabel(move.from)} → {numberLabel(move.to)}
                  </li>
                );
              })}
            </ul>
          ) : (
            <p>No numbering changes.</p>
          )}
          <div className="actions">
            <button
              type="button"
              onClick={handleRestore}
              disabled={previewStale || restoring || Boolean(actionConflict)}
            >
              {restoring ? 'Restoring…' : 'Confirm restore'}
            </button>
            <button type="button" onClick={() => setPreview(null)} disabled={restoring}>
              Cancel
            </button>
          </div>
        </div>
      )}

      {editStatus && (
        <p role="status" className="status">
          {editStatus}
        </p>
      )}
      {editError && (
        <ReloadAlert message={editError} conflict={editConflict} onReloadLatest={onReloadLatest} />
      )}
      {actionError && (
        <ReloadAlert
          message={actionError}
          conflict={actionConflict}
          onReloadLatest={onReloadLatest}
        />
      )}
      {actionStatus && (
        <p role="status" className="status">
          {actionStatus}
        </p>
      )}
    </div>
  );
}

export function NewScheduleCampaign({ me, csrf, Link, onUnauthorized, onCreated }) {
  const isAdmin = isScheduleAdminUser(me);
  const [form, setForm] = useState({
    name: '',
    shortName: '',
    system: '',
    description: '',
    startNumber: '1',
    gmId: me?.account?.id || '',
  });
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  function update(field, value) {
    setForm((previous) => ({ ...previous, [field]: value }));
  }

  async function handleSubmit(event) {
    event.preventDefault();
    if (saving || !isAdmin) return;
    setSaving(true);
    setError('');
    try {
      const data = await scheduleRequest('/api/scheduler/campaigns', {
        method: 'POST',
        csrf,
        body: {
          name: form.name,
          shortName: form.shortName,
          system: form.system,
          description: form.description,
          startNumber: Number(form.startNumber),
          gmId: form.gmId.trim(),
        },
      });
      if (data && typeof data.id === 'string' && onCreated) onCreated(data.id);
    } catch (err) {
      if (err instanceof ScheduleActionError && err.status === 401) {
        onUnauthorized();
        return;
      }
      setError(actionErrorMessage(err));
    } finally {
      setSaving(false);
    }
  }

  if (!isAdmin) {
    return (
      <section className="schedule-panel" aria-labelledby="new-schedule-heading">
        <h2 id="new-schedule-heading">New campaign</h2>
        <p role="alert" className="error">
          Administrator access is required to create a campaign.
        </p>
        <p>
          <Link to="/schedule">Back to schedule</Link>
        </p>
      </section>
    );
  }

  return (
    <section className="schedule-panel" aria-labelledby="new-schedule-heading">
      <div className="section-head">
        <h2 id="new-schedule-heading">New campaign</h2>
        <Link to="/">All campaigns</Link>
      </div>
      <p className="hint">
        This creates the campaign in Setup with no played session. Next you will add cast,
        configure settings, add dates, and activate it.
      </p>
      <form onSubmit={handleSubmit} aria-label="New campaign form">
        <div className="field">
          <label htmlFor="schedule-name">Name</label>
          <input
            id="schedule-name"
            type="text"
            value={form.name}
            onChange={(event) => update('name', event.target.value)}
            disabled={saving}
            required
            maxLength={200}
          />
        </div>
        <div className="field">
          <label htmlFor="schedule-short-name">Short name (optional)</label>
          <input
            id="schedule-short-name"
            type="text"
            value={form.shortName}
            onChange={(event) => update('shortName', event.target.value)}
            disabled={saving}
            maxLength={200}
          />
        </div>
        <div className="field">
          <label htmlFor="schedule-system">System (optional)</label>
          <input
            id="schedule-system"
            type="text"
            value={form.system}
            onChange={(event) => update('system', event.target.value)}
            disabled={saving}
            maxLength={200}
          />
        </div>
        <div className="field">
          <label htmlFor="schedule-description">Description (optional)</label>
          <textarea
            id="schedule-description"
            value={form.description}
            onChange={(event) => update('description', event.target.value)}
            disabled={saving}
            maxLength={10000}
            rows={4}
          />
        </div>
        <div className="field">
          <label htmlFor="schedule-start-number">Start number</label>
          <input
            id="schedule-start-number"
            type="number"
            min={1}
            max={100000}
            step={1}
            value={form.startNumber}
            onChange={(event) => update('startNumber', event.target.value)}
            disabled={saving}
            required
          />
        </div>
        <div className="field">
          <label htmlFor="schedule-gm-id">GM account ID</label>
          <input
            id="schedule-gm-id"
            type="text"
            value={form.gmId}
            onChange={(event) => update('gmId', event.target.value)}
            disabled={saving}
            maxLength={128}
            required
          />
          <p className="hint">
            Defaults to your current account ({me?.account?.name || me?.account?.id || 'current user'}).
            It must be an existing account ID.
          </p>
        </div>
        {error && (
          <p role="alert" className="error">
            {error}
          </p>
        )}
        <div className="actions">
          <button type="submit" disabled={saving}>
            {saving ? 'Creating…' : 'Create campaign'}
          </button>
          <Link to="/">Cancel</Link>
        </div>
      </form>
    </section>
  );
}
