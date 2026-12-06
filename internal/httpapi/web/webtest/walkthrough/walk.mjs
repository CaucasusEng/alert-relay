/**
 * Walkthrough of the primary flow of the admin UI.
 *
 * @file Primary-flow walkthrough of the web UI against the fake admin API (webtest): creates an endpoint, tests it,
 * edits it and takes a screenshot at each step. Needs playwright-core (npm i playwright-core) and a Chromium: set
 * PW_CHROME.
 *
 * Usage:
 *   go run ./internal/httpapi/web/webtest/serve -addr 127.0.0.1:8099   (fresh state)
 *   node walk.mjs http://127.0.0.1:8099 <outDir> desktop|mobile
 *
 * Restart the fake server between the desktop and the mobile run.
 */
import { chromium } from 'playwright-core';
import fs from 'node:fs';
import path from 'node:path';

const base = process.argv[2] || 'http://127.0.0.1:8099';
const out = process.argv[3] || './shots';
const which = process.argv[4] || 'both';
fs.mkdirSync(out, { recursive: true });
const exe =
  process.env.PW_CHROME || path.join(process.env.LOCALAPPDATA, 'ms-playwright/chromium-1255/chrome-win64/chrome.exe');

const problems = [];
/**
 * Prints one progress line.
 *
 * @param {string} m - The line to print.
 * @returns {void} Nothing.
 */
const log = (m) => console.log(m);

/**
 * Walks the whole primary flow in one browser at one viewport and takes screenshots.
 *
 * @async
 * @param {string} label - The name used in screenshot file names, such as desktop.
 * @param {{width: number, height: number}} viewport - The browser window size.
 * @returns {Promise<void>} Resolves when the walk is finished.
 */
async function run(label, viewport) {
  const browser = await chromium.launch({ executablePath: exe, headless: true });
  const ctx = await browser.newContext({
    viewport,
    deviceScaleFactor: 1,
    permissions: ['clipboard-read', 'clipboard-write']
  });
  const page = await ctx.newPage();
  page.on('console', (m) => {
    if (['error', 'warning'].includes(m.type())) {
      problems.push(`[${label}] console.${m.type()}: ${m.text()}`);
    }
  });
  page.on('pageerror', (e) => problems.push(`[${label}] pageerror: ${e.message}`));
  page.on('requestfailed', (r) => problems.push(`[${label}] requestfailed: ${r.url()} ${r.failure()?.errorText}`));
  page.on('response', (r) => {
    if (r.status() >= 400 && !r.url().includes('/__fake')) {
      problems.push(`[${label}] http ${r.status()} ${r.url()}`);
    }
  });
  /**
   * Takes a full-page screenshot and logs its name.
   *
   * @async
   * @param {string} name - The file name part, such as 01-login.
   * @returns {Promise<void>} Resolves when the file is written.
   */
  const shot = async (name) => {
    await page.screenshot({ path: path.join(out, `${label}-${name}.png`), fullPage: true });
    log(`shot ${label}-${name}`);
  };
  /**
   * Reads the trimmed visible text of the first element that matches a selector.
   *
   * @async
   * @param {string} sel - A CSS selector.
   * @returns {Promise<string>} The text.
   */
  const text = async (sel) => (await page.locator(sel).first().innerText()).trim();

  // 1. login
  await page.goto(base + '/endpoints');
  await page.waitForURL(/\/login/);
  await shot('01-login');
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill('wrong');
  await page.getByRole('button', { name: 'Sign in' }).click();
  await page.locator('#login-error').waitFor();
  log('login error text: ' + (await text('#login-error')));
  await shot('02-login-error');
  await page.getByLabel('Password').fill('dev-password');
  await page.getByRole('button', { name: 'Sign in' }).click();
  await page.waitForURL(/\/endpoints$/);

  // 2. empty state
  await page.getByText('You have no endpoints yet').waitFor();
  await shot('03-endpoints-empty');
  const t0 = Date.now();
  await page.getByRole('link', { name: 'New endpoint' }).click();

  // 3. create form
  await page.getByRole('heading', { name: 'New endpoint' }).waitFor();
  await shot('04-new-empty');
  // validation: submit empty
  await page.getByRole('button', { name: 'Create endpoint' }).click();
  await shot('05-new-validation');
  await page.getByLabel('Name', { exact: true }).fill(label === 'mobile' ? 'Mobile alerts' : 'Production alerts');
  await page.getByLabel(/Grafana/).check();
  await page.getByLabel('Bot token').fill('123456789:AAH-fake_bot_token_for_tests_0123456789');
  await page.getByLabel('Chat ID').fill('-1001234567890');
  await shot('06-new-filled');
  await page.getByRole('button', { name: 'Create endpoint' }).click();

  // 4. done page
  await page.getByRole('heading', { name: 'Your endpoint is ready' }).waitFor();
  await shot('07-created');
  const copyBtn = page.getByRole('button', { name: 'Copy' }).first();
  await copyBtn.click();
  await page.waitForTimeout(300);
  log('copy button label after click: ' + (await copyBtn.innerText()));
  const clip = await page.evaluate(() => navigator.clipboard.readText());
  log('clipboard has url: ' + /\/webhook\/telegram\//.test(clip));
  const secretField = await page.getByLabel('Secret').inputValue();
  const guideText = await page.locator('.guide').innerText();
  log(
    'guide contains the real secret: ' +
      guideText.includes(secretField) +
      ' ; leftover <SECRET>: ' +
      guideText.includes('<SECRET>')
  );

  // 5. test message
  await page.getByRole('button', { name: 'Send test message' }).click();
  await page.getByText('Delivered.').waitFor({ timeout: 15000 });
  await shot('08-test-delivered');
  log(`primary flow seconds (automated): ${(Date.now() - t0) / 1000}`);

  // 6. endpoint page
  await page.getByRole('link', { name: "I'm done" }).click();
  await page.getByRole('heading', { name: label === 'mobile' ? 'Mobile alerts' : 'Production alerts' }).waitFor();
  await page.getByText('Working').first().waitFor();
  await shot('09-endpoint');
  await page.locator('#advanced > summary').click();
  await page.locator('#tpl-text').waitFor();
  await page.locator('.bubble').first().waitFor();
  await shot('10-endpoint-advanced');
  // template editing with live preview + error
  const area = page.locator('#tpl-text');
  await area.fill('Hello {{ .Titel }}');
  await page.waitForTimeout(1200);
  await shot('11-template-error');
  await area.fill('Alert: {{ .Title }}');
  await page.waitForTimeout(1200);
  log('preview now: ' + (await text('.bubble')));
  await page.getByRole('button', { name: 'Save message text' }).click();
  await page.waitForTimeout(400);
  // mute
  await page.getByRole('button', { name: 'Mute alerts' }).click();
  await page.locator('.notice', { hasText: 'Alerts are muted' }).waitFor();
  await shot('12-muted');
  await page.getByRole('button', { name: 'Unmute now' }).click();
  // rule dialog
  await page.getByRole('button', { name: 'Add a rule' }).click();
  await page.getByLabel('Rule name').fill('Critical only');
  await page.getByRole('button', { name: 'Add a condition' }).click();
  await page.getByLabel('Label, tag or note name').fill('severity');
  await page.getByLabel('Value', { exact: true }).fill('critical');
  await shot('13-rule-dialog');
  await page.getByRole('button', { name: 'Add rule' }).click();
  await page.getByText('Critical only').first().waitFor();
  await shot('14-rules');

  // 7. deliveries
  await page.getByRole('link', { name: 'Messages', exact: true }).click();
  await page.locator('.dtable').waitFor();
  await shot('15-deliveries');
  await page.locator('.dtable a.title').first().click();
  await page.getByRole('heading', { name: 'Delivered' }).waitFor();
  await shot('16-delivery');

  // 8. whatsapp
  await page.getByRole('link', { name: 'WhatsApp', exact: true }).click();
  await page.getByRole('button', { name: 'Pair phone' }).waitFor();
  await shot('17-wa-needs-pairing');
  await page.getByRole('button', { name: 'Pair phone' }).click();
  await page.locator('img.qr').waitFor({ timeout: 8000 });
  await shot('18-wa-qr');
  await page.request.post(base + '/__fake/wa/scan');
  await page.getByText('Connected', { exact: true }).waitFor({ timeout: 8000 });
  await shot('19-wa-connected');

  // 9. settings + help
  await page.getByRole('link', { name: 'Settings', exact: true }).click();
  await page.getByText('Server status').waitFor();
  await page
    .getByRole('button', { name: 'Check' })
    .first()
    .click()
    .catch(() => {});
  await shot('20-settings');
  await page.getByRole('link', { name: 'Help', exact: true }).click();
  await shot('21-help');
  await page.goto(base + '/endpoints');
  await page.locator('ul.list').waitFor();
  await shot('22-endpoints-list');

  // CSP / inline checks on the final DOM
  const inline = await page.evaluate(() => ({
    scripts: [...document.scripts].filter((s) => !s.src).length,
    styles: document.querySelectorAll('[style]').length
  }));
  log(`inline scripts: ${inline.scripts}, style attrs: ${inline.styles}`);
  await browser.close();
}

if (which !== 'mobile') {
  await run('desktop', { width: 1100, height: 800 });
}
if (which !== 'desktop') {
  await run('mobile', { width: 390, height: 844 });
}
console.log('PROBLEMS:\n' + (problems.length ? problems.join('\n') : 'none'));
