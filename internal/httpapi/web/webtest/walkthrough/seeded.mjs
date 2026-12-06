/**
 * Screenshots of the pages that need data.
 *
 * @file Screenshots of the pages that need data (endpoint list, deliveries, delivery detail, settings) against a
 * fake admin API started with -seed.
 *
 * Usage:
 *   go run ./internal/httpapi/web/webtest/serve -addr 127.0.0.1:8099 -seed
 *   PW_CHROME=<chromium> node seeded.mjs http://127.0.0.1:8099 <outDir> desktop|mobile
 */
import { chromium } from 'playwright-core';
import path from 'node:path';
const base = process.argv[2],
  out = process.argv[3];
const exe = process.env.PW_CHROME;
const problems = [];
for (const [label, vp] of [
  ['desktop', { width: 1100, height: 800 }],
  ['mobile', { width: 390, height: 844 }]
].filter((x) => x[0] === process.argv[4])) {
  const b = await chromium.launch({ executablePath: exe, headless: true });
  const page = await (await b.newContext({ viewport: vp })).newPage();
  page.on('console', (m) => {
    if (['error', 'warning'].includes(m.type())) {
      problems.push(`[${label}] ${m.type()}: ${m.text()}`);
    }
  });
  page.on('pageerror', (e) => problems.push(`[${label}] pageerror ${e.message}`));
  /**
   * Takes a full-page screenshot named after the current width class.
   *
   * @param {string} n - The file name part, such as 01-endpoints.
   * @returns {Promise<Buffer>} The PNG bytes.
   */
  const shot = (n) => page.screenshot({ path: path.join(out, `${label}-${n}.png`), fullPage: true });
  await page.goto(base + '/login?next=%2Fendpoints');
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill('dev-password');
  await page.getByRole('button', { name: 'Sign in' }).click();
  await page.locator('ul.list').waitFor();
  await shot('30-endpoints-list');
  await page.getByRole('link', { name: 'Messages', exact: true }).click();
  await page.locator('.dtable').waitFor();
  await shot('31-deliveries-failed');

  await page.locator('.dtable tbody tr', { hasText: 'Failed' }).first().locator('a.title').click();
  await page.getByRole('heading', { name: 'Not delivered' }).waitFor();
  await shot('32-delivery-failed');
  await page.getByRole('button', { name: 'Retry' }).click();
  await page.waitForTimeout(1800);
  await shot('33-delivery-retried');
  await page.goto(base + '/settings');
  await page.getByText('Server status').waitFor();
  await page.waitForTimeout(500);
  await shot('34-settings');
  await b.close();
}
console.log('PROBLEMS:\n' + (problems.join('\n') || 'none'));
