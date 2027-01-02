// SPDX-License-Identifier: GPL-3.0-or-later

import React, { useCallback, useEffect, useId, useState } from 'react';
import {
  ReloadAlert,
  ScheduleActionError,
  actionErrorMessage,
  isScheduleAdminUser,
  needsReload,
  scheduleRequest,
} from './schedule-actions.jsx';

function optionalText(value) {
  const trimmed = value.trim();
  return trimmed === '' ? null : trimmed;
}

const companionLinePattern = /^(Familiar|Animal Companion|Eidolon|Other):\s*(.*)$/;

function companionLine(companion) {
  if (typeof companion === 'string') return companion;
  const type = typeof companion?.type === 'string' ? companion.type : '';
  const name = typeof companion?.name === 'string' ? companion.name : '';
  if (!name) return '';
  if (!type || type === 'Other') {
    return companionLinePattern.test(name) ? `Other: ${name}` : name;
  }
  return `${type}: ${name}`;
}

function parseCompanions(value) {
  return value
    .split('\n')
    .map((line) => line.trim())
    .filter(Boolean)
    .map((line) => {
      const match = line.match(companionLinePattern);
      if (match && match[2].trim()) {
        return { type: match[1], name: match[2].trim() };
      }
      return { type: 'Other', name: line };
    });
}

function emptyCastForm() {
  return {
    character: '',
    discordId: '',
    discordName: '',
    realName: '',
    companions: '',
  };
}

function castFormFromMember(member) {
  return {
    character: member.character || '',
    discordId: member.discordId || '',
    discordName: member.discordName || '',
    realName: member.realName || '',
    companions: Array.isArray(member.companions)
      ? member.companions.map(companionLine).filter(Boolean).join('\n')
      : '',
  };
}

function castPayload(form) {
  return {
    character: form.character.trim(),
    discordId: optionalText(form.discordId),
    discordName: optionalText(form.discordName),
    realName: optionalText(form.realName),
    companions: parseCompanions(form.companions),
  };
}

function memberFromResponse(data) {
  return {
    id: data.id,
    character: data.character || '',
    discordId: data.discordId ?? null,
    discordName: data.discordName ?? null,
    realName: data.realName ?? null,
    is_gm: Boolean(data.is_gm),
    companions: Array.isArray(data.companions) ? data.companions : [],
    retired: Boolean(data.retired),
    retiredAt: data.retiredAt ?? null,
  };
}

function sortCast(list) {
  return [...list].sort((a, b) => {
    const retiredDiff = Number(Boolean(a.retired)) - Number(Boolean(b.retired));
    if (retiredDiff !== 0) return retiredDiff;
    const byName = String(a.character || '').localeCompare(String(b.character || ''), undefined, {
      sensitivity: 'base',
    });
    return byName || String(a.id || '').localeCompare(String(b.id || ''));
  });
}

async function configureRequest(path, options, onUnauthorized) {
  try {
    return await scheduleRequest(path, options);
  } catch (err) {
    if (err instanceof ScheduleActionError && err.status === 401) {
      onUnauthorized();
    }
    throw err;
  }
}

function CastPanel({ campaign, csrf, onUnauthorized, onRevision, onReloadLatest }) {
  const idPrefix = useId();
  const [loadState, setLoadState] = useState({ loading: true, error: '' });
  const [cast, setCast] = useState([]);
  const [addForm, setAddForm] = useState(emptyCastForm);
  const [adding, setAdding] = useState(false);
  const [addError, setAddError] = useState('');
  const [addConflict, setAddConflict] = useState(false);
  const [editId, setEditId] = useState('');
  const [editForm, setEditForm] = useState(emptyCastForm);
  const [editSaving, setEditSaving] = useState(false);
  const [editError, setEditError] = useState('');
  const [editConflict, setEditConflict] = useState(false);
  const [retireId, setRetireId] = useState('');
  const [retireSaving, setRetireSaving] = useState(false);
  const [retireError, setRetireError] = useState('');
  const [retireConflict, setRetireConflict] = useState(false);
  const [status, setStatus] = useState('');

  const loadCast = useCallback(
    async (signal) => {
      setLoadState({ loading: true, error: '' });
      try {
        const data = await scheduleRequest(
          `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}/cast`,
          { signal },
        );
        setCast(Array.isArray(data) ? data.map(memberFromResponse) : []);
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
    loadCast(controller.signal);
    return () => controller.abort();
  }, [loadCast]);

  const reloadLatest = () => {
    setAddError('');
    setAddConflict(false);
    setEditError('');
    setEditConflict(false);
    setRetireError('');
    setRetireConflict(false);
    onReloadLatest();
    loadCast();
  };

  const ended = campaign.status === 'ended';

  async function handleAdd(event) {
    event.preventDefault();
    if (adding || addConflict || ended) return;
    if (!addForm.character.trim()) {
      setAddError('Character name is required.');
      return;
    }
    setAdding(true);
    setAddError('');
    setAddConflict(false);
    setStatus('');
    try {
      const data = await configureRequest(
        `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}/cast`,
        {
          method: 'POST',
          body: castPayload(addForm),
          csrf,
          revision: campaign.revision,
        },
        onUnauthorized,
      );
      const created = memberFromResponse(data);
      setCast((previous) => sortCast([...previous.filter((m) => m.id !== created.id), created]));
      if (typeof data?.revision === 'number') onRevision(data.revision);
      setAddForm(emptyCastForm());
      setStatus(`Added ${created.character}.`);
    } catch (err) {
      if (needsReload(err)) setAddConflict(true);
      setAddError(actionErrorMessage(err));
    } finally {
      setAdding(false);
    }
  }

  function startEdit(member) {
    setEditId(member.id);
    setEditForm(castFormFromMember(member));
    setEditError('');
    setEditConflict(false);
    setRetireId('');
    setRetireError('');
    setRetireConflict(false);
    setStatus('');
  }

  async function handleEdit(event, member) {
    event.preventDefault();
    if (editSaving || editConflict || ended) return;
    if (!editForm.character.trim()) {
      setEditError('Character name is required.');
      return;
    }
    setEditSaving(true);
    setEditError('');
    setEditConflict(false);
    setStatus('');
    try {
      const data = await configureRequest(
        `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}/cast/${encodeURIComponent(member.id)}`,
        {
          method: 'PATCH',
          body: castPayload(editForm),
          csrf,
          revision: campaign.revision,
        },
        onUnauthorized,
      );
      const saved = memberFromResponse(data);
      setCast((previous) =>
        sortCast(previous.map((item) => (item.id === saved.id ? saved : item))),
      );
      if (typeof data?.revision === 'number') onRevision(data.revision);
      setEditId('');
      setEditForm(emptyCastForm());
      setStatus(`Saved ${saved.character}.`);
    } catch (err) {
      if (needsReload(err)) setEditConflict(true);
      setEditError(actionErrorMessage(err));
    } finally {
      setEditSaving(false);
    }
  }

  function startRetire(member) {
    setRetireId(member.id);
    setRetireError('');
    setRetireConflict(false);
    setEditId('');
    setEditError('');
    setEditConflict(false);
    setStatus('');
  }

  async function handleRetire(event, member) {
    event.preventDefault();
    if (retireSaving || retireConflict || ended) return;
    setRetireSaving(true);
    setRetireError('');
    setRetireConflict(false);
    setStatus('');
    try {
      const data = await configureRequest(
        `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}/cast/${encodeURIComponent(member.id)}`,
        {
          method: 'PATCH',
          body: { retired: true },
          csrf,
          revision: campaign.revision,
        },
        onUnauthorized,
      );
      const saved = memberFromResponse(data);
      setCast((previous) =>
        sortCast(previous.map((item) => (item.id === saved.id ? saved : item))),
      );
      if (typeof data?.revision === 'number') onRevision(data.revision);
      setRetireId('');
      setStatus(`Retired ${saved.character}.`);
    } catch (err) {
      if (needsReload(err)) setRetireConflict(true);
      setRetireError(actionErrorMessage(err));
    } finally {
      setRetireSaving(false);
    }
  }

  return (
    <section className="schedule-action" aria-labelledby={`${idPrefix}-cast-heading`}>
      <h3 id={`${idPrefix}-cast-heading`}>Configure cast</h3>
      <p className="hint">
        Active cast seats are used for attendance and notifications. The GM seat follows the
        campaign GM assignment.
      </p>
      {ended && <p className="hint">Ended campaigns cannot add, edit, or retire cast members.</p>}

      {loadState.loading && <p role="status">Loading cast…</p>}
      {loadState.error && (
        <div role="alert" className="error">
          <p>{loadState.error}</p>
          <button type="button" onClick={() => loadCast()}>
            Retry cast
          </button>
        </div>
      )}

      {!loadState.loading && !loadState.error && cast.length === 0 && (
        <p>No cast members yet.</p>
      )}

      {!loadState.loading && !loadState.error && cast.length > 0 && (
        <ul className="schedule-cast-list">
          {cast.map((member, index) => (
            <li key={member.id} className="schedule-cast-item">
              <div className="schedule-cast-head">
                <strong>{member.character}</strong>
                {member.is_gm && <span className="schedule-badge">GM</span>}
                {member.retired && <span className="schedule-badge">Retired</span>}
              </div>
              {!member.is_gm && !member.retired && !ended && editId !== member.id && (
                <div className="actions">
                  <button type="button" onClick={() => startEdit(member)}>
                    Edit
                  </button>
                  <button type="button" onClick={() => startRetire(member)}>
                    Retire
                  </button>
                </div>
              )}
              {member.is_gm && <p className="hint">Managed by the campaign GM assignment.</p>}

              {editId === member.id && (
                <form
                  className="schedule-slot-editor"
                  onSubmit={(event) => handleEdit(event, member)}
                  aria-label={`Edit ${member.character}`}
                >
                  <div className="schedule-action-grid">
                    <div className="field">
                      <label htmlFor={`${idPrefix}-edit-character-${index}`}>Character</label>
                      <input
                        id={`${idPrefix}-edit-character-${index}`}
                        type="text"
                        value={editForm.character}
                        onChange={(event) =>
                          setEditForm((previous) => ({
                            ...previous,
                            character: event.target.value,
                          }))
                        }
                        required
                        maxLength={120}
                        disabled={editSaving || editConflict}
                      />
                    </div>
                    <div className="field">
                      <label htmlFor={`${idPrefix}-edit-discord-id-${index}`}>Discord ID</label>
                      <input
                        id={`${idPrefix}-edit-discord-id-${index}`}
                        type="text"
                        value={editForm.discordId}
                        onChange={(event) =>
                          setEditForm((previous) => ({
                            ...previous,
                            discordId: event.target.value,
                          }))
                        }
                        maxLength={64}
                        disabled={editSaving || editConflict}
                      />
                    </div>
                    <div className="field">
                      <label htmlFor={`${idPrefix}-edit-discord-name-${index}`}>
                        Discord name
                      </label>
                      <input
                        id={`${idPrefix}-edit-discord-name-${index}`}
                        type="text"
                        value={editForm.discordName}
                        onChange={(event) =>
                          setEditForm((previous) => ({
                            ...previous,
                            discordName: event.target.value,
                          }))
                        }
                        maxLength={120}
                        disabled={editSaving || editConflict}
                      />
                    </div>
                    <div className="field">
                      <label htmlFor={`${idPrefix}-edit-real-name-${index}`}>Real name</label>
                      <input
                        id={`${idPrefix}-edit-real-name-${index}`}
                        type="text"
                        value={editForm.realName}
                        onChange={(event) =>
                          setEditForm((previous) => ({
                            ...previous,
                            realName: event.target.value,
                          }))
                        }
                        maxLength={120}
                        disabled={editSaving || editConflict}
                      />
                    </div>
                  </div>
                  <div className="field">
                    <label htmlFor={`${idPrefix}-edit-companions-${index}`}>
                      Companions (one per line, up to 30; e.g. Familiar: Fox)
                    </label>
                    <textarea
                      id={`${idPrefix}-edit-companions-${index}`}
                      value={editForm.companions}
                      onChange={(event) =>
                        setEditForm((previous) => ({
                          ...previous,
                          companions: event.target.value,
                        }))
                      }
                      rows={2}
                      disabled={editSaving || editConflict}
                    />
                  </div>
                  <div className="actions">
                    <button type="submit" disabled={editSaving || editConflict}>
                      {editSaving ? 'Saving…' : 'Save cast member'}
                    </button>
                    <button
                      type="button"
                      onClick={() => {
                        setEditId('');
                        setEditError('');
                        setEditConflict(false);
                      }}
                      disabled={editSaving}
                    >
                      Cancel
                    </button>
                  </div>
                </form>
              )}

              {editId === member.id && editError && (
                <ReloadAlert
                  message={editError}
                  conflict={editConflict}
                  onReloadLatest={reloadLatest}
                />
              )}

              {retireId === member.id && (
                <form
                  className="confirm-box"
                  onSubmit={(event) => handleRetire(event, member)}
                  aria-label={`Confirm retire ${member.character}`}
                >
                  <p>
                    Retire {member.character}? Retired cast stay on historical attendance but no
                    longer count as active cast.
                  </p>
                  <div className="actions">
                    <button type="submit" disabled={retireSaving || retireConflict}>
                      {retireSaving ? 'Retiring…' : 'Confirm retire'}
                    </button>
                    <button
                      type="button"
                      onClick={() => {
                        setRetireId('');
                        setRetireError('');
                        setRetireConflict(false);
                      }}
                      disabled={retireSaving}
                    >
                      Cancel
                    </button>
                  </div>
                </form>
              )}

              {retireId === member.id && retireError && (
                <ReloadAlert
                  message={retireError}
                  conflict={retireConflict}
                  onReloadLatest={reloadLatest}
                />
              )}
            </li>
          ))}
        </ul>
      )}

      {status && (
        <p role="status" className="status">
          {status}
        </p>
      )}

      {!loadState.loading && !loadState.error && !ended && (
        <form onSubmit={handleAdd} aria-label="Add cast member">
          <h4>Add cast member</h4>
          <div className="schedule-action-grid">
            <div className="field">
              <label htmlFor={`${idPrefix}-add-character`}>Character</label>
              <input
                id={`${idPrefix}-add-character`}
                type="text"
                value={addForm.character}
                onChange={(event) =>
                  setAddForm((previous) => ({ ...previous, character: event.target.value }))
                }
                required
                maxLength={120}
                disabled={adding || addConflict}
              />
            </div>
            <div className="field">
              <label htmlFor={`${idPrefix}-add-discord-id`}>Discord ID</label>
              <input
                id={`${idPrefix}-add-discord-id`}
                type="text"
                value={addForm.discordId}
                onChange={(event) =>
                  setAddForm((previous) => ({ ...previous, discordId: event.target.value }))
                }
                maxLength={64}
                disabled={adding || addConflict}
              />
            </div>
            <div className="field">
              <label htmlFor={`${idPrefix}-add-discord-name`}>Discord name</label>
              <input
                id={`${idPrefix}-add-discord-name`}
                type="text"
                value={addForm.discordName}
                onChange={(event) =>
                  setAddForm((previous) => ({ ...previous, discordName: event.target.value }))
                }
                maxLength={120}
                disabled={adding || addConflict}
              />
            </div>
            <div className="field">
              <label htmlFor={`${idPrefix}-add-real-name`}>Real name</label>
              <input
                id={`${idPrefix}-add-real-name`}
                type="text"
                value={addForm.realName}
                onChange={(event) =>
                  setAddForm((previous) => ({ ...previous, realName: event.target.value }))
                }
                maxLength={120}
                disabled={adding || addConflict}
              />
            </div>
          </div>
          <div className="field">
            <label htmlFor={`${idPrefix}-add-companions`}>
              Companions (one per line, up to 30; e.g. Familiar: Fox)
            </label>
            <textarea
              id={`${idPrefix}-add-companions`}
              value={addForm.companions}
              onChange={(event) =>
                setAddForm((previous) => ({ ...previous, companions: event.target.value }))
              }
              rows={2}
              disabled={adding || addConflict}
            />
          </div>
          <div className="actions">
            <button type="submit" disabled={adding || addConflict}>
              {adding ? 'Adding…' : 'Add cast member'}
            </button>
          </div>
        </form>
      )}

      {addError && (
        <ReloadAlert message={addError} conflict={addConflict} onReloadLatest={reloadLatest} />
      )}
    </section>
  );
}

function metadataFormFrom(campaign) {
  return {
    name: campaign.name || '',
    shortName: campaign.shortName || '',
    system: campaign.system || '',
    description: campaign.description || '',
    startNumber: String(campaign.startNumber ?? ''),
    gmId: campaign.gmId || '',
  };
}

function MetadataPanel({ campaign, csrf, onUnauthorized, onCampaignPatch, onRevision, onReloadLatest }) {
  const idPrefix = useId();
  const [form, setForm] = useState(() => metadataFormFrom(campaign));
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const [conflict, setConflict] = useState(false);
  const [status, setStatus] = useState('');

  async function handleSubmit(event) {
    event.preventDefault();
    if (saving || conflict) return;
    const startNumber = Number(form.startNumber);
    if (!Number.isInteger(startNumber) || startNumber < 1 || startNumber > 100000) {
      setError('Start number must be a whole number from 1 to 100000.');
      return;
    }
    if (!form.name.trim()) {
      setError('Campaign name is required.');
      return;
    }
    setSaving(true);
    setError('');
    setConflict(false);
    setStatus('');
    try {
      const data = await configureRequest(
        `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}`,
        {
          method: 'PATCH',
          body: {
            name: form.name,
            shortName: form.shortName,
            system: form.system,
            description: form.description,
            startNumber,
            gmId: form.gmId.trim(),
          },
          csrf,
          revision: campaign.revision,
        },
        onUnauthorized,
      );
      if (data && typeof data.id === 'string') {
        onCampaignPatch(data);
        setForm(metadataFormFrom(data));
        if (typeof data.revision === 'number') onRevision(data.revision);
      }
      setStatus('Campaign metadata saved.');
    } catch (err) {
      if (needsReload(err)) setConflict(true);
      setError(actionErrorMessage(err));
    } finally {
      setSaving(false);
    }
  }

  return (
    <section className="schedule-action" aria-labelledby={`${idPrefix}-metadata-heading`}>
      <h3 id={`${idPrefix}-metadata-heading`}>Campaign metadata</h3>
      <form onSubmit={handleSubmit} aria-label="Campaign metadata">
        <div className="schedule-action-grid">
          <div className="field">
            <label htmlFor={`${idPrefix}-name`}>Name</label>
            <input
              id={`${idPrefix}-name`}
              type="text"
              value={form.name}
              onChange={(event) =>
                setForm((previous) => ({ ...previous, name: event.target.value }))
              }
              required
              maxLength={200}
              disabled={saving || conflict}
            />
          </div>
          <div className="field">
            <label htmlFor={`${idPrefix}-short-name`}>Short name</label>
            <input
              id={`${idPrefix}-short-name`}
              type="text"
              value={form.shortName}
              onChange={(event) =>
                setForm((previous) => ({ ...previous, shortName: event.target.value }))
              }
              maxLength={200}
              disabled={saving || conflict}
            />
          </div>
          <div className="field">
            <label htmlFor={`${idPrefix}-system`}>System</label>
            <input
              id={`${idPrefix}-system`}
              type="text"
              value={form.system}
              onChange={(event) =>
                setForm((previous) => ({ ...previous, system: event.target.value }))
              }
              maxLength={200}
              disabled={saving || conflict}
            />
          </div>
          <div className="field">
            <label htmlFor={`${idPrefix}-start-number`}>Start number</label>
            <input
              id={`${idPrefix}-start-number`}
              type="number"
              min={1}
              max={100000}
              value={form.startNumber}
              onChange={(event) =>
                setForm((previous) => ({ ...previous, startNumber: event.target.value }))
              }
              required
              disabled={saving || conflict}
            />
          </div>
          <div className="field">
            <label htmlFor={`${idPrefix}-gm-id`}>GM account ID</label>
            <input
              id={`${idPrefix}-gm-id`}
              type="text"
              value={form.gmId}
              onChange={(event) =>
                setForm((previous) => ({ ...previous, gmId: event.target.value }))
              }
              required
              maxLength={128}
              disabled={saving || conflict}
            />
          </div>
        </div>
        <div className="field">
          <label htmlFor={`${idPrefix}-description`}>Description</label>
          <textarea
            id={`${idPrefix}-description`}
            value={form.description}
            onChange={(event) =>
              setForm((previous) => ({ ...previous, description: event.target.value }))
            }
            rows={3}
            maxLength={10000}
            disabled={saving || conflict}
          />
        </div>
        <div className="actions">
          <button type="submit" disabled={saving || conflict}>
            {saving ? 'Saving…' : 'Save metadata'}
          </button>
        </div>
      </form>
      {status && (
        <p role="status" className="status">
          {status}
        </p>
      )}
      {error && <ReloadAlert message={error} conflict={conflict} onReloadLatest={onReloadLatest} />}
    </section>
  );
}

function settingsFormFrom(settings) {
  return {
    updateNextTitle: Boolean(settings.updateNextTitle),
    updateNextTeaser: Boolean(settings.updateNextTeaser),
    generateTeaser: Boolean(settings.generateTeaser),
    calendarPosting: Boolean(settings.calendarPosting),
    calendarId: settings.calendarId || '',
    calendarSeriesId: settings.calendarSeriesId || '',
    autoPublish: Boolean(settings.autoPublish),
    foundryPosting: Boolean(settings.foundryPosting),
    prepDelivery: Boolean(settings.prepDelivery),
    titlePrefix: settings.titlePrefix || '',
    fixedTeaser: settings.fixedTeaser || '',
    documentFolder: settings.documentFolder || '',
    foundryWorld: settings.foundryWorld || '',
    guildId: settings.guildId || '',
    schedulingChannelId: settings.schedulingChannelId || '',
    notesChannelId: settings.notesChannelId || '',
    recordingChannelId: settings.recordingChannelId || '',
  };
}

function SettingsPanel({ campaign, me, csrf, onUnauthorized, onRevision, onReloadLatest }) {
  const idPrefix = useId();
  const [loadState, setLoadState] = useState({ loading: true, error: '' });
  const [folderState, setFolderState] = useState({
    loading: true,
    error: '',
    worker: null,
    folders: [],
  });
  const [form, setForm] = useState(() => settingsFormFrom({}));
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const [conflict, setConflict] = useState(false);
  const [status, setStatus] = useState('');

  const loadSettings = useCallback(
    async (signal) => {
      setLoadState({ loading: true, error: '' });
      try {
        const data = await scheduleRequest(
          `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}/settings`,
          { signal },
        );
        setForm(settingsFormFrom(data || {}));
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

  const loadFolders = useCallback(
    async (signal) => {
      setFolderState((previous) => ({ ...previous, loading: true, error: '' }));
      try {
        const data = await scheduleRequest('/api/folders', { signal });
        setFolderState({
          loading: false,
          error: '',
          worker: data?.worker || null,
          folders: Array.isArray(data?.folders) ? data.folders : [],
        });
      } catch (err) {
        if (err?.name === 'AbortError') return;
        if (err instanceof ScheduleActionError && err.status === 401) {
          onUnauthorized();
          return;
        }
        setFolderState((previous) => ({
          ...previous,
          loading: false,
          error: actionErrorMessage(err),
        }));
      }
    },
    [onUnauthorized],
  );

  useEffect(() => {
    const controller = new AbortController();
    loadSettings(controller.signal);
    loadFolders(controller.signal);
    return () => controller.abort();
  }, [loadSettings, loadFolders]);

  function update(field, value) {
    setForm((previous) => ({ ...previous, [field]: value }));
  }

  async function handleSubmit(event) {
    event.preventDefault();
    if (saving || conflict) return;
    if (form.foundryPosting && !form.foundryWorld.trim()) {
      setError(
        'Foundry posting needs a Foundry world name. Enter the world name or turn Foundry posting off, then save. Your draft is still here.',
      );
      return;
    }
    if (form.calendarPosting && (!form.calendarId.trim() || !form.calendarSeriesId.trim())) {
      setError(
        'Calendar posting needs both a calendar ID and a calendar series ID. Fill both or turn calendar posting off, then save. Your draft is still here.',
      );
      return;
    }
    const recordingChannelId = form.recordingChannelId.trim();
    const schedulingChannelId = form.schedulingChannelId.trim();
    const notesChannelId = form.notesChannelId.trim();
    if (
      recordingChannelId &&
      ((schedulingChannelId && recordingChannelId === schedulingChannelId) ||
        (notesChannelId && recordingChannelId === notesChannelId))
    ) {
      setError(
        'Recording voice channel ID must be different from the scheduling and session recap channel IDs. Update it, then save. Your draft is still here.',
      );
      return;
    }
    setSaving(true);
    setError('');
    setConflict(false);
    setStatus('');
    try {
      const data = await configureRequest(
        `/api/scheduler/campaigns/${encodeURIComponent(campaign.id)}/settings`,
        {
          method: 'PATCH',
          body: {
            mode: 'full',
            updateNextTitle: Boolean(form.updateNextTitle),
            updateNextTeaser: Boolean(form.updateNextTeaser),
            generateTeaser: Boolean(form.generateTeaser),
            calendarPosting: Boolean(form.calendarPosting),
            calendarId: form.calendarId.trim(),
            calendarSeriesId: form.calendarSeriesId.trim(),
            autoPublish: Boolean(form.autoPublish),
            foundryPosting: Boolean(form.foundryPosting),
            prepDelivery: Boolean(form.prepDelivery),
            notesDelivery: true,
            titlePrefix: form.titlePrefix,
            fixedTeaser: form.fixedTeaser,
            documentFolder: form.documentFolder,
            foundryWorld: form.foundryWorld.trim(),
            guildId: form.guildId.trim(),
            schedulingChannelId: form.schedulingChannelId.trim(),
            notesChannelId: form.notesChannelId.trim(),
            recordingChannelId: form.recordingChannelId.trim(),
          },
          csrf,
          revision: campaign.revision,
        },
        onUnauthorized,
      );
      setForm(settingsFormFrom(data || {}));
      if (typeof data?.revision === 'number') onRevision(data.revision);
      setStatus('Campaign settings saved.');
    } catch (err) {
      if (needsReload(err)) setConflict(true);
      setError(
        err instanceof ScheduleActionError && err.code === 'invalid_request'
          ? 'Check Campaign settings and try again: Discord IDs must be 17–20 digits, the document folder must come from the list, calendar and Foundry pairs must be complete, and the recording voice channel must differ from the scheduling and session recap channels. Your draft is still here.'
          : actionErrorMessage(err),
      );
    } finally {
      setSaving(false);
    }
  }

  const folderLabels = new Set(folderState.folders.map((folder) => folder.label));
  const folderUnavailable =
    Boolean(form.documentFolder) &&
    !folderState.loading &&
    !folderState.error &&
    !folderLabels.has(form.documentFolder);
  const workerOnline = folderState.worker?.online === true;
  const controlsDisabled = saving || conflict;

  return (
    <section className="schedule-action" aria-labelledby={`${idPrefix}-settings-heading`}>
      <h3 id={`${idPrefix}-settings-heading`}>Campaign settings</h3>
      <p className="hint">
        These settings are private administrator configuration and are not shown on the public
        calendar.
      </p>
      <p className="notice">
        Publishing is disabled by default at installation. Saving this form records campaign
        configuration only; it does not publish, post to Discord or Foundry, or send session notes.
      </p>
      <p role="status" className="hint">
        {typeof me?.hostedNotifications === 'boolean' && typeof me?.hostedPublishing === 'boolean'
          ? `Hosted notifications: ${me.hostedNotifications ? 'available' : 'not available'}. Hosted publishing: ${me.hostedPublishing ? 'available' : 'not available'}.`
          : 'Hosted notification and publishing availability is shown only to a live operator.'}
      </p>
      {loadState.loading && <p role="status">Loading settings…</p>}
      {loadState.error && (
        <div role="alert" className="error">
          <p>{loadState.error}</p>
          <button type="button" onClick={() => loadSettings()}>
            Retry settings
          </button>
        </div>
      )}
      {!loadState.loading && !loadState.error && (
        <form onSubmit={handleSubmit} aria-label="Campaign settings">
          <fieldset className="schedule-settings-group">
            <legend>Processing and document folder</legend>
            <p className="hint">
              Campaigns always use full processing and notes delivery. These are fixed, not user
              toggles.
            </p>
            <div className="schedule-action-grid">
              <div className="field">
                <label htmlFor={`${idPrefix}-document-folder`}>Document folder</label>
                <select
                  id={`${idPrefix}-document-folder`}
                  value={form.documentFolder}
                  onChange={(event) => update('documentFolder', event.target.value)}
                  disabled={controlsDisabled || folderState.loading}
                >
                  <option value="">
                    {folderState.loading ? 'Loading folders…' : 'Select a document folder'}
                  </option>
                  {form.documentFolder && !folderLabels.has(form.documentFolder) && (
                    <option value={form.documentFolder}>
                      {form.documentFolder}
                      {!folderState.loading && !folderState.error
                        ? ' (unavailable — choose another)'
                        : ''}
                    </option>
                  )}
                  {folderState.folders.map((folder) => (
                    <option key={folder.id} value={folder.label}>
                      {folder.label}
                    </option>
                  ))}
                </select>
                <div className="actions">
                  <button
                    type="button"
                    onClick={() => loadFolders()}
                    disabled={folderState.loading || controlsDisabled}
                  >
                    {folderState.loading ? 'Refreshing…' : 'Refresh folders'}
                  </button>
                </div>
                {folderState.error && (
                  <div role="alert" className="error">
                    <p>{folderState.error} Your settings draft is still here.</p>
                    <button type="button" onClick={() => loadFolders()}>
                      Retry folders
                    </button>
                  </div>
                )}
                {!folderState.loading && !folderState.error && !workerOnline && (
                  <p role="status" className="hint">
                    Document worker is offline. Saved folder label:{' '}
                    {form.documentFolder || 'not set'}. Reconnect the worker, then refresh folders.
                  </p>
                )}
                {!folderState.loading &&
                  !folderState.error &&
                  workerOnline &&
                  folderState.folders.length === 0 && (
                    <p className="hint">
                      No document folders are available yet. Refresh folders after the worker
                      discovers one.
                    </p>
                  )}
                {folderUnavailable && (
                  <p role="status" className="hint">
                    “{form.documentFolder}” is not in the current folder list. Refresh folders or
                    choose an exact available label; your draft is preserved.
                  </p>
                )}
              </div>
              <div className="field">
                <span className="field-label">Processing mode</span>
                <p className="readonly-value">Full processing, notes delivery on</p>
              </div>
            </div>
          </fieldset>

          <fieldset className="schedule-settings-group">
            <legend>Discord channels</legend>
            <p className="hint">
              Use separate IDs for the Discord server, recording voice channel, scheduling channel,
              and session recap (notes) channel. The recording voice channel must differ from the
              scheduling and session recap channels; scheduling and session recap may share a text
              channel.
            </p>
            <div className="schedule-action-grid">
              <div className="field">
                <label htmlFor={`${idPrefix}-guild-id`}>Discord server (guild) ID</label>
                <input
                  id={`${idPrefix}-guild-id`}
                  type="text"
                  inputMode="numeric"
                  value={form.guildId}
                  onChange={(event) => update('guildId', event.target.value)}
                  minLength={17}
                  maxLength={20}
                  disabled={controlsDisabled}
                />
              </div>
              <div className="field">
                <label htmlFor={`${idPrefix}-recording-channel`}>
                  Recording voice channel ID
                </label>
                <input
                  id={`${idPrefix}-recording-channel`}
                  type="text"
                  inputMode="numeric"
                  value={form.recordingChannelId}
                  onChange={(event) => update('recordingChannelId', event.target.value)}
                  minLength={17}
                  maxLength={20}
                  disabled={controlsDisabled}
                />
              </div>
              <div className="field">
                <label htmlFor={`${idPrefix}-scheduling-channel`}>Scheduling channel ID</label>
                <input
                  id={`${idPrefix}-scheduling-channel`}
                  type="text"
                  inputMode="numeric"
                  value={form.schedulingChannelId}
                  onChange={(event) => update('schedulingChannelId', event.target.value)}
                  minLength={17}
                  maxLength={20}
                  disabled={controlsDisabled}
                />
              </div>
              <div className="field">
                <label htmlFor={`${idPrefix}-notes-channel`}>
                  Session recap (notes) channel ID
                </label>
                <input
                  id={`${idPrefix}-notes-channel`}
                  type="text"
                  inputMode="numeric"
                  value={form.notesChannelId}
                  onChange={(event) => update('notesChannelId', event.target.value)}
                  minLength={17}
                  maxLength={20}
                  disabled={controlsDisabled}
                />
              </div>
            </div>
          </fieldset>

          <fieldset className="schedule-settings-group">
            <legend>Calendar and Foundry</legend>
            <label className="schedule-choice">
              <input
                type="checkbox"
                checked={form.calendarPosting}
                onChange={(event) => update('calendarPosting', event.target.checked)}
                disabled={controlsDisabled}
              />
              Calendar posting
            </label>
            <div className="schedule-action-grid">
              <div className="field">
                <label htmlFor={`${idPrefix}-calendar-id`}>Calendar ID</label>
                <input
                  id={`${idPrefix}-calendar-id`}
                  type="text"
                  value={form.calendarId}
                  onChange={(event) => update('calendarId', event.target.value)}
                  maxLength={256}
                  disabled={controlsDisabled}
                />
              </div>
              <div className="field">
                <label htmlFor={`${idPrefix}-calendar-series-id`}>Calendar series ID</label>
                <input
                  id={`${idPrefix}-calendar-series-id`}
                  type="text"
                  value={form.calendarSeriesId}
                  onChange={(event) => update('calendarSeriesId', event.target.value)}
                  maxLength={256}
                  disabled={controlsDisabled}
                />
              </div>
            </div>
            <p className="hint">Both IDs are required when calendar posting is enabled.</p>
            <label className="schedule-choice">
              <input
                type="checkbox"
                checked={form.foundryPosting}
                onChange={(event) => update('foundryPosting', event.target.checked)}
                disabled={controlsDisabled}
              />
              Foundry posting
            </label>
            <div className="field">
              <label htmlFor={`${idPrefix}-foundry-world`}>Foundry world</label>
              <input
                id={`${idPrefix}-foundry-world`}
                type="text"
                value={form.foundryWorld}
                onChange={(event) => update('foundryWorld', event.target.value)}
                maxLength={200}
                disabled={controlsDisabled}
              />
            </div>
            <p className="hint">A Foundry world is required when Foundry posting is enabled.</p>
          </fieldset>

          <fieldset className="schedule-settings-group">
            <legend>Next-session content and automation</legend>
            <label className="schedule-choice">
              <input
                type="checkbox"
                checked={form.generateTeaser}
                onChange={(event) => update('generateTeaser', event.target.checked)}
                disabled={controlsDisabled}
              />
              Generate teaser
            </label>
            <label className="schedule-choice">
              <input
                type="checkbox"
                checked={form.updateNextTitle}
                onChange={(event) => update('updateNextTitle', event.target.checked)}
                disabled={controlsDisabled}
              />
              Update next title (internal lock)
            </label>
            <label className="schedule-choice">
              <input
                type="checkbox"
                checked={form.updateNextTeaser}
                onChange={(event) => update('updateNextTeaser', event.target.checked)}
                disabled={controlsDisabled}
              />
              Update next teaser (internal lock)
            </label>
            <div className="field">
              <label htmlFor={`${idPrefix}-title-prefix`}>Title prefix</label>
              <input
                id={`${idPrefix}-title-prefix`}
                type="text"
                value={form.titlePrefix}
                onChange={(event) => update('titlePrefix', event.target.value)}
                maxLength={200}
                disabled={controlsDisabled}
              />
            </div>
            <div className="field">
              <label htmlFor={`${idPrefix}-fixed-teaser`}>Fixed teaser</label>
              <textarea
                id={`${idPrefix}-fixed-teaser`}
                value={form.fixedTeaser}
                onChange={(event) => update('fixedTeaser', event.target.value)}
                rows={3}
                maxLength={10000}
                disabled={controlsDisabled}
              />
            </div>
            <label className="schedule-choice">
              <input
                type="checkbox"
                checked={form.autoPublish}
                onChange={(event) => update('autoPublish', event.target.checked)}
                disabled
              />
              Auto-publish (not available for hosted use)
            </label>
            <label className="schedule-choice">
              <input
                type="checkbox"
                checked={form.prepDelivery}
                onChange={(event) => update('prepDelivery', event.target.checked)}
                disabled
              />
              Prep delivery (not available for hosted use)
            </label>
            <p className="hint">
              Auto-publish and prep delivery are not available for hosted use. Stored values are
              preserved when saving; no automatic publication or prep delivery runs.
            </p>
          </fieldset>

          <div className="actions">
            <button type="submit" disabled={controlsDisabled}>
              {saving ? 'Saving…' : 'Save settings'}
            </button>
          </div>
        </form>
      )}
      {status && (
        <p role="status" className="status">
          {status}
        </p>
      )}
      {error && <ReloadAlert message={error} conflict={conflict} onReloadLatest={onReloadLatest} />}
    </section>
  );
}

export default function ScheduleConfigure({
  campaign,
  me,
  csrf,
  onUnauthorized,
  onCampaignPatch,
  onRevision,
  onReloadLatest,
}) {
  const isAdmin = isScheduleAdminUser(me);
  return (
    <div className="schedule-configure">
      {isAdmin ? (
        <>
          <CastPanel
            campaign={campaign}
            csrf={csrf}
            onUnauthorized={onUnauthorized}
            onRevision={onRevision}
            onReloadLatest={onReloadLatest}
          />
          <MetadataPanel
            campaign={campaign}
            csrf={csrf}
            onUnauthorized={onUnauthorized}
            onCampaignPatch={onCampaignPatch}
            onRevision={onRevision}
            onReloadLatest={onReloadLatest}
          />
          <SettingsPanel
            campaign={campaign}
            me={me}
            csrf={csrf}
            onUnauthorized={onUnauthorized}
            onRevision={onRevision}
            onReloadLatest={onReloadLatest}
          />
        </>
      ) : (
        <section className="schedule-action">
          <h3>Cast, campaign metadata, and settings</h3>
          <p className="hint">
            Only a live normal super administrator can change cast, campaign metadata, or settings.
          </p>
        </section>
      )}
    </div>
  );
}
