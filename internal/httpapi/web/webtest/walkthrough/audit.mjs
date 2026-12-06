/**
 * Responsive and accessibility audit of the whole admin UI.
 *
 * @file Opens every page and dialog at 320, 375, 414, 768, 1024 and 1440px (light),
 * plus 375 and 1440px in dark mode. Exits 1 on horizontal overflow, interactive targets under 44px (widths up to
 * 768px), form controls under 16px, text contrast under WCAG AA, a missing document.title, or an unexpected
 * console error.
 *
 * Usage:
 *   go run ./internal/httpapi/web/webtest/serve -addr 127.0.0.1:8099 -seed -bulk 60
 *   PW_CHROME=<chromium> node audit.mjs http://127.0.0.1:8099 [screenshotDir]
 *
 * Needs playwright-core (npm i playwright-core). Environment: WIDTHS=375,768 ONLY=<page> NODARK=1.
 */
import { chromium } from 'playwright-core';
import path from 'node:path';
import fs from 'node:fs';
const base = process.argv[2];
const shots = process.argv[3] || '';
if (shots) {
  fs.mkdirSync(shots, { recursive: true });
}
const WIDTHS = process.env.WIDTHS ? process.env.WIDTHS.split(',').map(Number) : [320, 375, 414, 768, 1024, 1440];
const only = process.env.ONLY ? process.env.ONLY.split(',') : null;
const fails = [];
const stats = {};
const smallSet = new Map();
const b = await chromium.launch({ executablePath: process.env.PW_CHROME, headless: true });

/**
 * Runs inside the page and collects every problem it can see: horizontal overflow, small touch targets, small form fonts and low text contrast.
 *
 * @returns {{overflow: string|null, small: string[], contrast: string[], fonts: string[], title: string, hscroll: string[]}} The problems found, as short strings.
 */
const inPage = () => {
  const out = { overflow: null, small: [], contrast: [], title: document.title, hscroll: [] };
  const se = document.scrollingElement;
  if (se.scrollWidth > window.innerWidth) {
    out.overflow = se.scrollWidth + '>' + window.innerWidth;
    // find offenders
    /**
     * Tells whether an element sits inside a box that scrolls sideways by itself, which is allowed to be wider than the page.
     *
     * @param {Element} node - The element to check.
     * @returns {boolean} True when an ancestor has its own horizontal scroll.
     */
    const insideScroller = (node) => {
      for (let p = node.parentElement; p && p !== document.body; p = p.parentElement) {
        const o = getComputedStyle(p).overflowX;
        if (o === 'auto' || o === 'scroll' || o === 'hidden') {
          return true;
        }
      }
      return false;
    };
    for (const el of document.querySelectorAll('body *')) {
      const r = el.getBoundingClientRect();
      if (r.width > 0 && r.right > window.innerWidth + 1 && !el.closest('dialog:not([open])')) {
        if (!insideScroller(el)) {
          out.hscroll.push(
            el.tagName.toLowerCase() + '.' + (el.className || '').toString().split(' ')[0] + ' ' + Math.round(r.right)
          );
        }
      }
    }
    out.hscroll = out.hscroll.slice(0, 6);
  }
  /**
   * Tells whether an element can be seen and used: it has a size and is not hidden by CSS or a hidden ancestor.
   *
   * @param {Element} el - The element to check.
   * @returns {boolean} True when the element is visible.
   */
  const vis = (el) => {
    const r = el.getBoundingClientRect();
    const cs = getComputedStyle(el);
    return (
      r.width > 0 &&
      r.height > 0 &&
      cs.visibility !== 'hidden' &&
      cs.display !== 'none' &&
      !el.closest('[hidden]') &&
      !el.closest('.offscreen') &&
      !el.closest('dialog:not([open])') &&
      !el.closest('.skip')
    );
  };
  const sel = 'a[href], button, input:not([type=hidden]), select, textarea, summary, [role=button], [tabindex="0"]';
  for (const el of document.querySelectorAll(sel)) {
    if (!vis(el)) {
      continue;
    }
    const t = el.type;
    if (t === 'radio' || t === 'checkbox') {
      // the label is the target
      const lab = el.closest('label');
      if (lab) {
        const r = lab.getBoundingClientRect();
        if (r.height >= 44 || r.width >= 44) {
          continue;
        }
      }
    }
    if (el.tagName === 'A') {
      // inline links inside a sentence are exempt
      const d = getComputedStyle(el).display;
      if (d === 'inline' && el.closest('p, li, dd, label, span, h1, h2, h3, summary, td, .bubble')) {
        continue;
      }
    }
    if (el.tagName === 'PRE' || el.matches('pre[tabindex], .code[tabindex]')) {
      continue;
    }
    const r = el.getBoundingClientRect();
    if (r.height < 43.5 || r.width < 43.5) {
      const name = (el.getAttribute('aria-label') || el.textContent || el.name || el.id || '').trim().slice(0, 30);
      out.small.push(`${el.tagName.toLowerCase()}[${name}] ${Math.round(r.width)}x${Math.round(r.height)}`);
    }
  }
  out.fonts = [];
  for (const el of document.querySelectorAll(
    'input:not([type=hidden]):not([type=radio]):not([type=checkbox]), select, textarea'
  )) {
    if (!vis(el)) {
      continue;
    }
    const size = parseFloat(getComputedStyle(el).fontSize);
    if (size < 16) {
      out.fonts.push((el.name || el.id || el.tagName.toLowerCase()) + ' ' + size + 'px');
    }
  }
  // contrast
  /**
   * Reads a CSS colour string such as rgb(1, 2, 3) or rgba(1, 2, 3, 0.5).
   *
   * @param {string} c - A computed CSS colour.
   * @returns {{r: number, g: number, b: number, a: number}|null} The channels and opacity, or null when the string is not an rgb colour.
   */
  const parse = (c) => {
    const m = c.match(/rgba?\(([^)]+)\)/);
    if (!m) {
      return null;
    }
    const p = m[1]
      .split(/[ ,/]+/)
      .filter(Boolean)
      .map(Number);
    return { r: p[0], g: p[1], b: p[2], a: p.length > 3 ? p[3] : 1 };
  };
  /**
   * Works out the relative luminance of a colour as defined by WCAG.
   *
   * @param {{r: number, g: number, b: number}} c - The colour channels from 0 to 255.
   * @returns {number} A number from 0 (black) to 1 (white).
   */
  const lum = (c) => {
    /**
     * Converts one colour channel to its linear value.
     *
     * @param {number} value - The channel from 0 to 255.
     * @returns {number} The linear value from 0 to 1.
     */
    const f = (value) => {
      const v = value / 255;
      return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4);
    };
    return 0.2126 * f(c.r) + 0.7152 * f(c.g) + 0.0722 * f(c.b);
  };
  /**
   * Blends a translucent colour over an opaque one.
   *
   * @param {{r: number, g: number, b: number, a: number}} top - The colour on top.
   * @param {{r: number, g: number, b: number, a: number}} bot - The colour underneath.
   * @returns {{r: number, g: number, b: number, a: number}} The resulting opaque colour.
   */
  const over = (top, bot) => ({
    r: top.r * top.a + bot.r * (1 - top.a),
    g: top.g * top.a + bot.g * (1 - top.a),
    b: top.b * top.a + bot.b * (1 - top.a),
    a: 1
  });
  /**
   * Finds the colour that is really behind an element by blending its translucent backgrounds with those of its ancestors.
   *
   * @param {Element} el - The element whose backdrop is wanted.
   * @returns {{r: number, g: number, b: number, a: number}} The effective opaque background colour.
   */
  const bgOf = (el) => {
    const chain = [];
    for (let p = el; p; p = p.parentElement) {
      const c = parse(getComputedStyle(p).backgroundColor);
      if (c && c.a > 0) {
        chain.push(c);
        if (c.a >= 1) {
          break;
        }
      }
    }
    let acc = { r: 255, g: 255, b: 255, a: 1 };
    const root = parse(getComputedStyle(document.body).backgroundColor);
    if (root && root.a > 0) {
      acc = root;
    }
    for (let i = chain.length - 1; i >= 0; i--) {
      acc = over(chain[i], acc);
    }
    return acc;
  };
  const seen = new Set();
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  let n;
  while ((n = walker.nextNode())) {
    const txt = n.nodeValue.trim();
    if (!txt) {
      continue;
    }
    const el = n.parentElement;
    if (!el || seen.has(el) || !vis(el)) {
      continue;
    }
    if (el.closest('.toasts')) {
      continue;
    }
    seen.add(el);
    const cs = getComputedStyle(el);
    if (parseFloat(cs.opacity) < 1) {
      continue;
    }
    let fg = parse(cs.color);
    if (!fg) {
      continue;
    }
    const bg = bgOf(el);
    fg = over(fg, bg);
    const l1 = lum(fg),
      l2 = lum(bg);
    const ratio = (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
    const size = parseFloat(cs.fontSize),
      bold = parseInt(cs.fontWeight, 10) >= 700;
    const need = size >= 24 || (size >= 18.66 && bold) ? 3 : 4.5;
    if (ratio < need && !(el.disabled || el.closest('[disabled], [aria-disabled=true]'))) {
      out.contrast.push(
        `${el.tagName.toLowerCase()}.${(el.className || '').toString().split(' ')[0]} "${txt.slice(0, 24)}" ${ratio.toFixed(2)}<${need}`
      );
    }
  }
  out.contrast = out.contrast.slice(0, 8);
  return out;
};

/**
 * Opens a fresh browser context sized like a phone or a desktop.
 *
 * @async
 * @param {number} width - The viewport width in pixels; below 768 it behaves as a touch phone.
 * @param {'light'|'dark'|undefined} scheme - The colour scheme to emulate.
 * @returns {Promise<object>} The Playwright browser context.
 */
async function newCtx(width, scheme) {
  const ctx = await b.newContext({
    viewport: { width, height: width >= 768 ? 900 : 700 },
    colorScheme: scheme || 'light',
    deviceScaleFactor: 1,
    hasTouch: width < 768,
    isMobile: width < 768
  });
  return ctx;
}

/**
 * Turns the findings of one page at one width into failure lines and remembers the totals.
 *
 * @param {string} label - The name of the page or dialog.
 * @param {number} width - The viewport width.
 * @param {'light'|'dark'|undefined} scheme - The colour scheme used.
 * @param {object} r - The result of the in-page audit.
 * @param {string[]} consoleErrs - Unexpected console errors seen on the page.
 */
function record(label, width, scheme, r, consoleErrs) {
  const key = `${label}@${width}${scheme === 'dark' ? 'd' : ''}`;
  const probs = [];
  if (r.overflow) {
    probs.push('overflow ' + r.overflow + ' [' + r.hscroll.join('; ') + ']');
  }
  if (!r.title || !/\S/.test(r.title)) {
    probs.push('missing title');
  }
  if (width <= 768 && r.small.length) {
    probs.push('small targets: ' + r.small.length);
    for (const x of r.small) {
      const k = label.replace(/-.*/, '') + ' ' + x.replace(/ \d+x\d+$/, '');
      smallSet.set(k, x.match(/\d+x\d+$/)[0]);
    }
  }
  if (width <= 768 && r.fonts.length) {
    probs.push('font<16: ' + r.fonts.slice(0, 4).join(', '));
  }
  if (r.contrast.length) {
    probs.push('contrast: ' + r.contrast.join(' | '));
  }
  for (const c of consoleErrs) {
    probs.push('console: ' + c);
  }
  stats[label] = stats[label] || {};
  stats[label][width + (scheme === 'dark' ? 'd' : '')] = {
    overflow: !!r.overflow,
    small: r.small.length,
    contrast: r.contrast.length
  };
  if (probs.length) {
    fails.push(key + ': ' + probs.join(' ;; '));
  }
}

const EXPECTED = [/Failed to load resource.*(401|404|409|422|502)/];
/**
 * Visits every page and dialog once at one width and colour scheme, and records the findings.
 *
 * @async
 * @param {number} width - The viewport width in pixels.
 * @param {'light'|'dark'} scheme - The colour scheme to emulate.
 * @returns {Promise<void>} Resolves when the whole walk is done.
 */
async function run(width, scheme) {
  const ctx = await newCtx(width, scheme);
  const page = await ctx.newPage();
  let errs = [];
  page.on('console', (m) => {
    if (m.type() === 'error' && !EXPECTED.some((re) => re.test(m.text()))) {
      errs.push(m.text());
    }
  });
  page.on('pageerror', (e) => errs.push('pageerror ' + e.message));
  const tag = scheme === 'dark' ? 'd' : '';
  /**
   * Tells whether a page is selected by the ONLY environment variable.
   *
   * @param {string} l - The page label.
   * @returns {boolean} True when no filter is set or the label is listed.
   */
  const want = (l) => !only || only.includes(l);
  /**
   * Audits the page that is open now, records the result and optionally takes a screenshot.
   *
   * @async
   * @param {string} label - The name of the page or dialog.
   * @param {(() => Promise<void>)|undefined} settle - Waits for the page to finish changing before the audit.
   * @returns {Promise<void>} Resolves when the audit is recorded.
   */
  const audit = async (label, settle) => {
    if (!want(label)) {
      return;
    }
    if (settle) {
      await settle();
    }
    await page.waitForTimeout(350);
    const r = await page.evaluate(inPage);
    record(label, width, scheme, r, errs);
    errs = [];
    if (shots && !tag && (width === 375 || width === 768)) {
      // a fixed tab bar would land mid-page in a full-page capture: pin it to the page end instead
      await page.evaluate(() => {
        const n = document.querySelector('nav[aria-label=Main]');
        if (n && getComputedStyle(n).position === 'fixed') {
          document.body.style.position = 'relative';
          n.style.position = 'absolute';
        }
      });
      await page.screenshot({ path: path.join(shots, `${width}-${label}.png`), fullPage: true });
      await page.evaluate(() => {
        const n = document.querySelector('nav[aria-label=Main]');
        if (n) {
          n.style.position = '';
        }
        document.body.style.position = '';
      });
    }
  };
  await ctx.request.post(base + '/__fake/wa/unlink');
  // login page (signed out)
  await page.goto(base + '/login');
  await audit('login');
  await page.getByLabel('Username').fill('admin');
  await page.getByLabel('Password').fill('wrong');
  await page.getByRole('button', { name: 'Sign in' }).click();
  await page.locator('#login-error').waitFor();
  await audit('login-error');
  await page.getByLabel('Password').fill('dev-password');
  await page.getByRole('button', { name: 'Sign in' }).click();
  await page.waitForURL(/\/$/);
  await page.locator('.stats, .firstrun').first().waitFor();
  await page.getByRole('heading', { name: 'Latest messages' }).waitFor();
  await audit('dashboard');
  await page.goto(base + '/endpoints');
  await page.locator('ul.list, .empty, .firstrun').first().waitFor();
  const info = await page.evaluate(async () => {
    const eps = (await (await fetch('/api/v1/endpoints')).json()).items;
    const ds = (await (await fetch('/api/v1/deliveries')).json()).items;
    return {
      ep: eps[0].id,
      ep2: eps[1].id,
      ok: ds.find((d) => d.status === 'delivered'),
      dead: ds.find((d) => d.status === 'dead')
    };
  });
  await audit('endpoints');
  await page.goto(base + '/endpoints/new');
  await page.getByRole('heading', { name: 'New endpoint' }).waitFor();
  await audit('endpoint-new');
  await page.getByRole('button', { name: 'Create endpoint' }).click();
  await audit('endpoint-new-errors');
  // picker
  await page.getByRole('button', { name: 'Choose from my chats' }).click();
  await page.locator('dialog.picker .pick-row').first().waitFor();
  await audit('picker');
  await page.keyboard.press('Escape');
  await page.goto(base + '/endpoints/' + info.ep);
  await page.locator('#advanced').waitFor();
  await page.waitForTimeout(500);
  await audit('endpoint');
  await page.locator('#advanced > summary').click();
  await page.locator('#tpl-text').waitFor();
  await page.waitForTimeout(1200);
  await audit('endpoint-advanced');
  await page.locator('#tpl-text').fill('{{ .Title }}\n{{ range .Alerts }}{{ .Labels.sevrity }}{{ end }} {{ .Titel }}');
  await audit('template-errors', () => page.waitForTimeout(1300));
  await page
    .locator('#tpl-text')
    .fill('{{ .Title }}\n{{ range .Alerts }}{{ .Labels.sevrity }}{{ end }} {{ .More }} {{ .Compact }}');
  await audit('template-warnings', () => page.waitForTimeout(1300));
  await page.getByRole('button', { name: 'Add a rule' }).scrollIntoViewIfNeeded();
  await page.getByRole('button', { name: 'Add a rule' }).click();
  await page.locator('dialog form').waitFor();
  await page.getByRole('button', { name: 'Add a condition' }).click();
  await audit('rule-dialog');
  await page.keyboard.press('Escape');
  await page.getByRole('button', { name: 'Delete this endpoint' }).scrollIntoViewIfNeeded();
  await page.getByRole('button', { name: 'Delete this endpoint' }).click();
  await page.locator('dialog').waitFor();
  await audit('confirm-dialog');
  await page.keyboard.press('Escape');
  await page.goto(base + '/deliveries');
  await page.locator('.dtable, .empty').first().waitFor();
  await audit('deliveries');
  if (await page.getByRole('button', { name: 'Older' }).isEnabled()) {
    await page.getByRole('button', { name: 'Older' }).click();
    await page.waitForTimeout(300);
    await audit('deliveries-page-2');
  }
  await page.goto(base + '/deliveries/' + info.ok.id);
  await page.locator('h1').waitFor();
  await audit('delivery');
  await page.goto(base + '/deliveries/' + info.dead.id);
  await page.locator('h1').waitFor();
  await audit('delivery-failed');
  if (info.ok.request_id) {
    await page.goto(base + '/requests/' + info.ok.request_id);
    await page.locator('h1').waitFor();
    await page
      .locator('details summary')
      .first()
      .click()
      .catch(() => {});
    await audit('request');
  }
  await page.goto(base + '/whatsapp');
  await page.getByRole('button', { name: 'Pair phone' }).waitFor();
  await audit('whatsapp');
  await page.getByRole('button', { name: 'Pair phone' }).click();
  await page.locator('img.qr').waitFor({ timeout: 8000 });
  await audit('whatsapp-qr');
  // paired: the list of people and groups, the Change dialog, the browse dialog, a prefilled form
  await ctx.request.post(base + '/__fake/wa/scan');
  await page.goto(base + '/whatsapp');
  await page.locator('.dest-row').first().waitFor({ timeout: 15000 });
  await audit('whatsapp-people');
  await page.getByRole('button', { name: /^Groups/ }).click();
  await audit('whatsapp-people-groups');
  await page.getByLabel('Search your people and groups').fill('zzz-no-match');
  await audit('whatsapp-people-nomatch');
  const waEp = await page.evaluate(async () => {
    const r = await fetch('/api/v1/endpoints', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': 'csrf-test-token' },
      body: JSON.stringify({
        name: 'WhatsApp on-call',
        source: 'auto',
        service: 'whatsapp',
        destination: { to: '+4915112345678' },
        template: '',
        enabled: true,
        auth: { mode: 'bearer' },
        repeat_suppress_seconds: 0
      })
    });
    return (await r.json()).endpoint.id;
  });
  await page.goto(base + '/endpoints/' + waEp);
  await page.locator('.dest-now').waitFor();
  await page.waitForTimeout(600);
  await audit('endpoint-destination');
  await page.getByRole('button', { name: 'Change where messages are sent' }).click();
  await page.locator('dialog.picker .pick-row').first().waitFor();
  await audit('picker-change');
  await page.keyboard.press('Escape');
  await page.evaluate(
    (id) => fetch('/api/v1/endpoints/' + id, { method: 'DELETE', headers: { 'X-CSRF-Token': 'csrf-test-token' } }),
    waEp
  );
  await page.goto(base + '/endpoints/new?service=whatsapp&to=%2B4915112345678');
  await page.getByRole('heading', { name: 'New endpoint' }).waitFor();
  await audit('endpoint-new-prefilled');
  await page.goto(base + '/settings');
  await page.getByText('Server status').waitFor();
  await page.waitForTimeout(500);
  await audit('settings');
  await page
    .getByRole('button', { name: /See chats this bot can reach/ })
    .first()
    .click();
  await page.locator('dialog.picker .dest-row').first().waitFor();
  await audit('picker-browse');
  await page.keyboard.press('Escape');
  await page.goto(base + '/help');
  await audit('help');
  await page.goto(base + '/endpoints/does-not-exist');
  await page.locator('.notice').waitFor();
  await audit('endpoint-missing');
  await ctx.close();
}

for (const w of WIDTHS) {
  // fresh state per width: the audit changes data (pairing)
  await run(w, 'light');
}
if (!process.env.NODARK) {
  await run(375, 'dark');
  await run(1440, 'dark');
}
await b.close();
console.log('SMALL:\n' + [...smallSet].map(([k, v]) => k + ' ' + v).join('\n'));
console.log(fails.length ? 'FAILURES (' + fails.length + '):\n' + fails.join('\n') : 'ALL CLEAN');
process.exit(fails.length ? 1 : 0);
