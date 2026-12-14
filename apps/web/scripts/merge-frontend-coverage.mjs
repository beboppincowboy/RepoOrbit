import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { isIncludedSource, normalizeSourcePath } from './coverage-paths.mjs';

const webRoot = join(dirname(fileURLToPath(import.meta.url)), '..');
const unitLcovPath = join(webRoot, 'coverage', 'unit', 'lcov.info');
const e2eLcovPath = join(webRoot, 'coverage', 'e2e', 'lcov.info');
const mergedDir = join(webRoot, 'coverage', 'merged');

function createRecord(file) {
  return {
    file,
    lines: new Map(),
    functions: new Map(),
    branches: new Map(),
  };
}

// Branches are keyed by source line across tools because Vitest (v8) and the Playwright converter
// number BRDA blocks differently; within a single report, block and branch indices are normalized first.
function addTaken(a, b) {
  if (a === null) return b;
  if (b === null) return a;
  return a + b;
}

function parseNonNegInt(raw) {
  if (raw === undefined || !/^\d+$/.test(raw)) return null;
  return Number(raw);
}

const coveredCount = (outcomes) => outcomes.filter((t) => t !== null && t > 0).length;

/** Merges two reports' outcomes for one line; `mismatch` is true when their branch counts differ. */
function mergeLineBranches(a, b) {
  if (a.length === b.length) return { outcomes: a.map((t, i) => addTaken(t, b[i])), mismatch: false };
  // Different branch counts can't be paired up: keep the better-covered side rather than double counting.
  const keepB = coveredCount(b) > coveredCount(a) || (coveredCount(b) === coveredCount(a) && b.length > a.length);
  return { outcomes: [...(keepB ? b : a)], mismatch: true };
}

function foldRecordBranches(targetBlocks, recordBlocks) {
  for (const [lineNo, blocks] of recordBlocks) {
    let destBlocks = targetBlocks.get(lineNo);
    if (!destBlocks) {
      destBlocks = new Map();
      targetBlocks.set(lineNo, destBlocks);
    }
    for (const [blockKey, branches] of blocks) {
      let destBranches = destBlocks.get(blockKey);
      if (!destBranches) {
        destBranches = new Map();
        destBlocks.set(blockKey, destBranches);
      }
      for (const [branchKey, taken] of branches) {
        destBranches.set(branchKey, destBranches.has(branchKey) ? addTaken(destBranches.get(branchKey), taken) : taken);
      }
    }
  }
}

function compareIds(a, b) {
  const na = parseNonNegInt(a);
  const nb = parseNonNegInt(b);
  if (na !== null && nb !== null) return na - nb;
  return a < b ? -1 : a > b ? 1 : 0;
}

function finalizeBranches(lineBlocks) {
  const branches = new Map();
  for (const [lineNo, blocks] of lineBlocks) {
    const outcomes = [];
    for (const [, branchMap] of [...blocks.entries()].sort((a, b) => compareIds(a[0], b[0]))) {
      for (const [, taken] of [...branchMap.entries()].sort((a, b) => compareIds(a[0], b[0]))) {
        outcomes.push(taken);
      }
    }
    branches.set(lineNo, outcomes);
  }
  return branches;
}

function pct(covered, total) {
  return total === 0 ? 100 : Number(((covered / total) * 100).toFixed(2));
}

export function parseLcov(content) {
  const records = new Map();
  const fileLineBlocks = new Map();
  let current = null;
  let lineFnCounts = new Map();
  let rawNameToKeys = new Map();
  let recordBlocks = new Map();
  const flushBranches = () => {
    if (current) {
      let targetBlocks = fileLineBlocks.get(current.file);
      if (!targetBlocks) {
        targetBlocks = new Map();
        fileLineBlocks.set(current.file, targetBlocks);
      }
      foldRecordBranches(targetBlocks, recordBlocks);
    }
    recordBlocks = new Map();
  };

  for (const rawLine of content.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line) continue;

    if (line.startsWith('SF:')) {
      flushBranches();
      const rawPath = line.slice(3);
      lineFnCounts = new Map();
      rawNameToKeys = new Map();
      if (isIncludedSource(rawPath)) {
        const file = normalizeSourcePath(rawPath);
        current = records.get(file) ?? createRecord(file);
        records.set(file, current);
      } else {
        current = null;
      }
      continue;
    }

    if (line === 'end_of_record') {
      flushBranches();
      current = null;
      continue;
    }

    if (!current) continue;

    if (line.startsWith('FN:')) {
      const rest = line.slice(3);
      const comma = rest.indexOf(',');
      if (comma === -1) continue;
      const lineNo = parseNonNegInt(rest.slice(0, comma));
      if (lineNo === null || lineNo === 0) continue;
      const name = rest.slice(comma + 1);
      const occ = lineFnCounts.get(lineNo) ?? 0;
      lineFnCounts.set(lineNo, occ + 1);
      const key = `${lineNo}:${occ}`;
      const queue = rawNameToKeys.get(name) ?? [];
      queue.push(key);
      rawNameToKeys.set(name, queue);
      if (!current.functions.has(key)) {
        current.functions.set(key, { line: lineNo, name, hits: 0 });
      }
    } else if (line.startsWith('FNDA:')) {
      const rest = line.slice(5);
      const comma = rest.indexOf(',');
      if (comma === -1) continue;
      const hits = parseNonNegInt(rest.slice(0, comma));
      if (hits === null) continue;
      const name = rest.slice(comma + 1);
      const queue = rawNameToKeys.get(name);
      const key = queue?.shift() ?? name;
      const existing = current.functions.get(key);
      if (existing) {
        existing.hits += hits;
      } else {
        current.functions.set(key, { line: 0, name, hits });
      }
    } else if (line.startsWith('DA:')) {
      const [lineStr, hitsStr] = line.slice(3).split(',');
      const lineNo = parseNonNegInt(lineStr);
      const hits = parseNonNegInt(hitsStr);
      if (lineNo === null || lineNo === 0 || hits === null) continue;
      current.lines.set(lineNo, (current.lines.get(lineNo) ?? 0) + hits);
    } else if (line.startsWith('BRDA:')) {
      const [lineStr, blockStr, branchStr, takenStr] = line.slice(5).split(',');
      const lineNo = parseNonNegInt(lineStr);
      if (lineNo === null || lineNo === 0 || !blockStr || !branchStr || takenStr === undefined) continue;
      const taken = takenStr === '-' ? null : parseNonNegInt(takenStr);
      if (takenStr !== '-' && taken === null) continue;
      let blocks = recordBlocks.get(lineNo);
      if (!blocks) {
        blocks = new Map();
        recordBlocks.set(lineNo, blocks);
      }
      let branches = blocks.get(blockStr);
      if (!branches) {
        branches = new Map();
        blocks.set(blockStr, branches);
      }
      branches.set(branchStr, branches.has(branchStr) ? addTaken(branches.get(branchStr), taken) : taken);
    }
  }
  flushBranches();

  for (const [file, record] of records) {
    const lineBlocks = fileLineBlocks.get(file);
    if (lineBlocks) record.branches = finalizeBranches(lineBlocks);
  }

  return records;
}

export function mergeRecords(unitMap, e2eMap) {
  const allFiles = new Set([...unitMap.keys(), ...e2eMap.keys()]);
  const merged = new Map();
  /** Lines whose branch counts differ between Unit and E2E; reported rather than silently summed. */
  merged.branchMismatches = [];

  for (const file of [...allFiles].sort()) {
    const out = createRecord(file);
    const unitBranches = unitMap.get(file)?.branches ?? new Map();
    const e2eBranches = e2eMap.get(file)?.branches ?? new Map();
    for (const lineNo of new Set([...unitBranches.keys(), ...e2eBranches.keys()])) {
      const a = unitBranches.get(lineNo);
      const b = e2eBranches.get(lineNo);
      if (!a || !b) {
        out.branches.set(lineNo, [...(a ?? b)]);
        continue;
      }
      const { outcomes, mismatch } = mergeLineBranches(a, b);
      out.branches.set(lineNo, outcomes);
      if (mismatch) merged.branchMismatches.push({ file, line: lineNo, unit: a.length, e2e: b.length });
    }
    for (const src of [unitMap.get(file), e2eMap.get(file)]) {
      if (!src) continue;
      for (const [lineNo, hits] of src.lines) {
        out.lines.set(lineNo, (out.lines.get(lineNo) ?? 0) + hits);
      }
      for (const [key, fn] of src.functions) {
        const existing = out.functions.get(key);
        if (existing) {
          existing.hits += fn.hits;
          if (existing.line === 0 && fn.line > 0) existing.line = fn.line;
        } else {
          out.functions.set(key, { line: fn.line, name: fn.name, hits: fn.hits });
        }
      }
    }
    merged.set(file, out);
  }

  return merged;
}

export function computeStats(record) {
  const linesTotal = record.lines.size;
  const linesCovered = [...record.lines.values()].filter((h) => h > 0).length;
  const funcsTotal = record.functions.size;
  const funcsCovered = [...record.functions.values()].filter((f) => f.hits > 0).length;
  const outcomes = [...record.branches.values()].flat();
  const branchesTotal = outcomes.length;
  const branchesCovered = coveredCount(outcomes);

  return {
    lines: { covered: linesCovered, total: linesTotal, pct: pct(linesCovered, linesTotal) },
    functions: { covered: funcsCovered, total: funcsTotal, pct: pct(funcsCovered, funcsTotal) },
    branches: { covered: branchesCovered, total: branchesTotal, pct: pct(branchesCovered, branchesTotal) },
  };
}

function summarizeTotals(recordsMap) {
  let lc = 0, lt = 0, fc = 0, ft = 0, bc = 0, bt = 0;
  for (const record of recordsMap.values()) {
    const s = computeStats(record);
    lc += s.lines.covered;
    lt += s.lines.total;
    fc += s.functions.covered;
    ft += s.functions.total;
    bc += s.branches.covered;
    bt += s.branches.total;
  }
  return {
    files: recordsMap.size,
    lines: { covered: lc, total: lt, pct: pct(lc, lt) },
    functions: { covered: fc, total: ft, pct: pct(fc, ft) },
    branches: { covered: bc, total: bt, pct: pct(bc, bt) },
  };
}

function formatUncoveredRanges(record) {
  const uncovered = [...record.lines.entries()]
    .filter(([, hits]) => hits === 0)
    .map(([lineNo]) => lineNo)
    .sort((a, b) => a - b);
  if (uncovered.length === 0) return [];
  const ranges = [];
  let start = uncovered[0];
  let end = uncovered[0];
  for (let i = 1; i < uncovered.length; i++) {
    if (uncovered[i] === end + 1) {
      end = uncovered[i];
    } else {
      ranges.push(start === end ? `${start}` : `${start}-${end}`);
      start = end = uncovered[i];
    }
  }
  ranges.push(start === end ? `${start}` : `${start}-${end}`);
  return ranges;
}

function serializeLcov(recordsMap) {
  const chunks = [];
  for (const record of recordsMap.values()) {
    const stats = computeStats(record);
    const sortedFunctions = [...record.functions.values()].sort((a, b) => a.line - b.line);
    chunks.push('TN:');
    chunks.push(`SF:${record.file}`);
    for (const fn of sortedFunctions) {
      chunks.push(`FN:${fn.line},${fn.name}`);
    }
    for (const fn of sortedFunctions) {
      chunks.push(`FNDA:${fn.hits},${fn.name}`);
    }
    chunks.push(`FNF:${stats.functions.total}`);
    chunks.push(`FNH:${stats.functions.covered}`);
    for (const [lineNo, outcomes] of [...record.branches.entries()].sort((a, b) => a[0] - b[0])) {
      outcomes.forEach((taken, i) => chunks.push(`BRDA:${lineNo},0,${i},${taken === null ? '-' : taken}`));
    }
    chunks.push(`BRF:${stats.branches.total}`);
    chunks.push(`BRH:${stats.branches.covered}`);
    for (const [lineNo, hits] of [...record.lines.entries()].sort((a, b) => a[0] - b[0])) {
      chunks.push(`DA:${lineNo},${hits}`);
    }
    chunks.push(`LF:${stats.lines.total}`);
    chunks.push(`LH:${stats.lines.covered}`);
    chunks.push('end_of_record');
  }
  return `${chunks.join('\n')}\n`;
}

/** Throws when a report has no included source lines (e.g. missing source maps), which would otherwise read as 100% (0/0). */
export function assertHasSourceLines(label, records) {
  const lines = [...records.values()].reduce((n, r) => n + r.lines.size, 0);
  if (lines === 0) {
    throw new Error(`${label} LCOV has no source lines under src/ — check that source maps were captured.`);
  }
}

function main() {
  if (!existsSync(unitLcovPath)) {
    console.error(`Unit LCOV not found: ${unitLcovPath}`);
    process.exit(1);
  }
  if (!existsSync(e2eLcovPath)) {
    console.error(`E2E LCOV not found: ${e2eLcovPath}`);
    process.exit(1);
  }

  const unitRecords = parseLcov(readFileSync(unitLcovPath, 'utf8'));
  const e2eRecords = parseLcov(readFileSync(e2eLcovPath, 'utf8'));
  assertHasSourceLines('Unit', unitRecords);
  assertHasSourceLines('E2E', e2eRecords);
  const mergedRecords = mergeRecords(unitRecords, e2eRecords);

  const totals = {
    unit: summarizeTotals(unitRecords),
    e2e: summarizeTotals(e2eRecords),
    merged: summarizeTotals(mergedRecords),
  };

  const files = [...mergedRecords.values()]
    .map((record) => {
      const merged = computeStats(record);
      const unit = unitRecords.has(record.file) ? computeStats(unitRecords.get(record.file)) : null;
      const e2e = e2eRecords.has(record.file) ? computeStats(e2eRecords.get(record.file)) : null;
      const uncoveredFunctions = [...record.functions.values()]
        .filter((fn) => fn.hits === 0)
        .map((fn) => `${fn.name}@L${fn.line}`);
      return {
        file: record.file,
        unitPct: unit ? unit.lines.pct : 0,
        e2ePct: e2e ? e2e.lines.pct : 0,
        merged,
        uncoveredLines: merged.lines.total - merged.lines.covered,
        uncoveredLineRanges: formatUncoveredRanges(record),
        uncoveredFunctions,
      };
    })
    .sort((a, b) => a.merged.lines.pct - b.merged.lines.pct || b.uncoveredLines - a.uncoveredLines);

  mkdirSync(mergedDir, { recursive: true });
  writeFileSync(join(mergedDir, 'lcov.info'), serializeLcov(mergedRecords));
  writeFileSync(
    join(mergedDir, 'summary.json'),
    JSON.stringify({ totals, branchMismatches: mergedRecords.branchMismatches, files }, null, 2),
  );

  const topGaps = files.filter((f) => f.uncoveredLines > 0).slice(0, 25);
  const md = [
    '## Frontend Coverage (Unit + E2E Merged)',
    '',
    '| Suite | Lines | Functions | Branches |',
    '|---|---:|---:|---:|',
    `| Unit (Vitest) | ${totals.unit.lines.pct}% (${totals.unit.lines.covered}/${totals.unit.lines.total}) | ${totals.unit.functions.pct}% | ${totals.unit.branches.pct}% |`,
    `| E2E (Playwright) | ${totals.e2e.lines.pct}% (${totals.e2e.lines.covered}/${totals.e2e.lines.total}) | ${totals.e2e.functions.pct}% | ${totals.e2e.branches.pct}% |`,
    `| **Merged** | **${totals.merged.lines.pct}% (${totals.merged.lines.covered}/${totals.merged.lines.total})** | **${totals.merged.functions.pct}%** | **${totals.merged.branches.pct}%** |`,
    '',
    ...(mergedRecords.branchMismatches.length > 0
      ? [
          `> ${mergedRecords.branchMismatches.length} line(s) report different branch counts in Unit and E2E; the better-covered side was kept for each.`,
          '',
        ]
      : []),
    '### Top Uncovered Frontend Files (sorted by merged line coverage)',
    '',
    '| File | Unit | E2E | Merged | Uncovered Lines |',
    '|---|---:|---:|---:|---:|',
    ...topGaps.map(
      (f) =>
        `| \`${f.file}\` | ${f.unitPct}% | ${f.e2ePct}% | ${f.merged.lines.pct}% | ${f.uncoveredLines} |`,
    ),
    '',
  ].join('\n');

  writeFileSync(join(mergedDir, 'uncovered-summary.md'), md);

  console.log(`Unit:   ${totals.unit.lines.pct}% lines (${totals.unit.lines.covered}/${totals.unit.lines.total})`);
  console.log(`E2E:    ${totals.e2e.lines.pct}% lines (${totals.e2e.lines.covered}/${totals.e2e.lines.total})`);
  if (mergedRecords.branchMismatches.length > 0) {
    console.warn(`Branch count mismatch on ${mergedRecords.branchMismatches.length} line(s); kept the better-covered side.`);
  }
  console.log(`Merged: ${totals.merged.lines.pct}% lines (${totals.merged.lines.covered}/${totals.merged.lines.total})`);
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  main();
}
