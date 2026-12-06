/**
 * Browser checks for the destination list and its buttons.
 *
 * @file Behaviour checks for the people-and-groups list, the Change button and the prefilled new-endpoint form,
 * against the fake admin API. Exits 1 when any expectation fails.
 *
 * Usage:
 *   go run ./internal/httpapi/web/webtest/serve -addr 127.0.0.1:8099 -seed -untrusted-names
 *   PW_CHROME=<chromium> node destinations.mjs http://127.0.0.1:8099
 */
import { chromium } from 'playwright-core';

const base = process.argv[2] || 'http://127.0.0.1:8099';
const b = await chromium.launch({ executablePath: process.env.PW_CHROME, headless: true });
const ctx = await b.newContext({ viewport: { width: 1100, height: 900 } });
const page = await ctx.newPage();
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
const errs = [];
page.on('pageerror', (e) => errs.push(e.message));
page.on('dialog', (d) => {
  errs.push('native dialog ' + d.message());
  d.dismiss();
});

await ctx.request.post(base + '/__fake/wa/unlink');
await page.goto(base + '/login?next=%2Fendpoints');
await page.getByLabel('Username').fill('admin');
await page.getByLabel('Password').fill('dev-password');
await page.getByRole('button', { name: 'Sign in' }).click();
await page.waitForURL(/endpoints$/);
/**
 * Calls the admin API from inside the signed-in page, with the CSRF header.
 *
 * @param {string} method - The HTTP method.
 * @param {string} path - The path after /api/v1.
 * @param {object|undefined} body - A JSON body to send.
 * @returns {Promise<{status: number, body: *}>} The HTTP status and the parsed JSON.
 */
const api = (method, path, body) =>
  page.evaluate(
    async ([m, p, bd]) => {
      const r = await fetch('/api/v1' + p, {
        method: m,
        headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': 'csrf-test-token' },
        body: bd ? JSON.stringify(bd) : undefined
      });
      return { status: r.status, body: await r.json().catch(() => null) };
    },
    [method, path, body]
  );

// 1. Not connected: the panel is replaced by one sentence.
await page.goto(base + '/whatsapp');
await page.getByText('Pair your phone to see your people and groups.').waitFor();
ok((await page.locator('.dest-row').count()) === 0, 'not connected: no rows, pair-your-phone sentence shown');

// 2. Connected: skeleton, then rows, filters with counts, search, copy, send-alerts link.
await api('POST', '/whatsapp/pair', {});
await ctx.request.post(base + '/__fake/wa/scan');
await page.waitForTimeout(500);
await page.goto(base + '/whatsapp');
await page.locator('.dest-row').first().waitFor({ timeout: 15000 });
const total = await page.locator('.dest-row').count();
ok(total >= 8, 'connected: ' + total + ' rows');
ok(
  (await page.locator('.dest-list img, .dest-list script, .dest-list b').count()) === 0 &&
    (await page.locator('.dest-list').innerText()).includes('<img src=x onerror=alert(1)>'),
  'markup in a name is shown as text'
);
ok(await page.getByRole('button', { name: /All \(\d+\)/ }).isVisible(), 'chips show counts');
await page.getByRole('button', { name: /^Groups/ }).click();
const groups = await page.locator('.dest-row').count();
ok(groups > 0 && groups < total, 'Groups filter narrows the list (' + groups + ')');
await page.getByRole('button', { name: /^People/ }).click();
ok((await page.locator('.dest-row').count()) === total - groups, 'People filter is the rest');
await page.getByRole('button', { name: /All \(/ }).click();
await page.getByLabel('Search your people and groups').fill('alice');
ok((await page.locator('.dest-row').count()) === 1, 'search finds one row');
const href = await page.locator('.dest-row a').first().getAttribute('href');
ok(/^\/endpoints\/new\?service=whatsapp&to=4915112345678$/.test(href), 'Send alerts here link: ' + href);
await ctx.grantPermissions(['clipboard-read', 'clipboard-write']).catch(() => {});
const cp = page.getByRole('button', { name: /^Copy id of/ }).first();
await cp.click();
await page.waitForTimeout(200);
ok((await cp.innerText()) === 'Copied', 'Copy id says Copied (now: ' + (await cp.innerText()) + ')');
// The first press may fetch fresh data (the fake lets one through per 10 s); the next one is throttled.
for (let i = 0; i < 2; i++) {
  await page.getByRole('button', { name: 'Refresh' }).click();
  await page.waitForFunction(
    () => !/Refreshing/.test(document.querySelector('.dest-panel .help[aria-live]').textContent)
  );
  if (await page.getByText('Already up to date').count()) {
    break;
  }
}
await page.getByText('Already up to date').waitFor();
ok(await page.getByRole('button', { name: 'Refresh' }).isDisabled(), 'Refresh honours the throttle');
await page.locator('.dest-row a').first().click();
await page.waitForURL(/endpoints\/new\?service=whatsapp/);
await page.getByRole('heading', { name: 'New endpoint' }).waitFor();
ok((await page.locator('input[name=to]').inputValue()) === '4915112345678', 'prefill: to is in the field');
ok(await page.locator('input[name=service][value=whatsapp]').isChecked(), 'prefill: WhatsApp is preselected');
ok(
  await page
    .getByText(/^Sending to Alice Johnson/)
    .first()
    .isVisible(),
  'prefill: friendly name is shown'
);

// 3. Prefill validation.
/**
 * Opens the new-endpoint form with a query string and reads back what was filled in.
 *
 * @async
 * @param {string} qs - The query string, such as ?service=whatsapp&to=123.
 * @returns {Promise<{service: string, to: string, chat: string, conn: string, injected: boolean}>} The selected service, the field values and whether markup was injected into the page.
 */
async function prefilled(qs) {
  await page.goto(base + '/endpoints/new' + qs);
  await page.getByRole('heading', { name: 'New endpoint' }).waitFor();
  await page.waitForTimeout(300);
  return page.evaluate(() => ({
    service: (document.querySelector('input[name=service]:checked') || {}).value || '',
    to: (document.querySelector('input[name=to]') || {}).value || '',
    chat: (document.querySelector('input[name=chat_id]') || {}).value || '',
    conn: (document.querySelector('select[name=connection]') || {}).value || '',
    injected: !!document.querySelector('#main img, #main script')
  }));
}
let p = await prefilled('?service=signal&to=123');
ok(p.service === 'telegram' && !p.to && !p.chat, 'bad service is ignored');
p = await prefilled('?service=whatsapp&to=' + 'x'.repeat(201));
ok(p.service === 'whatsapp' && !p.to, 'to over 200 characters is ignored');
p = await prefilled('?service=whatsapp&to=' + encodeURIComponent('<img src=x onerror=alert(1)>'));
ok(p.to === '<img src=x onerror=alert(1)>' && !p.injected, 'html in to is plain text');
p = await prefilled('?service=whatsapp&to=%20%20%2B49151%20');
ok(p.to === '+49151', 'to is decoded and trimmed');
const conns = (await api('GET', '/connections')).body.items;
p = await prefilled('?service=telegram&to=-1001&connection=' + encodeURIComponent('not-a-connection'));
ok(
  p.service === 'telegram' && p.chat === '-1001' && p.conn === conns[0].id,
  'unknown connection is ignored, chat id kept'
);
p = await prefilled('?service=telegram&to=-1001&connection=' + encodeURIComponent(conns[0].id));
ok(p.conn === conns[0].id, 'own connection is selected');

// 4. Telegram browse dialog from Settings.
await page.goto(base + '/settings');
await page
  .getByRole('button', { name: /See chats this bot can reach/ })
  .first()
  .click();
await page.locator('dialog.picker .dest-row').first().waitFor();
ok((await page.locator('dialog.picker .dest-row').count()) >= 4, 'browse: chats listed with actions');
ok((await page.locator('dialog.picker .pick-row').count()) === 0, 'browse: rows are not pick buttons');
const tgHref = await page.locator('dialog.picker .dest-row a').first().getAttribute('href');
ok(
  tgHref.includes('service=telegram') && tgHref.includes('connection=' + conns[0].id),
  'browse: send link carries the connection'
);
await page.keyboard.press('Escape');

// 5. Endpoint page: Change keeps the other destination fields and shows feedback.
const mk = await api('POST', '/endpoints', {
  name: 'Change test',
  source: 'auto',
  service: 'telegram',
  connection_id: conns[0].id,
  destination: { chat_id: '-4012345678', parse_mode: 'HTML', thread_id: 7 },
  template: '',
  enabled: true,
  auth: { mode: 'bearer' },
  repeat_suppress_seconds: 0
});
const epId = mk.body.endpoint.id;
await page.goto(base + '/endpoints/' + epId);
await page.locator('.dest-now').waitFor();
await page.waitForFunction(
  () => /Platform on-call/.test(document.querySelector('.dest-now .dest-name').textContent),
  null,
  { timeout: 5000 }
);
ok(true, 'friendly name resolved after the page drew: ' + (await page.locator('.dest-now .dest-name').innerText()));
let patch = null;
page.on('request', (r) => {
  if (r.method() === 'PATCH' && r.url().endsWith('/endpoints/' + epId)) {
    patch = r.postDataJSON();
  }
});
await page.getByRole('button', { name: 'Change where messages are sent' }).click();
await page.locator('dialog.picker .pick-row').first().waitFor();
await page.locator('dialog.picker .pick-row', { hasText: 'Status updates' }).click();
await page.locator('.toasts').getByText(/Saved/).waitFor();
ok(
  patch &&
    patch.destination.chat_id === '-1009876543210' &&
    patch.destination.parse_mode === 'HTML' &&
    patch.destination.thread_id === 7 &&
    Object.keys(patch).join() === 'destination',
  'PATCH keeps the other destination fields: ' + JSON.stringify(patch)
);
ok(/Status updates/.test(await page.locator('.dest-now .dest-name').innerText()), 'line shows the new name');
await page.locator('#advanced > summary').click();
await page.waitForFunction(() => document.querySelector('#advanced input[name=chat_id]'));
ok(
  (await page.locator('#advanced input[name=chat_id]').inputValue()) === '-1009876543210',
  'Advanced form stays in sync'
);
// a rejected save is shown inline
await page.route('**/api/v1/endpoints/' + epId, (r) =>
  r.request().method() === 'PATCH'
    ? r.fulfill({
        status: 422,
        contentType: 'application/json',
        body: JSON.stringify({
          error: {
            code: 'validation_failed',
            message: 'bad',
            fields: { 'destination.chat_id': 'is not a chat this bot can use' }
          }
        })
      })
    : r.continue()
);
await page.getByRole('button', { name: 'Change where messages are sent' }).click();
await page.locator('dialog.picker .pick-row').first().waitFor();
await page.locator('dialog.picker .pick-row').first().click();
await page.locator('.dest-now + .notice[role=alert]').waitFor();
ok(
  /not a chat this bot can use/.test(await page.locator('.dest-now + .notice').innerText()),
  'a failed save is shown next to the line'
);
await page.unroute('**/api/v1/endpoints/' + epId);

// 6. A failing lookup is silent: raw value stays, no error box, no toast.
const bc = await api('POST', '/connections', {
  provider: 'telegram',
  name: 'Broken bot',
  secret: '123456789:AAbrokenbrokenbrokenbroken',
  config: {}
});
const mk2 = await api('POST', '/endpoints', {
  name: 'Silent lookup',
  source: 'auto',
  service: 'telegram',
  connection_id: bc.body.connection.id,
  destination: { chat_id: '-777' },
  template: '',
  enabled: true,
  auth: { mode: 'bearer' },
  repeat_suppress_seconds: 0
});
await page.goto(base + '/endpoints/' + mk2.body.endpoint.id);
await page.locator('.dest-now').waitFor();
await page.waitForTimeout(800);
ok((await page.locator('.dest-now .dest-name').innerText()) === '-777', 'failed lookup: raw value stays');
ok(
  (await page.locator('.notice.bad:visible, .toasts > *').count()) === 0,
  'failed lookup: nothing shown to the person'
);

// 7. Untrusted names are text.
ok(errs.length === 0, 'no page errors or native dialogs ' + errs.join('; '));
await b.close();
console.log(bad.length ? 'FAILED: ' + bad.length : 'ALL OK');
process.exit(bad.length ? 1 : 0);
