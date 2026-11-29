import { expect, test, type Page } from '@playwright/test';
import { mockSelected, mockSession, selectedRepo, signedIn } from './mocks';

// Workspace (U5c) against a mocked GraphQL API: coverage display, review state, contributors, timeline gap, access and polling.
const covered = { covered: true, reason: null, through: '2026-11-17T08:00:00Z' };
const missing = (reason: string) => ({ covered: false, reason, through: null });
const stream = (over: object = {}) => ({ phase: 'current', boundary: '2026-08-01T00:00:00Z', catchupThrough: null, lastSuccessAt: '2026-11-17T08:00:00Z', failureCode: null, jobState: 'queued', nextAttemptAt: '2026-11-17T09:00:00Z', ...over });
const child = { complete: true, pendingChildren: 0, lastSuccessAt: '2026-11-17T08:00:00Z', failureCode: null, nextAttemptAt: null };
const activity = (over: object = {}) => ({ synchronized: true, message: '', archived: false, issues: stream(), pullRequests: stream(), releases: stream(), reviews: child, comments: child, issueEvents: { traversal: stream(), historicalGap: false }, futureResources: [], ...over });
// An uncovered daily column is null for every day (metrics-definitions 5.6).
const days = (n: number, covered = true) => Array.from({ length: n }, (_, i) => ({
  day: new Date(Date.UTC(2026, 10, 17 - (n - 1 - i))).toISOString(),
  issuesOpened: covered ? i % 3 : null,
  pullRequestsMerged: covered ? i % 2 : null,
}));
const fits = (page: Page) => page.getByRole('main').evaluate(el => el.scrollHeight <= el.clientHeight);

export function overview(over: Record<string, unknown> = {}) {
  return {
    fullName: 'ada/repo-1', private: false, syncState: 'awaiting-sync', activity: activity(),
    openIssues: { value: 12, coverage: covered }, staleOpenIssues: { value: 3, coverage: covered },
    pullRequestsMerged: { value: 7, coverage: covered },
    firstResponseTime: { seconds: null, sampleSize: null, coverage: missing('children_incomplete') },
    mergeTime: { seconds: 2 * 86400, sampleSize: 7, coverage: covered }, issuesWithoutResponse: { value: 2 },
    eventsCoveredFrom: '2026-11-03T00:00:00Z', windowStart: '2026-10-19T00:00:00Z',
    activeBotContributors: { value: 1, coverage: covered }, contributorsCoverage: covered,
    contributors: [
      { login: 'sam-k', isBot: false, pullRequestsOpened: 6, reviewsSubmitted: 11, commentsCreated: 9 },
      { login: 'alex', isBot: false, pullRequestsOpened: 9, reviewsSubmitted: 6, commentsCreated: 14 },
      { login: 'dependabot[bot]', isBot: true, pullRequestsOpened: 9, reviewsSubmitted: 0, commentsCreated: 0 },
    ],
    timeline: [
      { sourceId: 1, kind: 'pull_request_merged', occurredAt: '2026-11-16T09:14:00Z', title: 'Fix pagination cursor', number: 142, url: 'https://github.com/ada/repo-1/pull/142', actor: { login: 'alex', isBot: false } },
      { sourceId: 2, kind: 'issue_reopened', occurredAt: '2026-11-10T03:40:00Z', title: 'Login loop', number: 89, url: 'https://github.com/ada/repo-1/issues/89', actor: { login: 'sam-k', isBot: false } },
      { sourceId: 3, kind: 'release_published', occurredAt: '2026-10-28T12:00:00Z', title: 'v1.3', number: null, url: 'https://github.com/ada/repo-1/releases/tag/v1.3', actor: null },
    ],
    daily: days(30),
    ...over,
  };
}

const pulls = [
  { id: 'p1', number: 142, title: 'Fix pagination cursor', state: 'open', url: 'https://github.com/ada/repo-1/pull/142', createdAt: '2026-11-15T00:00:00Z', mergedAt: null, reviewState: 'changes_requested', author: { login: 'alex', type: 'User' } },
  { id: 'p2', number: 143, title: 'Add cache layer', state: 'open', url: 'https://github.com/ada/repo-1/pull/143', createdAt: '2026-11-16T00:00:00Z', mergedAt: null, reviewState: null, author: { login: 'priya', type: 'User' } },
];

// Serves the shell's selected list via mockSelected, then answers the workspace queries. Returns a call counter.
async function mockWorkspace(page: Page, data: () => unknown, errors?: unknown[]) {
  await mockSession(page, signedIn);
  await mockSelected(page, [selectedRepo('1')]);
  const calls = { overview: 0 };
  await page.route('**/graphql', async route => {
    const query = String(route.request().postDataJSON().query);
    if (query.startsWith('query RepositoryOverview')) {
      calls.overview++;
      return route.fulfill({ json: errors ? { data: { repositoryOverview: null }, errors } : { data: { repositoryOverview: data() } } });
    }
    if (query.startsWith('query WorkspacePullRequests')) return route.fulfill({ json: { data: { pullRequestEvidence: { nodes: pulls, withheld: 0, hasNextPage: false } } } });
    return route.fallback();
  });
  return calls;
}

test.beforeEach(async ({ page }) => { await page.setViewportSize({ width: 1440, height: 900 }); });

test('shows — with the coverage reason for an uncovered metric, and real figures otherwise', async ({ page }) => {
  await mockWorkspace(page, () => overview());
  await page.goto('/workspace/1');
  const metrics = page.getByRole('region', { name: 'Repository metrics' });
  const first = metrics.getByRole('group', { name: 'Median first response' });
  await expect(first).toContainText('—');
  await expect(first).toContainText('Partial: reviews and comments importing');
  await expect(metrics.getByRole('group', { name: 'Median merge time' })).toContainText('2.0d');
  await expect(metrics.getByRole('group', { name: 'Open issues' })).toContainText('3 stale');
  await expect(page.getByText('Partial coverage.')).toBeVisible();
  // Nothing is clipped below the fixed viewport.
  expect(await fits(page)).toBe(true);
});

test('hides the historical coverage banner once the repository is synced', async ({ page }) => {
  await mockWorkspace(page, () => overview({
    firstResponseTime: { seconds: 120, sampleSize: 1, coverage: covered },
    activity: activity({ issueEvents: { traversal: stream(), historicalGap: true } }),
  }));
  await page.goto('/workspace/1');
  await expect(page.getByRole('button', { name: 'Sync details' })).toContainText('Synced');
  await expect(page.getByText('Partial coverage.')).toHaveCount(0);
});

test('chart reads a day on focus and hatches days with no imported history', async ({ page }) => {
  let covered = true;
  await mockWorkspace(page, () => overview({ daily: days(30, covered) }));
  await page.goto('/workspace/1');
  await expect(page.getByText('Hover or focus the chart to read a day.')).toBeVisible();
  await expect(page.getByTestId('chart-hatch')).toHaveCount(0);
  await page.getByRole('button', { name: 'Nov 17' }).focus();
  await expect(page.locator('[aria-live="polite"]').filter({ hasText: 'Nov 17' })).toContainText(/\d+ opened · \d+ merged/);
  covered = false;
  await page.reload();
  await expect(page.getByTestId('chart-hatch')).toBeVisible();
  await page.getByRole('button', { name: 'Oct 19' }).focus();
  await expect(page.getByText('not imported yet', { exact: true })).toBeVisible();
  await expect(page.getByText('PRs merged (not imported yet)')).toBeVisible();
});

test('pull requests table shows review state, and importing instead of a guess', async ({ page }) => {
  await mockWorkspace(page, () => overview());
  await page.goto('/workspace/1?tab=pulls');
  const table = page.getByRole('table');
  await expect(table.getByRole('columnheader', { name: 'Review' })).toBeVisible();
  await expect(table.getByRole('row', { name: /#142/ })).toContainText('Changes requested');
  await expect(table.getByRole('row', { name: /#143/ })).toContainText('Review history importing');
  await expect(table.getByRole('link', { name: '#142' })).toHaveAttribute('href', 'https://github.com/ada/repo-1/pull/142');
});

test('contributors are alphabetical, captioned, with bots counted separately', async ({ page }) => {
  await mockWorkspace(page, () => overview());
  await page.goto('/workspace/1?tab=contributors&days=7');
  await expect(page.getByRole('heading', { name: 'Participation · last 7 days' })).toBeVisible();
  await expect(page.getByText('Alphabetical. Participation, not a productivity ranking.')).toBeVisible();
  const people = page.getByRole('list', { name: 'Contributors' }).getByRole('listitem');
  await expect(people).toHaveCount(2);
  await expect(people.nth(0)).toContainText('alex');
  await expect(people.nth(0)).toContainText('9 PRs · 6 rev · 14 cmt');
  await expect(people.nth(1)).toContainText('sam-k');
  await expect(page.getByText('Bots counted separately: dependabot[bot] 9 PRs')).toBeVisible();
});

test('activity timeline marks the history gap where event coverage starts', async ({ page }) => {
  await mockWorkspace(page, () => overview());
  await page.goto('/workspace/1?tab=activity');
  const rows = page.getByRole('list', { name: 'Activity' }).getByRole('listitem');
  await expect(rows).toHaveCount(4);
  await expect(rows.nth(2)).toHaveText('History gap · issue events before Nov 3 were never recorded');
  await expect(rows.nth(0).getByRole('link')).toHaveAttribute('href', 'https://github.com/ada/repo-1/pull/142');
});

test('access unverified hides the repository name and offers re-verify', async ({ page }) => {
  await mockWorkspace(page, () => null, [{ message: 'access', extensions: { code: 'ACCESS_UNVERIFIED' } }]);
  await page.goto('/workspace/1');
  await expect(page.getByRole('heading', { name: 'Repository', exact: true })).toBeVisible();
  await expect(page.getByRole('alert').filter({ hasText: 'GitHub access could not be verified' })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Retry', exact: true })).toBeVisible();
  await expect(page.getByRole('main').getByText('repo-1')).toHaveCount(0);
  await expect(page.getByRole('navigation', { name: 'Primary' }).getByRole('link', { name: 'repo-1', exact: true })).toHaveCount(0);
});

test('waits for a rate-limited access check and retries automatically', async ({ page }) => {
  const retryAt = new Date(Date.now() + 3000).toISOString();
  const errors = [{ message: 'access', extensions: { code: 'ACCESS_UNVERIFIED', retryAt } }];
  const calls = await mockWorkspace(page, () => null, errors);
  await page.goto('/workspace/1');
  await expect(page.getByRole('alert').filter({ hasText: 'GitHub limited access checks' })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Retry', exact: true })).toHaveCount(0);
  expect(calls.overview).toBe(1);
  await expect.poll(() => calls.overview, { timeout: 7000 }).toBeGreaterThan(1);
});

test('rate limited and awaiting states show their banners', async ({ page }) => {
  let state = 'rate';
  const calls = await mockWorkspace(page, () => state === 'rate'
    ? overview({ activity: activity({ synchronized: false, issues: stream({ failureCode: 'rate_limited', nextAttemptAt: '2026-11-17T14:32:00Z' }) }) })
    : overview({
      activity: activity({ synchronized: false, issues: null, pullRequests: null, releases: null, reviews: null, comments: null, issueEvents: null }),
      ...Object.fromEntries(['openIssues', 'staleOpenIssues', 'pullRequestsMerged', 'activeBotContributors'].map(k => [k, { value: null, coverage: missing('not_synchronized') }])),
      ...Object.fromEntries(['firstResponseTime', 'mergeTime'].map(k => [k, { seconds: null, sampleSize: null, coverage: missing('not_synchronized') }])),
      contributorsCoverage: missing('not_synchronized'), contributors: [], timeline: [], daily: days(30, false), eventsCoveredFrom: null,
    }));
  await page.goto('/workspace/1');
  await expect(page.getByText(/Rate limited\. Showing the last good data from .+; next retry/)).toBeVisible();
  state = 'awaiting';
  await page.reload();
  const before = calls.overview;
  await expect(page.getByText('First sync has not started. Figures show — until data exists.')).toBeVisible();
  await expect(page.getByRole('region', { name: 'Repository metrics' }).getByText('—', { exact: true })).toHaveCount(4);
  await expect(page.getByRole('region', { name: 'Repository metrics' }).getByText('Awaiting data')).toHaveCount(4);
  // A first sync that has not started is queued work, so the page keeps checking.
  await expect.poll(() => calls.overview, { timeout: 15_000 }).toBeGreaterThan(before + 1);
});

const emptyActivity = { synchronized: false, issues: null, pullRequests: null, releases: null, reviews: null, comments: null, issueEvents: null };
const unimported = { value: null, coverage: missing('not_synchronized') };
const noFigures = {
  openIssues: unimported, staleOpenIssues: unimported, pullRequestsMerged: unimported, activeBotContributors: unimported,
  firstResponseTime: { seconds: null, sampleSize: null, coverage: missing('not_synchronized') },
  mergeTime: { seconds: null, sampleSize: null, coverage: missing('not_synchronized') },
  contributorsCoverage: missing('not_synchronized'), contributors: [], timeline: [], daily: days(30, false), eventsCoveredFrom: null,
};
const firstImport = stream({ phase: 'backfill', lastSuccessAt: null });
const importing = {
  synchronized: false, issues: firstImport, pullRequests: firstImport, releases: firstImport,
  reviews: { ...child, complete: false, pendingChildren: 100, lastSuccessAt: null }, comments: null,
  issueEvents: { traversal: firstImport, historicalGap: false },
};

for (const [name, data, shown] of [
  ['a first import in progress is not reported as not started',
    { ...noFigures, activity: activity(importing) },
    'First import is in progress. Figures show — until it finishes.'],
  ['covered figures beside unimported ones show partial coverage',
    { mergeTime: noFigures.mergeTime, firstResponseTime: { seconds: 120, sampleSize: 1, coverage: covered }, activity: activity({ ...importing, issues: stream() }) },
    'Some activity has not finished its first import'],
  ['an unselected repository says it is not selected',
    { ...noFigures, syncState: 'not-synchronized', activity: activity(emptyActivity) },
    'This repository is not selected for sync. Figures show — until data exists.'],
  ['a rate limit before any finished import does not claim saved data',
    { ...noFigures, activity: activity({ ...importing, issues: stream({ phase: 'backfill', lastSuccessAt: null, failureCode: 'rate_limited' }) }) },
    /Rate limited\. No import has finished yet; next retry/],
  ['a rate limit on review imports shows its retry time',
    { activity: activity({ synchronized: false, reviews: { ...child, complete: false, failureCode: 'rate_limited', nextAttemptAt: '2026-11-17T14:32:00Z' } }) },
    /Rate limited\. Showing the last good data from .+; next retry/],
] as const) {
  test(name, async ({ page }) => {
    await mockWorkspace(page, () => overview(data));
    await page.goto('/workspace/1');
    await expect(page.getByRole('status').filter({ hasText: shown })).toBeVisible();
    await expect(page.getByText('First sync has not started')).toHaveCount(0);
  });
}

test('imported figures are not reported as a first sync that has not started', async ({ page }) => {
  await mockWorkspace(page, () => overview({ firstResponseTime: { seconds: 120, sampleSize: 1, coverage: covered }, activity: activity({ synchronized: false }) }));
  await page.goto('/workspace/1');
  await expect(page.getByRole('region', { name: 'Repository metrics' })).toBeVisible();
  await expect(page.getByText('First sync has not started')).toHaveCount(0);
});

test('polls while syncing and stops once settled', async ({ page }) => {
  let syncing = true;
  const calls = await mockWorkspace(page, () => overview({ activity: activity({ synchronized: !syncing, issues: stream({ jobState: syncing ? 'running' : 'queued', phase: syncing ? 'backfill' : 'current' }) }) }));
  await page.goto('/workspace/1');
  await expect(page.locator('[data-sync-state="partial"]')).toBeVisible();
  await expect.poll(() => calls.overview, { timeout: 15_000 }).toBeGreaterThanOrEqual(3);
  syncing = false;
  await expect(page.locator('[data-sync-state="synced"]')).toBeVisible({ timeout: 15_000 });
  const settled = calls.overview;
  await page.waitForTimeout(6_000);
  expect(calls.overview).toBe(settled);
});

test('polling shows a frozen snapshot during a temporary outage and clears it after recovery', async ({ page }) => {
  await mockWorkspace(page, () => overview());
  let reads = 0;
  await page.route('**/graphql', route => {
    if (!route.request().postDataJSON().query.startsWith('query RepositoryOverview')) return route.fallback();
    reads++;
    if (reads === 2) return route.fulfill({ status: 503 });
    const data = overview(reads === 1 ? {
      activity: activity({ synchronized: false, issues: stream({ jobState: 'running', phase: 'backfill' }) }),
    } : {});
    return route.fulfill({ json: { data: { repositoryOverview: data } } });
  });
  await page.goto('/workspace/1');
  const metrics = page.getByRole('region', { name: 'Repository metrics' });
  await expect(metrics).toBeVisible();
  await expect(page.getByText(/Showing saved data from/)).toBeVisible();
  await expect(page.getByText('The server is temporarily unavailable.')).toBeVisible();
  await expect(metrics).toBeVisible();
  await expect(page.locator('[data-sync-state="synced"]')).toBeVisible({ timeout: 10_000 });
  await expect(page.getByText(/Showing saved data from/)).toHaveCount(0);
  await expect(metrics).toBeVisible();
});

for (const { isPrivate, limited } of [
  { isPrivate: false, limited: true },
  { isPrivate: true, limited: true },
  { isPrivate: true, limited: false },
]) {
  const failure = limited ? 'a rate-limited access check' : 'an outage';
  test(`${isPrivate ? 'private' : 'public'} overview fallback during ${failure}`, async ({ page }) => {
    await mockWorkspace(page, () => overview({ private: isPrivate }));
    await page.goto('/workspace/1');
    const metrics = page.getByRole('region', { name: 'Repository metrics' });
    await expect(metrics).toBeVisible();

    await page.route('**/api/repositories/1/activity/refresh', route => route.fulfill({ status: 202, json: { state: 'accepted' } }));
    await page.route('**/graphql', route => {
      if (!route.request().postDataJSON().query.startsWith('query RepositoryOverview')) return route.fallback();
      if (!limited) return route.fulfill({ status: 503 });
      const retryAt = new Date(Date.now() + 60_000).toISOString();
      return route.fulfill({ json: {
        data: { repositoryOverview: null },
        errors: [{ message: 'access', extensions: { code: 'ACCESS_UNVERIFIED', retryAt } }],
      } });
    });
    await page.getByRole('button', { name: 'Sync details' }).click();
    await page.getByRole('button', { name: 'Refresh activity' }).click();

    const snapshot = page.getByText(/Showing saved data from/);
    if (isPrivate) {
      await expect(page.getByRole('alert')).toContainText(limited ? 'GitHub limited access checks' : 'Repository analytics are unavailable');
      await expect(snapshot).toHaveCount(0);
      await expect(metrics).toHaveCount(0);
    } else {
      await expect(snapshot).toBeVisible();
      await expect(metrics).toBeVisible();
    }
  });
}

test('privatization removes earlier windows and keeps private metrics out of the next window while it loads', async ({ page }) => {
  await mockWorkspace(page, () => overview());
  await page.goto('/workspace/1?days=7');
  const metrics = page.getByRole('region', { name: 'Repository metrics' });
  await expect(metrics).toBeVisible();

  let finishOutage!: () => void;
  const pending = new Promise<void>(resolve => { finishOutage = resolve; });
  await page.route('**/graphql', async route => {
    const { query, variables } = route.request().postDataJSON();
    if (!query.startsWith('query RepositoryOverview')) return route.fallback();
    if (variables.days === 30) return route.fulfill({ json: { data: { repositoryOverview: overview({ private: true, fullName: 'ada/now-private' }) } } });
    await pending;
    return route.fulfill({ status: 503 });
  });
  await page.getByRole('link', { name: '30d', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'now-private' })).toBeVisible();
  await expect(metrics).toBeVisible();

  try {
    await page.getByRole('link', { name: '7d', exact: true }).click();
    await expect(page.getByRole('status').filter({ hasText: 'Loading repository data' })).toBeVisible();
    await expect(metrics).toHaveCount(0);
  } finally {
    finishOutage();
  }
  await expect(page.getByRole('alert')).toContainText('Repository analytics are unavailable');
  await expect(page.getByText(/Showing saved data from/)).toHaveCount(0);
});

test('a private Overview removes its saved sidebar link while the selected list is unavailable', async ({ page }) => {
  await mockWorkspace(page, () => overview());
  await page.goto('/workspace/1');
  await expect(page.getByRole('region', { name: 'Repository metrics' })).toBeVisible();

  let overviewRecovered = false;
  await page.route('**/graphql', route => {
    const query = String(route.request().postDataJSON().query);
    if (query.startsWith('query SelectedRepositories')) return route.fulfill({ status: 503 });
    if (!query.startsWith('query RepositoryOverview')) return route.fallback();
    if (!overviewRecovered) return route.fulfill({ status: 503 });
    return route.fulfill({ json: { data: { repositoryOverview: overview({ private: true }) } } });
  });
  await page.evaluate(() => {
    window.dispatchEvent(new Event('offline'));
    window.dispatchEvent(new Event('online'));
  });

  const savedLink = page.getByRole('navigation', { name: 'Primary' }).getByTitle('ada/repo-1 · Saved data');
  const snapshot = page.getByRole('status').filter({ hasText: 'Showing saved data from' });
  await expect(savedLink).toBeVisible();
  overviewRecovered = true;
  await snapshot.getByRole('button', { name: 'Retry', exact: true }).click();
  await expect(snapshot).toHaveCount(0);
  await expect(page.getByRole('region', { name: 'Repository metrics' })).toBeVisible();
  await expect(savedLink).toHaveCount(0);
});

test('the header pill opens the full sync status with Refresh activity', async ({ page }) => {
  await mockWorkspace(page, () => overview({ activity: activity({ synchronized: false, message: 'Activity import in progress; continuous reconciliation is not yet complete.', issues: stream({ phase: 'backfill' }) }) }));
  await page.goto('/workspace/1');
  const toggle = page.getByRole('button', { name: 'Sync details' });
  await expect(toggle.locator('[data-sync-state]')).toHaveText('Partial coverage');
  await expect(page.getByRole('list', { name: 'Activity status' })).toHaveCount(0);
  await toggle.click();
  const lines = page.getByRole('list', { name: 'Activity status' });
  await expect(lines.getByText('Activity import in progress; continuous reconciliation is not yet complete.')).toBeVisible();
  await expect(lines.getByText(/^Issues: importing \(backfill/)).toBeVisible();
  await expect(page.getByRole('button', { name: 'Refresh activity' })).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(lines).toHaveCount(0);
});

test('awaiting sync shows the metadata refresh lines from the selection list', async ({ page }) => {
  await mockSession(page, signedIn);
  await mockSelected(page, [selectedRepo('1', { metadataStatus: { state: 'queued', lastSuccessAt: null, nextAttemptAt: null, paused: false, failureCode: null, followSuspended: false } })]);
  await page.route('**/graphql', route => String(route.request().postDataJSON().query).startsWith('query RepositoryOverview')
    ? route.fulfill({ json: { data: { repositoryOverview: overview() } } }) : route.fallback());
  await page.goto('/workspace/1');
  await page.getByRole('button', { name: 'Sync details' }).click();
  await expect(page.getByRole('list', { name: 'Metadata status' })).toContainText('Metadata refresh queued.');
});

test('a repository the selection list withholds is unavailable, without its name', async ({ page }) => {
  await mockWorkspace(page, () => overview());
  await page.route('**/graphql', route => String(route.request().postDataJSON().query).startsWith('query RepositoryDetails')
    ? route.fulfill({ json: { data: { a0: { activity: null }, r0: { nodes: [], hasNextPage: false, withheld: 1, retryAt: null } } } }) : route.fallback());
  await page.goto('/workspace/1');
  await expect(page.getByRole('heading', { name: /^(Access unverified )?Repository$/ })).toBeVisible();
  await expect(page.locator('[data-sync-state="access-unverified"]')).toHaveText('Access unverified');
  await expect(page.getByRole('main').getByText('repo-1')).toHaveCount(0);
});

test('a failed overview load offers Retry', async ({ page }) => {
  let fail = true;
  await mockWorkspace(page, () => overview());
  await page.route('**/graphql', route => fail && String(route.request().postDataJSON().query).startsWith('query RepositoryOverview')
    ? route.fulfill({ status: 500, body: '' }) : route.fallback());
  await page.goto('/workspace/1');
  await expect(page.getByRole('alert')).toContainText('Repository analytics are unavailable.', { timeout: 10_000 });
  fail = false;
  await page.getByRole('button', { name: 'Retry', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'repo-1', exact: true })).toBeVisible();
});

test('a paused metadata refresh stays on the workspace and explains itself in Sync details', async ({ page }) => {
  await mockSession(page, signedIn);
  await mockSelected(page, [selectedRepo('1', { metadataStatus: { state: 'paused', lastSuccessAt: null, nextAttemptAt: null, paused: true, failureCode: 'no_credential', followSuspended: false } })]);
  await page.route('**/graphql', route => String(route.request().postDataJSON().query).startsWith('query RepositoryOverview')
    ? route.fulfill({ json: { data: { repositoryOverview: overview() } } }) : route.fallback());
  await page.goto('/workspace/1');
  await expect(page.getByRole('heading', { name: 'repo-1', exact: true })).toBeVisible();
  await expect(page.getByRole('heading', { name: /^(Access unverified )?Repository$/ })).toHaveCount(0);
  const toggle = page.getByRole('button', { name: 'Sync details' });
  await expect(toggle.locator('[data-sync-state]')).toHaveText('Access unverified');
  await toggle.click();
  const lines = page.getByRole('list', { name: 'Metadata status' });
  await expect(lines).toContainText('Metadata refresh paused: no usable GitHub authorization.');
  await expect(lines).toContainText('Last refresh attempt failed (no credential).');
});
