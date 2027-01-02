// SPDX-License-Identifier: GPL-3.0-or-later

import React, { useCallback, useEffect, useMemo, useState } from 'react';
import {
  ScheduleManagement,
  SlotRowActions,
  canManageSchedule,
  isScheduleAdminUser,
} from './schedule-actions.jsx';
import ScheduleConfigure from './schedule-configure.jsx';
import SlotAttendance from './schedule-attendance.jsx';
import { EditorialPanel } from './editorial.jsx';

class ScheduleApiError extends Error {
  constructor(status, code) {
    super(code || `HTTP ${status}`);
    this.name = 'ScheduleApiError';
    this.status = status;
    this.code = code;
  }
}

function scheduleErrorMessage(err) {
  if (!(err instanceof ScheduleApiError)) {
    return 'Network error. Check your connection and try again.';
  }
  if (err.status === 401) return 'Your session has ended. Sign in again to continue.';
  if (err.status === 403) return 'Access denied. This schedule is not available to your account.';
  if (err.status === 404) return 'That campaign was not found.';
  return `The schedule request failed (${err.status}). Try again.`;
}

async function getScheduleJSON(path, signal) {
  const response = await fetch(path, {
    headers: { Accept: 'application/json' },
    signal,
    credentials: 'same-origin',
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
    throw new ScheduleApiError(
      response.status,
      data && typeof data.error === 'string' ? data.error : '',
    );
  }
  return data;
}

function browserZone() {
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
    const get = (type) => parts.find((part) => part.type === type)?.value || '';
    return {
      date: `${get('year')}-${get('month')}-${get('day')}`,
      time: `${get('hour')}:${get('minute')}`,
    };
  } catch {
    return null;
  }
}

function initialScheduleParams() {
  let params;
  try {
    params = new URLSearchParams(window.location.search);
  } catch {
    params = new URLSearchParams();
  }
  const rawTz = params.get('tz');
  let tz = browserZone();
  if (rawTz) {
    try {
      new Intl.DateTimeFormat('en-GB', { timeZone: rawTz }).format();
      tz = rawTz;
    } catch {
      tz = browserZone();
    }
  }
  const flag = (key, fallback) =>
    params.has(key) ? params.get(key) !== '0' && params.get(key) !== 'false' : fallback;
  return {
    tz,
    skipped: flag('skipped', true),
    paused: flag('paused', true),
    setup: flag('setup', true),
    view: params.get('view') === 'timeline' ? 'timeline' : 'agenda',
  };
}

const CAMPAIGN_STATUS_LABELS = {
  setup: 'Setup',
  active: 'Active',
  paused: 'Paused',
  ended: 'Ended',
};

function campaignStatusLabel(status) {
  return CAMPAIGN_STATUS_LABELS[status] || status || 'Unknown';
}

function slotLabel(slot) {
  if (slot.sessionZero) return 'Session 0';
  if (slot.number !== null && slot.number !== undefined) return `Session ${slot.number}`;
  if (slot.skipped) return 'Skipped session';
  if (slot.cancelled) return 'Cancelled session';
  if (slot.extra) return 'Extra session';
  return 'Unnumbered session';
}

function slotTime(slot) {
  if (slot.start && slot.timezone) {
    const start = new Date(slot.start);
    if (!Number.isNaN(start.getTime())) {
      try {
        return new Intl.DateTimeFormat('en-GB', {
          timeZone: slot.timezone,
          hour: '2-digit',
          minute: '2-digit',
          hourCycle: 'h23',
        }).format(start);
      } catch {
        // Fall through to the raw marker below.
      }
    }
  }
  if (slot.timeOverride) return slot.timeOverride;
  return typeof slot.start === 'string' && slot.start.length >= 16 ? slot.start.slice(11, 16) : '';
}

function slotStatuses(slot) {
  const labels = [];
  if (slot.cancelled) labels.push('Cancelled');
  if (slot.skipped) labels.push('Skipped');
  if (slot.sessionZero) labels.push('Session 0');
  if (slot.extra) labels.push('Extra');
  if (slot.locked) labels.push('Locked');
  if (slot.manual) labels.push('Manual');
  return labels;
}

function sortSlots(slots) {
  return [...slots].sort((a, b) => {
    const aTime = Date.parse(a.start || '');
    const bTime = Date.parse(b.start || '');
    if (!Number.isNaN(aTime) && !Number.isNaN(bTime) && aTime !== bTime) return aTime - bTime;
    if (a.date !== b.date) return (a.date || '').localeCompare(b.date || '');
    return (a.id || '').localeCompare(b.id || '');
  });
}

function completedRecapSlot(slot, now = Date.now()) {
  if (!slot || slot.number === null || slot.number === undefined) return false;
  if (slot.skipped || slot.cancelled) return false;
  if (typeof slot.start !== 'string' || !slot.start) return false;
  if (slot.duration === null || slot.duration === undefined) return false;
  const start = Date.parse(slot.start);
  const duration = Number(slot.duration);
  if (Number.isNaN(start) || !Number.isFinite(duration) || duration < 0) return false;
  return start + duration * 60 * 1000 < now;
}

function ScheduleRows({ rows, view, viewerTz, slotActions }) {
  return (
    <ol
      className={`schedule-rows schedule-${view}`}
      aria-label={view === 'agenda' ? 'Agenda sessions' : 'Timeline sessions'}
    >
      {rows.map((slot) => {
        const statuses = slotStatuses(slot);
        const duration = Number(slot.duration);
        const viewerShown = zoneParts(slot.start, viewerTz);
        const ownShown = viewerShown ? null : zoneParts(slot.start, slot.timezone);
        const shown = viewerShown || ownShown;
        const shownZone = viewerShown
          ? viewerTz
          : ownShown
            ? slot.timezone
            : slot.timezone || 'Zone not specified';
        const shownDate = shown?.date || slot.date || 'Date not set';
        const shownTime = shown?.time || slotTime(slot) || 'Time not set';
        return (
          <li
            key={slot.id}
            className={`schedule-row${slot.skipped ? ' is-skipped' : ''}${
              slot.cancelled ? ' is-cancelled' : ''
            }`}
          >
            <div className="schedule-row-when">
              <time dateTime={slot.start || slot.date || undefined}>{shownDate}</time>
              <span className="schedule-row-time">
                {shownTime}{' '}
                <span className="schedule-row-zone">{shownZone}</span>
              </span>
              {Number.isFinite(duration) && duration > 0 && (
                <span className="schedule-row-duration">{duration} min</span>
              )}
            </div>
            <div className="schedule-row-body">
              <p className="schedule-row-title">
                {slotLabel(slot)}
                {slot.title ? ` — ${slot.title}` : ''}
              </p>
              {slot.teaser && <p className="schedule-row-teaser">{slot.teaser}</p>}
              {statuses.length > 0 && (
                <div className="schedule-row-status" aria-label="Session status">
                  {statuses.map((label) => (
                    <span key={label} className="schedule-badge">
                      {label}
                    </span>
                  ))}
                </div>
              )}
              {slotActions && slotActions(slot)}
            </div>
          </li>
        );
      })}
    </ol>
  );
}

function SetupNextSteps({ campaign }) {
  return (
    <section className="schedule-action setup-next-steps" aria-labelledby="setup-next-steps-heading">
      <h3 id="setup-next-steps-heading">Next steps to activate {campaign.name}</h3>
      <p className="hint">This campaign is in Setup. Nothing is published or processed yet.</p>
      <ol className="setup-step-list">
        <li>
          <strong>Add cast:</strong> add the GM seat alignment and at least one player under
          Configure cast.
        </li>
        <li>
          <strong>Configure settings:</strong> choose an exact document folder, set the Discord
          server, recording voice, scheduling, and session recap channels (recording voice must
          differ from both text channels; scheduling and session recap may share one), and save
          Campaign settings. Campaigns always use full processing and notes delivery.
        </li>
        <li>
          <strong>Add dates:</strong> save a recurrence rule or add a future one-off session.
        </li>
        <li>
          <strong>Activate:</strong> use Campaign lifecycle → Launch campaign. If something is
          missing, the error under Campaign lifecycle names the next step.
        </li>
      </ol>
    </section>
  );
}

export function SchedulePage({
  campaignId = null,
  Link,
  onUnauthorized,
  me = null,
  csrf = '',
  heading = 'Schedule campaigns',
}) {
  const initialQuery = useMemo(() => initialScheduleParams(), []);
  const [campaignsState, setCampaignsState] = useState({
    loading: true,
    campaigns: [],
    error: '',
  });
  const [slotsState, setSlotsState] = useState({
    loading: false,
    slots: [],
    error: '',
  });
  const [view, setView] = useState(initialQuery.view);
  const [viewerTz, setViewerTz] = useState(initialQuery.tz);
  const [showSkipped, setShowSkipped] = useState(initialQuery.skipped);
  const [showPaused, setShowPaused] = useState(initialQuery.paused);
  const [showSetup, setShowSetup] = useState(initialQuery.setup);
  const [openRecapSlotId, setOpenRecapSlotId] = useState(null);

  useEffect(() => {
    const params = new URLSearchParams(window.location.search);
    params.set('tz', viewerTz);
    params.set('skipped', showSkipped ? '1' : '0');
    params.set('paused', showPaused ? '1' : '0');
    params.set('setup', showSetup ? '1' : '0');
    if (view === 'timeline') params.set('view', 'timeline');
    else params.delete('view');
    const next = `${window.location.pathname}?${params.toString()}`;
    if (`${window.location.pathname}${window.location.search}` !== next) {
      window.history.replaceState(window.history.state, '', next);
    }
  }, [viewerTz, showSkipped, showPaused, showSetup, view]);

  const localTimeZone = useMemo(() => browserZone(), []);
  const zoneOptions = useMemo(() => {
    const zones = new Set([localTimeZone, 'UTC', viewerTz]);
    try {
      if (typeof Intl.supportedValuesOf === 'function') {
        for (const zone of Intl.supportedValuesOf('timeZone')) zones.add(zone);
      }
    } catch {
      // Keep the smaller built-in list of options.
    }
    return Array.from(zones)
      .filter(Boolean)
      .sort((a, b) => a.localeCompare(b));
  }, [localTimeZone, viewerTz]);

  const loadCampaigns = useCallback(
    async (signal) => {
      setCampaignsState((previous) => ({ ...previous, loading: true, error: '' }));
      try {
        const data = await getScheduleJSON('/api/scheduler/campaigns', signal);
        setCampaignsState({
          loading: false,
          campaigns: Array.isArray(data) ? data : [],
          error: '',
        });
      } catch (err) {
        if (err?.name === 'AbortError') return;
        if (err instanceof ScheduleApiError && err.status === 401) {
          onUnauthorized();
          return;
        }
        setCampaignsState({
          loading: false,
          campaigns: [],
          error: scheduleErrorMessage(err),
        });
      }
    },
    [onUnauthorized],
  );

  useEffect(() => {
    const controller = new AbortController();
    loadCampaigns(controller.signal);
    return () => controller.abort();
  }, [loadCampaigns]);

  const selected =
    campaignId && !campaignsState.loading && !campaignsState.error
      ? campaignsState.campaigns.find((campaign) => campaign.id === campaignId) || null
      : null;
  const selectedId = selected ? selected.id : null;

  useEffect(() => {
    setOpenRecapSlotId(null);
  }, [selectedId]);

  const patchCampaign = useCallback((patch) => {
    if (!patch || typeof patch.id !== 'string') return;
    setCampaignsState((previous) => ({
      ...previous,
      campaigns: previous.campaigns.map((campaign) =>
        campaign.id === patch.id ? { ...campaign, ...patch } : campaign,
      ),
    }));
  }, []);

  const updateRevision = useCallback(
    (revision) => {
      if (typeof revision !== 'number') return;
      setCampaignsState((previous) => ({
        ...previous,
        campaigns: previous.campaigns.map((campaign) =>
          campaign.id === selectedId ? { ...campaign, revision } : campaign,
        ),
      }));
    },
    [selectedId],
  );

  const loadSlots = useCallback(
    async (signal, quiet = false) => {
      if (!selectedId) {
        setSlotsState({ loading: false, slots: [], error: '' });
        return;
      }
      if (!quiet) setSlotsState({ loading: true, slots: [], error: '' });
      try {
        const data = await getScheduleJSON(
          `/api/scheduler/campaigns/${encodeURIComponent(selectedId)}/slots`,
          signal,
        );
        setSlotsState({
          loading: false,
          slots: Array.isArray(data) ? data : [],
          error: '',
        });
      } catch (err) {
        if (err?.name === 'AbortError') return;
        if (err instanceof ScheduleApiError && err.status === 401) {
          onUnauthorized();
          return;
        }
        setSlotsState((previous) =>
          quiet
            ? { ...previous, error: scheduleErrorMessage(err) }
            : { loading: false, slots: [], error: scheduleErrorMessage(err) },
        );
      }
    },
    [selectedId, onUnauthorized],
  );

  useEffect(() => {
    const controller = new AbortController();
    loadSlots(controller.signal);
    return () => controller.abort();
  }, [loadSlots]);

  const refreshSlots = useCallback(() => {
    loadSlots(undefined, true);
  }, [loadSlots]);

  const reloadSelected = useCallback(async () => {
    await Promise.all([loadCampaigns(), loadSlots()]);
  }, [loadCampaigns, loadSlots]);

  const isAdmin = isScheduleAdminUser(me);
  const canEditSelected = Boolean(selected && canManageSchedule(selected, me));
  const visibleCampaigns = campaignsState.campaigns.filter((campaign) => {
    if (campaign.status === 'setup' && !showSetup) return false;
    if (campaign.status === 'paused' && !showPaused) return false;
    return true;
  });

  const visibleRows = sortSlots(
    slotsState.slots.filter((slot) => showSkipped || !slot.skipped),
  );

  return (
    <div className="schedule">
      <section aria-labelledby="schedule-campaigns-heading" className="schedule-panel">
        <div className="section-head">
          <h2 id="schedule-campaigns-heading">{heading}</h2>
          {isAdmin && <Link to="/schedule/new">New campaign</Link>}
        </div>

        {!campaignsState.loading &&
          !campaignsState.error &&
          campaignsState.campaigns.length > 0 && (
            <fieldset className="schedule-filters">
              <legend>Campaign status filters</legend>
              <div className="schedule-control-row">
                <label className="schedule-choice">
                  <input
                    type="checkbox"
                    checked={showSetup}
                    onChange={(event) => setShowSetup(event.target.checked)}
                  />
                  Show setup campaigns
                </label>
                <label className="schedule-choice">
                  <input
                    type="checkbox"
                    checked={showPaused}
                    onChange={(event) => setShowPaused(event.target.checked)}
                  />
                  Show paused campaigns
                </label>
              </div>
            </fieldset>
          )}

        {campaignsState.loading && <p role="status">Loading schedule campaigns…</p>}

        {campaignsState.error && (
          <div role="alert" className="error">
            <p>{campaignsState.error}</p>
            <button type="button" onClick={() => loadCampaigns()}>
              Retry campaigns
            </button>
          </div>
        )}

        {!campaignsState.loading &&
          !campaignsState.error &&
          campaignsState.campaigns.length === 0 && (
            <p>No schedule campaigns are available for this account.</p>
          )}

        {!campaignsState.loading &&
          !campaignsState.error &&
          campaignsState.campaigns.length > 0 &&
          visibleCampaigns.length === 0 && (
            <p>All campaigns are hidden by the current status filters.</p>
          )}

        {!campaignsState.error && visibleCampaigns.length > 0 && (
          <ul className="schedule-campaign-list">
            {visibleCampaigns.map((campaign) => {
              const isSelected = campaign.id === campaignId;
              return (
                <li
                  key={campaign.id}
                  className={`schedule-card${isSelected ? ' is-selected' : ''}`}
                >
                  <Link
                    to={`/schedule/${encodeURIComponent(campaign.id)}`}
                    className="schedule-card-link"
                    aria-current={isSelected ? 'page' : undefined}
                  >
                    <span className="schedule-card-title">{campaign.name}</span>
                    <span className="schedule-card-meta">
                      <span
                        className="schedule-badge"
                        aria-label={`Campaign status: ${campaignStatusLabel(campaign.status)}`}
                      >
                        {campaignStatusLabel(campaign.status)}
                      </span>
                      {campaign.system && <span>{campaign.system}</span>}
                      {campaign.shortName && campaign.shortName !== campaign.name && (
                        <span>{campaign.shortName}</span>
                      )}
                    </span>
                  </Link>
                  {campaign.description && (
                    <p className="schedule-card-description">{campaign.description}</p>
                  )}
                </li>
              );
            })}
          </ul>
        )}

        {!campaignId && !campaignsState.loading && !campaignsState.error && (
          <p>Select a campaign to view its schedule.</p>
        )}
      </section>

      {campaignId && (
        <section aria-labelledby="schedule-calendar-heading" className="schedule-panel">
          <div className="section-head">
            <h2 id="schedule-calendar-heading">
              {selected ? `${selected.name} sessions` : 'Schedule'}
            </h2>
            <Link to="/schedule">All schedules</Link>
          </div>

          {campaignsState.loading && <p role="status">Loading campaign calendar…</p>}

          {!campaignsState.loading && !campaignsState.error && !selected && (
            <p role="alert" className="error">
              That campaign was not found or is not available to your account.
            </p>
          )}

          {selected && (
            <>
              {selected.description && <p className="hint">{selected.description}</p>}

              <div className="schedule-controls">
                <div className="field">
                  <label htmlFor="schedule-viewer-timezone">Viewer timezone</label>
                  <select
                    id="schedule-viewer-timezone"
                    value={viewerTz}
                    onChange={(event) => setViewerTz(event.target.value)}
                  >
                    {zoneOptions.map((zone) => (
                      <option key={zone} value={zone}>
                        {zone}
                        {zone === localTimeZone ? ' (local)' : ''}
                      </option>
                    ))}
                  </select>
                </div>
                <fieldset>
                  <legend>Calendar view</legend>
                  <div className="schedule-control-row">
                    <label className="schedule-choice">
                      <input
                        type="radio"
                        name="schedule-view"
                        value="agenda"
                        checked={view === 'agenda'}
                        onChange={() => setView('agenda')}
                      />
                      Agenda
                    </label>
                    <label className="schedule-choice">
                      <input
                        type="radio"
                        name="schedule-view"
                        value="timeline"
                        checked={view === 'timeline'}
                        onChange={() => setView('timeline')}
                      />
                      Timeline
                    </label>
                  </div>
                </fieldset>
                <label className="schedule-choice schedule-skip-toggle">
                  <input
                    type="checkbox"
                    checked={showSkipped}
                    onChange={(event) => setShowSkipped(event.target.checked)}
                  />
                  Show skipped sessions
                </label>
              </div>

              {canEditSelected && (
                <>
                  {isAdmin && selected.status === 'setup' && (
                    <SetupNextSteps campaign={selected} />
                  )}
                  <ScheduleConfigure
                    key={`configure-${selected.id}`}
                    campaign={selected}
                    me={me}
                    csrf={csrf}
                    onUnauthorized={onUnauthorized}
                    onCampaignPatch={patchCampaign}
                    onRevision={updateRevision}
                    onReloadLatest={reloadSelected}
                  />
                  <ScheduleManagement
                    key={selected.id}
                    campaign={selected}
                    me={me}
                    csrf={csrf}
                    viewerTz={viewerTz}
                    onUnauthorized={onUnauthorized}
                    onCampaignPatch={patchCampaign}
                    onRevision={updateRevision}
                    onSlotsRefresh={refreshSlots}
                    onReloadLatest={reloadSelected}
                  />
                </>
              )}

              {slotsState.loading && <p role="status">Loading sessions…</p>}

              {slotsState.error && (
                <div role="alert" className="error">
                  <p>{slotsState.error}</p>
                  <button type="button" onClick={() => loadSlots()}>
                    Retry sessions
                  </button>
                </div>
              )}

              {!slotsState.loading && !slotsState.error && (
                <p role="status" className="schedule-count">
                  Showing {visibleRows.length} of {slotsState.slots.length} sessions.
                </p>
              )}

              {!slotsState.loading && !slotsState.error && visibleRows.length === 0 && (
                <p>
                  {slotsState.slots.length > 0
                    ? 'All sessions are skipped. Turn on “Show skipped sessions” to see them.'
                    : 'No scheduled sessions yet.'}
                </p>
              )}

              {!slotsState.loading && !slotsState.error && visibleRows.length > 0 && (
                <ScheduleRows
                  rows={visibleRows}
                  view={view}
                  viewerTz={viewerTz}
                  slotActions={(slot) => (
                    <>
                      {canEditSelected && (
                        <SlotRowActions
                          campaign={selected}
                          slot={slot}
                          allSlots={slotsState.slots}
                          me={me}
                          csrf={csrf}
                          viewerTz={viewerTz}
                          canEdit={canEditSelected}
                          onUnauthorized={onUnauthorized}
                          onRevision={updateRevision}
                          onSlotsRefresh={refreshSlots}
                          onReloadLatest={reloadSelected}
                        />
                      )}
                      {isAdmin && (
                        <SlotAttendance
                          campaign={selected}
                          slot={slot}
                          csrf={csrf}
                          canManage
                          onUnauthorized={onUnauthorized}
                          onRevision={updateRevision}
                          onReloadLatest={reloadSelected}
                        />
                      )}
                      {isAdmin && me?.managedEditorial === true && completedRecapSlot(slot) && (
                        <>
                          <button
                            type="button"
                            aria-expanded={openRecapSlotId === slot.id}
                            aria-controls={`schedule-recap-${slot.id}`}
                            onClick={() =>
                              setOpenRecapSlotId((current) =>
                                current === slot.id ? null : slot.id,
                              )
                            }
                          >
                            Private recap
                          </button>
                          {openRecapSlotId === slot.id && (
                            <div
                              id={`schedule-recap-${slot.id}`}
                              className="schedule-slot-actions"
                              style={{ minWidth: 0 }}
                            >
                              <EditorialPanel
                                key={`${selected.id}:${slot.id}`}
                                campaign={{ ...selected, slot }}
                                csrf={csrf}
                                onUnauthorized={onUnauthorized}
                                onRevision={updateRevision}
                                managedOnly
                              />
                            </div>
                          )}
                        </>
                      )}
                    </>
                  )}
                />
              )}
            </>
          )}
        </section>
      )}
    </div>
  );
}

export default SchedulePage;
