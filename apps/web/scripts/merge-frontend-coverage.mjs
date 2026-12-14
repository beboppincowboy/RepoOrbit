import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const webRoot = join(dirname(fileURLToPath(import.meta.url)), '..');
const unitLcovPath = join(webRoot, 'coverage', 'unit', 'lcov.info');
const e2eLcovPath = join(webRoot, 'coverage', 'e2e', 'lcov.info');
const mergedDir = join(webRoot, 'coverage', 'merged');

const EXCLUDED_PATTERNS = [
  /routeTree\.gen\.ts$/,
  /\.test\.[jt]sx?$/,
  /^src\/shared\/test\//,
  /^src\/test\//,
];

function normalizePath(filePath) {
  const normalized = filePath
    .replace(/\\/g, '/')
    .replace(/\?.*$/, '')
    .replace(/tsr-split=[^/]+$/, '');
  const marker = '/src/';
  const idx = normalized.lastIndexOf(marker);
  if (idx !== -1) {
    return `src/${normalized.slice(idx + marker.length)}`;
  }
  return normalized.replace(/^(?:\.\.\/)+/, '').replace(/^apps\/web\//, '').replace(/^\/+/, '');
}

function isIncluded(filePath) {
  return filePath.startsWith('src/') && !EXCLUDED_PATTERNS.some((pattern) => pattern.test(filePath));
}

function createRecord(file) {
  return {
    file,
    lines: new Map(),
    functions: new Map(),
    branches: new Map(),
  };
}

function parseLcov(content) {
  const records = new Map();
  let current = null;
  let lineFnCounts = new Map();
  let rawNameToKey = new Map();

  for (const rawLine of content.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line) continue;

    if (line.startsWith('SF:')) {
      const file = normalizePath(line.slice(3));
      lineFnCounts = new Map();
      rawNameToKey = new Map();
      if (isIncluded(file)) {
        current = records.get(file) ?? createRecord(file);
        records.set(file, current);
      } else {
        current = null;
      }
      continue;
    }

    if (line === 'end_of_record') {
      current = null;
      continue;
    }

    if (!current) continue;

    if (line.startsWith('FN:')) {
      const rest = line.slice(3);
      const comma = rest.indexOf(',');
      if (comma !== -1) {
        const lineNo = Number(rest.slice(0, comma));
        const name = rest.slice(comma + 1);
        const occ = lineFnCounts.get(lineNo) ?? 0;
        lineFnCounts.set(lineNo, occ + 1);
        const key = `${lineNo}:${occ}`;
        rawNameToKey.set(name, key);
        if (!current.functions.has(key)) {
          current.functions.set(key, { line: lineNo, name, hits: 0 });
        }
      }
    } else if (line.startsWith('FNDA:')) {
      const rest = line.slice(5);
      const comma = rest.indexOf(',');
      if (comma !== -1) {
        const hits = Number(rest.slice(0, comma));
        const name = rest.slice(comma + 1);
        const key = rawNameToKey.get(name) ?? name;
        const existing = current.functions.get(key);
        if (existing) {
          existing.hits += hits;
        } else {
          current.functions.set(key, { line: 0, name, hits });
        }
      }
    } else if (line.startsWith('DA:')) {
      const [lineStr, hitsStr] = line.slice(3).split(',');
      const lineNo = Number(lineStr);
      const hits = Number(hitsStr);
      current.lines.set(lineNo, (current.lines.get(lineNo) ?? 0) + hits);
    } else if (line.startsWith('BRDA:')) {
      const [lineStr, blockStr, branchStr, takenStr] = line.slice(5).split(',');
      const key = `${lineStr},${blockStr},${branchStr}`;
      const taken = takenStr === '-' ? null : Number(takenStr);
      const prev = current.branches.get(key);
      if (prev === undefined || prev === null) {
        current.branches.set(key, taken);
      } else if (taken !== null) {
        current.branches.set(key, prev + taken);
      }
    }
  }

  return records;
}

function mergeRecords(unitMap, e2eMap) {
  const allFiles = new Set([...unitMap.keys(), ...e2eMap.keys()]);
  const merged = new Map();

  for (const file of [...allFiles].sort()) {
    const out = createRecord(file);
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
      for (const [key, taken] of src.branches) {
        const prev = out.branches.get(key);
        if (prev === undefined || prev === null) {
          out.branches.set(key, taken);
        } else if (taken !== null) {
          out.branches.set(key, prev + taken);
        }
      }
    }
    merged.set(file, out);
  }

  return merged;
}

function computeStats(record) {
  const linesTotal = record.lines.size;
  const linesCovered = [...record.lines.values()].filter((h) => h > 0).length;
  const funcsTotal = record.functions.size;
  const funcsCovered = [...record.functions.values()].filter((f) => f.hits > 0).length;
  const branchesTotal = record.branches.size;
  const branchesCovered = [...record.branches.values()].filter((b) => b !== null && b > 0).length;
  const pct = (c, t) => (t === 0 ? 100 : Number(((c / t) * 100).toFixed(2)));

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
  const pct = (c, t) => (t === 0 ? 100 : Number(((c / t) * 100).toFixed(2)));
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
    chunks.push('TN:');
    chunks.push(`SF:${record.file}`);
    for (const [, fn] of [...record.functions.entries()].sort((a, b) => a[1].line - b[1].line)) {
      chunks.push(`FN:${fn.line},${fn.name}`);
    }
    for (const [, fn] of [...record.functions.entries()].sort((a, b) => a[1].line - b[1].line)) {
      chunks.push(`FNDA:${fn.hits},${fn.name}`);
    }
    chunks.push(`FNF:${stats.functions.total}`);
    chunks.push(`FNH:${stats.functions.covered}`);
    for (const [key, taken] of record.branches.entries()) {
      chunks.push(`BRDA:${key},${taken === null ? '-' : taken}`);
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
    const uncoveredFunctions = [...record.functions.entries()]
      .filter(([, fn]) => fn.hits === 0)
      .map(([, fn]) => `${fn.name}@L${fn.line}`);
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
writeFileSync(join(mergedDir, 'summary.json'), JSON.stringify({ totals, files }, null, 2));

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
console.log(`Merged: ${totals.merged.lines.pct}% lines (${totals.merged.lines.covered}/${totals.merged.lines.total})`);
