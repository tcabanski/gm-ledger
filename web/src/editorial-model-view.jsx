// SPDX-License-Identifier: GPL-3.0-or-later

import React, { useCallback, useEffect, useId, useRef, useState } from 'react';

const EFFORTS = new Set(['', 'low', 'medium', 'high']);
const EFFORT_OPTIONS = ['', 'low', 'medium', 'high'];
const REVISION_PATTERN = /^[0-9a-f]{64}$/;

class EditorialModelViewError extends Error {
  constructor(status, code) {
    super(code || `HTTP ${status}`);
    this.name = 'EditorialModelViewError';
    this.status = status;
    this.code = code;
  }
}

function validModelName(value) {
  return (
    typeof value === 'string' &&
    value.length > 0 &&
    value.length <= 200 &&
    value.trim() === value &&
    !/[\u0000-\u001f\u007f]/.test(value)
  );
}

function normalizeModelViewRole(role) {
  if (!role || typeof role !== 'object' || Array.isArray(role)) return null;
  const model = typeof role.model === 'string' ? role.model : '';
  const reasoningEffort = typeof role.reasoningEffort === 'string' ? role.reasoningEffort : '';
  if (!validModelName(model) || !EFFORTS.has(reasoningEffort)) {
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
  if (data.editable !== undefined && typeof data.editable !== 'boolean') invalid();
  const editable = data.editable === true;
  return {
    revision: data.revision,
    writing,
    analysisReview,
    creativeDrafting: { reasoningEffort, temperature },
    editable,
  };
}

function draftFromView(view) {
  return {
    writingModel: view?.writing?.model || '',
    writingEffort: view?.writing?.reasoningEffort || '',
    analysisReviewModel: view?.analysisReview?.model || '',
    analysisReviewEffort: view?.analysisReview?.reasoningEffort || '',
    creativeEffort: view?.creativeDrafting?.reasoningEffort || '',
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

async function updateModelView(path, { csrf, change, signal }) {
  const headers = { Accept: 'application/json', 'Content-Type': 'application/json' };
  if (csrf) headers['X-CSRF-Token'] = csrf;
  const response = await fetch(path, {
    method: 'PUT',
    headers,
    signal,
    credentials: 'same-origin',
    cache: 'no-store',
    body: JSON.stringify(change),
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
    return 'The assigned worker is offline or unavailable. Model routing could not be loaded, and no work was queued. Try again when the worker is online.';
  }
  if (err.code === 'state_unavailable' || err.code === 'stale_revision') {
    return 'This campaign or session slot changed. Reload the latest campaign before trying again.';
  }
  if (err.code === 'invalid_model_view') {
    return 'The worker returned invalid model routing. No work was queued. Try again.';
  }
  return `The model routing request failed (${err.status}). Try again.`;
}

function saveErrorMessage(err) {
  if (!(err instanceof EditorialModelViewError)) {
    return 'The model settings change failed or its outcome is uncertain and was not retried automatically. The latest model routing is read back below; check the model names and efforts before trying again.';
  }
  if (err.status === 401) return 'Your session has ended. Sign in again to continue.';
  if (err.status === 403) {
    return 'Access denied. Only a live installation operator can change model settings.';
  }
  if (err.status === 404) return 'Model routing is not available for this session slot.';
  if (err.status === 409 || err.code === 'conflict' || err.code === 'model_settings_conflict') {
    return 'Model routing changed since it was loaded. Refresh model routing to check the latest policy revision before trying again. The change was not retried automatically.';
  }
  if (err.status === 422 || err.status === 400 || err.code === 'invalid_request') {
    return 'Check the exact model names and selected reasoning efforts and try again. No change was accepted.';
  }
  if (err.status === 503 || err.code === 'model_view_unavailable' || err.code === 'model_settings_unavailable') {
    return 'The assigned worker is offline, could not apply the exact model names to all configured roles, or did not confirm the change. The outcome is uncertain and it was not retried automatically. The latest model routing is read back below; check the model names and efforts before trying again.';
  }
  if (err.code === 'invalid_model_view') {
    return 'The worker returned an invalid or uncertain model routing response. The outcome is uncertain and it was not retried automatically. The latest model routing is read back below; check the model names and efforts before trying again.';
  }
  if (err.status >= 500 || err.status === 0) {
    return 'The model settings change outcome is uncertain and it was not retried automatically. The latest model routing is read back below; check the model names and efforts before trying again.';
  }
  return `The model routing change failed (${err.status}) and was not retried automatically.`;
}

function isUncertainSaveError(err) {
  if (!(err instanceof EditorialModelViewError)) return true;
  if (err.status === 401 || err.status === 403 || err.status === 404) return false;
  if (err.status === 409 || err.code === 'conflict' || err.code === 'model_settings_conflict') {
    return false;
  }
  if (err.status === 422 || err.status === 400 || err.code === 'invalid_request') return false;
  return true;
}

function effortLabel(value) {
  return value || 'default';
}

const MODEL_FIELDS = [
  { key: 'writingModel', label: 'Writing model' },
  { key: 'analysisReviewModel', label: 'Analysis & review model' },
];

const EFFORT_FIELDS = [
  { key: 'writingEffort', label: 'Writing reasoning effort', inherit: false },
  { key: 'analysisReviewEffort', label: 'Analysis & review reasoning effort', inherit: false },
  { key: 'creativeEffort', label: 'Creative drafting reasoning effort', inherit: true },
];

export function EditorialModelView({ campaign, csrf, onUnauthorized }) {
  const headingId = useId();
  const fieldIds = {
    writingModel: useId(),
    writingEffort: useId(),
    analysisReviewModel: useId(),
    analysisReviewEffort: useId(),
    creativeEffort: useId(),
  };
  const campaignId = campaign?.id || '';
  const slotId = campaign?.slot?.id || '';
  const path =
    campaignId && slotId
      ? `/api/campaigns/${encodeURIComponent(campaignId)}/slots/${encodeURIComponent(slotId)}/editorial/model-view`
      : '';
  const [state, setState] = useState({ loading: false, view: null, error: '' });
  const [draft, setDraft] = useState(draftFromView(null));
  const [confirming, setConfirming] = useState(false);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState('');
  const [saveStatus, setSaveStatus] = useState('');
  const controllerRef = useRef(null);
  const saveControllerRef = useRef(null);
  const requestRef = useRef(0);
  const saveRequestRef = useRef(0);

  const abort = useCallback(() => {
    if (controllerRef.current) {
      controllerRef.current.abort();
      controllerRef.current = null;
    }
  }, []);

  const abortSave = useCallback(() => {
    if (saveControllerRef.current) {
      saveControllerRef.current.abort();
      saveControllerRef.current = null;
    }
    saveRequestRef.current += 1;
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
        setDraft(draftFromView(view));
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
      abortSave();
      requestRef.current += 1;
      setState({ loading: false, view: null, error: '' });
      setDraft(draftFromView(null));
      setConfirming(false);
      setSaving(false);
      setSaveError('');
      setSaveStatus('');
      return undefined;
    }
    setConfirming(false);
    setSaving(false);
    setSaveError('');
    setSaveStatus('');
    load();
    return () => {
      abort();
      abortSave();
      requestRef.current += 1;
    };
  }, [path, load, abort, abortSave]);

  if (!path) return null;
  const { loading, view, error } = state;
  const editable = view?.editable === true;
  const currentDraft = draftFromView(view);
  const unchanged =
    !view ||
    (draft.writingModel === currentDraft.writingModel &&
      draft.writingEffort === currentDraft.writingEffort &&
      draft.analysisReviewModel === currentDraft.analysisReviewModel &&
      draft.analysisReviewEffort === currentDraft.analysisReviewEffort &&
      draft.creativeEffort === currentDraft.creativeEffort);
  const modelsChanged =
    !!view &&
    (draft.writingModel !== view.writing.model ||
      draft.analysisReviewModel !== view.analysisReview.model);

  function refresh() {
    if (loading || saving) return;
    setConfirming(false);
    setSaveError('');
    setSaveStatus('');
    load();
  }

  function updateField(key, value) {
    setDraft((previous) => ({ ...previous, [key]: value }));
    setConfirming(false);
    setSaveError('');
    setSaveStatus('');
  }

  function beginConfirm(event) {
    event?.preventDefault();
    if (loading || saving || !view || !editable) return;
    if (unchanged) {
      setConfirming(false);
      setSaveStatus('No model or reasoning effort changes to apply.');
      return;
    }
    if (!validModelName(draft.writingModel) || !validModelName(draft.analysisReviewModel)) {
      setConfirming(false);
      setSaveError(
        'Enter exact writing and analysis & review model names without leading or trailing spaces (up to 200 characters).',
      );
      return;
    }
    if (!csrf) {
      setSaveError('Your session is missing a security token. Sign in again to continue.');
      return;
    }
    setSaveError('');
    setSaveStatus('');
    setConfirming(true);
  }

  async function applyChange() {
    if (
      loading ||
      saving ||
      !view ||
      !editable ||
      !csrf ||
      unchanged ||
      !validModelName(draft.writingModel) ||
      !validModelName(draft.analysisReviewModel)
    ) {
      return;
    }
    abortSave();
    const seq = saveRequestRef.current;
    const controller = new AbortController();
    saveControllerRef.current = controller;
    setSaving(true);
    setConfirming(false);
    setSaveError('');
    setSaveStatus(modelsChanged ? 'Applying model changes…' : 'Applying reasoning effort change…');
    try {
      const change = {
        revision: view.revision,
        writingEffort: draft.writingEffort,
        analysisReviewEffort: draft.analysisReviewEffort,
        creativeEffort: draft.creativeEffort,
      };
      if (draft.writingModel !== view.writing.model) change.writingModel = draft.writingModel;
      if (draft.analysisReviewModel !== view.analysisReview.model) {
        change.analysisReviewModel = draft.analysisReviewModel;
      }
      const next = await updateModelView(path, {
        csrf,
        change,
        signal: controller.signal,
      });
      if (saveRequestRef.current !== seq || controller.signal.aborted) return;
      saveControllerRef.current = null;
      setState({ loading: false, view: next, error: '' });
      setDraft(draftFromView(next));
      setSaveStatus(
        modelsChanged
          ? 'Model and reasoning effort settings updated. They apply globally to future runs on the assigned worker. No work was queued.'
          : 'Model reasoning effort updated. It applies globally to future runs on the assigned worker. No work was queued.',
      );
    } catch (err) {
      if (saveRequestRef.current !== seq || err?.name === 'AbortError' || controller.signal.aborted) {
        return;
      }
      saveControllerRef.current = null;
      if (err instanceof EditorialModelViewError && err.status === 401) {
        setState({ loading: false, view: null, error: '' });
        setSaveStatus('');
        if (typeof onUnauthorized === 'function') onUnauthorized();
        return;
      }
      setSaveError(saveErrorMessage(err));
      setSaveStatus('');
      if (isUncertainSaveError(err)) load();
    } finally {
      if (saveRequestRef.current === seq) {
        if (saveControllerRef.current === controller) saveControllerRef.current = null;
        setSaving(false);
      }
    }
  }

  return (
    <section className="editorial-preview" aria-labelledby={headingId}>
      <div className="section-head">
        <h3 id={headingId}>Approved model routing</h3>
        <button type="button" onClick={refresh} disabled={loading || saving}>
          {loading ? 'Checking worker…' : 'Refresh model routing'}
        </button>
      </div>
      <p className="hint">
        {editable
          ? 'Model names and reasoning effort changes apply globally to future runs on the assigned worker. Enter exact model names; no approved model list is used, and no endpoints, prompts or credentials are shown.'
          : 'Read-only routing from the assigned worker. No work is queued and no endpoints, prompts or credentials are shown.'}
      </p>
      {loading && (
        <p role="status" className="hint">
          Checking the assigned worker for the current model routing…
        </p>
      )}
      {error && (
        <p role="alert" className="error">
          {error}
        </p>
      )}
      {saveError && (
        <p role="alert" className="error">
          {saveError}
        </p>
      )}
      {saveStatus && (
        <p role="status" className="hint">
          {saveStatus}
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
          {editable && (
            <form
              onSubmit={beginConfirm}
              aria-label="Model name and reasoning effort form"
              style={{ display: 'grid', gap: '0.5rem', minWidth: 0, margin: 0 }}
            >
              <div
                role="group"
                aria-label="Model name controls"
                style={{ display: 'flex', flexWrap: 'wrap', gap: '0.5rem 0.75rem', minWidth: 0 }}
              >
                {MODEL_FIELDS.map((field) => (
                  <div key={field.key} className="field" style={{ minWidth: 0, flex: '1 1 12rem' }}>
                    <label htmlFor={fieldIds[field.key]}>{field.label}</label>
                    <input
                      type="text"
                      id={fieldIds[field.key]}
                      value={draft[field.key]}
                      onChange={(event) => updateField(field.key, event.target.value)}
                      maxLength={200}
                      autoComplete="off"
                      autoCapitalize="none"
                      spellCheck={false}
                      disabled={saving || loading}
                    />
                  </div>
                ))}
              </div>
              <div
                role="group"
                aria-label="Reasoning effort controls"
                style={{ display: 'flex', flexWrap: 'wrap', gap: '0.5rem 0.75rem', minWidth: 0 }}
              >
                {EFFORT_FIELDS.map((field) => (
                  <div key={field.key} className="field" style={{ minWidth: 0 }}>
                    <label htmlFor={fieldIds[field.key]}>{field.label}</label>
                    <select
                      id={fieldIds[field.key]}
                      value={draft[field.key]}
                      onChange={(event) => updateField(field.key, event.target.value)}
                      disabled={saving || loading}
                    >
                      {EFFORT_OPTIONS.map((value) => (
                        <option key={value || 'default'} value={value}>
                          {value || (field.inherit ? 'inherit writer' : 'default')}
                        </option>
                      ))}
                    </select>
                  </div>
                ))}
              </div>
              <p className="hint" style={{ margin: 0 }}>
                Changes apply globally to future runs on the assigned worker. Existing runs are
                unchanged and no work is queued.
              </p>
              {unchanged && (
                <p className="hint" style={{ margin: 0 }}>
                  No model or reasoning effort changes to apply.
                </p>
              )}
              <div style={{ display: 'flex', flexWrap: 'wrap', gap: '0.6rem', minWidth: 0 }}>
                <button type="submit" disabled={saving || loading || unchanged || confirming}>
                  {saving
                    ? 'Applying…'
                    : modelsChanged
                      ? 'Apply model and effort changes'
                      : 'Apply effort changes'}
                </button>
              </div>
              {confirming && (
                <div
                  className="confirm-box"
                  role="group"
                  aria-label={modelsChanged ? 'Confirm model and effort change' : 'Confirm model effort change'}
                >
                  <p>
                    {modelsChanged
                      ? 'Apply these model names and reasoning effort changes globally to future runs on the assigned worker? Existing runs are unchanged and no work is queued.'
                      : 'Apply these reasoning effort changes globally to future runs on the assigned worker? Existing runs are unchanged and no work is queued.'}
                  </p>
                  <div className="actions">
                    <button type="button" onClick={applyChange} disabled={saving}>
                      Confirm apply globally
                    </button>
                    <button
                      type="button"
                      onClick={() => setConfirming(false)}
                      disabled={saving}
                    >
                      Cancel
                    </button>
                  </div>
                </div>
              )}
            </form>
          )}
        </>
      )}
    </section>
  );
}

export default EditorialModelView;
