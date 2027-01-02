// SPDX-License-Identifier: GPL-3.0-or-later
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { isDeepStrictEqual } from 'node:util';
import { chromium } from '../web/node_modules/playwright-core/index.mjs';

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const sha256 = (data) => crypto.createHash('sha256').update(data).digest('hex');

function assert(ok, message) {
  if (!ok) throw new Error(message);
}

function pass(label) {
  console.log(`ok: ${label}`);
}

function assertKeys(value, keys, label) {
  assert(value && typeof value === 'object' && !Array.isArray(value), `${label} is not an object`);
  const actual = Object.keys(value).sort();
  const expected = [...keys].sort();
  assert(isDeepStrictEqual(actual, expected), `${label} keys=${actual.join(',')} expected=${expected.join(',')}`);
}

const casePath = process.env.LEDGER_TEST_CASE;
assert(casePath, 'LEDGER_TEST_CASE required');
const tc = JSON.parse(fs.readFileSync(casePath, 'utf8'));
const cfg = {
  environment: process.env.LEDGER_ENV || tc.source.environment,
  label: process.env.LEDGER_FOLDER_LABEL || tc.source.label,
  sourceRoot: process.env.LEDGER_TEST_SOURCE || tc.source.root,
  manifest: process.env.LEDGER_TEST_SOURCE_MANIFEST || tc.source.manifest,
  serverBin: process.env.LEDGER_TEST_SERVER_BIN || tc.binaries.server,
  origin: process.env.LEDGER_ORIGIN || tc.origins.server,
  provider: process.env.LEDGER_PROVIDER_ORIGIN || tc.origins.provider,
  sandbox: process.env.LEDGER_SANDBOX || tc.source.sandbox,
  db: {
    ...tc.database,
    host: process.env.LEDGER_TEST_DB_HOST || tc.database?.host,
    port: Number(process.env.LEDGER_TEST_DB_PORT || tc.database?.port || 5432),
    name: process.env.LEDGER_TEST_DB_NAME || tc.database?.name,
    user: process.env.LEDGER_TEST_DB_USER || tc.database?.user,
    socket: process.env.LEDGER_TEST_DB_SOCKET || tc.database?.socket,
  },
};
assert(cfg.origin && cfg.provider && cfg.origin !== cfg.provider, 'invalid origins in test case');
assert(cfg.serverBin && fs.existsSync(cfg.serverBin), `server binary missing: ${cfg.serverBin}`);
fs.accessSync(cfg.serverBin, fs.constants.X_OK);
assert(cfg.sourceRoot && fs.existsSync(cfg.sourceRoot), 'source fixture is missing');
assert(cfg.manifest && fs.existsSync(cfg.manifest), 'source manifest is missing');

const layoutProbePath = process.env.LEDGER_LAYOUT_PROBE;
const layoutProbeSource = layoutProbePath ? fs.readFileSync(layoutProbePath, 'utf8') : '';
function layoutProbeExpression(source) {
  const trimmed = source.trim();
  const expression = trimmed.replace(/;\s*$/, '');
  const invoke = `(async () => { const value = await (${expression}); return typeof value === 'function' ? await value(window.innerWidth) : value; })()`;
  try {
    new Function(`return (${expression});`);
    return invoke;
  } catch {
    return `(async () => {\n${trimmed}\n})()`;
  }
}

const discordKeys = crypto.generateKeyPairSync('ed25519');
const discordAppId = '1234567890123456789';
const discordPublicKey = discordKeys.publicKey
  .export({ format: 'der', type: 'spki' })
  .subarray(-32)
  .toString('hex');
process.env.LEDGER_DISCORD_SYNTHETIC_PUBLIC_KEY = discordPublicKey;
process.env.LEDGER_DISCORD_SYNTHETIC_APP_ID = discordAppId;

async function request(url, { method = 'GET', headers = {}, body, timeout = 6000 } = {}) {
  const res = await fetch(url, {
    method,
    headers: body === undefined ? headers : { 'Content-Type': 'application/json', ...headers },
    body: body === undefined ? undefined : JSON.stringify(body),
    signal: AbortSignal.timeout(timeout),
  });
  const text = await res.text();
  let json = null;
  if (text) {
    try {
      json = JSON.parse(text);
    } catch {}
  }
  return { status: res.status, body: json, text };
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
  return { status: res.status(), body: json, text };
}

async function psql(sql) {
  const env = { ...process.env };
  for (const key of ['PGSERVICE', 'PGHOST', 'PGPORT', 'PGUSER', 'PGDATABASE', 'PGPASSWORD', 'PGPASSFILE']) {
    delete env[key];
  }
  return new Promise((resolve, reject) => {
    const child = spawn(
      'psql',
      [
        '-X', '-q', '-w', '-A', '-t', '-v', 'ON_ERROR_STOP=1',
        '-h', cfg.db.host,
        '-p', String(cfg.db.port || 5432),
        '-U', cfg.db.user,
        '-d', cfg.db.name,
        '-c', sql,
      ],
      { env, stdio: ['ignore', 'pipe', 'pipe'] },
    );
    let out = '';
    let err = '';
    child.stdout.on('data', (chunk) => (out += chunk));
    child.stderr.on('data', (chunk) => (err += chunk));
    child.on('error', reject);
    child.on('exit', (code) => {
      if (code === 0) resolve(out.trim());
      else reject(new Error(`psql failed (${code}): ${err.trim()}`));
    });
  });
}

let databaseVerified = false;
async function verifyDatabase() {
  if (databaseVerified) return;
  assert(cfg.sandbox && path.isAbsolute(cfg.sandbox), 'disposable sandbox missing');
  assert(cfg.db.socketOnly === true, 'test database must be socket-only');
  assert(cfg.db.host && cfg.db.name && cfg.db.user && cfg.db.socket, 'test database config missing');
  assert(fs.existsSync(cfg.db.socket), `database socket missing: ${cfg.db.socket}`);
  assert(
    path.resolve(cfg.db.socket).startsWith(`${path.resolve(cfg.db.host)}${path.sep}`),
    'database socket/host mismatch',
  );
  const rel = path.relative(path.resolve(cfg.sandbox), path.resolve(cfg.db.host));
  assert(rel && !rel.startsWith('..') && !path.isAbsolute(rel), 'database host outside disposable sandbox');
  const identity = await psql(
    `select current_database() || '|' || current_user || '|' || coalesce(inet_server_addr()::text, 'unix')`,
  );
  assert(identity === `${cfg.db.name}|${cfg.db.user}|unix`, `unexpected database identity: ${identity}`);
  databaseVerified = true;
}

function signDiscord(body, timestamp) {
  return crypto.sign(null, Buffer.from(`${timestamp}${body}`), discordKeys.privateKey).toString('hex');
}

async function discordRequest(body, timestamp, signature) {
  const res = await fetch(`${cfg.origin}/api/discord/interactions`, {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
      'X-Signature-Ed25519': signature,
      'X-Signature-Timestamp': timestamp,
    },
    body,
    signal: AbortSignal.timeout(6000),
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
    setCookie: res.headers.get('set-cookie'),
    cacheControl: res.headers.get('cache-control'),
  };
}

let server = null;
let browser = null;
let serverLogs = '';

async function startServer() {
  server = spawn(cfg.serverBin, ['serve'], {
    env: process.env,
    detached: true,
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  server.stdout.on('data', (chunk) => (serverLogs = (serverLogs + chunk).slice(-6000)));
  server.stderr.on('data', (chunk) => (serverLogs = (serverLogs + chunk).slice(-6000)));
  for (let i = 0; i < 150; i++) {
    if (server.exitCode !== null) throw new Error(`server exited ${server.exitCode}: ${serverLogs}`);
    try {
      const r = await request(`${cfg.origin}/health`, { timeout: 1000 });
      if (r.status === 200) return;
    } catch {}
    await sleep(100);
  }
  throw new Error(`server did not become healthy: ${serverLogs}`);
}

async function stopServer() {
  if (!server || server.exitCode !== null || server.signalCode !== null) return;
  const exited = once(server, 'exit').catch(() => {});
  try {
    process.kill(-server.pid, 'SIGTERM');
  } catch {
    try {
      server.kill('SIGTERM');
    } catch {}
  }
  await Promise.race([exited, sleep(5000)]);
  if (server.exitCode === null && server.signalCode === null) {
    try {
      process.kill(-server.pid, 'SIGKILL');
    } catch {}
    await Promise.race([exited, sleep(1000)]);
  }
}

async function cleanup() {
  if (browser) {
    try {
      await browser.close();
    } catch {}
    browser = null;
  }
  await stopServer();
}

process.on('exit', () => {
  if (server && server.exitCode === null && server.signalCode === null) {
    try {
      process.kill(-server.pid, 'SIGKILL');
    } catch {}
  }
});
for (const [sig, code] of [['SIGINT', 130], ['SIGTERM', 143]]) {
  process.on(sig, async () => {
    await cleanup();
    process.exit(code);
  });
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
  ];
  try {
    candidates.push(chromium.executablePath());
  } catch {}
  for (const dir of (process.env.PATH || '').split(path.delimiter)) {
    if (!dir) continue;
    for (const name of ['chromium', 'chromium-browser', 'google-chrome']) {
      candidates.push(path.join(dir, name));
    }
  }
  for (const p of candidates.filter(Boolean)) {
    try {
      fs.accessSync(p, fs.constants.X_OK);
      return p;
    } catch {}
  }
  throw new Error('no Chromium executable found; set CHROME_BIN');
}

async function oauthLogin(context, choice, player = false) {
  const page = await context.newPage();
  await page.goto(`${cfg.origin}/auth/login${player ? '?mode=player' : ''}`, { waitUntil: 'domcontentloaded' });
  const label = choice === 'operator' ? 'Continue as operator' : 'Continue as outsider';
  await page.getByRole('button', { name: label }).click();
  await page.waitForURL(`${cfg.origin}/`, { timeout: 10000 });
  return page;
}

function verifyManifest() {
  const expected = JSON.parse(fs.readFileSync(cfg.manifest, 'utf8'));
  const actual = [];
  const walk = (dir) => {
    const st = fs.lstatSync(dir);
    assert(!st.isSymbolicLink() && st.isDirectory(), `unexpected source entry at ${dir}`);
    actual.push({
      path: path.relative(cfg.sourceRoot, dir).split(path.sep).join('/') || '.',
      type: 'directory',
      mode: st.mode & 0o777,
    });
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
  assert(isDeepStrictEqual(norm(actual), norm(expected.entries)), 'source path/hash/mode manifest changed');
}

function chicagoToday() {
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone: 'America/Chicago',
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).formatToParts(new Date());
  const get = (type) => Number(parts.find((p) => p.type === type).value);
  return { year: get('year'), month: get('month'), day: get('day') };
}

function isoDate(year, month, day) {
  return `${String(year).padStart(4, '0')}-${String(month).padStart(2, '0')}-${String(day).padStart(2, '0')}`;
}

function horizonDate({ year, month, day }) {
  const targetYear = year + 1;
  const days = new Date(Date.UTC(targetYear, month, 0)).getUTCDate();
  return isoDate(targetYear, month, Math.min(day, days));
}

function januaryTuesdays(year) {
  const d = new Date(Date.UTC(year, 0, 1));
  d.setUTCDate(1 + ((2 - d.getUTCDay() + 7) % 7));
  const out = [];
  while (d.getUTCMonth() === 0) {
    out.push(d.toISOString().slice(0, 10));
    d.setUTCDate(d.getUTCDate() + 7);
  }
  return out;
}

async function main() {
  await startServer();
  pass('server started (actual binary)');

  for (const p of ['/api/scheduler/campaigns', '/api/scheduler/keys', '/api/v1/schedule', '/api/v1/campaigns']) {
    const r = await request(`${cfg.origin}${p}`);
    assert(r.status === 401 && r.body?.error === 'unauthorized', `anonymous ${p} status=${r.status}`);
  }
  const anonCreate = await request(`${cfg.origin}/api/scheduler/campaigns`, {
    method: 'POST',
    headers: { Origin: cfg.origin },
    body: { name: 'No auth' },
  });
  assert(anonCreate.status === 401 && anonCreate.body?.error === 'unauthorized', `anonymous POST status=${anonCreate.status}`);
  pass('anonymous scheduler and legacy APIs 401');

  browser = await chromium.launch({
    headless: true,
    executablePath: findChrome(),
    args: ['--no-sandbox', '--disable-dev-shm-usage'],
  });

  const outsiderCtx = await browser.newContext();
  try {
    await oauthLogin(outsiderCtx, 'outsider');
    const meOut = await ctxReq(outsiderCtx, '/api/me');
    assert(meOut.status === 200 && meOut.body.account.operator === false, 'outsider /api/me');
    for (const [method, p, body] of [
      ['GET', '/api/scheduler/campaigns'],
      ['GET', '/api/scheduler/keys'],
      ['GET', '/api/scheduler/notifications/preferences'],
      ['POST', '/api/scheduler/campaigns', { name: 'Should not create' }],
    ]) {
      const r = await ctxReq(outsiderCtx, p, {
        method,
        headers: { Origin: cfg.origin, 'X-CSRF-Token': meOut.body.csrf },
        body,
      });
      assert(r.status === 403 && r.body?.error === 'forbidden', `outsider ${method} ${p} status=${r.status}`);
    }
    const legacyCookie = await ctxReq(outsiderCtx, '/api/v1/schedule');
    assert(legacyCookie.status === 401 && legacyCookie.body?.error === 'unauthorized', 'browser session authorized legacy API');
  } finally {
    await outsiderCtx.close();
  }
  pass('real OAuth outsider denied 403; browser cookie denied legacy 401');

  const opCtx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const opPage = await oauthLogin(opCtx, 'operator');
  const me = await ctxReq(opCtx, '/api/me');
  assert(me.status === 200 && me.body.account.id === 'fixture-operator' && me.body.account.operator === true, 'operator session');
  let csrf = me.body.csrf;
  const mut = (revision) => ({
    Origin: cfg.origin,
    'X-CSRF-Token': csrf,
    ...(revision === undefined ? {} : { 'If-Match': `"${revision}"` }),
  });

  for (const [label, headers] of [
    ['missing', { Origin: cfg.origin }],
    ['wrong', { Origin: cfg.origin, 'X-CSRF-Token': 'wrong' }],
    ['no-origin', { 'X-CSRF-Token': csrf }],
  ]) {
    const r = await ctxReq(opCtx, '/api/scheduler/campaigns', {
      method: 'POST',
      headers,
      body: { name: 'Should not create' },
    });
    assert(r.status === 403 && r.body?.error === 'forbidden', `CSRF ${label} POST status=${r.status}`);
  }
  pass('operator login; missing/wrong CSRF and missing Origin 403');

  const created = await ctxReq(opCtx, '/api/scheduler/campaigns', {
    method: 'POST',
    headers: mut(),
    body: {
      name: 'M2 Synthetic Chicago',
      shortName: 'M2 Chicago',
      system: 'Synthetic',
      description: 'Synthetic M2 harness campaign',
      gmId: 'fixture-operator',
    },
  });
  assert(created.status === 201, `create campaign status=${created.status} ${created.text}`);
  const campaign = created.body;
  assert(
    campaign.status === 'setup' &&
      campaign.revision === 1 &&
      campaign.gmId === 'fixture-operator' &&
      typeof campaign.id === 'string' &&
      campaign.id.length > 0,
    'unexpected created campaign',
  );
  assert(!Object.hasOwn(campaign, 'workerId') && !Object.hasOwn(campaign, 'folderId'), 'campaign unexpectedly worker-bound');
  pass('admin created worker-independent campaign in setup');

  const now = chicagoToday();
  const today = isoDate(now.year, now.month, now.day);
  const horizon = horizonDate(now);
  let janDates = januaryTuesdays(now.year).filter((d) => d > today && d <= horizon);
  if (janDates.length === 0) {
    janDates = januaryTuesdays(now.year + 1).filter((d) => d <= horizon);
  }
  assert(janDates.length > 0, `no future Chicago January Tuesdays in ${today}..${horizon}`);
  const expectedJan = janDates.map((date) => ({
    date,
    start: new Date(`${date}T19:30:00-06:00`).toISOString().replace('.000Z', 'Z'),
  }));
  const rule = {
    effective: janDates[0],
    firstDate: janDates[0],
    localTime: '19:30',
    timezone: 'America/Chicago',
    honorsDst: true,
    pattern: 'weekly',
    duration: 180,
  };

  let rev = 1;
  let r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/rules`, {
    method: 'PUT',
    headers: mut(rev),
    body: rule,
  });
  assert(r.status === 200, `put rule status=${r.status} ${r.text}`);
  for (const key of ['effective', 'firstDate', 'localTime', 'timezone', 'pattern', 'duration']) {
    assert(r.body?.[key] === rule[key], `put rule ${key} mismatch: ${r.text}`);
  }
  assert(r.body.honorsDst === true && r.body.revision === 2, `put rule response mismatch: ${r.text}`);
  rev = 2;
  for (const [action, status, expectedRev] of [
    ['launch', 'active', 3],
    ['pause', 'paused', 4],
    ['activate', 'active', 5],
  ]) {
    r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/status`, {
      method: 'POST',
      headers: mut(rev),
      body: { action },
    });
    assert(
      r.status === 200 && r.body?.status === status && r.body?.revision === expectedRev,
      `status ${action} -> ${r.status} ${r.text}`,
    );
    rev = expectedRev;
  }
  pass('recurrence stored; campaign launched, paused and activated');

  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/slots`);
  assert(r.status === 200 && Array.isArray(r.body), `get slots status=${r.status} ${r.text}`);
  const slots = r.body;
  const janSlots = slots.filter((s) => s.date.startsWith(`${janDates[0].slice(0, 4)}-01`));
  assert(
    isDeepStrictEqual(
      janSlots.map((s) => ({ date: s.date, start: s.start })),
      expectedJan,
    ),
    `Chicago January vector mismatch: got ${JSON.stringify(janSlots.map((s) => [s.date, s.start]))}, expected ${JSON.stringify(expectedJan)}`,
  );
  assert(
    janSlots.every(
      (s, i) =>
        s.number === i + 1 &&
        s.timezone === 'America/Chicago' &&
        s.duration === 180 &&
        !s.skipped &&
        !s.cancelled &&
        !s.manual &&
        s.title === null &&
        s.teaser === null,
    ),
    'January slot fields mismatch',
  );
  pass(`Chicago January vector ${janDates.join(',')} -> exact CST starts`);

  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/rules`, {
    method: 'PUT',
    headers: mut(rev),
    body: rule,
  });
  assert(r.status === 200 && r.body?.revision === rev, `idempotent rule PUT status=${r.status} ${r.text}`);
  const repeated = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/slots`);
  assert(repeated.status === 200 && isDeepStrictEqual(repeated.body, slots), 'slot identities changed on repeat');
  pass('repeated rule and slot reads keep stable identities');

  assert(slots.length >= 4, 'need at least four generated slots');
  const [s1, s2, s3, s4] = slots;
  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/slots/${s2.id}`, {
    method: 'PATCH',
    headers: mut(rev),
    body: { title: 'Carried Two', teaser: 'Teaser Two' },
  });
  assert(
    r.status === 200 && r.body?.number === 2 && r.body?.title === 'Carried Two' && r.body?.teaser === 'Teaser Two',
    `patch slot content status=${r.status} ${r.text}`,
  );
  rev = r.body.revision;

  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/slots/${s2.id}/skip`, {
    method: 'POST',
    headers: mut(rev),
  });
  assert(r.status === 200 && r.body?.skipped === true && r.body?.number === null && r.body?.revision === rev + 1, `skip slot status=${r.status} ${r.text}`);
  rev = r.body.revision;

  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/slots`);
  assert(r.status === 200 && Array.isArray(r.body), `slots after skip status=${r.status}`);
  const afterSkip = r.body;
  const byId = (id) => afterSkip.find((s) => s.id === id);
  assert(
    byId(s1.id)?.number === 1 &&
      byId(s2.id)?.skipped === true &&
      byId(s2.id)?.number === null &&
      byId(s3.id)?.number === 2 &&
      byId(s4.id)?.number === 3,
    'numbers did not follow skip',
  );
  assert(
    byId(s3.id)?.title === 'Carried Two' && byId(s3.id)?.teaser === 'Teaser Two',
    'numbered content did not follow skip',
  );

  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/slots/${s2.id}/restore-preview`, {
    method: 'POST',
    headers: mut(rev),
  });
  assert(
    r.status === 200 && r.body?.revision === rev && r.body?.slotId === s2.id && r.body?.moves?.length > 0,
    `restore preview status=${r.status} ${r.text}`,
  );
  const stalePreview = r.body;

  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/slots/${s3.id}/skip`, {
    method: 'POST',
    headers: mut(rev),
  });
  assert(r.status === 200 && r.body?.skipped === true, `skip after preview status=${r.status} ${r.text}`);
  rev = r.body.revision;

  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/slots/${s2.id}/restore`, {
    method: 'POST',
    headers: mut(rev),
    body: stalePreview,
  });
  assert(r.status === 409 && r.body?.error === 'stale_revision', `stale restore revision status=${r.status} ${r.text}`);
  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/slots/${s2.id}/restore`, {
    method: 'POST',
    headers: mut(rev),
    body: { moves: stalePreview.moves },
  });
  assert(r.status === 409 && r.body?.error === 'stale_preview', `stale restore preview status=${r.status} ${r.text}`);

  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/slots/${s2.id}/restore-preview`, {
    method: 'POST',
    headers: mut(rev),
  });
  assert(r.status === 200 && r.body?.revision === rev, `fresh restore preview status=${r.status} ${r.text}`);
  const freshPreview = r.body;
  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/slots/${s2.id}/restore`, {
    method: 'POST',
    headers: mut(rev),
    body: freshPreview,
  });
  assert(
    r.status === 200 &&
      r.body?.id === s2.id &&
      r.body?.number === 2 &&
      r.body?.title === 'Carried Two' &&
      r.body?.revision === rev + 1,
    `fresh restore status=${r.status} ${r.text}`,
  );
  rev = r.body.revision;
  pass('content follows numbers; stale restore rejects; fresh restore succeeds');

  const makeKey = async (body) => {
    const res = await ctxReq(opCtx, '/api/scheduler/keys', { method: 'POST', headers: mut(), body });
    assert(
      res.status === 201 && typeof res.body?.key === 'string' && res.body.key.startsWith('gms_'),
      `create key ${JSON.stringify(body)} status=${res.status} ${res.text}`,
    );
    return res.body;
  };
  const scheduleKey = await makeKey({ name: 'synthetic-schedule-read', scope: 'schedule:read' });
  assert(
    isDeepStrictEqual(scheduleKey.scopes, ['schedule:read']) &&
      scheduleKey.scope === 'schedule:read' &&
      scheduleKey.active === true,
    'schedule key fields',
  );
  const workflowKey = await makeKey({ name: 'synthetic-workflow-read', scope: 'workflow:read' });
  const legacyWriteKey = await makeKey({
    name: 'synthetic-legacy-write',
    scopes: ['processing:write', 'notes:write', 'content:write'],
  });
  assert(
    isDeepStrictEqual(legacyWriteKey.scopes, ['processing:write', 'notes:write', 'content:write']) &&
      legacyWriteKey.scope === undefined &&
      legacyWriteKey.active === true,
    'multi-scope key fields',
  );
  r = await ctxReq(opCtx, '/api/scheduler/keys');
  assert(
    r.status === 200 &&
      Array.isArray(r.body) &&
      r.body.some((k) => k.id === scheduleKey.id && !Object.hasOwn(k, 'key')) &&
      r.body.some((k) => k.id === legacyWriteKey.id),
    'key list mismatch',
  );

  const legacy = (pathname, token, method = 'GET', body) =>
    request(`${cfg.origin}${pathname}`, {
      method,
      headers: { Authorization: `Bearer ${token}`, Accept: 'application/json' },
      body,
    });

  const routeKeys = ['id', 'name', 'titlePrefix', 'shortName', 'system', 'status', 'routing'];
  const routeSessionKeys = ['id', 'number', 'startsAt', 'duration', 'title', 'teaser'];
  r = await legacy('/api/v1/schedule', scheduleKey.key);
  assert(r.status === 200 && Array.isArray(r.body), `legacy schedule status=${r.status} ${r.text}`);
  assert(
    r.body.every(
      (c) =>
        isDeepStrictEqual(Object.keys(c).sort(), [...routeKeys].sort()) &&
        isDeepStrictEqual(Object.keys(c.routing || {}).sort(), ['guildId', 'schedulingChannelId'].sort()),
    ),
    `legacy schedule shape mismatch: ${JSON.stringify(r.body)}`,
  );
  const route = r.body.find((c) => c.id === campaign.id);
  assert(
    route &&
      route.name === 'M2 Synthetic Chicago' &&
      route.titlePrefix === '' &&
      route.shortName === 'M2 Chicago' &&
      route.system === 'Synthetic' &&
      route.status === 'active' &&
      route.routing.guildId === '' &&
      route.routing.schedulingChannelId === '',
    `legacy schedule route mismatch: ${JSON.stringify(route)}`,
  );
  r = await legacy(`/api/v1/campaigns/${campaign.id}/schedule`, scheduleKey.key);
  assert(r.status === 200, `legacy campaign schedule status=${r.status} ${r.text}`);
  assertKeys(r.body, [...routeKeys, 'sessions'], 'legacy campaign schedule');
  const { sessions: campaignSessions, ...campaignScheduleRoute } = r.body;
  assert(isDeepStrictEqual(campaignScheduleRoute, route), 'legacy campaign schedule route mismatch');
  assert(
    Array.isArray(campaignSessions) &&
      campaignSessions.length > 1 &&
      campaignSessions.every(
        (s) => isDeepStrictEqual(Object.keys(s).sort(), [...routeSessionKeys].sort()) &&
          typeof s.startsAt === 'string' &&
          typeof s.duration === 'number',
      ),
    `legacy campaign sessions shape mismatch: ${JSON.stringify(campaignSessions)}`,
  );
  assert(
    campaignSessions.some((s) => s.startsAt === expectedJan[0].start) &&
      campaignSessions.some((s) => s.id === s2.id && s.title === 'Carried Two' && s.teaser === 'Teaser Two') &&
      !campaignSessions.some((s) => s.id === s3.id),
    'legacy campaign schedule filters skipped/uses exact vector',
  );

  for (const [pathname, token, status, error] of [
    ['/api/v1/campaigns', scheduleKey.key, 403, 'forbidden'],
    [`/api/v1/campaigns/${campaign.id}/workflow`, scheduleKey.key, 403, 'forbidden'],
    [`/api/v1/campaigns/${campaign.id}/sessions`, scheduleKey.key, 403, 'forbidden'],
    ['/api/v1/schedule', workflowKey.key, 403, 'forbidden'],
    [`/api/v1/campaigns/${campaign.id}/schedule`, workflowKey.key, 403, 'forbidden'],
    ['/api/v1/schedule', `gms_${'0'.repeat(64)}`, 401, 'unauthorized'],
  ]) {
    r = await legacy(pathname, token);
    assert(r.status === status && r.body?.error === error, `legacy scope ${pathname} status=${r.status} ${r.text}`);
  }
  r = await ctxReq(opCtx, '/api/v1/schedule');
  assert(r.status === 401 && r.body?.error === 'unauthorized', 'operator browser cookie authorized legacy API');

  r = await legacy('/api/v1/campaigns', workflowKey.key);
  assert(
    r.status === 200 &&
      Array.isArray(r.body) &&
      r.body.some((c) => c.id === campaign.id && c.name === 'M2 Synthetic Chicago' && c.status === 'active'),
    `legacy campaigns status=${r.status} ${r.text}`,
  );
  r = await legacy(`/api/v1/campaigns/${campaign.id}/workflow`, workflowKey.key);
  assert(r.status === 200, `legacy workflow status=${r.status} ${r.text}`);
  assertKeys(
    r.body,
    ['id', 'name', 'titlePrefix', 'shortName', 'system', 'status', 'description', 'startNumber', 'routing', 'settings', 'rules', 'cast'],
    'legacy workflow',
  );
  assertKeys(r.body.routing, ['guildId', 'schedulingChannelId'], 'legacy workflow routing');
  assert(
    r.body.id === campaign.id &&
      r.body.name === 'M2 Synthetic Chicago' &&
      r.body.titlePrefix === '' &&
      r.body.shortName === 'M2 Chicago' &&
      r.body.system === 'Synthetic' &&
      r.body.status === 'active' &&
      r.body.description === 'Synthetic M2 harness campaign' &&
      r.body.startNumber === 1 &&
      isDeepStrictEqual(r.body.routing, route.routing),
    `legacy workflow campaign mismatch: ${r.text}`,
  );
  assertKeys(
    r.body.settings,
    [
      'mode', 'updateNextTitle', 'updateNextTeaser', 'foundryPosting', 'prepDelivery', 'notesDelivery',
      'titlePrefix', 'fixedTeaser', 'obsidianFolder', 'foundryWorld', 'guildId', 'schedulingChannelId',
      'notesChannelId', 'recordingChannelId',
    ],
    'legacy workflow settings',
  );
  assert(
    r.body.settings.mode === 'off' &&
      r.body.settings.obsidianFolder === '' &&
      !Object.hasOwn(r.body.settings, 'documentFolder'),
    `legacy workflow settings mismatch: ${JSON.stringify(r.body.settings)}`,
  );
  assert(Array.isArray(r.body.rules) && r.body.rules.length === 1, `legacy workflow rules mismatch: ${r.text}`);
  assertKeys(
    r.body.rules[0],
    ['campaignId', 'effective', 'firstDate', 'localTime', 'timezone', 'honorsDst', 'duration', 'pattern', 'ordinal'],
    'legacy workflow rule',
  );
  assert(
    r.body.rules[0].campaignId === campaign.id &&
      r.body.rules[0].effective === rule.effective &&
      r.body.rules[0].firstDate === rule.firstDate &&
      r.body.rules[0].localTime === rule.localTime &&
      r.body.rules[0].timezone === rule.timezone &&
      r.body.rules[0].honorsDst === true &&
      r.body.rules[0].duration === rule.duration &&
      r.body.rules[0].pattern === 'weekly' &&
      r.body.rules[0].ordinal === null,
    `legacy workflow rule mismatch: ${JSON.stringify(r.body.rules[0])}`,
  );
  assert(
    Array.isArray(r.body.cast) &&
      r.body.cast.length >= 1 &&
      r.body.cast.every(
        (m) =>
          isDeepStrictEqual(
            Object.keys(m).sort(),
            ['campaignId', 'id', 'characterName', 'discordName', 'discordId', 'realName', 'retired', 'isGm', 'companions'].sort(),
          ) &&
          m.campaignId === campaign.id &&
          typeof m.retired === 'boolean' &&
          typeof m.isGm === 'boolean' &&
          Array.isArray(m.companions) &&
          m.companions.every(
            (c) =>
              isDeepStrictEqual(Object.keys(c).sort(), ['type', 'name'].sort()) &&
              typeof c.type === 'string' &&
              typeof c.name === 'string',
          ),
      ) &&
      r.body.cast.some(
        (m) =>
          m.characterName === 'GM' &&
          m.discordId === 'fixture-operator' &&
          m.realName === 'Fixture Operator' &&
          m.isGm === true &&
          m.retired === false,
      ),
    `legacy workflow cast mismatch: ${JSON.stringify(r.body.cast)}`,
  );

  r = await legacy(`/api/v1/campaigns/${campaign.id}/sessions`, workflowKey.key);
  assert(r.status === 200, `legacy sessions status=${r.status} ${r.text}`);
  assertKeys(r.body, ['rows', 'more'], 'legacy sessions');
  assert(Array.isArray(r.body.rows) && r.body.rows.length > 1 && r.body.more === false, `legacy sessions rows mismatch: ${r.text}`);
  const allSessions = r.body.rows;
  assert(
    allSessions.every((s, i) => i === 0 || Date.parse(allSessions[i - 1].startsAt) >= Date.parse(s.startsAt)),
    'legacy sessions not descending',
  );
  assert(
    allSessions.every(
      (s) =>
        isDeepStrictEqual(
          Object.keys(s).sort(),
          ['id', 'date', 'startsAt', 'duration', 'skipped', 'extra', 'sessionZero', 'number', 'content', 'processing'].sort(),
        ) &&
        (s.number === null
          ? s.content === null
          : isDeepStrictEqual(
              Object.keys(s.content || {}).sort(),
              ['campaignId', 'number', 'title', 'teaser', 'titleManual', 'teaserManual'].sort(),
            ) &&
            s.content.campaignId === campaign.id &&
            s.content.number === s.number &&
            typeof s.content.title === 'string' &&
            typeof s.content.teaser === 'string' &&
            typeof s.content.titleManual === 'boolean' &&
            typeof s.content.teaserManual === 'boolean') &&
        isDeepStrictEqual(
          Object.keys(s.processing || {}).sort(),
          ['status', 'attempts', 'processUpdatedAt', 'reason', 'lastError', 'retryRequestedAt', 'retryClaimedAt'].sort(),
        ) &&
        s.processing.status === 'pending' &&
        s.processing.attempts === 0 &&
        s.processing.processUpdatedAt === null &&
        s.processing.reason === null &&
        s.processing.lastError === null &&
        s.processing.retryRequestedAt === null &&
        s.processing.retryClaimedAt === null,
    ),
    'legacy sessions shape mismatch',
  );
  assert(
    allSessions.some(
      (s) =>
        s.id === s2.id &&
        s.content?.number === 2 &&
        s.content?.title === 'Carried Two' &&
        s.content?.teaser === 'Teaser Two' &&
        s.content?.titleManual === true &&
        s.content?.teaserManual === true,
    ) &&
      allSessions.some(
        (s) =>
          s.id === s1.id &&
          s.content?.number === 1 &&
          s.content?.title === '' &&
          s.content?.teaser === '' &&
          s.content?.titleManual === false &&
          s.content?.teaserManual === false,
      ) &&
      !Object.hasOwn(allSessions[0], 'title') &&
      !Object.hasOwn(allSessions[0], 'teaser'),
    'legacy sessions content mismatch',
  );
  assert(
    allSessions.some((s) => s.id === s3.id && s.skipped === true && s.number === null && s.content === null) &&
      !Object.hasOwn(allSessions[0].processing, 'result') &&
      !Object.hasOwn(allSessions[0].processing, 'progress'),
    'legacy sessions skipped/processing mismatch',
  );
  r = await legacy(`/api/v1/campaigns/${campaign.id}/sessions?offset=1`, workflowKey.key);
  assert(
    r.status === 200 &&
      r.body.rows.length === allSessions.length - 1 &&
      isDeepStrictEqual(
        r.body.rows.map((s) => s.id),
        allSessions.slice(1).map((s) => s.id),
      ) &&
      r.body.more === false,
    `legacy sessions offset mismatch status=${r.status} ${r.text}`,
  );
  for (const bad of ['-1', 'abc', '01', '100001']) {
    r = await legacy(`/api/v1/campaigns/${campaign.id}/sessions?offset=${bad}`, workflowKey.key);
    assert(r.status === 400 && r.body?.error === 'invalid_request', `legacy sessions offset ${bad} status=${r.status}`);
  }
  pass('scoped legacy keys enforce read scopes and offset pagination');

  const disabled = [
    ['POST', `/api/v1/campaigns/${campaign.id}/sessions/${s1.id}/processing/start`],
    ['PUT', `/api/v1/campaigns/${campaign.id}/sessions/${s1.id}/processing/result`],
    ['PUT', `/api/v1/campaigns/${campaign.id}/sessions/${s1.id}/processing/progress`],
    ['POST', `/api/v1/campaigns/${campaign.id}/sessions/${s1.id}/notes`],
    ['GET', `/api/v1/campaigns/${campaign.id}/sessions/${s1.id}/notes`],
    ['POST', '/api/v1/processing/retries/claim'],
    ['PATCH', `/api/v1/campaigns/${campaign.id}/next-content`],
  ];
  for (const [method, pathname] of disabled) {
    r = await legacy(pathname, legacyWriteKey.key, method);
    assert(
      r.status === 410 && r.body?.error === 'legacy_write_disabled',
      `legacy disabled ${method} ${pathname} status=${r.status} ${r.text}`,
    );
    r = await legacy(pathname, scheduleKey.key, method);
    assert(
      r.status === 403 && r.body?.error === 'forbidden',
      `wrong-scope disabled ${method} ${pathname} status=${r.status} ${r.text}`,
    );
    r = await legacy(pathname, '', method);
    assert(
      r.status === 401 && r.body?.error === 'unauthorized',
      `anonymous disabled ${method} ${pathname} status=${r.status} ${r.text}`,
    );
  }
  pass('legacy mutation routes return 410 only with matching scope');

  r = await ctxReq(opCtx, `/api/scheduler/keys/${workflowKey.id}`, { method: 'DELETE', headers: mut() });
  assert(r.status === 204 && r.text === '', `delete key status=${r.status} ${r.text}`);
  r = await legacy('/api/v1/campaigns', workflowKey.key);
  assert(r.status === 401 && r.body?.error === 'unauthorized', 'revoked key accepted');

  // M2 schedule detail UI: responsive geometry, timeline/skipped filters, reload and Back reopen.
  await opPage.goto(`${cfg.origin}/schedule`, { waitUntil: 'domcontentloaded' });
  await opPage.getByRole('heading', { name: 'Schedule campaigns' }).waitFor({ timeout: 10000 });
  await opPage.getByRole('link', { name: /M2 Synthetic Chicago/ }).click();
  await opPage.waitForURL(new RegExp(`/schedule/${campaign.id}(?:\\?|$)`), { timeout: 10000 });
  await opPage.getByRole('heading', { name: 'M2 Synthetic Chicago sessions' }).waitFor({ timeout: 10000 });
  await opPage.locator('.schedule-row').first().waitFor({ timeout: 10000 });
  const allRows = await opPage.locator('.schedule-row').count();
  const skippedRows = await opPage.locator('.schedule-row.is-skipped').count();
  assert(allRows >= 4 && skippedRows === 1, `schedule rows=${allRows} skipped=${skippedRows}`);
  await opPage.getByRole('radio', { name: 'Timeline' }).check();
  await opPage.waitForFunction(() => new URL(window.location.href).searchParams.get('view') === 'timeline');
  await opPage.locator('.schedule-timeline[aria-label="Timeline sessions"]').waitFor();
  const skippedToggle = opPage.getByRole('checkbox', { name: 'Show skipped sessions' });
  assert(await skippedToggle.isChecked(), 'skipped filter should start on');
  await skippedToggle.uncheck();
  await opPage.waitForFunction(() => new URL(window.location.href).searchParams.get('skipped') === '0');
  await opPage.waitForFunction(
    (n) => document.querySelectorAll('.schedule-row').length === n &&
      document.querySelectorAll('.schedule-row.is-skipped').length === 0,
    allRows - skippedRows,
  );
  const visibleRows = allRows - skippedRows;
  for (const width of [320, 390, 1440]) {
    await opPage.setViewportSize({ width, height: 900 });
    await opPage.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    const geo = await opPage.evaluate(() => {
      const vw = window.innerWidth;
      const offenders = [];
      for (const el of document.querySelectorAll(
        'a, button, input, select, textarea, .app, .schedule, .schedule-panel, .schedule-controls, .schedule-rows, .schedule-row, .schedule-action, .schedule-configure, .schedule-attendance',
      )) {
        const style = getComputedStyle(el);
        if (style.display === 'none' || style.visibility === 'hidden') continue;
        const r = el.getBoundingClientRect();
        if (r.width === 0 || r.height === 0) continue;
        if (r.left < -1 || r.right > vw + 1) {
          offenders.push(`${el.tagName.toLowerCase()}${el.id ? '#' + el.id : ''} [${r.left.toFixed(1)},${r.right.toFixed(1)}]`);
        }
      }
      const heading = document.getElementById('schedule-calendar-heading');
      const hb = heading?.getBoundingClientRect();
      return {
        docOverflow: document.documentElement.scrollWidth - vw,
        bodyOverflow: document.body.scrollWidth - vw,
        offenders,
        headingVisible: Boolean(hb && hb.width > 0 && hb.height > 0),
        rows: document.querySelectorAll('.schedule-row').length,
        timeline: Boolean(document.querySelector('.schedule-timeline[aria-label="Timeline sessions"]')),
      };
    });
    assert(
      geo.docOverflow <= 1 && geo.bodyOverflow <= 1 && geo.offenders.length === 0 &&
        geo.headingVisible && geo.rows === visibleRows && geo.timeline,
      `schedule geometry ${width}px: ${JSON.stringify(geo)}`,
    );
  }
  await opPage.setViewportSize({ width: 1440, height: 900 });
  await opPage.reload({ waitUntil: 'domcontentloaded' });
  await opPage.getByRole('heading', { name: 'M2 Synthetic Chicago sessions' }).waitFor({ timeout: 10000 });
  await opPage.locator('.schedule-row').first().waitFor({ timeout: 10000 });
  assert(
    (await opPage.getByRole('radio', { name: 'Timeline' }).isChecked()) &&
      !(await skippedToggle.isChecked()) &&
      (await opPage.locator('.schedule-row.is-skipped').count()) === 0 &&
      new URL(opPage.url()).searchParams.get('view') === 'timeline' &&
      new URL(opPage.url()).searchParams.get('skipped') === '0',
    `schedule filters lost on reload: ${opPage.url()}`,
  );
  await opPage.getByRole('link', { name: 'All schedules' }).click();
  await opPage.waitForURL(/\/schedule(?:\?|$)/, { timeout: 10000 });
  await opPage.getByRole('heading', { name: 'Schedule campaigns' }).waitFor({ timeout: 10000 });
  await opPage.goBack();
  await opPage.waitForURL(new RegExp(`/schedule/${campaign.id}\\?[^#]*view=timeline`), { timeout: 10000 });
  await opPage.getByRole('heading', { name: 'M2 Synthetic Chicago sessions' }).waitFor({ timeout: 10000 });
  await opPage.locator('.schedule-timeline[aria-label="Timeline sessions"]').waitFor({ timeout: 10000 });
  assert(
    (await opPage.getByRole('radio', { name: 'Timeline' }).isChecked()) &&
      !(await opPage.getByRole('checkbox', { name: 'Show skipped sessions' }).isChecked()) &&
      (await opPage.locator('.schedule-row.is-skipped').count()) === 0,
    'Back did not restore schedule filters',
  );
  pass('schedule UI 320/390/1440; timeline/skipped filters; reload and Back reopen');

  // Signed Discord-style synthetic interactions on the active campaign.
  const discordGuild = '900000000000000001';
  const discordChannel = '900000000000000002';
  const syntheticDiscordId = '100000000000000004';
  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}`);
  assert(r.status === 200 && r.body?.id === campaign.id, `campaign reload status=${r.status} ${r.text}`);
  rev = r.body.revision;
  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/settings`, {
    method: 'PATCH',
    headers: mut(rev),
    body: { guildId: discordGuild, schedulingChannelId: discordChannel },
  });
  assert(
    r.status === 200 && r.body?.guildId === discordGuild &&
      r.body?.schedulingChannelId === discordChannel && r.body?.revision === rev + 1,
    `discord settings status=${r.status} ${r.text}`,
  );
  rev = r.body.revision;
  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/cast`, {
    method: 'POST',
    headers: mut(rev),
    body: {
      character: 'Synthetic Discord Player',
      discordId: syntheticDiscordId,
      companions: [{ type: 'Familiar', name: 'Synthetic Familiar' }],
    },
  });
  assert(
    r.status === 201 && r.body?.discordId === syntheticDiscordId && r.body?.revision === rev + 1,
    `synthetic cast status=${r.status} ${r.text}`,
  );
  rev = r.body.revision;
  const syntheticCast = r.body;
  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}/cast`);
  assert(
    r.status === 200 && Array.isArray(r.body) &&
      r.body.some((m) =>
        m.id === syntheticCast.id &&
        isDeepStrictEqual(m.companions, [{ type: 'Familiar', name: 'Synthetic Familiar' }]),
      ),
    `synthetic cast readback status=${r.status} ${r.text}`,
  );

  await verifyDatabase();
  const seeded = await psql(
    `insert into account (id, name) values ('${syntheticDiscordId}', 'Synthetic Discord Player') ` +
      `on conflict (id) do update set name = excluded.name returning id`,
  );
  assert(seeded === syntheticDiscordId, `synthetic discord account seed mismatch: ${seeded}`);

  const snapshotSql = `select
    (select count(*) from attendance where campaign_id = '${campaign.id}' and slot_id = '${s1.id}'),
    (select count(*) from audit where campaign_id = '${campaign.id}' and action = 'attendance.updated'),
    (select revision from campaign where id = '${campaign.id}'),
    coalesce((select status || ':' || updated_by from attendance where campaign_id = '${campaign.id}' and slot_id = '${s1.id}' and cast_member_id = '${syntheticCast.id}'), ''),
    (select count(*) from discord_interaction_receipt where interaction_id = 'synthetic-out-1')`;
  const snapshot = async () => (await psql(snapshotSql)).split('|');
  const beforeDiscord = await snapshot();
  assert(
    beforeDiscord[0] === '0' && beforeDiscord[1] === '0' &&
      beforeDiscord[2] === String(rev) && beforeDiscord[3] === '' && beforeDiscord[4] === '0',
    `unexpected pre-interaction snapshot: ${beforeDiscord.join('|')}`,
  );

  const pingTimestamp = String(Math.floor(Date.now() / 1000));
  const pingBody = JSON.stringify({ id: 'synthetic-ping-1', application_id: discordAppId, type: 1 });
  const ping = await discordRequest(pingBody, pingTimestamp, signDiscord(pingBody, pingTimestamp));
  assert(
    ping.status === 200 && isDeepStrictEqual(ping.body, { type: 1 }) &&
      ping.setCookie === null && ping.cacheControl === 'no-store',
    `discord ping status=${ping.status} ${ping.text}`,
  );

  const outTimestamp = String(Math.floor(Date.now() / 1000));
  const outPayload = {
    id: 'synthetic-out-1',
    application_id: discordAppId,
    type: 2,
    guild_id: discordGuild,
    channel_id: discordChannel,
    member: { user: { id: syntheticDiscordId } },
    user: { id: syntheticDiscordId },
    data: { name: 'out', options: [{ name: 'slot', value: s1.id }] },
  };
  const outBody = JSON.stringify(outPayload);
  const outSignature = signDiscord(outBody, outTimestamp);
  const alteredBody = outBody.replace('"name":"out"', '"name":"in"');
  assert(alteredBody !== outBody, 'altered body was not changed');
  const forged = await discordRequest(alteredBody, outTimestamp, outSignature);
  assert(
    forged.status === 401 && forged.body?.error === 'unauthorized',
    `altered-body signature status=${forged.status} ${forged.text}`,
  );
  assert(isDeepStrictEqual(await snapshot(), beforeDiscord), 'forged body mutated state');

  const out = await discordRequest(outBody, outTimestamp, outSignature);
  assert(
    out.status === 200 && out.body?.type === 4 &&
      out.body?.data?.content === 'Attendance marked out.' &&
      out.body?.data?.flags === 64 && out.setCookie === null && out.cacheControl === 'no-store',
    `discord out status=${out.status} flags=${out.body?.data?.flags} ${out.text}`,
  );
  const afterOut = await snapshot();
  assert(
    afterOut[0] === '1' && afterOut[1] === String(Number(beforeDiscord[1]) + 1) &&
      afterOut[2] === String(Number(beforeDiscord[2]) + 1) &&
      afterOut[3] === `out:${syntheticDiscordId}` && afterOut[4] === '1',
    `discord out DB snapshot mismatch: ${afterOut.join('|')}`,
  );

  const replay = await discordRequest(outBody, outTimestamp, outSignature);
  assert(
    replay.status === 200 && isDeepStrictEqual(replay.body, out.body) && replay.setCookie === null,
    `discord replay status=${replay.status} ${replay.text}`,
  );
  assert(isDeepStrictEqual(await snapshot(), afterOut), 'identical replay mutated attendance');

  const divergentTimestamp = String(Math.floor(Date.now() / 1000));
  const divergentBody = JSON.stringify({ ...outPayload, data: { ...outPayload.data, name: 'in' } });
  const divergent = await discordRequest(
    divergentBody,
    divergentTimestamp,
    signDiscord(divergentBody, divergentTimestamp),
  );
  assert(
    divergent.status === 409 && divergent.body?.error === 'receipt_conflict',
    `divergent replay status=${divergent.status} ${divergent.text}`,
  );
  assert(isDeepStrictEqual(await snapshot(), afterOut), 'divergent replay mutated attendance');

  const meAfterDiscord = await ctxReq(opCtx, '/api/me');
  const legacyAfterDiscord = await ctxReq(opCtx, '/api/v1/schedule');
  const cookieDiscord = await ctxReq(opCtx, '/api/discord/interactions', { method: 'POST', body: outPayload });
  assert(
    meAfterDiscord.status === 200 && meAfterDiscord.body?.mode === 'normal' &&
      meAfterDiscord.body?.account?.id === 'fixture-operator' &&
      legacyAfterDiscord.status === 401 && legacyAfterDiscord.body?.error === 'unauthorized' &&
      cookieDiscord.status === 401 && cookieDiscord.body?.error === 'unauthorized',
    'Discord interaction was not browser-scope-safe',
  );
  pass('signed Discord ping/out; forgery 401; replay one mutation; divergent 409; private flags');

  // Signed GM management: preview + confirm skip/restore, stale revision, replay, player denial.
  const signedAction = async (id, userId, customID) => {
    const timestamp = String(Math.floor(Date.now() / 1000));
    const body = JSON.stringify({
      id,
      application_id: discordAppId,
      type: 3,
      guild_id: discordGuild,
      channel_id: discordChannel,
      member: { user: { id: userId } },
      user: { id: userId },
      data: { custom_id: customID },
    });
    const signature = signDiscord(body, timestamp);
    const res = await discordRequest(body, timestamp, signature);
    return { body, timestamp, signature, res };
  };
  const manageButton = (res, label) =>
    res.body?.data?.components?.flatMap((row) => row.components || []).find((button) => button.label === label);
  const manageStateSql = `select
    (select revision from campaign where id = '${campaign.id}'),
    coalesce((select skipped::text || ':' || coalesce(number::text, 'null') from slot where campaign_id = '${campaign.id}' and id = '${s1.id}'), ''),
    coalesce((select coalesce(number::text, 'null') from slot where campaign_id = '${campaign.id}' and id = '${s2.id}'), ''),
    coalesce((select coalesce(number::text, 'null') from slot where campaign_id = '${campaign.id}' and id = '${s4.id}'), ''),
    (select count(*) from attendance where campaign_id = '${campaign.id}' and slot_id = '${s1.id}'),
    coalesce((select status || ':' || updated_by from attendance where campaign_id = '${campaign.id}' and slot_id = '${s1.id}' and cast_member_id = '${syntheticCast.id}'), ''),
    (select count(*) from audit where campaign_id = '${campaign.id}' and action = 'slot.skipped'),
    (select count(*) from audit where campaign_id = '${campaign.id}' and action = 'slot.restored')`;
  const manageState = async () => (await psql(manageStateSql)).split('|');
  const beforeManage = await manageState();
  assert(
    beforeManage[1] === 'false:1' && beforeManage[2] === '2' && beforeManage[3] === '3' &&
      beforeManage[4] === '1' && beforeManage[5] === `out:${syntheticDiscordId}`,
    `unexpected pre-manage state: ${beforeManage.join('|')}`,
  );

  const outsiderLinkage = await psql(
    `select exists (select 1 from account where id = 'fixture-outsider')::text || '|' || ` +
      `exists (select 1 from cast_member where campaign_id = '${campaign.id}' and discord_id = 'fixture-outsider' and retired_at is null)::text`,
  );
  assert(outsiderLinkage === 'true|false', `fixture-outsider linkage mismatch: ${outsiderLinkage}`);
  const outsiderManage = await signedAction('synthetic-manage-outsider-panel-1', 'fixture-outsider', `manage:${s1.id}`);
  assert(
    outsiderManage.res.status === 200 && outsiderManage.res.body?.type === 4 &&
      outsiderManage.res.body?.data?.flags === 64 &&
      outsiderManage.res.body?.data?.content === 'Unsupported interaction.' &&
      outsiderManage.res.setCookie === null,
    `outsider manage panel status=${outsiderManage.res.status} ${outsiderManage.res.text}`,
  );

  const gmManage = await signedAction('synthetic-manage-gm-panel-1', 'fixture-operator', `manage:${s1.id}`);
  assert(
    gmManage.res.status === 200 && gmManage.res.body?.type === 4 &&
      gmManage.res.body?.data?.flags === 64 &&
      gmManage.res.body?.data?.content?.startsWith(`Attendance for slot ${s1.id} (`) &&
      gmManage.res.body?.data?.content?.includes('- GM: in') &&
      gmManage.res.body?.data?.content?.includes('- Synthetic Discord Player: out') &&
      manageButton(gmManage.res, 'Preview skip')?.custom_id === `skip:${s1.id}` &&
      gmManage.res.setCookie === null && gmManage.res.cacheControl === 'no-store',
    `GM manage panel status=${gmManage.res.status} ${gmManage.res.text}`,
  );

  const playerManage = await signedAction('synthetic-manage-player-panel-1', syntheticDiscordId, `manage:${s1.id}`);
  assert(
    playerManage.res.status === 200 && playerManage.res.body?.type === 4 &&
      playerManage.res.body?.data?.flags === 64 &&
      playerManage.res.body?.data?.content === 'Unsupported interaction.' &&
      playerManage.res.setCookie === null && playerManage.res.cacheControl === 'no-store',
    `linked player manage panel denial status=${playerManage.res.status} ${playerManage.res.text}`,
  );
  assert(isDeepStrictEqual(await manageState(), beforeManage), 'manage panel reads mutated state');

  const skipPreview = await signedAction('synthetic-manage-skip-preview-1', 'fixture-operator', `skip:${s1.id}`);
  assert(
    skipPreview.res.status === 200 && skipPreview.res.body?.type === 4 &&
      skipPreview.res.body?.data?.flags === 64 &&
      skipPreview.res.body?.data?.content?.startsWith(`Skip preview for slot ${s1.id} (`) &&
      skipPreview.res.setCookie === null && skipPreview.res.cacheControl === 'no-store',
    `signed GM skip preview status=${skipPreview.res.status} ${skipPreview.res.text}`,
  );
  const skipButton = manageButton(skipPreview.res, 'Confirm skip');
  assert(skipButton?.custom_id?.startsWith(`confirm-skip:${s1.id}:`), 'missing signed skip confirm token');

  const skipConfirm = await signedAction('synthetic-manage-confirm-skip-1', 'fixture-operator', skipButton.custom_id);
  assert(
    skipConfirm.res.status === 200 && skipConfirm.res.body?.type === 4 &&
      skipConfirm.res.body?.data?.flags === 64 &&
      skipConfirm.res.body?.data?.content?.startsWith(`Session skipped for slot ${s1.id} (`) &&
      skipConfirm.res.setCookie === null,
    `signed GM skip confirm status=${skipConfirm.res.status} ${skipConfirm.res.text}`,
  );
  const afterSkipManage = await manageState();
  assert(
    afterSkipManage[0] === String(Number(beforeManage[0]) + 1) &&
      afterSkipManage[1] === 'true:null' &&
      afterSkipManage[2] === '1' && afterSkipManage[3] === '2' &&
      afterSkipManage[4] === beforeManage[4] && afterSkipManage[5] === beforeManage[5] &&
      afterSkipManage[6] === String(Number(beforeManage[6]) + 1) &&
      afterSkipManage[7] === beforeManage[7],
    `signed GM skip state mismatch: ${afterSkipManage.join('|')}`,
  );

  const skipReplay = await discordRequest(skipConfirm.body, skipConfirm.timestamp, skipConfirm.signature);
  assert(
    skipReplay.status === 200 && isDeepStrictEqual(skipReplay.body, skipConfirm.res.body) && skipReplay.setCookie === null,
    `signed GM skip replay status=${skipReplay.status} ${skipReplay.text}`,
  );
  assert(isDeepStrictEqual(await manageState(), afterSkipManage), 'signed GM skip replay mutated state');

  const restorePreview = await signedAction('synthetic-manage-restore-preview-1', 'fixture-operator', `restore:${s1.id}`);
  assert(
    restorePreview.res.status === 200 && restorePreview.res.body?.type === 4 &&
      restorePreview.res.body?.data?.flags === 64 &&
      restorePreview.res.body?.data?.content?.startsWith(`Restore preview for slot ${s1.id} (`),
    `signed GM restore preview status=${restorePreview.res.status} ${restorePreview.res.text}`,
  );
  const restoreButton = manageButton(restorePreview.res, 'Confirm restore');
  assert(restoreButton?.custom_id?.startsWith(`confirm-restore:${s1.id}:`), 'missing signed restore confirm token');
  const restoreRevisionIndex = restoreButton.custom_id.lastIndexOf(':');
  const restoreRevision = Number(restoreButton.custom_id.slice(restoreRevisionIndex + 1));
  assert(Number.isInteger(restoreRevision) && restoreRevision > 1, 'invalid restore confirm revision');
  const staleRestore = await signedAction(
    'synthetic-manage-restore-stale-1',
    'fixture-operator',
    `${restoreButton.custom_id.slice(0, restoreRevisionIndex)}:${restoreRevision - 1}`,
  );
  assert(
    staleRestore.res.status === 200 && staleRestore.res.body?.type === 4 &&
      staleRestore.res.body?.data?.flags === 64 &&
      staleRestore.res.body?.data?.content === 'Moderation action was not applied.',
    `signed GM stale restore status=${staleRestore.res.status} ${staleRestore.res.text}`,
  );
  assert(isDeepStrictEqual(await manageState(), afterSkipManage), 'stale restore token mutated state');

  const restoreConfirm = await signedAction(
    'synthetic-manage-confirm-restore-1',
    'fixture-operator',
    restoreButton.custom_id,
  );
  assert(
    restoreConfirm.res.status === 200 && restoreConfirm.res.body?.type === 4 &&
      restoreConfirm.res.body?.data?.flags === 64 &&
      restoreConfirm.res.body?.data?.content?.startsWith(`Session restored for slot ${s1.id} (`),
    `signed GM restore confirm status=${restoreConfirm.res.status} ${restoreConfirm.res.text}`,
  );
  const afterRestore = await manageState();
  assert(
    afterRestore[0] === String(Number(afterSkipManage[0]) + 1) &&
      afterRestore[1] === beforeManage[1] &&
      afterRestore[2] === beforeManage[2] &&
      afterRestore[3] === beforeManage[3] &&
      afterRestore[4] === beforeManage[4] && afterRestore[5] === beforeManage[5] &&
      afterRestore[6] === afterSkipManage[6] &&
      afterRestore[7] === String(Number(beforeManage[7]) + 1),
    `signed GM restore state mismatch: ${afterRestore.join('|')}`,
  );

  const playerSkip = await signedAction('synthetic-manage-player-skip-1', syntheticDiscordId, `skip:${s1.id}`);
  assert(
    playerSkip.res.status === 200 && playerSkip.res.body?.type === 4 &&
      playerSkip.res.body?.data?.flags === 64 &&
      playerSkip.res.body?.data?.content === 'Moderation action was not applied.',
    `player skip status=${playerSkip.res.status} ${playerSkip.res.text}`,
  );
  assert(isDeepStrictEqual(await manageState(), afterRestore), 'player skip attempt mutated state');

  const playerConfirm = await signedAction(
    'synthetic-manage-player-confirm-skip-1',
    syntheticDiscordId,
    `confirm-skip:${s1.id}:${afterRestore[0]}`,
  );
  assert(
    playerConfirm.res.status === 200 && playerConfirm.res.body?.type === 4 &&
      playerConfirm.res.body?.data?.flags === 64 &&
      playerConfirm.res.body?.data?.content === 'Moderation action was not applied.',
    `player confirm skip status=${playerConfirm.res.status} ${playerConfirm.res.text}`,
  );
  assert(isDeepStrictEqual(await manageState(), afterRestore), 'player confirm skip attempt mutated state');
  pass('signed GM skip/restore previews, replay idempotence, stale reject, player denied');

  // Act as GM: assign a second campaign, rotate/invalidate cookies, deny global settings while acting.
  r = await ctxReq(opCtx, '/api/scheduler/campaigns', {
    method: 'POST',
    headers: mut(),
    body: { name: 'M2 Outsider GM', shortName: 'Outsider GM', gmId: 'fixture-outsider' },
  });
  assert(
    r.status === 201 && r.body?.gmId === 'fixture-outsider' &&
      r.body?.status === 'setup' && r.body?.revision === 1,
    `create outsider GM campaign status=${r.status} ${r.text}`,
  );
  const outsiderCampaign = r.body;
  r = await ctxReq(opCtx, '/api/roles/act-as');
  assert(
    r.status === 200 && r.body?.accounts?.some((a) => a.id === 'fixture-outsider' && a.name === 'Fixture Outsider'),
    `act-as list mismatch: ${r.text}`,
  );

  const sessionCookieValue = async () => {
    const found = (await opCtx.cookies()).find((c) => c.name === 'ledger_session');
    assert(found?.value, 'missing ledger session cookie');
    return found.value;
  };
  const oldOperatorCookie = await sessionCookieValue();
  await opPage.goto(`${cfg.origin}/schedule`, { waitUntil: 'domcontentloaded' });
  const roleForm = opPage.getByRole('form', { name: 'Act as GM' });
  await roleForm.waitFor({ timeout: 10000 });
  const roleSelect = roleForm.locator('select#role-act-as');
  await roleSelect.waitFor({ timeout: 10000 });
  const roleOptions = await roleSelect.locator('option').evaluateAll((opts) => opts.map((o) => o.value));
  assert(
    roleOptions.includes('fixture-operator') && roleOptions.includes('fixture-outsider'),
    `act-as options mismatch: ${roleOptions.join(',')}`,
  );
  await roleSelect.selectOption('fixture-outsider');
  await roleForm.getByRole('button', { name: 'Act as GM' }).click();
  await opPage.getByText(/Acting as Fixture Outsider/).waitFor({ timeout: 10000 });
  const actingCookie = await sessionCookieValue();
  assert(actingCookie !== oldOperatorCookie, 'act-as did not rotate session cookie');

  const staleOperator = await request(`${cfg.origin}/api/me`, {
    headers: { Cookie: `ledger_session=${oldOperatorCookie}` },
  });
  assert(
    staleOperator.status === 401 && staleOperator.body?.error === 'unauthorized',
    `old operator cookie status=${staleOperator.status}`,
  );
  const actingMe = await ctxReq(opCtx, '/api/me');
  assert(
    actingMe.status === 200 && actingMe.body?.mode === 'acting' &&
      actingMe.body?.account?.id === 'fixture-outsider' &&
      actingMe.body?.account?.operator === false &&
      actingMe.body?.realAccount?.id === 'fixture-operator' &&
      actingMe.body?.effectiveAccountId === 'fixture-outsider',
    `acting /api/me mismatch: ${actingMe.text}`,
  );
  for (const pathname of [
    '/api/scheduler/keys',
    '/api/scheduler/notifications/routes',
    '/api/scheduler/notifications/preferences',
    '/api/campaigns',
    `/api/scheduler/campaigns/${outsiderCampaign.id}/settings`,
  ]) {
    r = await ctxReq(opCtx, pathname);
    assert(r.status === 403 && r.body?.error === 'forbidden', `acting global ${pathname} status=${r.status} ${r.text}`);
  }
  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${outsiderCampaign.id}`);
  assert(
    r.status === 200 && r.body?.id === outsiderCampaign.id && r.body?.gmId === 'fixture-outsider',
    `acting assigned campaign status=${r.status} ${r.text}`,
  );
  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${campaign.id}`);
  assert(r.status === 403 && r.body?.error === 'forbidden', `acting unrelated campaign status=${r.status} ${r.text}`);

  await opPage.getByRole('button', { name: 'Stop acting' }).click();
  await opPage.getByRole('form', { name: 'Act as GM' }).waitFor({ timeout: 10000 });
  const restoredCookie = await sessionCookieValue();
  assert(
    restoredCookie !== actingCookie && restoredCookie !== oldOperatorCookie,
    'stop acting did not rotate session cookie',
  );
  const staleActing = await request(`${cfg.origin}/api/me`, {
    headers: { Cookie: `ledger_session=${actingCookie}` },
  });
  assert(
    staleActing.status === 401 && staleActing.body?.error === 'unauthorized',
    `old acting cookie status=${staleActing.status}`,
  );
  const restoredMe = await ctxReq(opCtx, '/api/me');
  assert(
    restoredMe.status === 200 && restoredMe.body?.mode === 'normal' &&
      restoredMe.body?.operator === true &&
      restoredMe.body?.account?.id === 'fixture-operator' &&
      restoredMe.body?.realAccount?.id === 'fixture-operator',
    `restored /api/me mismatch: ${restoredMe.text}`,
  );
  csrf = restoredMe.body.csrf;
  r = await ctxReq(opCtx, '/api/scheduler/keys');
  assert(r.status === 200 && Array.isArray(r.body), `restored operator keys status=${r.status} ${r.text}`);
  r = await ctxReq(opCtx, '/api/scheduler/notifications/preferences');
  assert(
    r.status === 200 && r.body?.accountId === 'fixture-operator' && r.body?.dmOptIn === false,
    `operator notification preference GET status=${r.status} ${r.text}`,
  );
  r = await ctxReq(opCtx, '/api/scheduler/notifications/preferences', {
    method: 'PATCH',
    headers: mut(),
    body: { dmOptIn: true },
  });
  assert(
    r.status === 200 && r.body?.accountId === 'fixture-operator' && r.body?.dmOptIn === true,
    `operator notification preference PATCH status=${r.status} ${r.text}`,
  );
  pass('Act as GM: cookie rotation/invalidation, global settings denied, stop restores operator');

  // Non-admin assigned GM: scheduling positives stay available, while cast/content/admin-only routes deny.
  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${outsiderCampaign.id}/rules`, {
    method: 'PUT',
    headers: mut(1),
    body: rule,
  });
  assert(r.status === 200 && r.body?.revision === 2, `outsider GM rule setup status=${r.status} ${r.text}`);
  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${outsiderCampaign.id}/status`, {
    method: 'POST',
    headers: mut(2),
    body: { action: 'launch' },
  });
  assert(
    r.status === 200 && r.body?.status === 'active' && r.body?.revision === 3,
    `outsider GM launch setup status=${r.status} ${r.text}`,
  );
  const gmRev = 3;
  r = await ctxReq(opCtx, `/api/scheduler/campaigns/${outsiderCampaign.id}/slots`);
  assert(r.status === 200 && Array.isArray(r.body) && r.body.length > 0, `outsider GM slots setup status=${r.status} ${r.text}`);
  const gmSlot = r.body.find((slot) => !slot.skipped && Date.parse(slot.start) > Date.now());
  assert(gmSlot && Number.isInteger(gmSlot.number), `no future numbered slot for outsider GM: ${r.text}`);
  const q = (value) => `'${String(value).replaceAll("'", "''")}'`;

  const gmCtx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  try {
    const gmPage = await oauthLogin(gmCtx, 'outsider');
    const gmMe = await ctxReq(gmCtx, '/api/me');
    assert(
      gmMe.status === 200 && gmMe.body?.mode === 'normal' && gmMe.body?.operator === false &&
        gmMe.body?.account?.id === 'fixture-outsider' && gmMe.body?.csrf,
      `assigned GM /api/me mismatch: ${gmMe.text}`,
    );
    const gmHeaders = (revision) => ({
      Origin: cfg.origin,
      'X-CSRF-Token': gmMe.body.csrf,
      ...(revision === undefined ? {} : { 'If-Match': `"${revision}"` }),
    });

    await gmPage.goto(`${cfg.origin}/schedule`, { waitUntil: 'domcontentloaded' });
    await gmPage.getByRole('heading', { name: 'Schedule campaigns' }).waitFor({ timeout: 10000 });
    await gmPage.getByRole('link', { name: /M2 Outsider GM/ }).click();
    await gmPage.getByRole('heading', { name: 'M2 Outsider GM sessions' }).waitFor({ timeout: 10000 });
    await gmPage.getByRole('form', { name: 'Recurrence rule form' }).waitFor({ timeout: 10000 });
    await gmPage.getByRole('form', { name: 'Add one-off or Session 0 form' }).waitFor({ timeout: 10000 });
    await gmPage
      .getByText('Only a live normal super administrator can launch, pause, activate, or end a campaign.', { exact: true })
      .waitFor({ timeout: 10000 });
    await gmPage
      .getByText('Only a live normal super administrator can change cast, campaign metadata, or settings.', { exact: true })
      .waitFor({ timeout: 10000 });
    assert(
      (await gmPage.getByRole('link', { name: 'New schedule campaign' }).count()) === 0 &&
        (await gmPage.getByRole('form', { name: 'Add cast member' }).count()) === 0 &&
        (await gmPage.getByRole('form', { name: 'Campaign metadata' }).count()) === 0 &&
        (await gmPage.getByRole('form', { name: 'Campaign settings' }).count()) === 0,
      'non-admin GM browser workbench exposed admin-only controls',
    );

    r = await ctxReq(gmCtx, '/api/scheduler/campaigns');
    assert(
      r.status === 200 && Array.isArray(r.body) &&
        r.body.some((item) => item.id === outsiderCampaign.id) &&
        !r.body.some((item) => item.id === campaign.id),
      `non-admin GM campaign list mismatch: status=${r.status} ${r.text}`,
    );
    r = await ctxReq(gmCtx, `/api/scheduler/campaigns/${outsiderCampaign.id}`);
    assert(
      r.status === 200 && r.body?.id === outsiderCampaign.id && r.body?.gmId === 'fixture-outsider' &&
        r.body?.revision === gmRev,
      `non-admin GM own campaign status=${r.status} ${r.text}`,
    );
    r = await ctxReq(gmCtx, `/api/scheduler/campaigns/${campaign.id}`);
    assert(r.status === 403 && r.body?.error === 'forbidden', `non-admin GM unrelated campaign status=${r.status} ${r.text}`);
    r = await ctxReq(gmCtx, `/api/scheduler/campaigns/${outsiderCampaign.id}/rules`);
    assert(r.status === 200 && Array.isArray(r.body) && r.body.length === 1, `non-admin GM rules status=${r.status} ${r.text}`);
    r = await ctxReq(gmCtx, `/api/scheduler/campaigns/${outsiderCampaign.id}/cast`);
    assert(r.status === 200 && Array.isArray(r.body), `non-admin GM cast read status=${r.status} ${r.text}`);
    const gmCast = r.body.find((member) => member.is_gm && member.discordId === 'fixture-outsider');
    assert(gmCast?.id, `non-admin GM cast missing assigned GM seat: ${r.text}`);

    const gmDeniedStateSql = `select
      (select revision::text from campaign where id = ${q(outsiderCampaign.id)}),
      (select count(*)::text from campaign),
      (select count(*)::text from cast_member where campaign_id = ${q(outsiderCampaign.id)}),
      coalesce((select coalesce(title, '') || '|' || coalesce(teaser, '')
        from content where campaign_id = ${q(outsiderCampaign.id)} and number = ${Number(gmSlot.number)}), ''),
      (select skipped::text || '|' || coalesce(number::text, 'null') || '|' || date::text || '|' ||
        to_char(start_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') || '|' || duration_minutes::text
        from slot where campaign_id = ${q(outsiderCampaign.id)} and id = ${q(gmSlot.id)})`;
    const beforeGmDenied = await psql(gmDeniedStateSql);
    for (const [label, method, pathname, body, revision] of [
      ['campaign metadata PATCH', 'PATCH', `/api/scheduler/campaigns/${outsiderCampaign.id}`, { name: 'GM Rename Denied' }, gmRev],
      ['campaign status POST', 'POST', `/api/scheduler/campaigns/${outsiderCampaign.id}/status`, { action: 'pause' }, gmRev],
      ['settings GET', 'GET', `/api/scheduler/campaigns/${outsiderCampaign.id}/settings`, undefined, undefined],
      ['settings PATCH', 'PATCH', `/api/scheduler/campaigns/${outsiderCampaign.id}/settings`, { guildId: '910000000000000099' }, gmRev],
      ['campaign create', 'POST', '/api/scheduler/campaigns', { name: 'GM Create Denied' }, undefined],
      ['cast POST', 'POST', `/api/scheduler/campaigns/${outsiderCampaign.id}/cast`, { character: 'GM Forbidden', discordId: '910000000000000099' }, gmRev],
      ['cast PATCH', 'PATCH', `/api/scheduler/campaigns/${outsiderCampaign.id}/cast/${gmCast.id}`, { character: 'GM Rename Forbidden' }, gmRev],
      ['content PATCH', 'PATCH', `/api/scheduler/campaigns/${outsiderCampaign.id}/slots/${gmSlot.id}`, { title: 'GM Forbidden Title', teaser: 'GM Forbidden Teaser' }, gmRev],
      ['slot create with content', 'POST', `/api/scheduler/campaigns/${outsiderCampaign.id}/slots`, { date: gmSlot.date, start: gmSlot.start, duration: 60, title: 'GM Forbidden New Slot' }, gmRev],
      ['keys GET', 'GET', '/api/scheduler/keys', undefined, undefined],
      ['notifications GET', 'GET', '/api/scheduler/notifications/routes', undefined, undefined],
      ['notification prefs GET', 'GET', '/api/scheduler/notifications/preferences', undefined, undefined],
      ['notification prefs PATCH', 'PATCH', '/api/scheduler/notifications/preferences', { dmOptIn: true }, undefined],
      ['legacy campaigns GET', 'GET', '/api/campaigns', undefined, undefined],
      ['folders GET', 'GET', '/api/folders', undefined, undefined],
    ]) {
      r = await ctxReq(gmCtx, pathname, {
        method,
        headers: gmHeaders(revision),
        ...(body === undefined ? {} : { body }),
      });
      assert(r.status === 403 && r.body?.error === 'forbidden', `non-admin GM denied ${label} status=${r.status} ${r.text}`);
    }
    assert((await psql(gmDeniedStateSql)) === beforeGmDenied, 'non-admin GM denied requests mutated campaign state');

    r = await ctxReq(gmCtx, `/api/scheduler/campaigns/${outsiderCampaign.id}/slots/${gmSlot.id}/skip`, {
      method: 'POST',
      headers: gmHeaders(gmRev),
    });
    assert(
      r.status === 200 && r.body?.id === gmSlot.id && r.body?.skipped === true && r.body?.revision === gmRev + 1,
      `own-GM scheduling skip status=${r.status} ${r.text}`,
    );
    pass('assigned non-admin GM scheduling read/skip 200; cast/content/metadata/settings/global controls 403 unchanged');
  } finally {
    await gmCtx.close();
  }

  const playerCtx = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  try {
    const playerPage = await oauthLogin(playerCtx, 'operator', true);
    const playerMe = await ctxReq(playerCtx, '/api/me');
    assert(
      playerMe.status === 200 && playerMe.body?.mode === 'player' && playerMe.body?.operator === false &&
        playerMe.body?.account?.id === 'fixture-operator' && playerMe.body?.csrf,
      `player browser /api/me mismatch: ${playerMe.text}`,
    );
    for (const pathname of ['/', '/schedule', `/schedule/${outsiderCampaign.id}`, '/schedule/new']) {
      await playerPage.goto(`${cfg.origin}${pathname}`, { waitUntil: 'domcontentloaded' });
      const alert = playerPage.getByRole('alert');
      await alert.waitFor({ timeout: 10000 });
      const text = (await alert.textContent()).replace(/\s+/g, ' ').trim();
      assert(
        text === 'Player seats record their own attendance through signed Discord commands. Browser schedule and control panels are not available.',
        `player browser ${pathname} alert=${text}`,
      );
      assert(
        (await playerPage.getByRole('heading', { name: 'Schedule campaigns' }).count()) === 0 &&
          (await playerPage.getByRole('link', { name: 'Schedule' }).count()) === 0 &&
          (await playerPage.getByRole('link', { name: 'New schedule campaign' }).count()) === 0 &&
          (await playerPage.getByRole('form', { name: 'New schedule campaign form' }).count()) === 0 &&
          (await playerPage.getByRole('form', { name: 'Recurrence rule form' }).count()) === 0 &&
          (await playerPage.getByRole('form', { name: 'Add one-off or Session 0 form' }).count()) === 0,
        `player browser ${pathname} exposed schedule workbench controls`,
      );
    }
    const mainStateSql = `select revision::text || '|' ||
      (select count(*)::text from audit where campaign_id = ${q(campaign.id)}) || '|' ||
      (select count(*)::text from campaign)
      from campaign where id = ${q(campaign.id)}`;
    const beforePlayerDenied = await psql(mainStateSql);
    const playerHeaders = { Origin: cfg.origin, 'X-CSRF-Token': playerMe.body.csrf };
    for (const [label, method, pathname, body] of [
      ['list campaigns', 'GET', '/api/scheduler/campaigns', undefined],
      ['own campaign read', 'GET', `/api/scheduler/campaigns/${outsiderCampaign.id}`, undefined],
      ['slots read', 'GET', `/api/scheduler/campaigns/${outsiderCampaign.id}/slots`, undefined],
      ['settings read', 'GET', `/api/scheduler/campaigns/${outsiderCampaign.id}/settings`, undefined],
      ['keys read', 'GET', '/api/scheduler/keys', undefined],
      ['notification prefs read', 'GET', '/api/scheduler/notifications/preferences', undefined],
      ['notification prefs write', 'PATCH', '/api/scheduler/notifications/preferences', { dmOptIn: true }],
      ['legacy campaigns read', 'GET', '/api/campaigns', undefined],
      ['folders read', 'GET', '/api/folders', undefined],
      ['campaign create', 'POST', '/api/scheduler/campaigns', { name: 'Player Create Denied' }],
      ['campaign status', 'POST', `/api/scheduler/campaigns/${outsiderCampaign.id}/status`, { action: 'pause' }],
      ['slot skip', 'POST', `/api/scheduler/campaigns/${campaign.id}/slots/${s1.id}/skip`, undefined],
    ]) {
      r = await ctxReq(playerCtx, pathname, {
        method,
        headers: playerHeaders,
        ...(body === undefined ? {} : { body }),
      });
      assert(r.status === 403 && r.body?.error === 'forbidden', `player denied ${label} status=${r.status} ${r.text}`);
    }
    assert((await psql(mainStateSql)) === beforePlayerDenied, 'player denied scheduler requests mutated campaign state');
    pass('browser player mode shows only Discord attendance denial and exposes no schedule workbench; scheduler APIs 403');
  } finally {
    await playerCtx.close();
  }

  // Campaigns home and Schedule share scheduler records; one New campaign creates Setup with next steps.
  const uxCampaignName = 'M2 UX Regression';
  const uxFolderId = sha256(`${cfg.environment}\n${cfg.label}`);
  await psql(`insert into worker_folder (worker_id, id, label, seen_at)
    values ('fixture-worker', ${q(uxFolderId)}, ${q(cfg.label)}, now())
    on conflict (worker_id, id) do update set label = excluded.label, seen_at = now()`);
  const apiCampaigns = await ctxReq(opCtx, '/api/scheduler/campaigns');
  assert(apiCampaigns.status === 200 && Array.isArray(apiCampaigns.body), `ux campaigns api status=${apiCampaigns.status} ${apiCampaigns.text}`);
  for (const [route, heading] of [['/', 'Campaigns'], ['/schedule', 'Schedule campaigns']]) {
    await opPage.goto(`${cfg.origin}${route}`, { waitUntil: 'domcontentloaded' });
    await opPage.getByRole('heading', { name: heading }).waitFor({ timeout: 10000 });
    await opPage.getByRole('link', { name: /M2 Synthetic Chicago/ }).waitFor({ timeout: 10000 });
    const cardCount = await opPage.locator('.schedule-card').count();
    assert(cardCount === apiCampaigns.body.length, `ux home/schedule record count ${route}: ${cardCount} vs ${apiCampaigns.body.length}`);
    assert(
      (await opPage.getByRole('link', { name: 'New campaign' }).count()) === 1 &&
        (await opPage.getByRole('link', { name: 'New schedule campaign' }).count()) === 0,
      `ux duplicate or missing New campaign on ${route}`,
    );
  }
  await opPage.goto(`${cfg.origin}/`, { waitUntil: 'domcontentloaded' });
  await opPage.getByRole('heading', { name: 'Campaigns' }).waitFor({ timeout: 10000 });
  await opPage.getByRole('link', { name: 'New campaign' }).click();
  await opPage.waitForURL(/\/schedule\/new$/, { timeout: 10000 });
  await opPage.getByRole('heading', { name: 'New campaign' }).waitFor({ timeout: 10000 });
  assert((await opPage.getByText(/Completed session/i).count()) === 0, 'normal New campaign asks for a completed session');
  const newCampaignForm = opPage.getByRole('form', { name: 'New campaign form' });
  await newCampaignForm.getByLabel('Name', { exact: true }).fill(uxCampaignName);
  await opPage.getByRole('button', { name: 'Create campaign', exact: true }).click();
  await opPage.waitForURL(
    (url) => /^\/schedule\/[^/]+$/.test(url.pathname) && url.pathname !== '/schedule/new',
    { timeout: 10000 },
  );
  const uxCampaignId = new URL(opPage.url()).pathname.split('/').pop();
  assert(uxCampaignId && uxCampaignId !== 'new', `ux campaign URL resolved to ${opPage.url()}`);
  await opPage.getByRole('heading', { name: `${uxCampaignName} sessions` }).waitFor({ timeout: 10000 });
  await opPage.getByRole('heading', { name: `Next steps to activate ${uxCampaignName}` }).waitFor({ timeout: 10000 });
  const settingsForm = opPage.getByRole('form', { name: 'Campaign settings' });
  await settingsForm.waitFor({ timeout: 10000 });
  const folderSelect = settingsForm.getByLabel('Document folder', { exact: true });
  assert(
    (await folderSelect.evaluate((el) => el.tagName)) === 'SELECT',
    'Document folder is not an exact-label selector',
  );
  const folderOptions = await ctxReq(opCtx, '/api/folders');
  assert(
    folderOptions.status === 200 && Array.isArray(folderOptions.body?.folders),
    `folders API status=${folderOptions.status} ${folderOptions.text}`,
  );
  const labels = folderOptions.body.folders.map((folder) => folder.label);
  assert(labels.includes(cfg.label), `folders API missing ${cfg.label}: ${folderOptions.text}`);
  await opPage.waitForFunction(
    (expected) => {
      const select = document.querySelector('select[id$="-document-folder"]');
      if (!select) return false;
      const values = Array.from(select.options).map((option) => option.value);
      return expected.every((label) => values.includes(label));
    },
    labels,
    { timeout: 10000 },
  );
  const titlePrefixInput = settingsForm.getByLabel('Title prefix', { exact: true });
  const fixedTeaserInput = settingsForm.getByLabel('Fixed teaser', { exact: true });
  const calendarPosting = settingsForm.getByRole('checkbox', { name: 'Calendar posting', exact: true });
  const saveSettings = settingsForm.getByRole('button', { name: 'Save settings', exact: true });
  await folderSelect.selectOption({ label: cfg.label });
  await titlePrefixInput.fill('Draft kept');
  await fixedTeaserInput.fill('Fixed teaser draft');
  await calendarPosting.check();
  await saveSettings.click();
  await opPage
    .getByRole('alert')
    .filter({ hasText: 'Calendar posting needs both a calendar ID and a calendar series ID' })
    .first()
    .waitFor({ timeout: 10000 });
  assert((await titlePrefixInput.inputValue()) === 'Draft kept', 'settings title prefix draft lost on validation error');
  assert((await fixedTeaserInput.inputValue()) === 'Fixed teaser draft', 'settings fixed teaser draft lost on validation error');
  assert((await folderSelect.inputValue()) === cfg.label, 'settings document folder draft lost on validation error');
  await calendarPosting.uncheck();
  await saveSettings.click();
  await opPage
    .getByRole('status')
    .filter({ hasText: 'Campaign settings saved.' })
    .first()
    .waitFor({ timeout: 10000 });
  assert((await folderSelect.inputValue()) === cfg.label, 'settings document folder did not save');
  assert((await titlePrefixInput.inputValue()) === 'Draft kept', 'settings title prefix did not save');
  assert((await fixedTeaserInput.inputValue()) === 'Fixed teaser draft', 'settings fixed teaser did not save');
  await opPage.goto(`${cfg.origin}/schedule`, { waitUntil: 'domcontentloaded' });
  await opPage.getByRole('heading', { name: 'Schedule campaigns' }).waitFor({ timeout: 10000 });
  const setupToggle = opPage.getByRole('checkbox', { name: 'Show setup campaigns', exact: true });
  assert(await setupToggle.isChecked(), 'setup campaigns are hidden by default');
  await setupToggle.uncheck();
  assert(
    (await opPage.getByRole('link', { name: new RegExp(uxCampaignName) }).count()) === 0,
    'setup campaign remained visible after hiding setup campaigns',
  );
  await setupToggle.check();
  await opPage.getByRole('link', { name: new RegExp(uxCampaignName) }).click();
  await opPage.waitForURL(new RegExp(`/schedule/${uxCampaignId}(?:\\?|$)`), { timeout: 10000 });
  await opPage.getByRole('heading', { name: `${uxCampaignName} sessions` }).waitFor({ timeout: 10000 });
  await opPage.getByRole('heading', { name: `Next steps to activate ${uxCampaignName}` }).waitFor({ timeout: 10000 });
  await settingsForm.waitFor({ timeout: 10000 });
  assert((await folderSelect.inputValue()) === cfg.label, 'saved document folder lost on reload');
  assert((await titlePrefixInput.inputValue()) === 'Draft kept', 'saved title prefix lost on reload');
  assert((await fixedTeaserInput.inputValue()) === 'Fixed teaser draft', 'saved fixed teaser lost on reload');
  await opPage.getByRole('button', { name: 'Launch campaign', exact: true }).click();
  await opPage
    .getByRole('group', { name: 'Confirm Launch campaign', exact: true })
    .getByRole('button', { name: 'Confirm launch', exact: true })
    .click();
  await opPage
    .getByRole('alert')
    .filter({ hasText: 'Add and save a recurrence rule' })
    .first()
    .waitFor({ timeout: 10000 });
  assert((await titlePrefixInput.inputValue()) === 'Draft kept', 'settings draft lost on activation error');
  assert((await fixedTeaserInput.inputValue()) === 'Fixed teaser draft', 'settings fixed teaser lost on activation error');
  assert((await folderSelect.inputValue()) === cfg.label, 'settings folder lost on activation error');
  for (const width of [320, 390, 768, 1440]) {
    await opPage.setViewportSize({ width, height: 900 });
    await opPage.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    if (layoutProbeSource) {
      const probeResult = await opPage.evaluate(layoutProbeExpression(layoutProbeSource));
      console.log(`layout probe ${width}px: ${JSON.stringify(probeResult)}`);
    }
    const geo = await opPage.evaluate(() => {
      const vw = window.innerWidth;
      const offenders = [];
      const tooSmall = [];
      for (const el of document.querySelectorAll(
        '.app, .schedule, .schedule-panel, .notice, .schedule-settings-group, .setup-step-list, a, button, input, select, textarea',
      )) {
        const style = getComputedStyle(el);
        if (style.display === 'none' || style.visibility === 'hidden') continue;
        const r = el.getBoundingClientRect();
        if (r.width === 0 || r.height === 0) continue;
        if (r.left < -1 || r.right > vw + 1) {
          offenders.push(`${el.tagName.toLowerCase()}${el.id ? '#' + el.id : ''} [${r.left.toFixed(1)},${r.right.toFixed(1)}]`);
        }
        if (el.matches('input:not([type="checkbox"]):not([type="radio"]), select, textarea, button')) {
          if (r.height < 44) tooSmall.push(`${el.tagName.toLowerCase()}${el.id ? '#' + el.id : ''} h=${r.height.toFixed(1)}`);
          if (parseFloat(style.fontSize) < 16) tooSmall.push(`${el.tagName.toLowerCase()}${el.id ? '#' + el.id : ''} font=${style.fontSize}`);
        }
      }
      return {
        docOverflow: document.documentElement.scrollWidth - vw,
        bodyOverflow: document.body.scrollWidth - vw,
        offenders,
        tooSmall,
      };
    });
    assert(
      geo.docOverflow <= 1 && geo.bodyOverflow <= 1 && geo.offenders.length === 0 && geo.tooSmall.length === 0,
      `ux campaign geometry ${width}px: ${JSON.stringify(geo)}`,
    );
  }
  await opPage.setViewportSize({ width: 1440, height: 900 });
  const signedOutCtx = await browser.newContext();
  try {
    const signedOutPage = await signedOutCtx.newPage();
    await signedOutPage.goto(`${cfg.origin}/`, { waitUntil: 'domcontentloaded' });
    await signedOutPage.getByRole('link', { name: 'Sign in with test provider' }).waitFor({ timeout: 10000 });
  } finally {
    await signedOutCtx.close();
  }
  pass('campaign home/Schedule share records; New campaign setup/reopen, error next steps, draft preservation, loopback sign-in label, and 320/390/768/1440 geometry');

  verifyManifest();
  pass('source manifest unchanged');
}

try {
  await main();
} catch (err) {
  console.error(`FAIL: ${err?.message || err}`);
  process.exitCode = 1;
} finally {
  await cleanup();
}
