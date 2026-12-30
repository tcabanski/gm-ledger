// SPDX-License-Identifier: GPL-3.0-or-later

import React, { useCallback, useEffect, useId, useRef, useState } from 'react';

const EFFORTS = new Set(['', 'low', 'medium', 'high']);
const REVISION_PATTERN = /^[0-9a-f]{64}$/;

class EditorialModelViewError extends Error {
  constructor(status, code) {
    super(code || `HTTP ${status}`);
    this.name = 'EditorialModelViewError';
    this.status = status;
    this.code = code;
  }
}

function normalizeModelViewRole(role) {
  if (!role || typeof role !== 'object' || Array.isArray(role)) return null;
  const model = typeof role.model === 'string' ? role.model : '';
  const reasoningEffort = typeof role.reasoningEffort === 'string' ? role.reasoningEffort : '';
  if (!model || model.length > 200 || model.trim() !== model || !EFFORTS.has(reasoningEffort)) {
    return null;
  }
  return { model, reasoningEffort };
}

function normalizeModelView(data) {
  const invalid = () => {
    throw new EditorialModelViewError(502, 'invalid_model_view');
  };
  if (!data || typeof data !== 'object' || Array.isArray(data)) invalid();
  if (typeof data.revision !== 'string' || !REVISION_PATTERN.test(data.revision)) invalid();
  const writing = normalizeModelViewRole(data.writing);
  const analysisReview = normalizeModelViewRole(data.analysisReview);
  if (!writing || !analysisReview) invalid();
  const creative = data.creativeDrafting;
  if (!creative || typeof creative !== 'object' || Array.isArray(creative)) invalid();
  const reasoningEffort = typeof creative.reasoningEffort === 'string' ? creative.reasoningEffort : '';
  const temperature = creative.temperature;
  if (
    !EFFORTS.has(reasoningEffort) ||
    typeof temperature !== 'number' ||
    !Number.isFinite(temperature) ||
    temperature < 0 ||
    temperature > 2
  ) {
    invalid();
  }
  return {
    revision: data.revision,
    writing,
    analysisReview,
    creativeDrafting: { reasoningEffort, temperature },
  };
}

async function fetchModelView(path, signal) {
  const response = await fetch(path, {
    method: 'GET',
    headers: { Accept: 'application/json' },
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
    throw new EditorialModelViewError(
      response.status,
      data && typeof data.error === 'string' ? data.error : '',
    );
  }
  return normalizeModelView(data);
}

function modelViewErrorMessage(err) {
  if (!(err instanceof EditorialModelViewError)) {
    return 'Network error. Check your connection and try again.';
  }
  if (err.status === 401) return 'Your session has ended. Sign in again to continue.';
  if (err.status === 403) {
    return 'Access denied. You do not have permission to view model routing for this campaign.';
  }
  if (err.status === 404) return 'Model routing is not available for this session slot.';
  if (err.status === 503 || err.code === 'model_view_unavailable') {
    return 'The assigned worker is offline or unavailable. Approved model routing could not be loaded, and no work was queued. Try again when the worker is online.';
  }
  if (err.code === 'state_unavailable' || err.code === 'stale_revision') {
    return 'This campaign or session slot changed. Reload the latest campaign before trying again.';
  }
  if (err.code === 'invalid_model_view') {
    return 'The worker returned invalid model routing. No work was queued. Try again.';
  }
  return `The model routing request failed (${err.status}). Try again.`;
}

function effortLabel(value) {
  return value || 'default';
}

export function EditorialModelView({ campaign, onUnauthorized }) {
  const headingId = useId();
  const campaignId = campaign?.id || '';
  const slotId = campaign?.slot?.id || '';
  const path =
    campaignId && slotId
      ? `/api/campaigns/${encodeURIComponent(campaignId)}/slots/${encodeURIComponent(slotId)}/editorial/model-view`
      : '';
  const [state, setState] = useState({ loading: false, view: null, error: '' });
  const controllerRef = useRef(null);
  const requestRef = useRef(0);

  const abort = useCallback(() => {
    if (controllerRef.current) {
      controllerRef.current.abort();
      controllerRef.current = null;
    }
  }, []);

  const load = useCallback(() => {
    if (!path) return;
    abort();
    const requestId = requestRef.current + 1;
    requestRef.current = requestId;
    const controller = new AbortController();
    controllerRef.current = controller;
    setState({ loading: true, view: null, error: '' });
    fetchModelView(path, controller.signal)
      .then((view) => {
        if (requestRef.current !== requestId) return;
        controllerRef.current = null;
        setState({ loading: false, view, error: '' });
      })
      .catch((err) => {
        if (requestRef.current !== requestId || err?.name === 'AbortError') return;
        controllerRef.current = null;
        if (err instanceof EditorialModelViewError && err.status === 401) {
          setState({ loading: false, view: null, error: '' });
          if (typeof onUnauthorized === 'function') onUnauthorized();
          return;
        }
        setState({ loading: false, view: null, error: modelViewErrorMessage(err) });
      });
  }, [path, abort, onUnauthorized]);

  useEffect(() => {
    if (!path) {
      abort();
      requestRef.current += 1;
      setState({ loading: false, view: null, error: '' });
      return undefined;
    }
    load();
    return () => {
      abort();
      requestRef.current += 1;
    };
  }, [path, load, abort]);

  if (!path) return null;
  const { loading, view, error } = state;

  return (
    <section className="editorial-preview" aria-labelledby={headingId}>
      <div className="section-head">
        <h3 id={headingId}>Approved model routing</h3>
        <button type="button" onClick={load} disabled={loading}>
          {loading ? 'Checking worker…' : 'Refresh model routing'}
        </button>
      </div>
      <p className="hint">
        Read-only routing from the assigned worker. No work is queued and no endpoints, prompts or
        credentials are shown.
      </p>
      {loading && (
        <p role="status" className="hint">
          Checking the assigned worker for the current approved model routing…
        </p>
      )}
      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}
      {view && !loading && !error && (
        <>
          <p className="hint">
            Writing: <strong>{view.writing.model}</strong> · reasoning effort:{' '}
            <strong>{effortLabel(view.writing.reasoningEffort)}</strong>
          </p>
          <p className="hint">
            Analysis &amp; review: <strong>{view.analysisReview.model}</strong> · reasoning effort:{' '}
            <strong>{effortLabel(view.analysisReview.reasoningEffort)}</strong>
          </p>
          <p className="hint">
            Creative drafting: temperature <strong>{view.creativeDrafting.temperature}</strong> ·
            reasoning effort{' '}
            <strong>
              {view.creativeDrafting.reasoningEffort
                ? view.creativeDrafting.reasoningEffort
                : 'inherits writer'}
            </strong>
          </p>
          <p className="hint">
            Policy revision:{' '}
            <strong style={{ overflowWrap: 'anywhere', wordBreak: 'break-word' }}>
              {view.revision}
            </strong>
          </p>
        </>
      )}
    </section>
  );
}

export default EditorialModelView;
