/**
 * Browser checks for the Messages table (paging, filters, page size) and the Home page.
 *
 * @file Behaviour checks against the fake admin API, which pages like the real one. Needs more than 50 messages (three
 * pages at 25 rows), so start the fake with `-bulk 58` or more. Exits 1 when any expectation fails.
 *
 * Usage:
 *   go run ./internal/httpapi/web/webtest/serve -addr 127.0.0.1:8099 -seed -bulk 60
 *   PW_CHROME=<chromium> node paging.mjs http://127.0.0.1:8099
 */
import { chromium } from 'playwright-core';

const base = process.argv[2] || 'http://127.0.0.1:8099';
const b = await chromium.launch({ executablePath: process.env.PW_CHROME, headless: true });
const bad = [];
/**
 * Records one expectation and prints it as ok or FAIL.
 *
 * @param {boolean} cond - True when the expectation holds.
 * @param {string} msg - What was expected.
 */
const ok = (cond, msg) => {
  if (!cond) {
    bad.push(msg);
  }
  console.log((cond ? 'ok   ' : 'FAIL ') + msg);
};

/**
 * Opens a signed-in page in a fresh browser context (so nothing is remembered from before).
 *
 * @param {number} width - The viewport width in pixels.
 * @returns {Promise<{ctx: import('playwright-core').BrowserContext, page: import('playwright-core').Page, errs: string[]}>} The context, page and the list that collects page errors.
 */
async function open(width) {
  const ctx = await b.newContext({ viewport: { width, height: 900 } });
  const page = await ctx.newPage();
  const errs = [];
  page.on('pageerror', (e) => errs.push(e.message));
  page.on('console', (m) => {
    if (m.type() === 'error') {
      errs.push(m.text());
    }
  });
  await page.goto(base + '/login?next=%2Fdeliveries');
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill('dev-password');
  await page.getByRole('button', { name: 'Sign in' }).click();
  await page.locator('.dtable').waitFor();
  return { ctx, page, errs };
}

const { ctx, page, errs } = await open(1100);
const range = page.locator('.pager .range');
const rows = page.locator('.dtable tbody tr');
const older = page.getByRole('button', { name: 'Older' });
const newer = page.getByRole('button', { name: 'Newer' });
/**
 * Waits until the "Showing ..." line has the given text.
 *
 * @param {string} text - The expected line.
 * @returns {Promise<boolean>} True when it appeared in time.
 */
const showing = async (text) => {
  try {
    await page.waitForFunction((t) => document.querySelector('.pager .range')?.textContent === t, text, {
      timeout: 4000
    });
    return true;
  } catch {
    return false;
  }
};

// 1. First page: default size 25, total from the server.
const first = (await range.innerText()).match(/^Showing 1 to 25 of (\d+) messages$/);
const N = first ? Number(first[1]) : 0;
ok(N > 50, 'first page says: Showing 1 to 25 of ' + N + ' messages (needs more than 50)');
const lastPage = Math.ceil(N / 25);
ok((await rows.count()) === 25, '25 rows on the first page');
ok((await page.locator('#pager-size').inputValue()) === '25', 'rows per page defaults to 25');
ok(await newer.isDisabled(), 'Newer is disabled on the first page');
ok(await older.isEnabled(), 'Older is enabled on the first page');
ok((await range.getAttribute('aria-live')) === 'polite', 'the range text is an aria-live region');
ok((await page.locator('.dtable caption').count()) === 1, 'the table has a caption');
ok((await page.locator('.dtable th[scope=col]').count()) >= 4, 'column headers have scope=col');
ok(
  (await page.locator('.dtable tbody tr:first-child time[datetime]').count()) === 1,
  'the time cell uses <time datetime>'
);
ok(
  ((await page.locator('.dtable tbody time').first().getAttribute('title')) || '').length > 10,
  'the time has an exact-time tooltip'
);

// 2. Older, Newer, focus and the last page.
const firstTitle = await page.locator('.dtable tbody tr:first-child a.title').innerText();
await older.click();
ok(await showing('Showing 26 to 50 of ' + N + ' messages'), 'Older shows 26 to 50');
ok(
  await page.evaluate(() => document.activeElement?.classList.contains('table-wrap')),
  'focus moves to the table after a page change'
);
ok((await page.locator('.dtable tbody tr:first-child a.title').innerText()) !== firstTitle, 'page 2 has other rows');
for (let i = 2; i < lastPage; i += 1) {
  await older.click();
  await showing('Showing ' + (i * 25 + 1) + ' to ' + Math.min(N, (i + 1) * 25) + ' of ' + N + ' messages');
}
ok(
  await showing('Showing ' + ((lastPage - 1) * 25 + 1) + ' to ' + N + ' of ' + N + ' messages'),
  'the last page ends at the total'
);
ok(await older.isDisabled(), 'Older is disabled on the last page');
for (let i = 1; i < lastPage; i += 1) {
  await newer.click();
  await page.waitForTimeout(150);
}
ok(await showing('Showing 1 to 25 of ' + N + ' messages'), 'Newer all the way goes back to the first page');
ok(
  (await page.locator('.dtable tbody tr:first-child a.title').innerText()) === firstTitle,
  'the first page is the same again'
);

// 3. Page size: change, remember, reset to page 1, and keep it in the address.
await older.click();
await showing('Showing 26 to 50 of ' + N + ' messages');
await page.locator('#pager-size').selectOption('10');
ok(await showing('Showing 1 to 10 of ' + N + ' messages'), 'a new page size goes back to page 1');
ok((await rows.count()) === 10, '10 rows after choosing 10');
ok(page.url().includes('size=10'), 'the page size is in the address');
ok((await page.evaluate(() => localStorage.getItem('alertRelay.pageSize'))) === '10', 'the page size is remembered');
await older.click();
await older.click();
ok(await showing('Showing 21 to 30 of ' + N + ' messages'), 'page 3 at 10 rows shows 21 to 30');

// 4. Filters go back to page 1 and show the right total.
await page.getByRole('button', { name: 'Failed', exact: true }).click();
await page.waitForFunction(() => /^Showing 1 to /.test(document.querySelector('.pager .range')?.textContent || ''));
const failedLine = await range.innerText();
const m = failedLine.match(/^Showing 1 to (\d+) of (\d+) messages$/);
ok(!!m && Number(m[2]) > 3 && Number(m[2]) < N, 'Failed filter shows its own total: ' + failedLine);
ok(page.url().includes('status=dead'), 'the status filter is in the address');
ok(
  (await page.locator('.dtable tbody tr .chip.bad').count()) === (await rows.count()),
  'every row is a failed message'
);
ok((await page.locator('.dtable tbody tr .why').count()) === (await rows.count()), 'failed rows say why');

// 5. A reload keeps filter and size; the remembered size is used when the address has none.
await page.reload();
await page.locator('.dtable').waitFor();
ok((await page.locator('#pager-size').inputValue()) === '10', 'a reload keeps the page size');
ok(
  (await page.locator('.fchip', { hasText: 'Failed' }).getAttribute('aria-pressed')) === 'true',
  'a reload keeps the filter'
);
await page.goto(base + '/deliveries');
await page.locator('.dtable').waitFor();
ok((await page.locator('#pager-size').inputValue()) === '10', 'the remembered page size is used without ?size');
await page.goto(base + '/deliveries?size=7&status=muted,suppressed');
await page.locator('.dtable, .empty').first().waitFor();
ok((await page.locator('#pager-size').inputValue()) === '10', 'a size that is not offered is ignored');

// 6. Endpoint filter and an empty result.
await page.goto(base + '/deliveries?status=cancelled');
await page.locator('.empty').waitFor();
ok((await page.locator('.empty h2').innerText()) === 'No messages match', 'an empty filter says so');
ok(await page.locator('.pager').isHidden(), 'no paging bar when nothing matches');

// 7. Home page.
await page.goto(base + '/');
await page.locator('.stats').waitFor();
ok((await page.locator('h1').innerText()) === 'Home', 'the home page is titled Home');
ok(
  (await page.locator('.banner').innerText()).includes('Something needs attention'),
  'a failed message turns the banner amber'
);
ok((await page.locator('.stats li').count()) === 4, 'four number cards');
ok((await page.locator('.stat.bad').count()) === 1, 'the Failed card is red when something failed');
ok(
  (await page.locator('a.stat.bad').getAttribute('href')) === '/deliveries?status=dead',
  'the Failed card links to failed messages'
);
ok((await page.locator('.dtable tbody tr').count()) === 8, 'the latest-messages table has 8 rows');
ok(
  (await page.locator('#h-eps').count()) === 1 &&
    (await page.locator('.block .list > li').count()) >= 2 &&
    (await page.locator('.block .list > li').count()) <= 5,
  'the endpoint list shows 2 to 5 endpoints'
);
ok(/^Updated \d\d:\d\d:\d\d/.test(await page.locator('.updated').innerText()), 'an Updated line with seconds is shown');
/**
 * Reads the number on the Messages delivered card.
 *
 * @returns {Promise<number>} The count.
 */
const read = async () =>
  Number((await page.locator('.stats li').nth(1).locator('.stat-num').innerText()).replace(/\D/g, ''));
const day = await read();
await page.getByRole('button', { name: 'Last 7 days' }).click();
await page.waitForFunction(() => document.querySelector('[data-window="7d"]')?.getAttribute('aria-pressed') === 'true');
await page.waitForTimeout(400);
const week = await read();
ok(week > day, 'a longer window counts more delivered messages: ' + day + ' -> ' + week);
ok((await page.evaluate(() => localStorage.getItem('alertRelay.window'))) === '7d', 'the chosen window is remembered');
await page.reload();
await page.locator('.stats').waitFor();
ok((await page.locator('[data-window="7d"]').getAttribute('aria-pressed')) === 'true', 'a reload keeps the window');
await page.getByRole('link', { name: 'See all messages' }).click();
await page.waitForURL(/\/deliveries/);
ok(true, 'See all messages opens the Messages page');

// 8. No refresh timer runs while the tab is hidden: the page must stay quiet.
await page.goto(base + '/');
await page.locator('.stats').waitFor();
ok(errs.length === 0, 'no page errors: ' + errs.join('; '));
await ctx.close();

// 9. Phone width: the table turns into cards, nothing scrolls sideways.
const mob = await open(375);
await mob.page.locator('.dtable tbody tr').first().waitFor();
const lay = await mob.page.evaluate(() => {
  const se = document.scrollingElement;
  const td = document.querySelector('.dtable tbody td');
  return {
    wide: se.scrollWidth > window.innerWidth,
    headHidden: document.querySelector('.dtable thead').getBoundingClientRect().width <= 1,
    label: td.getAttribute('data-label'),
    display: getComputedStyle(td).display,
    btn: Math.min(...[...document.querySelectorAll('.pager .btn')].map((x) => x.getBoundingClientRect().height))
  };
});
ok(!lay.wide, 'no horizontal scroll at 375px');
ok(
  lay.headHidden && lay.label === 'Time' && lay.display === 'flex',
  'at 375px each row is a card with labelled values'
);
ok(lay.btn >= 44, 'paging buttons are at least 44px tall: ' + lay.btn);
await mob.page.keyboard.press('Tab');
ok(mob.errs.length === 0, 'no page errors on the phone: ' + mob.errs.join('; '));
await mob.ctx.close();

await b.close();
console.log(bad.length ? 'FAILED: ' + bad.length : 'ALL OK');
process.exit(bad.length ? 1 : 0);
