// SPDX-License-Identifier: GPL-3.0-or-later
import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';

const DURATION = 60;

function fail(message) {
  console.error(`reference-m2: ${message}`);
  process.exit(1);
}

const args = process.argv.slice(2);
if (args.length !== 1) {
  fail('usage: node integration/reference-m2.mjs /absolute/path/to/disposable-scheduler-export');
}
const requested = args[0];
if (!path.isAbsolute(requested)) {
  fail(`path must be absolute: ${requested}`);
}
if (requested.split(path.sep).includes('.git')) {
  fail('refusing path containing .git');
}
if (!fs.existsSync(requested)) {
  fail(`path does not exist: ${requested}`);
}
const root = fs.realpathSync(requested);
if (!fs.statSync(root).isDirectory()) {
  fail(`path is not a directory: ${requested}`);
}
if (root.split(path.sep).includes('.git')) {
  fail('refusing path containing .git');
}
if (fs.existsSync(path.join(root, '.git'))) {
  fail('refusing export containing .git');
}
const packagePath = path.join(root, 'package.json');
if (!fs.existsSync(packagePath) || !fs.statSync(packagePath).isFile()) {
  fail(`export has no package.json: ${root}`);
}
const schedulePath = path.join(root, 'server', 'schedule.js');
if (!fs.existsSync(schedulePath) || !fs.statSync(schedulePath).isFile()) {
  fail(`export has no server/schedule.js: ${root}`);
}

const reference = await import(pathToFileURL(schedulePath).href);

function exportedFunctions(mod) {
  const out = new Map();
  const add = (value) => {
    if (!value) return;
    if (typeof value === 'function') {
      out.set(value.name || 'default', value);
      return;
    }
    if (typeof value !== 'object') return;
    for (const [name, fn] of Object.entries(value)) {
      if (typeof fn === 'function' && !out.has(name)) out.set(name, fn);
    }
  };
  add(mod);
  add(mod?.default);
  return out;
}

const functions = exportedFunctions(reference);

function pickFunction(label, preferred, pattern) {
  const lower = new Map([...functions].map(([name, fn]) => [name.toLowerCase(), [name, fn]]));
  for (const name of preferred) {
    const found = lower.get(name.toLowerCase());
    if (found) return found[1];
  }
  for (const [name, fn] of functions) {
    if (pattern.test(name)) return fn;
  }
  const available = [...functions.keys()].sort().join(', ') || '(none)';
  fail(`server/schedule.js exports no ${label} function; functions: ${available}`);
}

const occurrencesFn = pickFunction(
  'occurrence',
  [
    'occurrences',
    'computeOccurrences',
    'generateOccurrences',
    'getOccurrences',
    'scheduleOccurrences',
    'expandOccurrences',
    'occurrenceDates',
    'recurrenceOccurrences',
  ],
  /occur|recurr/i,
);

const numberSlotsFn = pickFunction(
  'slot numbering',
  [
    'numberSlots',
    'numberCalendarSlots',
    'numberSessionSlots',
    'computeSlotNumbers',
    'computeNumbers',
    'assignNumbers',
    'assignSlotNumbers',
    'slotNumbers',
    'renumberSlots',
    'numbering',
  ],
  /number.*(slot|session|calendar|schedule)|(slot|session|calendar|schedule).*number|^numbers?$|^renumber/i,
);

function asDate(value, label) {
  if (value instanceof Date) {
    if (Number.isNaN(value.getTime())) breakDate(value, label);
    return new Date(value.getTime());
  }
  if (typeof value === 'number') {
    const d = new Date(value);
    if (!Number.isNaN(d.getTime())) return d;
  }
  if (typeof value === 'string') {
    const d = new Date(value);
    if (!Number.isNaN(d.getTime())) return d;
  }
  if (value && typeof value === 'object') {
    if (typeof value.epochMilliseconds === 'number') return new Date(value.epochMilliseconds);
    if (typeof value.toInstant === 'function') return asDate(value.toInstant(), label);
    if (typeof value.toDate === 'function') return asDate(value.toDate(), label);
    if (typeof value.toISOString === 'function') {
      const d = new Date(value.toISOString());
      if (!Number.isNaN(d.getTime())) return d;
    }
  }
  breakDate(value, label);
}

function breakDate(value, label) {
  throw new Error(`invalid ${label} temporal value: ${String(value)}`);
}

function iso(value, label) {
  return asDate(value, label).toISOString().replace(/\.000Z$/, 'Z');
}

function normalizeDate(value, label) {
  if (typeof value === 'string') {
    if (/^\d{4}-\d{2}-\d{2}$/.test(value)) return value;
    const match = value.match(/^(\d{4}-\d{2}-\d{2})/);
    if (match) return match[1];
  }
  if (value && typeof value.toString === 'function') {
    const text = value.toString();
    if (/^\d{4}-\d{2}-\d{2}$/.test(text)) return text;
    const match = text.match(/^(\d{4}-\d{2}-\d{2})/);
    if (match) return match[1];
  }
  throw new Error(`invalid ${label} date: ${String(value)}`);
}

function normalizeOccurrence(item) {
  if (!item || typeof item !== 'object' || Array.isArray(item)) {
    throw new Error(`invalid occurrence result: ${String(item)}`);
  }
  const date = normalizeDate(item.date, 'occurrence');
  if (item.startsAt === undefined) throw new Error(`occurrence ${date} has no startsAt`);
  return { date, start: iso(item.startsAt, 'occurrence start') };
}

function occurrenceRule(rule) {
  const out = {
    firstDate: rule.firstDate,
    localTime: rule.localTime,
    timezone: rule.timezone,
    honorsDst: rule.honorsDst,
    pattern: rule.pattern,
    duration: DURATION,
  };
  if (rule.monthlyOrdinal !== undefined) out.ordinal = rule.monthlyOrdinal;
  return out;
}

async function referenceOccurrences(rule, from, through) {
  const jsRule = occurrenceRule(rule);
  let result = occurrencesFn(jsRule, through, from || undefined);
  if (result && typeof result.then === 'function') result = await result;
  if (result && typeof result !== 'string' && typeof result[Symbol.iterator] === 'function') {
    result = [...result];
  }
  if (!Array.isArray(result)) {
    throw new Error(`occurrence result was not an array: ${String(result)}`);
  }
  const normalized = result.map(normalizeOccurrence);
  if (
    !normalized.every(
      (item) => (!from || item.date >= from) && (!through || item.date <= through),
    )
  ) {
    throw new Error('occurrence result ignored the requested bounds');
  }
  return normalized
    .filter((item) => (!from || item.date >= from) && (!through || item.date <= through))
    .sort((a, b) => a.date.localeCompare(b.date) || a.start.localeCompare(b.start));
}

function fixtureSlot(input) {
  return {
    id: input.id,
    date: input.date,
    start: input.start,
    duration: DURATION,
    timezone: input.timezone || 'UTC',
    number: input.number ?? null,
    skipped: Boolean(input.skipped),
    cancelled: Boolean(input.cancelled),
    extra: Boolean(input.extra),
    sessionZero: Boolean(input.sessionZero),
    locked: Boolean(input.locked),
    manual: Boolean(input.manual),
  };
}

function jsSlot(slot) {
  return {
    id: slot.id,
    date: slot.date,
    startsAt: asDate(slot.start, `slot ${slot.id} start`),
    duration: DURATION,
    durationMinutes: DURATION,
    timezone: slot.timezone,
    number: slot.number,
    skipped: slot.skipped,
    cancelled: slot.cancelled,
    extra: slot.extra,
    sessionZero: slot.sessionZero,
    locked: slot.locked,
    manual: slot.manual,
    processStatus: 'pending',
    attempts: slot.locked ? 1 : 0,
  };
}

function normalizeNumbers(result) {
  const value = result instanceof Map ? Object.fromEntries(result) : result;
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    throw new Error(`slot numbering result was not a map: ${String(value)}`);
  }
  const out = {};
  for (const key of Object.keys(value).sort()) {
    let number = value[key];
    if (number === undefined) continue;
    if (number === null) {
      out[key] = null;
    } else {
      number = Number(number);
      if (!Number.isInteger(number)) {
        throw new Error(`slot ${key} number is not an integer: ${String(number)}`);
      }
      out[key] = number;
    }
  }
  return out;
}

async function referenceNumbers(slots, start, now, mutable) {
  const jsSlots = slots.map(jsSlot);
  let result = numberSlotsFn(jsSlots, start, asDate(now, 'numbering now'), mutable || null);
  if (result && typeof result.then === 'function') result = await result;
  return normalizeNumbers(result);
}

const recurrence = [
  {
    name: 'weekly-wall-chicago-dst',
    rule: {
      firstDate: '2026-03-01',
      localTime: '19:30',
      timezone: 'America/Chicago',
      honorsDst: true,
      pattern: 'weekly',
    },
    from: '',
    through: '2026-03-16',
  },
  {
    name: 'weekly-fixed-chicago-dst',
    rule: {
      firstDate: '2026-03-01',
      localTime: '19:30',
      timezone: 'America/Chicago',
      honorsDst: false,
      pattern: 'weekly',
    },
    from: '',
    through: '2026-03-16',
  },
  {
    name: 'biweekly-bounded',
    rule: {
      firstDate: '2026-01-30',
      localTime: '19:30',
      timezone: 'UTC',
      honorsDst: false,
      pattern: 'biweekly',
    },
    from: '',
    through: '2026-03-01',
  },
  {
    name: 'manual-anchor',
    rule: {
      firstDate: '2026-01-30',
      localTime: '19:30',
      timezone: 'UTC',
      honorsDst: false,
      pattern: 'manual',
    },
    from: '',
    through: '2026-04-30',
  },
  {
    name: 'monthly-fifth',
    rule: {
      firstDate: '2026-01-30',
      localTime: '19:30',
      timezone: 'UTC',
      honorsDst: false,
      pattern: 'monthly',
      monthlyOrdinal: 5,
    },
    from: '',
    through: '2026-04-30',
  },
  {
    name: 'monthly-last',
    rule: {
      firstDate: '2026-01-30',
      localTime: '19:30',
      timezone: 'UTC',
      honorsDst: false,
      pattern: 'monthly',
      monthlyOrdinal: -1,
    },
    from: '',
    through: '2026-04-30',
  },
  {
    name: 'chicago-manual-fold',
    rule: {
      firstDate: '2026-11-01',
      localTime: '01:30',
      timezone: 'America/Chicago',
      honorsDst: true,
      pattern: 'manual',
    },
    from: '',
    through: '2026-11-01',
  },
  {
    name: 'chicago-manual-gap',
    rule: {
      firstDate: '2026-03-08',
      localTime: '02:30',
      timezone: 'America/Chicago',
      honorsDst: true,
      pattern: 'manual',
    },
    from: '',
    through: '2026-03-08',
  },
  {
    name: 'lord-howe-manual-half-hour-gap',
    rule: {
      firstDate: '2026-10-04',
      localTime: '02:15',
      timezone: 'Australia/Lord_Howe',
      honorsDst: true,
      pattern: 'manual',
    },
    from: '',
    through: '2026-10-04',
  },
];

const numbering = [
  {
    name: 'skip-cancel-extra-zero',
    slots: [
      { id: 'future-b', date: '2026-01-14', start: '2026-01-14T19:00:00Z', number: 99 },
      { id: 'zero', date: '2026-01-01', start: '2026-01-01T19:00:00Z', sessionZero: true },
      { id: 'skip', date: '2026-01-03', start: '2026-01-03T19:00:00Z', skipped: true },
      { id: 'future-a', date: '2026-01-11', start: '2026-01-11T19:00:00Z', extra: true },
      { id: 'cancelled', date: '2026-01-12', start: '2026-01-12T19:00:00Z', cancelled: true },
    ],
    start: 1,
    now: '2026-01-10T00:00:00Z',
    mutable: '',
  },
  {
    name: 'frozen-history-and-locked',
    slots: [
      { id: 's1', date: '2026-01-01', start: '2026-01-01T19:00:00Z', number: 1 },
      { id: 's2', date: '2026-01-02', start: '2026-01-02T19:00:00Z', number: 2 },
      { id: 's3', date: '2026-01-11', start: '2026-01-11T19:00:00Z', number: 99 },
      { id: 'locked', date: '2026-01-12', start: '2026-01-12T19:00:00Z', number: 7, locked: true },
      { id: 's4', date: '2026-01-13', start: '2026-01-13T19:00:00Z' },
    ],
    start: 1,
    now: '2026-01-10T00:00:00Z',
    mutable: '',
  },
  {
    name: 'conflict-duplicate-start',
    slots: [
      { id: 'a', date: '2026-01-11', start: '2026-01-11T19:00:00Z' },
      { id: 'b', date: '2026-01-12', start: '2026-01-11T19:00:00Z' },
    ],
    start: 1,
    now: '2026-01-10T00:00:00Z',
    mutable: '',
    conflict: true,
  },
  {
    name: 'mutable-latest-skip',
    slots: [
      { id: 's1', date: '2026-01-01', start: '2026-01-01T19:00:00Z', number: 1 },
      { id: 's2', date: '2026-01-02', start: '2026-01-02T19:00:00Z', number: 2, skipped: true },
      { id: 's3', date: '2026-01-11', start: '2026-01-11T19:00:00Z', number: 99 },
    ],
    start: 1,
    now: '2026-01-10T00:00:00Z',
    mutable: 's2',
  },
];

const fixture = { recurrence: [], numbering: [] };

for (const testCase of recurrence) {
  const want = await referenceOccurrences(testCase.rule, testCase.from, testCase.through);
  fixture.recurrence.push({
    name: testCase.name,
    rule: testCase.rule,
    from: testCase.from,
    through: testCase.through,
    want,
  });
}

for (const testCase of numbering) {
  const slots = testCase.slots.map(fixtureSlot);
  let want = {};
  let conflict = false;
  try {
    want = await referenceNumbers(slots, testCase.start, testCase.now, testCase.mutable);
  } catch (error) {
    if (!testCase.conflict) {
      throw new Error(`numbering case ${testCase.name}: ${error.message}`);
    }
    conflict = true;
  }
  if (testCase.conflict && !conflict) {
    throw new Error(`numbering case ${testCase.name}: reference did not report a conflict`);
  }
  fixture.numbering.push({
    name: testCase.name,
    slots,
    start: testCase.start,
    now: iso(testCase.now, 'numbering now'),
    mutable: testCase.mutable,
    want,
    conflict,
  });
}

process.stdout.write(`${JSON.stringify(fixture, null, 2)}\n`);
