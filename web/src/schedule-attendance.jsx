// SPDX-License-Identifier: GPL-3.0-or-later

import React, { useId, useState } from 'react';
import {
  ReloadAlert,
  ScheduleActionError,
  actionErrorMessage,
  needsReload,
  scheduleRequest,
} from './schedule-actions.jsx';

function formFromRecord(record) {
  return {
    status: record.status === 'out' ? 'out' : 'in',
    reason: record.privateReason ?? record.reason ?? '',
    shared: Boolean(record.shared),
    notes: record.notes ?? '',
  };
}

function recordData(data) {
  const { revision, ...record } = data || {};
  return { record, revision };
}

export default function SlotAttendance({
  campaign,
  slot,
  csrf,
  canManage,
  onUnauthorized,
  onRevision,
  onReloadLatest,
}) {
  const idPrefix = useId();
  const [open, setOpen] = useState(false);
  const [loaded, setLoaded] = useState(false);
  const [loadState, setLoadState] = useState({ loading: false, error: '' });
  const [records, setRecords] = useState([]);
  const [edits, setEdits] = useState({});
  const [savingKey, setSavingKey] = useState('');
  const [error, setError] = useState('');
  const [conflict, setConflict] = useState(false);
  const [status, setStatus] = useState('');

  if (!canManage) return null;

  const url = `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}/slots/${encodeURIComponent(slot.id)}/attendance`;
  const locked =
    campaign.status !== 'active' ||
    Boolean(slot.cancelled) ||
    !(Date.parse(slot.start) > Date.now());

  async function loadAttendance() {
    setLoadState({ loading: true, error: '' });
    setError('');
    setConflict(false);
    try {
      const data = await scheduleRequest(url);
      const list = Array.isArray(data) ? data : [];
      setRecords(list);
      setEdits((previous) => {
        const next = { ...previous };
        for (const record of list) {
          if (!next[record.castMemberId]) next[record.castMemberId] = formFromRecord(record);
        }
        return next;
      });
      setLoaded(true);
      setLoadState({ loading: false, error: '' });
    } catch (err) {
      if (err instanceof ScheduleActionError && err.status === 401) {
        onUnauthorized();
        return;
      }
      setLoadState({ loading: false, error: actionErrorMessage(err) });
    }
  }

  function toggleOpen() {
    if (open) {
      setOpen(false);
      return;
    }
    setOpen(true);
    setError('');
    setConflict(false);
    setStatus('');
    if (canManage && !loaded) loadAttendance();
  }

  function updateEdit(id, field, value) {
    setEdits((previous) => ({
      ...previous,
      [id]: { ...(previous[id] || {}), [field]: value },
    }));
  }

  async function saveRecord(event, record) {
    event.preventDefault();
    if (savingKey || locked || conflict) return;
    const form = edits[record.castMemberId] || formFromRecord(record);
    const initial = formFromRecord(record);
    const body = {
      castMemberId: record.castMemberId,
      status: form.status,
    };
    if (form.reason !== initial.reason) body.reason = form.reason;
    if (Boolean(form.shared) !== Boolean(initial.shared)) body.shared = Boolean(form.shared);
    if (form.notes !== initial.notes) body.notes = form.notes;
    setSavingKey(record.castMemberId);
    setError('');
    setConflict(false);
    setStatus('');
    try {
      const data = await scheduleRequest(url, {
        method: 'PUT',
        body,
        csrf,
      });
      const { record: saved, revision } = recordData(data);
      setRecords((previous) =>
        previous.map((item) =>
          item.castMemberId === record.castMemberId ? { ...item, ...saved } : item,
        ),
      );
      setEdits((previous) => ({
        ...previous,
        [record.castMemberId]: formFromRecord({ ...record, ...saved }),
      }));
      if (typeof revision === 'number') onRevision(revision);
      setStatus(`Attendance saved for ${record.character}.`);
    } catch (err) {
      if (err instanceof ScheduleActionError && err.status === 401) {
        onUnauthorized();
        return;
      }
      if (needsReload(err)) setConflict(true);
      setError(actionErrorMessage(err));
    } finally {
      setSavingKey('');
    }
  }

  function reloadLatest() {
    setError('');
    setConflict(false);
    onReloadLatest();
    if (canManage) loadAttendance();
  }

  return (
    <div className="schedule-attendance">
      <div className="actions">
        <button type="button" aria-expanded={open} onClick={toggleOpen}>
          Attendance
        </button>
      </div>

      {open && (
        <div className="schedule-attendance-panel">
          {locked && (
            <p className="hint">
              Attendance can only change for active campaigns and future sessions.
            </p>
          )}

          {canManage && loadState.loading && <p role="status">Loading attendance…</p>}

          {canManage && loadState.error && (
            <div role="alert" className="error">
              <p>{loadState.error}</p>
              <button type="button" onClick={loadAttendance}>
                Retry attendance
              </button>
            </div>
          )}

          {canManage && !loadState.loading && !loadState.error && loaded && records.length === 0 && (
            <p>No cast members available for attendance.</p>
          )}

          {canManage && !loadState.loading && !loadState.error && records.length > 0 && (
            <div className="schedule-attendance-list">
              {records.map((record, index) => {
                const form = edits[record.castMemberId] || formFromRecord(record);
                const saving = savingKey === record.castMemberId;
                const disabled = saving || locked || conflict;
                const fieldPrefix = `${idPrefix}-${index}`;
                return (
                  <form
                    key={record.castMemberId}
                    className="schedule-slot-editor"
                    onSubmit={(event) => saveRecord(event, record)}
                    aria-label={`Attendance for ${record.character}`}
                  >
                    <h4>{record.character}</h4>
                    <div className="schedule-action-grid">
                      <div className="field">
                        <label htmlFor={`${fieldPrefix}-status`}>Status</label>
                        <select
                          id={`${fieldPrefix}-status`}
                          value={form.status}
                          onChange={(event) =>
                            updateEdit(record.castMemberId, 'status', event.target.value)
                          }
                          disabled={disabled}
                        >
                          <option value="in">In</option>
                          <option value="out">Out</option>
                        </select>
                      </div>
                      <div className="field">
                        <label htmlFor={`${fieldPrefix}-reason`}>Reason</label>
                        <textarea
                          id={`${fieldPrefix}-reason`}
                          value={form.reason}
                          onChange={(event) =>
                            updateEdit(record.castMemberId, 'reason', event.target.value)
                          }
                          rows={2}
                          maxLength={2000}
                          disabled={disabled}
                        />
                      </div>
                    </div>
                    <label className="schedule-choice">
                      <input
                        type="checkbox"
                        checked={Boolean(form.shared)}
                        onChange={(event) =>
                          updateEdit(record.castMemberId, 'shared', event.target.checked)
                        }
                        disabled={disabled}
                      />
                      Share reason (visible to players)
                    </label>
                    <div className="field">
                      <label htmlFor={`${fieldPrefix}-notes`}>GM notes (private)</label>
                      <textarea
                        id={`${fieldPrefix}-notes`}
                        value={form.notes}
                        onChange={(event) =>
                          updateEdit(record.castMemberId, 'notes', event.target.value)
                        }
                        rows={2}
                        maxLength={10000}
                        disabled={disabled}
                      />
                    </div>
                    <div className="actions">
                      <button type="submit" disabled={disabled}>
                        {saving ? 'Saving…' : 'Save attendance'}
                      </button>
                    </div>
                  </form>
                );
              })}
            </div>
          )}

          {status && (
            <p role="status" className="status">
              {status}
            </p>
          )}
          {error && <ReloadAlert message={error} conflict={conflict} onReloadLatest={reloadLatest} />}
        </div>
      )}
    </div>
  );
}
