// SPDX-License-Identifier: GPL-3.0-or-later

import React, { useCallback, useEffect, useState, useSyncExternalStore } from 'react';
import { createRoot } from 'react-dom/client';
import { SchedulePage } from './schedule.jsx';
import { NewScheduleCampaign, isScheduleAdminUser } from './schedule-actions.jsx';
import { EditorialPanel } from './editorial.jsx';
import './style.css';

const ACTIVE_STATUSES = new Set(['queued', 'leased', 'running']);
const TERMINAL_STATUSES = new Set(['succeeded', 'failed', 'cancelled', 'expired']);
const STATUS_LABELS = {
  queued: 'Queued',
  leased: 'In progress',
  running: 'In progress',
  succeeded: 'Verified inspection',
  failed: 'Inspection failed',
  cancelled: 'Inspection cancelled',
  expired: 'Inspection expired',
};

class ApiError extends Error {
  constructor(status, code, hosted) {
    super(code || `HTTP ${status}`);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.hosted = typeof hosted === 'boolean' ? hosted : undefined;
  }
}

function signInLabel(hosted) {
  if (hosted === true) return 'Sign in with Discord';
  const loopback =
    typeof window !== 'undefined' &&
    ['127.0.0.1', 'localhost', '[::1]', '::1'].includes(window.location.hostname);
  if (hosted === false && loopback) return 'Sign in with test provider';
  return 'Sign in';
}

function errorMessage(err) {
  if (!(err instanceof ApiError)) {
    return 'Network error. Check your connection and try again.';
  }
  const messages = {
    unauthorized: 'Your session has ended. Sign in again to continue.',
    forbidden: 'Access denied. You do not have permission to do that.',
    not_found: 'That campaign was not found.',
    invalid_request: 'Check the form values and try again.',
    invalid_folder: 'Choose an available folder.',
    folder_conflict: 'That folder is already assigned to another campaign.',
    slot_conflict: 'That session slot conflicts with another campaign.',
    stale_revision: 'This campaign changed since it was loaded.',
    invalid_if_match: 'The campaign revision is invalid. Reload before trying again.',
    internal_error: 'The server could not complete that request. Try again.',
  };
  if (err.code && messages[err.code]) return messages[err.code];
  if (err.status === 401) return messages.unauthorized;
  if (err.status === 403) return messages.forbidden;
  if (err.status === 404) return messages.not_found;
  if (err.status === 409) return 'That change conflicts with the saved campaign.';
  return `The request failed (${err.status}). Try again.`;
}

async function api(path, { method = 'GET', body, csrf, revision, signal } = {}) {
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
    throw new ApiError(
      response.status,
      data && typeof data.error === 'string' ? data.error : '',
      data && typeof data.hosted === 'boolean' ? data.hosted : undefined,
    );
  }
  return data;
}

function subscribePath(callback) {
  window.addEventListener('popstate', callback);
  return () => window.removeEventListener('popstate', callback);
}

function usePathname() {
  return useSyncExternalStore(
    subscribePath,
    () => window.location.pathname,
    () => '/',
  );
}

function navigate(to) {
  if (window.location.pathname !== to) {
    window.history.pushState({}, '', to);
  }
  window.dispatchEvent(new PopStateEvent('popstate'));
}

function Link({ to, children, onClick, ...props }) {
  function handleClick(event) {
    if (onClick) onClick(event);
    if (event.defaultPrevented) return;
    if (
      event.button !== 0 ||
      event.metaKey ||
      event.ctrlKey ||
      event.shiftKey ||
      event.altKey
    ) {
      return;
    }
    event.preventDefault();
    navigate(to);
  }

  return (
    <a href={to} onClick={handleClick} {...props}>
      {children}
    </a>
  );
}

let nextCastKey = 0;

function makeCastRow(member) {
  nextCastKey += 1;
  return {
    key: `cast-${nextCastKey}`,
    id: member?.id || '',
    character: member?.character || '',
    discordId: member?.discordId || '',
  };
}

function pad2(value) {
  return String(value).padStart(2, '0');
}

function utcTimeFromStart(start) {
  const date = new Date(start);
  if (Number.isNaN(date.getTime())) return '';
  const base = `${pad2(date.getUTCHours())}:${pad2(date.getUTCMinutes())}:${pad2(date.getUTCSeconds())}`;
  const ms = date.getUTCMilliseconds();
  return ms ? `${base}.${String(ms).padStart(3, '0')}` : base;
}

function emptyForm() {
  return {
    name: '',
    folderId: '',
    cast: [makeCastRow()],
    slot: {
      id: '',
      number: '',
      date: '',
      utcTime: '',
      duration: '',
      originalStart: '',
      originalDate: '',
      originalTime: '',
    },
  };
}

function formFromCampaign(campaign) {
  const utcTime = utcTimeFromStart(campaign.slot?.start || '');
  return {
    name: campaign.name || '',
    folderId: campaign.folderId || '',
    cast:
      Array.isArray(campaign.cast) && campaign.cast.length > 0
        ? campaign.cast.map(makeCastRow)
        : [makeCastRow()],
    slot: {
      id: campaign.slot?.id || '',
      number: String(campaign.slot?.number ?? ''),
      date: campaign.slot?.date || '',
      utcTime,
      duration: String(campaign.slot?.durationMinutes ?? ''),
      originalStart: campaign.slot?.start || '',
      originalDate: campaign.slot?.date || '',
      originalTime: utcTime,
    },
  };
}

function formPayload(form) {
  const { slot } = form;
  let start;
  if (
    slot.originalStart &&
    slot.originalDate === slot.date &&
    slot.originalTime === slot.utcTime
  ) {
    start = slot.originalStart;
  } else {
    const time = /^\d{2}:\d{2}$/.test(slot.utcTime) ? `${slot.utcTime}:00` : slot.utcTime;
    start = `${slot.date}T${time}Z`;
  }

  const payloadSlot = {
    number: Number(slot.number),
    date: slot.date,
    start,
    durationMinutes: Number(slot.duration),
  };
  if (slot.id) payloadSlot.id = slot.id;

  return {
    name: form.name,
    folderId: form.folderId,
    cast: form.cast.map((row) => {
      const member = {
        character: row.character,
        discordId: row.discordId.trim() === '' ? null : row.discordId.trim(),
      };
      if (row.id) member.id = row.id;
      return member;
    }),
    slot: payloadSlot,
  };
}

function CampaignSummary({ campaign, folders }) {
  const folderLabel =
    folders.find((folder) => folder.id === campaign.folderId)?.label || campaign.folderId;
  const cast = Array.isArray(campaign.cast) ? campaign.cast : [];

  return (
    <section aria-labelledby="summary-heading" className="summary">
      <h2 id="summary-heading">Campaign summary</h2>
      <dl>
        <div>
          <dt>Name</dt>
          <dd>{campaign.name}</dd>
        </div>
        <div>
          <dt>Folder</dt>
          <dd>{folderLabel}</dd>
        </div>
        <div>
          <dt>Revision</dt>
          <dd>{campaign.revision}</dd>
        </div>
        <div>
          <dt>Session number</dt>
          <dd>{campaign.slot.number}</dd>
        </div>
        <div>
          <dt>Completed session date</dt>
          <dd>{campaign.slot.date}</dd>
        </div>
        <div>
          <dt>UTC time</dt>
          <dd>{utcTimeFromStart(campaign.slot.start)}</dd>
        </div>
        <div>
          <dt>Duration (minutes)</dt>
          <dd>{campaign.slot.durationMinutes}</dd>
        </div>
      </dl>
      <h3>Cast</h3>
      <ul>
        {cast.map((member) => (
          <li key={member.id}>
            {member.character}
            {member.discordId ? ` — Discord ${member.discordId}` : ''}
          </li>
        ))}
      </ul>
    </section>
  );
}

function InspectionPanel({ campaign, csrf, onUnauthorized, onReloadLatest }) {
  const [inspection, setInspection] = useState(null);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState('');
  const [statusMessage, setStatusMessage] = useState('');
  const [actionError, setActionError] = useState('');
  const [conflict, setConflict] = useState(false);
  const [enqueueing, setEnqueueing] = useState(false);

  const loadInspection = useCallback(
    async (signal) => {
      try {
        const data = await api(`/api/campaigns/${encodeURIComponent(campaign.id)}/inspection`, {
          signal,
        });
        setInspection(data);
        setLoaded(true);
        setError('');
      } catch (err) {
        if (err?.name === 'AbortError') return;
        if (err instanceof ApiError && err.status === 401) {
          onUnauthorized();
          return;
        }
        setError(errorMessage(err));
        setLoaded(true);
      }
    },
    [campaign.id, onUnauthorized],
  );

  useEffect(() => {
    setInspection(null);
    setLoaded(false);
    setError('');
    setStatusMessage('');
    setActionError('');
    setConflict(false);
    const controller = new AbortController();
    loadInspection(controller.signal);
    return () => controller.abort();
  }, [campaign.id, campaign.revision, loadInspection]);

  const jobStatus = inspection?.job?.status;
  useEffect(() => {
    if (!loaded || error) return undefined;
    if (jobStatus && !ACTIVE_STATUSES.has(jobStatus)) return undefined;

    const controller = new AbortController();
    const active = jobStatus && ACTIVE_STATUSES.has(jobStatus);
    const timer = window.setInterval(
      () => loadInspection(controller.signal),
      active ? 1500 : 5000,
    );
    return () => {
      window.clearInterval(timer);
      controller.abort();
    };
  }, [loaded, error, jobStatus, loadInspection]);

  async function enqueueInspection() {
    if (enqueueing) return;
    setEnqueueing(true);
    setActionError('');
    setConflict(false);
    setStatusMessage('');
    try {
      const data = await api(`/api/campaigns/${encodeURIComponent(campaign.id)}/inspection`, {
        method: 'POST',
        csrf,
        revision: campaign.revision,
      });
      setInspection(data);
      setLoaded(true);
      setError('');
      setStatusMessage(
        `Inspection request accepted: ${STATUS_LABELS[data?.job?.status] || 'Queued'}.`,
      );
    } catch (err) {
      if (err?.name === 'AbortError') return;
      if (err instanceof ApiError && err.status === 401) {
        onUnauthorized();
        return;
      }
      if (err instanceof ApiError && err.status === 409) {
        setConflict(true);
        setActionError(
          `${errorMessage(err)} Your form values were kept. Reload the latest campaign before requesting an inspection.`,
        );
        return;
      }
      setActionError(errorMessage(err));
    } finally {
      setEnqueueing(false);
    }
  }

  const job = inspection?.job || null;
  const active = Boolean(job && ACTIVE_STATUSES.has(job.status));
  const terminal = Boolean(job && TERMINAL_STATUSES.has(job.status));
  const result = job?.status === 'succeeded' ? job.result : null;

  return (
    <section aria-labelledby="inspection-heading" className="inspection">
      <h2 id="inspection-heading">Session inspection</h2>

      {!loaded && !error && <p role="status">Loading inspection…</p>}

      {error && (
        <div role="alert" className="error">
          <p>{error}</p>
          <button
            type="button"
            onClick={() => {
              setError('');
              loadInspection();
            }}
          >
            Retry inspection
          </button>
        </div>
      )}

      {loaded && inspection && (
        <>
          {inspection.workerOnline === false && (
            <p role="status" className="status">
              Worker offline. Queueing is still allowed; the inspection will wait until the
              worker reconnects.
            </p>
          )}
          {inspection.workerOnline === true && (
            <p role="status" className="status">
              Worker online.
            </p>
          )}

          {!job && (
            <button type="button" onClick={enqueueInspection} disabled={enqueueing}>
              {enqueueing ? 'Queueing…' : 'Queue inspection'}
            </button>
          )}

          {job && (
            <div className="inspection-job">
              <p role="status">
                Status: <strong>{STATUS_LABELS[job.status] || job.status}</strong>
                {job.attempt > 0 ? ` (attempt ${job.attempt})` : ''}
              </p>

              {Array.isArray(job.events) && job.events.length > 0 && (
                <ol className="inspection-events" aria-label="Inspection progress events">
                  {job.events.map((event, index) => (
                    <li key={`${index}-${event.seq}`}>
                      #{event.seq} {event.stage}
                    </li>
                  ))}
                </ol>
              )}

              {job.status === 'succeeded' && result && (
                <div className="verified-inspection">
                  <h3>Verified inspection</h3>
                  <dl>
                    <div>
                      <dt>Glossary present</dt>
                      <dd>{result.glossaryPresent ? 'Yes' : 'No'}</dd>
                    </div>
                    <div>
                      <dt>Notes present</dt>
                      <dd>{result.notesPresent ? 'Yes' : 'No'}</dd>
                    </div>
                    <div>
                      <dt>Roster consistent</dt>
                      <dd>{result.rosterConsistent ? 'Yes' : 'No'}</dd>
                    </div>
                    <div>
                      <dt>Cast count</dt>
                      <dd>{result.castCount}</dd>
                    </div>
                  </dl>
                </div>
              )}

              {job.status === 'succeeded' && !result && (
                <p role="status">Inspection completed, but no verified result is available.</p>
              )}

              {terminal && (
                <p className="hint">
                  Inspection applies to the current campaign revision. Save a change to create a
                  new revision for another inspection.
                </p>
              )}

              {active && (
                <p className="hint">
                  You can leave this page; the inspection stays queued or running on the server.
                </p>
              )}
            </div>
          )}
        </>
      )}

      {statusMessage && (
        <p role="status" className="status">
          {statusMessage}
        </p>
      )}

      {actionError && (
        <div role="alert" className="error">
          <p>{actionError}</p>
          {conflict && (
            <button
              type="button"
              onClick={() => {
                setActionError('');
                setConflict(false);
                onReloadLatest();
              }}
            >
              Reload latest campaign
            </button>
          )}
        </div>
      )}
    </section>
  );
}

function CampaignEditor({ mode, campaignId, me, csrf, onUnauthorized }) {
  const isEdit = mode === 'edit';
  const [page, setPage] = useState({ loading: true, error: '' });
  const [campaign, setCampaign] = useState(null);
  const [folders, setFolders] = useState([]);
  const [form, setForm] = useState(emptyForm);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState('');
  const [saveStatus, setSaveStatus] = useState('');
  const [conflict, setConflict] = useState(null);
  const [reloading, setReloading] = useState(false);

  const loadInitial = useCallback(
    async (signal) => {
      setPage({ loading: true, error: '' });
      try {
        const [folderData, campaignData] = await Promise.all([
          api('/api/folders', { signal }),
          isEdit
            ? api(`/api/campaigns/${encodeURIComponent(campaignId)}`, { signal })
            : Promise.resolve(null),
        ]);
        const folderList = Array.isArray(folderData?.folders) ? folderData.folders : [];
        setFolders(folderList);
        if (isEdit) {
          setCampaign(campaignData);
          setForm(formFromCampaign(campaignData));
        }
        setPage({ loading: false, error: '' });
      } catch (err) {
        if (err?.name === 'AbortError') return;
        if (err instanceof ApiError && err.status === 401) {
          onUnauthorized();
          return;
        }
        setPage({ loading: false, error: errorMessage(err) });
      }
    },
    [isEdit, campaignId, onUnauthorized],
  );

  useEffect(() => {
    const controller = new AbortController();
    loadInitial(controller.signal);
    return () => controller.abort();
  }, [loadInitial]);

  function updateCast(key, field, value) {
    setForm((previous) => ({
      ...previous,
      cast: previous.cast.map((row) =>
        row.key === key ? { ...row, [field]: value } : row,
      ),
    }));
  }

  function addCast() {
    setForm((previous) =>
      previous.cast.length >= 12
        ? previous
        : { ...previous, cast: [...previous.cast, makeCastRow()] },
    );
  }

  function removeCast(key) {
    setForm((previous) =>
      previous.cast.length <= 1
        ? previous
        : { ...previous, cast: previous.cast.filter((row) => row.key !== key) },
    );
  }

  async function reloadData(action) {
    setReloading(true);
    try {
      if (action === 'campaign') {
        const [folderData, latest] = await Promise.all([
          api('/api/folders'),
          api(`/api/campaigns/${encodeURIComponent(campaignId)}`),
        ]);
        setFolders(Array.isArray(folderData?.folders) ? folderData.folders : []);
        setCampaign(latest);
        setForm(formFromCampaign(latest));
        setConflict(null);
        setSaveStatus('Latest saved campaign loaded. Unsaved changes were replaced.');
      } else {
        const folderData = await api('/api/folders');
        setFolders(Array.isArray(folderData?.folders) ? folderData.folders : []);
        setConflict(null);
        setSaveStatus('Folder list reloaded. Your values are still in the form.');
      }
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        onUnauthorized();
        return;
      }
      setConflict((previous) => ({
        action: previous?.action || action,
        message: `Reload failed: ${errorMessage(err)}`,
      }));
    } finally {
      setReloading(false);
    }
  }

  async function handleSave(event) {
    event.preventDefault();
    if (saving) return;
    setSaving(true);
    setSaveError('');
    setSaveStatus('');
    setConflict(null);
    try {
      const payload = formPayload(form);
      if (!isEdit) {
        const created = await api('/api/campaigns', {
          method: 'POST',
          body: payload,
          csrf,
        });
        navigate(`/campaigns/${encodeURIComponent(created.id)}`);
        return;
      }
      const updated = await api(`/api/campaigns/${encodeURIComponent(campaignId)}`, {
        method: 'PUT',
        body: payload,
        csrf,
        revision: campaign.revision,
      });
      setCampaign(updated);
      setForm(formFromCampaign(updated));
      setSaveStatus('Campaign saved.');
      setConflict(null);
    } catch (err) {
      if (err?.name === 'AbortError') return;
      if (err instanceof ApiError && err.status === 401) {
        onUnauthorized();
        return;
      }
      if (err instanceof ApiError && err.status === 409) {
        const action = isEdit ? 'campaign' : 'folders';
        setConflict({
          action,
          message: `${errorMessage(err)} Your values are still in the form. ${
            action === 'campaign'
              ? 'Reload the latest saved campaign to replace them.'
              : 'Reload the folder list to try again.'
          }`,
        });
        return;
      }
      setSaveError(errorMessage(err));
    } finally {
      setSaving(false);
    }
  }

  if (page.loading) {
    return (
      <section>
        <p role="status">{isEdit ? 'Loading campaign…' : 'Loading form…'}</p>
      </section>
    );
  }

  if (page.error) {
    return (
      <section>
        <h2>{isEdit ? 'Campaign' : 'New campaign'}</h2>
        <p role="alert" className="error">
          {page.error}
        </p>
        <button type="button" onClick={() => loadInitial()}>
          Retry
        </button>
        <p>
          <Link to="/">Back to campaigns</Link>
        </p>
      </section>
    );
  }

  const hasCurrentFolder =
    !form.folderId || folders.some((folder) => folder.id === form.folderId);

  return (
    <>
      {isEdit && campaign && <CampaignSummary campaign={campaign} folders={folders} />}

      <section aria-labelledby="configure-heading" className="configure">
        <h2 id="configure-heading">{isEdit ? 'Configure' : 'Configure new campaign'}</h2>
        <form onSubmit={handleSave} aria-labelledby="configure-heading">
          <div className="field">
            <label htmlFor="campaign-name">Name</label>
            <input
              id="campaign-name"
              name="name"
              type="text"
              value={form.name}
              onChange={(event) =>
                setForm((previous) => ({ ...previous, name: event.target.value }))
              }
              required
              maxLength={200}
            />
          </div>

          <div className="field">
            <label htmlFor="campaign-folder">Folder</label>
            <select
              id="campaign-folder"
              name="folderId"
              value={form.folderId}
              onChange={(event) =>
                setForm((previous) => ({ ...previous, folderId: event.target.value }))
              }
              required
            >
              <option value="">Select a folder</option>
              {!hasCurrentFolder && (
                <option value={form.folderId}>Current folder (not listed)</option>
              )}
              {folders.map((folder) => (
                <option key={folder.id} value={folder.id}>
                  {folder.label}
                </option>
              ))}
            </select>
            {folders.length === 0 && <p className="hint">No folders are available.</p>}
          </div>

          <fieldset className="cast">
            <legend>Cast</legend>
            {form.cast.map((row, index) => (
              <fieldset key={row.key} className="cast-row">
                <legend>Cast member {index + 1}</legend>
                <label htmlFor={`cast-character-${row.key}`}>Character</label>
                <input
                  id={`cast-character-${row.key}`}
                  type="text"
                  value={row.character}
                  onChange={(event) => updateCast(row.key, 'character', event.target.value)}
                  required
                  maxLength={120}
                />
                <label htmlFor={`cast-discord-${row.key}`}>Discord ID (optional)</label>
                <input
                  id={`cast-discord-${row.key}`}
                  type="text"
                  inputMode="numeric"
                  value={row.discordId}
                  onChange={(event) => updateCast(row.key, 'discordId', event.target.value)}
                  pattern="[0-9]{17,20}"
                  minLength={17}
                  maxLength={20}
                  title="17 to 20 digits"
                />
                <button
                  type="button"
                  onClick={() => removeCast(row.key)}
                  disabled={form.cast.length <= 1}
                  aria-label={`Remove cast member ${index + 1}`}
                >
                  Remove
                </button>
              </fieldset>
            ))}
            <button type="button" onClick={addCast} disabled={form.cast.length >= 12}>
              Add cast member
            </button>
            <p className="hint">
              At least one and at most 12 cast members. Character names must be unique.
            </p>
          </fieldset>

          <fieldset className="session">
            <legend>Completed session</legend>
            <div className="field">
              <label htmlFor="session-date">Completed session date</label>
              <input
                id="session-date"
                name="date"
                type="date"
                value={form.slot.date}
                onChange={(event) =>
                  setForm((previous) => ({
                    ...previous,
                    slot: { ...previous.slot, date: event.target.value },
                  }))
                }
                required
              />
            </div>
            <div className="field">
              <label htmlFor="session-time">UTC time</label>
              <input
                id="session-time"
                name="utcTime"
                type="time"
                step="any"
                value={form.slot.utcTime}
                onChange={(event) =>
                  setForm((previous) => ({
                    ...previous,
                    slot: { ...previous.slot, utcTime: event.target.value },
                  }))
                }
                required
              />
            </div>
            <div className="field">
              <label htmlFor="session-number">Number</label>
              <input
                id="session-number"
                name="number"
                type="number"
                min={1}
                max={100000}
                step={1}
                value={form.slot.number}
                onChange={(event) =>
                  setForm((previous) => ({
                    ...previous,
                    slot: { ...previous.slot, number: event.target.value },
                  }))
                }
                required
              />
            </div>
            <div className="field">
              <label htmlFor="session-duration">Duration (minutes)</label>
              <input
                id="session-duration"
                name="duration"
                type="number"
                min={1}
                max={1440}
                step={1}
                value={form.slot.duration}
                onChange={(event) =>
                  setForm((previous) => ({
                    ...previous,
                    slot: { ...previous.slot, duration: event.target.value },
                  }))
                }
                required
              />
            </div>
          </fieldset>

          {saveError && (
            <p role="alert" className="error">
              {saveError}
            </p>
          )}

          {conflict && (
            <div role="alert" className="error">
              <p>{conflict.message}</p>
              <button
                type="button"
                onClick={() => reloadData(conflict.action)}
                disabled={reloading}
              >
                {reloading
                  ? 'Reloading…'
                  : conflict.action === 'campaign'
                    ? 'Reload latest campaign'
                    : 'Reload folders'}
              </button>
            </div>
          )}

          {saveStatus && (
            <p role="status" className="status">
              {saveStatus}
            </p>
          )}

          <div className="actions">
            <button type="submit" disabled={saving}>
              {saving ? 'Saving…' : isEdit ? 'Save changes' : 'Save campaign'}
            </button>
            <Link to="/">Cancel</Link>
          </div>
        </form>
      </section>

      {isEdit && campaign && (
        <InspectionPanel
          key={`${campaign.id}:${campaign.revision}`}
          campaign={campaign}
          csrf={csrf}
          onUnauthorized={onUnauthorized}
          onReloadLatest={() => reloadData('campaign')}
        />
      )}

      {isEdit && campaign && campaign.slot?.id && isScheduleAdminUser(me) && (
        <EditorialPanel
          key={`${campaign.revision}:${campaign.slot.id}`}
          campaign={campaign}
          csrf={csrf}
          onUnauthorized={onUnauthorized}
        />
      )}
    </>
  );
}

function CampaignList({ onUnauthorized }) {
  const [state, setState] = useState({ loading: true, campaigns: [], error: '' });

  const load = useCallback(
    async (signal) => {
      setState((previous) => ({ ...previous, loading: true, error: '' }));
      try {
        const campaigns = await api('/api/campaigns', { signal });
        setState({
          loading: false,
          campaigns: Array.isArray(campaigns) ? campaigns : [],
          error: '',
        });
      } catch (err) {
        if (err?.name === 'AbortError') return;
        if (err instanceof ApiError && err.status === 401) {
          onUnauthorized();
          return;
        }
        setState({ loading: false, campaigns: [], error: errorMessage(err) });
      }
    },
    [onUnauthorized],
  );

  useEffect(() => {
    const controller = new AbortController();
    load(controller.signal);
    return () => controller.abort();
  }, [load]);

  return (
    <section aria-labelledby="campaigns-heading">
      <div className="section-head">
        <h2 id="campaigns-heading">Campaigns</h2>
      </div>

      {state.loading && <p role="status">Loading campaigns…</p>}

      {state.error && (
        <div role="alert" className="error">
          <p>{state.error}</p>
          <button type="button" onClick={() => load()}>
            Retry
          </button>
        </div>
      )}

      {!state.loading && !state.error && state.campaigns.length === 0 && (
        <p>No campaigns yet.</p>
      )}

      {!state.loading && !state.error && state.campaigns.length > 0 && (
        <ul className="campaign-list">
          {state.campaigns.map((campaign) => (
            <li key={campaign.id}>
              <Link to={`/campaigns/${encodeURIComponent(campaign.id)}`}>
                {campaign.name}
              </Link>
              <span className="meta">
                Session {campaign.slot.number} · {campaign.slot.date}
              </span>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function CampaignRoute({ pathname, me, csrf, onUnauthorized }) {
  const match = /^\/campaigns\/([^/]+)\/?$/.exec(pathname);
  if (!match) {
    return (
      <section>
        <h2>Page not found</h2>
        <p>
          <Link to="/">Back to campaigns</Link>
        </p>
      </section>
    );
  }

  let campaignId;
  try {
    campaignId = decodeURIComponent(match[1]);
  } catch {
    return (
      <section>
        <h2>Page not found</h2>
        <p>
          <Link to="/">Back to campaigns</Link>
        </p>
      </section>
    );
  }

  return (
    <CampaignEditor
      key={campaignId}
      mode="edit"
      campaignId={campaignId}
      me={me}
      csrf={csrf}
      onUnauthorized={onUnauthorized}
    />
  );
}

function ScheduleRoute({ pathname, me, csrf, onUnauthorized }) {
  if (pathname === '/' || pathname === '') {
    return (
      <SchedulePage
        campaignId={null}
        heading="Campaigns"
        Link={Link}
        onUnauthorized={onUnauthorized}
        me={me}
        csrf={csrf}
      />
    );
  }
  if (pathname === '/schedule/new' || pathname === '/schedule/new/') {
    return (
      <NewScheduleCampaign
        me={me}
        csrf={csrf}
        Link={Link}
        onUnauthorized={onUnauthorized}
        onCreated={(id) => navigate(`/schedule/${encodeURIComponent(id)}`)}
      />
    );
  }
  let campaignId = null;
  const match = /^\/schedule\/([^/]+)$/.exec(pathname);
  if (match) {
    try {
      campaignId = decodeURIComponent(match[1]);
    } catch {
      return (
        <section>
          <h2>Page not found</h2>
          <p>
            <Link to="/schedule">Back to schedule</Link>
          </p>
        </section>
      );
    }
  }

  return (
    <SchedulePage
      campaignId={campaignId}
      Link={Link}
      onUnauthorized={onUnauthorized}
      me={me}
      csrf={csrf}
    />
  );
}

function RoleSwitcher({ me, onRoleUpdated, onUnauthorized }) {
  const [accounts, setAccounts] = useState([]);
  const [selected, setSelected] = useState('');
  const [loading, setLoading] = useState(me.mode === 'normal' && Boolean(me.operator));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    if (me.mode !== 'normal' || !me.operator) {
      setLoading(false);
      setAccounts([]);
      return undefined;
    }
    let active = true;
    setLoading(true);
    api('/api/roles/act-as')
      .then((data) => {
        if (!active) return;
        const list = Array.isArray(data?.accounts) ? data.accounts : [];
        setAccounts(list);
        setSelected((previous) => (list.some((account) => account.id === previous) ? previous : ''));
        setError('');
      })
      .catch((err) => {
        if (!active) return;
        if (err instanceof ApiError && err.status === 401) {
          onUnauthorized();
          return;
        }
        if (err instanceof ApiError && err.status === 403) {
          setAccounts([]);
          return;
        }
        setError(errorMessage(err));
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [me.mode, me.operator, me.csrf, onUnauthorized]);

  async function switchRole(event) {
    event.preventDefault();
    if (busy || !selected) return;
    setBusy(true);
    setError('');
    try {
      const next = await api('/api/roles/act-as', {
        method: 'POST',
        body: { accountId: selected },
        csrf: me.csrf,
      });
      onRoleUpdated(next);
      setSelected('');
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        onUnauthorized();
        return;
      }
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  async function stopRole() {
    if (busy) return;
    setBusy(true);
    setError('');
    try {
      const next = await api('/api/roles/stop', {
        method: 'POST',
        csrf: me.csrf,
      });
      onRoleUpdated(next);
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        onUnauthorized();
        return;
      }
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  if (me.mode === 'acting') {
    return (
      <div className="role-switcher">
        <p className="role-switcher-line">
          Acting as <strong>{me.account?.name || me.effectiveAccountId}</strong>
          {me.realAccount?.name ? ` (signed in as ${me.realAccount.name})` : ''}.
        </p>
        <div className="actions">
          <button type="button" onClick={stopRole} disabled={busy}>
            {busy ? 'Stopping…' : 'Stop acting'}
          </button>
        </div>
        {error && (
          <p role="alert" className="error">
            {error}
          </p>
        )}
      </div>
    );
  }

  if (me.mode !== 'normal' || !me.operator) return null;
  if (loading) return <p className="role-switcher hint">Loading GM roles…</p>;
  if (accounts.length === 0) {
    return error ? (
      <p role="alert" className="error role-switcher">
        {error}
      </p>
    ) : null;
  }

  return (
    <form className="role-switcher" onSubmit={switchRole} aria-label="Act as GM">
      <label htmlFor="role-act-as">Switch role</label>
      <select
        id="role-act-as"
        value={selected}
        onChange={(event) => setSelected(event.target.value)}
        disabled={busy}
      >
        <option value="">Select GM…</option>
        {accounts.map((account) => (
          <option key={account.id} value={account.id}>
            {account.name}
          </option>
        ))}
      </select>
      <button type="submit" disabled={busy || !selected}>
        {busy ? 'Switching…' : 'Act as GM'}
      </button>
      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}
    </form>
  );
}

function App() {
  const pathname = usePathname();
  const [auth, setAuth] = useState({
    state: 'loading',
    me: null,
    message: '',
    hosted: undefined,
  });

  useEffect(() => {
    let active = true;
    api('/api/me')
      .then((me) => {
        if (!active) return;
        setAuth({
          state: 'ready',
          me,
          message: '',
          hosted: typeof me.hosted === 'boolean' ? me.hosted : undefined,
        });
      })
      .catch((err) => {
        if (!active) return;
        if (err instanceof ApiError && err.status === 401) {
          setAuth({
            state: 'signedOut',
            me: null,
            message: '',
            hosted: err.hosted,
          });
          return;
        }
        if (err instanceof ApiError && err.status === 403) {
          setAuth({
            state: 'forbidden',
            me: null,
            message: errorMessage(err),
            hosted: err.hosted,
          });
          return;
        }
        setAuth({
          state: 'error',
          me: null,
          message: errorMessage(err),
          hosted: err instanceof ApiError ? err.hosted : undefined,
        });
      });
    return () => {
      active = false;
    };
  }, []);

  const onUnauthorized = useCallback(() => {
    setAuth((previous) => ({
      state: 'signedOut',
      me: null,
      message: 'Your session has ended. Sign in again to continue.',
      hosted: previous.hosted ?? previous.me?.hosted,
    }));
  }, []);

  const onRoleUpdated = useCallback((nextMe) => {
    setAuth((previous) => ({
      state: 'ready',
      me: {
        ...nextMe,
        hosted:
          typeof nextMe?.hosted === 'boolean'
            ? nextMe.hosted
            : previous.hosted ?? previous.me?.hosted,
      },
      message: '',
      hosted:
        typeof nextMe?.hosted === 'boolean'
          ? nextMe.hosted
          : previous.hosted ?? previous.me?.hosted,
    }));
    const path = window.location.pathname;
    if (
      !nextMe?.account?.operator &&
      path !== '/' &&
      path !== '/schedule' &&
      !/^\/schedule\/[^/]+$/.test(path)
    ) {
      navigate('/schedule');
    }
  }, []);

  if (auth.state === 'loading') {
    return (
      <main>
        <h1>GM Ledger</h1>
        <p role="status">Checking your session…</p>
      </main>
    );
  }

  const signIn = signInLabel(auth.hosted);

  if (auth.state === 'signedOut') {
    return (
      <main>
        <h1>GM Ledger</h1>
        {auth.message && (
          <p role="alert" className="error">
            {auth.message}
          </p>
        )}
        <p>Sign in to manage campaigns.</p>
        <a href="/auth/login">{signIn}</a>
      </main>
    );
  }

  if (auth.state === 'forbidden') {
    return (
      <main>
        <h1>GM Ledger</h1>
        <p role="alert" className="error">
          {auth.message || 'Access denied.'}
        </p>
        <a href="/auth/login">{signIn}</a>
      </main>
    );
  }

  if (auth.state === 'error') {
    return (
      <main>
        <h1>GM Ledger</h1>
        <p role="alert" className="error">
          {auth.message}
        </p>
        <button type="button" onClick={() => window.location.reload()}>
          Try again
        </button>
      </main>
    );
  }

  if (auth.me?.mode === 'player') {
    return (
      <main>
        <h1>GM Ledger</h1>
        <p role="alert" className="error">
          Player seats record their own attendance through signed Discord commands. Browser
          schedule and control panels are not available.
        </p>
        <a href="/auth/login">{signIn}</a>
      </main>
    );
  }

  const isOperator = isScheduleAdminUser(auth.me);
  const isHosted = auth.hosted === true || auth.me?.hosted === true;
  const isScheduleRoute =
    pathname === '/' ||
    pathname === '/schedule' ||
    /^\/schedule\/[^/]+$/.test(pathname);
  const isLegacyCampaignRoute =
    pathname === '/campaigns/new' ||
    pathname === '/campaigns/local' ||
    /^\/campaigns\/[^/]+$/.test(pathname);
  if (!isOperator && !isScheduleRoute) {
    return (
      <main>
        <h1>GM Ledger</h1>
        <p role="alert" className="error">
          Access denied. This account does not have operator access.
        </p>
        <a href="/auth/login">{signIn}</a>
      </main>
    );
  }

  return (
    <div className="app">
      <header className="app-header">
        <h1>GM Ledger</h1>
        <nav aria-label="Primary">
          {isOperator && <Link to="/">Campaigns</Link>}{' '}
          <Link to="/schedule">Schedule</Link>
        </nav>
        <p className="who">Signed in as {auth.me.account.name}</p>
        <RoleSwitcher
          me={auth.me}
          onRoleUpdated={onRoleUpdated}
          onUnauthorized={onUnauthorized}
        />
      </header>
      <main>
        {isScheduleRoute && (
          <ScheduleRoute
            key={`${auth.me.mode}:${auth.me.effectiveAccountId}`}
            pathname={pathname}
            me={auth.me}
            csrf={auth.me.csrf}
            onUnauthorized={onUnauthorized}
          />
        )}
        {!isScheduleRoute && isLegacyCampaignRoute && isHosted && (
          <section>
            <h2>Page not found</h2>
            <p>
              <Link to="/">Back to campaigns</Link>
            </p>
          </section>
        )}
        {!isScheduleRoute && !isHosted && pathname === '/campaigns/local' && (
          <CampaignList onUnauthorized={onUnauthorized} />
        )}
        {!isScheduleRoute && !isHosted && pathname === '/campaigns/new' && (
          <CampaignEditor
            mode="new"
            me={auth.me}
            csrf={auth.me.csrf}
            onUnauthorized={onUnauthorized}
          />
        )}
        {!isScheduleRoute &&
          !isHosted &&
          pathname !== '/campaigns/new' &&
          pathname !== '/campaigns/local' &&
          /^\/campaigns\/[^/]+$/.test(pathname) && (
            <CampaignRoute
              pathname={pathname}
              me={auth.me}
              csrf={auth.me.csrf}
              onUnauthorized={onUnauthorized}
            />
          )}
        {!isScheduleRoute && !isLegacyCampaignRoute && (
          <CampaignRoute
            pathname={pathname}
            me={auth.me}
            csrf={auth.me.csrf}
            onUnauthorized={onUnauthorized}
          />
        )}
      </main>
    </div>
  );
}

createRoot(document.getElementById('root')).render(
  <React.StrictMode>
    <App />
  </React.StrictMode>,
);
