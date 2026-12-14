import type { Page } from '@playwright/test';

type CoveragePage = {
  isClosed: Page['isClosed'];
  coverage: Pick<Page['coverage'], 'startJSCoverage' | 'stopJSCoverage'>;
};
type CoverageContext = {
  on(event: 'page', listener: (page: Page) => void): unknown;
  off(event: 'page', listener: (page: Page) => void): unknown;
};
type CoverageEntry = Awaited<ReturnType<Page['coverage']['stopJSCoverage']>>[number];

/**
 * Starts V8 JS coverage on the primary page and any extra tabs opened via `context.newPage()`,
 * suppressing errors only for pages that closed before coverage started or stopped.
 */
export async function startContextJSCoverage<P extends CoveragePage>(
  page: P,
  context: CoverageContext,
): Promise<() => Promise<CoverageEntry[]>> {
  const tracked = new Map<P, Promise<unknown>>();
  const track = (target: P) => {
    const startup = target.coverage.startJSCoverage({ resetOnNavigation: false }).catch((err: unknown) => err);
    tracked.set(target, startup);
    return startup;
  };

  const onPage = (extra: Page) => {
    track(extra as unknown as P);
  };
  context.on('page', onPage);

  const primaryError = await track(page);
  if (primaryError !== undefined) {
    context.off('page', onPage);
    throw primaryError;
  }

  return async () => {
    context.off('page', onPage);
    const errors: unknown[] = [];
    const perPage = await Promise.all(
      [...tracked.entries()].map(async ([target, startup]) => {
        const startErr = await startup;
        if (startErr !== undefined) {
          if (!target.isClosed()) errors.push(startErr);
          return [];
        }
        if (target.isClosed()) return [];
        try {
          return await target.coverage.stopJSCoverage();
        } catch (stopErr) {
          if (!target.isClosed()) errors.push(stopErr);
          return [];
        }
      }),
    );
    if (errors.length === 1) throw errors[0];
    if (errors.length > 1) throw new AggregateError(errors, 'Failed to collect JS coverage from open page(s)');
    return perPage.flat();
  };
}
