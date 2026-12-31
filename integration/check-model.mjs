// SPDX-License-Identifier: GPL-3.0-or-later
import { spawn, spawnSync } from 'node:child_process';
import { once } from 'node:events';
import { deepStrictEqual } from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium } from '../web/node_modules/playwright-core/index.mjs';

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const sha256 = (data) => crypto.createHash('sha256').update(data).digest('hex');
const deepEqual = (actual, expected, message) => { try { deepStrictEqual(actual, expected); } catch { throw new Error(message); } };
const assert = (ok, message) => { if (!ok) throw new Error(message); };
const pass = (label) => console.log(`ok: ${label}`);
const reviewDir = process.env.LEDGER_TEST_REVIEW_DIR;
const screenshot = async (target, name) => {
  if (!reviewDir) return;
  fs.mkdirSync(reviewDir, { recursive: true });
  await target.screenshot({ path: path.join(reviewDir, name), fullPage: true });
};
const fatal = (message) => Object.assign(new Error(message), { fatal: true });
const tc = JSON.parse(fs.readFileSync(process.env.LEDGER_TEST_CASE, 'utf8'));
const db = tc.database || {};
const cfg = {
  db: { ...db, host: process.env.LEDGER_TEST_DB_HOST || db.host, port: Number(process.env.LEDGER_TEST_DB_PORT || db.port || 5432), name: process.env.LEDGER_TEST_DB_NAME || db.name, user: process.env.LEDGER_TEST_DB_USER || db.user },
  sandbox: process.env.LEDGER_SANDBOX || tc.source.sandbox, label: process.env.LEDGER_FOLDER_LABEL || tc.source.label, folderId: process.env.LEDGER_WORKER_FOLDER_ID || tc.source.folderId,
  serverBin: process.env.LEDGER_TEST_SERVER_BIN || tc.binaries.server, workerBin: process.env.LEDGER_TEST_WORKER_BIN || tc.binaries.worker, origin: process.env.LEDGER_ORIGIN || tc.origins.server, provider: process.env.LEDGER_PROVIDER_ORIGIN || tc.origins.provider,
};
const q = (v) => `'${String(v).replaceAll("'", "''")}'`;
const here = path.dirname(fileURLToPath(import.meta.url)), kids = new Set();
let browser, server, worker;
function launch(cmd, args, env = process.env) {
  const child = spawn(cmd, args, { env, detached: true, stdio: ['ignore', 'pipe', 'pipe'] }); let log = '';
  child.stdout.on('data', (d) => (log += d)); child.stderr.on('data', (d) => (log += d)); child.getLog = () => log; kids.add(child); return child;
}
async function stop(child) {
  if (!child?.pid || child.exitCode !== null || child.signalCode !== null) return;
  const signal = (s) => { try { process.kill(-child.pid, s); } catch { child.kill(s); } };
  signal('SIGTERM'); await Promise.race([once(child, 'exit').catch(() => {}), sleep(5000)]); if (child.exitCode === null && child.signalCode === null) signal('SIGKILL');
}
async function waitUntil(fn, timeout, interval, message) {
  const end = Date.now() + timeout; let last;
  while (Date.now() < end) {
    try { const value = await fn(); if (value) return value; } catch (err) { if (err.fatal) throw err; last = err; }
    await sleep(interval);
  }
  throw new Error(`${message}${last ? ` (${last.message})` : ''}`);
}
async function waitHealthy(url, child, message) {
  await waitUntil(async () => { if (child?.exitCode !== null) throw fatal(`${message}: ${child.getLog()}`); try { return (await fetch(url)).ok; } catch { return false; } }, 15000, 100, message);
}
async function startServer() {
  const child = launch(cfg.serverBin, ['serve']); await waitHealthy(`${cfg.origin}/health`, child, 'server health'); return child;
}
async function api(ctx, pathname, options = {}) {
  const { body, ...rest } = options;
  const res = await ctx.request.fetch(`${cfg.origin}${pathname}`, {
    failOnStatusCode: false, maxRedirects: 0, ...rest,
    ...(body === undefined ? {} : { data: body }),
  });
  return { status: res.status(), body: await res.json().catch(() => null) };
}
function psql(sql) {
  const r = spawnSync('psql', ['-X', '-q', '-w', '-A', '-t', '-v', 'ON_ERROR_STOP=1', '-h', cfg.db.host, '-p', String(cfg.db.port), '-U', cfg.db.user, '-d', cfg.db.name, '-c', sql], { encoding: 'utf8' });
  assert(r.status === 0, `psql failed: ${r.stderr.trim()}`); return r.stdout.trim();
}
function findChrome() {
  const paths = [process.env.CHROME_BIN, process.env.CHROMIUM_BIN, process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH, chromium.executablePath(), '/usr/bin/chromium', '/usr/bin/chromium-browser', '/usr/bin/google-chrome'].filter(Boolean);
  const found = paths.find((p) => { try { fs.accessSync(p, fs.constants.X_OK); return true; } catch { return false; } });
  assert(found, 'no Chromium executable found; set CHROME_BIN'); return found;
}
const modelPort = Number(new URL(cfg.provider).port) + 1;
const endpoint = `http://127.0.0.1:${modelPort}/v1/chat/completions`;
function modelToml(endpoint) {
  return ['timeout_seconds = 120', 'max_response_bytes = 1048576', 'max_rewrites = 2', 'whole_input_bytes = 400000', '', '[models.writing]', `connection = "${endpoint}"`, 'model = "sol"', 'reasoning_effort = "high"', 'max_tokens = 16000', '', '[models.analysis_review]', `connection = "${endpoint}"`, 'model = "astra"', 'reasoning_effort = "high"', 'max_tokens = 16000', '', '[verifier]', '', '[creative_drafting]', ''].join('\n');
}
function seedCampaign(campaignId, slotId, name, status = 'active') {
  psql(`insert into account (id, name) values ('910000000000000001', 'Fixture GM') on conflict do nothing;
    insert into worker_folder (worker_id, id, label) values ('fixture-worker', ${q(cfg.folderId)}, ${q(cfg.label)}) on conflict (worker_id, id) do update set label = excluded.label;
    insert into campaign (id, owner_id, name, revision, worker_id, folder_id, gm_id, status, settings) values (${q(campaignId)}, 'fixture-operator', ${q(name)}, 1, 'fixture-worker', ${q(cfg.folderId)}, '910000000000000001', ${q(status)}, '{"mode":"full","guildId":"910000000000000008","recordingChannelId":"910000000000000009","timezone":"UTC"}'::jsonb);
    insert into cast_member (campaign_id, id, character, discord_id, is_gm) values (${q(campaignId)}, 'gm', 'Niko Vane', '910000000000000001', true), (${q(campaignId)}, 'player', 'Mara Quill', '910000000000000002', false);
    insert into slot (campaign_id, id, number, date, start_at, duration_minutes, m1_manual, timezone) values (${q(campaignId)}, ${q(slotId)}, 1, '2026-01-02', '2026-01-02T19:00:00Z', 30, true, 'UTC');`);
}
async function startModelProvider(providerLog, delay = '33', extraEnv = {}) {
  fs.rmSync(providerLog, { force: true });
  const env = { ...process.env };
  delete env.MODEL_TEST_RELEASE_FILE;
  const provider = launch('python3', [path.join(here, 'model-provider.py'), String(modelPort), providerLog], { ...env, MODEL_TEST_DELAY: delay, ...extraEnv });
  await waitHealthy(`http://127.0.0.1:${modelPort}/health`, provider, 'model provider health');
  return provider;
}
async function loginOperator() {
  browser = await chromium.launch({ headless: true, executablePath: findChrome(), args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  const ctx = await browser.newContext(), page = await ctx.newPage();
  await page.goto(`${cfg.origin}/auth/login`, { waitUntil: 'domcontentloaded' });
  await page.getByRole('button', { name: 'Continue as operator' }).click(); await page.waitForURL(`${cfg.origin}/`, { timeout: 10000 });
  return { ctx, page };
}
async function loginPlayer() {
  const ctx = await browser.newContext(), page = await ctx.newPage();
  await page.goto(`${cfg.origin}/auth/login?mode=player`, { waitUntil: 'domcontentloaded' });
  await page.getByRole('button', { name: 'Continue as operator' }).click(); await page.waitForURL(`${cfg.origin}/`, { timeout: 10000 });
  await page.close(); return ctx;
}
async function loginOutsider() {
  const ctx = await browser.newContext(), page = await ctx.newPage();
  await page.goto(`${cfg.origin}/auth/login`, { waitUntil: 'domcontentloaded' });
  await page.getByRole('button', { name: 'Continue as outsider' }).click(); await page.waitForURL(`${cfg.origin}/`, { timeout: 10000 });
  await page.close(); return ctx;
}
async function openCampaign(page, campaignId, name) {
  await page.goto(`${cfg.origin}/?campaign=${encodeURIComponent(campaignId)}`, { waitUntil: 'domcontentloaded' });
  await page.getByRole('link', { name }).click(); await page.waitForURL(`${cfg.origin}/campaigns/${campaignId}`, { timeout: 10000 });
  await page.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
}
function snapshotTree(root) {
  const entries = [];
  const record = (full, rel) => {
    const st = fs.lstatSync(full, { bigint: true });
    const entry = { path: rel, mode: Number(st.mode), ino: st.ino.toString(), size: st.size.toString() };
    if (st.isDirectory()) {
      entry.type = 'dir';
      entries.push(entry);
      for (const name of fs.readdirSync(full).sort()) record(path.join(full, name), rel === '.' ? name : `${rel}/${name}`);
    } else if (st.isFile()) {
      entry.type = 'file'; entry.sha256 = sha256(fs.readFileSync(full));
      entries.push(entry);
    } else {
      throw new Error(`managed snapshot contains non-regular entry ${rel}`);
    }
  };
  record(root, '.');
  return entries;
}
function localModelFailure(runId) {
  if (!/^[0-9a-f]{64}$/.test(runId || '')) return ' [local result unavailable]';
  let saved;
  try {
    saved = JSON.parse(fs.readFileSync(path.join(cfg.sandbox, 'model-state', runId, 'result.json'), 'utf8'));
  } catch {
    return ' [local result unavailable]';
  }
  const safe = (value, pattern, limit) => typeof value === 'string' && value.length <= limit && pattern.test(value) ? value : null;
  const status = safe(saved.status, /^[a-z][a-z0-9_]{0,31}$/, 32) || 'redacted';
  const reason = safe(saved.reason, /^[A-Za-z][A-Za-z0-9 ,;._-]{0,95}$/, 96) || 'redacted';
  const stages = [];
  if (Array.isArray(saved.events)) {
    for (const event of saved.events.slice(-100).reverse()) {
      const stage = safe(event?.stage, /^[a-z][a-z0-9 _-]{0,39}$/, 40);
      if (stage && !stages.includes(stage)) stages.unshift(stage);
      if (stages.length === 10) break;
    }
  }
  return ` [local result status=${status} reason=${reason} stages=${stages.join(',') || 'none'}]`;
}
async function modelMain() {
  const campaignId = 'model-campaign', slotId = 'model-slot';
  const eq = `/api/campaigns/${campaignId}/slots/${slotId}/editorial`, previewUrl = `${cfg.origin}${eq}/preview`;
  const modelDir = path.join(cfg.sandbox, 'model'), vaultDir = path.join(modelDir, 'vault');
  const campaignDir = path.join(vaultDir, 'RPG', 'Campaigns', cfg.label);
  for (const dir of [modelDir, vaultDir, path.join(vaultDir, 'RPG'), path.join(vaultDir, 'RPG', 'Campaigns'), campaignDir]) {
    fs.mkdirSync(dir, { recursive: true }); fs.chmodSync(dir, 0o700);
  }
  fs.writeFileSync(path.join(campaignDir, 'Glossary.md'), '# Glossary\n\nSynthetic lantern.\n', { mode: 0o400 });
  const zipRel = 'model/session.zip', zipAbs = path.join(cfg.sandbox, zipRel);
  const made = spawnSync('python3', [path.join(here, 'model-fixture.py'), zipAbs], { encoding: 'utf8' });
  assert(made.status === 0, `model-fixture.py failed: ${made.stderr}`);
  const modelsRel = 'model/models.toml';
  fs.writeFileSync(path.join(cfg.sandbox, modelsRel), modelToml(endpoint), { mode: 0o600 });
  fs.writeFileSync(path.join(cfg.sandbox, 'editorial-model.json'), JSON.stringify({ campaignId, slotId, folder: cfg.label, archivePath: zipRel, archiveSha256: sha256(fs.readFileSync(zipAbs)), vaultDir: 'model/vault', modelsPath: modelsRel, mapping: { GM: '910000000000000001', Player: '910000000000000002' } }), { mode: 0o600 });
  const providerLog = path.join(cfg.sandbox, 'model-provider.log');
  await startModelProvider(providerLog);
  seedCampaign(campaignId, slotId, 'Model Lanterns');
  server = await startServer();
  const { ctx, page } = await loginOperator();
  await openCampaign(page, campaignId, 'Model Lanterns');
  const ed = page.locator('.editorial'); await ed.locator('.editorial-status').getByText('Not queued', { exact: true }).waitFor({ timeout: 10000 });
  const csrf = (await api(ctx, '/api/me')).body?.csrf;
  const absentMode = await api(ctx, eq, { method: 'POST', headers: { Origin: cfg.origin, 'X-CSRF-Token': csrf, 'If-Match': '"1"' } });
  assert(absentMode.status === 422 && absentMode.body?.error === 'invalid_request', `missing mode queue status=${absentMode.status} body=${JSON.stringify(absentMode.body)}`);
  pass('model queue rejected absent explicit mode');
  const [queueResp] = await Promise.all([page.waitForResponse((r) => r.url() === `${cfg.origin}${eq}` && r.request().method() === 'POST'), ed.getByRole('button', { name: 'Queue private recap' }).click()]);
  assert(queueResp.status() === 201, `queue status=${queueResp.status()}`);
  const queued = await queueResp.json(); assert(queued.status === 'queued' && queued.mode === 'model' && /^[0-9a-f]{64}$/.test(queued.id || ''), `queue=${JSON.stringify(queued)}`);
  const runId = queued.id; await ed.locator('.editorial-status').getByText('Queued', { exact: true }).waitFor({ timeout: 10000 });
  pass('browser queued private recap offline with model mode');
  await stop(server); server = await startServer();
  const kept = await api(ctx, eq); assert(kept.status === 200 && kept.body?.status === 'queued' && kept.body?.id === runId, `queued lost on restart: ${JSON.stringify(kept.body)}`);
  const workerEnv = { ...process.env, LEDGER_EDITORIAL_MODEL_ENDPOINT: endpoint, LEDGER_EDITORIAL_CREDENTIAL_ENV: 'LEDGER_TEST_MODEL_KEY', LEDGER_TEST_MODEL_KEY: 'synthetic-loopback-secret' };
  const startWorker = () => launch(cfg.workerBin, [], workerEnv), started = Date.now(); worker = startWorker();
  try {
    await waitUntil(async () => {
      if (worker.exitCode !== null) throw fatal(`worker exited: ${worker.getLog()}`);
      const r = await api(ctx, eq); if (r.body?.status === 'held') throw fatal(`held: ${r.body.reason}${localModelFailure(runId)}`);
      return r.status === 200 && r.body?.id === runId && r.body?.status === 'ready';
    }, 75000, 250, 'model recap did not become ready');
  } catch (err) {
    if (!err?.fatal) err.message += localModelFailure(runId);
    throw err;
  }
  const elapsed = Date.now() - started; assert(elapsed >= 30000, `ready before 30s lease renewal (${elapsed}ms)`);
  const calls = fs.readFileSync(providerLog, 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse), analysts = calls.filter((c) => c.version.startsWith('whole-analysis'));
  assert(analysts.length === 1 && analysts[0].model === 'astra' && analysts[0].effort === 'high', `analyst log=${JSON.stringify(analysts)}`);
  assert(calls.some((c) => c.model === 'sol' && c.effort === 'high') && calls.every((c) => ['astra', 'sol'].includes(c.model)), 'model log routes mismatch');
  pass(`server restart kept queue; ready after ${elapsed}ms with lease renewal and real engine calls`);
  await page.reload({ waitUntil: 'domcontentloaded' }); await page.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
  await ed.locator('.editorial-status').getByText('Ready', { exact: true }).waitFor({ timeout: 10000 });
  assert((await ed.locator('.editorial-preview').count()) === 0, 'preview visible before Show');
  const show = async () => {
    const [r] = await Promise.all([page.waitForResponse((x) => x.url() === previewUrl && x.request().method() === 'GET'), ed.getByRole('button', { name: 'Show private recap' }).click()]);
    assert(r.status() === 200, `preview status=${r.status()}`); assert((r.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'preview missing no-store'); return { r, text: await r.text() };
  };
  const first = await show(); await ed.getByRole('heading', { name: 'Private recap draft' }).waitFor({ timeout: 10000 });
  const edition = JSON.parse(first.text), kinds = ['full', 'dramatic', 'snarky', 'limerick', 'campaign so far', 'teaser'];
  assert(edition.documents?.length === 6 && kinds.every((k) => edition.documents.some((d) => d.kind === k)), 'preview did not have six documents');
  assert(!Object.prototype.hasOwnProperty.call(edition, 'evidence'), 'unmanaged model preview JSON included evidence');
  assert(!first.text.includes('"evidence"'), 'unmanaged model preview raw JSON included evidence');
  assert((await ed.locator('details.editorial-evidence').count()) === 0, 'unmanaged model preview showed Verified evidence');
  assert((await ed.locator('#editorial-draft-variant option').count()) === 6, 'variant selector did not list six documents');
  const pick = async (kind) => {
    const i = edition.documents.findIndex((d) => d.kind === kind);
    assert(i >= 0, `missing preview document ${kind}`);
    await page.selectOption('#editorial-draft-variant', String(i));
    await page.waitForFunction((text) => document.querySelector('.editorial-draft')?.textContent === text, edition.documents[i].draft);
    assert((await ed.locator('.editorial-draft').textContent()) === edition.documents[i].draft, `${kind} rendered draft mismatch`);
    return i;
  };
  for (const k of ['dramatic', 'snarky', 'limerick']) await pick(k);
  const label = ed.locator('label[for="editorial-draft-variant"]'), select = ed.locator('#editorial-draft-variant');
  for (const width of [320, 390, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth), `viewport ${width} horizontal overflow`);
    assert(await label.isVisible() && await select.isVisible(), `viewport ${width} label/select hidden`);
    const hide = ed.getByRole('button', { name: 'Hide private recap' });
    const download = ed.getByRole('button', { name: 'Download PDF' });
    await hide.focus();
    await page.keyboard.press('Shift+Tab');
    assert(await download.evaluate((el) => el === document.activeElement && el.matches(':focus-visible')), `viewport ${width} Download PDF lacked keyboard focus`);
    await page.keyboard.press('Shift+Tab');
    assert(await select.evaluate((el) => el === document.activeElement && el.matches(':focus-visible')), `viewport ${width} select lacked keyboard focus`);
  }
  await pick('full');
  assert(await ed.getByRole('button', { name: 'Download PDF' }).isVisible(), 'Download PDF control missing for accepted selected recap');
  await pick('teaser');
  assert((await ed.getByRole('button', { name: 'Download PDF' }).count()) === 0, 'Download PDF control shown for teaser');
  await pick('full');
  const anon = await browser.newContext();
  try {
    const r = await anon.request.get(previewUrl, { failOnStatusCode: false }), body = await r.text();
    assert(r.status() === 401, `anonymous preview status=${r.status()}`);
    assert((r.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'anonymous preview missing no-store');
    assert(!edition.documents.some((d) => body.includes(d.draft)), 'anonymous preview leaked draft text');
    const pdf = await anon.request.get(`${cfg.origin}${eq}/pdf?kind=full`, { failOnStatusCode: false }), pdfText = await pdf.text();
    assert(pdf.status() === 401, `anonymous PDF status=${pdf.status()}`);
    assert((pdf.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'anonymous PDF missing no-store');
    assert(!pdfText.includes('%PDF-') && !edition.documents.some((d) => pdfText.includes(d.draft)), 'anonymous PDF leaked bytes');
  } finally { await anon.close(); }
  const pdfResp = await ctx.request.get(`${cfg.origin}${eq}/pdf?kind=${encodeURIComponent('full')}`, { failOnStatusCode: false });
  const pdfBytes = await pdfResp.body(), pdfDisposition = pdfResp.headers()['content-disposition'] || '';
  assert(pdfResp.status() === 200, `PDF status=${pdfResp.status()}`);
  assert((pdfResp.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'PDF missing no-store');
  assert((pdfResp.headers()['content-type'] || '') === 'application/pdf', `PDF content-type=${pdfResp.headers()['content-type']}`);
  assert(/^attachment;/.test(pdfDisposition) && /\.pdf/.test(pdfDisposition) && !/[\r\n]/.test(pdfDisposition), `PDF disposition=${pdfDisposition}`);
  assert(pdfBytes.subarray(0, 5).toString() === '%PDF-', 'PDF body missing header');
  if (reviewDir) {
    fs.mkdirSync(reviewDir, { recursive: true });
    fs.writeFileSync(path.join(reviewDir, 'model-accepted-recap.pdf'), pdfBytes);
  }
  const teaserPdf = await ctx.request.get(`${cfg.origin}${eq}/pdf?kind=teaser`, { failOnStatusCode: false });
  const teaserPdfText = await teaserPdf.text();
  assert(teaserPdf.status() === 422 && teaserPdfText.includes('invalid_request'), `teaser PDF status=${teaserPdf.status()} body=${teaserPdfText}`);
  assert((teaserPdf.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'teaser PDF missing no-store');
  assert(!teaserPdfText.includes('%PDF-') && !edition.documents.some((d) => teaserPdfText.includes(d.draft)), 'teaser PDF leaked bytes');
  const [pdfDownload, pdfDownloadResp] = await Promise.all([
    page.waitForEvent('download'),
    page.waitForResponse((r) => r.url() === `${cfg.origin}${eq}/pdf?kind=full` && r.request().method() === 'GET'),
    ed.getByRole('button', { name: 'Download PDF' }).click(),
  ]);
  assert(pdfDownloadResp.status() === 200, `UI PDF status=${pdfDownloadResp.status()}`);
  assert(/\.pdf$/.test(pdfDownload.suggestedFilename()), `UI PDF filename=${pdfDownload.suggestedFilename()}`);
  // Revoked-session preview auth is covered by the existing M3 check.
  pass('browser rendered selected drafts by option value; 320/390/1440 fit with keyboard focus; anonymous preview/PDF 401 no-store no text; accepted PDF no-store safe filename, teaser denied');
  const saved = JSON.parse(fs.readFileSync(path.join(cfg.sandbox, 'model-state', runId, 'result.json'), 'utf8'));
  assert(Array.isArray(saved.evidence) && saved.evidence.some((entry) => entry.facts?.length === 2), 'engine result evidence fixture missing');
  assert(saved.documents.length === 6 && saved.documents.every((d) => edition.documents.some((p) => p.kind === d.kind && p.draft === d.text)), 'result.json readback mismatch');
  pass('clicked Show returned no-store six-document edition matching engine result');
  await stop(worker); const callCount = calls.length, afterRestartCalls = () => fs.readFileSync(providerLog, 'utf8').trim().split('\n').filter(Boolean).length;
  worker = startWorker(); await sleep(300); assert(worker.exitCode === null, `restarted worker exited: ${worker.getLog()}`);
  await ed.getByRole('button', { name: 'Hide private recap' }).click(); const second = await show();
  await ed.getByRole('heading', { name: 'Private recap draft' }).waitFor({ timeout: 10000 });
  assert(second.text === first.text, 'restarted worker preview changed'); assert(afterRestartCalls() === callCount, 'restarted worker replayed model calls');
  const row = psql(`select count(*) || '|' || status || '|' || attempt from editorial_run where id = ${q(runId)} group by status, attempt`); assert(row === '1|ready|1', `DB readback mismatch: ${row}`);
  const privateMarkers = '(synthetic-loopback-secret|The lantern burned blue|The lantern burns blue|Beyond the Iron Door)';
  psql(`do $scan$
    declare r record; hits bigint;
    begin
      for r in select table_schema, table_name from information_schema.tables where table_schema = 'public' and table_type = 'BASE TABLE' loop
        execute format('select count(*) from %I.%I t where row_to_json(t)::text ~* %L', r.table_schema, r.table_name, ${q(privateMarkers)}) into hits;
        if hits > 0 then raise exception 'private state in %', r.table_name; end if;
      end loop;
    end $scan$;`);
  pass('restarted worker read back identical preview without model replay; DB run ready attempt 1; no private state in PostgreSQL');
  await stop(worker);
  psql(`update editorial_run set status = 'running', deadline = clock_timestamp() + interval '30 seconds', reason = null where id = ${q(runId)}`);
  const workerAuth = { Authorization: `Bearer ${process.env.LEDGER_WORKER_TOKEN}`, 'X-Ledger-Environment': process.env.LEDGER_ENV || tc.source.environment };
  const renew = async (attempt) => {
    const r = await fetch(`${cfg.origin}/api/worker/v1/editorial/${runId}/renew`, { method: 'POST', headers: { ...workerAuth, 'Content-Type': 'application/json' }, body: JSON.stringify({ attempt }) });
    return { status: r.status, body: await r.json().catch(() => null) };
  };
  const wrongAttempt = await renew(2);
  assert(wrongAttempt.status === 409 && wrongAttempt.body?.error === 'stale_generation', `wrong attempt renew status=${wrongAttempt.status} body=${JSON.stringify(wrongAttempt.body)}`);
  psql(`update editorial_run set deadline = clock_timestamp() - interval '1 second' where id = ${q(runId)}`);
  const expiredLease = await renew(1);
  assert(expiredLease.status === 409 && expiredLease.body?.error === 'stale_generation', `expired lease renew status=${expiredLease.status} body=${JSON.stringify(expiredLease.body)}`);
  const heldRow = psql(`select status || '|' || attempt || '|' || reason || '|' || (deadline is null) from editorial_run where id = ${q(runId)}`);
  assert(heldRow === 'held|1|uncertain|true', `expired lease row=${heldRow}`);
  pass('renew denied wrong attempt and expired lease; expired run held uncertain');
}
async function managedMain() {
  const campaignId = 'managed-campaign', slotId = 'managed-slot';
  const slotTwo = 'managed-slot-two', slotThree = 'managed-slot-three', slotStop = 'managed-slot-stop';
  const eq = `/api/campaigns/${campaignId}/slots/${slotId}/editorial`;
  const rec = `${eq}/recordings`, previewUrl = `${cfg.origin}${eq}/preview`;
  const managedDir = path.join(cfg.sandbox, 'managed');
  const vaultDir = path.join(managedDir, 'vault'), inboxDir = path.join(managedDir, 'inbox');
  const fixtureDir = path.join(managedDir, 'fixture');
  const campaignDir = path.join(vaultDir, 'RPG', 'Campaigns', cfg.label);
  for (const dir of [
    managedDir, vaultDir, path.join(vaultDir, 'RPG'), path.join(vaultDir, 'RPG', 'Campaigns'),
    campaignDir, inboxDir, fixtureDir,
  ]) {
    fs.mkdirSync(dir, { recursive: true }); fs.chmodSync(dir, 0o700);
  }
  fs.writeFileSync(path.join(campaignDir, 'Glossary.md'), '# Glossary\n\nSynthetic lantern.\n', { mode: 0o400 });
  const modelsRel = 'managed/models.toml';
  fs.writeFileSync(path.join(cfg.sandbox, modelsRel), modelToml(endpoint), { mode: 0o600 });
  const zipAbs = path.join(fixtureDir, 'session.zip');
  const made = spawnSync('python3', [path.join(here, 'model-fixture.py'), zipAbs], { encoding: 'utf8' });
  assert(made.status === 0, `model-fixture.py failed: ${made.stderr}`);
  const fixtureDigest = sha256(fs.readFileSync(zipAbs));
  const fixtureIdentity = sha256('rec-model-lantern-check');
  const rewriteFixture = (name, id = 'rec-model-lantern-check', start = '2026-01-02T19:00:00Z', captions = '') => {
    const script = 'import copy, sys, zipfile\nsrc, dst, rec_id, start = sys.argv[1:5]\ncaptions = sys.argv[5] if len(sys.argv) > 5 else ""\nwith zipfile.ZipFile(src) as reader, zipfile.ZipFile(dst, "w", compression=zipfile.ZIP_STORED) as writer:\n    for orig in reader.infolist():\n        data = reader.read(orig.filename)\n        if orig.filename == "session/info.txt":\n            text = data.decode("utf-8")\n            text = text.replace("Recording ID: rec-model-lantern-check", "Recording ID: " + rec_id)\n            text = text.replace("Start Time: 2026-01-02T19:00:00Z", "Start Time: " + start)\n            if f"Recording ID: {rec_id}" not in text or f"Start Time: {start}" not in text: raise SystemExit("fixture metadata missing")\n            data = text.encode("utf-8")\n        elif orig.filename == "session/captions.srt" and captions:\n            data = captions.encode("utf-8")\n        info = copy.copy(orig)\n        info.compress_type = zipfile.ZIP_STORED\n        writer.writestr(info, data)\n';
    const dst = path.join(fixtureDir, name);
    const result = spawnSync('python3', ['-c', script, zipAbs, dst, id, start, captions], { encoding: 'utf8' });
    assert(result.status === 0, `${name} fixture rewrite failed: ${result.stderr}`);
    return dst;
  };
  const snap = () => ({ vault: snapshotTree(vaultDir), inbox: snapshotTree(inboxDir) });
  const repackAbs = rewriteFixture('repacked.zip');
  const repackedDigest = sha256(fs.readFileSync(repackAbs));
  assert(repackedDigest !== fixtureDigest, 'repacked fixture did not change digest');
  const stopZipAbs = rewriteFixture('stop.zip', 'rec-model-lantern-stop', '2026-01-05T19:00:00Z');
  const stopZipBytes = fs.readFileSync(stopZipAbs), stopDigest = sha256(stopZipBytes), stopIdentity = sha256('rec-model-lantern-stop');
  assert(stopDigest !== fixtureDigest && stopDigest !== repackedDigest && stopIdentity !== fixtureIdentity, 'stop fixture was not distinct');
  const otherZipAbs = rewriteFixture('other.zip', 'rec-model-lantern-other');
  const otherZipBytes = fs.readFileSync(otherZipAbs), otherDigest = sha256(otherZipBytes), otherIdentity = sha256('rec-model-lantern-other');
  assert(otherDigest !== fixtureDigest && otherDigest !== repackedDigest && otherDigest !== stopDigest &&
    otherIdentity !== fixtureIdentity && otherIdentity !== stopIdentity, 'other fixture was not distinct');
  fs.writeFileSync(path.join(cfg.sandbox, 'editorial-managed.json'), JSON.stringify({
    vaultDir: 'managed/vault',
    modelsPath: modelsRel,
    campaigns: [{ campaignId, folder: cfg.label, inboxDir: 'managed/inbox' }],
  }), { mode: 0o600 });
  const providerLog = path.join(cfg.sandbox, 'managed-model-provider.log');
  let provider = await startModelProvider(providerLog);
  const providerCallCount = () => {
    try {
      return fs.readFileSync(providerLog, 'utf8').trim().split('\n').filter(Boolean).length;
    } catch {
      return 0;
    }
  };
  const providerCalls = () => {
    const count = providerCallCount();
    return count ? fs.readFileSync(providerLog, 'utf8').trim().split('\n').filter(Boolean).map((line) => JSON.parse(line)) : [];
  };
  seedCampaign(campaignId, slotId, 'Managed Lanterns');
  psql(`insert into slot (campaign_id, id, number, date, start_at, duration_minutes, m1_manual, timezone) values
    (${q(campaignId)}, ${q(slotTwo)}, 2, '2026-01-03', '2026-01-03T19:00:00Z', 30, false, 'UTC'),
    (${q(campaignId)}, ${q(slotThree)}, 3, '2026-01-04', '2026-01-04T19:00:00Z', 30, false, 'UTC'),
    (${q(campaignId)}, ${q(slotStop)}, 4, '2026-01-05', '2026-01-05T19:00:00Z', 30, false, 'UTC');`);
  server = await startServer();
  const { ctx, page } = await loginOperator();
  const csrf = (await api(ctx, '/api/me')).body?.csrf;
  assert(csrf, 'missing operator CSRF');
  const basePost = { Origin: cfg.origin, 'X-CSRF-Token': csrf, 'If-Match': '"1"' };
  const workerEnv = {
    ...process.env,
    LEDGER_MODEL_EDITORIAL: '1', LEDGER_MANAGED_EDITORIAL: '1',
    LEDGER_EDITORIAL_MODEL_ENDPOINT: endpoint,
    LEDGER_EDITORIAL_CREDENTIAL_ENV: 'LEDGER_TEST_MODEL_KEY',
    LEDGER_TEST_MODEL_KEY: 'synthetic-loopback-secret',
    LEDGER_EDITORIAL_MODEL_SETTINGS: '',
  };
  const startWorker = (extraEnv = {}) => launch(cfg.workerBin, [], { ...workerEnv, ...extraEnv });
  const openSlot = async (target, number) => {
    const row = target.locator('.schedule-row').filter({ has: target.locator('.schedule-row-title', { hasText: new RegExp(`^Session ${number}\\b`) }) });
    await row.getByRole('button', { name: 'Private recap' }).click();
    const panel = row.locator('.editorial');
    await panel.getByRole('heading', { name: 'Private editorial' }).waitFor({ timeout: 10000 });
    return panel;
  };
  if (process.env.LEDGER_CHECK_MULTIPART === '1') {
    // Opt-in fast lane: skip unrelated managed tests and run the shared multipart block below.
    worker = startWorker();
  } else {
  await openCampaign(page, campaignId, 'Managed Lanterns');
  const ed = page.locator('.editorial');
  await ed.locator('.editorial-status').getByText('Not queued', { exact: true }).waitFor({ timeout: 10000 });
  assert((await ed.textContent()).includes('Managed private recap'), 'managed editorial note missing');
  await ed.getByRole('heading', { name: 'Recording search' }).waitFor({ timeout: 10000 });
  const attachHelp = ed.locator('.editorial-intake .hint').filter({ hasText: "Drop the approved .zip into the worker's configured recording source (inbox or Drive)." });
  for (const width of [320, 390, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    const findButton = ed.getByRole('button', { name: 'Find recordings' });
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth), `managed viewport ${width} horizontal overflow`);
    assert(await findButton.isVisible() && await attachHelp.isVisible(), `managed viewport ${width} controls or attach help hidden`);
    await findButton.focus(); await page.keyboard.press('Shift+Tab'); await page.keyboard.press('Tab');
    assert(await findButton.evaluate((el) => el === document.activeElement && el.matches(':focus-visible') && getComputedStyle(el).outlineStyle !== 'none' && parseFloat(getComputedStyle(el).outlineWidth) > 0), `managed viewport ${width} controls lacked visible keyboard focus`);
  }
  pass('managed browser controls fit 320/390/1440 with visible keyboard focus and attach help');
  const [scanResp] = await Promise.all([
    page.waitForResponse((r) => r.url() === `${cfg.origin}${rec}` && r.request().method() === 'POST'),
    ed.getByRole('button', { name: 'Find recordings' }).click(),
  ]);
  assert(scanResp.status() === 201, `offline scan queue status=${scanResp.status()}`);
  const queuedScan = await scanResp.json();
  assert(queuedScan.status === 'queued', `offline scan=${JSON.stringify(queuedScan)}`);
  pass('browser queued Find recordings offline');

  await stop(server); server = await startServer();
  const keptScan = await api(ctx, rec);
  assert(keptScan.status === 200 && keptScan.body?.status === 'queued', `queued scan lost on restart: ${JSON.stringify(keptScan.body)}`);
  worker = startWorker();
  const settledEmpty = await waitUntil(async () => {
    if (worker.exitCode !== null) throw fatal(`worker exited: ${worker.getLog()}`);
    const r = await api(ctx, rec);
    return r.status === 200 && r.body?.status === 'ready' && r.body?.reason === 'no_recording' ? r.body : null;
  }, 30000, 250, 'managed empty inbox scan did not settle');
  assert(!settledEmpty.candidates?.length, 'empty inbox returned candidates');
  pass('server restart kept scan queue; worker settled absent recording as no_recording');

  const modelViewPath = `/api/campaigns/${campaignId}/slots/${slotId}/editorial/model-view`;
  let modelViewRequests = 0;
  const trackModelView = (request) => {
    if (request.method() === 'GET' && request.url() === `${cfg.origin}${modelViewPath}`) modelViewRequests += 1;
  };
  page.on('request', trackModelView);
  try {
    await page.reload({ waitUntil: 'domcontentloaded' });
    await page.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
    await ed.getByRole('heading', { name: 'Recording search' }).waitFor({ timeout: 10000 });
    await sleep(500);
    assert(modelViewRequests === 0, `model routing fetched before Show: ${modelViewRequests}`);
    const callsBeforeInspect = providerCallCount();
    const [routingResp] = await Promise.all([
      page.waitForResponse((r) => r.url() === `${cfg.origin}${modelViewPath}` && r.request().method() === 'GET'),
      ed.getByRole('button', { name: 'Show approved model routing' }).click(),
    ]);
    assert(routingResp.status() === 200, `model routing status=${routingResp.status()}`);
    assert((routingResp.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'model routing missing no-store');
    const routingTextBody = await routingResp.text();
    const routing = JSON.parse(routingTextBody);
    assert(routing.writing?.model === 'sol' && routing.analysisReview?.model === 'astra', `model routing=${routingTextBody}`);
    assert(/^[0-9a-f]{64}$/.test(routing.revision || ''), `model routing revision=${routing.revision}`);
    const routed = ed.locator('section.editorial-preview').filter({ hasText: 'Approved model routing' });
    await routed.getByRole('heading', { name: 'Approved model routing' }).waitFor({ timeout: 10000 });
    await waitUntil(async () => {
      const text = await routed.textContent();
      return text.includes('sol') && text.includes('astra') && text.includes(routing.revision);
    }, 10000, 100, 'model routing UI did not show sol/astra');
    const routingText = await routed.textContent();
    for (const text of [routingTextBody, routingText]) {
      assert(!text.includes(endpoint) && !text.includes('chat/completions') && !text.includes('managed/models.toml') &&
        !text.includes('synthetic-loopback-secret') && !text.includes('LEDGER_TEST_MODEL_KEY'),
        'model routing leaked endpoint, path, or credentials');
    }
    await sleep(500);
    assert(modelViewRequests === 1, `model routing was not on-demand only: ${modelViewRequests} requests`);
    assert(providerCallCount() === callsBeforeInspect, 'model routing inspection called the model provider');
    await ed.getByRole('button', { name: 'Hide approved model routing' }).click();
    await waitUntil(async () => (await ed.getByRole('heading', { name: 'Approved model routing' }).count()) === 0,
      5000, 50, 'model routing stayed visible after Hide');
    pass('managed Show approved model routing is on-demand only; no-store sol/astra without endpoint or provider calls');
  } finally {
    page.off('request', trackModelView);
  }

  const inboxZip = path.join(inboxDir, 'session.zip');
  fs.copyFileSync(zipAbs, inboxZip); fs.chmodSync(inboxZip, 0o600);
  const inboxOther = path.join(inboxDir, 'session-two.zip');
  fs.copyFileSync(otherZipAbs, inboxOther); fs.chmodSync(inboxOther, 0o600);
  const zipBytes = fs.readFileSync(inboxZip), zipDigest = sha256(zipBytes);
  const otherInboxBytes = fs.readFileSync(inboxOther);
  assert(zipDigest === fixtureDigest && sha256(otherInboxBytes) === otherDigest && !zipBytes.equals(otherInboxBytes),
    'installed recordings changed or collided');
  const immutableBefore = snap();
  await page.reload({ waitUntil: 'domcontentloaded' });
  await page.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
  const findAgain = ed.getByRole('button', { name: 'Find recordings' });
  await findAgain.waitFor({ timeout: 10000 });
  const [rescanResp] = await Promise.all([
    page.waitForResponse((r) => r.url() === `${cfg.origin}${rec}` && r.request().method() === 'POST'),
    findAgain.click(),
  ]);
  assert(rescanResp.status() === 200, `rescan queue status=${rescanResp.status()}`);
  const rescanned = await rescanResp.json();
  assert(rescanned.status === 'queued', `rescan=${JSON.stringify(rescanned)}`);
  const scan = await waitUntil(async () => {
    if (worker.exitCode !== null) throw fatal(`worker exited: ${worker.getLog()}`);
    const r = await api(ctx, rec);
    return r.status === 200 && r.body?.status === 'ready' && r.body?.candidates?.length === 2 ? r.body : null;
  }, 30000, 250, 'managed rescan did not find both matching recordings');
  const candidate = scan.candidates.find((item) => item.digest === zipDigest);
  const otherCandidate = scan.candidates.find((item) => item.digest === otherDigest);
  assert(candidate && otherCandidate && scan.candidates.length === 2, `candidates=${JSON.stringify(scan.candidates)}`);
  for (const [label, item, digest, identity] of [
    ['approved', candidate, zipDigest, fixtureIdentity],
    ['other', otherCandidate, otherDigest, otherIdentity],
  ]) {
    assert(item.digest === digest, `${label} candidate digest mismatch: ${item.digest} != ${digest}`);
    assert(item.identity === identity, `${label} candidate identity mismatch: ${item.identity}`);
    assert(item.speakers?.length === 2 &&
      item.speakers[0].label === 'GM' && item.speakers[0].suggestedId === '910000000000000001' &&
      item.speakers[1].label === 'Player' && item.speakers[1].suggestedId === '910000000000000002',
      `${label} candidate speakers=${JSON.stringify(item.speakers)}`);
  }
  const spoolPath = path.join(cfg.sandbox, 'managed-spool', `${candidate.digest}.zip`);
  for (const [label, item, bytes] of [['approved', candidate, zipBytes], ['other', otherCandidate, otherInboxBytes]]) {
    const current = label === 'approved' ? spoolPath : path.join(cfg.sandbox, 'managed-spool', `${item.digest}.zip`);
    const spool = fs.lstatSync(current);
    assert(spool.isFile() && (spool.mode & 0o777) === 0o600 && spool.nlink === 1 && spool.size === bytes.length,
      `${label} managed spool metadata mismatch`);
    const spoolBytes = fs.readFileSync(current);
    assert(sha256(spoolBytes) === item.digest && spoolBytes.equals(bytes), `${label} managed spool bytes mismatch`);
  }
  deepEqual(snap(), immutableBefore, 'recording search changed managed vault or inbox');
  pass('rescan found both matching approved ZIPs and snapshotted each into its own private spool');

  const mapping = { GM: '910000000000000001', Player: '910000000000000002' };
  const selectionBody = JSON.stringify({
    digest: candidate.digest, identity: candidate.identity, mapping,
  });
  const badCsrfScan = await api(ctx, rec, { method: 'POST', headers: { Origin: cfg.origin, 'X-CSRF-Token': 'stale-csrf', 'If-Match': '"1"' } });
  assert(badCsrfScan.status === 403 && badCsrfScan.body?.error === 'forbidden', `stale CSRF scan=${badCsrfScan.status} ${JSON.stringify(badCsrfScan.body)}`);
  const badRevScan = await api(ctx, rec, { method: 'POST', headers: { Origin: cfg.origin, 'X-CSRF-Token': csrf, 'If-Match': '"2"' } });
  assert(badRevScan.status === 409 && badRevScan.body?.error === 'stale_revision', `stale revision scan=${badRevScan.status} ${JSON.stringify(badRevScan.body)}`);
  const badCsrfQueue = await api(ctx, eq, { method: 'POST', headers: { ...basePost, 'X-CSRF-Token': 'stale-csrf', 'Content-Type': 'application/json', 'X-Ledger-Editorial-Mode': 'model' }, body: selectionBody });
  assert(badCsrfQueue.status === 403 && badCsrfQueue.body?.error === 'forbidden', `stale CSRF queue=${badCsrfQueue.status} ${JSON.stringify(badCsrfQueue.body)}`);
  const badRevQueue = await api(ctx, eq, { method: 'POST', headers: { ...basePost, 'If-Match': '"2"', 'Content-Type': 'application/json', 'X-Ledger-Editorial-Mode': 'model' }, body: selectionBody });
  assert(badRevQueue.status === 409 && badRevQueue.body?.error === 'stale_revision', `stale revision queue=${badRevQueue.status} ${JSON.stringify(badRevQueue.body)}`);
  const noModeQueue = await api(ctx, eq, { method: 'POST', headers: { ...basePost, 'Content-Type': 'application/json' }, body: selectionBody });
  assert(noModeQueue.status === 422 && noModeQueue.body?.error === 'invalid_request', `missing mode queue=${noModeQueue.status} ${JSON.stringify(noModeQueue.body)}`);
  const queueHeaders = { ...basePost, 'Content-Type': 'application/json', 'X-Ledger-Editorial-Mode': 'model' };
  for (const [label, identity] of [
    ['absent candidate identity', '0'.repeat(64)],
    ['crossed recording digest/identity', otherCandidate.identity],
  ]) {
    const rejectedPair = await api(ctx, eq, {
      method: 'POST', headers: queueHeaders,
      body: JSON.stringify({ digest: candidate.digest, identity, mapping }),
    });
    assert(rejectedPair.status === 409 && rejectedPair.body?.error === 'state_unavailable',
      `${label}=${rejectedPair.status} ${JSON.stringify(rejectedPair.body)}`);
  }
  const stillNone = await api(ctx, eq);
  assert(stillNone.status === 200 && stillNone.body?.status === 'none', `rejected requests queued a run: ${JSON.stringify(stillNone.body)}`);
  assert(psql(`select (select count(*) from editorial_run) || '|' || (select count(*) from editorial_recording)`) === '0|0',
    'rejected recording pairs created a run or recording claim');
  deepEqual(snap(), immutableBefore, 'rejected recording pairs changed managed vault or inbox');
  pass('stale CSRF/revision, missing mode, absent and crossed recording pairs rejected without queueing or input changes');

  let queuePostsBeforeChoice = 0;
  const trackQueueBeforeChoice = (request) => {
    if (request.method() === 'POST' && request.url() === `${cfg.origin}${eq}`) queuePostsBeforeChoice += 1;
  };
  page.on('request', trackQueueBeforeChoice);
  await page.reload({ waitUntil: 'domcontentloaded' });
  await page.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
  await ed.getByRole('heading', { name: 'Recording search' }).waitFor({ timeout: 10000 });
  const recordingGroup = ed.locator('.editorial-intake fieldset.schedule-choice-group');
  await waitUntil(async () => (await recordingGroup.getByRole('radio').count()) === 2, 10000, 100,
    'both recordings were not offered in the browser');
  const choicesText = await recordingGroup.textContent();
  assert(choicesText.includes(`digest ending ${candidate.digest.slice(-8)}`) &&
    choicesText.includes(`digest ending ${otherCandidate.digest.slice(-8)}`), `recording choices=${JSON.stringify(choicesText)}`);
  const speakerSelects = ed.locator('.editorial-speakers select');
  const queueButton = ed.getByRole('button', { name: 'Queue private recap' });
  const confirmBox = ed.locator('.editorial-intake input[type="checkbox"]');
  const radios = recordingGroup.getByRole('radio');
  const choicePrompt = "Choose the matching recording before matching speakers. If you cannot tell which digest belongs to the intended .zip, leave only the approved .zip in the worker's configured recording source (inbox or Drive), then choose Find recordings to run a fresh search.";
  assert(!(await Promise.all((await radios.all()).map((radio) => radio.isChecked()))).some(Boolean),
    'recording preselected before explicit choice');
  assert(await recordingGroup.getByText(choicePrompt, { exact: true }).isVisible(),
    'explicit recording choice prompt missing');
  const freshSearch = ed.getByRole('button', { name: 'Find recordings' });
  assert(await freshSearch.isVisible() && await freshSearch.isEnabled(),
    'fresh recording search control missing from multiple-choice state');
  assert((await ed.locator('.editorial-speakers, .editorial-intake select, .editorial-intake input[type="checkbox"]').count()) === 0,
    'speaker mapping or confirmation shown before explicit recording choice');
  assert(await queueButton.isDisabled(), 'queue enabled before deliberate recording choice');
  assert(queuePostsBeforeChoice === 0, `queue POST before deliberate choice: ${queuePostsBeforeChoice}`);
  page.off('request', trackQueueBeforeChoice);
  assert(providerCallCount() === 0, 'recording choice called model provider');
  assert(psql('select count(*) from editorial_run') === '0', 'recording choice created a run');
  assert(psql('select count(*) from editorial_recording') === '0', 'recording choice created a recording claim');
  pass('both matching recordings offered without preselection, speaker mapping, confirmation, queue, run, recording claim, or model call before explicit choice');

  await page.setViewportSize({ width: 320, height: 900 });
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth),
    'managed choice viewport 320 horizontal overflow');
  assert(await recordingGroup.getByText(choicePrompt, { exact: true }).isVisible() &&
    await freshSearch.isVisible() && await radios.first().isVisible(),
    'managed choice viewport 320 prompt, search control, or choices hidden');
  await screenshot(page, 'managed-intake-choice-phone.png');
  await page.setViewportSize({ width: 1440, height: 900 });
  await screenshot(page, 'managed-intake-choice-desktop.png');

  const chosenRadio = recordingGroup.getByRole('radio', {
    name: new RegExp(`digest ending ${candidate.digest.slice(-8)}$`),
  });
  const otherRadio = recordingGroup.getByRole('radio', {
    name: new RegExp(`digest ending ${otherCandidate.digest.slice(-8)}$`),
  });
  assert((await chosenRadio.count()) === 1 && (await otherRadio.count()) === 1, 'recording radios missing');
  await page.keyboard.press('Tab');
  await chosenRadio.focus();
  assert(await chosenRadio.evaluate((el) => el === document.activeElement && el.matches(':focus-visible') &&
    getComputedStyle(el).outlineStyle !== 'none' && parseFloat(getComputedStyle(el).outlineWidth) > 0),
    'recording radio lacked visible keyboard focus');
  await page.keyboard.press('Space');
  assert(await chosenRadio.isChecked() && !(await otherRadio.isChecked()), 'chosen recording was not selected via keyboard');
  await page.waitForFunction((ids) => {
    const selects = [...document.querySelectorAll('.editorial-speakers select')];
    return selects.length === 2 && selects[0].value === ids[0] && selects[1].value === ids[1];
  }, ['910000000000000001', '910000000000000002'], { timeout: 10000 });
  await speakerSelects.nth(0).selectOption('910000000000000001');
  await speakerSelects.nth(1).selectOption('910000000000000002');
  assert(await confirmBox.isEnabled(), 'confirmation disabled after explicit choice and mapping');
  assert(await queueButton.isDisabled(), 'queue enabled before confirmation');
  await confirmBox.check();
  assert(providerCallCount() === 0, 'speaker mapping called model provider before queue');
  deepEqual(snap(), immutableBefore, 'selecting and mapping recordings changed managed vault or inbox');
  await waitUntil(() => queueButton.isEnabled(), 5000, 50, 'queue did not enable after choose and confirm');
  await page.setViewportSize({ width: 320, height: 900 });
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth),
    'managed mapped intake viewport 320 horizontal overflow');
  await screenshot(page, 'managed-intake-mapped-phone.png');
  await page.setViewportSize({ width: 1440, height: 900 });
  await screenshot(page, 'managed-intake-mapped-desktop.png');
  await otherRadio.check();
  await waitUntil(() => queueButton.isDisabled(), 5000, 50, 'switching recording did not clear confirmation');
  assert(!(await confirmBox.isChecked()), 'switching recording kept confirmation checked');
  await chosenRadio.check();
  assert(await queueButton.isDisabled(), 'queue enabled without renewed confirmation');
  await confirmBox.check();
  await waitUntil(() => queueButton.isEnabled(), 5000, 50, 'queue did not enable after renewed confirmation');
  const [queueResp] = await Promise.all([
    page.waitForResponse((r) => r.url() === `${cfg.origin}${eq}` && r.request().method() === 'POST'),
    queueButton.click(),
  ]);
  assert(queueResp.status() === 201, `managed queue status=${queueResp.status()}`);
  const queued = await queueResp.json();
  assert(queued.status === 'queued' && queued.mode === 'model' && queued.managed === true && /^[0-9a-f]{64}$/.test(queued.id || ''),
    `managed queue=${JSON.stringify(queued)}`);
  const runId = queued.id;
  assert(psql(`select count(*) from editorial_run where campaign_id = ${q(campaignId)}`) === '1', 'run count mismatch after queue');
  assert(psql(`select count(*) from editorial_recording where campaign_id = ${q(campaignId)}`) === '1', 'recording claim count mismatch after queue');
  const durableClaim = psql(`select r.id || '|' || r.slot_id || '|' || (r.input->'recording'->>'digest') || '|' || (r.input->'recording'->>'identity') || '|' || ((r.input->'recording'->'mapping') = '{"GM":"910000000000000001","Player":"910000000000000002"}'::jsonb)::text || '|' || c.digest || '|' || c.identity from editorial_run r join editorial_recording c on c.run_id = r.id where r.campaign_id = ${q(campaignId)} and r.slot_id = ${q(slotId)}`);
  assert(durableClaim === `${runId}|${slotId}|${candidate.digest}|${candidate.identity}|true|${candidate.digest}|${candidate.identity}`,
    `durable claim=${durableClaim}`);
  assert(psql(`select count(*) from editorial_recording where campaign_id = ${q(campaignId)} and slot_id = ${q(slotId)} and (digest = ${q(otherCandidate.digest)} or identity = ${q(otherCandidate.identity)})`) === '0',
    'unselected recording was claimed');
  deepEqual(snap(), immutableBefore, 'queueing changed managed vault or inbox');
  await ed.locator('.editorial-status').getByText('Queued', { exact: true }).waitFor({ timeout: 10000 });
  const samePost = await api(ctx, eq, { method: 'POST', headers: queueHeaders, body: selectionBody });
  assert(samePost.status === 200 && samePost.body?.id === runId && ['queued', 'running', 'ready'].includes(samePost.body?.status),
    `idempotent queue=${samePost.status} ${JSON.stringify(samePost.body)}`);
  const conflictPost = await api(ctx, eq, {
    method: 'POST', headers: queueHeaders,
    body: JSON.stringify({ digest: candidate.digest, identity: candidate.identity, mapping: { GM: '910000000000000002', Player: '910000000000000001' } }),
  });
  assert(conflictPost.status === 409 && conflictPost.body?.error === 'conflict', `conflicting selection=${conflictPost.status} ${JSON.stringify(conflictPost.body)}`);
  pass('browser deliberately selected one of two matching recordings, confirmed distinct speaker mapping, and queued one durable slot run/recording claim; both ZIPs unchanged; same POST idempotent; different selection conflict');
  const started = Date.now();
  let ready;
  try {
    ready = await waitUntil(async () => {
      if (worker.exitCode !== null) throw fatal(`worker exited: ${worker.getLog()}`);
      const r = await api(ctx, eq);
      if (r.body?.status === 'held') throw fatal(`managed recap held: ${r.body.reason}${localModelFailure(runId)}`);
      return r.status === 200 && r.body?.id === runId && r.body?.status === 'ready' ? r.body : null;
    }, 75000, 250, 'managed recap did not become ready');
  } catch (err) {
    if (!err?.fatal) err.message += localModelFailure(runId);
    throw err;
  }
  const elapsed = Date.now() - started;
  assert(elapsed >= 30000, `managed ready before 30s lease renewal (${elapsed}ms)`);
  assert(ready.managed === true && ready.mode === 'model', `ready status=${JSON.stringify(ready)}`);
  const calls = fs.readFileSync(providerLog, 'utf8').trim().split('\n').filter(Boolean).map(JSON.parse);
  const analysts = calls.filter((c) => c.version.startsWith('whole-analysis'));
  assert(analysts.length === 1 && analysts[0].model === 'astra' && analysts[0].effort === 'high', `managed analyst log=${JSON.stringify(analysts)}`);
  assert(calls.some((c) => c.model === 'sol' && c.effort === 'high') && calls.every((c) => ['astra', 'sol'].includes(c.model)), 'managed model routes mismatch');
  pass(`managed run ready after ${elapsed}ms with real engine calls and lease renewal`);

  await page.reload({ waitUntil: 'domcontentloaded' });
  await page.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
  await ed.locator('.editorial-status').getByText('Ready', { exact: true }).waitFor({ timeout: 10000 });
  assert((await ed.locator('.editorial-preview').count()) === 0, 'preview visible before Show');
  const show = async () => {
    const [r] = await Promise.all([
      page.waitForResponse((x) => x.url() === previewUrl && x.request().method() === 'GET'),
      ed.getByRole('button', { name: 'Show private recap' }).click(),
    ]);
    assert(r.status() === 200, `preview status=${r.status()}`);
    assert((r.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'managed preview missing no-store');
    return { r, text: await r.text() };
  };
  const first = await show();
  await ed.getByRole('heading', { name: 'Private recap draft' }).waitFor({ timeout: 10000 });
  const edition = JSON.parse(first.text), kinds = ['full', 'dramatic', 'snarky', 'limerick', 'campaign so far', 'teaser'];
  assert(edition.documents?.length === 6 && kinds.every((k) => edition.documents.some((d) => d.kind === k)), 'managed preview did not have six documents');
  assert((await ed.locator('#editorial-draft-variant option').count()) === 6, 'managed variant selector did not list six documents');
  await screenshot(page, 'managed-ready-preview-desktop.png');
  await page.setViewportSize({ width: 320, height: 900 });
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth),
    'managed ready preview viewport 320 horizontal overflow');
  await screenshot(page, 'managed-ready-preview-phone.png');
  await page.setViewportSize({ width: 1440, height: 900 });
  for (const kind of kinds) {
    const i = edition.documents.findIndex((d) => d.kind === kind);
    assert(i >= 0, `missing managed preview document ${kind}`);
    await page.selectOption('#editorial-draft-variant', String(i));
    await page.waitForFunction((text) => document.querySelector('.editorial-draft')?.textContent === text, edition.documents[i].draft);
    assert((await ed.locator('.editorial-draft').textContent()) === edition.documents[i].draft, `${kind} rendered draft mismatch`);
  }
  const anon = await browser.newContext();
  try {
    const r = await anon.request.get(previewUrl, { failOnStatusCode: false }), body = await r.text();
    assert(r.status() === 401, `managed anonymous preview status=${r.status()}`);
    assert((r.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'managed anonymous preview missing no-store');
    assert(!edition.documents.some((d) => body.includes(d.draft)), 'managed anonymous preview leaked draft text');
  } finally { await anon.close(); }
  const saved = JSON.parse(fs.readFileSync(path.join(cfg.sandbox, 'model-state', runId, 'result.json'), 'utf8'));
  assert(saved.documents.length === 6 && saved.documents.every((d) => edition.documents.some((p) => p.kind === d.kind && p.draft === d.text)), 'managed result.json readback mismatch');
  const rawEvidence = Array.isArray(saved.evidence) ? saved.evidence : [];
  const expectedEvidence = {
    facts: [],
    coverage: { total: 0, evidence: 0, noEvent: 0, recap: 0 },
    omitted: 0,
    truncated: false,
  };
  for (const window of rawEvidence) {
    for (const row of window.coverage || []) {
      expectedEvidence.coverage.total += 1;
      if (row.status === 'evidence') expectedEvidence.coverage.evidence += 1;
      else if (row.status === 'no_event') expectedEvidence.coverage.noEvent += 1;
      else if (row.status === 'recap') expectedEvidence.coverage.recap += 1;
      else throw new Error(`unexpected private fixture coverage ${JSON.stringify(row)}`);
    }
    for (const fact of window.facts || []) {
      const cues = [];
      for (const citation of fact.citations || []) {
        if (!cues.includes(citation.cue)) cues.push(citation.cue);
      }
      expectedEvidence.facts.push({ text: String(fact.fact || '').trim().replace(/\s+/g, ' '), cues });
    }
  }
  assert(
    rawEvidence.length === 1 && expectedEvidence.facts.length === 2 &&
    expectedEvidence.coverage.total === 2 && expectedEvidence.coverage.evidence === 2 &&
    expectedEvidence.facts.every((fact) => fact.cues.length === 1),
    `unexpected private fixture evidence ${JSON.stringify(expectedEvidence)}`,
  );
  deepEqual(edition.evidence, expectedEvidence, 'managed preview evidence did not match private fixture');
  const rawEvidenceJson = JSON.stringify(rawEvidence);
  assert(rawEvidenceJson.includes('"citations"') && rawEvidenceJson.includes('"quote"'), 'private fixture missing raw quote/citation guard');
  for (const text of [first.text, await ed.textContent()]) {
    assert(
      !['"quote"', '"citations"', 'GM: The lantern', 'Player: I open', '00:10:00', '00:29:00', 'synthetic-loopback-secret']
        .some((marker) => text.includes(marker)),
      'managed preview or UI leaked raw source or secret',
    );
  }
  const evidenceDetails = ed.locator('details.editorial-evidence');
  assert((await evidenceDetails.count()) === 1, 'managed ready preview missing Verified evidence details');
  const evidenceSummary = evidenceDetails.locator('summary');
  assert((await evidenceSummary.textContent()).trim() === 'Verified evidence', 'managed evidence summary label mismatch');
  assert(await evidenceDetails.evaluate((el) => el instanceof HTMLDetailsElement && !el.open), 'managed Verified evidence was not collapsed native details');
  assert(!(await evidenceDetails.locator('ul li').first().isVisible()), 'managed Verified evidence facts visible while collapsed');
  const evidenceText = (await evidenceDetails.textContent()).replace(/\s+/g, ' ').trim();
  const expectedCoverageLine = `Coverage: ${expectedEvidence.coverage.total} cues — evidence ${expectedEvidence.coverage.evidence}, no event ${expectedEvidence.coverage.noEvent}, recap ${expectedEvidence.coverage.recap}.`;
  assert(evidenceText.includes(expectedCoverageLine), `managed evidence coverage mismatch: ${evidenceText}`);
  const evidenceFacts = (await evidenceDetails.locator('ul li').allTextContents()).map((text) => text.replace(/\s+/g, ' ').trim());
  assert(evidenceFacts.length === expectedEvidence.facts.length, `managed evidence fact count=${evidenceFacts.length}`);
  for (const [index, fact] of expectedEvidence.facts.entries()) {
    assert(
      evidenceFacts[index].includes(fact.text) && evidenceFacts[index].includes(`Cues: ${fact.cues.join(', ')}`),
      `managed evidence fact ${index} mismatch: ${evidenceFacts[index]}`,
    );
  }
  assert(!evidenceText.includes('Omitted ') && !evidenceText.includes('shortened'), 'managed fixture showed unexpected omission notice');
  let evidenceRequests = 0;
  const trackEvidenceRequests = () => { evidenceRequests += 1; };
  const evidenceCalls = providerCallCount();
  page.on('request', trackEvidenceRequests);
  try {
    await page.setViewportSize({ width: 320, height: 900 });
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth), 'managed evidence viewport 320 horizontal overflow');
    await evidenceSummary.focus(); await page.keyboard.press('Shift+Tab'); await page.keyboard.press('Tab');
    assert(await evidenceSummary.evaluate((el) => el === document.activeElement && el.matches(':focus-visible')),
      'managed evidence summary lacked keyboard focus');
    await page.keyboard.press('Enter');
    await waitUntil(() => evidenceDetails.evaluate((el) => el.open === true), 2000, 50, 'managed Verified evidence did not open with keyboard');
    assert(await evidenceDetails.locator('ul li').first().isVisible(), 'managed evidence facts hidden at 320');
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth), 'managed evidence open viewport 320 horizontal overflow');
    await page.setViewportSize({ width: 1440, height: 900 });
    await evidenceSummary.focus(); await page.keyboard.press('Shift+Tab'); await page.keyboard.press('Tab');
    assert(await evidenceSummary.evaluate((el) => el === document.activeElement && el.matches(':focus-visible')),
      'managed evidence desktop summary lacked keyboard focus');
    assert(await evidenceDetails.evaluate((el) => el.open === true) && await evidenceDetails.locator('ul li').first().isVisible(),
      'managed evidence desktop open state or facts hidden');
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth), 'managed evidence viewport 1440 horizontal overflow');
    await page.keyboard.press('Space');
    await waitUntil(() => evidenceDetails.evaluate((el) => el.open === false), 2000, 50, 'managed Verified evidence did not close with keyboard');
    await page.keyboard.press('Enter');
    await waitUntil(() => evidenceDetails.evaluate((el) => el.open === true), 2000, 50, 'managed Verified evidence did not reopen with keyboard');
    const stored = await page.evaluate(() => {
      const values = [];
      for (let i = 0; i < localStorage.length; i += 1) values.push(localStorage.getItem(localStorage.key(i)) || '');
      for (let i = 0; i < sessionStorage.length; i += 1) values.push(sessionStorage.getItem(sessionStorage.key(i)) || '');
      return values;
    });
    assert(!stored.some((value) => expectedEvidence.facts.some((fact) => value.includes(fact.text))), 'managed evidence retained in browser storage');
    assert(evidenceRequests === 0, `opening Verified evidence issued ${evidenceRequests} requests`);
    assert(providerCallCount() === evidenceCalls, 'opening Verified evidence called model provider');
  } finally { page.off('request', trackEvidenceRequests); }
  pass('managed Verified evidence native details opened by keyboard, matched private fixture coverage/facts/cues, fit 320/1440 without requests or storage retention');
  pass('managed preview no-store returned all six documents, rendered all variants, anonymous 401 no leak');

  const schedulePage = await ctx.newPage();
  schedulePage.setDefaultTimeout(8000);
  const scheduleSlotsPath = `/api/scheduler/campaigns/${encodeURIComponent(campaignId)}/slots`;
  let scheduleSlotsResponse = null;
  schedulePage.on('response', (response) => {
    if (response.request().method() === 'GET' && response.url() === `${cfg.origin}${scheduleSlotsPath}`) {
      scheduleSlotsResponse = response;
    }
  });
  const openScheduleRecap = async () => {
    try {
      const row = schedulePage.locator('.schedule-row').filter({ has: schedulePage.locator('.schedule-row-title', { hasText: /^Session 1\b/ }) });
      await row.getByRole('button', { name: 'Private recap' }).click({ timeout: 8000 });
      const panel = row.locator('.editorial');
      await panel.getByRole('heading', { name: 'Private editorial' }).waitFor({ timeout: 8000 });
      await panel.locator('.editorial-status').getByText('Ready', { exact: true }).waitFor({ timeout: 8000 });
      const statusText = await panel.locator('.editorial-status').textContent();
      assert(statusText.trim() === 'Status: Ready', `SchedulePage recap status=${JSON.stringify(statusText)}`);
      for (const name of ['Show private recap', 'Show approved model routing']) {
        assert(await panel.getByRole('button', { name }).isVisible(), `SchedulePage recap missing ${name}`);
      }
      assert(await panel.locator('summary').filter({ hasText: 'Scheduled scan policy' }).isVisible(), 'SchedulePage recap missing scan policy workbench');
      return panel;
    } catch (err) {
      const status = scheduleSlotsResponse ? scheduleSlotsResponse.status() : null;
      const slotsBody = scheduleSlotsResponse ? await scheduleSlotsResponse.json().catch(() => null) : null;
      const slots = Array.isArray(slotsBody)
        ? slotsBody.map((slot) => ({ id: slot.id, number: slot.number, start: slot.start, duration: slot.duration, skipped: slot.skipped, cancelled: slot.cancelled }))
        : slotsBody;
      const rows = await schedulePage.locator('.schedule-row-title').allTextContents().catch(() => []);
      const errors = await schedulePage.locator('[role="alert"], .error').allTextContents().catch(() => []);
      throw new Error(`${err.message} [schedule GET status=${status} slots=${JSON.stringify(slots)} visibleRows=${JSON.stringify(rows)} errors=${JSON.stringify(errors)}]`);
    }
  };
  const assertSameSchedulePreview = async (panel) => {
    const [r] = await Promise.all([
      schedulePage.waitForResponse((x) => x.url() === previewUrl && x.request().method() === 'GET'),
      panel.getByRole('button', { name: 'Show private recap' }).click(),
    ]);
    assert(r.status() === 200 && (await r.text()) === first.text, 'SchedulePage Private recap opened a different slot or preview');
  };
  try {
    await schedulePage.goto(`${cfg.origin}/schedule/${campaignId}`, { waitUntil: 'domcontentloaded' });
    await schedulePage.getByRole('heading', { name: 'Managed Lanterns sessions' }).waitFor({ timeout: 10000 });
    await assertSameSchedulePreview(await openScheduleRecap());
    await schedulePage.reload({ waitUntil: 'domcontentloaded' });
    await schedulePage.getByRole('heading', { name: 'Managed Lanterns sessions' }).waitFor({ timeout: 10000 });
    await assertSameSchedulePreview(await openScheduleRecap());
    pass('SchedulePage Private recap opened the same completed slot managed workbench before and after reload');
  } finally { await schedulePage.close(); }

  const playerCtx = await loginPlayer();
  try {
    const playerMe = await api(playerCtx, '/api/me');
    assert(playerMe.status === 200 && playerMe.body?.mode === 'player' && playerMe.body?.operator === false, `managed player session=${JSON.stringify(playerMe.body)}`);
    const denied = await Promise.all([
      api(playerCtx, rec),
      api(playerCtx, rec, { method: 'POST', headers: { Origin: cfg.origin, 'X-CSRF-Token': playerMe.body.csrf, 'If-Match': '"1"' } }),
      api(playerCtx, `${eq}/preview`),
      api(playerCtx, `${eq}/pdf?kind=full`),
    ]);
    for (const response of denied) assert(response.status === 403 && response.body?.error === 'forbidden', `managed claimed player denial=${response.status} ${JSON.stringify(response.body)}`);
  } finally { await playerCtx.close(); }
  pass('managed claimed player session denied candidate GET/POST and preview/PDF with 403');

  await stop(worker);
  const callCount = calls.length;
  const afterRestartCalls = () => fs.readFileSync(providerLog, 'utf8').trim().split('\n').filter(Boolean).length;
  worker = startWorker(); await sleep(300);
  assert(worker.exitCode === null, `restarted managed worker exited: ${worker.getLog()}`);
  await ed.getByRole('button', { name: 'Hide private recap' }).click();
  const second = await show();
  await ed.getByRole('heading', { name: 'Private recap draft' }).waitFor({ timeout: 10000 });
  assert(second.text === first.text, 'restarted managed worker preview changed');
  assert(afterRestartCalls() === callCount, 'restarted managed worker replayed model calls');
  pass('restarted managed worker returned identical preview without model replay');

  const previewLogStart = server.getLog().length;
  const previewNeedles = [...edition.documents.map((d) => d.draft), 'synthetic-loopback-secret', 'The lantern burned blue.', 'The lantern burns blue.', 'The player opens the iron door.', 'Beyond the Iron Door'];
  const containsNeedle = (text, needle) => text.includes(needle) || text.includes(JSON.stringify(needle).slice(1, -1));
  const assertPreviewDenial = (resp, text, status, error, label, needles = previewNeedles) => {
    assert(resp.status() === status, `${label} status=${resp.status()}`);
    assert((resp.headers()['cache-control'] || '').toLowerCase().includes('no-store'), `${label} missing no-store`);
    assert(text.trim() === JSON.stringify({ error }), `${label} body mismatch`);
    assert(!needles.some((needle) => containsNeedle(text, needle)), `${label} leaked private bytes`);
  };
  const previewWorkerAuth = { Authorization: `Bearer ${process.env.LEDGER_WORKER_TOKEN}`, 'X-Ledger-Environment': process.env.LEDGER_ENV || tc.source.environment };
  const mockPreview = async (apiContext, label, revoke) => {
    psql(`update worker set last_seen = clock_timestamp() where id = 'fixture-worker'`);
    const pending = apiContext.fetch(previewUrl, { failOnStatusCode: false });
    const claim = await waitUntil(async () => {
      const r = await fetch(`${cfg.origin}/api/worker/v1/editorial/preview/claim`, { method: 'POST', headers: previewWorkerAuth });
      const text = await r.text();
      if (r.status === 200) return JSON.parse(text);
      if (r.status !== 204 || text !== '') throw fatal(`${label} claim status=${r.status}`);
      return null;
    }, 2500, 25, `${label} preview request was not claimable`);
    assert(/^[0-9a-f]{64}$/.test(claim?.id || '') && claim?.runId === runId, `${label} claim=${JSON.stringify(claim)}`);
    await revoke();
    const reply = await fetch(`${cfg.origin}/api/worker/v1/editorial/preview/${claim.id}`, {
      method: 'POST', headers: { ...previewWorkerAuth, 'Content-Type': 'application/json' }, body: JSON.stringify({ edition }),
    });
    assert(reply.status === 204, `${label} settle status=${reply.status}`);
    const resp = await pending;
    return { resp, text: await resp.text() };
  };

  await stop(worker);
  psql(`update worker set last_seen = clock_timestamp() - interval '9 seconds' where id = 'fixture-worker'`);
  const offlinePreview = await ctx.request.fetch(previewUrl, { failOnStatusCode: false });
  assertPreviewDenial(offlinePreview, await offlinePreview.text(), 503, 'preview_unavailable', 'managed offline preview');
  const offlinePdf = await ctx.request.fetch(`${cfg.origin}${eq}/pdf?kind=full`, { failOnStatusCode: false });
  assertPreviewDenial(offlinePdf, await offlinePdf.text(), 503, 'preview_unavailable', 'managed offline PDF');
  pass('managed offline preview/PDF 503 preview_unavailable exact no-store no private bytes');

  try {
    const roleDenied = await mockPreview(ctx.request, 'managed role-revoked preview', () => {
      psql(`delete from operator_grant where account_id = 'fixture-operator'`);
    });
    assertPreviewDenial(roleDenied.resp, roleDenied.text, 403, 'forbidden', 'managed role-revoked preview');
  } finally {
    psql(`insert into operator_grant (account_id) values ('fixture-operator') on conflict (account_id) do nothing`);
  }
  assert(psql(`select count(*) from operator_grant where account_id = 'fixture-operator'`) === '1', 'managed role fixture grant not restored');
  pass('managed role revoked after claim denied exact 403 forbidden no-store no private bytes; grant restored');

  const sessionCtx = await browser.newContext();
  try {
    const sessionPage = await sessionCtx.newPage();
    await sessionPage.goto(`${cfg.origin}/auth/login`, { waitUntil: 'domcontentloaded' });
    await sessionPage.getByRole('button', { name: 'Continue as operator' }).click();
    await sessionPage.waitForURL(`${cfg.origin}/`, { timeout: 10000 });
    await sessionPage.close();
    const sessionToken = (await sessionCtx.cookies()).find((c) => c.name === 'ledger_session')?.value;
    assert(sessionToken, 'managed session-revoked fixture missing session cookie');
    const sessionDenied = await mockPreview(sessionCtx.request, 'managed session-revoked preview', () => {
      psql(`delete from login_session where token_hash = ${q(sha256(sessionToken))}`);
    });
    assertPreviewDenial(sessionDenied.resp, sessionDenied.text, 401, 'unauthorized', 'managed session-revoked preview');
  } finally {
    await sessionCtx.close();
  }
  pass('managed session revoked after claim denied exact 401 unauthorized no-store no private bytes');

  psql(`update worker set last_seen = clock_timestamp() - interval '9 seconds' where id = 'fixture-worker'`);
  const liveCalls = providerCallCount();
  worker = startWorker();
  await waitUntil(() => {
    if (worker.exitCode !== null) throw fatal(`live managed worker exited: ${worker.getLog()}`);
    return psql(`select last_seen > clock_timestamp() - interval '8 seconds' from worker where id = 'fixture-worker'`) === 't';
  }, 10000, 100, 'managed live worker heartbeat');
  assert(providerCallCount() === liveCalls, 'managed live preview setup called model provider');
  await ed.getByRole('button', { name: 'Hide private recap' }).click();
  const control = await show();
  await ed.getByRole('heading', { name: 'Private recap draft' }).waitFor({ timeout: 10000 });
  assert(control.text === first.text, 'managed live preview control changed edition');
  assert(providerCallCount() === liveCalls, 'managed live preview control called model provider');
  pass('managed restored authority and real worker served live no-store preview control');
  const previewLog = server.getLog().slice(previewLogStart);
  assert(!previewNeedles.some((needle) => containsNeedle(previewLog, needle)), 'preview sequence leaked private draft or secret bytes to server log');
  pass('preview sequence server log contained no private draft or secret bytes');

  assert(JSON.stringify(snap()) === JSON.stringify(immutableBefore), 'managed vault/inbox changed before conflict checks');

  await page.bringToFront();
  const editBaseline = snap();
  const callsBeforeEdit = afterRestartCalls();
  const editServerLogStart = server.getLog().length;
  const editWorkerLogStart = worker.getLog().length;
  await page.reload({ waitUntil: 'domcontentloaded' });
  await page.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
  await ed.locator('.editorial-status').getByText('Ready', { exact: true }).waitFor({ timeout: 10000 });
  const beforeEdit = await show();
  await ed.getByRole('heading', { name: 'Private recap draft' }).waitFor({ timeout: 10000 });
  const oldEdition = JSON.parse(beforeEdit.text);
  const oldFull = oldEdition.documents?.find((d) => d.kind === 'full');
  assert(Number.isInteger(oldFull?.revision) && oldFull.revision > 0 && typeof oldFull.draft === 'string', `edit old full revision/state=${oldFull?.revision}/${oldFull?.state}`);
  const oldRevision = oldFull.revision;
  const editCampaignRevision = Number(psql(`select revision from campaign where id = ${q(campaignId)}`));
  const replacement = 'The lantern burns blue.\n\nThe iron door opened quietly.';
  await ed.getByRole('button', { name: 'Edit draft' }).click();
  const draftInput = ed.getByLabel('Draft text');
  await draftInput.waitFor({ timeout: 10000 });
  await draftInput.fill(replacement);
  const editPostUrl = `${cfg.origin}${eq}/edit`;
  const editStatusPrefix = `${editPostUrl}/`;
  let browserEditPosts = 0;
  let editRoutePosts = 0;
  let editForwarded = 0;
  let editForwardStatus = 0;
  let editActionId = '';
  let editPostBody = null;
  let editPostHeaders = null;
  const editStatusUrls = [];
  let settleEditForward;
  const editForwardDone = new Promise((resolve) => { settleEditForward = resolve; });
  const trackEditRequest = (request) => {
    if (request.method() === 'POST' && request.url() === editPostUrl) browserEditPosts += 1;
    if (request.method() === 'GET' && request.url().startsWith(editStatusPrefix)) editStatusUrls.push(request.url());
  };
  const editPostMatcher = (url) => url.href === editPostUrl;
  const interceptEditPost = async (route) => {
    const request = route.request();
    if (request.method() !== 'POST') return route.continue();
    editRoutePosts += 1;
    try {
      editPostBody = request.postDataJSON();
    } catch {
      editPostBody = null;
    }
    editPostHeaders = request.headers();
    if (typeof editPostBody?.id === 'string') editActionId = editPostBody.id;
    try {
      if (editForwarded === 0) {
        editForwarded += 1;
        const forwarded = await route.fetch();
        editForwardStatus = forwarded.status();
      }
    } catch {
      editForwardStatus = 0;
    } finally {
      await route.abort();
      settleEditForward();
    }
  };
  page.on('request', trackEditRequest);
  await page.route(editPostMatcher, interceptEditPost);
  const editStatusResp = page.waitForResponse((r) => r.request().method() === 'GET' && r.url().startsWith(editStatusPrefix));
  const editPreview = page.waitForResponse((r) => r.url() === previewUrl && r.request().method() === 'GET');
  await ed.getByRole('button', { name: 'Save and review' }).click();
  await editForwardDone;
  assert(editForwarded === 1 && editForwardStatus === 202, `edit POST forward status=${editForwardStatus} forwarded=${editForwarded}`);
  const updatedResp = await editPreview;
  const statusResp = await editStatusResp;
  await page.unroute(editPostMatcher, interceptEditPost);
  page.off('request', trackEditRequest);
  assert(browserEditPosts === 1 && editRoutePosts === 1, `edit POST count browser=${browserEditPosts} route=${editRoutePosts}`);
  assert(/^[0-9a-f]{64}$/.test(editActionId || ''), 'edit action id missing or invalid');
  assert(statusResp.url() === `${editPostUrl}/${editActionId}` && editStatusUrls.length > 0 &&
    editStatusUrls.every((url) => url === `${editPostUrl}/${editActionId}`),
    `edit status readback URL mismatch (${editStatusUrls.length} GETs)`);
  assert(statusResp.status() === 200, `edit status readback status=${statusResp.status()}`);
  assert((statusResp.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'edit status readback missing no-store');
  assert(editPostHeaders?.['if-match'] === `"${editCampaignRevision}"`, 'edit POST did not use current campaign revision');
  assert(editPostBody?.kind === 'full' && editPostBody?.revision === oldRevision && editPostBody?.replacement === replacement, 'edit POST body mismatch');
  assert(updatedResp.status() === 200, `edited preview status=${updatedResp.status()}`);
  assert((updatedResp.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'edited preview missing no-store');
  const updatedText = await updatedResp.text();
  const updatedEdition = JSON.parse(updatedText);
  const newFull = updatedEdition.documents?.find((d) => d.kind === 'full');
  assert(newFull?.revision === oldRevision + 1 && newFull.draft === replacement, `edited full revision=${newFull?.revision} draftMatch=${newFull?.draft === replacement}`);
  assert(newFull.review?.verdict === 'clean' && newFull.state === 'accepted', `edited review=${JSON.stringify(newFull?.review)} state=${newFull?.state}`);
  await ed.getByText(`Private draft updated and independently reviewed (revision ${oldRevision + 1}). No publication occurred.`).waitFor({ timeout: 10000 });
  assert((await draftInput.count()) === 0, 'edit form stayed open after accepted readback');
  await page.waitForFunction((text) => document.querySelector('.editorial-draft')?.textContent === text, replacement);
  assert(!(await page.evaluate((text) => {
    const values = [];
    for (let i = 0; i < localStorage.length; i += 1) values.push(localStorage.getItem(localStorage.key(i)) || '');
    for (let i = 0; i < sessionStorage.length; i += 1) values.push(sessionStorage.getItem(sessionStorage.key(i)) || '');
    return values.some((value) => value.includes(text));
  }, replacement)), 'edited draft persisted in browser storage');
  const editCalls = providerCalls().slice(callsBeforeEdit);
  assert(editCalls.length === 1 && editCalls[0].version.startsWith('review') && editCalls[0].model === 'astra' && editCalls[0].effort === 'high', `edit provider calls=${JSON.stringify(editCalls)}`);
  const sameRun = await api(ctx, eq);
  assert(sameRun.status === 200 && sameRun.body?.id === runId && sameRun.body?.status === 'ready', `edited run changed=${JSON.stringify(sameRun.body)}`);
  assert(psql(`select status || '|' || attempt from editorial_run where id = ${q(runId)}`) === 'ready|1', 'edited run DB row changed');
  assert(JSON.stringify(snap()) === JSON.stringify(editBaseline), 'edited run changed managed vault or inbox');
  await ed.getByRole('button', { name: 'Hide private recap' }).click();
  const reopened = await show();
  await ed.getByRole('heading', { name: 'Private recap draft' }).waitFor({ timeout: 10000 });
  assert(reopened.text === updatedText, 'reopened edited preview differed');
  assert(afterRestartCalls() === callsBeforeEdit + 1, 'reopening edited preview replayed model calls');
  assert(JSON.stringify(snap()) === JSON.stringify(editBaseline), 'reopening edited preview changed managed vault or inbox');
  const editNeedles = [...oldEdition.documents.map((d) => d.draft), replacement, 'synthetic-loopback-secret'];
  const editLogs = `${server.getLog().slice(editServerLogStart)}\n${worker.getLog().slice(editWorkerLogStart)}`;
  assert(!editNeedles.some((needle) => containsNeedle(editLogs, needle)), 'edit sequence leaked private draft or secret bytes to server or worker logs');
  pass(`managed browser edit lost POST response and read back action via GET, reviewed one provider call, advanced full revision ${oldRevision}->${oldRevision + 1} no-store on same run, and reopened same preview without source changes`);

  const existingEditActionId = editActionId;
  const statusBaselineCalls = afterRestartCalls();
  await stop(worker);
  const priorWorkerSeen = psql(`select last_seen::text from worker where id = 'fixture-worker'`);
  await stop(server);
  server = await startServer();
  worker = startWorker();
  await waitUntil(() => {
    if (worker.exitCode !== null) throw fatal(`managed status restart worker exited: ${worker.getLog()}`);
    return psql(`select last_seen::text from worker where id = 'fixture-worker'`) !== priorWorkerSeen;
  }, 10000, 100, 'managed status restart worker heartbeat');
  const editStatusUrl = `${editPostUrl}/${existingEditActionId}`;
  const acceptedStatus = await ctx.request.fetch(editStatusUrl, { method: 'GET', failOnStatusCode: false });
  const acceptedStatusText = await acceptedStatus.text();
  assert(acceptedStatus.status() === 200, `restarted edit status=${acceptedStatus.status()} body=${acceptedStatusText}`);
  assert((acceptedStatus.headers()['cache-control'] || '').toLowerCase() === 'no-store', 'restarted edit status missing exact no-store');
  assert(acceptedStatusText.trim() === JSON.stringify({ status: 'accepted' }), `restarted edit status body=${acceptedStatusText}`);
  const unknownActionId = existingEditActionId === 'f'.repeat(64) ? 'e'.repeat(64) : 'f'.repeat(64);
  const unknownStatus = await ctx.request.fetch(`${editPostUrl}/${unknownActionId}`, { method: 'GET', failOnStatusCode: false });
  const unknownStatusText = await unknownStatus.text();
  assert(unknownStatus.status() === 404, `unknown edit status=${unknownStatus.status()} body=${unknownStatusText}`);
  assert((unknownStatus.headers()['cache-control'] || '').toLowerCase() === 'no-store', 'unknown edit status missing exact no-store');
  assert(unknownStatusText.trim() === JSON.stringify({ error: 'not_found' }), `unknown edit status body=${unknownStatusText}`);
  const restartedPreview = await ctx.request.fetch(previewUrl, { method: 'GET', failOnStatusCode: false });
  const restartedPreviewText = await restartedPreview.text();
  assert(restartedPreview.status() === 200, `restarted preview status=${restartedPreview.status()}`);
  assert((restartedPreview.headers()['cache-control'] || '').toLowerCase() === 'no-store', 'restarted preview missing no-store');
  assert(restartedPreviewText === updatedText, 'restarted preview differed');
  assert(afterRestartCalls() === statusBaselineCalls, 'edit status restart replayed model calls');
  pass('after server and worker restart same-ID GET returned accepted from worker-only receipt with exact no-store, unknown ID 404 without replay, and preview/model calls unchanged');

  fs.rmSync(inboxOther); // Later conflict scans scope the inbox to the primary ZIP.
  psql(`update slot set start_at = case id
    when ${q(slotTwo)} then '2026-01-02T18:50:00Z'::timestamptz
    when ${q(slotThree)} then '2026-01-02T19:10:00Z'::timestamptz
    end
    where campaign_id = ${q(campaignId)} and id in (${q(slotTwo)}, ${q(slotThree)})`);
  for (const item of [
    { slot: slotTwo, label: 'same file', repacked: false },
    { slot: slotThree, label: 'repacked recording ID', repacked: true },
  ]) {
    if (item.repacked) {
      fs.writeFileSync(inboxZip, fs.readFileSync(repackAbs));
      fs.chmodSync(inboxZip, 0o600);
    }
    const baseline = snap();
    const recPath = `/api/campaigns/${campaignId}/slots/${item.slot}/editorial/recordings`;
    const eqPath = `/api/campaigns/${campaignId}/slots/${item.slot}/editorial`;
    const queuedScan = await api(ctx, recPath, { method: 'POST', headers: basePost });
    assert(queuedScan.status === 201 && queuedScan.body?.status === 'queued', `${item.label} scan queue=${queuedScan.status} ${JSON.stringify(queuedScan.body)}`);
    const extraScan = await waitUntil(async () => {
      if (worker.exitCode !== null) throw fatal(`worker exited: ${worker.getLog()}`);
      const r = await api(ctx, recPath);
      return r.status === 200 && r.body?.status === 'ready' && r.body?.candidates?.length === 1 ? r.body : null;
    }, 30000, 250, `${item.label} scan did not find candidate`);
    const extra = extraScan.candidates[0];
    if (item.repacked) {
      assert(extra.identity === candidate.identity && extra.digest === repackedDigest, `repacked candidate=${JSON.stringify(extra)}`);
    } else {
      assert(extra.digest === candidate.digest && extra.identity === candidate.identity, `same-file candidate=${JSON.stringify(extra)}`);
      const badMapping = await api(ctx, eqPath, {
        method: 'POST', headers: { ...basePost, 'Content-Type': 'application/json', 'X-Ledger-Editorial-Mode': 'model' },
        body: JSON.stringify({ digest: extra.digest, identity: extra.identity, mapping: { GM: '910000000000000002', Player: '910000000000000001' } }),
      });
      assert(badMapping.status === 409 && badMapping.body?.error === 'state_unavailable', `${item.label} stale mapping=${badMapping.status} ${JSON.stringify(badMapping.body)}`);
    }
    const rejected = await api(ctx, eqPath, {
      method: 'POST', headers: { ...basePost, 'Content-Type': 'application/json', 'X-Ledger-Editorial-Mode': 'model' },
      body: JSON.stringify({ digest: extra.digest, identity: extra.identity, mapping: { GM: '910000000000000001', Player: '910000000000000002' } }),
    });
    assert(rejected.status === 409 && rejected.body?.error === 'recording_conflict', `${item.label} queue=${rejected.status} ${JSON.stringify(rejected.body)}`);
    assert(JSON.stringify(snap()) === JSON.stringify(baseline), `${item.label} changed managed vault/inbox inode, mode, path, or hash`);
  }
  const counts = psql(`select (select count(*) from editorial_run) || '|' || (select count(*) from editorial_recording)`);
  assert(counts === '1|1', `recording conflicts persisted state: ${counts}`);
  const spoolAfter = fs.lstatSync(spoolPath);
  assert(spoolAfter.isFile() && (spoolAfter.mode & 0o777) === 0o600 && spoolAfter.nlink === 1 && sha256(fs.readFileSync(spoolPath)) === candidate.digest, 'managed spool changed after conflict checks');
  const repackedSpoolPath = path.join(cfg.sandbox, 'managed-spool', `${repackedDigest}.zip`);
  const repackedSpool = fs.lstatSync(repackedSpoolPath);
  assert(repackedSpool.isFile() && (repackedSpool.mode & 0o777) === 0o600 && repackedSpool.nlink === 1 && sha256(fs.readFileSync(repackedSpoolPath)) === repackedDigest, 'repacked managed spool mismatch');
  psql(`update slot set start_at = case id
    when ${q(slotTwo)} then '2026-01-03T19:00:00Z'::timestamptz
    when ${q(slotThree)} then '2026-01-04T19:00:00Z'::timestamptz
    end
    where campaign_id = ${q(campaignId)} and id in (${q(slotTwo)}, ${q(slotThree)})`);
  pass('same ZIP and repacked recording ID rejected with recording_conflict; vault and inbox unchanged; no publication');
  await stop(worker);

  const policyPath = `/api/campaigns/${campaignId}/editorial/scan-policy`;
  const policy = ed.locator('.editorial-scan-policy');
  const policySummary = policy.locator('summary');
  await policySummary.click();
  const cutoffInput = policy.locator('input[type="date"]');
  await cutoffInput.waitFor({ state: 'visible', timeout: 10000 });
  const priorRevision = Number(psql(`select revision from campaign where id = ${q(campaignId)}`));
  await cutoffInput.fill('2026-01-02');
  const optIn = policy.locator('input[type="checkbox"]');
  await optIn.check();
  for (const width of [320, 390, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth), `managed policy viewport ${width} horizontal overflow`);
    const saveButton = policy.getByRole('button', { name: 'Save scan policy' });
    assert(await cutoffInput.isVisible() && await optIn.isVisible() && await saveButton.isVisible(), `managed policy viewport ${width} controls hidden`);
    await optIn.focus(); await page.keyboard.press('Shift+Tab'); await page.keyboard.press('Tab');
    assert(await optIn.evaluate((el) => el === document.activeElement && el.matches(':focus-visible') && getComputedStyle(el).outlineStyle !== 'none'), `managed policy viewport ${width} lacked visible keyboard focus`);
  }
  const [policyResp] = await Promise.all([
    page.waitForResponse((r) => r.url() === `${cfg.origin}${policyPath}` && r.request().method() === 'PUT'),
    policy.getByRole('button', { name: 'Save scan policy' }).click(),
  ]);
  assert(policyResp.status() === 200, `policy save status=${policyResp.status()}`);
  const savedPolicy = await policyResp.json();
  assert(savedPolicy.enabled === true && savedPolicy.cutoff === '2026-01-02T00:00:00Z' && savedPolicy.revision === priorRevision + 1, `saved policy=${JSON.stringify(savedPolicy)}`);
  await policy.getByText('Scheduled scans enabled and saved for this campaign.').waitFor({ timeout: 10000 });
  assert((await policy.textContent()).includes('Scheduled scans are enabled for this campaign at 03:00 UTC.'), 'policy enabled readback missing');
  pass('policy UI opt-in saved enabled cutoff and updated campaign revision');

  const stalePreviewCalls = providerCallCount();
  const stalePreviewResp = await ctx.request.fetch(previewUrl, { failOnStatusCode: false });
  assert(stalePreviewResp.status() === 409, `stale policy preview status=${stalePreviewResp.status()}`);
  assert((stalePreviewResp.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'stale policy preview missing no-store');
  const stalePreviewBody = await stalePreviewResp.json();
  assert(
    stalePreviewBody && typeof stalePreviewBody === 'object' && !Array.isArray(stalePreviewBody) &&
    Object.keys(stalePreviewBody).length === 1 && stalePreviewBody.error === 'stale_revision',
    'stale policy preview body mismatch',
  );
  assert(providerCallCount() === stalePreviewCalls, 'stale policy preview called model provider');
  pass('scan policy revision bump rejected previous ready preview 409 stale_revision exact body no-store without provider calls');

  const slotTwoRec = `/api/campaigns/${campaignId}/slots/${slotTwo}/editorial/recordings`;
  const slotTwoEq = `/api/campaigns/${campaignId}/slots/${slotTwo}/editorial`;
  const invalidated = await api(ctx, slotTwoRec);
  assert(invalidated.status === 200 && invalidated.body?.status === 'none' && !invalidated.body?.candidates?.length, `revision did not invalidate candidates: ${JSON.stringify(invalidated.body)}`);
  const oldCandidateQueue = await api(ctx, slotTwoEq, {
    method: 'POST', headers: { ...basePost, 'If-Match': `"${priorRevision + 1}"`, 'Content-Type': 'application/json', 'X-Ledger-Editorial-Mode': 'model' },
    body: selectionBody,
  });
  assert(oldCandidateQueue.status === 409 && oldCandidateQueue.body?.error === 'state_unavailable', `stale candidate queue=${oldCandidateQueue.status} ${JSON.stringify(oldCandidateQueue.body)}`);
  pass('changed campaign revision invalidated prior scan candidates');

  const [runResp] = await Promise.all([
    page.waitForResponse((r) => r.url() === `${cfg.origin}${policyPath}/run` && r.request().method() === 'POST'),
    policy.getByRole('button', { name: 'Find oldest eligible recording' }).click(),
  ]);
  assert(runResp.status() === 200, `manual scan status=${runResp.status()}`);
  const manualRun = await runResp.json();
  assert(manualRun.status === 'queued' && manualRun.slotId === slotTwo, `manual scan=${JSON.stringify(manualRun)}`);
  const runStatus = policy.locator('p[role="status"]').filter({ hasText: 'Scan status:' });
  await runStatus.waitFor({ timeout: 10000 });
  const runText = await runStatus.textContent();
  assert(runText.includes('Queued') && runText.includes('worker will check'), `manual scan status not visible: ${runText}`);
  pass('manual scanning status visible in browser policy UI');

  await page.reload({ waitUntil: 'domcontentloaded' });
  await page.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
  await ed.locator('.editorial-status').getByText('Ready', { exact: true }).waitFor({ timeout: 10000 });
  await policySummary.click();
  await cutoffInput.waitFor({ state: 'visible', timeout: 10000 });
  await waitUntil(async () => (await optIn.isChecked()) && (await cutoffInput.inputValue()) === '2026-01-02', 10000, 100, 'policy UI readback missing');
  assert((await policy.textContent()).includes('Scheduled scans are enabled for this campaign at 03:00 UTC.'), 'persisted policy UI readback missing');
  const policyGet = await api(ctx, policyPath);
  assert(policyGet.status === 200 && policyGet.body?.enabled === true && String(policyGet.body?.cutoff).startsWith('2026-01-02T00:00:00') && policyGet.body?.revision === priorRevision + 1, `policy GET readback=${JSON.stringify(policyGet.body)}`);
  pass('policy UI opt-in persisted enabled and cutoff readback after reload');

  const workerAuth = { Authorization: `Bearer ${process.env.LEDGER_WORKER_TOKEN}`, 'X-Ledger-Environment': process.env.LEDGER_ENV || tc.source.environment };
  const settleScan = async (id, attempt, result) => {
    const r = await fetch(`${cfg.origin}/api/worker/v1/editorial/scans/${id}/settle`, {
      method: 'POST', headers: { ...workerAuth, 'Content-Type': 'application/json' },
      body: JSON.stringify({ attempt, result }),
    });
    return { status: r.status, body: await r.json().catch(() => null) };
  };
  const noRecording = { candidates: [], reason: 'no_recording' };
  const firstClaimResp = await fetch(`${cfg.origin}/api/worker/v1/editorial/scans/claim`, { method: 'POST', headers: workerAuth });
  assert(firstClaimResp.status === 200, `scan claim status=${firstClaimResp.status}`);
  const firstClaim = await firstClaimResp.json();
  assert(firstClaim.slotId === slotTwo && firstClaim.revision === priorRevision + 1 && firstClaim.attempt === 1, `first scan claim=${JSON.stringify(firstClaim)}`);
  const wrongAttempt = await settleScan(firstClaim.id, firstClaim.attempt + 1, noRecording);
  assert(wrongAttempt.status === 409 && wrongAttempt.body?.error === 'stale_generation', `wrong scan attempt=${wrongAttempt.status} ${JSON.stringify(wrongAttempt.body)}`);
  psql(`update editorial_scan set deadline = clock_timestamp() - interval '1 second' where id = ${q(firstClaim.id)}`);
  const reclaimResp = await fetch(`${cfg.origin}/api/worker/v1/editorial/scans/claim`, { method: 'POST', headers: workerAuth });
  assert(reclaimResp.status === 200, `expired scan reclaim status=${reclaimResp.status}`);
  const reclaimed = await reclaimResp.json();
  assert(reclaimed.id === firstClaim.id && reclaimed.attempt === 2 && reclaimed.slotId === slotTwo, `reclaimed scan=${JSON.stringify(reclaimed)}`);
  const staleOld = await settleScan(firstClaim.id, firstClaim.attempt, noRecording);
  assert(staleOld.status === 409 && staleOld.body?.error === 'stale_generation', `stale scan attempt=${staleOld.status} ${JSON.stringify(staleOld.body)}`);
  const settled = await settleScan(firstClaim.id, reclaimed.attempt, noRecording);
  assert(settled.status === 204, `reclaimed scan settle=${settled.status} ${JSON.stringify(settled.body)}`);
  const scanRow = psql(`select state || '|' || attempt || '|' || coalesce(results->>'reason', '') from editorial_scan where id = ${q(firstClaim.id)}`);
  assert(scanRow === 'ready|2|no_recording', `reclaimed scan row=${scanRow}`);
  pass('scan lease rejected stale attempts; worker stopped; expired scan safely reclaimed attempt 2 and settled');

  await stop(provider);
  provider = await startModelProvider(providerLog);
  fs.writeFileSync(inboxZip, stopZipBytes);
  fs.chmodSync(inboxZip, 0o600);
  const stopBaseline = snap();
  const stopRevision = Number(psql(`select revision from campaign where id = ${q(campaignId)}`));
  const stopRecPath = `/api/campaigns/${campaignId}/slots/${slotStop}/editorial/recordings`;
  const stopEqPath = `/api/campaigns/${campaignId}/slots/${slotStop}/editorial`;
  worker = startWorker();
  const stopScanQueue = await api(ctx, stopRecPath, { method: 'POST', headers: { ...basePost, 'If-Match': `"${stopRevision}"` } });
  assert(stopScanQueue.status === 201 && stopScanQueue.body?.status === 'queued', `stop scan queue=${stopScanQueue.status} ${JSON.stringify(stopScanQueue.body)}`);
  const stopScan = await waitUntil(async () => {
    if (worker.exitCode !== null) throw fatal(`worker exited: ${worker.getLog()}`);
    const r = await api(ctx, stopRecPath);
    return r.status === 200 && r.body?.status === 'ready' && r.body?.candidates?.length === 1 ? r.body : null;
  }, 30000, 250, 'stop slot scan did not find distinct recording');
  const stopCandidate = stopScan.candidates[0];
  assert(stopCandidate.digest === stopDigest && stopCandidate.identity === stopIdentity, `stop candidate=${JSON.stringify(stopCandidate)}`);
  assert(stopCandidate.speakers?.length === 2, `stop candidate speakers=${JSON.stringify(stopCandidate.speakers)}`);
  const stopSpoolPath = path.join(cfg.sandbox, 'managed-spool', `${stopDigest}.zip`);
  const stopSpoolStat = fs.lstatSync(stopSpoolPath);
  assert(stopSpoolStat.isFile() && stopSpoolStat.nlink === 1 && (stopSpoolStat.mode & 0o777) === 0o600 && sha256(fs.readFileSync(stopSpoolPath)) === stopDigest, 'stop recording spool mismatch');
  const stopPage = await ctx.newPage();
  stopPage.setDefaultTimeout(10000);
  await stopPage.goto(`${cfg.origin}/schedule/${campaignId}`, { waitUntil: 'domcontentloaded' });
  await stopPage.getByRole('heading', { name: 'Managed Lanterns sessions' }).waitFor({ timeout: 10000 });
  const stopQueue = await api(ctx, stopEqPath, {
    method: 'POST',
    headers: { ...basePost, 'If-Match': `"${stopRevision}"`, 'Content-Type': 'application/json', 'X-Ledger-Editorial-Mode': 'model' },
    body: JSON.stringify({ digest: stopCandidate.digest, identity: stopCandidate.identity, mapping: { GM: '910000000000000001', Player: '910000000000000002' } }),
  });
  assert(stopQueue.status === 201 && stopQueue.body?.status === 'queued' && stopQueue.body?.mode === 'model' && stopQueue.body?.managed === true && /^[0-9a-f]{64}$/.test(stopQueue.body?.id || ''), `stop queue=${stopQueue.status} ${JSON.stringify(stopQueue.body)}`);
  const stopRunId = stopQueue.body.id;
  const stopRow = stopPage.locator('.schedule-row').filter({ has: stopPage.locator('.schedule-row-title', { hasText: /^Session 4\b/ }) });
  await stopRow.getByRole('button', { name: 'Private recap' }).click();
  const stopPanel = stopRow.locator('.editorial');
  await stopPanel.getByRole('heading', { name: 'Private editorial' }).waitFor({ timeout: 10000 });
  const stopStatus = stopPanel.locator('.editorial-status');
  await stopStatus.getByText('Running', { exact: true }).waitFor({ timeout: 10000 });
  const stopCalls = await waitUntil(() => {
    if (worker.exitCode !== null) throw fatal(`worker exited: ${worker.getLog()}`);
    const calls = providerCalls();
    return calls.length === 1 && calls[0].version.startsWith('whole-analysis') && calls[0].model === 'astra' && calls[0].effort === 'high' ? calls : null;
  }, 10000, 50, 'initial managed model call was not outstanding');
  const stopRunLive = psql(`select status || '|' || attempt || '|' || stop_requested || '|' || (deadline is null) from editorial_run where id = ${q(stopRunId)}`);
  assert(stopRunLive === 'running|1|false|false', `stop run was not live before Stop: ${stopRunLive}`);
  const [stopResp] = await Promise.all([
    stopPage.waitForResponse((r) => r.url() === `${cfg.origin}${stopEqPath}/stop` && r.request().method() === 'POST'),
    stopPanel.getByRole('button', { name: 'Stop processing' }).click(),
  ]);
  assert(stopResp.status() === 200, `stop response status=${stopResp.status()}`);
  const stopView = await stopResp.json();
  assert(stopView.id === stopRunId && stopView.status === 'running' && stopView.stopRequested === true && stopView.managed === true && stopView.mode === 'model', `stop view=${JSON.stringify(stopView)}`);
  const stopRequestedRow = psql(`select status || '|' || stop_requested || '|' || (deadline is null) from editorial_run where id = ${q(stopRunId)}`);
  assert(stopRequestedRow === 'running|true|false', `stop request DB row=${stopRequestedRow}`);
  await stopStatus.getByText('Stopping', { exact: true }).waitFor({ timeout: 10000 });
  assert((await stopStatus.textContent()).trim() === 'Status: Stopping', `stop status label=${await stopStatus.textContent()}`);
  const stopHint = stopPanel.locator('p[role="status"]').filter({ hasText: 'Stopping: stop is cooperative' });
  await stopHint.waitFor({ timeout: 10000 });
  const stopHintText = await stopHint.textContent();
  assert(stopHintText.includes('Stopping: stop is cooperative, so an in-flight model call may finish before the run stops. The run will not resume automatically.'), `stop hint=${stopHintText}`);
  assert(await stopPanel.getByRole('button', { name: 'Stop processing' }).isDisabled(), 'Stop processing button was not disabled after request');
  const settledStop = await waitUntil(async () => {
    if (worker.exitCode !== null) throw fatal(`worker exited: ${worker.getLog()}`);
    const r = await api(ctx, stopEqPath);
    return r.status === 200 && r.body?.id === stopRunId && r.body?.status === 'held' && r.body?.reason === 'uncertain' && r.body?.stopRequested === true && r.body?.managed === true && r.body?.resumeCheckpoint !== true ? r.body : null;
  }, 75000, 250, 'managed stop did not settle held/uncertain without resume checkpoint');
  assert(settledStop.mode === 'model', `settled stop mode=${settledStop.mode}`);
  const callsAfterStop = providerCalls();
  assert(callsAfterStop.length === stopCalls.length && JSON.stringify(callsAfterStop) === JSON.stringify(stopCalls), `subsequent model calls after stop: ${JSON.stringify(callsAfterStop)}`);
  await stopStatus.getByText('Held', { exact: true }).waitFor({ timeout: 10000 });
  const stopPanelText = await stopPanel.textContent();
  assert((await stopStatus.textContent()).trim() === 'Status: Held' && stopPanelText.includes('Held: uncertain state. The worker could not confirm the run. No publication occurred. Check the worker, then reload the latest campaign. Held recaps cannot be requeued in this slice.'), 'held/uncertain reason not visible in browser');
  assert((await stopPanel.getByRole('button', { name: 'Stop processing' }).count()) === 0, 'Stop button remained after settlement');
  assert((await stopPanel.getByRole('button', { name: 'Resume processing' }).count()) === 0, 'Resume processing offered for unsafe stopped checkpoint');
  await stopPage.close();
  const stopRowQuery = () => psql(`select status || '|' || attempt || '|' || coalesce(reason, '') || '|' || stop_requested || '|' || (deadline is null) || '|' || resume_requested || '|' || coalesce(input->>'resumeCheckpoint' = 'true', false) from editorial_run where id = ${q(stopRunId)}`);
  const stopRowDb = stopRowQuery();
  assert(stopRowDb === 'held|1|uncertain|true|true|false|false', `stopped run DB row=${stopRowDb}`);
  const stopRecordingDb = psql(`select digest || '|' || identity from editorial_recording where run_id = ${q(stopRunId)}`);
  assert(stopRecordingDb === `${stopDigest}|${stopIdentity}`, `stopped recording row=${stopRecordingDb}`);
  const stopStateDir = path.join(cfg.sandbox, 'model-state', stopRunId);
  const stopStateStat = fs.lstatSync(stopStateDir);
  assert(stopStateStat.isDirectory() && !stopStateStat.isSymbolicLink() && (stopStateStat.mode & 0o777) === 0o700, 'stop private state dir invalid');
  const stopResultPath = path.join(stopStateDir, 'result.json');
  const stopResultStat = fs.lstatSync(stopResultPath);
  assert(stopResultStat.isFile() && !stopResultStat.isSymbolicLink() && stopResultStat.nlink === 1 && (stopResultStat.mode & 0o777) === 0o600, 'stop private result file invalid');
  const savedStop = JSON.parse(fs.readFileSync(stopResultPath, 'utf8'));
  assert(savedStop.runId === stopRunId && savedStop.status === 'stopped' && savedStop.reason === 'Stopped by operator; resume to continue saved work', `saved stop result=${JSON.stringify({ runId: savedStop.runId, status: savedStop.status, reason: savedStop.reason })}`);
  assert(savedStop.stopUncertain !== true && savedStop.resumeAvailable !== true && !savedStop.stopResume && (savedStop.documents || []).length === 0, 'saved stopped run was uncertain, resumable, or had documents');
  assert(savedStop.modelReceipts?.length === 1 && savedStop.modelReceipts[0].elapsed_ms >= 30000, `saved stop receipts=${JSON.stringify(savedStop.modelReceipts)}`);
  assert(Array.isArray(savedStop.events) && savedStop.events.some((e) => e.stage === 'import') && savedStop.events.some((e) => e.stage === 'model usage') && savedStop.events.some((e) => e.stage === 'stopped'), 'saved stop checkpoint events missing');
  assert(JSON.stringify(snap()) === JSON.stringify(stopBaseline), 'stopped run changed managed vault or inbox');
  const stopPrivateMarkers = '(synthetic-loopback-secret|The lantern burned blue|The lantern burns blue|Beyond the Iron Door|rec-model-lantern-stop)';
  psql(`do $scan$
    declare r record; hits bigint;
    begin
      for r in select table_schema, table_name from information_schema.tables where table_schema = 'public' and table_type = 'BASE TABLE' loop
        execute format('select count(*) from %I.%I t where row_to_json(t)::text ~* %L', r.table_schema, r.table_name, ${q(stopPrivateMarkers)}) into hits;
        if hits > 0 then raise exception 'private state in %', r.table_name; end if;
      end loop;
    end $scan$;`);
  const stopResume = await api(ctx, `${stopEqPath}/resume`, {
    method: 'POST',
    headers: { ...basePost, 'If-Match': `"${stopRevision}"`, 'Content-Type': 'application/json', 'X-Ledger-Editorial-Mode': 'model' },
    body: JSON.stringify({ attempt: 1 }),
  });
  assert(stopResume.status === 409 && stopResume.body?.error === 'conflict', `unsafe stop resume accepted=${stopResume.status} ${JSON.stringify(stopResume.body)}`);
  assert(stopRowQuery() === 'held|1|uncertain|true|true|false|false', 'refused resume mutated stopped run');
  await stop(worker);
  const stopClaim = await fetch(`${cfg.origin}/api/worker/v1/editorial/claim`, { method: 'POST', headers: { ...workerAuth, 'X-Ledger-Editorial-Managed': '1' } });
  assert(stopClaim.status === 204, `stopped run direct claim status=${stopClaim.status}`);
  assert(stopRowQuery() === 'held|1|uncertain|true|true|false|false', 'stopped run was requeued by direct claim');
  assert(providerCalls().length === stopCalls.length, 'stopped run replayed model call on direct claim');
  worker = startWorker();
  await sleep(1500);
  assert(worker.exitCode === null, `restarted worker exited: ${worker.getLog()}`);
  const stopAfterReconnect = await api(ctx, stopEqPath);
  assert(stopAfterReconnect.status === 200 && stopAfterReconnect.body?.id === stopRunId && stopAfterReconnect.body?.status === 'held' && stopAfterReconnect.body?.reason === 'uncertain' && stopAfterReconnect.body?.stopRequested === true && stopAfterReconnect.body?.resumeCheckpoint !== true, `stopped run changed on reconnect=${JSON.stringify(stopAfterReconnect.body)}`);
  const callsAfterReconnect = providerCalls();
  assert(callsAfterReconnect.length === stopCalls.length && JSON.stringify(callsAfterReconnect) === JSON.stringify(stopCalls), 'model calls replayed on reconnect');
  assert(stopRowQuery() === 'held|1|uncertain|true|true|false|false', 'reconnect changed stopped run DB row');
  assert(JSON.stringify(snap()) === JSON.stringify(stopBaseline), 'reconnect changed managed vault or inbox');
  pass('managed cooperative Stop via browser finished in-flight call, settled held/uncertain without replay, refused unsafe resume, and preserved private checkpoint on reconnect');

  const baselineCalls = calls, baselineFull = saved.documents.find((d) => d.kind === 'full'), baselineReceipts = saved.modelReceipts;
  assert(baselineFull?.state === 'accepted' && baselineFull.text && Number.isInteger(baselineFull.revision) && baselineFull.review && Array.isArray(baselineReceipts) && baselineReceipts.length === baselineCalls.length, 'baseline managed full or receipts unavailable');
  const compressorIndex = baselineCalls.findIndex((c) => c.version.startsWith('compressor'));
  assert(compressorIndex >= 0 && compressorIndex + 1 < baselineCalls.length, 'baseline missing compressor or suffix');
  const prefixCalls = baselineCalls.slice(0, compressorIndex + 1), suffixCalls = baselineCalls.slice(compressorIndex + 1);
  const slotResume = 'managed-slot-resume';
  psql(`insert into slot (campaign_id, id, number, date, start_at, duration_minutes, m1_manual, timezone) values (${q(campaignId)}, ${q(slotResume)}, 5, '2026-01-06', '2026-01-06T19:00:00Z', 30, false, 'UTC');`);
  const resumeZipAbs = rewriteFixture('resume.zip', 'rec-model-lantern-resume', '2026-01-06T19:00:00Z');
  const resumeZipBytes = fs.readFileSync(resumeZipAbs), resumeDigest = sha256(resumeZipBytes), resumeIdentity = sha256('rec-model-lantern-resume');
  assert(resumeDigest !== fixtureDigest && resumeDigest !== repackedDigest && resumeDigest !== stopDigest && resumeDigest !== otherDigest && resumeIdentity !== fixtureIdentity && resumeIdentity !== stopIdentity && resumeIdentity !== otherIdentity, 'safe resume fixture was not distinct');
  const releaseFile = path.join(cfg.sandbox, 'managed-safe-release');
  fs.rmSync(releaseFile, { force: true });
  await stop(provider);
  provider = await startModelProvider(providerLog, '0', { MODEL_TEST_RELEASE_FILE: releaseFile });
  fs.writeFileSync(inboxZip, resumeZipBytes);
  fs.chmodSync(inboxZip, 0o600);
  const safeBaseline = snap(), safeRevision = Number(psql(`select revision from campaign where id = ${q(campaignId)}`));
  const safeRecPath = `/api/campaigns/${campaignId}/slots/${slotResume}/editorial/recordings`;
  const safeEqPath = `/api/campaigns/${campaignId}/slots/${slotResume}/editorial`;
  const safePreviewUrl = `${cfg.origin}${safeEqPath}/preview`;
  const sqliteRun = (runId) => {
    const script = 'import sqlite3, sys\nfrom pathlib import Path\nc = sqlite3.connect(Path(sys.argv[1]).as_uri() + "?mode=ro", uri=True)\ntry:\n    print(c.execute("select cast(body as text) from runs where id = ?", (sys.argv[2],)).fetchone()[0])\nfinally:\n    c.close()\n';
    const r = spawnSync('python3', ['-c', script, path.join(cfg.sandbox, 'model-state', runId, 'chronicler.sqlite'), runId], { encoding: 'utf8' });
    assert(r.status === 0, 'worker SQLite read-only query failed');
    return JSON.parse(r.stdout);
  };
  const alive = () => { if (worker.exitCode !== null) throw fatal(`worker exited: ${worker.getLog()}`); };
  const safeScanQueue = await api(ctx, safeRecPath, { method: 'POST', headers: { ...basePost, 'If-Match': `"${safeRevision}"` } });
  assert(safeScanQueue.status === 201 && safeScanQueue.body?.status === 'queued', 'safe scan queue rejected');
  const safeScan = await waitUntil(async () => {
    alive();
    const r = await api(ctx, safeRecPath);
    if (r.body?.status === 'held') throw fatal(`safe scan held: ${r.body.reason}`);
    return r.status === 200 && r.body?.status === 'ready' && r.body?.candidates?.length === 1 ? r.body : null;
  }, 30000, 250, 'safe scan did not find recording');
  const safeCandidate = safeScan.candidates[0];
  assert(safeCandidate.digest === resumeDigest && safeCandidate.identity === resumeIdentity, 'safe candidate mismatch');
  const safeQueue = await api(ctx, safeEqPath, { method: 'POST', headers: { ...basePost, 'If-Match': `"${safeRevision}"`, 'Content-Type': 'application/json', 'X-Ledger-Editorial-Mode': 'model' }, body: JSON.stringify({ digest: safeCandidate.digest, identity: safeCandidate.identity, mapping: { GM: '910000000000000001', Player: '910000000000000002' } }) });
  assert(safeQueue.status === 201 && safeQueue.body?.status === 'queued' && safeQueue.body?.mode === 'model' && safeQueue.body?.managed === true && /^[0-9a-f]{64}$/.test(safeQueue.body?.id || ''), 'safe queue rejected');
  const safeRunId = safeQueue.body.id;
  const safePage = await ctx.newPage(); safePage.setDefaultTimeout(10000);
  await safePage.goto(`${cfg.origin}/schedule/${campaignId}`, { waitUntil: 'domcontentloaded' });
  await safePage.getByRole('heading', { name: 'Managed Lanterns sessions' }).waitFor({ timeout: 10000 });
  const safePanel = await openSlot(safePage, 5), safeStatus = safePanel.locator('.editorial-status');
  await safeStatus.getByText('Running', { exact: true }).waitFor({ timeout: 10000 });
  const pausedCalls = await waitUntil(async () => {
    alive();
    const r = await api(ctx, safeEqPath);
    if (r.body?.status === 'held') throw fatal(`safe run held before Stop: ${r.body.reason}${localModelFailure(safeRunId)}`);
    const now = providerCalls();
    return now.length === prefixCalls.length && now.at(-1)?.version.startsWith('compressor') && now.at(-1)?.model === 'sol' ? now : null;
  }, 30000, 50, 'safe run did not reach gated compressor');
  deepEqual(pausedCalls, prefixCalls, 'safe provider prefix differed from baseline');
  const [safeStopResp] = await Promise.all([safePage.waitForResponse((r) => r.url() === `${cfg.origin}${safeEqPath}/stop` && r.request().method() === 'POST'), safePanel.getByRole('button', { name: 'Stop processing' }).click()]);
  assert(safeStopResp.status() === 200, 'safe stop status');
  const safeStopView = await safeStopResp.json();
  assert(safeStopView.id === safeRunId && safeStopView.status === 'running' && safeStopView.stopRequested === true && safeStopView.managed === true && safeStopView.mode === 'model', 'safe stop view mismatch');
  await safeStatus.getByText('Stopping', { exact: true }).waitFor({ timeout: 10000 });
  assert(await safePanel.getByRole('button', { name: 'Stop processing' }).isDisabled(), 'safe Stop button not disabled');
  await waitUntil(async () => {
    alive();
    const r = await api(ctx, safeEqPath);
    if (r.body?.status === 'held') throw fatal(`safe run held before release: ${r.body.reason}${localModelFailure(safeRunId)}`);
    return sqliteRun(safeRunId)?.status === 'stopping';
  }, 20000, 100, 'worker SQLite did not record stopping');
  fs.writeFileSync(releaseFile, 'release\n', { mode: 0o600 });
  const settledSafe = await waitUntil(async () => {
    alive();
    const r = await api(ctx, safeEqPath);
    if (r.body?.status === 'held' && r.body?.reason !== 'stopped') throw fatal(`safe stop held: ${r.body.reason}${localModelFailure(safeRunId)}`);
    return r.status === 200 && r.body?.id === safeRunId && r.body?.status === 'held' && r.body?.reason === 'stopped' ? r.body : null;
  }, 30000, 250, 'safe stopped run did not settle held/stopped');
  deepEqual(settledSafe, { id: safeRunId, status: 'held', mode: 'model', managed: true, reason: 'stopped', stopRequested: true, resumeRequested: false, resumeCheckpoint: true, attempt: 1 }, 'safe stopped view mismatch');
  deepEqual(providerCalls(), prefixCalls, 'safe stop changed provider prefix');
  const stoppedResultPath = path.join(cfg.sandbox, 'model-state', safeRunId, 'result.json');
  const stoppedResultText = fs.readFileSync(stoppedResultPath, 'utf8'), stoppedResult = JSON.parse(stoppedResultText);
  assert(stoppedResult.runId === safeRunId && stoppedResult.status === 'stopped' && stoppedResult.stopUncertain !== true && stoppedResult.resumeAvailable === true && /^[0-9a-f]{64}$/.test(stoppedResult.modelRevision || '') && stoppedResult.modelRevision === saved.modelRevision, 'safe stopped result mismatch');
  assert(Array.isArray(stoppedResult.receipts) && stoppedResult.receipts.length === 0 && stoppedResult.documents?.length === 1 && stoppedResult.documents[0].kind === 'full' && stoppedResult.documents[0].state === 'accepted', 'safe stopped result checkpoint mismatch');
  const stoppedFull = stoppedResult.documents[0];
  const fullDoc = (d) => ({ text: d.text, revision: d.revision, state: d.state, review: d.review });
  deepEqual(fullDoc(stoppedFull), fullDoc(baselineFull), 'safe stopped full changed from baseline');
  const receiptKey = (r) => [r.document_kind || '', r.operation || '', r.prompt_version, r.model, r.reasoning_effort || '', r.temperature ?? null];
  const prefixReceipts = stoppedResult.modelReceipts;
  assert(Array.isArray(prefixReceipts) && prefixReceipts.length === prefixCalls.length && prefixReceipts.at(-1)?.operation === 'compression', 'safe stopped receipts mismatch');
  deepEqual(prefixReceipts.map(receiptKey), baselineReceipts.slice(0, prefixReceipts.length).map(receiptKey), 'safe stopped receipt prefix differs from baseline');
  const heldPreview = await ctx.request.fetch(safePreviewUrl, { failOnStatusCode: false }), heldPreviewBody = await heldPreview.json().catch(() => null);
  assert(heldPreview.status() === 409 && heldPreviewBody?.error === 'state_unavailable' && (heldPreview.headers()['cache-control'] || '').toLowerCase().includes('no-store') && providerCallCount() === prefixCalls.length, 'safe held preview not denied no-store without provider calls');
  await stop(worker);
  const idleClaim = await fetch(`${cfg.origin}/api/worker/v1/editorial/claim`, { method: 'POST', headers: { ...workerAuth, 'X-Ledger-Editorial-Managed': '1' } });
  assert(idleClaim.status === 204, 'safe stopped run was claimable without resume');
  worker = startWorker(); await sleep(1500);
  if (worker.exitCode !== null) throw fatal(`restarted worker exited: ${worker.getLog()}`);
  deepEqual((await api(ctx, safeEqPath)).body, settledSafe, 'reconnect changed stopped run'); deepEqual(providerCalls(), prefixCalls, 'reconnect replayed model calls');
  await safePage.reload({ waitUntil: 'domcontentloaded' }); await safePage.getByRole('heading', { name: 'Managed Lanterns sessions' }).waitFor({ timeout: 10000 });
  const safePanelReload = await openSlot(safePage, 5), safeStatusReload = safePanelReload.locator('.editorial-status');
  await safeStatusReload.getByText('Held', { exact: true }).waitFor({ timeout: 10000 });
  const resumeButton = safePanelReload.getByRole('button', { name: 'Resume processing' });
  await resumeButton.waitFor({ timeout: 10000 });
  assert(await resumeButton.isEnabled(), 'Resume processing button unavailable after reload');
  deepEqual((await api(ctx, safeEqPath)).body, settledSafe, 'reload changed stopped run'); deepEqual(providerCalls(), prefixCalls, 'reload replayed model calls');
  const [resumeResp] = await Promise.all([safePage.waitForResponse((r) => r.url() === `${cfg.origin}${safeEqPath}/resume` && r.request().method() === 'POST'), resumeButton.click()]);
  assert(resumeResp.status() === 200, 'safe resume status');
  assert(resumeResp.request().postDataJSON()?.attempt === 1, 'safe resume request did not target attempt 1');
  deepEqual(await resumeResp.json(), { id: safeRunId, status: 'held', mode: 'model', managed: true, reason: 'stopped', stopRequested: true, resumeRequested: true, resumeCheckpoint: true, attempt: 1 }, 'safe resume acceptance mismatch');
  const resumedReady = await waitUntil(async () => {
    alive();
    const r = await api(ctx, safeEqPath);
    if (r.body?.status === 'held' && r.body?.resumeRequested !== true) throw fatal(`safe resume held: ${r.body.reason}${localModelFailure(safeRunId)}`);
    return r.status === 200 && r.body?.id === safeRunId && r.body?.status === 'ready' && r.body?.attempt === 2 && r.body?.managed === true && r.body?.mode === 'model' ? r.body : null;
  }, 75000, 250, 'safe resume did not settle ready attempt 2');
  assert(resumedReady.resumeRequested === false && resumedReady.resumeCheckpoint === false && !resumedReady.stopRequested, 'safe ready flags mismatch');
  await safeStatusReload.getByText('Ready', { exact: true }).waitFor({ timeout: 10000 });
  const [safePreviewResp] = await Promise.all([safePage.waitForResponse((x) => x.url() === safePreviewUrl && x.request().method() === 'GET'), safePanelReload.getByRole('button', { name: 'Show private recap' }).click()]);
  assert(safePreviewResp.status() === 200, 'safe preview status');
  assert((safePreviewResp.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'safe preview missing no-store');
  const safeEdition = JSON.parse(await safePreviewResp.text()); await safePanelReload.getByRole('heading', { name: 'Private recap draft' }).waitFor({ timeout: 10000 });
  const result2Path = path.join(cfg.sandbox, 'model-state', safeRunId, 'result-2.json');
  assert(fs.readFileSync(stoppedResultPath, 'utf8') === stoppedResultText, 'resume changed stopped attempt result');
  const resumedResult = JSON.parse(fs.readFileSync(result2Path, 'utf8'));
  assert(resumedResult.runId === safeRunId && resumedResult.status === 'review' && !resumedResult.stopUncertain && !resumedResult.resumeAvailable && resumedResult.modelRevision === stoppedResult.modelRevision && resumedResult.modelRevision === saved.modelRevision, 'resumed result state or model revision mismatch');
  assert(Array.isArray(resumedResult.receipts) && resumedResult.receipts.length === 0, 'resumed result had release receipts');
  assert(resumedResult.documents?.length === 6 && kinds.every((kind) => resumedResult.documents.some((d) => d.kind === kind)), 'resumed result missing six formats');
  const resumedFull = resumedResult.documents.find((d) => d.kind === 'full');
  deepEqual(fullDoc(resumedFull), fullDoc(stoppedFull), 'resumed full changed stopped checkpoint');
  deepEqual(fullDoc(resumedFull), fullDoc(baselineFull), 'resumed full differs from baseline');
  const previewDocs = (safeEdition.documents || []).map((d) => ({ kind: d.kind, text: d.draft, revision: d.revision, state: d.state, review: d.review }));
  deepEqual(previewDocs, resumedResult.documents.map((d) => ({ kind: d.kind, text: d.text, revision: d.revision, state: d.state, review: d.review })), 'safe preview documents did not match worker checkpoint');
  const finalCalls = providerCalls(), callKey = (c) => [c.version, c.model, c.effort, c.temperature ?? null];
  assert(finalCalls.length === baselineCalls.length && finalCalls.length === prefixCalls.length + suffixCalls.length, 'resumed provider call count mismatch');
  deepEqual(finalCalls.slice(0, prefixCalls.length), prefixCalls, 'resumed provider prefix changed'); deepEqual(finalCalls.slice(prefixCalls.length).map(callKey).sort(), suffixCalls.map(callKey).sort(), 'resumed provider suffix differed from baseline');
  const resumedReceipts = resumedResult.modelReceipts;
  assert(Array.isArray(resumedReceipts) && resumedReceipts.length === finalCalls.length, 'resumed receipts length mismatch');
  deepEqual(resumedReceipts.slice(0, prefixReceipts.length), prefixReceipts, 'resumed prefix receipts changed');
  deepEqual(resumedReceipts.slice(prefixReceipts.length).map(receiptKey).sort(), baselineReceipts.slice(prefixReceipts.length).map(receiptKey).sort(), 'resumed remaining receipts differed from baseline');
  assert(sha256(fs.readFileSync(path.join(cfg.sandbox, 'model-state', safeRunId, `${safeRunId}.zip`))) === resumeDigest, 'safe staged archive digest changed');
  assert(psql(`select digest || '|' || identity from editorial_recording where run_id = ${q(safeRunId)}`) === `${resumeDigest}|${resumeIdentity}`, 'safe recording binding changed');
  deepEqual(snap(), safeBaseline, 'safe run changed managed vault or inbox');
  await safePage.close();
  pass('managed browser safe Stop and Resume preserved checkpoint, receipts, source, baseline calls/routes, and served no-store six-document preview without publication');

  {
  const modelBaseline = snap();
  const callsBeforeModel = providerCallCount();
  const syntheticWritingModel = 'synthetic-freeform-writing-7f3a';
  const syntheticAnalysisModel = 'synthetic-freeform-analysis-9c2e';
  const modelsPath = path.join(cfg.sandbox, modelsRel);
  const parseModelsToml = (file) => {
    const script =
      'import json, sys, tomllib\n' +
      'with open(sys.argv[1], "rb") as f:\n' +
      '    print(json.dumps(tomllib.load(f), sort_keys=True))\n';
    const out = spawnSync('python3', ['-c', script, file], { encoding: 'utf8' });
    assert(out.status === 0, `models config parse failed: ${out.stderr}`);
    return JSON.parse(out.stdout);
  };
  const stripEmptyConfig = (value) => {
    if (Array.isArray(value)) return value.map(stripEmptyConfig);
    if (value && typeof value === 'object') {
      const out = {};
      for (const [key, item] of Object.entries(value)) {
        const next = stripEmptyConfig(item);
        if (next && typeof next === 'object' && !Array.isArray(next) && Object.keys(next).length === 0) continue;
        out[key] = next;
      }
      return out;
    }
    return value;
  };
  const assertViewShape = (view, editable, label) => {
    const top = ['analysisReview', 'creativeDrafting', 'revision', 'writing'];
    if (editable === true) top.push('editable');
    deepEqual(Object.keys(view || {}).sort(), top.sort(), `${label} view keys=${JSON.stringify(Object.keys(view || {}).sort())}`);
    if (editable === true) assert(view.editable === true, `${label} editable=${view.editable}`);
    else assert(!Object.prototype.hasOwnProperty.call(view || {}, 'editable'), `${label} exposed editable=${view?.editable}`);
    deepEqual(Object.keys(view?.writing || {}).sort(), ['model', 'reasoningEffort'], `${label} writing keys`);
    deepEqual(Object.keys(view?.analysisReview || {}).sort(), ['model', 'reasoningEffort'], `${label} analysisReview keys`);
    deepEqual(Object.keys(view?.creativeDrafting || {}).sort(), ['reasoningEffort', 'temperature'], `${label} creativeDrafting keys`);
    assert(/^[0-9a-f]{64}$/.test(view?.revision || ''), `${label} revision=${view?.revision}`);
  };
  const assertNoModelSecrets = (text, label) => {
    assert(
      !text.includes(endpoint) &&
        !text.includes('chat/completions') &&
        !text.includes(modelsRel) &&
        !text.includes('synthetic-loopback-secret') &&
        !text.includes('LEDGER_TEST_MODEL_KEY') &&
        !text.includes('credential_env') &&
        !text.includes('credential_file'),
      `${label} leaked endpoint, path, or credential field`,
    );
  };
  const assertEffortFit = async (routed, label) => {
    const result = await routed.evaluate((el) => {
      const viewportWidth = window.innerWidth;
      const nodes = [el, ...el.querySelectorAll('*')];
      for (const node of nodes) {
        if (node.closest('option')) continue;
        for (const rect of [...node.getClientRects()]) {
          if (rect.width > 0 && (rect.left < -0.5 || rect.right > viewportWidth + 0.5)) {
            return {
              ok: false,
              node: node.tagName,
              cls: String(node.className || ''),
              left: rect.left,
              right: rect.right,
              viewportWidth,
            };
          }
        }
      }
      const section = el.getBoundingClientRect();
      return {
        ok:
          document.documentElement.scrollWidth <= document.documentElement.clientWidth &&
          section.left >= -0.5 &&
          section.right <= viewportWidth + 0.5 &&
          el.scrollWidth <= el.clientWidth + 1,
        docWidth: document.documentElement.scrollWidth,
        clientWidth: document.documentElement.clientWidth,
        sectionLeft: section.left,
        sectionRight: section.right,
        sectionScroll: el.scrollWidth,
        sectionClient: el.clientWidth,
        viewportWidth,
      };
    });
    assert(result.ok, `${label} CSS fit failed: ${JSON.stringify(result)}`);
  };
  const assertVisibleKeyboardFocus = async (locator, label) => {
    await locator.evaluate((el) => el.focus());
    await page.keyboard.press('Shift+Tab');
    await page.keyboard.press('Tab');
    assert(
      await locator.evaluate(
        (el) =>
          el === document.activeElement &&
          el.matches(':focus-visible') &&
          getComputedStyle(el).outlineStyle !== 'none' &&
          parseFloat(getComputedStyle(el).outlineWidth) > 0,
      ),
      `${label} lacked visible keyboard focus`,
    );
  };

  await page.bringToFront();
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.reload({ waitUntil: 'domcontentloaded' });
  await page.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
  await ed.locator('.editorial-status').getByText('Ready', { exact: true }).waitFor({ timeout: 10000 });
  const [preOptResp] = await Promise.all([
    page.waitForResponse((r) => r.url() === `${cfg.origin}${modelViewPath}` && r.request().method() === 'GET'),
    ed.getByRole('button', { name: 'Show approved model routing' }).click(),
  ]);
  assert(preOptResp.status() === 200, `pre-opt model routing status=${preOptResp.status()}`);
  assert((preOptResp.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'pre-opt model routing missing no-store');
  const preOptText = await preOptResp.text();
  assertNoModelSecrets(preOptText, 'pre-opt model routing');
  const preOptView = JSON.parse(preOptText);
  assertViewShape(preOptView, null, 'pre-opt model routing');
  assert(
    preOptView.writing.reasoningEffort === 'high' &&
      preOptView.analysisReview.reasoningEffort === 'high' &&
      preOptView.creativeDrafting.reasoningEffort === '' &&
      preOptView.creativeDrafting.temperature === 0.8,
    `pre-opt model routing view=${preOptText}`,
  );
  let routed = ed.locator('section.editorial-preview').filter({ hasText: 'Approved model routing' });
  await routed.getByRole('heading', { name: 'Approved model routing' }).waitFor({ timeout: 10000 });
  await routed.getByText('Read-only routing from the assigned worker.', { exact: false }).waitFor({ timeout: 10000 });
  assert(
    (await routed.locator('select').count()) === 0 &&
      (await routed.locator('input').count()) === 0 &&
      (await routed.getByRole('button', { name: 'Apply effort changes' }).count()) === 0,
    'pre-opt model routing exposed edit controls',
  );
  await stop(worker);
  psql(`update worker set last_seen = clock_timestamp() - interval '9 seconds' where id = 'fixture-worker'`);
  worker = startWorker({ LEDGER_EDITORIAL_MODEL_SETTINGS: '1' });
  await waitUntil(
    () => {
      if (worker.exitCode !== null) throw fatal(`opted-in worker exited: ${worker.getLog()}`);
      return psql(`select last_seen > clock_timestamp() - interval '8 seconds' from worker where id = 'fixture-worker'`) === 't';
    },
    10000,
    100,
    'opted-in managed worker heartbeat',
  );
  assert(providerCallCount() === callsBeforeModel, 'pre-opt model routing called model provider');
  pass('model routing stayed read-only without edit controls before opt-in; opted-in real worker heartbeat did not call model provider');

  await page.reload({ waitUntil: 'domcontentloaded' });
  await page.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
  await ed.locator('.editorial-status').getByText('Ready', { exact: true }).waitFor({ timeout: 10000 });
  const modelsBeforeRaw = fs.readFileSync(modelsPath);
  const modelsBefore = parseModelsToml(modelsPath);
  const beforeStat = fs.lstatSync(modelsPath);
  assert(
    modelsBefore.models?.writing?.reasoning_effort === 'high' &&
      modelsBefore.models?.analysis_review?.reasoning_effort === 'high' &&
      modelsBefore.writer === undefined &&
      modelsBefore.reviewer === undefined &&
      (modelsBefore.creative_drafting?.reasoning_effort ?? '') === '',
    `unexpected initial model config: ${JSON.stringify(modelsBefore)}`,
  );
  const [optInResp] = await Promise.all([
    page.waitForResponse((r) => r.url() === `${cfg.origin}${modelViewPath}` && r.request().method() === 'GET'),
    ed.getByRole('button', { name: 'Show approved model routing' }).click(),
  ]);
  assert(optInResp.status() === 200, `opt-in model routing status=${optInResp.status()}`);
  assert((optInResp.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'opt-in model routing missing no-store');
  const optInText = await optInResp.text();
  assertNoModelSecrets(optInText, 'opt-in model routing');
  const initialView = JSON.parse(optInText);
  assertViewShape(initialView, true, 'opt-in model routing');
  assert(
    initialView.writing.model === 'sol' &&
      initialView.writing.reasoningEffort === 'high' &&
      initialView.analysisReview.model === 'astra' &&
      initialView.analysisReview.reasoningEffort === 'high' &&
      initialView.creativeDrafting.reasoningEffort === '' &&
      initialView.creativeDrafting.temperature === 0.8,
    `opt-in model routing view=${optInText}`,
  );
  assert(initialView.revision === sha256(modelsBeforeRaw), 'opt-in model routing revision did not match current config bytes');
  routed = ed.locator('section.editorial-preview').filter({ hasText: 'Approved model routing' });
  await routed.getByRole('heading', { name: 'Approved model routing' }).waitFor({ timeout: 10000 });
  const modelForm = routed.getByRole('form', { name: 'Model name and reasoning effort form' });
  await modelForm.waitFor({ timeout: 10000 });
  const writingModelInput = modelForm.getByLabel('Writing model', { exact: true });
  const analysisModelInput = modelForm.getByLabel('Analysis & review model', { exact: true });
  const writingSelect = modelForm.getByLabel('Writing reasoning effort', { exact: true });
  const analysisSelect = modelForm.getByLabel('Analysis & review reasoning effort', { exact: true });
  const creativeSelect = modelForm.getByLabel('Creative drafting reasoning effort', { exact: true });
  await writingModelInput.waitFor({ timeout: 10000 });
  assert(
    (await modelForm.locator('select').count()) === 3 &&
      (await modelForm.locator('input').count()) === 2 &&
      (await modelForm.getByRole('group', { name: 'Model name controls' }).count()) === 1 &&
      (await modelForm.getByRole('group', { name: 'Reasoning effort controls' }).count()) === 1,
    'opt-in model routing exposed unexpected fields or missing free-form model controls',
  );
  assert(
    (await writingModelInput.inputValue()) === 'sol' &&
      (await analysisModelInput.inputValue()) === 'astra' &&
      (await writingModelInput.getAttribute('maxlength')) === '200' &&
      (await analysisModelInput.getAttribute('maxlength')) === '200' &&
      (await writingModelInput.getAttribute('autocomplete')) === 'off' &&
      (await analysisModelInput.getAttribute('autocapitalize')) === 'none' &&
      (await writingModelInput.getAttribute('spellcheck')) === 'false' &&
      (await analysisModelInput.getAttribute('spellcheck')) === 'false',
    'opt-in free-form model inputs did not match current view or attributes',
  );
  assert(
    (await writingSelect.inputValue()) === 'high' &&
      (await analysisSelect.inputValue()) === 'high' &&
      (await creativeSelect.inputValue()) === '',
    'opt-in model routing select presets did not match current view',
  );
  await routed
    .getByText(
      'Model names and reasoning effort changes apply globally to future runs on the assigned worker. Enter exact model names; no approved model list is used, and no endpoints, prompts or credentials are shown.',
      { exact: true },
    )
    .waitFor({ timeout: 10000 });
  await routed.getByText('No model or reasoning effort changes to apply.', { exact: true }).waitFor({ timeout: 10000 });
  const submitButton = modelForm.locator('button[type="submit"]');
  assert(
    (await submitButton.isDisabled()) && (await submitButton.textContent()).trim() === 'Apply effort changes',
    'Apply effort changes enabled before model or effort change',
  );
  for (const width of [320, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    await assertEffortFit(routed, `opt-in model routing ${width}px`);
    await assertVisibleKeyboardFocus(writingModelInput, `opt-in model routing ${width}px writing model input`);
    await assertVisibleKeyboardFocus(writingSelect, `opt-in model routing ${width}px writing select`);
  }

  await writingModelInput.fill(` ${syntheticWritingModel} `);
  await waitUntil(
    async () =>
      (await submitButton.isEnabled()) &&
      (await submitButton.textContent()).trim() === 'Apply model and effort changes',
    5000,
    50,
    'Apply model and effort changes did not enable for invalid free-form model name',
  );
  await submitButton.click();
  await routed
    .getByText(
      'Enter exact writing and analysis & review model names without leading or trailing spaces (up to 200 characters).',
      { exact: true },
    )
    .waitFor({ timeout: 5000 });
  assert(
    (await routed.locator('.confirm-box').count()) === 0,
    'invalid free-form model name opened confirmation',
  );

  await writingModelInput.fill(syntheticWritingModel);
  await analysisModelInput.fill(syntheticAnalysisModel);
  await writingSelect.selectOption('low');
  await analysisSelect.selectOption('medium');
  await creativeSelect.selectOption('high');
  await waitUntil(
    async () =>
      (await submitButton.isEnabled()) &&
      (await submitButton.textContent()).trim() === 'Apply model and effort changes',
    5000,
    50,
    'Apply model and effort changes did not enable after changing free-form names and presets',
  );
  await submitButton.click();
  const confirmGroup = routed.getByRole('group', { name: 'Confirm model and effort change' });
  await confirmGroup.waitFor({ state: 'visible', timeout: 5000 });
  const confirmButton = confirmGroup.getByRole('button', { name: 'Confirm apply globally' });
  await confirmButton.waitFor({ timeout: 5000 });
  for (const width of [320, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    await assertEffortFit(routed, `model effort confirmation ${width}px`);
    await assertVisibleKeyboardFocus(confirmButton, `model effort confirmation ${width}px confirm button`);
  }
  const expectedChange = {
    revision: initialView.revision,
    writingModel: syntheticWritingModel,
    writingEffort: 'low',
    analysisReviewModel: syntheticAnalysisModel,
    analysisReviewEffort: 'medium',
    creativeEffort: 'high',
  };
  const [putResp] = await Promise.all([
    page.waitForResponse((r) => r.url() === `${cfg.origin}${modelViewPath}` && r.request().method() === 'PUT'),
    confirmButton.click(),
  ]);
  assert(putResp.status() === 200, `model settings PUT status=${putResp.status()}`);
  assert((putResp.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'model settings PUT missing no-store');
  const putReq = putResp.request();
  const putBody = putReq.postDataJSON();
  deepEqual(putBody, expectedChange, `model settings PUT body=${JSON.stringify(putBody)}`);
  assert((putReq.headers()['x-csrf-token'] || '') === csrf, 'model settings PUT omitted operator CSRF');
  const updatedText = await putResp.text();
  assertNoModelSecrets(updatedText, 'model settings PUT');
  const updatedView = JSON.parse(updatedText);
  assertViewShape(updatedView, true, 'model settings PUT');
  assert(
    updatedView.revision !== initialView.revision &&
      updatedView.writing.model === syntheticWritingModel &&
      updatedView.writing.reasoningEffort === 'low' &&
      updatedView.analysisReview.model === syntheticAnalysisModel &&
      updatedView.analysisReview.reasoningEffort === 'medium' &&
      updatedView.creativeDrafting.reasoningEffort === 'high' &&
      updatedView.creativeDrafting.temperature === 0.8,
    `model settings PUT view=${updatedText}`,
  );
  await routed
    .getByText('Model and reasoning effort settings updated. They apply globally to future runs on the assigned worker. No work was queued.')
    .waitFor({ timeout: 10000 });
  assert(
    (await writingModelInput.inputValue()) === syntheticWritingModel &&
      (await analysisModelInput.inputValue()) === syntheticAnalysisModel &&
      (await writingSelect.inputValue()) === 'low' &&
      (await analysisSelect.inputValue()) === 'medium' &&
      (await creativeSelect.inputValue()) === 'high',
    'model settings UI did not exactly read back free-form model names and efforts',
  );
  assert(
    (await submitButton.isDisabled()) &&
      (await submitButton.textContent()).trim() === 'Apply effort changes' &&
      (await routed.getByText('No model or reasoning effort changes to apply.', { exact: true }).count()) === 1,
    'Apply effort changes stayed enabled after accepted readback',
  );

  const modelsAfterRaw = fs.readFileSync(modelsPath);
  assert(updatedView.revision === sha256(modelsAfterRaw), 'model settings PUT revision did not match atomic config bytes');
  const afterStat = fs.lstatSync(modelsPath);
  assert(
    afterStat.isFile() &&
      !afterStat.isSymbolicLink() &&
      afterStat.nlink === 1 &&
      (afterStat.mode & 0o777) === 0o600 &&
      afterStat.ino !== beforeStat.ino,
    'model settings config was not atomically replaced owner-only single-link',
  );
  const leftoverTemps = fs.readdirSync(path.dirname(modelsPath)).filter((name) => name.startsWith('.models-settings-'));
  assert(leftoverTemps.length === 0, `model settings left temporary config files: ${JSON.stringify(leftoverTemps)}`);
  const modelsAfter = parseModelsToml(modelsPath);
  const expectedConfig = JSON.parse(JSON.stringify(modelsBefore));
  expectedConfig.models.writing.model = syntheticWritingModel;
  expectedConfig.models.writing.reasoning_effort = 'low';
  expectedConfig.models.analysis_review.model = syntheticAnalysisModel;
  expectedConfig.models.analysis_review.reasoning_effort = 'medium';
  expectedConfig.creative_drafting = { ...(expectedConfig.creative_drafting || {}), reasoning_effort: 'high' };
  deepEqual(
    stripEmptyConfig(modelsAfter),
    stripEmptyConfig(expectedConfig),
    'model settings config changed unrelated fields or chosen free-form names/efforts',
  );
  assert(
    modelsAfter.models.writing.connection === endpoint &&
      modelsAfter.models.writing.model === syntheticWritingModel &&
      modelsAfter.models.writing.reasoning_effort === 'low' &&
      modelsAfter.models.writing.max_tokens === 16000 &&
      modelsAfter.models.analysis_review.connection === endpoint &&
      modelsAfter.models.analysis_review.model === syntheticAnalysisModel &&
      modelsAfter.models.analysis_review.reasoning_effort === 'medium' &&
      modelsAfter.models.analysis_review.max_tokens === 16000 &&
      modelsAfter.writer === undefined &&
      modelsAfter.reviewer === undefined &&
      modelsAfter.timeout_seconds === 120 &&
      modelsAfter.max_response_bytes === 1048576 &&
      modelsAfter.max_rewrites === 2 &&
      modelsAfter.whole_input_bytes === 400000 &&
      modelsAfter.creative_drafting?.temperature === undefined,
    'model settings config did not preserve surrounding settings',
  );
  assert(providerCallCount() === callsBeforeModel, 'browser model settings PUT called model provider');
  assert(JSON.stringify(snap()) === JSON.stringify(modelBaseline), 'browser model settings PUT changed managed vault or inbox');
  pass(
    'authorized browser opt-in free-form model settings fit 320/desktop with keyboard focus, exact names+efforts PUT updated atomically without provider or source changes',
  );

  const staleResp = await ctx.request.fetch(`${cfg.origin}${modelViewPath}`, {
    method: 'PUT',
    failOnStatusCode: false,
    headers: { Origin: cfg.origin, 'X-CSRF-Token': csrf, 'Content-Type': 'application/json' },
    data: JSON.stringify({ ...expectedChange, writingEffort: 'medium' }),
  });
  const staleBody = await staleResp.json();
  assert(staleResp.status() === 409, `stale model effort status=${staleResp.status()}`);
  deepEqual(staleBody, { error: 'conflict' }, 'stale model effort body shape mismatch');
  assert((staleResp.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'stale model effort missing no-store');
  assert(fs.readFileSync(modelsPath).equals(modelsAfterRaw), 'stale model effort changed model config');

  const missingCsrfResp = await ctx.request.fetch(`${cfg.origin}${modelViewPath}`, {
    method: 'PUT',
    failOnStatusCode: false,
    headers: { Origin: cfg.origin, 'Content-Type': 'application/json' },
    data: JSON.stringify({
      revision: updatedView.revision,
      writingEffort: 'medium',
      analysisReviewEffort: 'low',
      creativeEffort: '',
    }),
  });
  const missingCsrfBody = await missingCsrfResp.json();
  assert(missingCsrfResp.status() === 403, `missing CSRF model effort status=${missingCsrfResp.status()}`);
  deepEqual(missingCsrfBody, { error: 'forbidden' }, 'missing CSRF model effort body shape mismatch');
  assert(
    (missingCsrfResp.headers()['cache-control'] || '').toLowerCase().includes('no-store'),
    'missing CSRF model effort missing no-store',
  );
  assert(fs.readFileSync(modelsPath).equals(modelsAfterRaw), 'missing CSRF model effort changed model config');

  const recapEditRevision = Number(psql(`select revision from campaign where id = ${q(campaignId)}`));
  assert(editPostBody && typeof editPostBody === 'object', 'valid private recap edit body unavailable for role denials');
  const assertModelDenied = async (deniedContext, deniedCsrf, label) => {
    const getDenied = await deniedContext.request.fetch(`${cfg.origin}${modelViewPath}`, { failOnStatusCode: false });
    const getDeniedBody = await getDenied.json();
    assert(getDenied.status() === 403, `${label} model view GET status=${getDenied.status()}`);
    deepEqual(getDeniedBody, { error: 'forbidden' }, `${label} model view GET body shape mismatch`);
    assert(
      (getDenied.headers()['cache-control'] || '').toLowerCase().includes('no-store'),
      `${label} model view GET missing no-store`,
    );
    const putDenied = await deniedContext.request.fetch(`${cfg.origin}${modelViewPath}`, {
      method: 'PUT',
      failOnStatusCode: false,
      headers: { Origin: cfg.origin, 'X-CSRF-Token': deniedCsrf, 'Content-Type': 'application/json' },
      data: JSON.stringify({
        revision: updatedView.revision,
        writingModel: 'denied-freeform-writing',
        analysisReviewModel: 'denied-freeform-analysis',
        writingEffort: 'medium',
        analysisReviewEffort: 'low',
        creativeEffort: '',
      }),
    });
    const putDeniedBody = await putDenied.json();
    assert(putDenied.status() === 403, `${label} model settings PUT status=${putDenied.status()}`);
    deepEqual(putDeniedBody, { error: 'forbidden' }, `${label} model settings PUT body shape mismatch`);
    assert(
      (putDenied.headers()['cache-control'] || '').toLowerCase().includes('no-store'),
      `${label} model settings PUT missing no-store`,
    );
    const recapCalls = providerCallCount();
    const recapDenied = await deniedContext.request.fetch(previewUrl, { failOnStatusCode: false });
    assertPreviewDenial(recapDenied, await recapDenied.text(), 403, 'forbidden', `${label} private recap GET`);
    const editDenied = await deniedContext.request.fetch(`${cfg.origin}${eq}/edit`, {
      method: 'POST',
      failOnStatusCode: false,
      headers: {
        Origin: cfg.origin,
        'X-CSRF-Token': deniedCsrf,
        'Content-Type': 'application/json',
        'If-Match': `"${recapEditRevision}"`,
      },
      data: JSON.stringify(editPostBody),
    });
    assertPreviewDenial(editDenied, await editDenied.text(), 403, 'forbidden', `${label} private recap edit POST`, editNeedles);
    assert(providerCallCount() === recapCalls, `${label} private recap denial called model provider`);
  };

  const playerModelCtx = await loginPlayer();
  try {
    const playerMe = await api(playerModelCtx, '/api/me');
    assert(
      playerMe.status === 200 && playerMe.body?.mode === 'player' && playerMe.body?.operator === false && playerMe.body?.csrf,
      'player model settings session unavailable',
    );
    await assertModelDenied(playerModelCtx, playerMe.body.csrf, 'player');
  } finally {
    await playerModelCtx.close();
  }

  psql(`insert into account (id, name) values ('fixture-outsider', 'Fixture Outsider') on conflict (id) do nothing;
    insert into campaign (id, owner_id, name, revision, worker_id, folder_id, gm_id, status, settings)
    values ('managed-gm-denial-campaign', 'fixture-operator', 'Managed GM Denial', 1, null, null, 'fixture-outsider', 'setup', '{}'::jsonb)
    on conflict (id) do update set gm_id = excluded.gm_id;`);
  const gmModelCtx = await loginOutsider();
  try {
    const gmMe = await api(gmModelCtx, '/api/me');
    assert(
      gmMe.status === 200 && gmMe.body?.mode === 'normal' && gmMe.body?.operator === false &&
        gmMe.body?.account?.id === 'fixture-outsider' && gmMe.body?.csrf,
      'assigned GM model settings session unavailable',
    );
    const assigned = await api(gmModelCtx, '/api/scheduler/campaigns/managed-gm-denial-campaign');
    assert(
      assigned.status === 200 && assigned.body?.id === 'managed-gm-denial-campaign' && assigned.body?.gmId === 'fixture-outsider',
      `assigned GM campaign read failed status=${assigned.status} ${JSON.stringify(assigned.body)}`,
    );
    await assertModelDenied(gmModelCtx, gmMe.body.csrf, 'assigned GM');
  } finally {
    await gmModelCtx.close();
  }
  assert(fs.readFileSync(modelsPath).equals(modelsAfterRaw), 'denied model settings changed model config');
  assert(providerCallCount() === callsBeforeModel, 'denied model settings called model provider');
  pass('stale old policy 409 conflict, missing CSRF 403, assigned GM and player GET/PUT/private recap GET/edit POST 403 all no-store and unchanged without provider calls');

  await stop(worker);
  psql(`update worker set last_seen = clock_timestamp() - interval '9 seconds' where id = 'fixture-worker'`);
  worker = startWorker({ LEDGER_EDITORIAL_MODEL_SETTINGS: '1' });
  await waitUntil(
    () => {
      if (worker.exitCode !== null) throw fatal(`restarted opted-in worker exited: ${worker.getLog()}`);
      return psql(`select last_seen > clock_timestamp() - interval '8 seconds' from worker where id = 'fixture-worker'`) === 't';
    },
    10000,
    100,
    'restarted opted-in managed worker heartbeat',
  );
  await page.bringToFront();
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.reload({ waitUntil: 'domcontentloaded' });
  await page.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
  await ed.locator('.editorial-status').getByText('Ready', { exact: true }).waitFor({ timeout: 10000 });
  const [freshResp] = await Promise.all([
    page.waitForResponse((r) => r.url() === `${cfg.origin}${modelViewPath}` && r.request().method() === 'GET'),
    ed.getByRole('button', { name: 'Show approved model routing' }).click(),
  ]);
  assert(freshResp.status() === 200, `fresh restarted model routing status=${freshResp.status()}`);
  assert((freshResp.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'fresh restarted model routing missing no-store');
  const freshText = await freshResp.text();
  assertNoModelSecrets(freshText, 'fresh restarted model routing');
  const freshView = JSON.parse(freshText);
  assertViewShape(freshView, true, 'fresh restarted model routing');
  deepEqual(freshView, updatedView, 'fresh GET after worker restart did not return updated free-form model view');
  const freshRouted = ed.locator('section.editorial-preview').filter({ hasText: 'Approved model routing' });
  await freshRouted.getByRole('heading', { name: 'Approved model routing' }).waitFor({ timeout: 10000 });
  assert(
    (await freshRouted.getByLabel('Writing model', { exact: true }).inputValue()) === syntheticWritingModel &&
      (await freshRouted.getByLabel('Analysis & review model', { exact: true }).inputValue()) === syntheticAnalysisModel &&
      (await freshRouted.getByLabel('Writing reasoning effort', { exact: true }).inputValue()) === 'low' &&
      (await freshRouted.getByLabel('Analysis & review reasoning effort', { exact: true }).inputValue()) === 'medium' &&
      (await freshRouted.getByLabel('Creative drafting reasoning effort', { exact: true }).inputValue()) === 'high',
    'fresh restarted model routing UI did not exactly show accepted synthetic model names and efforts',
  );
  assert(
    (await freshRouted.getByRole('button', { name: 'Apply effort changes' }).isDisabled()) &&
      (await freshRouted.getByText('No model or reasoning effort changes to apply.', { exact: true }).count()) === 1,
    'fresh restarted model routing enabled unchanged apply',
  );
  assert(fs.readFileSync(modelsPath).equals(modelsAfterRaw), 'fresh restarted model routing changed model config');
  assert(providerCallCount() === callsBeforeModel, 'fresh restarted model routing called model provider');
  assert(JSON.stringify(snap()) === JSON.stringify(modelBaseline), 'model settings sequence changed managed vault or inbox');
  assert(
    fs.readdirSync(path.dirname(modelsPath)).every((name) => !name.startsWith('.models-settings-')),
    'model settings sequence left temporary config file',
  );
  pass(
    'fresh GET after opted-in worker restart returned same exact synthetic model names/efforts no-store with no temp files, provider calls, or source changes',
  );

  const actingStart = await api(ctx, '/api/roles/act-as', {
    method: 'POST',
    headers: { Origin: cfg.origin, 'X-CSRF-Token': csrf, 'Content-Type': 'application/json' },
    body: JSON.stringify({ accountId: '910000000000000001' }),
  });
  assert(
    actingStart.status === 200 && actingStart.body?.mode === 'acting' && actingStart.body?.operator === false && actingStart.body?.csrf,
    `acting GM model settings session failed status=${actingStart.status} ${JSON.stringify(actingStart.body)}`,
  );
  await assertModelDenied(ctx, actingStart.body.csrf, 'acting GM');
  const actingStop = await api(ctx, '/api/roles/stop', {
    method: 'POST',
    headers: { Origin: cfg.origin, 'X-CSRF-Token': actingStart.body.csrf },
  });
  assert(
    actingStop.status === 200 && actingStop.body?.mode === 'normal' && actingStop.body?.operator === true &&
      actingStop.body?.account?.id === 'fixture-operator',
    `stop acting GM model settings session failed status=${actingStop.status} ${JSON.stringify(actingStop.body)}`,
  );
  assert(fs.readFileSync(modelsPath).equals(modelsAfterRaw), 'acting GM model settings changed model config');
  assert(providerCallCount() === callsBeforeModel, 'acting GM model settings called model provider');
  pass('acting assigned GM GET/PUT/private recap GET/edit POST 403 no-store; stop restores operator without config or provider changes');
  }
  }

  {
    const refreshedMe = await api(ctx, '/api/me');
    assert(
      refreshedMe.status === 200 && refreshedMe.body?.mode === 'normal' && refreshedMe.body?.operator === true && refreshedMe.body?.csrf,
      `refreshed operator CSRF after acting stop status=${refreshedMe.status} ${JSON.stringify(refreshedMe.body)}`,
    );
    basePost['X-CSRF-Token'] = refreshedMe.body.csrf;
    const multiRequestLog = path.join(cfg.sandbox, 'managed-multipart-request.log');
    fs.rmSync(multiRequestLog, { force: true });
    await stop(provider);
    provider = await startModelProvider(providerLog, '0', { MODEL_TEST_REQUEST_LOG: multiRequestLog });
    const slotMulti = 'managed-slot-multipart';
    psql(`insert into slot (campaign_id, id, number, date, start_at, duration_minutes, m1_manual, timezone) values (${q(campaignId)}, ${q(slotMulti)}, 6, '2026-01-07', '2026-01-07T19:00:00Z', 30, false, 'UTC');`);
    const captionsA = '1\n00:01:00,000 --> 00:01:05,000\nGM: The brass bell rings at dusk.\n\n2\n00:08:00,000 --> 00:08:05,000\nPlayer: I lock the gate behind us.\n';
    const captionsB = '1\n00:01:00,000 --> 00:01:05,000\nGM: A hidden staircase opens.\n\n2\n00:09:00,000 --> 00:09:05,000\nPlayer: We climb toward the blue star.\n';
    const partA = { id: 'rec-model-lantern-multi-a', abs: rewriteFixture('multi-a.zip', 'rec-model-lantern-multi-a', '2026-01-07T19:00:00Z', captionsA) };
    const partB = { id: 'rec-model-lantern-multi-b', abs: rewriteFixture('multi-b.zip', 'rec-model-lantern-multi-b', '2026-01-07T19:15:00Z', captionsB) };
    for (const item of [partA, partB]) {
      item.bytes = fs.readFileSync(item.abs);
      item.digest = sha256(item.bytes);
      item.identity = sha256(item.id);
    }
    assert(new Set([partA.digest, partB.digest]).size === 2, 'multipart fixture digests collided');
    for (const name of fs.readdirSync(inboxDir)) {
      if (name.toLowerCase().endsWith('.zip')) fs.rmSync(path.join(inboxDir, name), { force: true });
    }
    for (const [item, name] of [[partA, 'multi-a.zip'], [partB, 'multi-b.zip']]) {
      const target = path.join(inboxDir, name);
      fs.writeFileSync(target, item.bytes); fs.chmodSync(target, 0o600);
    }
    const multiBaseline = snap();
    const multiRevision = Number(psql(`select revision from campaign where id = ${q(campaignId)}`));
    const multiEq = `/api/campaigns/${campaignId}/slots/${slotMulti}/editorial`;
    const multiRec = `${multiEq}/recordings`;
    const multiScanQueue = await api(ctx, multiRec, { method: 'POST', headers: { ...basePost, 'If-Match': `"${multiRevision}"` } });
    assert(multiScanQueue.status === 201 && multiScanQueue.body?.status === 'queued', `multipart scan queue=${multiScanQueue.status} ${JSON.stringify(multiScanQueue.body)}`);
    const multiScan = await waitUntil(async () => {
      if (worker.exitCode !== null) throw fatal(`worker exited: ${worker.getLog()}`);
      const r = await api(ctx, multiRec);
      if (r.body?.status === 'held') throw fatal(`multipart scan held: ${r.body.reason}`);
      return r.status === 200 && r.body?.status === 'ready' && r.body?.candidates?.length === 1 ? r.body : null;
    }, 30000, 250, 'multipart scan did not offer one ordered 2-part candidate');
    const multiCandidate = multiScan.candidates[0];
    deepEqual(multiCandidate.parts, [
      { digest: partA.digest, identity: partA.identity },
      { digest: partB.digest, identity: partB.identity },
    ], `multipart candidate parts=${JSON.stringify(multiCandidate.parts)}`);
    assert(!('digest' in multiCandidate) && !('identity' in multiCandidate), 'multipart candidate mixed top-level pair');
    assert(multiCandidate.speakers?.length === 2 && multiCandidate.speakers[0].label === 'GM' &&
      multiCandidate.speakers[1].label === 'Player', `multipart speakers=${JSON.stringify(multiCandidate.speakers)}`);
    for (const item of [partA, partB]) {
      const spool = path.join(cfg.sandbox, 'managed-spool', `${item.digest}.zip`);
      assert(sha256(fs.readFileSync(spool)) === item.digest, `multipart spool mismatch for ${item.id}`);
    }
    deepEqual(snap(), multiBaseline, 'multipart scan changed managed vault or inbox');
    pass('staggered same-channel SRT ZIPs scanned into one ordered 2-part candidate with distinct spools');

    const derivedDir = path.join(cfg.sandbox, 'managed-derived');
    const derivedBefore = fs.existsSync(derivedDir) ? fs.readdirSync(derivedDir).filter((name) => name.endsWith('.zip')) : [];
    const multiPage = await ctx.newPage();
    multiPage.setDefaultTimeout(10000);
    await multiPage.goto(`${cfg.origin}/schedule/${campaignId}`, { waitUntil: 'domcontentloaded' });
    await multiPage.getByRole('heading', { name: 'Managed Lanterns sessions' }).waitFor({ timeout: 10000 });
    const multiPanel = await openSlot(multiPage, 6);
    await multiPanel.getByRole('heading', { name: 'Recording search' }).waitFor({ timeout: 10000 });
    const multiGroup = multiPanel.locator('.editorial-intake fieldset.schedule-choice-group');
    await waitUntil(async () => (await multiGroup.getByRole('radio').count()) === 1, 10000, 100,
      'multipart candidate was not offered in the browser');
    const multiChoices = await multiGroup.textContent();
    assert(
      multiChoices.includes('2 recording parts for one recap') &&
        multiChoices.includes(partA.digest.slice(-8)) &&
        multiChoices.includes(partB.digest.slice(-8)),
      `multipart recording choices=${JSON.stringify(multiChoices)}`,
    );
    const multiRadio = multiGroup.getByRole('radio', {
      name: new RegExp(`2 recording parts for one recap.*${partA.digest.slice(-8)}.*${partB.digest.slice(-8)}`),
    });
    assert((await multiRadio.count()) === 1 && await multiRadio.isChecked(), 'multipart recording radio missing or not implicitly selected');
    const multiWarning = multiPanel.locator('.editorial-intake .hint', {
      hasText: 'Captions between recording parts may be missing.',
    });
    assert(
      (await multiWarning.count()) === 1 &&
        (await multiWarning.textContent()).includes('will not be invented'),
      'multipart selected warning missing missing-caption notice',
    );
    await screenshot(multiPage, 'managed-multipart-chooser.png');
    const multiSelects = multiPanel.locator('.editorial-speakers select');
    const multiConfirm = multiPanel.locator('.editorial-intake input[type="checkbox"]');
    const multiQueueButton = multiPanel.getByRole('button', { name: 'Queue private recap' });
    await waitUntil(async () => (await multiSelects.count()) === 2, 5000, 50, 'multipart speaker controls missing');
    await multiSelects.nth(0).selectOption('910000000000000001');
    await multiSelects.nth(1).selectOption('910000000000000002');
    await waitUntil(() => multiConfirm.isEnabled(), 5000, 50, 'multipart confirmation disabled after mapping');
    assert(await multiQueueButton.isDisabled(), 'multipart queue enabled before confirmation');
    await multiConfirm.check();
    await waitUntil(() => multiQueueButton.isEnabled(), 5000, 50, 'multipart queue did not enable after confirmation');
    const [multiQueueReq, multiQueueResp] = await Promise.all([
      multiPage.waitForRequest((r) => r.method() === 'POST' && r.url() === `${cfg.origin}${multiEq}`),
      multiPage.waitForResponse((r) => r.request().method() === 'POST' && r.url() === `${cfg.origin}${multiEq}`),
      multiQueueButton.click(),
    ]);
    assert(multiQueueResp.status() === 201, `multipart queue status=${multiQueueResp.status()}`);
    const multiQueueBody = multiQueueReq.postDataJSON();
    deepEqual(Object.keys(multiQueueBody).sort(), ['mapping', 'parts'], `multipart queue keys=${JSON.stringify(Object.keys(multiQueueBody))}`);
    deepEqual(multiQueueBody.parts, [
      { digest: partA.digest, identity: partA.identity },
      { digest: partB.digest, identity: partB.identity },
    ], `multipart queue parts=${JSON.stringify(multiQueueBody.parts)}`);
    assert(!('digest' in multiQueueBody) && !('identity' in multiQueueBody), 'multipart queue sent top-level recording pair');
    deepEqual(multiQueueBody.mapping, { GM: '910000000000000001', Player: '910000000000000002' }, 'multipart queue mapping mismatch');
    const multiQueued = await multiQueueResp.json();
    assert(multiQueued.status === 'queued' && multiQueued.mode === 'model' && multiQueued.managed === true && /^[0-9a-f]{64}$/.test(multiQueued.id || ''),
      `multipart queued=${JSON.stringify(multiQueued)}`);
    const multiRunId = multiQueued.id;
    const multiRows = psql(`select string_agg(digest || '|' || identity || '|' || part_index, ',' order by part_index) from editorial_recording where run_id = ${q(multiRunId)}`);
    assert(multiRows === `${partA.digest}|${partA.identity}|0,${partB.digest}|${partB.identity}|1`, `multipart recording rows=${multiRows}`);
    const multiStored = psql(`select (input->'recording' ? 'digest')::text || '|' || (input->'recording' ? 'identity')::text || '|' || jsonb_array_length(input->'recording'->'parts')::text from editorial_run where id = ${q(multiRunId)}`);
    assert(multiStored === 'false|false|2', `multipart stored selection=${multiStored}`);
    deepEqual(snap(), multiBaseline, 'multipart browser queue changed managed vault or inbox');
    await multiPage.close();
    pass('browser offered one labeled 2-part candidate and queued parts-only multipart selection after explicit confirmation');

    let multiReady;
    try {
      multiReady = await waitUntil(async () => {
        if (worker.exitCode !== null) throw fatal(`worker exited: ${worker.getLog()}`);
        const r = await api(ctx, multiEq);
        if (r.body?.status === 'held') throw fatal(`multipart recap held: ${r.body.reason}${localModelFailure(multiRunId)}`);
        return r.status === 200 && r.body?.id === multiRunId && r.body?.status === 'ready' ? r.body : null;
      }, 75000, 250, 'multipart recap did not become ready');
    } catch (err) {
      if (!err?.fatal) err.message += localModelFailure(multiRunId);
      throw err;
    }
    assert(multiReady.managed === true && multiReady.mode === 'model', `multipart ready status=${JSON.stringify(multiReady)}`);
    const multiRequests = fs.readFileSync(multiRequestLog, 'utf8').trim().split('\n').filter(Boolean).map((line) => JSON.parse(line));
    assert(multiRequests.length === 1 && multiRequests[0].version.startsWith('whole-analysis'),
      `multipart model requests=${JSON.stringify(multiRequests)}`);
    deepEqual(multiRequests[0].dialogue, [
      { cue: 1, speaker: 'GM (Niko Vane)', text: 'The brass bell rings at dusk.' },
      { cue: 2, speaker: 'Mara Quill', text: 'I lock the gate behind us.' },
      { cue: 3, speaker: 'GM (Niko Vane)', text: 'A hidden staircase opens.' },
      { cue: 4, speaker: 'Mara Quill', text: 'We climb toward the blue star.' },
    ], `multipart model dialogue=${JSON.stringify(multiRequests[0].dialogue)}`);
    const multiCalls = providerCalls();
    assert(
      multiCalls.filter((call) => call.version.startsWith('whole-analysis')).length === 1 &&
        multiCalls.filter((call) => call.version.startsWith('whole-verifier')).length === 1,
      `multipart model analyze/verify calls=${JSON.stringify(multiCalls.map((call) => call.version))}`,
    );

    const derivedAfter = fs.readdirSync(derivedDir).filter((name) => name.endsWith('.zip'));
    const newDerived = derivedAfter.filter((name) => !derivedBefore.includes(name));
    assert(newDerived.length === 1 && /^[0-9a-f]{64}\.zip$/.test(newDerived[0]),
      `multipart derived archives=${JSON.stringify(newDerived)}`);
    const derivedPath = path.join(derivedDir, newDerived[0]);
    assert(sha256(fs.readFileSync(derivedPath)) === newDerived[0].slice(0, -4), 'multipart derived archive digest mismatch');
    const zipScript = 'import json, sys, zipfile\nwith zipfile.ZipFile(sys.argv[1]) as z:\n    print(json.dumps({name: z.read(name).decode("utf-8") for name in z.namelist()}))\n';
    const extracted = spawnSync('python3', ['-c', zipScript, derivedPath], { encoding: 'utf8' });
    assert(extracted.status === 0, `multipart derived archive read failed: ${extracted.stderr}`);
    const derivedEntries = JSON.parse(extracted.stdout);
    deepEqual(Object.keys(derivedEntries).sort(), [
      'private-captions/captions.srt',
      'private-captions/info.txt',
      'private-captions/provenance.json',
    ], `multipart derived archive entries=${JSON.stringify(Object.keys(derivedEntries))}`);
    const expectedSRT = '1\n00:01:00,000 --> 00:01:05,000\nGM: The brass bell rings at dusk.\n\n' +
      '2\n00:08:00,000 --> 00:08:05,000\nPlayer: I lock the gate behind us.\n\n' +
      '3\n00:16:00,000 --> 00:16:05,000\nGM: A hidden staircase opens.\n\n' +
      '4\n00:24:00,000 --> 00:24:05,000\nPlayer: We climb toward the blue star.\n\n';
    deepEqual(derivedEntries['private-captions/captions.srt'], expectedSRT, 'multipart derived SRT did not stitch shifted cues');
    const provenance = JSON.parse(derivedEntries['private-captions/provenance.json']);
    assert(provenance.start === '2026-01-07T19:00:00Z' && provenance.end === '2026-01-07T19:24:05Z',
      `multipart provenance bounds=${provenance.start}..${provenance.end}`);
    deepEqual(provenance.mapping, { GM: '910000000000000001', Player: '910000000000000002' }, 'multipart provenance mapping mismatch');
    deepEqual(provenance.parts.map(({ recordingID, digest, start, end, offset, cueCount }) => ({ recordingID, digest, start, end, offset, cueCount })), [
      { recordingID: partA.id, digest: partA.digest, start: '2026-01-07T19:00:00Z', end: '2026-01-07T19:08:05Z', offset: 0, cueCount: 2 },
      { recordingID: partB.id, digest: partB.digest, start: '2026-01-07T19:15:00Z', end: '2026-01-07T19:24:05Z', offset: 900000000000, cueCount: 2 },
    ], `multipart provenance parts=${JSON.stringify(provenance.parts)}`);
    assert(provenance.gaps.length === 1 && provenance.gaps[0].start === 485000000000 &&
      provenance.gaps[0].end === 900000000000 && provenance.gaps[0].startUTC === '2026-01-07T19:08:05Z' &&
      provenance.gaps[0].endUTC === '2026-01-07T19:15:00Z', `multipart provenance gaps=${JSON.stringify(provenance.gaps)}`);
    deepEqual(provenance.cues.map((cue) => ({
      start: cue.start, end: cue.end, startUTC: cue.startUTC, endUTC: cue.endUTC,
      speaker: cue.speaker, text: cue.text,
      originDigest: cue.origin?.digest, originRecordingID: cue.origin?.recordingID,
    })), [
      { start: 60000000000, end: 65000000000, startUTC: '2026-01-07T19:01:00Z', endUTC: '2026-01-07T19:01:05Z', speaker: 'GM', text: 'The brass bell rings at dusk.', originDigest: partA.digest, originRecordingID: partA.id },
      { start: 480000000000, end: 485000000000, startUTC: '2026-01-07T19:08:00Z', endUTC: '2026-01-07T19:08:05Z', speaker: 'Player', text: 'I lock the gate behind us.', originDigest: partA.digest, originRecordingID: partA.id },
      { start: 960000000000, end: 965000000000, startUTC: '2026-01-07T19:16:00Z', endUTC: '2026-01-07T19:16:05Z', speaker: 'GM', text: 'A hidden staircase opens.', originDigest: partB.digest, originRecordingID: partB.id },
      { start: 1440000000000, end: 1445000000000, startUTC: '2026-01-07T19:24:00Z', endUTC: '2026-01-07T19:24:05Z', speaker: 'Player', text: 'We climb toward the blue star.', originDigest: partB.digest, originRecordingID: partB.id },
    ], `multipart provenance cues=${JSON.stringify(provenance.cues)}`);
    const savedResult = JSON.parse(fs.readFileSync(path.join(cfg.sandbox, 'model-state', multiRunId, 'result.json'), 'utf8'));
    const multiKinds = ['full', 'dramatic', 'snarky', 'limerick', 'campaign so far', 'teaser'];
    const multiDocuments = Array.isArray(savedResult.documents) ? savedResult.documents : [];
    assert(savedResult.status === 'review' && multiDocuments.length === multiKinds.length &&
      multiKinds.every((kind) => {
        const matches = multiDocuments.filter((doc) => doc?.kind === kind);
        return matches.length === 1 && matches[0].state === 'accepted' &&
          typeof matches[0].text === 'string' && matches[0].text.trim().length > 0;
      }), `multipart result status=${savedResult.status} documents=${JSON.stringify(multiDocuments.map(({ kind, state, text }) => ({ kind, state, text })))}`);
    const multiFull = multiDocuments.find((doc) => doc?.kind === 'full');
    assert(multiFull?.text === 'The brass bell rings at dusk.\n\nA hidden staircase opens.',
      `multipart saved full=${JSON.stringify(multiFull?.text)}`);
    const multiEvidence = Array.isArray(savedResult.evidence) ? savedResult.evidence : [];
    assert(multiEvidence.length === 1, `multipart evidence windows=${JSON.stringify(multiEvidence)}`);
    const multiWindow = multiEvidence[0];
    deepEqual(multiWindow.coverage, [
      { cue: 1, status: 'evidence' },
      { cue: 2, status: 'no_event' },
      { cue: 3, status: 'evidence' },
      { cue: 4, status: 'no_event' },
    ], `multipart evidence coverage=${JSON.stringify(multiWindow.coverage)}`);
    deepEqual((multiWindow.facts || []).map(({ fact, citations }) => ({
      fact,
      citations: (citations || []).map(({ cue, quote }) => ({ cue, quote })),
    })), [
      { fact: 'The brass bell rings at dusk.', citations: [{ cue: 1, quote: 'The brass bell rings at dusk.' }] },
      { fact: 'A hidden staircase opens.', citations: [{ cue: 3, quote: 'A hidden staircase opens.' }] },
    ], `multipart evidence facts=${JSON.stringify(multiWindow.facts)}`);
    deepEqual(snap(), multiBaseline, 'multipart run changed managed vault or inbox');
    pass('multipart run engine result review with six accepted documents and exact evidence, projected ready, with ordered fresh A/B dialogue, stitched SRT/gap/provenance digest, captions-only derived archive, and unchanged originals');

    const releaseEnv = process.env.LEDGER_ENV;
    assert(typeof releaseEnv === 'string' && /^synthetic-[a-z0-9-]{1,40}$/.test(releaseEnv),
      `release environment=${JSON.stringify(releaseEnv)}`);
    assert(process.env.LEDGER_SANDBOX === cfg.sandbox,
      `release sandbox env=${JSON.stringify(process.env.LEDGER_SANDBOX)} config=${JSON.stringify(cfg.sandbox)}`);
    const releaseFixture = path.join(cfg.sandbox, 'm4-release-fixture');
    const releaseState = path.join(cfg.sandbox, 'm4-release-state');
    const releaseCampaignRel = 'Campaigns/Rehearsal';
    const releaseCampaign = path.join(releaseFixture, 'Campaigns', 'Rehearsal');
    const releaseManifestPath = path.join(cfg.sandbox, 'm4-release.json');
    const releaseNumber = 42, releaseTitle = 'The Brass Bell', releaseDateLine = 'Wednesday, 7 January 2026';
    const releaseStem = `${String(releaseNumber).padStart(4, '0')} - ${releaseTitle}`;
    const releaseEdition = 'managed-multipart-rehearsal-1';
    const releaseSpeakers = { GM: 'Game Master', Player: 'Mara Quill' };
    const releaseExistingAggregate = '# #40: Earlier\n\nEarlier play.\n\n# #41: Scenes\n<!-- played-history -->\n\n## First Scene\n\nFirst scene text.\n\n## Second Scene\n\nSecond scene text.\n<!-- /played-history -->\n';
    const releaseExistingChronicle = '# Campaign Summary So Far\n\nPrior events.\n';
    fs.mkdirSync(releaseFixture, { recursive: true }); fs.chmodSync(releaseFixture, 0o700);
    fs.mkdirSync(releaseCampaign, { recursive: true });
    fs.chmodSync(path.join(releaseFixture, 'Campaigns'), 0o755); fs.chmodSync(releaseCampaign, 0o755);
    const releaseMarkerPath = path.join(releaseFixture, '.gm-ledger-m4-rehearsal');
    fs.writeFileSync(releaseMarkerPath, `${releaseEnv}\n`, { mode: 0o600 }); fs.chmodSync(releaseMarkerPath, 0o600);
    const releaseAggregatePath = path.join(releaseCampaign, 'Session Notes.md');
    const releaseChroniclePath = path.join(releaseCampaign, 'Campaign Summary So Far.md');
    fs.writeFileSync(releaseAggregatePath, releaseExistingAggregate, { mode: 0o644 }); fs.chmodSync(releaseAggregatePath, 0o644);
    fs.writeFileSync(releaseChroniclePath, releaseExistingChronicle, { mode: 0o644 }); fs.chmodSync(releaseChroniclePath, 0o644);

    const releaseDoc = (kind) => {
      const doc = multiDocuments.find((item) => item?.kind === kind);
      assert(doc?.state === 'accepted' && typeof doc.text === 'string', `release ${kind} document unavailable`);
      return doc;
    };
    const releaseBody = (text) => String(text).replaceAll('\r\n', '\n').replaceAll('\r', '\n').replace(/\n+$/, '');
    const releaseFullDoc = `# #${releaseNumber}: ${releaseTitle}\n<!-- played-history -->\n\n${releaseDateLine}\n\nThe brass bell rings at dusk.\n\nA hidden staircase opens.\n<!-- /played-history -->\n`;
    const releaseCampaignText = releaseBody(releaseDoc('campaign so far').text);
    assert(releaseCampaignText === 'The lantern burned blue and the iron door opened.',
      `release campaign-so-far text=${JSON.stringify(releaseCampaignText)}`);
    const releaseTranscriptMD = `# #${releaseNumber}: ${releaseTitle}\n\n${releaseDateLine}\n` +
      `\n${releaseSpeakers.GM}: The brass bell rings at dusk.\n` +
      `\n${releaseSpeakers.Player}: I lock the gate behind us.\n` +
      `\n${releaseSpeakers.GM}: A hidden staircase opens.\n` +
      `\n${releaseSpeakers.Player}: We climb toward the blue star.\n`;
    const releaseTranscriptSRT =
      `1\n00:01:00,000 --> 00:01:05,000\n${releaseSpeakers.GM}: The brass bell rings at dusk.\n\n` +
      `2\n00:08:00,000 --> 00:08:05,000\n${releaseSpeakers.Player}: I lock the gate behind us.\n\n` +
      `3\n00:16:00,000 --> 00:16:05,000\n${releaseSpeakers.GM}: A hidden staircase opens.\n\n` +
      `4\n00:24:00,000 --> 00:24:05,000\n${releaseSpeakers.Player}: We climb toward the blue star.\n\n`;
    const releaseVariantDocs = Object.fromEntries(['dramatic', 'snarky', 'limerick'].map((kind) => {
      const doc = releaseDoc(kind);
      const body = releaseBody(doc.text);
      return [kind, {
        doc,
        content: `# #${releaseNumber}: ${releaseTitle}\n<!-- played-history -->\n\n${releaseDateLine}\n\n${body}\n<!-- /played-history -->\n`,
      }];
    }));
    const releaseAggregateAfter = `${releaseExistingAggregate}\n${releaseFullDoc}`;
    const releaseChronicleAfter = `${releaseExistingChronicle}\n${releaseCampaignText}\n`;
    const releasePlan = [
      { path: `${releaseCampaignRel}/Transcripts/${releaseStem}.notes-transcript.md`, kind: 'transcript', operation: 'create', baseHash: '', intendedHash: sha256(releaseTranscriptMD), mode: 0o644 },
      { path: `${releaseCampaignRel}/Transcripts/${releaseStem}.srt`, kind: 'transcript-srt', operation: 'create', baseHash: '', intendedHash: sha256(releaseTranscriptSRT), mode: 0o644 },
      { path: `${releaseCampaignRel}/Session Notes/${releaseStem}.md`, kind: 'full', operation: 'create', baseHash: '', intendedHash: sha256(releaseFullDoc), mode: 0o644 },
      ...['dramatic', 'snarky', 'limerick'].map((kind) => ({
        path: `${releaseCampaignRel}/Session Notes (${kind})/${releaseStem} - ${kind}.md`,
        kind,
        operation: 'create',
        baseHash: '',
        intendedHash: sha256(releaseVariantDocs[kind].content),
        mode: 0o644,
      })),
      { path: `${releaseCampaignRel}/Session Notes.md`, kind: 'aggregate', operation: 'append', baseHash: sha256(releaseExistingAggregate), intendedHash: sha256(releaseAggregateAfter), mode: 0o644 },
      { path: `${releaseCampaignRel}/Campaign Summary So Far.md`, kind: 'campaign so far', operation: 'append', baseHash: sha256(releaseExistingChronicle), intendedHash: sha256(releaseChronicleAfter), mode: 0o644 },
    ];

    const releaseResultPath = path.join(cfg.sandbox, 'model-state', multiRunId, 'result.json');
    const releaseZipPath = path.join(cfg.sandbox, 'model-state', multiRunId, `${multiRunId}.zip`);
    assert(fs.existsSync(releaseZipPath), `release staged zip missing: ${releaseZipPath}`);
    const releaseZipBytes = fs.readFileSync(releaseZipPath);
    const releaseZipDigest = sha256(releaseZipBytes);
    assert(releaseZipDigest === newDerived[0].slice(0, -4),
      `release staged zip digest=${releaseZipDigest} derived=${newDerived[0].slice(0, -4)}`);
    assert((fs.statSync(releaseResultPath).mode & 0o777) === 0o600 &&
      (fs.statSync(releaseZipPath).mode & 0o777) === 0o600,
      'release model-state result or staged zip is not private 0600');
    const releaseManifest = {
      environmentId: releaseEnv,
      fixtureRoot: path.basename(releaseFixture),
      campaignDir: releaseCampaignRel,
      stateDir: path.basename(releaseState),
      runId: multiRunId,
      edition: releaseEdition,
      campaignRevision: 'managed-multipart-rehearsal-revision-1',
      number: releaseNumber,
      title: releaseTitle,
      playedAt: '2026-01-07T19:00:00Z',
      timezone: 'UTC',
      resultPath: `model-state/${multiRunId}/result.json`,
      archivePath: `model-state/${multiRunId}/${multiRunId}.zip`,
      archiveSha256: releaseZipDigest,
      speakers: releaseSpeakers,
    };
    fs.writeFileSync(releaseManifestPath, JSON.stringify(releaseManifest), { mode: 0o600 });
    fs.chmodSync(releaseManifestPath, 0o600);

    const releaseProtectedTree = () => ({
      managed: snapshotTree(managedDir),
      derived: snapshotTree(derivedDir),
      spool: snapshotTree(path.join(cfg.sandbox, 'managed-spool')),
    });
    const releaseProtectedBefore = releaseProtectedTree();
    const releaseProtectedFiles = [
      partA.abs, partB.abs, derivedPath, releaseResultPath, releaseZipPath, releaseManifestPath,
    ];
    const releaseProtectedFileState = () => releaseProtectedFiles.map((file) => ({
      file, mode: fs.statSync(file).mode & 0o777, sha256: sha256(fs.readFileSync(file)),
    }));
    const releaseProtectedFileBefore = releaseProtectedFileState();
    const releaseFixtureBefore = snapshotTree(releaseFixture);
    const assertReleaseOriginalsUnchanged = (label) => {
      deepEqual(snap(), multiBaseline, `${label} changed managed vault or inbox`);
      deepEqual(releaseProtectedTree(), releaseProtectedBefore, `${label} changed managed originals`);
      deepEqual(releaseProtectedFileState(), releaseProtectedFileBefore, `${label} changed original files`);
    };
    const runRelease = (args) => spawnSync(cfg.workerBin, args, { encoding: 'utf8', env: process.env });

    const previewRun = runRelease(['release-preview', releaseManifestPath]);
    assert(previewRun.status === 0,
      `release preview failed status=${previewRun.status} signal=${previewRun.signal} stderr=${JSON.stringify(previewRun.stderr)}`);
    let releasePreview;
    try { releasePreview = JSON.parse(previewRun.stdout); } catch { throw new Error(`release preview output was not JSON: ${JSON.stringify(previewRun.stdout)}`); }
    deepEqual(Object.keys(releasePreview).sort(),
      ['edition', 'environmentId', 'files', 'previewHash', 'requestHash', 'runId'],
      `release preview keys=${JSON.stringify(Object.keys(releasePreview))}`);
    assert(releasePreview.environmentId === releaseEnv && releasePreview.runId === multiRunId &&
      releasePreview.edition === releaseEdition &&
      /^[0-9a-f]{64}$/.test(releasePreview.requestHash || '') &&
      /^[0-9a-f]{64}$/.test(releasePreview.previewHash || ''),
      `release preview header=${JSON.stringify({ ...releasePreview, files: undefined })}`);
    assert(Array.isArray(releasePreview.files), 'release preview files missing');
    deepEqual(releasePreview.files.map((file) => file.path), releasePlan.map((file) => file.path),
      `release preview paths=${JSON.stringify(releasePreview.files.map((file) => file.path))}`);
    releasePreview.files.forEach((file, index) => {
      const expected = releasePlan[index];
      assert(file.kind === expected.kind && file.operation === expected.operation &&
        file.baseHash === expected.baseHash && file.intendedHash === expected.intendedHash &&
        file.mode === expected.mode,
        `release preview file mismatch for ${expected.path}: ${JSON.stringify(file)}`);
    });
    for (const secret of ['The brass bell rings at dusk.', 'A hidden staircase opens.', 'Mara Quill:', releaseCampaignText]) {
      assert(!previewRun.stdout.includes(secret), `release preview leaked private content: ${secret}`);
    }
    assert(fs.existsSync(releaseState) && (fs.statSync(releaseState).mode & 0o777) === 0o700,
      'release preview state directory missing or not private 0700');
    deepEqual(snapshotTree(releaseFixture), releaseFixtureBefore, 'release preview changed disposable fixture');
    assertReleaseOriginalsUnchanged('release preview');
    const releaseStateAfterPreview = snapshotTree(releaseState);

    const assertReleaseTreeUnchanged = (label, stateExpected, fixtureExpected) => {
      deepEqual(snapshotTree(releaseFixture), fixtureExpected, `${label} changed disposable fixture`);
      deepEqual(snapshotTree(releaseState), stateExpected, `${label} changed release state`);
      assertReleaseOriginalsUnchanged(label);
    };
    const wrongHashRun = runRelease(['release-apply', releaseManifestPath, '0'.repeat(64), releaseEdition]);
    assert(wrongHashRun.status === 1 && wrongHashRun.stdout === '' && wrongHashRun.stderr.startsWith('worker:'),
      `wrong release hash status=${wrongHashRun.status} stdout=${JSON.stringify(wrongHashRun.stdout)} stderr=${JSON.stringify(wrongHashRun.stderr)}`);
    assertReleaseTreeUnchanged('wrong preview hash', releaseStateAfterPreview, releaseFixtureBefore);
    const wrongEditionRun = runRelease(['release-apply', releaseManifestPath, releasePreview.previewHash, `${releaseEdition}-wrong`]);
    assert(wrongEditionRun.status === 1 && wrongEditionRun.stdout === '' && wrongEditionRun.stderr.startsWith('worker:'),
      `wrong release edition status=${wrongEditionRun.status} stdout=${JSON.stringify(wrongEditionRun.stdout)} stderr=${JSON.stringify(wrongEditionRun.stderr)}`);
    assertReleaseTreeUnchanged('wrong release edition', releaseStateAfterPreview, releaseFixtureBefore);
    pass('multipart release preview wrote only private state journal/staging; wrong preview hash and edition changed no fixture or original');

    const applyRun = runRelease(['release-apply', releaseManifestPath, releasePreview.previewHash, releasePreview.edition]);
    assert(applyRun.status === 0,
      `release apply failed status=${applyRun.status} signal=${applyRun.signal} stderr=${JSON.stringify(applyRun.stderr)}`);
    let releaseReceipt;
    try { releaseReceipt = JSON.parse(applyRun.stdout); } catch { throw new Error(`release apply output was not JSON: ${JSON.stringify(applyRun.stdout)}`); }
    deepEqual(Object.keys(releaseReceipt).sort(),
      ['delivery', 'edition', 'environmentId', 'files', 'previewHash', 'runId', 'verified'],
      `release receipt keys=${JSON.stringify(Object.keys(releaseReceipt))}`);
    assert(releaseReceipt.verified === true && releaseReceipt.delivery === 'none' &&
      releaseReceipt.environmentId === releaseEnv && releaseReceipt.runId === multiRunId &&
      releaseReceipt.edition === releaseEdition && releaseReceipt.previewHash === releasePreview.previewHash,
      `release receipt=${JSON.stringify(releaseReceipt)}`);
    assert(Array.isArray(releaseReceipt.files), 'release receipt files missing');
    deepEqual(releaseReceipt.files.map((file) => file.path), releasePlan.map((file) => file.path),
      `release receipt paths=${JSON.stringify(releaseReceipt.files.map((file) => file.path))}`);
    releaseReceipt.files.forEach((file, index) => {
      const expected = releasePlan[index];
      assert(file.operation === expected.operation && file.baseHash === expected.baseHash &&
        file.intendedHash === expected.intendedHash && file.state === 'verified' && file.verified === true,
        `release receipt file mismatch for ${expected.path}: ${JSON.stringify(file)}`);
    });
    for (const secret of ['The brass bell rings at dusk.', 'A hidden staircase opens.', 'Mara Quill:', releaseCampaignText]) {
      assert(!applyRun.stdout.includes(secret), `release receipt leaked private content: ${secret}`);
    }
    const releaseAbs = (rel) => path.join(releaseFixture, ...rel.split('/'));
    for (const expected of releasePlan) {
      const abs = releaseAbs(expected.path);
      assert(fs.existsSync(abs), `release output missing: ${expected.path}`);
      const data = fs.readFileSync(abs);
      assert(sha256(data) === expected.intendedHash, `release output digest mismatch for ${expected.path}`);
      assert((fs.statSync(abs).mode & 0o777) === expected.mode,
        `release output mode mismatch for ${expected.path}: ${(fs.statSync(abs).mode & 0o777).toString(8)}`);
    }
    const releaseRead = (rel) => fs.readFileSync(path.join(releaseCampaign, rel), 'utf8');
    assert(releaseRead(path.join('Transcripts', `${releaseStem}.notes-transcript.md`)) === releaseTranscriptMD,
      'release transcript markdown mismatch');
    assert(releaseRead(path.join('Transcripts', `${releaseStem}.srt`)) === releaseTranscriptSRT,
      'release transcript SRT mismatch');
    assert(releaseRead(path.join('Session Notes', `${releaseStem}.md`)) === releaseFullDoc,
      'release full recap mismatch');
    for (const [kind, expected] of Object.entries(releaseVariantDocs)) {
      assert(releaseRead(path.join(`Session Notes (${kind})`, `${releaseStem} - ${kind}.md`)) === expected.content,
        `release ${kind} variant mismatch`);
    }
    assert(releaseRead('Session Notes.md') === releaseAggregateAfter, 'release aggregate append mismatch');
    assert(releaseRead('Campaign Summary So Far.md') === releaseChronicleAfter, 'release chronicle append mismatch');
    assertReleaseOriginalsUnchanged('release apply');
    const releaseFixtureAfterApply = snapshotTree(releaseFixture);
    const releaseStateAfterApply = snapshotTree(releaseState);

    const replayRun = runRelease(['release-apply', releaseManifestPath, releasePreview.previewHash]);
    assert(replayRun.status === 0,
      `release replay failed status=${replayRun.status} signal=${replayRun.signal} stderr=${JSON.stringify(replayRun.stderr)}`);
    let releaseReplay;
    try { releaseReplay = JSON.parse(replayRun.stdout); } catch { throw new Error(`release replay output was not JSON: ${JSON.stringify(replayRun.stdout)}`); }
    deepEqual(releaseReplay, releaseReceipt, 'release replay receipt changed');
    assertReleaseTreeUnchanged('release replay', releaseStateAfterApply, releaseFixtureAfterApply);
    pass('multipart release apply wrote exact recap, mapped shifted SRT, variants, aggregate and chronicle into marked disposable fixture; originals unchanged; replay idempotent');
  }
}

try { await (process.env.LEDGER_CHECK_MANAGED === '1' || process.env.LEDGER_CHECK_MULTIPART === '1' ? managedMain() : modelMain()); } finally {
  try { await browser?.close(); } catch {}
  for (const child of kids) await stop(child);
}
process.on('exit', () => { for (const child of kids) if (child.exitCode === null && child.signalCode === null) { try { process.kill(-child.pid, 'SIGKILL'); } catch {} } });
