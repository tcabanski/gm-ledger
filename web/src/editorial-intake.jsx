// SPDX-License-Identifier: GPL-3.0-or-later

import React, { useCallback, useEffect, useId, useRef, useState } from 'react';

const POLL_ACTIVE_MS = 1500;
const POLL_RETRY_MS = 3000;
const MAX_CANDIDATES = 8;
const MAX_SPEAKERS = 48;
const MIN_PARTS = 2;
const MAX_PARTS = 8;
const SHA256_RE = /^[0-9a-f]{64}$/;
const DISCORD_ID_RE = /^[1-9][0-9]{16,19}$/;
const encoder = new TextEncoder();

class IntakeError extends Error {
  constructor(status, code) {
    super(code || `HTTP ${status}`);
    this.name = 'IntakeError';
    this.status = status;
    this.code = code;
  }
}

async function intakeRequest(path, { method = 'GET', csrf, revision, signal } = {}) {
  const headers = { Accept: 'application/json' };
  if (csrf) headers['X-CSRF-Token'] = csrf;
  if (revision !== undefined) headers['If-Match'] = `"${revision}"`;
  const response = await fetch(path, {
    method,
    headers,
    signal,
    credentials: 'same-origin',
    cache: 'no-store',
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
    throw new IntakeError(
      response.status,
      data && typeof data.error === 'string' ? data.error : '',
    );
  }
  return data;
}

function validRecordingPair(digest, identity) {
  return (
    SHA256_RE.test(digest) &&
    SHA256_RE.test(identity) &&
    digest !== identity
  );
}

function validSpeakerLabel(label) {
  if (!label || encoder.encode(label).length > 200) return false;
  for (const char of label) {
    const code = char.codePointAt(0);
    if (code < 0x20 || code === 0x7f) return false;
  }
  return true;
}

function candidateKey(candidate) {
  return candidate.parts
    ? candidate.parts.map((part) => part.digest).join(':')
    : candidate.digest;
}

function candidateLabel(candidate, index) {
  if (candidate.parts) {
    const endings = candidate.parts.map((part) => part.digest.slice(-8)).join(', ');
    return `Recording ${index + 1} — ${candidate.parts.length} recording parts for one recap: digest endings ${endings}`;
  }
  return `Recording ${index + 1} — digest ending ${candidate.digest.slice(-8)}`;
}

function normalizeRecordingsView(data) {
  const invalid = () => {
    throw new IntakeError(502, 'invalid_recordings');
  };
  if (!data || typeof data !== 'object' || Array.isArray(data)) invalid();
  if (!['none', 'queued', 'running', 'ready'].includes(data.status)) invalid();
  const reason = typeof data.reason === 'string' ? data.reason : '';
  const rawCandidates = data.candidates === undefined ? [] : data.candidates;
  if (!Array.isArray(rawCandidates) || rawCandidates.length > MAX_CANDIDATES) invalid();
  const seenDigests = new Set();
  const seenIdentities = new Set();
  const candidates = rawCandidates.map((candidate) => {
    if (!candidate || typeof candidate !== 'object' || Array.isArray(candidate)) invalid();
    const hasParts = Object.prototype.hasOwnProperty.call(candidate, 'parts');
    if (
      hasParts &&
      (Object.prototype.hasOwnProperty.call(candidate, 'digest') ||
        Object.prototype.hasOwnProperty.call(candidate, 'identity'))
    ) {
      invalid();
    }
    let recording;
    if (hasParts) {
      if (!Array.isArray(candidate.parts) || candidate.parts.length < MIN_PARTS || candidate.parts.length > MAX_PARTS) {
        invalid();
      }
      const parts = candidate.parts.map((part) => {
        if (!part || typeof part !== 'object' || Array.isArray(part)) invalid();
        const digest = typeof part.digest === 'string' ? part.digest : '';
        const identity = typeof part.identity === 'string' ? part.identity : '';
        if (
          !validRecordingPair(digest, identity) ||
          seenDigests.has(digest) ||
          seenIdentities.has(identity)
        ) {
          invalid();
        }
        seenDigests.add(digest);
        seenIdentities.add(identity);
        return { digest, identity };
      });
      recording = { parts };
    } else {
      const digest = typeof candidate.digest === 'string' ? candidate.digest : '';
      const identity = typeof candidate.identity === 'string' ? candidate.identity : '';
      if (!validRecordingPair(digest, identity) || seenDigests.has(digest) || seenIdentities.has(identity)) invalid();
      seenDigests.add(digest);
      seenIdentities.add(identity);
      recording = { digest, identity };
    }
    if (
      !Array.isArray(candidate.speakers) ||
      candidate.speakers.length === 0 ||
      candidate.speakers.length > MAX_SPEAKERS
    ) {
      invalid();
    }
    const seenLabels = new Set();
    const speakers = candidate.speakers.map((speaker) => {
      if (!speaker || typeof speaker !== 'object' || Array.isArray(speaker)) invalid();
      const label = typeof speaker.label === 'string' ? speaker.label : '';
      if (!validSpeakerLabel(label) || seenLabels.has(label)) invalid();
      seenLabels.add(label);
      let suggestedId = '';
      if (Object.prototype.hasOwnProperty.call(speaker, 'suggestedId')) {
        if (typeof speaker.suggestedId !== 'string') invalid();
        suggestedId = speaker.suggestedId;
        if (suggestedId && !DISCORD_ID_RE.test(suggestedId)) invalid();
      }
      return { label, suggestedId };
    });
    return { ...recording, speakers };
  });
  return { status: data.status, reason, candidates };
}

function normalizeActiveCast(data) {
  if (!Array.isArray(data)) {
    throw new IntakeError(502, 'invalid_cast');
  }
  const active = [];
  const seen = new Set();
  for (const member of data) {
    if (!member || typeof member !== 'object' || Array.isArray(member)) continue;
    if (member.retired) continue;
    const id = typeof member.discordId === 'string' ? member.discordId.trim() : '';
    if (!id || seen.has(id)) continue;
    seen.add(id);
    const character =
      typeof member.character === 'string' && member.character.trim()
        ? member.character
        : 'Cast member';
    active.push({ id, character });
  }
  return active;
}

function recordingsErrorMessage(err) {
  if (!(err instanceof IntakeError)) {
    return 'Network error. Check your connection and try again.';
  }
  if (err.status === 401) return 'Your session has ended. Sign in again to continue.';
  if (err.status === 403) {
    return 'Access denied. You do not have permission to access this private recap.';
  }
  if (err.status === 404) return 'Recording search is not available for this session slot.';
  if (err.status === 503) return 'The worker is unavailable. Try again later.';
  if (err.code === 'stale_revision' || err.code === 'invalid_if_match') {
    return 'This campaign changed since it was loaded. Reload the latest campaign before trying again.';
  }
  if (err.code === 'state_unavailable') {
    return 'The recording state is unavailable. Reload the latest campaign before trying again.';
  }
  if (err.code === 'invalid_recordings') {
    return 'The recording search result was invalid. Try again.';
  }
  if (err.status === 409) {
    return 'That change conflicts with the saved campaign. Reload the latest campaign before trying again.';
  }
  if (err.status === 422 || err.status === 400) return 'Check the campaign state and try again.';
  return `The recording search failed (${err.status}). Try again.`;
}

function castErrorMessage(err) {
  if (!(err instanceof IntakeError)) {
    return 'Network error. Check your connection and try again.';
  }
  if (err.status === 401) return 'Your session has ended. Sign in again to continue.';
  if (err.status === 403) {
    return 'Access denied. You do not have permission to read the current cast.';
  }
  if (err.status === 404) return 'The current cast is unavailable for this campaign.';
  return `Could not load the current cast (${err.status}). Try again.`;
}

function failureMessage(reason) {
  if (reason === 'no_recording') {
    return "No recording found. Put the approved .zip in the worker's configured recording source (inbox or Drive), then choose Find recordings again. Files are never uploaded in this browser.";
  }
  if (reason === 'ambiguous') {
    return "Ambiguous recordings. More than one recording matches, or the configured recording source has too many to choose safely. Keep one approved .zip in the worker's configured recording source (inbox or Drive), then choose Find recordings again.";
  }
  if (reason === 'source_rejected') {
    return 'Source rejected. The worker rejected the approved .zip or its captions. Check the file and worker, then choose Find recordings again.';
  }
  if (reason === 'state_unavailable') {
    return "Recording search state unavailable. The worker's configured recording source (inbox or Drive) or worker could not be checked safely. Reload the latest campaign and check the worker, then choose Find recordings again.";
  }
  return "Recording search finished without a usable recording. Check the worker's configured recording source (inbox or Drive) and choose Find recordings again.";
}

function initialMapping(candidate, activeCast) {
  const activeIds = new Set(activeCast.map((member) => member.id));
  const next = {};
  for (const speaker of candidate?.speakers || []) {
    next[speaker.label] =
      speaker.suggestedId && activeIds.has(speaker.suggestedId) ? speaker.suggestedId : '';
  }
  return next;
}

export function EditorialIntake({
  base,
  campaignId,
  revision,
  csrf,
  onUnauthorized,
  onSelectionChange,
  resetToken = 0,
}) {
  const idPrefix = useId();
  const recordingsBase = base ? `${base}/recordings` : '';
  const castPath = campaignId
    ? `/api/scheduler/campaigns/${encodeURIComponent(campaignId)}/cast`
    : '';

  const [loaded, setLoaded] = useState(false);
  const [view, setView] = useState(null);
  const [loadError, setLoadError] = useState('');
  const [actionError, setActionError] = useState('');
  const [actionStale, setActionStale] = useState(false);
  const [refreshError, setRefreshError] = useState('');
  const [finding, setFinding] = useState(false);
  const [reloadToken, setReloadToken] = useState(0);
  const [cast, setCast] = useState([]);
  const [castLoaded, setCastLoaded] = useState(false);
  const [castError, setCastError] = useState('');
  const [castReloadToken, setCastReloadToken] = useState(0);
  const [selectedIndex, setSelectedIndex] = useState(null);
  const [mapping, setMapping] = useState({});
  const [confirmed, setConfirmed] = useState(false);

  const actionController = useRef(null);
  const resultHeadingRef = useRef(null);
  const focusReady = useRef(false);
  const selectionCallbackRef = useRef(onSelectionChange);

  useEffect(() => {
    selectionCallbackRef.current = onSelectionChange;
  }, [onSelectionChange]);

  const applyView = useCallback((next, focus) => {
    setView(next);
    setSelectedIndex(null);
    setMapping({});
    setConfirmed(false);
    if (focus) focusReady.current = true;
  }, []);

  useEffect(() => {
    if (view?.status === 'ready' && focusReady.current) {
      focusReady.current = false;
      if (resultHeadingRef.current) resultHeadingRef.current.focus();
    }
  }, [view]);

  useEffect(() => {
    if (!recordingsBase) {
      setLoaded(true);
      return undefined;
    }
    let active = true;
    const controller = new AbortController();
    setLoaded(false);
    setLoadError('');
    setActionError('');
    setActionStale(false);
    setRefreshError('');
    setFinding(false);
    setView(null);
    setSelectedIndex(null);
    setMapping({});
    setConfirmed(false);

    intakeRequest(recordingsBase, { signal: controller.signal })
      .then((data) => {
        if (!active) return;
        applyView(normalizeRecordingsView(data), false);
        setLoaded(true);
      })
      .catch((err) => {
        if (!active || err?.name === 'AbortError') return;
        if (err instanceof IntakeError && err.status === 401) {
          onUnauthorized();
          return;
        }
        setLoadError(recordingsErrorMessage(err));
        setLoaded(true);
      });

    return () => {
      active = false;
      controller.abort();
    };
  }, [recordingsBase, revision, resetToken, reloadToken, applyView, onUnauthorized]);

  useEffect(() => {
    return () => {
      if (actionController.current) {
        actionController.current.abort();
        actionController.current = null;
      }
    };
  }, [recordingsBase, revision, resetToken]);

  const activeStatus = view?.status === 'queued' || view?.status === 'running';
  useEffect(() => {
    if (!loaded || loadError || !activeStatus || !recordingsBase) return undefined;
    let stopped = false;
    let timer = null;
    let controller = null;

    function schedule(ms) {
      if (!stopped) timer = window.setTimeout(poll, ms);
    }

    async function poll() {
      if (stopped) return;
      controller = new AbortController();
      try {
        const data = await intakeRequest(recordingsBase, { signal: controller.signal });
        if (stopped) return;
        const next = normalizeRecordingsView(data);
        setRefreshError('');
        applyView(next, next.status === 'ready');
        if (next.status !== 'queued' && next.status !== 'running') return;
        schedule(POLL_ACTIVE_MS);
      } catch (err) {
        if (stopped || err?.name === 'AbortError') return;
        if (err instanceof IntakeError && err.status === 401) {
          onUnauthorized();
          return;
        }
        if (err instanceof IntakeError && err.status === 403) {
          setRefreshError(recordingsErrorMessage(err));
          return;
        }
        if (err instanceof IntakeError && err.status === 404) {
          setRefreshError(recordingsErrorMessage(err));
          schedule(POLL_RETRY_MS);
          return;
        }
        if (
          err instanceof IntakeError &&
          (err.status === 409 ||
            err.code === 'stale_revision' ||
            err.code === 'invalid_if_match' ||
            err.code === 'state_unavailable')
        ) {
          setActionStale(true);
          setActionError(recordingsErrorMessage(err));
          applyView({ status: 'none', reason: '', candidates: [] }, false);
          return;
        }
        setRefreshError('Could not refresh recording search. Retrying…');
        schedule(POLL_RETRY_MS);
      }
    }

    schedule(POLL_ACTIVE_MS);
    return () => {
      stopped = true;
      if (timer) window.clearTimeout(timer);
      if (controller) controller.abort();
    };
  }, [
    loaded,
    loadError,
    activeStatus,
    recordingsBase,
    revision,
    resetToken,
    applyView,
    onUnauthorized,
  ]);

  const hasCandidates = view?.status === 'ready' && view.candidates.length > 0;
  const viewKey = view
    ? JSON.stringify({
        status: view.status,
        reason: view.reason,
        candidates: view.candidates.map((candidate) => [
          candidate.parts
            ? candidate.parts.map((part) => [part.digest, part.identity])
            : [candidate.digest, candidate.identity],
          candidate.speakers.map((speaker) => [speaker.label, speaker.suggestedId]),
        ]),
      })
    : '';

  useEffect(() => {
    if (!hasCandidates || !castPath) {
      setCast([]);
      setCastLoaded(false);
      setCastError('');
      return undefined;
    }
    let active = true;
    const controller = new AbortController();
    setCast([]);
    setCastLoaded(false);
    setCastError('');
    intakeRequest(castPath, { signal: controller.signal })
      .then((data) => {
        if (!active) return;
        setCast(normalizeActiveCast(data));
        setCastLoaded(true);
      })
      .catch((err) => {
        if (!active || err?.name === 'AbortError') return;
        if (err instanceof IntakeError && err.status === 401) {
          onUnauthorized();
          return;
        }
        setCastError(castErrorMessage(err));
        setCastLoaded(true);
      });
    return () => {
      active = false;
      controller.abort();
    };
  }, [hasCandidates, viewKey, castPath, castReloadToken, resetToken, onUnauthorized]);

  const candidates = view?.status === 'ready' ? view.candidates : [];
  const chosenIndex =
    selectedIndex !== null && candidates[selectedIndex]
      ? selectedIndex
      : candidates.length === 1
        ? 0
        : null;
  const selectedCandidate = chosenIndex !== null ? candidates[chosenIndex] : null;
  const needsChoice = candidates.length > 1 && chosenIndex === null;

  useEffect(() => {
    setSelectedIndex(null);
  }, [viewKey, resetToken]);

  useEffect(() => {
    const next =
      view?.status === 'ready' && chosenIndex !== null ? view.candidates[chosenIndex] : null;
    setMapping(next ? initialMapping(next, cast) : {});
    setConfirmed(false);
  }, [viewKey, resetToken, cast, selectedIndex]);

  const activeIds = new Set(cast.map((member) => member.id));
  const speakers = selectedCandidate?.speakers || [];
  const mappingComplete =
    speakers.length > 0 &&
    speakers.every((speaker) => {
      const value = mapping[speaker.label];
      return Boolean(value) && activeIds.has(value);
    });
  const chosenIds = speakers.map((speaker) => mapping[speaker.label]).filter(Boolean);
  const mappingUnique = new Set(chosenIds).size === chosenIds.length;
  const mappingValid =
    Boolean(selectedCandidate) && castLoaded && !castError && mappingComplete && mappingUnique;
  const confirmedValid = confirmed && mappingValid;

  useEffect(() => {
    const callback = selectionCallbackRef.current;
    if (!callback) return;
    if (!confirmedValid || !selectedCandidate || view?.status !== 'ready') {
      callback(null);
      return;
    }
    const selectedMapping = {};
    for (const speaker of selectedCandidate.speakers) {
      selectedMapping[speaker.label] = mapping[speaker.label];
    }
    callback(
      selectedCandidate.parts
        ? {
            parts: selectedCandidate.parts.map(({ digest, identity }) => ({ digest, identity })),
            mapping: selectedMapping,
          }
        : {
            digest: selectedCandidate.digest,
            identity: selectedCandidate.identity,
            mapping: selectedMapping,
          },
    );
  }, [confirmedValid, selectedCandidate, mapping, view?.status]);

  useEffect(() => {
    return () => {
      selectionCallbackRef.current?.(null);
    };
  }, []);

  function chooseCandidate(index) {
    if (!view || view.status !== 'ready') return;
    const next = view.candidates[index];
    if (!next) return;
    setSelectedIndex(index);
    setConfirmed(false);
    setMapping(initialMapping(next, cast));
  }

  function chooseSpeaker(label, value) {
    setMapping((previous) => ({ ...previous, [label]: value }));
    setConfirmed(false);
  }

  async function findRecordings() {
    if (!recordingsBase || finding || activeStatus) return;
    if (actionController.current) {
      actionController.current.abort();
      actionController.current = null;
    }
    const controller = new AbortController();
    actionController.current = controller;
    setFinding(true);
    setActionError('');
    setActionStale(false);
    setRefreshError('');
    setConfirmed(false);
    focusReady.current = true;
    try {
      const data = await intakeRequest(recordingsBase, {
        method: 'POST',
        csrf,
        revision,
        signal: controller.signal,
      });
      if (controller.signal.aborted) return;
      const next = normalizeRecordingsView(data);
      applyView(next, true);
      setLoaded(true);
      setLoadError('');
    } catch (err) {
      if (err?.name === 'AbortError' || controller.signal.aborted) return;
      if (err instanceof IntakeError && err.status === 401) {
        onUnauthorized();
        return;
      }
      if (
        err instanceof IntakeError &&
        (err.status === 409 ||
          err.code === 'stale_revision' ||
          err.code === 'invalid_if_match' ||
          err.code === 'state_unavailable')
      ) {
        setActionStale(true);
        setActionError(recordingsErrorMessage(err));
        applyView({ status: 'none', reason: '', candidates: [] }, false);
        return;
      }
      setActionError(recordingsErrorMessage(err));
    } finally {
      if (actionController.current === controller) actionController.current = null;
      if (!controller.signal.aborted) setFinding(false);
    }
  }

  if (!recordingsBase) return null;

  return (
    <div className="editorial-intake">
      <h3 ref={resultHeadingRef} tabIndex={-1}>
        Recording search
      </h3>

      {!loaded && !loadError && (
        <p role="status" className="hint">
          Loading recording search…
        </p>
      )}

      {loadError && (
        <div role="alert" className="error">
          <p>{loadError}</p>
          <button type="button" onClick={() => setReloadToken((value) => value + 1)}>
            Retry recording search
          </button>
        </div>
      )}

      {loaded && !loadError && (
        <>
          {actionError && (
            <div role="alert" className="error">
              <p>{actionError}</p>
              {actionStale && (
                <button type="button" onClick={() => window.location.reload()}>
                  Reload latest campaign
                </button>
              )}
            </div>
          )}

          {refreshError && (
            <p role="alert" className="error">
              {refreshError}
            </p>
          )}

          {activeStatus && (
            <p role="status" className="hint">
              Recording search: <strong>{view.status === 'queued' ? 'Queued' : 'Running'}</strong>.{' '}
              {view.status === 'queued'
                ? 'Work waits safely while the worker is offline and starts when the worker reconnects.'
                : 'The worker is checking its configured recording source (inbox or Drive) for approved recordings.'}
            </p>
          )}

          {view?.status === 'none' && !actionStale && (
            <>
              <p className="hint">
                Drop the approved .zip into the worker's configured recording source (inbox or
                Drive). This page cannot upload files, so recordings never reach the public app.
              </p>
              <button type="button" onClick={findRecordings} disabled={finding}>
                {finding ? 'Finding recordings…' : 'Find recordings'}
              </button>
            </>
          )}

          {view?.status === 'ready' && view.candidates.length === 0 && (
            <>
              <p role="status" className="hint">
                {failureMessage(view.reason)}
              </p>
              <button type="button" onClick={findRecordings} disabled={finding}>
                {finding ? 'Finding recordings…' : 'Find recordings'}
              </button>
            </>
          )}

          {view?.status === 'ready' && view.candidates.length > 0 && (
            <>
              <fieldset
                className="schedule-choice-group"
                aria-describedby={needsChoice ? `${idPrefix}-recording-prompt` : undefined}
              >
                <legend>Choose recording</legend>
                {view.candidates.map((candidate, index) => (
                  <label key={candidateKey(candidate)} className="schedule-choice">
                    <input
                      type="radio"
                      name={`${idPrefix}-recording`}
                      value={index}
                      checked={chosenIndex === index}
                      onChange={() => chooseCandidate(index)}
                    />
                    <span>{candidateLabel(candidate, index)}</span>
                  </label>
                ))}
                {needsChoice && (
                  <p id={`${idPrefix}-recording-prompt`} className="hint">
                    Choose the matching recording before matching speakers. If you cannot tell which
                    digest belongs to the intended .zip, leave only the approved .zip in the
                    worker's configured recording source (inbox or Drive), then choose Find
                    recordings to run a fresh search.
                  </p>
                )}
              </fieldset>
              {view.candidates.length > 1 && (
                <button type="button" onClick={findRecordings} disabled={finding}>
                  {finding ? 'Finding recordings…' : 'Find recordings'}
                </button>
              )}
            </>
          )}

          {selectedCandidate && (
            <>
              {selectedCandidate.parts && (
                <p role="note" className="hint">
                  Captions between recording parts may be missing. Missing speech will not be
                  invented or filled in; the recap uses only the captions present in those parts.
                </p>
              )}

              {!castLoaded && !castError && (
                <p role="status" className="hint">
                  Loading current cast…
                </p>
              )}

              {castError && (
                <div role="alert" className="error">
                  <p>{castError}</p>
                  <button
                    type="button"
                    onClick={() => setCastReloadToken((value) => value + 1)}
                  >
                    Retry cast
                  </button>
                </div>
              )}

              {castLoaded && !castError && (
                <fieldset className="editorial-speakers">
                  <legend>Speaker matches</legend>
                  {cast.length === 0 && (
                    <p className="hint">
                      No active cast IDs are available to match the recorded speakers.
                    </p>
                  )}
                  {selectedCandidate.speakers.map((speaker, index) => (
                    <div className="field" key={speaker.label}>
                      <label htmlFor={`${idPrefix}-speaker-${index}`}>{speaker.label}</label>
                      <select
                        id={`${idPrefix}-speaker-${index}`}
                        value={mapping[speaker.label] || ''}
                        onChange={(event) => chooseSpeaker(speaker.label, event.target.value)}
                        disabled={cast.length === 0}
                      >
                        <option value="">Select active cast member</option>
                        {cast.map((member) => (
                          <option key={member.id} value={member.id}>
                            {member.character}
                          </option>
                        ))}
                      </select>
                    </div>
                  ))}
                  {!mappingComplete && (
                    <p className="hint">
                      Select an active cast member for every recorded speaker.
                    </p>
                  )}
                  {mappingComplete && !mappingUnique && (
                    <p className="hint">
                      Each recorded speaker needs a different active cast member.
                    </p>
                  )}
                  <label className="schedule-choice" htmlFor={`${idPrefix}-confirm`}>
                    <input
                      id={`${idPrefix}-confirm`}
                      type="checkbox"
                      checked={confirmed}
                      disabled={!mappingValid}
                      onChange={(event) => setConfirmed(event.target.checked)}
                    />
                    <span>Confirm this recording and speaker mapping</span>
                  </label>
                  {mappingValid && !confirmed && (
                    <p className="hint">
                      Confirm the recording and speaker matches before queueing the private recap.
                    </p>
                  )}
                </fieldset>
              )}
            </>
          )}
        </>
      )}
    </div>
  );
}
