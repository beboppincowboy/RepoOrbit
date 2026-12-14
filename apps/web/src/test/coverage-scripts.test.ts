import { mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import type { Page } from '@playwright/test';
import { storeCoverageAsset } from '../../tests/coverage-assets';
import { startContextJSCoverage } from '../../tests/coverage-collector';
import { describe, expect, it } from 'vitest';
// @ts-expect-error untyped Node ESM script
import { isIncludedSource, normalizeSourcePath } from '../../scripts/coverage-paths.mjs';
// @ts-expect-error untyped Node ESM script
import { assertHasSourceLines, computeStats, mergeRecords, parseLcov } from '../../scripts/merge-frontend-coverage.mjs';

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

  it('matches branches by source line when Vitest (v8) and Playwright number blocks differently', () => {
    // v8 numbers blocks per file; the E2E converter numbers them per line. Same two branches on line 7.
    const unitLcov = ['SF:src/a.ts', 'DA:7,1', 'BRDA:7,3,0,1', 'BRDA:7,3,1,0', 'end_of_record'].join('\n');
    const e2eLcov = ['SF:src/a.ts', 'DA:7,1', 'BRDA:7,0,0,0', 'BRDA:7,0,1,4', 'end_of_record'].join('\n');

    const stats = computeStats(mergeRecords(parseLcov(unitLcov), parseLcov(e2eLcov)).get('src/a.ts'));
    expect(stats.branches).toEqual({ covered: 2, total: 2, pct: 100 });
  });

  it('keeps the better-covered side, without double counting, when branch counts on a line differ', () => {
    const unitLcov = ['SF:src/a.ts', 'DA:7,1', 'BRDA:7,0,0,1', 'BRDA:7,0,1,0', 'end_of_record'].join('\n');
    const e2eLcov = ['SF:src/a.ts', 'DA:7,1', 'BRDA:7,0,0,1', 'BRDA:7,0,1,1', 'BRDA:7,0,2,0', 'end_of_record'].join('\n');

    const merged = mergeRecords(parseLcov(unitLcov), parseLcov(e2eLcov));
    expect(computeStats(merged.get('src/a.ts')).branches).toEqual({ covered: 2, total: 3, pct: 66.67 });
    expect(merged.branchMismatches).toEqual([{ file: 'src/a.ts', line: 7, unit: 2, e2e: 3 }]);
  });

  it('normalizes block/branch indices across repeated records in a single report', () => {
    const lcov = [
      'SF:src/a.ts',
      'DA:7,1',
      'BRDA:7,2,1,0',
      'BRDA:7,2,0,3',
      'end_of_record',
      'SF:src/a.ts?tsr-split=component',
      'DA:7,2',
      'BRDA:7,2,0,1',
      'BRDA:7,2,1,0',
      'end_of_record',
    ].join('\n');

    const record = parseLcov(lcov).get('src/a.ts');
    expect(record.branches.get(7)).toEqual([4, 0]);
    expect(computeStats(record).branches).toEqual({ covered: 1, total: 2, pct: 50 });
  });

  it('rejects a report with no source lines or only malformed records instead of scoring it 100%', () => {
    expect(() => assertHasSourceLines('E2E', parseLcov('SF:node_modules/x.js\nDA:1,1\nend_of_record'))).toThrow(/E2E/);
    expect(() => assertHasSourceLines('E2E', parseLcov('SF:src/b.ts\nDA:bad,1\nBRDA:bad,0,0,1\nend_of_record'))).toThrow(/E2E/);
    expect(() => assertHasSourceLines('Unit', parseLcov('SF:src/a.ts\nDA:1,0\nend_of_record'))).not.toThrow();
  });
});

describe('E2E context coverage collector', () => {
  function fakeContext() {
    const listeners = new Set<(page: Page) => void>();
    return {
      on(_event: 'page', fn: (page: Page) => void) {
        listeners.add(fn);
      },
      off(_event: 'page', fn: (page: Page) => void) {
        listeners.delete(fn);
      },
      emitPage(page: unknown) {
        for (const fn of listeners) fn(page as Page);
      },
    };
  }

  it('skips closed pages without hiding coverage failures on open pages', async () => {
    const ctx = fakeContext();
    const mainEntry = { url: 'http://127.0.0.1:3000/assets/main.js', scriptId: '1', functions: [] };
    const mainPage = {
      isClosed: () => false,
      coverage: {
        startJSCoverage: async () => undefined,
        stopJSCoverage: async () => [mainEntry],
      },
    };
    const closedTab = {
      isClosed: () => true,
      coverage: {
        startJSCoverage: async () => {
          throw new Error('Target closed during start');
        },
        stopJSCoverage: async () => {
          throw new Error('Target closed during stop');
        },
      },
    };

    const stop = await startContextJSCoverage(mainPage, ctx);
    ctx.emitPage(closedTab);
    await expect(stop()).resolves.toEqual([mainEntry]);

    // Now verify an open extra page failing stopJSCoverage propagates the error.
    const ctx2 = fakeContext();
    const failingOpenTab = {
      isClosed: () => false,
      coverage: {
        startJSCoverage: async () => undefined,
        stopJSCoverage: async () => {
          throw new Error('CDP profiler detached unexpectedly');
        },
      },
    };
    const stop2 = await startContextJSCoverage(mainPage, ctx2);
    ctx2.emitPage(failingOpenTab);
    await expect(stop2()).rejects.toThrow('CDP profiler detached unexpectedly');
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
