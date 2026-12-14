import { createHash } from 'node:crypto';
import { test as base, expect, type Page, type Route } from '@playwright/test';
import { storeCoverageAsset } from './coverage-assets';
import { startContextJSCoverage } from './coverage-collector';
import { writeFile } from 'node:fs/promises';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const rawCoverageDir = join(dirname(fileURLToPath(import.meta.url)), '..', 'coverage', 'e2e-raw');
const assetCache = new Map<string, Promise<string>>();

async function saveAsset(url: string, source?: string) {
  let sourceMap;
  try {
    const response = await fetch(`${url}.map`);
    if (response.ok) sourceMap = await response.json();
  } catch {
    // Coverage is still usable without a source map.
  }
  return storeCoverageAsset(rawCoverageDir, source, sourceMap);
}

export const test = base.extend<{ coverageCollector: void }>({
  coverageCollector: [
    async ({ page, context }, use, testInfo) => {
      if (process.env.PW_COVERAGE !== '1') {
        await use();
        return;
      }

      // Cover every page in the context, including tabs a test opens with context.newPage().
      const stopCoverage = await startContextJSCoverage(page, context);
      try {
        await use();
      } finally {
        const entries = await stopCoverage();
        const assetEntries = entries.filter((entry) => {
          try {
            const pathname = new URL(entry.url).pathname;
            return pathname.startsWith('/assets/') && pathname.endsWith('.js');
          } catch {
            return false;
          }
        });

        const enriched = await Promise.all(
          assetEntries.map(async ({ source, ...entry }) => {
            const key = source === undefined ? entry.url : `${entry.url}:${createHash('sha256').update(source).digest('hex')}`;
            let asset = assetCache.get(key);
            if (!asset) {
              asset = saveAsset(entry.url, source);
              assetCache.set(key, asset);
            }
            return { ...entry, asset: await asset };
          }),
        );

        if (enriched.length > 0) {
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
