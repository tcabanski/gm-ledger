// SPDX-License-Identifier: GPL-3.0-or-later
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import crypto from 'node:crypto';
import fs from 'node:fs';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { isDeepStrictEqual } from 'node:util';
import { chromium } from '../web/node_modules/playwright-core/index.mjs';

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const sha256 = (data) => crypto.createHash('sha256').update(data).digest('hex');

function assert(ok, message) {
  if (!ok) throw new Error(message);
}

function pass(label) {
  console.log(`ok: ${label}`);
}

function readConfig() {
  const casePath = process.env.LEDGER_TEST_CASE;
  assert(casePath, 'LEDGER_TEST_CASE is required');
  const tc = JSON.parse(fs.readFileSync(casePath, 'utf8'));
  const db = tc.database || {};
  const cfg = {
    db: {
      ...db,
      host: process.env.LEDGER_TEST_DB_HOST || db.host,
      port: Number(process.env.LEDGER_TEST_DB_PORT || db.port || 5432),
      name: process.env.LEDGER_TEST_DB_NAME || db.name,
      user: process.env.LEDGER_TEST_DB_USER || db.user,
    },
    sandbox: process.env.LEDGER_SANDBOX || tc.source.sandbox,
    sourceRoot: process.env.LEDGER_TEST_SOURCE || tc.source.root,
    manifest: process.env.LEDGER_TEST_SOURCE_MANIFEST || tc.source.manifest,
    label: process.env.LEDGER_FOLDER_LABEL || tc.source.label,
    environment: process.env.LEDGER_ENV || tc.source.environment,
    folderId: process.env.LEDGER_WORKER_FOLDER_ID || tc.source.folderId,
    serverBin: process.env.LEDGER_TEST_SERVER_BIN || tc.binaries.server,
    workerBin: process.env.LEDGER_TEST_WORKER_BIN || tc.binaries.worker,
    origin: process.env.LEDGER_ORIGIN || tc.origins.server,
    provider: process.env.LEDGER_PROVIDER_ORIGIN || tc.origins.provider,
    token: process.env.LEDGER_WORKER_TOKEN || '',
    tokenHash: process.env.LEDGER_WORKER_TOKEN_HASH || '',
    dbUser: process.env.LEDGER_DB_USER || db.user,
    ro: process.env.LEDGER_TEST_RO === '1',
    m3: process.env.LEDGER_CHECK_M3 === '1',
  };
  for (const [name, p] of [['server', cfg.serverBin], ['worker', cfg.workerBin]]) {
    assert(p && fs.existsSync(p), `${name} binary is missing: ${p}`);
    fs.accessSync(p, fs.constants.X_OK);
  }
  assert(cfg.origin && cfg.provider && cfg.origin !== cfg.provider, 'invalid origins in test case');
  assert(cfg.token, 'LEDGER_WORKER_TOKEN is required for worker API probes');
  assert(cfg.db && cfg.db.host && cfg.db.name && cfg.db.user, 'database config missing');
  assert(cfg.sourceRoot && fs.existsSync(cfg.sourceRoot), 'source fixture is missing');
  if (cfg.m3) {
    const fixtureZip = path.join(cfg.sourceRoot, 'Private Recap Fixture.zip');
    assert(fs.existsSync(fixtureZip) && fs.statSync(fixtureZip).isFile(), 'M3 fixture ZIP is missing');
  }
  return cfg;
}

const cfg = readConfig();

function resolveScreenshotPath() {
  const raw = process.env.LEDGER_TEST_SCREENSHOT;
  if (!raw || !raw.endsWith('.png') || !path.isAbsolute(raw)) return null;
  const target = path.resolve(raw);
  let realParent;
  try {
    realParent = fs.realpathSync(path.dirname(target));
    if (!fs.statSync(realParent).isDirectory()) return null;
  } catch {
    return null;
  }
  try {
    const existing = fs.lstatSync(target);
    if (!existing.isFile() || existing.isSymbolicLink()) return null;
  } catch (err) {
    if (err.code !== 'ENOENT') return null;
  }
  const inside = (root, dir) => {
    const rel = path.relative(root, dir);
    return rel === '' || (rel !== '..' && !rel.startsWith(`..${path.sep}`) && !path.isAbsolute(rel));
  };
  let repoRoot;
  try {
    repoRoot = fs.realpathSync(fileURLToPath(new URL('..', import.meta.url)));
  } catch {
    return null;
  }
  if (inside(repoRoot, realParent)) return null;
  const roots = [cfg.sandbox, os.tmpdir()];
  for (const [name, value] of Object.entries(process.env)) {
    if (/^LEDGER_.*(?:SCRATCH|RUN_DIR|TMPDIR)/i.test(name)) roots.push(value);
  }
  for (const root of roots) {
    if (!root || !path.isAbsolute(root)) continue;
    let realRoot;
    try {
      realRoot = fs.realpathSync(root);
      if (!fs.statSync(realRoot).isDirectory()) continue;
    } catch {
      continue;
    }
    if (inside(realRoot, realParent)) return path.join(realParent, path.basename(target));
  }
  return null;
}

const baseEnv = {
  ...process.env,
  LEDGER_SANDBOX: cfg.sandbox,
  LEDGER_ENV: cfg.environment,
  LEDGER_DB_USER: cfg.dbUser,
  LEDGER_ORIGIN: cfg.origin,
  LEDGER_PROVIDER_ORIGIN: cfg.provider,
  LEDGER_FOLDER_LABEL: cfg.label,
  LEDGER_WORKER_FOLDER_ID: cfg.folderId,
  LEDGER_WORKER_TOKEN: cfg.token,
  LEDGER_WORKER_TOKEN_HASH: cfg.tokenHash,
};
delete baseEnv.LEDGER_SYNTHETIC_EDITORIAL;
if (cfg.m3) baseEnv.LEDGER_SYNTHETIC_EDITORIAL = '1';

const children = new Set();
const pageErrors = [];
let browser = null;

function trackChild(child, name) {
  const logs = { out: '', err: '' };
  const add = (key) => (chunk) => {
    logs[key] = (logs[key] + chunk.toString()).slice(-6000);
  };
  if (child.stdout) child.stdout.on('data', add('out'));
  if (child.stderr) child.stderr.on('data', add('err'));
  children.add(child);
  child.on('error', (err) => {
    child.spawnError = err;
    logs.err = (logs.err + `\nspawn error: ${err.message}`).slice(-6000);
  });
  child.logs = logs;
  child.label = name;
  return child;
}

function spawnTracked(cmd, args, opts = {}, name = 'child') {
  const child = spawn(cmd, args, {
    env: opts.env || baseEnv,
    cwd: opts.cwd,
    detached: true,
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  return trackChild(child, name);
}

async function stopProcess(child) {
  if (!child || !child.pid) return;
  const exited = () => child.exitCode !== null || child.signalCode !== null;
  if (exited()) return;
  const waitExit = (ms) =>
    exited() ? Promise.resolve() : Promise.race([once(child, 'exit').catch(() => {}), sleep(ms)]);
  const signalGroup = (sig) => {
    try {
      process.kill(-child.pid, sig);
    } catch {
      try {
        child.kill(sig);
      } catch {}
    }
  };
  signalGroup('SIGTERM');
  await waitExit(7000);
  if (!exited()) {
    signalGroup('SIGKILL');
    await waitExit(2000);
  }
}

const cleaning = { busy: false, done: false };
async function cleanup() {
  if (cleaning.busy || cleaning.done) return;
  cleaning.busy = true;
  try {
    if (browser) {
      try {
        await browser.close();
      } catch {}
      browser = null;
    }
    for (const child of [...children]) {
      try {
        await stopProcess(child);
      } catch {}
    }
  } finally {
    cleaning.done = true;
    cleaning.busy = false;
  }
}

process.on('exit', () => {
  for (const child of children) {
    if (child.pid && child.exitCode === null && child.signalCode === null) {
      try {
        process.kill(-child.pid, 'SIGKILL');
      } catch {}
    }
  }
});
for (const [sig, code] of [['SIGINT', 130], ['SIGTERM', 143]]) {
  process.on(sig, async () => {
    await cleanup();
    process.exit(code);
  });
}

async function request(url, { method = 'GET', headers = {}, body, timeout = 8000 } = {}) {
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), timeout);
  try {
    const res = await fetch(url, {
      method,
      headers: body === undefined ? headers : { 'Content-Type': 'application/json', ...headers },
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: ctrl.signal,
      redirect: 'manual',
    });
    const text = await res.text();
    let json = null;
    if (text) {
      try {
        json = JSON.parse(text);
      } catch {}
    }
    return {
      status: res.status,
      body: json,
      text,
      headers: Object.fromEntries(res.headers.entries()),
    };
  } finally {
    clearTimeout(timer);
  }
}

function fatalError(message) {
  const err = new Error(message);
  err.fatal = true;
  return err;
}

async function waitUntil(fn, timeout, interval, message) {
  const end = Date.now() + timeout;
  let last;
  while (Date.now() < end) {
    try {
      const value = await fn();
      if (value) return value;
    } catch (err) {
      if (err.fatal) throw err;
      last = err;
    }
    await sleep(interval);
  }
  throw new Error(`${message}${last ? ` (${last.message})` : ''}`);
}

function logsOf(child) {
  return `${child?.logs?.out || ''}${child?.logs?.err || ''}`.trim();
}

async function startServer() {
  const child = spawnTracked(cfg.serverBin, ['serve'], {}, 'server');
  await waitUntil(
    async () => {
      if (child.spawnError) throw fatalError(child.spawnError.message);
      if (child.exitCode !== null) throw fatalError(`server exited ${child.exitCode}: ${logsOf(child)}`);
      const r = await request(`${cfg.origin}/health`, { timeout: 1000 });
      return r.status === 200;
    },
    15000,
    100,
    'server did not become healthy',
  ).catch(async (err) => {
    await stopProcess(child);
    throw err;
  });
  return child;
}

function findChrome() {
  const candidates = [
    process.env.CHROME_BIN,
    process.env.CHROMIUM_BIN,
    process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH,
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
    '/usr/bin/microsoft-edge',
    '/usr/bin/microsoft-edge-stable',
    '/snap/bin/chromium',
    '/opt/google/chrome/chrome',
    '/usr/lib/chromium/chromium',
  ].filter(Boolean);
  for (const dir of (process.env.PATH || '').split(path.delimiter)) {
    if (!dir) continue;
    for (const name of ['chromium', 'chromium-browser', 'google-chrome', 'google-chrome-stable', 'chrome']) {
      candidates.push(path.join(dir, name));
    }
  }
  try {
    candidates.push(chromium.executablePath());
  } catch {}
  const bases = [
    process.env.PLAYWRIGHT_BROWSERS_PATH,
    process.env.HOME && path.join(process.env.HOME, '.cache', 'ms-playwright'),
  ].filter(Boolean);
  for (const base of bases) {
    try {
      for (const dir of fs.readdirSync(base).sort().reverse()) {
        for (const rel of [
          'chrome-linux/chrome',
          'chrome-linux64/chrome',
          'chrome-linux/headless_shell',
          'chrome-headless-shell-linux64/chrome-headless-shell',
        ]) {
          candidates.push(path.join(base, dir, rel));
        }
      }
    } catch {}
  }
  for (const p of candidates) {
    try {
      fs.accessSync(p, fs.constants.X_OK);
      return p;
    } catch {}
  }
  throw new Error('no Chromium executable found; set CHROME_BIN');
}

function newPage(context) {
  return context.newPage().then((page) => {
    page.on('pageerror', (err) => pageErrors.push(String(err && err.stack ? err.stack : err)));
    return page;
  });
}

async function ctxReq(context, pathname, { method = 'GET', headers = {}, body } = {}) {
  const res = await context.request.fetch(`${cfg.origin}${pathname}`, {
    method,
    headers: body === undefined ? headers : { 'Content-Type': 'application/json', ...headers },
    data: body === undefined ? undefined : JSON.stringify(body),
    failOnStatusCode: false,
    maxRedirects: 0,
  });
  const text = await res.text();
  let json = null;
  if (text) {
    try {
      json = JSON.parse(text);
    } catch {}
  }
  return { status: res.status(), body: json, text, headers: res.headers() };
}

async function assertGeometry(page, width, selectors, label) {
  await page.setViewportSize({ width, height: 900 });
  await page.evaluate(
    () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))),
  );
  const geo = await page.evaluate((query) => {
    const vw = window.innerWidth;
    const offenders = [];
    for (const el of document.querySelectorAll(query)) {
      const style = getComputedStyle(el);
      if (style.display === 'none' || style.visibility === 'hidden') continue;
      const r = el.getBoundingClientRect();
      if (r.width === 0 || r.height === 0) continue;
      if (r.left < -1 || r.right > vw + 1) {
        offenders.push(
          `${el.tagName.toLowerCase()}${el.id ? '#' + el.id : ''} [${r.left.toFixed(1)},${r.right.toFixed(1)}]`,
        );
      }
    }
    return {
      docOverflow: document.documentElement.scrollWidth - vw,
      bodyOverflow: document.body.scrollWidth - vw,
      offenders,
      viewport: vw,
    };
  }, selectors);
  assert(
    geo.docOverflow <= 1 && geo.bodyOverflow <= 1 && geo.offenders.length === 0,
    `${label} geometry failed at ${width}px: overflow=${geo.docOverflow}/${geo.bodyOverflow} offenders=${geo.offenders.join(', ')}`,
  );
}

function workerHeaders(extra = {}) {
  return {
    Authorization: `Bearer ${cfg.token}`,
    'X-Ledger-Environment': cfg.environment,
    Accept: 'application/json',
    ...extra,
  };
}

function workerClaim(requestId, extra = {}) {
  return request(`${cfg.origin}/api/worker/v1/claim`, {
    method: 'POST',
    headers: workerHeaders(extra),
    body: { requestId },
  });
}

// Send a worker event like the real worker, but drop the acknowledgement: only
// the committed HTTP status is captured here; the response body is drained
// unread and never exposed to the simulated caller.
function sendDroppedAckEvent(jobId, payload) {
  return new Promise((resolve, reject) => {
    const data = JSON.stringify(payload);
    const req = http.request(
      new URL(`${cfg.origin}/api/worker/v1/jobs/${encodeURIComponent(jobId)}/events`),
      {
        method: 'POST',
        headers: {
          ...workerHeaders(),
          'Content-Type': 'application/json',
          'Content-Length': Buffer.byteLength(data),
        },
      },
      (res) => {
        const committedStatus = res.statusCode;
        res.resume();
        res.once('end', () => resolve(committedStatus));
        res.once('error', () => resolve(committedStatus));
      },
    );
    req.on('error', reject);
    req.end(data);
  });
}

async function oauthLogin(context, choice, mode = '') {
  const page = await newPage(context);
  const statuses = [];
  const onResponse = (res) => {
    let pathname = '';
    try {
      pathname = new URL(res.url()).pathname;
    } catch {}
    statuses.push(`${res.status()} ${pathname}`);
  };
  page.on('response', onResponse);
  try {
    const loginPath = mode ? `/auth/login?mode=${encodeURIComponent(mode)}` : '/auth/login';
    await page.goto(`${cfg.origin}${loginPath}`, { waitUntil: 'domcontentloaded' });
    const label = choice === 'operator' ? 'Continue as operator' : 'Continue as outsider';
    await page.getByRole('button', { name: label }).click();
    await page.waitForURL(`${cfg.origin}/`, { timeout: 10000 });
    return page;
  } catch {
    let pathname = '';
    try {
      pathname = new URL(page.url()).pathname;
    } catch {}
    throw new Error(
      `OAuth login failed: pathname=${pathname || '(none)'} responses=${statuses.join(', ') || '(none)'}`,
    );
  } finally {
    page.off('response', onResponse);
  }
}

const roArgs = [
  '--die-with-parent',
  '--ro-bind',
  '/',
  '/',
  '--dev-bind',
  '/dev',
  '/dev',
];
if (cfg.m3) {
  // The worker writes its private editorial journal under the sandbox while the
  // source folder stays read-only via the later bind.
  roArgs.push('--bind', cfg.sandbox, cfg.sandbox);
}
roArgs.push('--ro-bind', cfg.sourceRoot, cfg.sourceRoot);

function startWorker() {
  if (cfg.ro) {
    return spawnTracked('bwrap', [...roArgs, cfg.workerBin], {}, 'worker');
  }
  return spawnTracked(cfg.workerBin, [], {}, 'worker');
}

async function waitChildExit(child) {
  return new Promise((resolve, reject) => {
    if (child.spawnError) {
      reject(child.spawnError);
      return;
    }
    if (child.exitCode !== null || child.signalCode !== null) {
      resolve([child.exitCode, child.signalCode]);
      return;
    }
    child.once('error', reject);
    child.once('exit', (code, signal) => resolve([code, signal]));
  });
}

async function writeProbe() {
  const script = `
const fs = require('node:fs');
const dir = process.argv[1];
const file = dir + '/.gm-ledger-write-probe';
let chmodded = false, wrote = false;
try { fs.chmodSync(dir, 0o700); chmodded = true; } catch (e) {
  if (e.code !== 'EROFS') { console.error('chmod ' + e.code); process.exit(5); }
}
if (chmodded) {
  try { fs.writeFileSync(file, 'probe'); wrote = true; } catch {}
  try { fs.unlinkSync(file); } catch {}
  try { fs.chmodSync(dir, 0o500); } catch {}
  process.exit(wrote ? 3 : 4);
}
try { fs.writeFileSync(file, 'probe'); } catch (e) {
  if (e.code === 'EROFS' || e.code === 'EACCES') process.exit(0);
  console.error('write ' + e.code); process.exit(6);
}
try { fs.unlinkSync(file); } catch {}
process.exit(2);
`;
  const child = spawnTracked(
    'bwrap',
    [...roArgs, process.execPath, '-e', script, cfg.sourceRoot],
    {},
    'write-probe',
  );
  let code;
  let signal;
  try {
    [code, signal] = await waitChildExit(child);
  } catch (err) {
    throw new Error(`write probe could not start: ${err.message}`);
  }
  assert(code === 0, `write probe failed against read-only mount (code=${code}, signal=${signal}): ${logsOf(child)}`);
}

async function verifyManifest() {
  const expected = JSON.parse(fs.readFileSync(cfg.manifest, 'utf8'));
  const actual = [];
  const walk = (dir) => {
    const st = fs.lstatSync(dir);
    assert(!st.isSymbolicLink() && st.isDirectory(), `unexpected source entry at ${dir}`);
    const relBase = path.relative(cfg.sourceRoot, dir).split(path.sep).join('/') || '.';
    actual.push({ path: relBase, type: 'directory', mode: st.mode & 0o777 });
    for (const name of fs.readdirSync(dir).sort()) {
      const full = path.join(dir, name);
      const rel = path.relative(cfg.sourceRoot, full).split(path.sep).join('/');
      const s = fs.lstatSync(full);
      assert(!s.isSymbolicLink(), `symlink in source: ${rel}`);
      if (s.isDirectory()) {
        walk(full);
      } else {
        assert(s.isFile(), `non-regular file in source: ${rel}`);
        actual.push({
          path: rel,
          type: 'file',
          mode: s.mode & 0o777,
          bytes: s.size,
          sha256: sha256(fs.readFileSync(full)),
        });
      }
    }
  };
  walk(cfg.sourceRoot);
  const norm = (entries) =>
    entries
      .map((e) =>
        e.type === 'file'
          ? { path: e.path, type: e.type, mode: e.mode, bytes: e.bytes, sha256: e.sha256 }
          : { path: e.path, type: e.type, mode: e.mode },
      )
      .sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));
  assert(expected.label === cfg.label, 'manifest label mismatch');
  assert(expected.environment === cfg.environment, 'manifest environment mismatch');
  assert(path.resolve(expected.root) === path.resolve(cfg.sourceRoot), 'manifest root mismatch');
  assert(
    isDeepStrictEqual(norm(actual), norm(expected.entries)),
    'source path/hash/mode manifest changed',
  );
}

async function psql(sql) {
  return new Promise((resolve, reject) => {
    const args = [
      '-X',
      '-q',
      '-w',
      '-A',
      '-t',
      '-v',
      'ON_ERROR_STOP=1',
      '-h',
      cfg.db.host,
      '-p',
      String(cfg.db.port || 5432),
      '-U',
      cfg.db.user,
      '-d',
      cfg.db.name,
      '-c',
      sql,
    ];
    const child = spawn('psql', args, { env: baseEnv, stdio: ['ignore', 'pipe', 'pipe'] });
    let out = '';
    let err = '';
    child.stdout.on('data', (d) => (out += d));
    child.stderr.on('data', (d) => (err += d));
    child.on('error', reject);
    child.on('exit', (code) => {
      if (code !== 0) reject(new Error(`psql failed (${code}): ${err.trim()}`));
      else resolve(out.trim());
    });
  });
}

function campaignPayload(c, overrides = {}) {
  return {
    name: c.name,
    folderId: c.folderId,
    cast: c.cast.map((m) => ({ id: m.id, character: m.character, discordId: m.discordId })),
    slot: {
      id: c.slot.id,
      number: c.slot.number,
      date: c.slot.date,
      start: c.slot.start,
      durationMinutes: c.slot.durationMinutes,
    },
    ...overrides,
  };
}

async function main() {
  let server = null;
  let worker = null;

  // Read-only mount probe happens before any worker touches the source.
  if (cfg.ro) {
    await writeProbe();
    pass('worker read-only bind mount rejects write probe');
  }

  server = await startServer();
  pass('server started (actual binary)');

  // Anonymous requests are refused with 401 and no leakage.
  for (const p of ['/api/me', '/api/campaigns']) {
    const r = await request(`${cfg.origin}${p}`);
    assert(r.status === 401 && r.body?.error === 'unauthorized', `${p} anonymous status=${r.status}`);
    assert(!r.text.includes(cfg.label), `anonymous ${p} leaked campaign data`);
  }
  pass('anonymous API 401');

  const executablePath = findChrome();
  browser = await chromium.launch({
    headless: true,
    executablePath,
    args: ['--no-sandbox', '--disable-dev-shm-usage'],
  });

  // Real OAuth outsider is authenticated but has no operator grant.
  const outsiderCtx = await browser.newContext();
  try {
    const outsidePage = await oauthLogin(outsiderCtx, 'outsider');
    for (const [route, heading] of [
      ['/', 'Campaigns'],
      ['/schedule', 'Schedule campaigns'],
      ['/schedule/outsider-visible', 'Schedule'],
    ]) {
      await outsidePage.goto(`${cfg.origin}${route}`, { waitUntil: 'domcontentloaded' });
      await outsidePage.getByRole('heading', { name: heading, exact: true }).waitFor({ timeout: 10000 });
      assert(
        (await outsidePage.getByText('Access denied. This account does not have operator access.').count()) === 0,
        `outsider denied legitimate Schedule UI route ${route}`,
      );
    }
    await outsidePage.goto(`${cfg.origin}/campaigns/local`, { waitUntil: 'domcontentloaded' });
    await outsidePage
      .getByText('Access denied. This account does not have operator access.')
      .waitFor({ timeout: 10000 });
    const meOut = await ctxReq(outsiderCtx, '/api/me');
    assert(meOut.status === 200 && meOut.body.account.operator === false, 'outsider /api/me');
    for (const [method, p, body] of [
      ['GET', '/api/campaigns'],
      ['GET', '/api/folders'],
      ['POST', '/api/campaigns'],
    ]) {
      const r = await ctxReq(outsiderCtx, p, {
        method,
        headers: { Origin: cfg.origin, 'X-CSRF-Token': meOut.body.csrf },
        body: method === 'POST' ? campaignPayload({
          name: 'Should not create',
          folderId: cfg.folderId,
          cast: [],
          slot: { number: 1, date: '2020-01-01', start: '2020-01-01T00:00:00Z', durationMinutes: 1 },
        }) : undefined,
      });
      assert(r.status === 403 && r.body?.error === 'forbidden', `outsider ${method} ${p} status=${r.status}`);
    }
  } finally {
    await outsiderCtx.close();
  }
  pass('real OAuth outsider denied 403');

  // Real OAuth operator.
  const opCtx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const opPage = await oauthLogin(opCtx, 'operator');
  await opPage.getByText('Signed in as Fixture Operator').waitFor({ timeout: 10000 });
  const me = await ctxReq(opCtx, '/api/me');
  assert(me.status === 200 && me.body.account.id === 'fixture-operator' && me.body.account.operator, 'operator session');
  const csrf = me.body.csrf;

  // Worker discovers the permitted folder while online.
  worker = startWorker();
  const foldersOnline = await waitUntil(
    async () => {
      if (worker.spawnError) throw fatalError(worker.spawnError.message);
      if (worker.exitCode !== null) throw fatalError(`worker exited: ${logsOf(worker)}`);
      const r = await ctxReq(opCtx, '/api/folders');
      if (
        r.status === 200 &&
        r.body.worker?.online === true &&
        r.body.folders.some((f) => f.id === cfg.folderId && f.label === cfg.label)
      ) {
        return r.body;
      }
      return null;
    },
    15000,
    200,
    'worker did not come online with permitted folder',
  );
  assert(foldersOnline.folders.length === 1, 'unexpected discovered folder count');
  pass(`worker online discovery (${cfg.label})`);

  // Operator creates one synthetic campaign through the browser test-only harness.
  await opPage.goto(`${cfg.origin}/campaigns/new`, { waitUntil: 'domcontentloaded' });
  await opPage.getByRole('heading', { name: 'Configure new campaign' }).waitFor();
  await waitUntil(
    async () =>
      (await opPage.locator('#campaign-folder option').allTextContents()).includes(cfg.label),
    8000,
    100,
    'folder option did not load in browser',
  );
  const pastDate = new Date(Date.now() - 48 * 60 * 60 * 1000).toISOString().slice(0, 10);
  const pastTime = '18:30';
  await opPage.getByLabel('Name').fill('Fictional Lanterns');
  await opPage.getByLabel('Folder').selectOption(cfg.folderId);
  const castRows = opPage.locator('.cast-row');
  await castRows.nth(0).getByLabel('Character').fill('Mara Quill');
  await opPage.getByRole('button', { name: 'Add cast member' }).click();
  await castRows.nth(1).getByLabel('Character').fill('Orrin Vale');
  await opPage.getByLabel('Completed session date').fill(pastDate);
  await opPage.getByLabel('UTC time').fill(pastTime);
  await opPage.getByLabel('Number').fill('1');
  await opPage.getByLabel('Duration (minutes)').fill('120');
  const [createResp] = await Promise.all([
    opPage.waitForResponse(
      (r) => r.url() === `${cfg.origin}/api/campaigns` && r.request().method() === 'POST',
    ),
    opPage.getByRole('button', { name: 'Save campaign' }).click(),
  ]);
  assert(createResp.status() === 201, `campaign create status=${createResp.status()}`);
  const created = await createResp.json();
  assert(typeof created.id === 'string' && created.id.length > 0, 'campaign id missing');
  assert(created.revision === 1 && created.name === 'Fictional Lanterns', 'unexpected created campaign');
  assert(created.folderId === cfg.folderId, 'created folder mismatch');
  assert(created.cast.length === 2, 'created cast length');
  for (const m of created.cast) {
    assert(typeof m.id === 'string' && m.id.length > 0, 'cast id is not a non-empty string');
  }
  assert(new Set(created.cast.map((m) => m.id)).size === 2, 'cast ids not unique');
  assert(
    isDeepStrictEqual(created.cast.map((m) => m.character).sort(), ['Mara Quill', 'Orrin Vale']),
    'created cast characters',
  );
  assert(created.slot.number === 1 && created.slot.date === pastDate, 'created slot number/date');
  assert(created.slot.durationMinutes === 120, 'created slot duration');
  const startMs = Date.parse(created.slot.start);
  assert(Number.isFinite(startMs), 'created slot start invalid');
  assert(
    created.slot.start === `${pastDate}T${pastTime}:00Z`,
    `created slot start=${created.slot.start}`,
  );
  assert(startMs + 120 * 60000 <= Date.now(), 'created slot is not in the past UTC');
  const campaignId = created.id;
  await opPage.waitForURL(`${cfg.origin}/campaigns/${campaignId}`, { timeout: 10000 });
  await opPage.getByRole('heading', { name: 'Campaign summary' }).waitFor();
  pass('browser campaign create (2 string cast IDs, past UTC slot)');

  // Stop the worker and wait for the 8s online window to close.
  await stopProcess(worker);
  await waitUntil(
    async () => {
      const r = await ctxReq(opCtx, '/api/folders');
      return r.status === 200 && r.body.worker?.online === false;
    },
    15000,
    250,
    'worker did not become offline',
  );
  pass('worker stopped and observed offline');

  // Two tabs: stale save must keep the draft and change nothing.
  const tabA = opPage;
  const tabB = await newPage(opCtx);
  await tabB.goto(`${cfg.origin}/campaigns/${campaignId}`, { waitUntil: 'domcontentloaded' });
  await tabB.getByRole('heading', { name: 'Campaign summary' }).waitFor();
  await tabA.getByLabel('Name').waitFor();
  await tabB.getByLabel('Name').waitFor();
  assert((await tabA.getByLabel('Name').inputValue()) === 'Fictional Lanterns', 'tab A initial value');
  assert((await tabB.getByLabel('Name').inputValue()) === 'Fictional Lanterns', 'tab B initial value');
  await tabB.getByLabel('Name').fill('Saved from Tab B');
  const [saveB] = await Promise.all([
    tabB.waitForResponse(
      (r) =>
        r.url() === `${cfg.origin}/api/campaigns/${campaignId}` &&
        r.request().method() === 'PUT',
    ),
    tabB.getByRole('button', { name: 'Save changes' }).click(),
  ]);
  assert(saveB.status() === 200, `tab B save status=${saveB.status()}`);
  const savedB = await saveB.json();
  assert(savedB.revision === 2 && savedB.name === 'Saved from Tab B', 'tab B save result');
  await tabB.getByText('Campaign saved.').waitFor();
  await tabA.getByLabel('Name').fill('Draft kept in Tab A');
  const [saveA] = await Promise.all([
    tabA.waitForResponse(
      (r) =>
        r.url() === `${cfg.origin}/api/campaigns/${campaignId}` &&
        r.request().method() === 'PUT',
    ),
    tabA.getByRole('button', { name: 'Save changes' }).click(),
  ]);
  assert(saveA.status() === 409, `tab A stale save status=${saveA.status()}`);
  const staleBody = await saveA.json();
  assert(staleBody.error === 'stale_revision', 'stale save error code');
  const staleAlert = tabA.locator('.configure [role="alert"]');
  await staleAlert.getByText('This campaign changed since it was loaded.').waitFor();
  await staleAlert.getByText('Your values are still in the form.').waitFor();
  assert((await tabA.getByLabel('Name').inputValue()) === 'Draft kept in Tab A', 'stale draft lost');
  const afterStale = await ctxReq(opCtx, `/api/campaigns/${campaignId}`);
  assert(
    afterStale.status === 200 &&
      afterStale.body.revision === 2 &&
      afterStale.body.name === 'Saved from Tab B',
    'stale save mutated campaign',
  );
  await tabA.close();
  pass('stale two-tab save kept draft and made no mutation');

  // Wrong cast ID, wrong campaign ID and bad CSRF are refused without mutation.
  const current = afterStale.body;
  const wrongCast = campaignPayload(current, {
    name: 'Should not save wrong cast',
    cast: current.cast.map((m, i) => ({ ...m, id: i === 0 ? 'wrong-cast-id-123' : m.id })),
  });
  const wrongCastResp = await ctxReq(opCtx, `/api/campaigns/${campaignId}`, {
    method: 'PUT',
    headers: { Origin: cfg.origin, 'X-CSRF-Token': csrf, 'If-Match': `"${current.revision}"` },
    body: wrongCast,
  });
  assert(
    wrongCastResp.status === 422 && wrongCastResp.body?.error === 'invalid_request',
    `wrong cast id status=${wrongCastResp.status}`,
  );
  const wrongPathResp = await ctxReq(opCtx, '/api/campaigns/not-the-campaign-id', {
    method: 'PUT',
    headers: { Origin: cfg.origin, 'X-CSRF-Token': csrf, 'If-Match': `"${current.revision}"` },
    body: campaignPayload(current, { name: 'Should not save wrong path' }),
  });
  assert(
    wrongPathResp.status === 404 && wrongPathResp.body?.error === 'not_found',
    `wrong campaign id status=${wrongPathResp.status}`,
  );
  const badCsrfResp = await ctxReq(opCtx, `/api/campaigns/${campaignId}`, {
    method: 'PUT',
    headers: { Origin: cfg.origin, 'X-CSRF-Token': 'not-the-csrf-token', 'If-Match': `"${current.revision}"` },
    body: campaignPayload(current, { name: 'Should not save csrf' }),
  });
  assert(
    badCsrfResp.status === 403 && badCsrfResp.body?.error === 'forbidden',
    `bad csrf status=${badCsrfResp.status}`,
  );
  const afterRejects = await ctxReq(opCtx, `/api/campaigns/${campaignId}`);
  assert(isDeepStrictEqual(afterRejects.body, current), 'rejected API probes mutated campaign');
  pass('wrong cast/path ID rejected; wrong CSRF 403; no mutation');

  // Queue inspection from the browser while worker is offline (tab B has revision 2).
  const mainPage = tabB;
  await mainPage.locator('.inspection').getByText(/Worker offline/).waitFor({ timeout: 12000 });
  const [queueResp] = await Promise.all([
    mainPage.waitForResponse(
      (r) =>
        r.url() === `${cfg.origin}/api/campaigns/${campaignId}/inspection` &&
        r.request().method() === 'POST',
    ),
    mainPage.getByRole('button', { name: 'Queue inspection' }).click(),
  ]);
  assert(queueResp.status() === 201, `queue status=${queueResp.status()}`);
  const queued = await queueResp.json();
  assert(
    queued.workerOnline === false &&
      queued.job?.status === 'queued' &&
      queued.job.attempt === 0 &&
      queued.job.events.length === 0 &&
      queued.job.result === null,
    'offline queue response',
  );
  const jobId = queued.job.id;
  assert(typeof jobId === 'string' && jobId.length > 0, 'job id missing');
  await mainPage.getByText('Inspection request accepted: Queued.').waitFor();
  await mainPage.locator('.inspection-job').getByText('Queued', { exact: true }).waitFor();
  pass('browser offline queue created inspection job');

  // M5.3 synthetic home outage: independent schedule-only campaign and slot while worker is offline.
  const outageCampaignResp = await ctxReq(opCtx, '/api/scheduler/campaigns', {
    method: 'POST',
    headers: { Origin: cfg.origin, 'X-CSRF-Token': csrf },
    body: {
      name: 'M5.3 Synthetic Home Outage',
      shortName: 'M5.3 Home Outage',
      system: 'Synthetic',
      description: 'Synthetic M5.3 schedule-only home-outage campaign',
      gmId: 'fixture-operator',
    },
  });
  assert(
    outageCampaignResp.status === 201,
    `M5.3 schedule campaign status=${outageCampaignResp.status} ${outageCampaignResp.text}`,
  );
  const outageCampaign = outageCampaignResp.body;
  assert(
    outageCampaign.status === 'setup' &&
      outageCampaign.revision === 1 &&
      outageCampaign.gmId === 'fixture-operator' &&
      typeof outageCampaign.id === 'string' &&
      outageCampaign.id.length > 0 &&
      !Object.hasOwn(outageCampaign, 'workerId') &&
      !Object.hasOwn(outageCampaign, 'folderId'),
    `M5.3 independent schedule campaign mismatch: ${outageCampaignResp.text}`,
  );
  const outageDate = new Date(Date.now() + 14 * 24 * 60 * 60 * 1000).toISOString().slice(0, 10);
  const outageStart = `${outageDate}T19:30:00Z`;
  const outageTitle = 'M5.3 Home Outage Slot';
  const outageSlotResp = await ctxReq(opCtx, `/api/scheduler/campaigns/${outageCampaign.id}/slots`, {
    method: 'POST',
    headers: { Origin: cfg.origin, 'X-CSRF-Token': csrf, 'If-Match': '"1"' },
    body: { date: outageDate, start: outageStart, duration: 120, title: outageTitle },
  });
  assert(
    outageSlotResp.status === 201,
    `M5.3 schedule slot status=${outageSlotResp.status} ${outageSlotResp.text}`,
  );
  const outageSlot = outageSlotResp.body;
  assert(
    typeof outageSlot.id === 'string' &&
      outageSlot.id.length > 0 &&
      outageSlot.date === outageDate &&
      outageSlot.start === outageStart &&
      outageSlot.number === 1 &&
      outageSlot.title === outageTitle &&
      outageSlot.revision === 2,
    `M5.3 saved schedule slot mismatch: ${outageSlotResp.text}`,
  );

  // Relaunch the same server binary; session, campaign values and queued job survive.
  await stopProcess(server);
  server = await startServer();
  const reopened = await newPage(opCtx);
  await mainPage.close();
  await reopened.goto(`${cfg.origin}/campaigns/${campaignId}`, { waitUntil: 'domcontentloaded' });
  await reopened.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
  await reopened.getByText('Signed in as Fixture Operator').waitFor();
  const summaryText = await reopened.locator('.summary').innerText();
  for (const needle of [
    'Saved from Tab B',
    cfg.label,
    'Revision',
    '2',
    'Session number',
    '1',
    pastDate,
    '18:30:00',
    '120',
    'Mara Quill',
    'Orrin Vale',
  ]) {
    assert(summaryText.includes(needle), `reopened summary missing ${needle}`);
  }
  assert((await reopened.getByLabel('Name').inputValue()) === 'Saved from Tab B', 'reopened name value');
  assert((await reopened.getByLabel('Completed session date').inputValue()) === pastDate, 'reopened date');
  assert((await reopened.getByLabel('UTC time').inputValue()) === '18:30:00', 'reopened time');
  assert((await reopened.getByLabel('Number').inputValue()) === '1', 'reopened number');
  assert((await reopened.getByLabel('Duration (minutes)').inputValue()) === '120', 'reopened duration');
  const afterRestart = await ctxReq(opCtx, `/api/campaigns/${campaignId}/inspection`);
  assert(
    afterRestart.status === 200 &&
      afterRestart.body.workerOnline === false &&
      afterRestart.body.job.id === jobId &&
      afterRestart.body.job.status === 'queued',
    'queued job did not survive server restart',
  );
  await reopened.locator('.inspection-job').getByText('Queued', { exact: true }).waitFor({ timeout: 10000 });
  pass('server binary relaunch kept session, values and queued job');

  const outageSlotsAfterRestart = await ctxReq(opCtx, `/api/scheduler/campaigns/${outageCampaign.id}/slots`);
  assert(
    outageSlotsAfterRestart.status === 200 && Array.isArray(outageSlotsAfterRestart.body),
    `M5.3 schedule slots after restart status=${outageSlotsAfterRestart.status} ${outageSlotsAfterRestart.text}`,
  );
  const persistedOutageSlot = outageSlotsAfterRestart.body.find((slot) => slot.id === outageSlot.id);
  assert(
    persistedOutageSlot?.date === outageDate &&
      persistedOutageSlot?.number === 1 &&
      persistedOutageSlot?.title === outageTitle,
    `M5.3 stored schedule slot lost after restart: ${outageSlotsAfterRestart.text}`,
  );
  pass('M5.3 schedule-only campaign slot date/number/title survived offline server restart');

  // Concurrent claim probes with fixed request IDs.
  const idA = 'a'.repeat(64);
  const idB = 'b'.repeat(64);
  const claimStart = Date.now();
  const [c1a, c1b] = await Promise.all([workerClaim(idA), workerClaim(idB)]);
  const assignedPair = [
    [idA, c1a],
    [idB, c1b],
  ].find(([, r]) => r.status === 200);
  const emptyPair = [
    [idA, c1a],
    [idB, c1b],
  ].find(([, r]) => r.status === 204);
  assert(assignedPair && emptyPair, `concurrent claim statuses ${c1a.status}/${c1b.status}`);
  assert(emptyPair[1].text === '', '204 claim body not empty');
  const assignedRid = assignedPair[0];
  const emptyRid = emptyPair[0];
  const assignedBody = assignedPair[1].body;
  assert(
    assignedBody.id === jobId && assignedBody.attempt === 1 && assignedBody.input?.folderId === cfg.folderId,
    'assigned claim body mismatch',
  );
  assert(assignedBody.input.cast.length === 2, 'claim snapshot cast count');
  const [c2a, c2b] = await Promise.all([workerClaim(idA), workerClaim(idB)]);
  const byRid2 = new Map([
    [idA, c2a],
    [idB, c2b],
  ]);
  assert(byRid2.get(assignedRid).status === 200, 'assigned claim replay status');
  assert(
    isDeepStrictEqual(byRid2.get(assignedRid).body, assignedBody),
    'assigned claim replay body changed',
  );
  assert(byRid2.get(emptyRid).status === 204 && byRid2.get(emptyRid).text === '', 'empty claim replay');
  pass('concurrent claims: one assigned/one 204; identical replays');

  // Mixed environment and wrong folder heartbeat are rejected.
  const mixed = await workerClaim('c'.repeat(64), { 'X-Ledger-Environment': 'synthetic-mixed-other' });
  assert(mixed.status === 403 && mixed.body?.error === 'forbidden', `mixed env status=${mixed.status}`);
  const wrongToken = await request(`${cfg.origin}/api/worker/v1/claim`, {
    method: 'POST',
    headers: { ...workerHeaders(), Authorization: 'Bearer wrong-token' },
    body: { requestId: 'd'.repeat(64) },
  });
  assert(wrongToken.status === 401 && wrongToken.body?.error === 'unauthorized', `wrong token status=${wrongToken.status}`);
  const wrongFolder = await request(`${cfg.origin}/api/worker/v1/heartbeat`, {
    method: 'POST',
    headers: workerHeaders(),
    body: { folderId: 'f'.repeat(64), label: 'Wrong Folder' },
  });
  assert(
    wrongFolder.status === 422 && wrongFolder.body?.error === 'invalid_folder',
    `wrong folder heartbeat status=${wrongFolder.status}`,
  );
  const foldersAfterWrong = await ctxReq(opCtx, '/api/folders');
  assert(
    foldersAfterWrong.body.folders.length === 1 &&
      foldersAfterWrong.body.folders[0].id === cfg.folderId &&
      foldersAfterWrong.body.folders[0].label === cfg.label,
    'wrong folder was registered',
  );
  pass('mixed environment 403, wrong token 401, wrong folder 422 rejected');

  // Verify the 8 second lease, let it expire, then reject stale event/settle.
  const liveJob = await request(`${cfg.origin}/api/worker/v1/jobs/${jobId}`, {
    headers: workerHeaders(),
  });
  assert(
    liveJob.status === 200 &&
      liveJob.body.status === 'leased' &&
      liveJob.body.attempt === 1 &&
      liveJob.body.events.length === 0 &&
      liveJob.body.result === null &&
      typeof liveJob.body.deadline === 'string',
    'pre-claim worker job readback',
  );
  const deadlineMs = Date.parse(liveJob.body.deadline);
  const leaseMs = deadlineMs - claimStart;
  assert(leaseMs >= 6500 && leaseMs <= 9500, `lease duration was not ~8s (${leaseMs}ms)`);

  // Attempt 1 sends its event, but the acknowledgement is lost before the
  // worker sees it. The server commits seq 1; the caller only knew it sent.
  const attempt1Event = { attempt: 1, seq: 1, stage: 'inspect' };
  const droppedAckStatus = await sendDroppedAckEvent(jobId, attempt1Event);
  assert(droppedAckStatus === 200, `dropped-ack event committed status=${droppedAckStatus}`);
  const replayDuringLease = await request(`${cfg.origin}/api/worker/v1/jobs/${jobId}/events`, {
    method: 'POST',
    headers: workerHeaders(),
    body: attempt1Event,
  });
  assert(
    replayDuringLease.status === 200 &&
      replayDuringLease.body.attempt === 1 &&
      isDeepStrictEqual(replayDuringLease.body.events, [{ seq: 1, stage: 'inspect' }]),
    `duplicate in-flight event replay status=${replayDuringLease.status}`,
  );
  const outOfOrderEvent = await request(`${cfg.origin}/api/worker/v1/jobs/${jobId}/events`, {
    method: 'POST',
    headers: workerHeaders(),
    body: { attempt: 1, seq: 2, stage: 'inspect' },
  });
  assert(
    outOfOrderEvent.status === 422 && outOfOrderEvent.body?.error === 'invalid_request',
    `out-of-order seq2 status=${outOfOrderEvent.status}`,
  );
  pass(
    'attempt 1 dropped-ack event persisted once; identical replay 200; out-of-order seq2 422 invalid_request',
  );

  const waitMs = deadlineMs - Date.now() + 300;
  if (waitMs > 0) await sleep(waitMs);
  const staleEvent = await request(`${cfg.origin}/api/worker/v1/jobs/${jobId}/events`, {
    method: 'POST',
    headers: workerHeaders(),
    body: { attempt: 1, seq: 1, stage: 'inspect' },
  });
  assert(
    staleEvent.status === 409 && staleEvent.body?.error === 'stale_generation',
    `stale event status=${staleEvent.status}`,
  );
  const expectedResult = {
    glossaryPresent: true,
    notesPresent: true,
    rosterConsistent: true,
    castCount: 2,
  };
  const staleSettle = await request(`${cfg.origin}/api/worker/v1/jobs/${jobId}/settle`, {
    method: 'POST',
    headers: workerHeaders(),
    body: { attempt: 1, result: expectedResult },
  });
  assert(
    staleSettle.status === 409 && staleSettle.body?.error === 'stale_generation',
    `stale settle status=${staleSettle.status}`,
  );
  const expiredJob = await request(`${cfg.origin}/api/worker/v1/jobs/${jobId}`, {
    headers: workerHeaders(),
  });
  assert(
    expiredJob.body.status === 'leased' &&
      expiredJob.body.attempt === 1 &&
      isDeepStrictEqual(expiredJob.body.events, [{ seq: 1, stage: 'inspect' }]) &&
      expiredJob.body.result === null,
    'stale calls mutated expired job',
  );
  pass('8s lease expired; attempt 1 kept one persisted event; stale event and settle rejected 409');

  // Actual worker reconnects, reclaims attempt 2, and produces one verified result/event.
  worker = startWorker();
  const verified = await waitUntil(
    async () => {
      if (worker.spawnError) throw fatalError(worker.spawnError.message);
      if (worker.exitCode !== null) throw fatalError(`worker exited: ${logsOf(worker)}`);
      const r = await ctxReq(opCtx, `/api/campaigns/${campaignId}/inspection`);
      if (r.status === 200 && r.body.job?.status === 'succeeded') return r.body;
      return null;
    },
    15000,
    200,
    'real worker did not settle inspection',
  );
  assert(verified.job.id === jobId && verified.job.attempt === 2, 'worker reclaim attempt mismatch');
  assert(verified.job.events.length === 1, `expected 1 event, got ${verified.job.events.length}`);
  assert(
    isDeepStrictEqual(verified.job.events[0], { seq: 1, stage: 'inspect' }),
    'unexpected event payload',
  );
  assert(isDeepStrictEqual(verified.job.result, expectedResult), 'unexpected verified result');
  await reopened.reload({ waitUntil: 'domcontentloaded' });
  await reopened.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
  const statusLine = await reopened.locator('.inspection-job p[role="status"]').innerText();
  assert(
    statusLine.includes('Verified inspection') && statusLine.includes('attempt 2'),
    `UI status line: ${statusLine}`,
  );
  const eventItems = await reopened.locator('.inspection-events li').allTextContents();
  assert(eventItems.length === 1 && eventItems[0].includes('#1 inspect'), 'UI event list mismatch');
  const resultPairs = await reopened.locator('.verified-inspection dl > div').evaluateAll((nodes) =>
    Object.fromEntries(
      nodes.map((n) => [n.querySelector('dt')?.textContent?.trim(), n.querySelector('dd')?.textContent?.trim()]),
    ),
  );
  assert(
    isDeepStrictEqual(resultPairs, {
      'Glossary present': 'Yes',
      'Notes present': 'Yes',
      'Roster consistent': 'Yes',
      'Cast count': '2',
    }),
    `UI verified result mismatch: ${JSON.stringify(resultPairs)}`,
  );
  pass('real worker reclaim showed one verified result and 1 event');

  // Replays after the terminal result.
  const eventReplay = await request(`${cfg.origin}/api/worker/v1/jobs/${jobId}/events`, {
    method: 'POST',
    headers: workerHeaders(),
    body: { attempt: 2, seq: 1, stage: 'inspect' },
  });
  assert(
    eventReplay.status === 409 && eventReplay.body?.error === 'stale_generation',
    `terminal event replay status=${eventReplay.status}`,
  );
  const settleReplay = await request(`${cfg.origin}/api/worker/v1/jobs/${jobId}/settle`, {
    method: 'POST',
    headers: workerHeaders(),
    body: { attempt: 2, result: expectedResult },
  });
  assert(
    settleReplay.status === 200 &&
      settleReplay.body.status === 'succeeded' &&
      settleReplay.body.attempt === 2 &&
      isDeepStrictEqual(settleReplay.body.result, expectedResult),
    `settle replay status=${settleReplay.status}`,
  );
  const divergent = await request(`${cfg.origin}/api/worker/v1/jobs/${jobId}/settle`, {
    method: 'POST',
    headers: workerHeaders(),
    body: { attempt: 2, result: { ...expectedResult, glossaryPresent: false } },
  });
  assert(
    divergent.status === 409 && divergent.body?.error === 'conflict',
    `divergent settle status=${divergent.status}`,
  );
  pass('terminal event replay 409; settle replay 200; divergent result 409');

  // Durable DB count/readback (also confirms no duplicate result/event/owner).
  const dbRow = await psql(`
    select
      (select count(*) from job),
      (select count(*) from job_event),
      (select string_agg(attempt::text || ':' || seq::text, ',' order by attempt, seq) from job_event),
      (select count(*) from job_event where attempt = (select attempt from job)),
      (select count(*) from campaign),
      (select count(*) from cast_member),
      (select status from job),
      (select attempt from job),
      (select result->>'glossaryPresent' from job),
      (select result->>'notesPresent' from job),
      (select result->>'rosterConsistent' from job),
      (select result->>'castCount' from job)
  `);
  assert(
    dbRow === '1|2|1:1,2:1|1|2|3|succeeded|2|true|true|true|2',
    `database readback mismatch: ${dbRow}`,
  );
  pass('DB count/readback: 1 job, 2 events (1 per attempt, 1 visible), 3 cast, verified result');

  await stopProcess(worker);
  worker = null;

  // Geometry at narrow phone and desktop widths.
  const geometrySelectors =
    'a, button, input, select, .app, .summary, .configure, .inspection, .actions, .editorial, .editorial-preview, .editorial-draft';
  for (const width of [320, 390, 1440]) {
    await assertGeometry(reopened, width, geometrySelectors, 'M1');
  }
  await reopened.setViewportSize({ width: 1440, height: 900 });
  pass('geometry 320/390/1440: no horizontal overflow or clipped controls');

  // Reload the preview/detail and test Back navigation.
  await reopened.reload({ waitUntil: 'domcontentloaded' });
  await reopened.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
  await reopened.getByText('Signed in as Fixture Operator').waitFor();
  assert((await reopened.getByLabel('Name').inputValue()) === 'Saved from Tab B', 'reload lost name');
  await reopened.locator('.verified-inspection').waitFor({ timeout: 10000 });

  // Keyboard focus proof at the verified detail state.
  const roleSelect = reopened
    .getByRole('form', { name: 'Act as GM' })
    .locator('select#role-act-as');
  await roleSelect.waitFor({ state: 'visible', timeout: 10000 });
  await reopened
    .locator('nav[aria-label="Primary"]')
    .getByRole('link', { name: 'Schedule' })
    .focus();
  await reopened.keyboard.press('Tab');
  const readFocusProof = () =>
    reopened.evaluate(() => {
      const el = document.activeElement;
      if (!el) return null;
      const style = getComputedStyle(el);
      const rect = el.getBoundingClientRect();
      const visible =
        style.display !== 'none' &&
        style.visibility !== 'hidden' &&
        style.opacity !== '0' &&
        rect.width > 0 &&
        rect.height > 0 &&
        rect.bottom > 0 &&
        rect.right > 0 &&
        rect.top < window.innerHeight &&
        rect.left < window.innerWidth &&
        (!el.checkVisibility ||
          el.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true }));
      const outline =
        style.outlineStyle !== 'none' &&
        style.outlineStyle !== 'hidden' &&
        parseFloat(style.outlineWidth) > 0 &&
        style.outlineColor !== 'transparent' &&
        style.outlineColor !== 'rgba(0, 0, 0, 0)';
      return {
        tag: el.tagName.toLowerCase(),
        id: el.id,
        focusVisible: el.matches(':focus-visible'),
        visible,
        outline,
        outlineStyle: style.outlineStyle,
        outlineWidth: style.outlineWidth,
        outlineColor: style.outlineColor,
      };
    });
  let focusProof = await readFocusProof();
  assert(
    focusProof?.tag === 'select' &&
      focusProof.id === 'role-act-as' &&
      focusProof.focusVisible &&
      focusProof.visible &&
      focusProof.outline,
    `keyboard Act as GM selector focus proof failed: ${JSON.stringify(focusProof)}`,
  );
  await reopened.keyboard.press('Tab');
  focusProof = await readFocusProof();
  assert(
    focusProof?.tag === 'input' &&
      focusProof.id === 'campaign-name' &&
      focusProof.focusVisible &&
      focusProof.visible &&
      focusProof.outline,
    `keyboard campaign Name focus proof failed: ${JSON.stringify(focusProof)}`,
  );
  const screenshotPath = resolveScreenshotPath();
  if (screenshotPath) {
    await reopened.screenshot({ path: screenshotPath, fullPage: true });
  }
  pass('keyboard Tab focused Act as GM selector and campaign Name with visible outlines');

  await reopened.goto(`${cfg.origin}/campaigns/local`, { waitUntil: 'domcontentloaded' });
  await reopened.waitForURL(`${cfg.origin}/campaigns/local`, { timeout: 10000 });
  await reopened.getByRole('heading', { name: 'Campaigns' }).waitFor();
  const listLink = reopened.getByRole('link', { name: 'Saved from Tab B' });
  await listLink.waitFor();
  await listLink.click();
  await reopened.waitForURL(`${cfg.origin}/campaigns/${campaignId}`, { timeout: 10000 });
  await reopened.getByRole('heading', { name: 'Campaign summary' }).waitFor();
  await reopened.goBack();
  await reopened.waitForURL(`${cfg.origin}/campaigns/local`, { timeout: 10000 });
  await reopened.getByRole('link', { name: 'Saved from Tab B' }).waitFor();
  assert(!reopened.url().includes(`/campaigns/${campaignId}`), 'Back did not return to list');
  pass('reload and Back navigation kept session and verified view');

  if (cfg.m3) {
    const sqlLiteral = (value) => `'${String(value).replaceAll("'", "''")}'`;
    const castIdByName = Object.fromEntries(created.cast.map((m) => [m.character, m.id]));
    const slotId = created.slot.id;
    const m3Revision = current.revision + 1;
    const editorialBase = `/api/campaigns/${campaignId}/slots/${slotId}/editorial`;
    const previewPath = `${editorialBase}/preview`;
    const pdfPath = `${editorialBase}/pdf?kind=full`;
    const previewUrl = `${cfg.origin}${previewPath}`;
    const editorialStateDir = path.join(cfg.sandbox, 'editorial-state');
    const expectedDraft =
      'Session recap\n' +
      '[1] Mara Quill: The paper beacon is lit.\n' +
      '[2] Orrin Vale: Keep the map dry.\n' +
      '[3] Niko Vane: The beacon stays private.\n';
    const secretNeedles = [
      'Private Recap Fixture.zip',
      'private-recap',
      'rec-private-recap-fixture',
      'Mara Quill',
      'Orrin Vale',
      'Niko Vane',
      'Lantern Keeper',
      'Cartographer',
      'Fixture GM',
      'Session recap',
      'The paper beacon is lit.',
      'Keep the map dry.',
      'The beacon stays private.',
      '900000000000000001',
      '900000000000000002',
      '900000000000000003',
      '900000000000000008',
      '900000000000000009',
    ];
    const assertStatusView = (res, expectedStatus, expectedId, label) => {
      assert(res.status === 200, `${label} status=${res.status}`);
      assert(res.body?.status === expectedStatus, `${label} status=${res.body?.status}`);
      if (expectedId !== undefined) assert(res.body?.id === expectedId, `${label} id=${res.body?.id}`);
      const keys = Object.keys(res.body || {}).sort();
      assert(
        keys.every((key) => ['id', 'status', 'reason'].includes(key)),
        `${label} returned extra fields: ${keys.join(', ')}`,
      );
      for (const needle of secretNeedles) {
        assert(!res.text.includes(needle), `${label} leaked ${needle}`);
      }
    };

    const mutated = await psql(`
      begin;
      insert into account (id, name) values ('900000000000000001', 'Fixture GM')
        on conflict (id) do nothing;
      update campaign
      set gm_id = '900000000000000001',
          settings = jsonb_build_object(
            'mode', 'full',
            'guildId', '900000000000000008',
            'recordingChannelId', '900000000000000009'
          ),
          revision = revision + 1
      where id = ${sqlLiteral(campaignId)} and revision = ${current.revision};
      update slot
      set date = '2025-01-15',
          start_at = '2025-01-15T18:30:00Z',
          duration_minutes = 120
      where campaign_id = ${sqlLiteral(campaignId)} and id = ${sqlLiteral(slotId)};
      update cast_member
      set discord_id = '900000000000000002', is_gm = false
      where campaign_id = ${sqlLiteral(campaignId)}
        and id = ${sqlLiteral(castIdByName['Mara Quill'])}
        and retired_at is null;
      update cast_member
      set discord_id = '900000000000000003', is_gm = false
      where campaign_id = ${sqlLiteral(campaignId)}
        and id = ${sqlLiteral(castIdByName['Orrin Vale'])}
        and retired_at is null;
      insert into cast_member (campaign_id, id, character, discord_id, is_gm)
      values (${sqlLiteral(campaignId)}, 'fixture-m3-gm', 'Niko Vane', '900000000000000001', true);
      commit;
      select
        gm_id,
        revision,
        settings->>'mode',
        settings->>'guildId',
        settings->>'recordingChannelId',
        (select count(*) from cast_member where campaign_id = c.id and retired_at is null),
        (select string_agg(character || ':' || coalesce(discord_id, '') || ':' || is_gm::text, ',' order by lower(character))
           from cast_member where campaign_id = c.id and retired_at is null),
        (select date::text || '|' ||
            to_char(start_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') || '|' ||
            duration_minutes
           from slot where campaign_id = c.id and id = ${sqlLiteral(slotId)})
      from campaign c
      where c.id = ${sqlLiteral(campaignId)};
    `);
    const expectedMutation = [
      '900000000000000001',
      String(m3Revision),
      'full',
      '900000000000000008',
      '900000000000000009',
      '3',
      'Mara Quill:900000000000000002:false,Niko Vane:900000000000000001:true,Orrin Vale:900000000000000003:false',
      '2025-01-15|2025-01-15T18:30:00Z|120',
    ].join('|');
    assert(mutated === expectedMutation, `M3 SQL mutation readback mismatch: ${mutated}`);
    pass('M3 fixture campaign/SQL settings, numeric GM cast, and fixed completed slot prepared');

    for (const [method, pathname] of [
      ['GET', editorialBase],
      ['POST', editorialBase],
      ['GET', previewPath],
      ['GET', pdfPath],
    ]) {
      const anon = await request(`${cfg.origin}${pathname}`, { method });
      assert(
        anon.status === 401 && anon.body?.error === 'unauthorized',
        `M3 anonymous ${method} ${pathname} status=${anon.status}`,
      );
      for (const needle of secretNeedles) {
        assert(!anon.text.includes(needle), `M3 anonymous ${method} ${pathname} leaked ${needle}`);
      }
    }
    pass('M3 anonymous editorial status/enqueue/preview/PDF 401 with no leakage');

    const playerCtx = await browser.newContext();
    try {
      await oauthLogin(playerCtx, 'operator', 'player');
      const playerMe = await ctxReq(playerCtx, '/api/me');
      assert(
        playerMe.status === 200 &&
          playerMe.body?.mode === 'player' &&
          playerMe.body?.realAccountId === 'fixture-operator' &&
          playerMe.body?.operator === false &&
          playerMe.body?.account?.operator === false,
        `M3 player session mismatch: ${playerMe.text}`,
      );
      const playerStatus = await ctxReq(playerCtx, editorialBase);
      assert(
        playerStatus.status === 403 && playerStatus.body?.error === 'forbidden',
        `M3 player status=${playerStatus.status}`,
      );
      const playerQueue = await ctxReq(playerCtx, editorialBase, {
        method: 'POST',
        headers: {
          Origin: cfg.origin,
          'X-CSRF-Token': playerMe.body.csrf,
          'If-Match': `"${m3Revision}"`,
        },
      });
      assert(
        playerQueue.status === 403 && playerQueue.body?.error === 'forbidden',
        `M3 player enqueue status=${playerQueue.status}`,
      );
      const playerPreview = await ctxReq(playerCtx, previewPath);
      assert(
        playerPreview.status === 403 && playerPreview.body?.error === 'forbidden',
        `M3 player preview status=${playerPreview.status}`,
      );
      const playerPdf = await ctxReq(playerCtx, pdfPath);
      assert(
        playerPdf.status === 403 && playerPdf.body?.error === 'forbidden',
        `M3 player PDF status=${playerPdf.status}`,
      );
      for (const res of [playerStatus, playerQueue, playerPreview, playerPdf]) {
        for (const needle of secretNeedles) {
          assert(!res.text.includes(needle), `M3 player response leaked ${needle}`);
        }
      }
    } finally {
      await playerCtx.close();
    }
    pass('M3 explicit player (operator OAuth account) denied 403 for status/enqueue/preview/PDF');

    const statusNone = await ctxReq(opCtx, editorialBase);
    assertStatusView(statusNone, 'none', undefined, 'M3 owner status before queue');

    const noCsrf = await ctxReq(opCtx, editorialBase, {
      method: 'POST',
      headers: { Origin: cfg.origin, 'If-Match': `"${m3Revision}"` },
    });
    assert(
      noCsrf.status === 403 && noCsrf.body?.error === 'forbidden',
      `M3 missing CSRF status=${noCsrf.status}`,
    );
    const staleIfMatch = await ctxReq(opCtx, editorialBase, {
      method: 'POST',
      headers: {
        Origin: cfg.origin,
        'X-CSRF-Token': csrf,
        'If-Match': `"${m3Revision - 1}"`,
      },
    });
    assert(
      staleIfMatch.status === 409 && staleIfMatch.body?.error === 'stale_revision',
      `M3 stale If-Match status=${staleIfMatch.status}`,
    );
    const statusAfterRejects = await ctxReq(opCtx, editorialBase);
    assertStatusView(statusAfterRejects, 'none', undefined, 'M3 owner status after rejected queue');
    pass('M3 missing CSRF 403 and stale If-Match 409 created no run');

    await waitUntil(
      async () => {
        const r = await ctxReq(opCtx, '/api/folders');
        return r.status === 200 && r.body.worker?.online === false;
      },
      15000,
      250,
      'M3 worker did not become offline before queue',
    );
    await reopened.getByRole('link', { name: 'Saved from Tab B' }).click();
    await reopened.waitForURL(`${cfg.origin}/campaigns/${campaignId}`, { timeout: 10000 });
    await reopened.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
    assert((await reopened.getByLabel('Completed session date').inputValue()) === '2025-01-15', 'M3 date not reloaded');
    assert((await reopened.getByLabel('UTC time').inputValue()) === '18:30:00', 'M3 time not reloaded');
    assert((await reopened.getByLabel('Duration (minutes)').inputValue()) === '120', 'M3 duration not reloaded');
    const m3Editorial = reopened.locator('.editorial');
    await m3Editorial.getByRole('heading', { name: 'Private editorial' }).waitFor({ timeout: 10000 });
    await m3Editorial.locator('.editorial-status').getByText('Not queued', { exact: true }).waitFor({ timeout: 10000 });

    const [queueUiResp] = await Promise.all([
      reopened.waitForResponse(
        (r) => r.url() === `${cfg.origin}${editorialBase}` && r.request().method() === 'POST',
      ),
      m3Editorial.getByRole('button', { name: 'Queue private recap' }).click(),
    ]);
    assert(queueUiResp.status() === 201, `M3 queue button status=${queueUiResp.status()}`);
    const queuedView = await queueUiResp.json();
    assert(
      /^[0-9a-f]{64}$/.test(queuedView.id || '') && queuedView.status === 'queued',
      `M3 queue response=${JSON.stringify(queuedView)}`,
    );
    const runId = queuedView.id;
    await m3Editorial.locator('.editorial-status').getByText('Queued', { exact: true }).waitFor({ timeout: 10000 });
    await m3Editorial
      .getByText('Queued. Work waits safely while the worker is offline and starts when the worker reconnects.', {
        exact: false,
      })
      .waitFor({ timeout: 10000 });

    const statusQueued = await ctxReq(opCtx, editorialBase);
    assertStatusView(statusQueued, 'queued', runId, 'M3 owner status queued');

    const duplicateQueue = await ctxReq(opCtx, editorialBase, {
      method: 'POST',
      headers: {
        Origin: cfg.origin,
        'X-CSRF-Token': csrf,
        'If-Match': `"${m3Revision}"`,
      },
    });
    assert(
      duplicateQueue.status === 200 &&
        duplicateQueue.body?.id === runId &&
        duplicateQueue.body?.status === 'queued',
      `M3 duplicate queue status=${duplicateQueue.status} body=${duplicateQueue.text}`,
    );

    await stopProcess(server);
    server = await startServer();
    const statusAfterServerRestart = await ctxReq(opCtx, editorialBase);
    assertStatusView(statusAfterServerRestart, 'queued', runId, 'M3 owner status after server restart');
    pass('M3 browser queued offline, duplicate 200 same ID, server restart kept queued run');

    worker = startWorker();
    await waitUntil(
      async () => {
        if (worker.spawnError) throw fatalError(worker.spawnError.message);
        if (worker.exitCode !== null) throw fatalError(`M3 worker exited: ${logsOf(worker)}`);
        const r = await ctxReq(opCtx, editorialBase);
        if (r.status === 200 && r.body?.id === runId && r.body?.status === 'held') {
          throw fatalError(`M3 run held: ${r.body.reason}`);
        }
        return r.status === 200 && r.body?.id === runId && r.body?.status === 'ready';
      },
      15000,
      200,
      'M3 worker did not complete private recap',
    );
    const statusReady = await ctxReq(opCtx, editorialBase);
    assertStatusView(statusReady, 'ready', runId, 'M3 owner status ready');

    await reopened.reload({ waitUntil: 'domcontentloaded' });
    await reopened.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
    await m3Editorial.getByRole('heading', { name: 'Private editorial' }).waitFor({ timeout: 10000 });
    await m3Editorial.locator('.editorial-status').getByText('Ready', { exact: true }).waitFor({ timeout: 10000 });
    assert((await m3Editorial.locator('.editorial-preview').count()) === 0, 'M3 preview shown before request');
    assert(
      !(await m3Editorial.innerText()).includes('The paper beacon is lit.'),
      'M3 draft text present before request',
    );

    const [previewResp1] = await Promise.all([
      reopened.waitForResponse((r) => r.url() === previewUrl && r.request().method() === 'GET'),
      m3Editorial.getByRole('button', { name: 'Show private recap' }).click(),
    ]);
    assert(previewResp1.status() === 200, `M3 preview status=${previewResp1.status()}`);
    assert(
      (previewResp1.headers()['cache-control'] || '').toLowerCase().includes('no-store'),
      `M3 preview cache-control=${previewResp1.headers()['cache-control']}`,
    );
    const previewText1 = await previewResp1.text();
    const preview1 = JSON.parse(previewText1);
    assert(preview1.draft === expectedDraft, `M3 mapped draft mismatch: ${JSON.stringify(preview1.draft)}`);
    assert(
      preview1.revision === 1 &&
        preview1.review?.verdict === 'clean' &&
        Array.isArray(preview1.review?.findings) &&
        preview1.review.findings.length === 0,
      `M3 preview review mismatch: ${JSON.stringify(preview1.review)}`,
    );
    assert(preview1.draft.includes('The paper beacon is lit.'), 'M3 known cue text missing');
    await m3Editorial.getByRole('heading', { name: 'Private recap draft' }).waitFor({ timeout: 10000 });
    assert(
      (await m3Editorial.locator('.editorial-draft').textContent()) === expectedDraft,
      'M3 rendered draft mismatch',
    );
    const verdictText = await m3Editorial.locator('.editorial-preview .hint').innerText();
    assert(
      verdictText.includes('Review verdict:') && verdictText.includes('clean') && verdictText.includes('Revision 1'),
      `M3 rendered review verdict=${verdictText}`,
    );

    await m3Editorial.getByRole('button', { name: 'Hide private recap' }).click();
    await m3Editorial.getByRole('button', { name: 'Show private recap' }).waitFor({ timeout: 10000 });
    assert((await m3Editorial.locator('.editorial-preview').count()) === 0, 'M3 Hide kept preview visible');
    const [previewResp2] = await Promise.all([
      reopened.waitForResponse((r) => r.url() === previewUrl && r.request().method() === 'GET'),
      m3Editorial.getByRole('button', { name: 'Show private recap' }).click(),
    ]);
    assert(previewResp2.status() === 200, `M3 replay preview status=${previewResp2.status()}`);
    const previewText2 = await previewResp2.text();
    assert(previewText2 === previewText1, 'M3 preview replay was not byte-for-byte identical');
    assert(
      (previewResp2.headers()['cache-control'] || '').toLowerCase().includes('no-store'),
      'M3 replay preview was not no-store',
    );
    await m3Editorial.getByRole('heading', { name: 'Private recap draft' }).waitFor({ timeout: 10000 });
    pass('M3 browser opened mapped recap/review with no-store and byte-for-byte replay');

    // A valid terminal replay is accepted; a divergent terminal settle changes nothing.
    const validTerminalReplay = await request(`${cfg.origin}/api/worker/v1/editorial/${runId}/settle`, {
      method: 'POST',
      headers: workerHeaders(),
      body: { attempt: 1, status: 'ready' },
    });
    assert(
      validTerminalReplay.status === 204,
      `M3 valid terminal replay status=${validTerminalReplay.status}`,
    );
    const divergentTerminal = await request(`${cfg.origin}/api/worker/v1/editorial/${runId}/settle`, {
      method: 'POST',
      headers: workerHeaders(),
      body: { attempt: 1, status: 'held', reason: 'uncertain' },
    });
    assert(
      divergentTerminal.status === 409 && divergentTerminal.body?.error === 'conflict',
      `M3 divergent terminal settle status=${divergentTerminal.status} body=${divergentTerminal.text}`,
    );
    const statusAfterTerminalProbes = await ctxReq(opCtx, editorialBase);
    assertStatusView(statusAfterTerminalProbes, 'ready', runId, 'M3 owner status after terminal replay probes');
    pass('M3 valid terminal ready replay 204; divergent terminal settle 409 conflict; run stayed ready');

    const readyJournalPath = path.join(editorialStateDir, `${runId}.json`);
    const readyJournalBytes = fs.readFileSync(readyJournalPath);

    const revokedCtx = await browser.newContext();
    try {
      await oauthLogin(revokedCtx, 'operator');
      const revokedMe = await ctxReq(revokedCtx, '/api/me');
      assert(
        revokedMe.status === 200 &&
          revokedMe.body?.account?.id === 'fixture-operator' &&
          revokedMe.body?.account?.operator === true &&
          typeof revokedMe.body?.csrf === 'string' &&
          revokedMe.body.csrf.length > 0,
        `M3 second OP session mismatch: ${revokedMe.text}`,
      );

      await stopProcess(worker);
      worker = null;
      const foldersAfterStop = await ctxReq(opCtx, '/api/folders');
      assert(
        foldersAfterStop.status === 200 && foldersAfterStop.body.worker?.online === true,
        'M3 worker heartbeat was not recent after stopping actual worker',
      );

      const pendingRevokedPreview = ctxReq(revokedCtx, previewPath);
      const previewClaim = await waitUntil(
        async () => {
          const r = await request(`${cfg.origin}/api/worker/v1/editorial/preview/claim`, {
            method: 'POST',
            headers: workerHeaders(),
          });
          if (r.status === 200) return r.body;
          if (r.status !== 204 || r.text !== '') {
            throw fatalError(`M3 preview claim status=${r.status} body=${r.text}`);
          }
          return null;
        },
        2500,
        25,
        'M3 preview request was not claimable',
      );
      assert(
        /^[0-9a-f]{64}$/.test(previewClaim?.id || '') && previewClaim.runId === runId,
        `M3 preview claim mismatch: ${JSON.stringify(previewClaim)}`,
      );
      const revokedLogout = await ctxReq(revokedCtx, '/auth/logout', {
        method: 'POST',
        headers: { Origin: cfg.origin, 'X-CSRF-Token': revokedMe.body.csrf },
      });
      assert(revokedLogout.status === 204, `M3 second OP logout status=${revokedLogout.status}`);
      const revokedReply = await request(
        `${cfg.origin}/api/worker/v1/editorial/preview/${previewClaim.id}`,
        {
          method: 'POST',
          headers: workerHeaders(),
          body: { edition: preview1 },
        },
      );
      assert(revokedReply.status === 204, `M3 preview reply status=${revokedReply.status}`);
      const revokedPreview = await pendingRevokedPreview;
      assert(
        revokedPreview.status === 401 || revokedPreview.status === 403,
        `M3 revoked preview status=${revokedPreview.status} body=${revokedPreview.text}`,
      );
      assert(
        revokedPreview.status === 401
          ? revokedPreview.body?.error === 'unauthorized'
          : revokedPreview.body?.error === 'forbidden',
        `M3 revoked preview error body=${revokedPreview.text}`,
      );
      assert(
        (revokedPreview.headers['cache-control'] || '').toLowerCase().includes('no-store'),
        `M3 revoked preview cache-control=${revokedPreview.headers['cache-control']}`,
      );
      for (const needle of [...secretNeedles, preview1.draft]) {
        assert(!revokedPreview.text.includes(needle), `M3 revoked preview leaked ${needle}`);
      }
      const revokedMeAfter = await ctxReq(revokedCtx, '/api/me');
      assert(
        revokedMeAfter.status === 401 && revokedMeAfter.body?.error === 'unauthorized',
        `M3 revoked session /api/me status=${revokedMeAfter.status}`,
      );
    } finally {
      await revokedCtx.close();
    }
    const opMeAfterRevocation = await ctxReq(opCtx, '/api/me');
    assert(
      opMeAfterRevocation.status === 200 &&
        opMeAfterRevocation.body?.account?.id === 'fixture-operator' &&
        opMeAfterRevocation.body?.account?.operator === true,
      `M3 original OP session affected: ${opMeAfterRevocation.text}`,
    );
    const statusAfterRevocation = await ctxReq(opCtx, editorialBase);
    assertStatusView(statusAfterRevocation, 'ready', runId, 'M3 owner status after revoked preview');
    assert(
      isDeepStrictEqual(fs.readdirSync(editorialStateDir).sort(), [`${runId}.json`]),
      `M3 revoked preview changed journal entries: ${fs.readdirSync(editorialStateDir).sort().join(', ')}`,
    );
    assert(
      fs.readFileSync(readyJournalPath).equals(readyJournalBytes),
      'M3 revoked preview changed ready journal bytes',
    );
    const dbAfterRevocation = await psql(`
      select
        (select count(*) from editorial_run),
        (select status from editorial_run where id = ${sqlLiteral(runId)}),
        (select attempt from editorial_run where id = ${sqlLiteral(runId)}),
        (select revision from editorial_run where id = ${sqlLiteral(runId)}),
        (select (deadline is null)::text from editorial_run where id = ${sqlLiteral(runId)}),
        (select (reason is null)::text from editorial_run where id = ${sqlLiteral(runId)})
    `);
    assert(
      dbAfterRevocation === `1|ready|1|${m3Revision}|true|true`,
      `M3 revoked preview DB readback mismatch: ${dbAfterRevocation}`,
    );
    pass('M3 revoked preview request 401 no-store no bytes; original OP session and fixture unchanged');

    const interruptedSlotId = 'fixture-m3-interrupted-slot';
    const interruptedInsert = await psql(`
      insert into slot (campaign_id, id, number, date, start_at, duration_minutes, m1_manual)
      values (
        ${sqlLiteral(campaignId)},
        ${sqlLiteral(interruptedSlotId)},
        2,
        '2025-01-16',
        '2025-01-16T18:30:00Z',
        120,
        false
      )
      returning campaign_id || '|' || id || '|' || number::text || '|' || date::text || '|' ||
        to_char(start_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') || '|' ||
        duration_minutes::text || '|' || m1_manual::text;
    `);
    assert(
      interruptedInsert === `${campaignId}|${interruptedSlotId}|2|2025-01-16|2025-01-16T18:30:00Z|120|false`,
      `M3 interrupted slot insert mismatch: ${interruptedInsert}`,
    );
    const revisionAfterInterruptedInsert = await psql(
      `select revision::text from campaign where id = ${sqlLiteral(campaignId)}`,
    );
    assert(
      revisionAfterInterruptedInsert === String(m3Revision),
      `M3 interrupted slot changed campaign revision: ${revisionAfterInterruptedInsert}`,
    );
    const interruptedBase = `/api/campaigns/${campaignId}/slots/${interruptedSlotId}/editorial`;
    const interruptedQueue = await ctxReq(opCtx, interruptedBase, {
      method: 'POST',
      headers: {
        Origin: cfg.origin,
        'X-CSRF-Token': csrf,
        'If-Match': `"${m3Revision}"`,
      },
    });
    assert(
      interruptedQueue.status === 201 &&
        interruptedQueue.body?.status === 'queued' &&
        /^[0-9a-f]{64}$/.test(interruptedQueue.body?.id || ''),
      `M3 interrupted queue status=${interruptedQueue.status} body=${interruptedQueue.text}`,
    );
    const interruptedRunId = interruptedQueue.body.id;
    assert(interruptedRunId !== runId, 'M3 interrupted run reused ready run ID');
    const interruptedClaim = await request(`${cfg.origin}/api/worker/v1/editorial/claim`, {
      method: 'POST',
      headers: workerHeaders(),
    });
    assert(
      interruptedClaim.status === 200 &&
        interruptedClaim.body?.id === interruptedRunId &&
        interruptedClaim.body?.attempt === 1 &&
        interruptedClaim.body?.input?.start === '2025-01-16T18:30:00Z' &&
        interruptedClaim.body?.input?.durationMinutes === 120,
      `M3 interrupted claim status=${interruptedClaim.status} body=${interruptedClaim.text}`,
    );
    const advancedDeadline = await psql(`
      update editorial_run
      set deadline = clock_timestamp() - interval '1 second'
      where id = ${sqlLiteral(interruptedRunId)}
        and campaign_id = ${sqlLiteral(campaignId)}
        and slot_id = ${sqlLiteral(interruptedSlotId)}
        and status = 'running'
        and attempt = 1
        and revision = ${m3Revision}
        and deadline > clock_timestamp()
      returning id || '|' || status || '|' || attempt::text || '|' ||
        (deadline <= clock_timestamp())::text || '|' ||
        (reason is null)::text || '|' || revision::text;
    `);
    assert(
      advancedDeadline === `${interruptedRunId}|running|1|true|true|${m3Revision}`,
      `M3 interrupted deadline advance mismatch: ${advancedDeadline}`,
    );
    const lateReadySettle = await request(
      `${cfg.origin}/api/worker/v1/editorial/${interruptedRunId}/settle`,
      {
        method: 'POST',
        headers: workerHeaders(),
        body: { attempt: 1, status: 'ready' },
      },
    );
    assert(
      lateReadySettle.status === 409 && lateReadySettle.body?.error === 'stale_generation',
      `M3 late ready settle status=${lateReadySettle.status} body=${lateReadySettle.text}`,
    );
    const interruptedHeldRow = await psql(`
      select status || '|' || attempt::text || '|' || coalesce(reason, '') || '|' ||
        (deadline is null)::text || '|' || revision::text
      from editorial_run
      where id = ${sqlLiteral(interruptedRunId)}
    `);
    assert(
      interruptedHeldRow === `held|1|uncertain|true|${m3Revision}`,
      `M3 interrupted held readback mismatch: ${interruptedHeldRow}`,
    );
    pass('M3 second synthetic slot queued/claimed while stopped; DB-expired late ready 409 held uncertain attempt 1');

    await waitUntil(
      async () => {
        const r = await ctxReq(opCtx, '/api/folders');
        return r.status === 200 && r.body.worker?.online === false;
      },
      15000,
      250,
      'M3 worker did not become offline after ready',
    );
    const offlinePreview = await ctxReq(opCtx, previewPath);
    assert(
      offlinePreview.status === 503 && offlinePreview.body?.error === 'preview_unavailable',
      `M3 offline preview status=${offlinePreview.status} body=${offlinePreview.text}`,
    );
    assert(
      (offlinePreview.headers['cache-control'] || '').toLowerCase().includes('no-store'),
      `M3 offline preview cache-control=${offlinePreview.headers['cache-control']}`,
    );
    for (const needle of ['Session recap', 'The paper beacon is lit.', 'Mara Quill', 'Orrin Vale', 'Niko Vane']) {
      assert(!offlinePreview.text.includes(needle), `M3 offline preview leaked ${needle}`);
    }
    await reopened.reload({ waitUntil: 'domcontentloaded' });
    await reopened.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
    await m3Editorial.locator('.editorial-status').getByText('Ready', { exact: true }).waitFor({ timeout: 10000 });
    assert((await m3Editorial.locator('.editorial-preview').count()) === 0, 'M3 offline reload showed cached preview');
    assert(
      !(await reopened.locator('body').innerText()).includes('The paper beacon is lit.'),
      'M3 offline reload contained cached draft',
    );
    const [offlineUiResp] = await Promise.all([
      reopened.waitForResponse((r) => r.url() === previewUrl && r.request().method() === 'GET'),
      m3Editorial.getByRole('button', { name: 'Show private recap' }).click(),
    ]);
    assert(offlineUiResp.status() === 503, `M3 offline UI preview status=${offlineUiResp.status()}`);
    const offlineUiBody = await offlineUiResp.text();
    for (const needle of ['Session recap', 'The paper beacon is lit.', 'Mara Quill', 'Orrin Vale', 'Niko Vane']) {
      assert(!offlineUiBody.includes(needle), `M3 offline UI preview leaked ${needle}`);
    }
    assert(
      (offlineUiResp.headers()['cache-control'] || '').toLowerCase().includes('no-store'),
      'M3 offline UI preview was not no-store',
    );
    await m3Editorial
      .getByText('Preview worker unavailable. No draft is cached.', { exact: false })
      .waitFor({ timeout: 10000 });
    assert((await m3Editorial.locator('.editorial-preview').count()) === 0, 'M3 offline UI showed cached preview');
    pass('M3 offline preview 503 with no cached body');

    worker = startWorker();
    await waitUntil(
      async () => {
        if (worker.spawnError) throw fatalError(worker.spawnError.message);
        if (worker.exitCode !== null) throw fatalError(`M3 restarted worker exited: ${logsOf(worker)}`);
        const r = await ctxReq(opCtx, '/api/folders');
        return r.status === 200 && r.body.worker?.online === true;
      },
      15000,
      200,
      'M3 restarted worker did not come online',
    );
    await reopened.reload({ waitUntil: 'domcontentloaded' });
    await reopened.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
    await m3Editorial.locator('.editorial-status').getByText('Ready', { exact: true }).waitFor({ timeout: 10000 });
    assert((await m3Editorial.locator('.editorial-preview').count()) === 0, 'M3 restart reload showed cached preview');
    assert(
      !(await reopened.locator('body').innerText()).includes('The paper beacon is lit.'),
      'M3 restart reload contained cached draft',
    );
    const [restartedPreviewResp] = await Promise.all([
      reopened.waitForResponse((r) => r.url() === previewUrl && r.request().method() === 'GET'),
      m3Editorial.getByRole('button', { name: 'Show private recap' }).click(),
    ]);
    assert(restartedPreviewResp.status() === 200, `M3 restarted preview status=${restartedPreviewResp.status()}`);
    const restartedPreviewText = await restartedPreviewResp.text();
    assert(restartedPreviewText === previewText1, 'M3 preview after worker restart was not byte-for-byte identical');
    assert(
      (restartedPreviewResp.headers()['cache-control'] || '').toLowerCase().includes('no-store'),
      'M3 restarted preview was not no-store',
    );
    const restartedPreview = JSON.parse(restartedPreviewText);
    assert(restartedPreview.draft === preview1.draft, 'M3 draft changed after worker restart');
    await m3Editorial.getByRole('heading', { name: 'Private recap draft' }).waitFor({ timeout: 10000 });
    assert(
      (await m3Editorial.locator('.editorial-draft').textContent()) === expectedDraft,
      'M3 rendered draft changed after worker restart',
    );

    const journalNames = fs.readdirSync(editorialStateDir).sort();
    assert(
      isDeepStrictEqual(journalNames, [`${runId}.json`]),
      `M3 editorial journal entries=${journalNames.join(', ')}`,
    );
    assert(
      (fs.lstatSync(editorialStateDir).mode & 0o777) === 0o700,
      'M3 editorial state directory is not owner-only',
    );
    const journalPath = path.join(editorialStateDir, `${runId}.json`);
    const journalStat = fs.lstatSync(journalPath);
    assert(
      journalStat.isFile() && !journalStat.isSymbolicLink() && (journalStat.mode & 0o777) === 0o600,
      'M3 editorial journal file is not owner-only regular file',
    );
    const journal = JSON.parse(fs.readFileSync(journalPath, 'utf8'));
    assert(
      journal.runId === runId && journal.attempt === 1 && journal.state === 'ready',
      `M3 journal header mismatch: ${JSON.stringify({ runId: journal.runId, attempt: journal.attempt, state: journal.state })}`,
    );
    assert(
      journal.settlement?.attempt === 1 &&
        journal.settlement?.status === 'ready' &&
        !journal.settlement?.reason,
      `M3 journal settlement mismatch: ${JSON.stringify(journal.settlement)}`,
    );
    assert(isDeepStrictEqual(journal.edition, preview1), 'M3 journal edition does not match preview');
    const originalRunScope = `campaign_id = ${sqlLiteral(campaignId)} and slot_id = ${sqlLiteral(slotId)}`;
    const m3DbRow = await psql(`
      select
        (select count(*) from editorial_run where ${originalRunScope}),
        coalesce((select id from editorial_run where ${originalRunScope}), ''),
        coalesce((select status from editorial_run where ${originalRunScope}), ''),
        coalesce((select attempt::text from editorial_run where ${originalRunScope}), ''),
        coalesce((select revision::text from editorial_run where ${originalRunScope}), ''),
        (select count(*) from editorial_run r
          where r.campaign_id = ${sqlLiteral(campaignId)}
            and r.slot_id = ${sqlLiteral(slotId)}
            and (row_to_json(r)::text like '%Session recap%'
              or row_to_json(r)::text like '%The paper beacon is lit.%'
              or row_to_json(r)::text like '%Keep the map dry.%'
              or row_to_json(r)::text like '%The beacon stays private.%'))
    `);
    assert(
      m3DbRow === `1|${runId}|ready|1|${m3Revision}|0`,
      `M3 original-slot DB editorial readback mismatch: ${m3DbRow}`,
    );
    pass('M3 restarted preview matched draft; one journal, original slot one ready DB run attempt 1, no draft in PostgreSQL');

    assert(
      isDeepStrictEqual(fs.readdirSync(editorialStateDir).sort(), [`${runId}.json`]),
      `M3 interrupted run created a journal: ${fs.readdirSync(editorialStateDir).sort().join(', ')}`,
    );
    const interruptedStatusAfterRestart = await ctxReq(opCtx, interruptedBase);
    assertStatusView(
      interruptedStatusAfterRestart,
      'held',
      interruptedRunId,
      'M3 interrupted owner status after worker restart',
    );
    assert(
      interruptedStatusAfterRestart.body?.reason === 'uncertain',
      `M3 interrupted hold reason=${interruptedStatusAfterRestart.body?.reason}`,
    );
    const interruptedRunScope = `campaign_id = ${sqlLiteral(campaignId)} and slot_id = ${sqlLiteral(interruptedSlotId)}`;
    const interruptedDbRow = await psql(`
      select
        (select count(*) from editorial_run),
        (select count(*) from editorial_run where ${interruptedRunScope}),
        coalesce((select id from editorial_run where ${interruptedRunScope}), ''),
        coalesce((select status from editorial_run where ${interruptedRunScope}), ''),
        coalesce((select attempt::text from editorial_run where ${interruptedRunScope}), ''),
        coalesce((select reason from editorial_run where ${interruptedRunScope}), ''),
        coalesce((select (deadline is null)::text from editorial_run where ${interruptedRunScope}), ''),
        coalesce((select revision::text from editorial_run where ${interruptedRunScope}), ''),
        (select count(*) from editorial_run r
          where r.campaign_id = ${sqlLiteral(campaignId)}
            and r.slot_id = ${sqlLiteral(interruptedSlotId)}
            and (row_to_json(r)::text like '%Session recap%'
              or row_to_json(r)::text like '%The paper beacon is lit.%'
              or row_to_json(r)::text like '%Keep the map dry.%'
              or row_to_json(r)::text like '%The beacon stays private.%'))
    `);
    assert(
      interruptedDbRow === `2|1|${interruptedRunId}|held|1|uncertain|true|${m3Revision}|0`,
      `M3 interrupted DB readback mismatch: ${interruptedDbRow}`,
    );
    pass('M3 restarted worker left interrupted run held uncertain attempt 1 without re-claim; still one journal');

    for (const width of [320, 390, 1440]) {
      await assertGeometry(reopened, width, geometrySelectors, 'M3 rendered private preview');
    }
    await reopened.setViewportSize({ width: 1440, height: 900 });
    pass('M3 rendered private preview geometry 320/390/1440');

    await reopened.reload({ waitUntil: 'domcontentloaded' });
    await reopened.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
    await m3Editorial.locator('.editorial-status').getByText('Ready', { exact: true }).waitFor({ timeout: 10000 });
    assert((await m3Editorial.locator('.editorial-preview').count()) === 0, 'M3 reload kept preview');
    assert(
      !(await m3Editorial.innerText()).includes('The paper beacon is lit.'),
      'M3 reload kept draft text',
    );
    await m3Editorial.getByRole('button', { name: 'Show private recap' }).waitFor({ state: 'visible' });
    const [reloadShowResp] = await Promise.all([
      reopened.waitForResponse((r) => r.url() === previewUrl && r.request().method() === 'GET'),
      m3Editorial.getByRole('button', { name: 'Show private recap' }).click(),
    ]);
    assert(
      reloadShowResp.status() === 200 && (await reloadShowResp.text()) === previewText1,
      'M3 explicit reopen after reload did not match preview',
    );
    await m3Editorial.getByRole('heading', { name: 'Private recap draft' }).waitFor({ timeout: 10000 });

    // Browser Back from a visible preview, then Forward, must require an explicit reopen.
    await reopened.goBack();
    await reopened.waitForURL(`${cfg.origin}/campaigns/local`, { timeout: 10000 });
    await reopened.getByRole('heading', { name: 'Campaigns' }).waitFor({ timeout: 10000 });
    await reopened.goForward();
    await reopened.waitForURL(`${cfg.origin}/campaigns/${campaignId}`, { timeout: 10000 });
    await reopened.getByRole('heading', { name: 'Campaign summary' }).waitFor({ timeout: 10000 });
    await m3Editorial.locator('.editorial-status').getByText('Ready', { exact: true }).waitFor({ timeout: 10000 });
    assert((await m3Editorial.locator('.editorial-preview').count()) === 0, 'M3 Back/Forward kept preview');
    assert(
      await m3Editorial.getByRole('button', { name: 'Show private recap' }).isVisible(),
      'M3 Back/Forward did not require explicit preview',
    );
    assert(
      !(await m3Editorial.innerText()).includes('The paper beacon is lit.'),
      'M3 Back/Forward kept draft text',
    );
    pass('M3 reload and Back/Forward require explicit private recap preview');
  }

  // Complete path/hash/mode manifest after all worker activity.
  await verifyManifest();
  pass(cfg.ro ? 'source path/hash/mode manifest intact (read-only mount)' : 'source path/hash/mode manifest intact');

  assert(pageErrors.length === 0, `page errors: ${pageErrors.join(' | ')}`);
  pass('no browser pageerrors');
}

let failed = false;
try {
  await main();
} catch (err) {
  failed = true;
  console.error(`FAIL: ${err && err.message ? err.message : String(err)}`);
  process.exitCode = 1;
} finally {
  await cleanup();
}
if (!failed) process.exitCode = 0;
