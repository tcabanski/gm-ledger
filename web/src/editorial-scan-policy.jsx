// SPDX-License-Identifier: GPL-3.0-or-later

import React, { useEffect, useId, useRef, useState } from 'react';

class ScanPolicyError extends Error {
  constructor(status, code) {
    super(code || `HTTP ${status}`);
    this.name = 'ScanPolicyError';
    this.status = status;
    this.code = code;
  }
}

async function policyRequest(path, { method = 'GET', csrf, revision, signal, body } = {}) {
  const headers = { Accept: 'application/json' };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  if (csrf) headers['X-CSRF-Token'] = csrf;
  if (revision !== undefined) headers['If-Match'] = `"${revision}"`;
  const response = await fetch(path, {
    method,
    headers,
    signal,
    credentials: 'same-origin',
    cache: 'no-store',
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
    throw new ScanPolicyError(
      response.status,
      data && typeof data.error === 'string' ? data.error : '',
    );
  }
  return data;
}

function normalizePolicy(data) {
  const invalid = () => {
    throw new ScanPolicyError(502, 'invalid_policy');
  };
  if (!data || typeof data !== 'object' || Array.isArray(data)) invalid();
  if (typeof data.enabled !== 'boolean') invalid();
  if (typeof data.revision !== 'number' || !Number.isInteger(data.revision)) invalid();
  if (
    data.cutoff !== null &&
    data.cutoff !== undefined &&
    (typeof data.cutoff !== 'string' || Number.isNaN(Date.parse(data.cutoff)))
  ) {
    invalid();
  }
  return {
    enabled: data.enabled,
    cutoff: typeof data.cutoff === 'string' ? data.cutoff : null,
    timezone: typeof data.timezone === 'string' && data.timezone.trim() ? data.timezone.trim() : 'UTC',
    localTime:
      typeof data.localTime === 'string' && data.localTime.trim() ? data.localTime.trim() : '03:00',
    revision: data.revision,
  };
}

function normalizeRun(data) {
  if (!data || typeof data !== 'object' || Array.isArray(data)) {
    throw new ScanPolicyError(502, 'invalid_scan');
  }
  const status = typeof data.status === 'string' && data.status ? data.status : 'none';
  return {
    status,
    slotId: typeof data.slotId === 'string' ? data.slotId : '',
    reason: typeof data.reason === 'string' ? data.reason : '',
    candidates: Array.isArray(data.candidates) ? data.candidates.length : 0,
  };
}

function cutoffDate(cutoff) {
  if (!cutoff) return '';
  const parsed = new Date(cutoff);
  if (Number.isNaN(parsed.getTime())) return '';
  return parsed.toISOString().slice(0, 10);
}

function cutoffFromDate(value) {
  if (typeof value !== 'string' || !/^\d{4}-\d{2}-\d{2}$/.test(value)) return '';
  const parsed = new Date(`${value}T00:00:00Z`);
  if (Number.isNaN(parsed.getTime()) || parsed.toISOString().slice(0, 10) !== value) return '';
  return `${value}T00:00:00Z`;
}

function firstEligibleDateFromSlots(slots, now = Date.now()) {
  if (!Array.isArray(slots)) return '';
  const eligible = [];
  for (const slot of slots) {
    if (!slot || typeof slot !== 'object' || Array.isArray(slot)) continue;
    if (slot.number === null || slot.number === undefined) continue;
    if (slot.skipped || slot.cancelled) continue;
    const start = Date.parse(slot.start);
    const duration = Number(slot.duration);
    if (Number.isNaN(start) || !Number.isFinite(duration) || duration < 0) continue;
    if (start + duration * 60 * 1000 >= now) continue;
    eligible.push({ slot, start });
  }
  eligible.sort(
    (a, b) =>
      a.start - b.start ||
      (Number(a.slot.number) || 0) - (Number(b.slot.number) || 0) ||
      String(a.slot.id || '').localeCompare(String(b.slot.id || '')),
  );
  if (eligible.length === 0) return '';
  return new Date(eligible[0].start).toISOString().slice(0, 10);
}

function scanErrorMessage(err) {
  if (!(err instanceof ScanPolicyError)) {
    return 'Network error. Check your connection and try again.';
  }
  if (err.status === 401) return 'Your session has ended. Sign in again to continue.';
  if (err.status === 403) {
    return 'Access denied. You do not have permission to manage scheduled scans for this campaign.';
  }
  if (err.status === 404) {
    return 'Scheduled scans are not available for this campaign.';
  }
  if (err.code === 'stale_revision' || err.code === 'invalid_if_match') {
    return 'This campaign changed since the scan policy was loaded. Reload the latest scan policy before trying again.';
  }
  if (err.code === 'state_unavailable') {
    return 'The scan state is unavailable. Reload the latest scan policy before trying again.';
  }
  if (err.status === 503) {
    return 'The worker is unavailable or no scan policy is saved. Save the policy, then try again.';
  }
  if (err.code === 'invalid_policy' || err.code === 'invalid_scan') {
    return 'The scheduled scan response was invalid. Try again.';
  }
  if (err.status === 409) {
    return 'That change conflicts with the saved campaign. Reload the latest scan policy before trying again.';
  }
  if (err.status === 422 || err.status === 400) {
    return 'Check the scan cutoff date and try again.';
  }
  return `The scheduled scan request failed (${err.status}). Try again.`;
}

const RUN_STATUS_LABELS = {
  none: 'No eligible session',
  queued: 'Queued',
  running: 'Running',
  ready: 'Ready',
  held: 'Held',
};

function runStatusDetail(result) {
  if (result.status === 'queued') {
    return 'the worker will check its approved inbox for the oldest eligible completed recording when it reconnects';
  }
  if (result.status === 'running') {
    return 'the worker is checking its approved inbox for the oldest eligible completed recording';
  }
  if (result.status === 'ready') {
    if (result.candidates > 0) {
      return `${result.candidates} recording candidate${result.candidates === 1 ? '' : 's'} found`;
    }
    if (result.reason === 'no_recording') return 'no recording was found in the worker inbox yet';
    if (result.reason === 'ambiguous') {
      return 'more than one recording matched; keep one approved ZIP in the worker inbox';
    }
    if (result.reason === 'source_rejected') return 'the worker rejected the recording source';
    if (result.reason === 'state_unavailable') return 'recording state is unavailable';
    return 'the scan finished without a usable recording';
  }
  if (result.status === 'none') {
    return 'no completed numbered eligible session is waiting for a recording after the cutoff';
  }
  if (result.status === 'held') {
    return 'the scan is held and needs attention';
  }
  return result.reason;
}

export function EditorialScanPolicy({
  campaignId,
  campaign,
  revision: campaignRevision,
  csrf,
  onUnauthorized,
  onRevision,
}) {
  const idPrefix = useId();
  const policyBase = campaignId
    ? `/api/campaigns/${encodeURIComponent(campaignId)}/editorial/scan-policy`
    : '';
  const slotsPath = campaignId
    ? `/api/scheduler/campaigns/${encodeURIComponent(campaignId)}/slots`
    : '';

  const [loaded, setLoaded] = useState(false);
  const [loadError, setLoadError] = useState('');
  const [policy, setPolicy] = useState(null);
  const [slots, setSlots] = useState([]);
  const [canonicalRevision, setCanonicalRevision] = useState(null);
  const [enabled, setEnabled] = useState(false);
  const [date, setDate] = useState('');
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState('');
  const [saveConflict, setSaveConflict] = useState(false);
  const [saveStatus, setSaveStatus] = useState('');
  const [running, setRunning] = useState(false);
  const [runError, setRunError] = useState('');
  const [runConflict, setRunConflict] = useState(false);
  const [runResult, setRunResult] = useState(null);
  const [reloadToken, setReloadToken] = useState(0);
  const actionController = useRef(null);
  const canonicalRevisionRef = useRef(null);

  useEffect(() => {
    if (!policyBase) {
      setLoaded(true);
      return undefined;
    }
    let active = true;
    const controller = new AbortController();
    setLoaded(false);
    setLoadError('');
    setSaveError('');
    setSaveConflict(false);
    setSaveStatus('');
    setRunError('');
    setRunConflict(false);
    setRunResult(null);
    setSlots([]);
    setSaving(false);
    setRunning(false);

    Promise.all([
      policyRequest(policyBase, { signal: controller.signal }),
      slotsPath
        ? policyRequest(slotsPath, { signal: controller.signal }).catch(() => null)
        : Promise.resolve(null),
    ])
      .then(([data, slotsData]) => {
        if (!active) return;
        const next = normalizePolicy(data);
        const slotList = Array.isArray(slotsData) ? slotsData : [];
        const fallback =
          firstEligibleDateFromSlots(slotList) ||
          (typeof campaign?.slot?.date === 'string' ? campaign.slot.date : '');
        const previousRevision = canonicalRevisionRef.current;
        setPolicy(next);
        setSlots(slotList);
        setCanonicalRevision(next.revision);
        canonicalRevisionRef.current = next.revision;
        setEnabled(next.enabled);
        setDate(next.cutoff ? cutoffDate(next.cutoff) : fallback);
        setLoaded(true);
        if (
          (previousRevision !== null && previousRevision !== next.revision) ||
          next.revision !== campaignRevision
        ) {
          onRevision?.(next.revision);
        }
      })
      .catch((err) => {
        if (!active || err?.name === 'AbortError') return;
        if (err instanceof ScanPolicyError && err.status === 401) {
          onUnauthorized();
          return;
        }
        setLoadError(scanErrorMessage(err));
        setLoaded(true);
      });

    return () => {
      active = false;
      controller.abort();
      if (actionController.current) {
        actionController.current.abort();
        actionController.current = null;
      }
    };
  }, [policyBase, slotsPath, campaignRevision, campaign?.slot?.date, reloadToken, onUnauthorized, onRevision]);

  function beginAction() {
    if (actionController.current) actionController.current.abort();
    const controller = new AbortController();
    actionController.current = controller;
    return controller;
  }

  function reloadLatest() {
    setSaveConflict(false);
    setRunConflict(false);
    setSaveError('');
    setRunError('');
    setReloadToken((value) => value + 1);
  }

  async function savePolicy(event) {
    event.preventDefault();
    if (saving || running || !policyBase || typeof canonicalRevision !== 'number') return;
    const cutoff = cutoffFromDate(date);
    if (!cutoff) {
      setSaveError('Choose a valid UTC date cutoff before saving.');
      return;
    }
    const controller = beginAction();
    setSaving(true);
    setSaveError('');
    setSaveConflict(false);
    setSaveStatus('');
    setRunError('');
    setRunConflict(false);
    try {
      const data = await policyRequest(policyBase, {
        method: 'PUT',
        csrf,
        revision: canonicalRevision,
        signal: controller.signal,
        body: { enabled: Boolean(enabled), cutoff },
      });
      if (controller.signal.aborted) return;
      const next = normalizePolicy(data);
      setPolicy(next);
      setCanonicalRevision(next.revision);
      canonicalRevisionRef.current = next.revision;
      setEnabled(next.enabled);
      setDate(next.cutoff ? cutoffDate(next.cutoff) : cutoffDate(cutoff));
      setSaveStatus(
        next.enabled
          ? 'Scheduled scans enabled and saved for this campaign.'
          : 'Scheduled scans are off and the cutoff was saved.',
      );
      setRunResult(null);
      if (onRevision) onRevision(next.revision);
    } catch (err) {
      if (err?.name === 'AbortError' || controller.signal.aborted) return;
      if (err instanceof ScanPolicyError && err.status === 401) {
        onUnauthorized();
        return;
      }
      if (
        err instanceof ScanPolicyError &&
        (err.status === 409 ||
          err.code === 'stale_revision' ||
          err.code === 'invalid_if_match' ||
          err.code === 'state_unavailable')
      ) {
        setSaveConflict(true);
      }
      setSaveError(scanErrorMessage(err));
    } finally {
      if (actionController.current === controller) actionController.current = null;
      if (!controller.signal.aborted) setSaving(false);
    }
  }

  async function runScan() {
    if (running || saving || !policyBase || !policy?.cutoff) return;
    if (typeof canonicalRevision !== 'number') return;
    const controller = beginAction();
    setRunning(true);
    setRunError('');
    setRunConflict(false);
    setRunResult(null);
    try {
      const data = await policyRequest(`${policyBase}/run`, {
        method: 'POST',
        csrf,
        revision: canonicalRevision,
        signal: controller.signal,
      });
      if (controller.signal.aborted) return;
      setRunResult(normalizeRun(data));
    } catch (err) {
      if (err?.name === 'AbortError' || controller.signal.aborted) return;
      if (err instanceof ScanPolicyError && err.status === 401) {
        onUnauthorized();
        return;
      }
      if (
        err instanceof ScanPolicyError &&
        (err.status === 409 ||
          err.code === 'stale_revision' ||
          err.code === 'invalid_if_match' ||
          err.code === 'state_unavailable')
      ) {
        setRunConflict(true);
      }
      setRunError(scanErrorMessage(err));
    } finally {
      if (actionController.current === controller) actionController.current = null;
      if (!controller.signal.aborted) setRunning(false);
    }
  }

  if (!policyBase) return null;

  const hasPolicy = Boolean(policy?.cutoff);
  const statusLabel = runResult ? RUN_STATUS_LABELS[runResult.status] || runResult.status : '';
  const statusDetail = runResult ? runStatusDetail(runResult) : '';
  const resultSlot = runResult?.slotId
    ? slots.find((slot) => slot?.id === runResult.slotId)
    : null;
  const slotContext = runResult?.slotId
    ? [
        resultSlot?.number !== null && resultSlot?.number !== undefined
          ? `Session ${resultSlot.number}`
          : '',
        typeof resultSlot?.date === 'string' ? resultSlot.date : '',
        `slot ${runResult.slotId}`,
      ]
        .filter(Boolean)
        .join(' · ')
    : '';

  return (
    <details className="editorial-scan-policy">
      <summary>Scheduled scan policy</summary>
      <div style={{ display: 'grid', gap: '0.75rem', minWidth: 0, marginTop: '0.75rem' }}>
        <p className="hint">
          The worker checks its approved inbox for the oldest eligible completed, numbered recording
          for this campaign. Finding a recording performs only that inbox scan: it makes no model
          calls and does not queue or publish a private recap. Skipped, cancelled, unnumbered and
          already used sessions are ignored. Automatic scans stay off until this campaign is opted
          in.
        </p>

        {!loaded && !loadError && (
          <p role="status" className="hint">
            Loading scheduled scan policy…
          </p>
        )}

        {loadError && (
          <div role="alert" className="error">
            <p>{loadError}</p>
            <button type="button" onClick={reloadLatest}>
              Reload latest scan policy
            </button>
          </div>
        )}

        {loaded && !loadError && (
          <>
            <p className="hint">
              {policy?.cutoff
                ? policy.enabled
                  ? `Scheduled scans are enabled for this campaign at ${policy.localTime} ${policy.timezone}.`
                  : `Scheduled scans are off for this campaign. Saved cutoff: ${cutoffDate(policy.cutoff)} (UTC).`
                : 'Scheduled scans are off by default for this campaign. No cutoff is saved yet.'}
            </p>

            <form onSubmit={savePolicy} aria-label="Scheduled scan policy form">
              <div className="field">
                <label htmlFor={`${idPrefix}-cutoff`}>
                  First eligible completed session date (UTC date cutoff)
                </label>
                <input
                  id={`${idPrefix}-cutoff`}
                  type="date"
                  value={date}
                  onChange={(event) => setDate(event.target.value)}
                  disabled={saving || running}
                  required
                />
                <p className="hint">
                  Saved as 00:00 UTC on this date. Completed numbered sessions starting after that
                  UTC instant are eligible.
                </p>
              </div>
              <label className="schedule-choice" htmlFor={`${idPrefix}-enabled`}>
                <input
                  id={`${idPrefix}-enabled`}
                  type="checkbox"
                  checked={enabled}
                  onChange={(event) => setEnabled(event.target.checked)}
                  disabled={saving || running}
                />
                <span>Opt in to automatic scheduled scans for this campaign</span>
              </label>
              <p className="hint">
                Off by default. Applies only to this campaign. Daily scans run at{' '}
                {policy?.localTime || '03:00'} {policy?.timezone || 'UTC'}; the editable cutoff is a
                UTC date.
              </p>

              {saveError && (
                <div role="alert" className="error">
                  <p>{saveError}</p>
                  {saveConflict && (
                    <button type="button" onClick={reloadLatest}>
                      Reload latest scan policy
                    </button>
                  )}
                </div>
              )}

              {saveStatus && (
                <p role="status" className="hint">
                  {saveStatus}
                </p>
              )}

              <div className="actions">
                <button
                  type="submit"
                  disabled={saving || running || !cutoffFromDate(date)}
                >
                  {saving ? 'Saving…' : 'Save scan policy'}
                </button>
              </div>
            </form>

            <div className="actions">
              <button
                type="button"
                onClick={runScan}
                disabled={running || saving || !hasPolicy}
              >
                Find oldest eligible recording
              </button>
            </div>
            {running && (
              <p role="status" className="hint">
                Finding oldest eligible recording…
              </p>
            )}
            {!hasPolicy && (
              <p className="hint">Save a cutoff to allow finding the oldest eligible recording.</p>
            )}

            {runError && (
              <div role="alert" className="error">
                <p>{runError}</p>
                {runConflict && (
                  <button type="button" onClick={reloadLatest}>
                    Reload latest scan policy
                  </button>
                )}
              </div>
            )}

            {runResult && (
              <p role="status" className="hint">
                Scan status: <strong>{statusLabel}</strong>
                {statusDetail ? ` — ${statusDetail}` : ''}
                {slotContext ? ` · Oldest eligible session: ${slotContext}` : ''}.
              </p>
            )}

            {campaignId && (
              <p className="hint">
                <a href={`/schedule/${encodeURIComponent(campaignId)}`}>Open campaign schedule</a>{' '}
                to review the session and recording context. This is separate from the
                selected-recording Find recordings and Queue private recap controls.
              </p>
            )}
          </>
        )}
      </div>
    </details>
  );
}

export default EditorialScanPolicy;
