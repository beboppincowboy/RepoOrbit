import { existsSync, readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { CoverageReport } from 'monocart-coverage-reports';

const webRoot = join(dirname(fileURLToPath(import.meta.url)), '..');
const rawDir = join(webRoot, 'coverage', 'e2e-raw');
const outputDir = join(webRoot, 'coverage', 'e2e');

const EXCLUDED_PATTERNS = [
  /node_modules/,
  /routeTree\.gen\.ts$/,
  /\.test\.[jt]sx?$/,
  /^src\/shared\/test\//,
  /^src\/test\//,
];

function normalizeSourcePath(filePath) {
  const normalized = filePath
    .replace(/\\/g, '/')
    .replace(/\?.*$/, '')
    .replace(/tsr-split=[^/]+$/, '');
  const marker = '/src/';
  const idx = normalized.lastIndexOf(marker);
  if (idx !== -1) {
    return `src/${normalized.slice(idx + marker.length)}`;
  }
  return normalized.replace(/^(?:\.\.\/)+/, '').replace(/^\/+/, '');
}

function isIncludedSource(filePath) {
  const normalized = normalizeSourcePath(filePath);
  if (!normalized.startsWith('src/')) {
    return false;
  }
  return !EXCLUDED_PATTERNS.some((pattern) => pattern.test(normalized));
}

if (!existsSync(rawDir)) {
  console.error(`Raw E2E coverage directory not found: ${rawDir}`);
  process.exit(1);
}

const rawFiles = readdirSync(rawDir).filter((name) => name.endsWith('.json'));
if (rawFiles.length === 0) {
  console.error(`No raw E2E coverage files found in: ${rawDir}`);
  process.exit(1);
}

const mcr = new CoverageReport({
  name: 'Frontend E2E Coverage',
  outputDir,
  reports: [
    ['v8'],
    ['lcovonly', { file: 'lcov.info' }],
    ['json-summary', { file: 'coverage-summary.json' }],
    ['console-summary'],
  ],
  sourceFilter: isIncludedSource,
  sourcePath: normalizeSourcePath,
});

for (const file of rawFiles) {
  const data = JSON.parse(readFileSync(join(rawDir, file), 'utf8'));
  await mcr.add(data);
}

await mcr.generate();

// Ensure SF: lines in lcov.info use consistent `src/...` paths matching Vitest.
const lcovPath = join(outputDir, 'lcov.info');
if (existsSync(lcovPath)) {
  const rawLcov = readFileSync(lcovPath, 'utf8');
  const normalizedLcov = rawLcov
    .split('\n')
    .map((line) => (line.startsWith('SF:') ? `SF:${normalizeSourcePath(line.slice(3))}` : line))
    .join('\n');
  writeFileSync(lcovPath, normalizedLcov);
}
