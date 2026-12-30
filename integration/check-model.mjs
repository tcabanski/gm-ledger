// SPDX-License-Identifier: GPL-3.0-or-later
import { spawn, spawnSync } from 'node:child_process';
import { once } from 'node:events';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium } from '../web/node_modules/playwright-core/index.mjs';

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const sha256 = (data) => crypto.createHash('sha256').update(data).digest('hex');
const assert = (ok, message) => { if (!ok) throw new Error(message); };
const pass = (label) => console.log(`ok: ${label}`);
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
  const res = await ctx.request.fetch(`${cfg.origin}${pathname}`, { failOnStatusCode: false, maxRedirects: 0, ...options });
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
async function main() {
  const campaignId = 'model-campaign', slotId = 'model-slot';
  const eq = `/api/campaigns/${campaignId}/slots/${slotId}/editorial`, previewUrl = `${cfg.origin}${eq}/preview`;
  const modelDir = path.join(cfg.sandbox, 'model'), vaultDir = path.join(modelDir, 'vault');
  fs.mkdirSync(vaultDir, { recursive: true, mode: 0o700 }); fs.chmodSync(modelDir, 0o700); fs.chmodSync(vaultDir, 0o700); fs.writeFileSync(path.join(vaultDir, 'Glossary.md'), '# Glossary\n\nSynthetic lantern.\n', { mode: 0o600 });
  const zipRel = 'model/session.zip', zipAbs = path.join(cfg.sandbox, zipRel);
  const made = spawnSync('python3', [path.join(here, 'model-fixture.py'), zipAbs], { encoding: 'utf8' });
  assert(made.status === 0, `model-fixture.py failed: ${made.stderr}`);
  const modelPort = Number(new URL(cfg.provider).port) + 1, endpoint = `http://127.0.0.1:${modelPort}/v1/chat/completions`, modelsRel = 'model/models.toml';
  const toml = ['timeout_seconds = 120', 'max_response_bytes = 1048576', 'max_rewrites = 2', 'whole_input_bytes = 400000', '', '[models.writing]', `connection = "${endpoint}"`, 'model = "sol"', 'reasoning_effort = "high"', 'max_tokens = 16000', '', '[models.analysis_review]', `connection = "${endpoint}"`, 'model = "astra"', 'reasoning_effort = "high"', 'max_tokens = 16000', '', '[verifier]', '', '[creative_drafting]', ''].join('\n');
  fs.writeFileSync(path.join(cfg.sandbox, modelsRel), toml, { mode: 0o600 });
  fs.writeFileSync(path.join(cfg.sandbox, 'editorial-model.json'), JSON.stringify({ campaignId, slotId, folder: cfg.label, archivePath: zipRel, archiveSha256: sha256(fs.readFileSync(zipAbs)), vaultDir: 'model/vault', modelsPath: modelsRel, mapping: { GM: '910000000000000001', Player: '910000000000000002' } }), { mode: 0o600 });
  const providerLog = path.join(cfg.sandbox, 'model-provider.log'); fs.rmSync(providerLog, { force: true });
  const provider = launch('python3', [path.join(here, 'model-provider.py'), String(modelPort), providerLog], { ...process.env, MODEL_TEST_DELAY: '33' });
  await waitHealthy(`http://127.0.0.1:${modelPort}/health`, provider, 'model provider health');
  psql(`insert into account (id, name) values ('910000000000000001', 'Fixture GM') on conflict do nothing;
    insert into worker_folder (worker_id, id, label) values ('fixture-worker', ${q(cfg.folderId)}, ${q(cfg.label)}) on conflict (worker_id, id) do update set label = excluded.label;
    insert into campaign (id, owner_id, name, revision, worker_id, folder_id, gm_id, status, settings) values (${q(campaignId)}, 'fixture-operator', 'Model Lanterns', 1, 'fixture-worker', ${q(cfg.folderId)}, '910000000000000001', 'active', '{"mode":"full","guildId":"910000000000000008","recordingChannelId":"910000000000000009","timezone":"UTC"}'::jsonb);
    insert into cast_member (campaign_id, id, character, discord_id, is_gm) values (${q(campaignId)}, 'gm', 'Niko Vane', '910000000000000001', true), (${q(campaignId)}, 'player', 'Mara Quill', '910000000000000002', false);
    insert into slot (campaign_id, id, number, date, start_at, duration_minutes, m1_manual, timezone) values (${q(campaignId)}, ${q(slotId)}, 1, '2026-01-02', '2026-01-02T19:00:00Z', 30, true, 'UTC');`);
  server = await startServer(); browser = await chromium.launch({ headless: true, executablePath: findChrome(), args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  const ctx = await browser.newContext(), page = await ctx.newPage();
  await page.goto(`${cfg.origin}/auth/login`, { waitUntil: 'domcontentloaded' });
  await page.getByRole('button', { name: 'Continue as operator' }).click(); await page.waitForURL(`${cfg.origin}/`, { timeout: 10000 });
  await page.goto(`${cfg.origin}/?campaign=${encodeURIComponent(campaignId)}`, { waitUntil: 'domcontentloaded' });
  await page.getByRole('link', { name: 'Model Lanterns' }).click(); await page.waitForURL(`${cfg.origin}/campaigns/${campaignId}`, { timeout: 10000 });
  await page.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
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
  await waitUntil(async () => {
    if (worker.exitCode !== null) throw fatal(`worker exited: ${worker.getLog()}`);
    const r = await api(ctx, eq); if (r.body?.status === 'held') throw fatal(`held: ${r.body.reason}`);
    return r.status === 200 && r.body?.id === runId && r.body?.status === 'ready';
  }, 75000, 250, 'model recap did not become ready');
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
    await ed.getByRole('button', { name: 'Hide private recap' }).focus(); await page.keyboard.press('Shift+Tab');
    assert(await select.evaluate((el) => el === document.activeElement && el.matches(':focus-visible')), `viewport ${width} select lacked keyboard focus`);
  }
  await pick('full');
  const anon = await browser.newContext();
  try {
    const r = await anon.request.get(previewUrl, { failOnStatusCode: false }), body = await r.text();
    assert(r.status() === 401, `anonymous preview status=${r.status()}`);
    assert((r.headers()['cache-control'] || '').toLowerCase().includes('no-store'), 'anonymous preview missing no-store');
    assert(!edition.documents.some((d) => body.includes(d.draft)), 'anonymous preview leaked draft text');
  } finally { await anon.close(); }
  // Revoked-session preview auth is covered by the existing M3 check.
  pass('browser rendered selected drafts by option value; 320/390/1440 fit with keyboard focus; anonymous preview 401 no-store no text');
  const saved = JSON.parse(fs.readFileSync(path.join(cfg.sandbox, 'model-state', runId, 'result.json'), 'utf8'));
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

try { await main(); } finally {
  try { await browser?.close(); } catch {}
  for (const child of kids) await stop(child);
}
process.on('exit', () => { for (const child of kids) if (child.exitCode === null && child.signalCode === null) { try { process.kill(-child.pid, 'SIGKILL'); } catch {} } });
