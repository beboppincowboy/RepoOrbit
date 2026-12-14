import { mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { storeCoverageAsset } from '../../tests/coverage-assets';
import { describe, expect, it } from 'vitest';
// @ts-expect-error untyped Node ESM script
import { isIncludedSource, normalizeSourcePath } from '../../scripts/coverage-paths.mjs';
// @ts-expect-error untyped Node ESM script
import { computeStats, mergeRecords, parseLcov } from '../../scripts/merge-frontend-coverage.mjs';

describe('coverage-paths', () => {
  it('strips tsr-split, tsr-shared, and query suffixes and excludes node_modules and cssurl', () => {
    expect(normalizeSourcePath('/app/src/routes/_shell/index.tsxtsr-split=component')).toBe('src/routes/_shell/index.tsx');
    expect(normalizeSourcePath('src/routes/_shell/starred.tsx?tsr-shared=1')).toBe('src/routes/_shell/starred.tsx');
    expect(isIncludedSource('/workspace/node_modules/pkg/src/index.ts')).toBe(false);
    expect(isIncludedSource('src/styles.cssurl')).toBe(false);
    expect(isIncludedSource('src/routeTree.gen.ts')).toBe(false);
    expect(isIncludedSource('src/features/board/model.ts')).toBe(true);
  });
});

describe('merge-frontend-coverage', () => {
  it('preserves duplicate function names across different lines and merges Unit + E2E hits', () => {
    const unitLcov = [
      'SF:src/features/board/model.ts',
      'FN:10,render',
      'FN:25,render',
      'FNDA:2,render',
      'FNDA:0,render',
      'DA:10,2',
      'DA:25,0',
      'BRDA:25,0,0,1',
      'BRDA:25,0,1,-',
      'end_of_record',
    ].join('\n');

    const e2eLcov = [
      'SF:src/features/board/model.ts',
      'FN:10,r1',
      'FN:25,r2',
      'FNDA:0,r1',
      'FNDA:3,r2',
      'DA:10,0',
      'DA:25,3',
      'BRDA:25,0,0,0',
      'BRDA:25,0,1,2',
      'end_of_record',
    ].join('\n');

    const merged = mergeRecords(parseLcov(unitLcov), parseLcov(e2eLcov));
    const stats = computeStats(merged.get('src/features/board/model.ts'));
    expect(stats.lines).toEqual({ covered: 2, total: 2, pct: 100 });
    expect(stats.functions).toEqual({ covered: 2, total: 2, pct: 100 });
    expect(stats.branches).toEqual({ covered: 2, total: 2, pct: 100 });
  });
});

describe('E2E coverage assets', () => {
  it('shares identical assets and keeps changes to source or map separate', () => {
    const dir = mkdtempSync(join(tmpdir(), 'coverage-assets-'));
    try {
      const map = { sources: ['first.ts'] };
      const id = storeCoverageAsset(dir, 'first()', map);
      expect(storeCoverageAsset(dir, 'first()', map)).toBe(id);
      expect(storeCoverageAsset(dir, 'second()', map)).not.toBe(id);
      expect(storeCoverageAsset(dir, 'first()')).not.toBe(id);
      expect(readdirSync(join(dir, 'assets'))).toHaveLength(3);
      expect(JSON.parse(readFileSync(join(dir, 'assets', id), 'utf8'))).toEqual({ source: 'first()', sourceMap: map });
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });
});
