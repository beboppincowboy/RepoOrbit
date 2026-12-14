import { test as base, expect, type Page, type Route } from '@playwright/test';
import { mkdir, writeFile } from 'node:fs/promises';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const rawCoverageDir = join(dirname(fileURLToPath(import.meta.url)), '..', 'coverage', 'e2e-raw');
const sourceMapCache = new Map<string, unknown | null>();

async function fetchSourceMap(scriptUrl: string): Promise<unknown | null> {
  if (sourceMapCache.has(scriptUrl)) {
    return sourceMapCache.get(scriptUrl) ?? null;
  }
  try {
    const response = await fetch(`${scriptUrl}.map`);
    if (!response.ok) {
      sourceMapCache.set(scriptUrl, null);
      return null;
    }
    const map = await response.json();
    sourceMapCache.set(scriptUrl, map);
    return map;
  } catch {
    sourceMapCache.set(scriptUrl, null);
    return null;
  }
}

export const test = base.extend<{ coverageCollector: void }>({
  coverageCollector: [
    async ({ page }, use, testInfo) => {
      if (process.env.PW_COVERAGE !== '1') {
        await use();
        return;
      }

      await page.coverage.startJSCoverage({ resetOnNavigation: false });
      try {
        await use();
      } finally {
        const entries = await page.coverage.stopJSCoverage();
        const assetEntries = entries.filter((entry) => {
          try {
            const pathname = new URL(entry.url).pathname;
            return pathname.startsWith('/assets/') && pathname.endsWith('.js');
          } catch {
            return false;
          }
        });

        const enriched = await Promise.all(
          assetEntries.map(async (entry) => {
            const sourceMap = await fetchSourceMap(entry.url);
            return sourceMap ? { ...entry, sourceMap } : entry;
          }),
        );

        if (enriched.length > 0) {
          await mkdir(rawCoverageDir, { recursive: true });
          const safeId = testInfo.testId.replace(/[^a-zA-Z0-9._-]+/g, '_');
          const outFile = join(rawCoverageDir, `${safeId}-w${testInfo.workerIndex}-r${testInfo.retry}.json`);
          await writeFile(outFile, JSON.stringify(enriched));
        }
      }
    },
    { auto: true },
  ],
});

export { expect, type Page, type Route };
