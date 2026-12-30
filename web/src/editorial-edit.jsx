// SPDX-License-Identifier: GPL-3.0-or-later

import React, { useEffect, useId, useRef, useState } from 'react';

const POLL_MS = 500;
const MAX_WAIT_MS = 30000;
const REQUEST_TIMEOUT_MS = 8000;
const MAX_REPLACEMENT_BYTES = 48 * 1024;
const EDIT_STATUSES = new Set([
  'running',
  'claimed',
  'pending',
  'accepted',
  'held',
  'rejected',
  'uncertain',
]);
const REOPEN_TONES = new Set(['stale', 'ambiguous', 'held', 'rejected', 'uncertain']);

class EditorialEditError extends Error {
  constructor(status, code) {
    super(code || `HTTP ${status}`);
    this.name = 'EditorialEditError';
    this.status = status;
    this.code = code;
  }
}

function newEditId() {
  const cryptoObj = typeof globalThis !== 'undefined' ? globalThis.crypto : null;
  if (!cryptoObj || typeof cryptoObj.getRandomValues !== 'function') return '';
  const bytes = new Uint8Array(32);
  cryptoObj.getRandomValues(bytes);
  let id = '';
  for (const byte of bytes) id += byte.toString(16).padStart(2, '0');
  return id;
}

async function readResponseJson(response) {
  const text = await response.text();
  if (!text) return null;
  try {
    return JSON.parse(text);
  } catch {
    return null;
  }
}

async function responseError(response) {
  const data = await readResponseJson(response);
  return new EditorialEditError(
    response.status,
    data && typeof data.error === 'string' ? data.error : '',
  );
}

async function postEdit(url, body, { csrf, revision, signal, timeoutMs }) {
  const controller = new AbortController();
  let timedOut = false;
  const onAbort = () => controller.abort();
  if (signal) {
    if (signal.aborted) controller.abort();
    else signal.addEventListener('abort', onAbort, { once: true });
  }
  const timer = window.setTimeout(() => {
    timedOut = true;
    controller.abort();
  }, timeoutMs);
  const headers = { Accept: 'application/json', 'Content-Type': 'application/json' };
  if (csrf) headers['X-CSRF-Token'] = csrf;
  if (revision !== undefined) headers['If-Match'] = `"${revision}"`;
  try {
    const response = await fetch(url, {
      method: 'POST',
      headers,
      credentials: 'same-origin',
      cache: 'no-store',
      signal: controller.signal,
      body: JSON.stringify(body),
    });
    if (!response.ok) throw await responseError(response);
    if (response.status !== 202) {
      throw new EditorialEditError(502, 'invalid_edit_response');
    }
    await response.text().catch(() => '');
  } catch (err) {
    if (timedOut) throw new EditorialEditError(0, 'edit_timeout');
    throw err;
  } finally {
    window.clearTimeout(timer);
    if (signal) signal.removeEventListener('abort', onAbort);
  }
}

async function fetchEditStatus(url, { signal, timeoutMs }) {
  const controller = new AbortController();
  let timedOut = false;
  const onAbort = () => controller.abort();
  if (signal) {
    if (signal.aborted) controller.abort();
    else signal.addEventListener('abort', onAbort, { once: true });
  }
  const timer = window.setTimeout(() => {
    timedOut = true;
    controller.abort();
  }, timeoutMs);
  try {
    const response = await fetch(url, {
      method: 'GET',
      headers: { Accept: 'application/json' },
      credentials: 'same-origin',
      cache: 'no-store',
      signal: controller.signal,
    });
    const data = await readResponseJson(response);
    if (!response.ok) {
      throw new EditorialEditError(
        response.status,
        data && typeof data.error === 'string' ? data.error : '',
      );
    }
    if (
      !data ||
      typeof data !== 'object' ||
      Array.isArray(data) ||
      typeof data.status !== 'string' ||
      !EDIT_STATUSES.has(data.status)
    ) {
      throw new EditorialEditError(502, 'invalid_edit_status');
    }
    return data.status;
  } catch (err) {
    if (timedOut) throw new EditorialEditError(0, 'edit_status_timeout');
    throw err;
  } finally {
    window.clearTimeout(timer);
    if (signal) signal.removeEventListener('abort', onAbort);
  }
}

function wait(ms, signal) {
  return new Promise((resolve) => {
    let timer = null;
    const finish = () => {
      if (timer !== null) window.clearTimeout(timer);
      if (signal) signal.removeEventListener('abort', finish);
      resolve();
    };
    if (signal?.aborted) {
      finish();
      return;
    }
    timer = window.setTimeout(finish, ms);
    if (signal) signal.addEventListener('abort', finish, { once: true });
  });
}

function isStaleEditError(err) {
  return (
    err instanceof EditorialEditError &&
    (err.status === 409 ||
      err.status === 412 ||
      err.code === 'stale_revision' ||
      err.code === 'invalid_if_match' ||
      err.code === 'state_unavailable')
  );
}

function ambiguousMessage(reason) {
  return `The edit outcome is ambiguous: ${reason} The worker may still have applied this edit. It will not be resent automatically. Re-open the private recap to check the latest draft and review before trying again. Your local text is still here.`;
}

function editErrorMessage(err) {
  if (!(err instanceof EditorialEditError)) {
    return 'Network error. Check your connection. Your local text is still here and the edit was not retried automatically.';
  }
  if (err.status === 401) return 'Your session has ended. Sign in again to continue.';
  if (err.status === 403) {
    return 'Access denied. You do not have permission to edit this private recap. Your local text is still here.';
  }
  if (err.status === 404) {
    return 'Private editing is not available for this session slot. Your local text is still here.';
  }
  if (err.status === 503 || err.code === 'edit_unavailable') {
    return 'The assigned worker is unavailable or did not claim the edit. The command was not retried automatically and your local text is still here.';
  }
  if (err.code === 'invalid_edit_response' || err.code === 'invalid_request') {
    return 'The private edit request was not accepted. Your local text is still here. Re-open the private recap to check the latest draft.';
  }
  if (err.status === 422 || err.status === 400) {
    return 'Check the edited draft and try again. Your local text is still here.';
  }
  return `The private edit request failed (${err.status}). Your local text is still here and the edit was not retried automatically.`;
}

export function EditorialEdit({
  base,
  csrf,
  campaignRevision,
  document: selectedDocument,
  onUnauthorized,
  onReopen,
}) {
  const textareaId = useId();
  const costId = useId();
  const [editing, setEditing] = useState(false);
  const [replacement, setReplacement] = useState('');
  const [busy, setBusy] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [outcome, setOutcome] = useState(null);
  const operationRef = useRef(null);
  const operationSeqRef = useRef(0);
  const mountedRef = useRef(true);
  const textareaRef = useRef(null);
  const editButtonRef = useRef(null);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    if (editing && textareaRef.current) textareaRef.current.focus();
  }, [editing]);

  useEffect(() => {
    function clearMemory() {
      operationSeqRef.current += 1;
      if (operationRef.current) {
        operationRef.current.abort();
        operationRef.current = null;
      }
      setEditing(false);
      setReplacement('');
      setBusy(false);
      setRefreshing(false);
      setOutcome(null);
    }
    function handlePageHide() {
      clearMemory();
    }
    function handleVisibilityChange() {
      if (document.hidden) clearMemory();
    }
    window.addEventListener('pagehide', handlePageHide);
    document.addEventListener('visibilitychange', handleVisibilityChange);
    return () => {
      window.removeEventListener('pagehide', handlePageHide);
      document.removeEventListener('visibilitychange', handleVisibilityChange);
      operationSeqRef.current += 1;
      if (operationRef.current) {
        operationRef.current.abort();
        operationRef.current = null;
      }
    };
  }, []);

  if (!base || !selectedDocument?.kind) return null;

  const replacementBytes = (() => {
    try {
      return new TextEncoder().encode(replacement).length;
    } catch {
      return replacement.length;
    }
  })();
  const tooLarge = replacementBytes > MAX_REPLACEMENT_BYTES;
  const needsReopen =
    REOPEN_TONES.has(outcome?.tone) || (outcome?.tone === 'accepted' && outcome.needsReopen);
  const saveDisabled =
    busy ||
    refreshing ||
    !replacement.trim() ||
    tooLarge ||
    needsReopen ||
    typeof campaignRevision !== 'number';

  function wipeLocalMemory() {
    operationSeqRef.current += 1;
    if (operationRef.current) {
      operationRef.current.abort();
      operationRef.current = null;
    }
    setEditing(false);
    setReplacement('');
    setBusy(false);
    setRefreshing(false);
    setOutcome(null);
  }

  function startEdit() {
    if (busy || !selectedDocument?.draft) return;
    setReplacement(selectedDocument.draft);
    setOutcome(null);
    setEditing(true);
  }

  function cancelEdit() {
    if (busy) return;
    wipeLocalMemory();
    window.requestAnimationFrame(() => editButtonRef.current?.focus());
  }

  async function pollStatus(statusUrl, seq, controller) {
    const startedAt = Date.now();
    let first = true;
    for (;;) {
      if (seq !== operationSeqRef.current || controller.signal.aborted) {
        return { kind: 'cancelled' };
      }
      if (!first) {
        await wait(POLL_MS, controller.signal);
        if (seq !== operationSeqRef.current || controller.signal.aborted) {
          return { kind: 'cancelled' };
        }
      }
      first = false;
      const remaining = MAX_WAIT_MS - (Date.now() - startedAt);
      if (remaining <= 0) {
        return {
          kind: 'ambiguous',
          message: ambiguousMessage(
            'the status check reached its maximum wait without a final result.',
          ),
        };
      }
      let status;
      try {
        status = await fetchEditStatus(statusUrl, {
          signal: controller.signal,
          timeoutMs: Math.min(REQUEST_TIMEOUT_MS, remaining),
        });
      } catch (err) {
        if (seq !== operationSeqRef.current || controller.signal.aborted) {
          return { kind: 'cancelled' };
        }
        if (err instanceof EditorialEditError && err.status === 401) {
          return { kind: 'unauthorized' };
        }
        if (isStaleEditError(err)) return { kind: 'stale' };
        if (err instanceof EditorialEditError && err.status === 404) {
          return {
            kind: 'ambiguous',
            message: ambiguousMessage('the edit status is missing.'),
          };
        }
        if (err instanceof EditorialEditError && err.code === 'edit_status_timeout') {
          return {
            kind: 'ambiguous',
            message: ambiguousMessage('checking the edit status timed out.'),
          };
        }
        if (err instanceof EditorialEditError && err.code === 'invalid_edit_status') {
          return {
            kind: 'ambiguous',
            message: ambiguousMessage('the edit status response was missing a valid status.'),
          };
        }
        if (err instanceof EditorialEditError && err.code === 'edit_unavailable') {
          return {
            kind: 'ambiguous',
            message: ambiguousMessage('the edit status is temporarily unavailable.'),
          };
        }
        if (!(err instanceof EditorialEditError)) {
          return {
            kind: 'ambiguous',
            message: ambiguousMessage('checking the edit status failed or timed out.'),
          };
        }
        return {
          kind: 'ambiguous',
          message: ambiguousMessage(`the edit status request failed (${err.status}).`),
        };
      }
      if (status === 'running' || status === 'claimed' || status === 'pending') continue;
      if (status === 'accepted') return { kind: 'accepted' };
      if (status === 'held') return { kind: 'held' };
      if (status === 'rejected') return { kind: 'rejected' };
      return { kind: 'uncertain' };
    }
  }

  async function saveAndReview(event) {
    event?.preventDefault();
    if (saveDisabled || !selectedDocument?.kind) return;
    if (!csrf) {
      setOutcome({
        tone: 'error',
        role: 'alert',
        message: 'Your session is missing a security token. Sign in again to continue.',
      });
      return;
    }
    const id = newEditId();
    if (!id) {
      setOutcome({
        tone: 'error',
        role: 'alert',
        message: 'This browser cannot generate a secure edit ID. No edit was sent.',
      });
      return;
    }
    if (operationRef.current) operationRef.current.abort();
    const controller = new AbortController();
    operationRef.current = controller;
    const seq = operationSeqRef.current + 1;
    operationSeqRef.current = seq;
    setBusy(true);
    setOutcome({
      tone: 'running',
      role: 'status',
      message:
        'Saving the edit for independent model review. The command is sent once and is not retried automatically.',
    });
    try {
      try {
        await postEdit(
          `${base}/edit`,
          {
            id,
            kind: selectedDocument.kind,
            revision: selectedDocument.revision,
            replacement,
          },
          {
            csrf,
            revision: campaignRevision,
            signal: controller.signal,
            timeoutMs: REQUEST_TIMEOUT_MS,
          },
        );
      } catch (err) {
        if (seq !== operationSeqRef.current || controller.signal.aborted) return;
        if (err instanceof EditorialEditError && err.status === 401) {
          wipeLocalMemory();
          if (typeof onUnauthorized === 'function') onUnauthorized();
          return;
        }
        if (isStaleEditError(err)) {
          setBusy(false);
          setOutcome({
            tone: 'stale',
            role: 'alert',
            message:
              'This campaign or private recap changed since it was loaded. Your local draft text is still here. Re-open the private recap to load the latest draft before saving again.',
          });
          return;
        }
        if (
          err instanceof EditorialEditError &&
          err.code === 'edit_timeout'
        ) {
          setBusy(false);
          setOutcome({
            tone: 'ambiguous',
            role: 'alert',
            message: ambiguousMessage('the edit request timed out.'),
          });
          return;
        }
        if (
          err instanceof EditorialEditError &&
          ((err.status >= 400 && err.status < 500) ||
            err.status === 503 ||
            err.code === 'edit_unavailable')
        ) {
          setBusy(false);
          setOutcome({
            tone: 'error',
            role: 'alert',
            message: editErrorMessage(err),
          });
          return;
        }
        setBusy(false);
        setOutcome({
          tone: 'ambiguous',
          role: 'alert',
          message: ambiguousMessage('the edit request failed before a confirmed response.'),
        });
        return;
      }
      if (seq !== operationSeqRef.current || controller.signal.aborted) return;
      setOutcome({
        tone: 'running',
        role: 'status',
        message:
          'The worker claimed the edit. Waiting for independent review and the edit status; it will not be resent automatically.',
      });
      const result = await pollStatus(
        `${base}/edit/${encodeURIComponent(id)}`,
        seq,
        controller,
      );
      if (result.kind === 'cancelled') return;
      if (result.kind === 'unauthorized') {
        wipeLocalMemory();
        if (typeof onUnauthorized === 'function') onUnauthorized();
        return;
      }
      if (result.kind === 'stale') {
        setBusy(false);
        setOutcome({
          tone: 'stale',
          role: 'alert',
          message:
            'This campaign or private recap changed while checking the edit. Your local draft text is still here. Re-open the private recap to load the latest draft before saving again.',
        });
        return;
      }
      if (result.kind === 'accepted') {
        setBusy(false);
        setEditing(false);
        setReplacement('');
        if (operationRef.current === controller) operationRef.current = null;
        setRefreshing(true);
        setOutcome({
          tone: 'running',
          role: 'status',
          message: 'Edit accepted. Refreshing the private recap preview…',
        });
        const refreshed =
          typeof onReopen === 'function' ? await onReopen(selectedDocument.kind) : null;
        if (!mountedRef.current || seq !== operationSeqRef.current) return;
        setRefreshing(false);
        if (refreshed) {
          setOutcome({
            tone: 'accepted',
            role: 'status',
            message: `Private draft updated and independently reviewed (revision ${refreshed.revision}). No publication occurred.`,
          });
        } else {
          setOutcome({
            tone: 'accepted',
            role: 'status',
            needsReopen: true,
            message:
              'Edit accepted for this private draft, but the refreshed preview could not be loaded. No publication occurred. Re-open the private recap to check the latest draft and review.',
          });
        }
        return;
      }
      if (result.kind === 'held') {
        setBusy(false);
        setOutcome({
          tone: 'held',
          role: 'alert',
          message:
            'Held: independent review could not save this edit as a safe private draft revision. The previous private revision was kept. No publication occurred. Your local text is still here. Re-open the private recap to check the latest draft before trying again.',
        });
        return;
      }
      if (result.kind === 'rejected') {
        setBusy(false);
        setOutcome({
          tone: 'rejected',
          role: 'alert',
          message:
            'Rejected: the edit was not applied to the private draft. No publication occurred. Your local text is still here. Re-open the private recap to check the latest draft before trying again.',
        });
        return;
      }
      if (result.kind === 'uncertain') {
        setBusy(false);
        setOutcome({
          tone: 'uncertain',
          role: 'alert',
          message: ambiguousMessage('the worker could not confirm the edit outcome.'),
        });
        return;
      }
      setBusy(false);
      setOutcome({
        tone: 'ambiguous',
        role: 'alert',
        message: result.message || ambiguousMessage('the edit outcome is unknown.'),
      });
    } finally {
      if (operationRef.current === controller) operationRef.current = null;
      if (mountedRef.current && seq === operationSeqRef.current) setBusy(false);
    }
  }

  async function reopenRecap() {
    if (busy || refreshing || typeof onReopen !== 'function') return;
    setRefreshing(true);
    const refreshed = await onReopen(selectedDocument.kind);
    if (!mountedRef.current) return;
    setRefreshing(false);
    if (!refreshed) return;
    if (outcome?.tone === 'accepted') {
      setOutcome({
        tone: 'accepted',
        role: 'status',
        message: `Private draft refreshed and independently reviewed (revision ${refreshed.revision}). No publication occurred.`,
      });
      return;
    }
    setReplacement(refreshed.draft);
    setOutcome(null);
    setEditing(true);
  }

  const replacementChanged = replacement !== (selectedDocument?.draft || '');

  return (
    <div
      className="editorial-edit"
      style={{ display: 'grid', gap: '0.6rem', minWidth: 0, overflowWrap: 'anywhere' }}
    >
      {!editing && (
        <button
          ref={editButtonRef}
          type="button"
          onClick={startEdit}
          disabled={busy || refreshing}
        >
          Edit draft
        </button>
      )}
      {editing && (
        <form
          onSubmit={saveAndReview}
          style={{ display: 'grid', gap: '0.6rem', minWidth: 0, margin: 0 }}
        >
          <div className="field" style={{ minWidth: 0 }}>
            <label htmlFor={textareaId}>Draft text</label>
            <textarea
              id={textareaId}
              ref={textareaRef}
              value={replacement}
              onChange={(event) => setReplacement(event.target.value)}
              readOnly={busy}
              rows={12}
              aria-describedby={costId}
              style={{ minHeight: '12rem', maxWidth: '100%' }}
            />
          </div>
          <p id={costId} className="hint" style={{ margin: 0 }}>
            Saving sends the edited draft to the configured model provider for independent review.
            Model cost and quota may be used. The edit command is sent once and is not retried
            automatically. No publication occurs.
          </p>
          {tooLarge && (
            <p role="alert" className="error">
              Draft text exceeds the 48 KiB private preview limit. Shorten it before saving. No edit
              was sent.
            </p>
          )}
          <div style={{ display: 'flex', flexWrap: 'wrap', gap: '0.6rem', minWidth: 0 }}>
            <button type="submit" disabled={saveDisabled}>
              {busy ? 'Saving and reviewing…' : 'Save and review'}
            </button>
            <button type="button" onClick={cancelEdit} disabled={busy}>
              Cancel edit
            </button>
          </div>
          {!replacementChanged && (
            <p className="hint" style={{ margin: 0 }}>
              Change the draft text before saving if you want a new private revision.
            </p>
          )}
        </form>
      )}
      {outcome && (
        <p
          role={outcome.role === 'alert' ? 'alert' : 'status'}
          className={outcome.role === 'alert' ? 'error' : 'status'}
          style={{ margin: 0, overflowWrap: 'anywhere' }}
        >
          {outcome.message}
        </p>
      )}
      {needsReopen && typeof onReopen === 'function' && (
        <button type="button" onClick={reopenRecap} disabled={busy || refreshing}>
          {refreshing ? 'Re-opening private recap…' : 'Re-open private recap'}
        </button>
      )}
    </div>
  );
}

export default EditorialEdit;
