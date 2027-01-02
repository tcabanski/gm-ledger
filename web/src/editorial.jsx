// SPDX-License-Identifier: GPL-3.0-or-later

import React, { useCallback, useEffect, useRef, useState } from 'react';
import { EditorialEdit } from './editorial-edit.jsx';
import { EditorialIntake } from './editorial-intake.jsx';
import { EditorialModelView } from './editorial-model-view.jsx';
import { EditorialScanPolicy } from './editorial-scan-policy.jsx';

class EditorialError extends Error {
  constructor(status, code) {
    super(code || `HTTP ${status}`);
    this.name = 'EditorialError';
    this.status = status;
    this.code = code;
  }
}

const STATUS_LABELS = {
  none: 'Not queued',
  queued: 'Queued',
  running: 'Running',
  stopping: 'Stopping',
  ready: 'Ready',
  held: 'Held',
};

const POLL_ACTIVE_MS = 1500;
const POLL_RETRY_MS = 3000;
const PREVIEW_KINDS = [
  'full',
  'dramatic',
  'snarky',
  'limerick',
  'campaign so far',
  'teaser',
];
const PREVIEW_STATES = new Set(['accepted', 'accepted with warnings', 'held']);
const REVIEW_VERDICTS = new Set(['clean', 'suggestion', 'minor', 'major', 'critical', 'hold']);

async function editorialRequest(path, { method = 'GET', csrf, revision, signal, mode, body } = {}) {
  const headers = { Accept: 'application/json' };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  if (csrf) headers['X-CSRF-Token'] = csrf;
  if (revision !== undefined) headers['If-Match'] = `"${revision}"`;
  if (method === 'POST' && mode === 'model') headers['X-Ledger-Editorial-Mode'] = 'model';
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
    throw new EditorialError(
      response.status,
      data && typeof data.error === 'string' ? data.error : '',
    );
  }
  return data;
}

function normalizeView(data, fallbackMode = '') {
  const rawMode = data?.mode;
  return {
    id: typeof data?.id === 'string' ? data.id : '',
    status: typeof data?.status === 'string' ? data.status : 'none',
    reason: typeof data?.reason === 'string' ? data.reason : '',
    mode: rawMode === 'model' ? 'model' : rawMode === undefined ? fallbackMode : '',
    managed: data?.managed === true,
    stopRequested: data?.stopRequested === true,
    resumeRequested: data?.resumeRequested === true,
    resumeCheckpoint: data?.resumeCheckpoint === true,
    attempt: Number.isInteger(data?.attempt) && data.attempt > 0 ? data.attempt : 0,
  };
}

function activeEditorialStatus(view) {
  return (
    view?.status === 'queued' ||
    view?.status === 'running' ||
    view?.status === 'stopping' ||
    (view?.status === 'held' &&
      view?.resumeCheckpoint === true &&
      view?.resumeRequested === true)
  );
}

function normalizeReview(review) {
  return {
    verdict: typeof review?.verdict === 'string' ? review.verdict : '',
    findings: Array.isArray(review?.findings) ? review.findings : [],
  };
}

function previewField(value, lower, upper) {
  if (!value || typeof value !== 'object') return undefined;
  return value[lower] !== undefined ? value[lower] : value[upper];
}

function normalizePreviewEvidence(value) {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return null;
  const coverage = value.coverage;
  if (!coverage || typeof coverage !== 'object' || Array.isArray(coverage)) return null;
  const { total, evidence, noEvent, recap } = coverage;
  if (
    ![total, evidence, noEvent, recap].every(
      (count) => Number.isInteger(count) && count >= 0 && count <= 1_000_000,
    ) ||
    evidence + noEvent + recap !== total
  ) {
    return null;
  }
  if (!Array.isArray(value.facts) || value.facts.length > 12) return null;
  const facts = [];
  for (const fact of value.facts) {
    if (!fact || typeof fact !== 'object' || Array.isArray(fact)) return null;
    const { text, cues } = fact;
    if (
      typeof text !== 'string' ||
      !text ||
      text.trim() !== text ||
      text.length > 512 ||
      /[\u0000-\u001f\u007f-\u009f]/.test(text) ||
      !Array.isArray(cues) ||
      cues.length === 0 ||
      cues.length > 16
    ) {
      return null;
    }
    const seen = new Set();
    const normalizedCues = [];
    for (const cue of cues) {
      if (!Number.isInteger(cue) || cue <= 0 || cue > 1_000_000_000 || seen.has(cue)) return null;
      seen.add(cue);
      normalizedCues.push(cue);
    }
    facts.push({ text, cues: normalizedCues });
  }
  const { omitted, truncated } = value;
  if (
    !Number.isInteger(omitted) ||
    omitted < 0 ||
    omitted > 1_000_000 ||
    typeof truncated !== 'boolean' ||
    (omitted > 0 && !truncated)
  ) {
    return null;
  }
  return { facts, coverage: { total, evidence, noEvent, recap }, omitted, truncated };
}

function normalizePreview(data) {
  const invalid = () => {
    throw new EditorialError(502, 'invalid_preview');
  };
  if (!data || typeof data !== 'object' || Array.isArray(data)) invalid();
  const wrapped = previewField(data, 'edition', 'Edition');
  const edition = wrapped === undefined ? data : wrapped;
  if (!edition || typeof edition !== 'object' || Array.isArray(edition)) invalid();
  const documents = previewField(edition, 'documents', 'Documents');
  if (documents !== undefined && documents !== null && !Array.isArray(documents)) invalid();
  if (Array.isArray(documents) && documents.length > 0) {
    if (documents.length !== PREVIEW_KINDS.length && documents.length !== PREVIEW_KINDS.length - 1) {
      invalid();
    }
    const seen = new Set();
    const normalized = documents.map((document) => {
      if (!document || typeof document !== 'object' || Array.isArray(document)) invalid();
      const kind = previewField(document, 'kind', 'Kind');
      if (typeof kind !== 'string' || !PREVIEW_KINDS.includes(kind) || seen.has(kind)) invalid();
      seen.add(kind);
      const draft = previewField(document, 'draft', 'Draft');
      if (typeof draft !== 'string' || !draft.trim()) invalid();
      const state = previewField(document, 'state', 'State');
      if (!PREVIEW_STATES.has(state) || (kind === 'full' && state === 'held')) invalid();
      const revision = previewField(document, 'revision', 'Revision');
      if (!Number.isInteger(revision) || revision <= 0) invalid();
      const review = previewField(document, 'review', 'Review');
      if (!review || typeof review !== 'object' || Array.isArray(review)) invalid();
      const verdict = previewField(review, 'verdict', 'Verdict');
      const findings = previewField(review, 'findings', 'Findings');
      if (typeof verdict !== 'string' || !REVIEW_VERDICTS.has(verdict)) invalid();
      if (!Array.isArray(findings)) invalid();
      return {
        kind,
        draft,
        state,
        revision,
        review: normalizeReview({ verdict, findings }),
      };
    });
    if (seen.size !== documents.length || (documents.length < PREVIEW_KINDS.length && seen.has('teaser'))) {
      invalid();
    }
    return {
      legacy: false,
      documents: normalized,
      evidence: normalizePreviewEvidence(previewField(edition, 'evidence', 'Evidence')),
    };
  }
  const draft = previewField(edition, 'draft', 'Draft');
  if (typeof draft !== 'string' || !draft.trim()) invalid();
  const revision = previewField(edition, 'revision', 'Revision');
  const review = previewField(edition, 'review', 'Review');
  return {
    legacy: true,
    documents: [
      {
        kind: '',
        draft,
        state: '',
        revision,
        review: normalizeReview(review),
      },
    ],
    evidence: null,
  };
}

const PUBLISH_DESTINATION_LABELS = {
  discord: 'Discord notes',
  next: 'Next session content',
  calendar: 'Calendar',
  foundry: 'Foundry',
};
const PUBLISH_REASON_LABELS = {
  disabled: 'disabled in campaign settings',
  not_configured: 'integration not configured',
  waiting: 'waiting for a target session',
  unavailable: 'target unavailable',
  calendar_required: 'requires calendar posting',
  manual: 'manual lock preserved',
  unchanged: 'no changes needed',
  none: 'nothing to change',
};
const PUBLISH_ACTION_LABELS = {
  update: 'Will update',
  unchanged: 'No change',
  manual: 'Manual lock preserved',
  disabled: 'Writing disabled',
  waiting: 'Waiting',
  none: 'No change proposed',
};

function publishDestinationLabel(name) {
  return PUBLISH_DESTINATION_LABELS[name] || name || 'Destination';
}

function publishReasonLabel(reason) {
  return PUBLISH_REASON_LABELS[reason] || reason || 'unavailable';
}

function publishActionLabel(action) {
  return PUBLISH_ACTION_LABELS[action] || action || 'Unknown';
}

function normalizePublishSummary(data) {
  const invalid = () => {
    throw new EditorialError(502, 'invalid_publish_preview');
  };
  if (!data || typeof data !== 'object' || Array.isArray(data) || data.enabled !== true) invalid();
  if (typeof data.intentHash !== 'string' || !/^[0-9a-fA-F]{64}$/.test(data.intentHash)) invalid();
  const text = (value) => (typeof value === 'string' ? value : '');
  const files = Array.isArray(data.files)
    ? data.files
        .filter((file) => file && typeof file === 'object' && !Array.isArray(file))
        .map((file) => ({
          kind: text(file.kind),
          filename: text(file.filename),
          destination: text(file.destination),
        }))
    : [];
  const destinations = Array.isArray(data.destinations)
    ? data.destinations
        .filter(
          (dest) =>
            dest && typeof dest === 'object' && !Array.isArray(dest) && typeof dest.name === 'string',
        )
        .map((dest) => ({
          name: dest.name,
          enabled: dest.enabled === true,
          reason: text(dest.reason),
        }))
    : [];
  const target =
    data.nextTarget && typeof data.nextTarget === 'object' && !Array.isArray(data.nextTarget)
      ? data.nextTarget
      : {};
  return {
    intentHash: data.intentHash,
    notesChannelId: text(data.notesChannelId),
    foundryWorld: text(data.foundryWorld),
    calendarId: text(data.calendarId),
    files,
    destinations,
    target: {
      state: text(target.state),
      slotId: text(target.slotId),
      number: Number.isInteger(target.number) ? target.number : 0,
      start: text(target.start),
      timezone: text(target.timezone),
      title: typeof target.title === 'string' ? target.title : null,
      teaser: typeof target.teaser === 'string' ? target.teaser : null,
      titleAction: text(target.titleAction),
      teaserAction: text(target.teaserAction),
    },
  };
}

function normalizePublishResult(data) {
  const invalid = () => {
    throw new EditorialError(502, 'invalid_publish_result');
  };
  if (
    !data ||
    typeof data !== 'object' ||
    Array.isArray(data) ||
    !Array.isArray(data.effects)
  ) {
    invalid();
  }
  return {
    intentHash: typeof data.intentHash === 'string' ? data.intentHash : '',
    effects: data.effects
      .filter(
        (effect) =>
          effect &&
          typeof effect === 'object' &&
          !Array.isArray(effect) &&
          typeof effect.name === 'string',
      )
      .map((effect) => ({
        name: effect.name,
        status: typeof effect.status === 'string' ? effect.status : 'unknown',
        reason: typeof effect.reason === 'string' ? effect.reason : '',
      })),
  };
}

function publishRouteLabel(summary, name) {
  if (name === 'discord') {
    return summary.notesChannelId ? `Channel ${summary.notesChannelId}` : 'Notes channel not set';
  }
  if (name === 'calendar') {
    return summary.calendarId ? `Calendar ${summary.calendarId}` : 'Calendar not set';
  }
  if (name === 'foundry') {
    return summary.foundryWorld ? `World ${summary.foundryWorld}` : 'Foundry world not set';
  }
  if (name === 'next') {
    if (summary.target.number) return `Session #${summary.target.number}`;
    return summary.target.state === 'waiting'
      ? 'Waiting for next session'
      : 'Next session target not set';
  }
  return '';
}

function publishErrorMessage(err, confirming) {
  if (!(err instanceof EditorialError)) {
    return confirming
      ? 'Connection lost while confirming hosted publish. The outcome is uncertain. Check the destinations and audit; do not retry blindly.'
      : 'Network error while loading the hosted publish preview. Check your connection.';
  }
  if (err.status === 401) return 'Your session has ended. Sign in again to continue.';
  if (err.status === 403) return 'Only a live operator can publish hosted content.';
  if (err.status === 404) return 'Hosted publishing is not available for this session.';
  if (err.code === 'publish_disabled') return 'Hosted publishing is disabled for this installation.';
  if (
    err.code === 'stale_preview' ||
    err.code === 'stale_revision' ||
    err.code === 'invalid_if_match' ||
    err.code === 'state_unavailable'
  ) {
    return 'This publish preview is stale because the campaign changed. Reload the latest campaign and review a fresh preview before confirming.';
  }
  if (err.code === 'publish_uncertain' || err.status === 502) {
    return 'Hosted publish outcome is uncertain. Check the destinations and audit before doing anything else; do not retry blindly.';
  }
  if (err.code === 'publish_replay') {
    return 'This hosted publish was already recorded. Reload the latest campaign to review the published result.';
  }
  if (err.status === 503) return 'The hosted publishing worker is unavailable. Try again later.';
  if (err.status === 409) {
    return 'That publish conflicts with the latest campaign. Reload the latest campaign and review a fresh preview.';
  }
  if (err.status === 422 || err.status === 400) {
    return 'Check the campaign state, approved files, and routing before reviewing publish again.';
  }
  return `Hosted publish failed (${err.status}).`;
}

function publishNeedsReload(err) {
  return (
    err instanceof EditorialError &&
    (err.status === 409 ||
      err.status === 502 ||
      err.code === 'publish_uncertain' ||
      err.code === 'publish_replay' ||
      err.code === 'stale_preview' ||
      err.code === 'stale_revision' ||
      err.code === 'invalid_if_match' ||
      err.code === 'state_unavailable')
  );
}

function editorialDownloadFilename(disposition, fallback) {
  const match = /filename\*?=(?:UTF-8''|")?([^";]+)/i.exec(disposition || '');
  if (match) {
    const raw = match[1].trim().replace(/"$/, '');
    try {
      const decoded = decodeURIComponent(raw);
      if (decoded && !/[\\/\r\n]/.test(decoded)) return decoded;
    } catch {
      if (raw && !/[\\/\r\n]/.test(raw)) return raw;
    }
  }
  return `${fallback || 'recap'}.pdf`;
}

function editorialErrorMessage(err, preview) {
  if (!(err instanceof EditorialError)) {
    return 'Network error. Check your connection and try again.';
  }
  if (err.status === 401) return 'Your session has ended. Sign in again to continue.';
  if (err.status === 403) {
    return 'Access denied. You do not have permission to access this private recap.';
  }
  if (err.status === 404) return 'Private editorial is not available for this session slot.';
  if (err.status === 503 && preview) {
    return 'Preview worker unavailable. No draft is cached. Choose “Show private recap” to try again.';
  }
  if (err.status === 503) return 'The worker is unavailable. Try again later.';
  if (err.code === 'stale_revision' || err.code === 'invalid_if_match') {
    return 'This campaign changed since it was loaded. Reload the latest campaign before trying again.';
  }
  if (err.code === 'slot_conflict') {
    return 'Only a completed manual session slot can request a private recap.';
  }
  if (err.code === 'state_unavailable') {
    return 'The private recap state is unavailable. Reload the latest campaign before trying again.';
  }
  if (err.code === 'invalid_preview') {
    return 'The private recap preview was invalid. Try again.';
  }
  if (err.code === 'recording_conflict') {
    return 'That recording was already used. Refresh the recordings and confirm again.';
  }
  if (err.status === 409) {
    return 'That change conflicts with the saved campaign. Reload the latest campaign before trying again.';
  }
  if (err.status === 422 || err.status === 400) return 'Check the campaign state and try again.';
  return `The private editorial request failed (${err.status}). Try again.`;
}

function heldReason(reason, managed = false, resumeCheckpoint = false) {
  if (reason === 'stopped') {
    if (resumeCheckpoint) {
      return 'Stopped: the run was stopped at your request. No publication occurred. An in-flight model call may have finished before the run stopped; check the worker, then resume explicitly from the saved checkpoint. The run will not resume automatically.';
    }
    return 'Stopped: the run was stopped at your request. No publication occurred. An in-flight model call may have finished before the run stopped; stopped recaps do not resume automatically and cannot be requeued in this slice.';
  }
  if (reason === 'source_rejected') {
    if (managed) {
      return 'Held: source rejected. The worker rejected the recording. No publication occurred. Check the recording and worker, then reload the latest campaign. Held recaps cannot be requeued in this slice.';
    }
    return 'Held: source rejected. The worker rejected Private Recap Fixture.zip. No publication occurred. Check the staged fixture and worker, then reload the latest campaign. Held recaps cannot be requeued in this slice.';
  }
  if (reason === 'uncertain') {
    return 'Held: uncertain state. The worker could not confirm the run. No publication occurred. Check the worker, then reload the latest campaign. Held recaps cannot be requeued in this slice.';
  }
  if (reason === 'state_unavailable') {
    return 'Held: state unavailable. The campaign or worker state changed. No publication occurred. Reload the latest campaign. Held recaps cannot be requeued in this slice.';
  }
  return 'Held: the run could not finish safely. No publication occurred. Reload the latest campaign. Held recaps cannot be requeued in this slice.';
}

export function EditorialPanel({
  campaign,
  csrf,
  onUnauthorized,
  onRevision,
  managedOnly = false,
  showScanPolicy = true,
}) {
  const campaignId = campaign?.id || '';
  const slotId = campaign?.slot?.id || '';
  const revision = campaign?.revision;
  const base =
    campaignId && slotId
      ? `/api/campaigns/${encodeURIComponent(campaignId)}/slots/${encodeURIComponent(slotId)}/editorial`
      : '';
  const [canonicalRevision, setCanonicalRevision] = useState(revision);
  const handleRevision = useCallback(
    (nextRevision) => {
      if (typeof nextRevision !== 'number') return;
      setCanonicalRevision(nextRevision);
      if (typeof onRevision === 'function') onRevision(nextRevision);
    },
    [onRevision],
  );

  useEffect(() => {
    setCanonicalRevision(revision);
  }, [revision]);

  const [hidden, setHidden] = useState(false);
  const [loaded, setLoaded] = useState(false);
  const [loadError, setLoadError] = useState('');
  const [status, setStatus] = useState(null);
  const [queueing, setQueueing] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [resuming, setResuming] = useState(false);
  const [actionError, setActionError] = useState('');
  const [refreshError, setRefreshError] = useState('');
  const [preview, setPreview] = useState(null);
  const [selectedIndex, setSelectedIndex] = useState(0);
  const [previewing, setPreviewing] = useState(false);
  const [previewError, setPreviewError] = useState('');
  const [downloading, setDownloading] = useState(false);
  const [downloadError, setDownloadError] = useState('');
  const [reloadToken, setReloadToken] = useState(0);
  const [selection, setSelection] = useState(null);
  const [modelRoutingOpen, setModelRoutingOpen] = useState(false);
  const [intakeReset, setIntakeReset] = useState(0);
  const [actionReload, setActionReload] = useState(false);
  const [publishPreview, setPublishPreview] = useState(null);
  const [publishBusy, setPublishBusy] = useState(false);
  const [publishConfirming, setPublishConfirming] = useState(false);
  const [publishError, setPublishError] = useState('');
  const [publishResult, setPublishResult] = useState(null);
  const [publishReload, setPublishReload] = useState(false);
  const actionControllers = useRef(new Set());
  const previewController = useRef(null);
  const previewHeadingRef = useRef(null);
  const publishController = useRef(null);
  const publishHeadingRef = useRef(null);

  const abortActions = useCallback(() => {
    for (const controller of actionControllers.current) controller.abort();
    actionControllers.current.clear();
  }, []);

  const abortPreview = useCallback(() => {
    if (previewController.current) {
      previewController.current.abort();
      previewController.current = null;
    }
  }, []);

  const abortPublish = useCallback(() => {
    if (publishController.current) {
      publishController.current.abort();
      publishController.current = null;
    }
  }, []);

  const clearPublish = useCallback(() => {
    abortPublish();
    setPublishPreview(null);
    setPublishBusy(false);
    setPublishConfirming(false);
    setPublishError('');
    setPublishResult(null);
    setPublishReload(false);
  }, [abortPublish]);

  const beginAction = useCallback(() => {
    const controller = new AbortController();
    actionControllers.current.add(controller);
    return controller;
  }, []);

  const clearDraft = useCallback(() => {
    clearPublish();
    setPreview(null);
    setSelectedIndex(0);
    setPreviewError('');
    setDownloadError('');
  }, [clearPublish]);

  useEffect(() => {
    if (preview && previewHeadingRef.current) previewHeadingRef.current.focus();
  }, [preview]);

  useEffect(() => {
    if (publishPreview && publishHeadingRef.current) publishHeadingRef.current.focus();
  }, [publishPreview]);

  useEffect(() => {
    return () => {
      abortActions();
      abortPreview();
      abortPublish();
    };
  }, [abortActions, abortPreview, abortPublish, base, revision]);

  useEffect(() => {
    if (!base) {
      setHidden(true);
      setLoaded(true);
      return undefined;
    }
    let active = true;
    const controller = new AbortController();
    setHidden(false);
    setLoaded(false);
    setLoadError('');
    setStatus(null);
    setQueueing(false);
    setStopping(false);
    setResuming(false);
    setActionError('');
    setRefreshError('');
    setPreview(null);
    setSelectedIndex(0);
    setPreviewing(false);
    setPreviewError('');
    setDownloading(false);
    setDownloadError('');
    setSelection(null);
    setModelRoutingOpen(false);
    setActionReload(false);
    clearPublish();

    editorialRequest(base, { signal: controller.signal })
      .then((data) => {
        if (!active) return;
        setStatus(normalizeView(data));
        setLoaded(true);
      })
      .catch((err) => {
        if (!active || err?.name === 'AbortError') return;
        if (err instanceof EditorialError && err.status === 401) {
          onUnauthorized();
          return;
        }
        if (err instanceof EditorialError && err.status === 404) {
          setHidden(true);
          setLoaded(true);
          return;
        }
        setLoadError(editorialErrorMessage(err, false));
        setLoaded(true);
      });

    return () => {
      active = false;
      controller.abort();
    };
  }, [base, revision, reloadToken, onUnauthorized, clearPublish]);

  const activeStatus = activeEditorialStatus(status);
  const statusMode = status?.mode || '';
  useEffect(() => {
    if (!loaded || hidden || loadError || !activeStatus || !base) return undefined;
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
        const data = await editorialRequest(base, { signal: controller.signal });
        if (stopped) return;
        const next = normalizeView(data, statusMode);
        setRefreshError('');
        setStatus(next);
        if (!activeEditorialStatus(next)) {
          clearDraft();
          return;
        }
        schedule(POLL_ACTIVE_MS);
      } catch (err) {
        if (stopped || err?.name === 'AbortError') return;
        if (err instanceof EditorialError && err.status === 401) {
          clearDraft();
          onUnauthorized();
          return;
        }
        if (err instanceof EditorialError && err.status === 403) {
          clearDraft();
          setRefreshError(editorialErrorMessage(err, false));
          return;
        }
        if (err instanceof EditorialError && err.status === 404) {
          clearDraft();
          setRefreshError(editorialErrorMessage(err, false));
          schedule(POLL_RETRY_MS);
          return;
        }
        if (
          err instanceof EditorialError &&
          (err.status === 409 ||
            err.code === 'stale_revision' ||
            err.code === 'invalid_if_match' ||
            err.code === 'state_unavailable')
        ) {
          clearDraft();
          setRefreshError(editorialErrorMessage(err, false));
          return;
        }
        setRefreshError('Could not refresh private recap status. Retrying…');
        schedule(POLL_RETRY_MS);
      }
    }

    schedule(POLL_ACTIVE_MS);
    return () => {
      stopped = true;
      if (timer) window.clearTimeout(timer);
      if (controller) controller.abort();
    };
  }, [loaded, hidden, loadError, activeStatus, statusMode, base, clearDraft, onUnauthorized]);

  useEffect(() => {
    function clearPreview() {
      clearDraft();
      clearPublish();
      abortPreview();
      setPreviewing(false);
    }
    function handlePageShow(event) {
      if (!event.persisted) return;
      clearPreview();
      abortActions();
      setQueueing(false);
      setStopping(false);
      setResuming(false);
      setReloadToken((value) => value + 1);
    }
    function handlePageHide() {
      clearPreview();
    }
    function handleVisibilityChange() {
      if (document.hidden) clearPreview();
    }
    window.addEventListener('pageshow', handlePageShow);
    window.addEventListener('pagehide', handlePageHide);
    document.addEventListener('visibilitychange', handleVisibilityChange);
    return () => {
      window.removeEventListener('pageshow', handlePageShow);
      window.removeEventListener('pagehide', handlePageHide);
      document.removeEventListener('visibilitychange', handleVisibilityChange);
    };
  }, [abortActions, abortPreview, clearDraft, clearPublish]);

  async function queueRecap() {
    if (!base || queueing) return;
    const managed = status?.managed === true;
    if (managed && !selection) return;
    abortActions();
    const controller = beginAction();
    setQueueing(true);
    setActionError('');
    setActionReload(false);
    setRefreshError('');
    clearDraft();
    try {
      const body =
        managed && selection
          ? selection.parts
            ? {
                parts: selection.parts.map(({ digest, identity }) => ({ digest, identity })),
                mapping: selection.mapping,
              }
            : {
                digest: selection.digest,
                identity: selection.identity,
                mapping: selection.mapping,
              }
          : undefined;
      const data = await editorialRequest(base, {
        method: 'POST',
        csrf,
        revision: canonicalRevision,
        signal: controller.signal,
        mode: managed || statusMode === 'model' ? 'model' : undefined,
        body,
      });
      if (controller.signal.aborted) return;
      setSelection(null);
      setStatus(normalizeView(data, statusMode));
      setLoaded(true);
      setLoadError('');
    } catch (err) {
      if (err?.name === 'AbortError' || controller.signal.aborted) return;
      if (err instanceof EditorialError && err.status === 401) {
        clearDraft();
        onUnauthorized();
        return;
      }
      if (err instanceof EditorialError && (err.status === 403 || err.status === 404)) {
        clearDraft();
      }
      if (
        managed &&
        err instanceof EditorialError &&
        (err.status === 409 ||
          err.code === 'stale_revision' ||
          err.code === 'invalid_if_match' ||
          err.code === 'state_unavailable' ||
          err.code === 'recording_conflict' ||
          err.code === 'conflict')
      ) {
        setSelection(null);
        setIntakeReset((value) => value + 1);
      }
      setActionReload(
        managed &&
          err instanceof EditorialError &&
          (err.code === 'stale_revision' ||
            err.code === 'invalid_if_match' ||
            err.code === 'state_unavailable' ||
            err.code === 'conflict' ||
            (err.status === 409 && err.code !== 'recording_conflict')),
      );
      setActionError(editorialErrorMessage(err, false));
    } finally {
      actionControllers.current.delete(controller);
      if (!controller.signal.aborted) setQueueing(false);
    }
  }

  async function stopRecap() {
    if (!base || stopping || status?.managed !== true) return;
    abortActions();
    const controller = beginAction();
    setStopping(true);
    setActionError('');
    setActionReload(false);
    setRefreshError('');
    try {
      const data = await editorialRequest(`${base}/stop`, {
        method: 'POST',
        csrf,
        revision: canonicalRevision,
        signal: controller.signal,
      });
      if (controller.signal.aborted) return;
      setStatus(normalizeView(data, statusMode));
      setLoaded(true);
      setLoadError('');
    } catch (err) {
      if (err?.name === 'AbortError' || controller.signal.aborted) return;
      if (err instanceof EditorialError && err.status === 401) {
        clearDraft();
        onUnauthorized();
        return;
      }
      if (err instanceof EditorialError && (err.status === 403 || err.status === 404)) {
        clearDraft();
      }
      setActionReload(
        err instanceof EditorialError &&
          (err.code === 'stale_revision' ||
            err.code === 'invalid_if_match' ||
            err.code === 'state_unavailable' ||
            err.code === 'conflict'),
      );
      setActionError(editorialErrorMessage(err, false));
    } finally {
      actionControllers.current.delete(controller);
      if (!controller.signal.aborted) setStopping(false);
    }
  }

  async function resumeRecap() {
    if (
      !base ||
      resuming ||
      status?.managed !== true ||
      status?.status !== 'held' ||
      status?.reason !== 'stopped' ||
      status?.resumeCheckpoint !== true ||
      status?.resumeRequested === true ||
      status?.attempt < 1
    ) {
      return;
    }
    abortActions();
    const controller = beginAction();
    setResuming(true);
    setActionError('');
    setActionReload(false);
    setRefreshError('');
    clearDraft();
    try {
      const data = await editorialRequest(`${base}/resume`, {
        method: 'POST',
        csrf,
        revision: canonicalRevision,
        signal: controller.signal,
        body: { attempt: status.attempt },
      });
      if (controller.signal.aborted) return;
      setStatus(normalizeView(data, statusMode));
      setLoaded(true);
      setLoadError('');
    } catch (err) {
      if (err?.name === 'AbortError' || controller.signal.aborted) return;
      setStatus((previous) =>
        previous ? { ...previous, resumeCheckpoint: false } : previous,
      );
      if (err instanceof EditorialError && err.status === 401) {
        clearDraft();
        onUnauthorized();
        return;
      }
      if (err instanceof EditorialError && (err.status === 403 || err.status === 404)) {
        clearDraft();
      }
      setActionReload(
        err instanceof EditorialError &&
          (err.status === 409 ||
            err.code === 'stale_revision' ||
            err.code === 'stale_generation' ||
            err.code === 'invalid_if_match' ||
            err.code === 'state_unavailable' ||
            err.code === 'conflict'),
      );
      setActionError(editorialErrorMessage(err, false));
    } finally {
      actionControllers.current.delete(controller);
      if (!controller.signal.aborted) setResuming(false);
    }
  }

  async function showRecap() {
    if (!base || previewing) return;
    const controller = new AbortController();
    previewController.current = controller;
    setPreviewing(true);
    clearDraft();
    try {
      const data = await editorialRequest(`${base}/preview`, {
        signal: controller.signal,
      });
      if (controller.signal.aborted || previewController.current !== controller) return;
      const nextPreview = normalizePreview(data);
      const fullIndex = nextPreview.documents.findIndex(
        (document) => document.kind.toLowerCase() === 'full',
      );
      setPreview(nextPreview);
      setSelectedIndex(fullIndex >= 0 ? fullIndex : 0);
    } catch (err) {
      if (
        err?.name === 'AbortError' ||
        controller.signal.aborted ||
        previewController.current !== controller
      ) {
        return;
      }
      setPreview(null);
      setSelectedIndex(0);
      if (err instanceof EditorialError && err.status === 401) {
        setPreviewError('');
        onUnauthorized();
        return;
      }
      setPreviewError(editorialErrorMessage(err, true));
    } finally {
      if (previewController.current === controller) {
        previewController.current = null;
        setPreviewing(false);
      }
    }
  }

  async function refreshPreview(kind) {
    if (!base) return null;
    clearPublish();
    abortPreview();
    const controller = new AbortController();
    previewController.current = controller;
    setPreviewing(true);
    try {
      const data = await editorialRequest(`${base}/preview`, {
        signal: controller.signal,
      });
      if (controller.signal.aborted || previewController.current !== controller) return null;
      const nextPreview = normalizePreview(data);
      const wanted = typeof kind === 'string' ? kind.toLowerCase() : '';
      const index = nextPreview.documents.findIndex(
        (document) => document.kind.toLowerCase() === wanted,
      );
      const selected = index >= 0 ? index : 0;
      setPreview(nextPreview);
      setSelectedIndex(selected);
      setPreviewError('');
      return nextPreview.documents[selected] || null;
    } catch (err) {
      if (
        err?.name === 'AbortError' ||
        controller.signal.aborted ||
        previewController.current !== controller
      ) {
        return null;
      }
      if (err instanceof EditorialError && err.status === 401) {
        setPreviewError('');
        onUnauthorized();
        return null;
      }
      setPreviewError(editorialErrorMessage(err, true));
      return null;
    } finally {
      if (previewController.current === controller) {
        previewController.current = null;
        setPreviewing(false);
      }
    }
  }

  async function downloadRecap(document) {
    if (!base || downloading || !document?.kind) return;
    const controller = beginAction();
    setDownloading(true);
    setDownloadError('');
    try {
      const response = await fetch(
        `${base}/pdf?kind=${encodeURIComponent(document.kind)}`,
        {
          method: 'GET',
          headers: { Accept: 'application/pdf' },
          credentials: 'same-origin',
          cache: 'no-store',
          signal: controller.signal,
        },
      );
      if (!response.ok) {
        let code = '';
        try {
          const data = await response.json();
          if (typeof data?.error === 'string') code = data.error;
        } catch {
          code = '';
        }
        throw new EditorialError(response.status, code);
      }
      const blob = await response.blob();
      const filename = editorialDownloadFilename(
        response.headers.get('Content-Disposition'),
        document.kind,
      );
      const url = URL.createObjectURL(blob);
      const link = window.document.createElement('a');
      link.href = url;
      link.download = filename;
      link.rel = 'noopener';
      window.document.body.appendChild(link);
      link.click();
      link.remove();
      window.setTimeout(() => URL.revokeObjectURL(url), 1000);
    } catch (err) {
      if (err?.name === 'AbortError' || controller.signal.aborted) return;
      if (err instanceof EditorialError && err.status === 401) {
        clearDraft();
        onUnauthorized();
        return;
      }
      if (err instanceof EditorialError && (err.status === 403 || err.status === 404)) {
        clearDraft();
      }
      setDownloadError(editorialErrorMessage(err, false));
    } finally {
      actionControllers.current.delete(controller);
      if (!controller.signal.aborted) setDownloading(false);
    }
  }

  function hideRecap() {
    clearDraft();
  }

  async function previewPublish() {
    if (!base || publishBusy || publishConfirming) return;
    abortPublish();
    const controller = new AbortController();
    publishController.current = controller;
    setPublishBusy(true);
    setPublishError('');
    setPublishReload(false);
    setPublishResult(null);
    setPublishPreview(null);
    try {
      const data = await editorialRequest(`${base}/publish/preview`, {
        method: 'POST',
        csrf,
        signal: controller.signal,
      });
      if (controller.signal.aborted || publishController.current !== controller) return;
      setPublishPreview(normalizePublishSummary(data));
    } catch (err) {
      if (
        err?.name === 'AbortError' ||
        controller.signal.aborted ||
        publishController.current !== controller
      ) {
        return;
      }
      setPublishPreview(null);
      if (err instanceof EditorialError && err.status === 401) {
        setPublishError('');
        onUnauthorized();
        return;
      }
      setPublishReload(publishNeedsReload(err));
      setPublishError(publishErrorMessage(err, false));
    } finally {
      if (publishController.current === controller) {
        publishController.current = null;
        setPublishBusy(false);
      }
    }
  }

  async function confirmPublish() {
    if (!base || !publishPreview || publishBusy || publishConfirming) return;
    abortPublish();
    const controller = new AbortController();
    publishController.current = controller;
    setPublishConfirming(true);
    setPublishError('');
    setPublishReload(false);
    try {
      const data = await editorialRequest(`${base}/publish/confirm`, {
        method: 'POST',
        csrf,
        signal: controller.signal,
        body: { intentHash: publishPreview.intentHash },
      });
      if (controller.signal.aborted || publishController.current !== controller) return;
      const result = normalizePublishResult(data);
      setPublishPreview(null);
      setPublishResult(result);
    } catch (err) {
      if (
        err?.name === 'AbortError' ||
        controller.signal.aborted ||
        publishController.current !== controller
      ) {
        return;
      }
      setPublishPreview(null);
      if (err instanceof EditorialError && err.status === 401) {
        setPublishError('');
        onUnauthorized();
        return;
      }
      setPublishReload(publishNeedsReload(err) || !(err instanceof EditorialError));
      setPublishError(publishErrorMessage(err, true));
    } finally {
      if (publishController.current === controller) {
        publishController.current = null;
        setPublishConfirming(false);
      }
    }
  }

  if (hidden) return null;

  const statusValue = status?.status || 'none';
  const modelMode = status?.mode === 'model';
  const managed = status?.managed === true;
  const stopRequested = status?.stopRequested === true;
  const resumeCheckpoint = status?.resumeCheckpoint === true;
  const resumeRequested = status?.resumeRequested === true;
  const stoppingActive =
    statusValue === 'stopping' ||
    ((statusValue === 'queued' || statusValue === 'running') && stopRequested);
  if (managedOnly && loaded && !loadError && !managed) return null;
  const selectedDocument = preview?.documents?.[selectedIndex] || preview?.documents?.[0] || null;
  const findings = selectedDocument?.review?.findings || [];
  const downloadReady =
    !preview?.legacy &&
    selectedDocument?.kind &&
    selectedDocument.kind !== 'teaser' &&
    (selectedDocument.state === 'accepted' ||
      selectedDocument.state === 'accepted with warnings');

  return (
    <section aria-labelledby="editorial-heading" className="editorial">
      <h2 id="editorial-heading">Private editorial</h2>
      {(!managedOnly || managed) && (
        <p className="hint">
          {managed
            ? 'Managed private recap uses the configured model. Captions may be sent to the model provider and model quota may be used. Files stay in the worker inbox; no publication occurs.'
            : modelMode
              ? 'Private recap uses the configured model. Captions may be sent to the model provider and model quota may be used. No publication occurs.'
              : "Private recap fixture: staged 'Private Recap Fixture.zip', simulated provider, no publication."}
        </p>
      )}

      {!loaded && !loadError && <p role="status">Loading private editorial…</p>}

      {loadError && (
        <div role="alert" className="error">
          <p>{loadError}</p>
          <button type="button" onClick={() => setReloadToken((value) => value + 1)}>
            Retry private editorial
          </button>
        </div>
      )}

      {loaded && !loadError && (
        <>
          <p className="editorial-status" role="status">
            Status:{' '}
            <strong>
              {stoppingActive ? STATUS_LABELS.stopping : STATUS_LABELS[statusValue] || statusValue}
            </strong>
          </p>

          {actionError &&
            (actionReload ? (
              <div role="alert" className="error">
                <p>{actionError}</p>
                <button type="button" onClick={() => window.location.reload()}>
                  Reload latest campaign
                </button>
              </div>
            ) : (
              <p role="alert" className="error">
                {actionError}
              </p>
            ))}

          {refreshError && (
            <p role="alert" className="error">
              {refreshError}
            </p>
          )}

          {statusValue === 'none' && (!managedOnly || managed) && (
            <>
              {managed ? (
                <>
                  <EditorialIntake
                    base={base}
                    campaignId={campaignId}
                    revision={canonicalRevision}
                    csrf={csrf}
                    onUnauthorized={onUnauthorized}
                    onSelectionChange={setSelection}
                    resetToken={intakeReset}
                  />
                  {!selection && (
                    <p className="hint">
                      Confirm a recording and its speaker matches before queueing the private recap.
                    </p>
                  )}
                  <button type="button" onClick={queueRecap} disabled={queueing || !selection}>
                    {queueing ? 'Queueing…' : 'Queue private recap'}
                  </button>
                </>
              ) : (
                <>
                  <p className="hint">
                    No private recap has been queued for this completed session.
                  </p>
                  <button type="button" onClick={queueRecap} disabled={queueing}>
                    {queueing ? 'Queueing…' : 'Queue private recap'}
                  </button>
                </>
              )}
            </>
          )}

          {statusValue === 'queued' && !stoppingActive && (
            <p className="hint">
              Queued. Work waits safely while the worker is offline and starts when the worker
              reconnects.
            </p>
          )}

          {statusValue === 'running' && !stoppingActive && (
            <p className="hint">
              {modelMode
                ? 'Running on the worker with the configured model. No publication occurs.'
                : 'Running on the worker with the simulated provider. No publication occurs.'}
            </p>
          )}

          {managed && (statusValue === 'queued' || statusValue === 'running') && (
            <button
              type="button"
              onClick={stopRecap}
              disabled={stopping || stopRequested}
            >
              Stop processing
            </button>
          )}

          {managed && stoppingActive && (
            <p className="hint" role="status">
              Stopping: stop is cooperative, so an in-flight model call may finish before the run
              stops. The run will not resume automatically.
            </p>
          )}

          {statusValue === 'ready' && (
            <>
              {previewError && (
                <p role="alert" className="error">
                  {previewError}
                </p>
              )}
              {downloadError && (
                <p role="alert" className="error">
                  {downloadError}
                </p>
              )}
              {preview && selectedDocument && (
                <div className="editorial-preview">
                  <h3 ref={previewHeadingRef} tabIndex={-1}>
                    Private recap draft
                  </h3>
                  {!preview.legacy && (
                    <div className="field">
                      <label htmlFor="editorial-draft-variant">Draft variant</label>
                      <select
                        id="editorial-draft-variant"
                        value={selectedIndex}
                        onChange={(event) => {
                          setSelectedIndex(Number(event.target.value));
                          setDownloadError('');
                        }}
                      >
                        {preview.documents.map((document, index) => (
                          <option key={`${document.kind}-${index}`} value={index}>
                            {document.kind || `Draft ${index + 1}`}
                          </option>
                        ))}
                      </select>
                    </div>
                  )}
                  {preview.legacy ? (
                    <p className="hint">
                      Review verdict:{' '}
                      <strong>{selectedDocument.review.verdict || 'unknown'}</strong>
                      {' (simulated review)'}
                      {selectedDocument.revision !== undefined
                        ? ` · Revision ${selectedDocument.revision}`
                        : ''}
                    </p>
                  ) : (
                    <>
                      <p className="hint">
                        State: <strong>{selectedDocument.state || 'unknown'}</strong>
                        {' · '}
                        Revision:{' '}
                        <strong>
                          {selectedDocument.revision !== undefined &&
                          selectedDocument.revision !== null
                            ? selectedDocument.revision
                            : 'unknown'}
                        </strong>
                      </p>
                      <p className="hint">
                        Review verdict:{' '}
                        <strong>{selectedDocument.review.verdict || 'unknown'}</strong>
                        {modelMode ? '' : ' (simulated review)'}
                      </p>
                    </>
                  )}
                  {findings.length > 0 && (
                    <ul className="editorial-findings" aria-label="Private recap review findings">
                      {findings.map((finding, index) => {
                        if (typeof finding === 'string') {
                          return <li key={index}>{finding}</li>;
                        }
                        const parts = [finding?.severity, finding?.code, finding?.description].filter(
                          (part) => typeof part === 'string' && part,
                        );
                        return <li key={index}>{parts.join(' — ') || 'Finding'}</li>;
                      })}
                    </ul>
                  )}
                  <div className="editorial-draft">{selectedDocument.draft}</div>
                  {downloadReady && (
                    <button
                      type="button"
                      onClick={() => downloadRecap(selectedDocument)}
                      disabled={downloading}
                    >
                      {downloading ? 'Downloading PDF…' : 'Download PDF'}
                    </button>
                  )}
                  {managed && !preview.legacy && preview.evidence && (
                    <details className="editorial-evidence">
                      <summary>Verified evidence</summary>
                      <div
                        className="editorial-evidence-body"
                        style={{
                          display: 'grid',
                          gap: '0.5rem',
                          minWidth: 0,
                          marginTop: '0.6rem',
                          overflowWrap: 'anywhere',
                        }}
                      >
                        <p className="hint" style={{ margin: 0 }}>
                          Coverage: {preview.evidence.coverage.total} cues — evidence{' '}
                          {preview.evidence.coverage.evidence}, no event{' '}
                          {preview.evidence.coverage.noEvent}, recap{' '}
                          {preview.evidence.coverage.recap}.
                        </p>
                        {preview.evidence.facts.length > 0 ? (
                          <ul className="editorial-findings" aria-label="Verified evidence facts">
                            {preview.evidence.facts.map((fact, index) => (
                              <li key={index}>
                                {fact.text}{' '}
                                <span style={{ color: 'var(--text-muted)' }}>
                                  Cues: {fact.cues.join(', ')}
                                </span>
                              </li>
                            ))}
                          </ul>
                        ) : (
                          <p className="hint" style={{ margin: 0 }}>
                            No verified fact text was included in this preview.
                          </p>
                        )}
                        {(preview.evidence.truncated || preview.evidence.omitted > 0) && (
                          <p className="hint" style={{ margin: 0 }}>
                            {preview.evidence.omitted > 0
                              ? `Omitted ${preview.evidence.omitted} ${
                                  preview.evidence.omitted === 1
                                    ? 'verified fact'
                                    : 'verified facts'
                                } from this preview.`
                              : 'Some verified evidence was shortened for this preview.'}
                          </p>
                        )}
                      </div>
                    </details>
                  )}
                  {managed && !preview.legacy && selectedDocument.kind && (
                    <EditorialEdit
                      key={`${base}:${selectedDocument.kind}`}
                      base={base}
                      csrf={csrf}
                      campaignRevision={canonicalRevision}
                      document={selectedDocument}
                      onUnauthorized={onUnauthorized}
                      onReopen={refreshPreview}
                    />
                  )}
                </div>
              )}
              {preview ? (
                <button type="button" onClick={hideRecap}>
                  Hide private recap
                </button>
              ) : (
                <button type="button" onClick={showRecap} disabled={previewing}>
                  {previewing ? 'Loading private recap…' : 'Show private recap'}
                </button>
              )}
              {managed && preview && (
                <section className="editorial-publish" aria-labelledby="hosted-publish-heading">
                  <h3 id="hosted-publish-heading" ref={publishHeadingRef} tabIndex={-1}>
                    Hosted publish
                  </h3>
                  <p className="hint">
                    Review approved files, player-facing text, and routes before confirming.
                    Confirmation publishes once and is never retried automatically.
                  </p>
                  {publishError &&
                    (publishReload ? (
                      <div role="alert" className="error">
                        <p>{publishError}</p>
                        <button type="button" onClick={() => window.location.reload()}>
                          Reload latest campaign
                        </button>
                      </div>
                    ) : (
                      <p role="alert" className="error">
                        {publishError}
                      </p>
                    ))}
                  {publishResult && (
                    <div
                      role="status"
                      className="status"
                      style={{ display: 'grid', gap: '0.5rem', minWidth: 0 }}
                    >
                      <p style={{ margin: 0 }}>Hosted publish finished. Results:</p>
                      {publishResult.effects.length > 0 ? (
                        <ul
                          className="editorial-findings"
                          aria-label="Hosted publish effects"
                          style={{ margin: 0 }}
                        >
                          {publishResult.effects.map((effect, index) => (
                            <li
                              key={`${effect.name}-${index}`}
                              style={{ overflowWrap: 'anywhere', wordBreak: 'break-word' }}
                            >
                              <strong>{publishDestinationLabel(effect.name)}</strong>:{' '}
                              {effect.status}
                              {effect.reason ? ` — ${publishReasonLabel(effect.reason)}` : ''}
                            </li>
                          ))}
                        </ul>
                      ) : (
                        <p style={{ margin: 0 }}>No destination effects were recorded.</p>
                      )}
                    </div>
                  )}
                  {publishPreview && (
                    <div style={{ display: 'grid', gap: '0.75rem', minWidth: 0 }}>
                      <div style={{ minWidth: 0 }}>
                        <h4 style={{ margin: '0 0 0.35rem' }}>Approved files</h4>
                        {publishPreview.files.length > 0 ? (
                          <ul
                            className="editorial-findings"
                            aria-label="Approved publish files"
                            style={{ margin: 0 }}
                          >
                            {publishPreview.files.map((file, index) => (
                              <li
                                key={`${file.kind}-${file.filename}-${index}`}
                                style={{ overflowWrap: 'anywhere', wordBreak: 'break-word' }}
                              >
                                <strong>{file.kind || 'File'}</strong>: {file.filename || 'Unnamed file'}
                                {file.destination
                                  ? ` → ${publishDestinationLabel(file.destination)}`
                                  : ''}
                              </li>
                            ))}
                          </ul>
                        ) : (
                          <p className="hint" style={{ margin: 0 }}>
                            No approved files listed.
                          </p>
                        )}
                      </div>
                      <div style={{ minWidth: 0 }}>
                        <h4 style={{ margin: '0 0 0.35rem' }}>Target player-facing text</h4>
                        <p className="hint" style={{ margin: 0 }}>
                          {publishPreview.target.number
                            ? `Session #${publishPreview.target.number}`
                            : publishPreview.target.state === 'waiting'
                              ? 'Waiting for a target session'
                              : 'No target session'}
                          {publishPreview.target.start
                            ? ` · ${publishPreview.target.start}`
                            : ''}
                          {publishPreview.target.timezone
                            ? ` (${publishPreview.target.timezone})`
                            : ''}
                        </p>
                        <dl style={{ display: 'grid', gap: '0.5rem', margin: '0.5rem 0 0', minWidth: 0 }}>
                          <div style={{ minWidth: 0 }}>
                            <dt>Title</dt>
                            <dd
                              style={{
                                overflowWrap: 'anywhere',
                                wordBreak: 'break-word',
                                whiteSpace: 'pre-wrap',
                              }}
                            >
                              {publishPreview.target.title
                                ? publishPreview.target.title
                                : 'No title set'}
                            </dd>
                          </div>
                          <div style={{ minWidth: 0 }}>
                            <dt>Teaser</dt>
                            <dd
                              style={{
                                overflowWrap: 'anywhere',
                                wordBreak: 'break-word',
                                whiteSpace: 'pre-wrap',
                              }}
                            >
                              {publishPreview.target.teaser
                                ? publishPreview.target.teaser
                                : 'No teaser set'}
                            </dd>
                          </div>
                        </dl>
                        <p className="hint" style={{ margin: '0.45rem 0 0' }}>
                          Ledger title: <strong>{publishActionLabel(publishPreview.target.titleAction)}</strong>{' '}
                          · Teaser: <strong>{publishActionLabel(publishPreview.target.teaserAction)}</strong>
                        </p>
                      </div>
                      <div style={{ minWidth: 0 }}>
                        <h4 style={{ margin: '0 0 0.35rem' }}>Routes</h4>
                        <p className="hint" style={{ margin: 0, overflowWrap: 'anywhere' }}>
                          Discord notes channel:{' '}
                          <strong>{publishPreview.notesChannelId || 'not set'}</strong> · Calendar:{' '}
                          <strong>{publishPreview.calendarId || 'not set'}</strong> · Foundry world:{' '}
                          <strong>{publishPreview.foundryWorld || 'not set'}</strong>
                        </p>
                        {publishPreview.destinations.length > 0 ? (
                          <ul
                            className="editorial-findings"
                            aria-label="Hosted publish routes"
                            style={{ margin: '0.4rem 0 0' }}
                          >
                            {publishPreview.destinations.map((destination) => (
                              <li
                                key={destination.name}
                                style={{ overflowWrap: 'anywhere', wordBreak: 'break-word' }}
                              >
                                <strong>{publishDestinationLabel(destination.name)}</strong> —{' '}
                                {publishRouteLabel(publishPreview, destination.name)} —{' '}
                                {destination.enabled
                                  ? 'included'
                                  : `skipped (${publishReasonLabel(destination.reason)})`}
                              </li>
                            ))}
                          </ul>
                        ) : (
                          <p className="hint" style={{ margin: '0.35rem 0 0' }}>
                            No publish destinations configured.
                          </p>
                        )}
                      </div>
                      <div
                        style={{
                          display: 'flex',
                          flexWrap: 'wrap',
                          gap: '0.6rem',
                          minWidth: 0,
                        }}
                      >
                        <button
                          type="button"
                          onClick={confirmPublish}
                          disabled={publishConfirming || publishBusy}
                        >
                          {publishConfirming ? 'Publishing…' : 'Confirm hosted publish'}
                        </button>
                        <button
                          type="button"
                          onClick={previewPublish}
                          disabled={publishBusy || publishConfirming}
                        >
                          {publishBusy ? 'Loading preview…' : 'Refresh preview'}
                        </button>
                      </div>
                      <p className="hint" style={{ margin: 0 }}>
                        Confirming publishes to enabled destinations now. This action is sent once
                        and is never retried automatically.
                      </p>
                    </div>
                  )}
                  {!publishPreview && !publishReload && !publishResult && (
                    <button type="button" onClick={previewPublish} disabled={publishBusy}>
                      {publishBusy ? 'Loading publish preview…' : 'Preview hosted publish'}
                    </button>
                  )}
                </section>
              )}
            </>
          )}

          {statusValue === 'held' && (
            <div role="alert" className="error">
              <p>{heldReason(status?.reason, managed, resumeCheckpoint)}</p>
            </div>
          )}

          {managed &&
            statusValue === 'held' &&
            status?.reason === 'stopped' &&
            resumeCheckpoint &&
            !resumeRequested && (
              <button type="button" onClick={resumeRecap} disabled={resuming}>
                {resuming ? 'Resuming…' : 'Resume processing'}
              </button>
            )}

          {managed &&
            statusValue === 'held' &&
            status?.reason === 'stopped' &&
            resumeCheckpoint &&
            resumeRequested && (
              <p className="hint" role="status">
                Resume requested. The worker will continue from the saved checkpoint.
              </p>
            )}

          {managed && (
            <>
              {showScanPolicy && (
                <EditorialScanPolicy
                  campaignId={campaignId}
                  campaign={campaign}
                  revision={revision}
                  csrf={csrf}
                  onUnauthorized={onUnauthorized}
                  onRevision={handleRevision}
                />
              )}
              <button
                type="button"
                aria-expanded={modelRoutingOpen}
                onClick={() => setModelRoutingOpen((open) => !open)}
              >
                {modelRoutingOpen ? 'Hide approved model routing' : 'Show approved model routing'}
              </button>
              {modelRoutingOpen && (
                <EditorialModelView campaign={campaign} csrf={csrf} onUnauthorized={onUnauthorized} />
              )}
            </>
          )}
        </>
      )}
    </section>
  );
}
