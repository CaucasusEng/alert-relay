/**
 * The core helpers every admin page uses.
 *
 * @file Core helpers shared by every admin page: the DOM builder `AR.h`, the API client `AR.api`, plain-language
 * texts and the small widgets (toasts, copy, confirm). It is a classic script with no modules and no inline code,
 * so it runs under `script-src 'self'`. Data from the server is only ever put into the page with `textContent`.
 */
(function () {
  'use strict';
  const AR = {};
  window.AR = AR;

  /* ---------- DOM builder ---------- */
  const BOOL = { disabled: 1, hidden: 1, checked: 1, selected: 1, readOnly: 1, required: 1, open: 1, multiple: 1 };
  /**
   * Builds a DOM element without ever parsing markup, so server text cannot inject HTML.
   * `attrs` understands `class`, `text` (sets textContent), `for`, `value`, the boolean properties (disabled, hidden, ...),
   * and `onclick`-style functions as event listeners; null, undefined and false values are skipped. Every extra argument
   * after `attrs` is a child (a node, a string, a number, an array of those, or nothing).
   *
   * @param {string} tag - The element name, for example `div`.
   * @param {Attrs|null} [attrs] - The attributes and handlers to set.
   * @returns {HTMLElement} The new element with its children appended.
   * @example
   * AR.h('a', { href: '/endpoints', text: 'Back' })
   */
  AR.h = function (tag, attrs) {
    const el = document.createElement(tag);
    if (attrs) {
      Object.keys(attrs).forEach(function (k) {
        const v = attrs[k];
        if (v === null || v === undefined || v === false) {
          return;
        }
        if (k === 'class') {
          el.className = v;
        } else if (k === 'text') {
          el.textContent = v;
        } else if (k === 'for') {
          el.htmlFor = v;
        } else if (k.slice(0, 2) === 'on' && typeof v === 'function') {
          el.addEventListener(k.slice(2), v);
        } else if (k === 'value') {
          el.value = v;
        } else if (BOOL[k]) {
          el[k] = !!v;
        } else {
          el.setAttribute(k, v === true ? '' : String(v));
        }
      });
    }
    for (let i = 2; i < arguments.length; i++) {
      AR.append(el, arguments[i]);
    }
    return el;
  };
  /**
   * Appends a child to an element. Arrays are appended item by item, nodes as they are, and anything else as a text node.
   *
   * @param {HTMLElement} el - The element to add to.
   * @param {Child} c - The child to add; null, undefined and false are ignored.
   */
  AR.append = function (el, c) {
    if (c === null || c === undefined || c === false) {
      return;
    }
    if (Array.isArray(c)) {
      c.forEach(function (x) {
        AR.append(el, x);
      });
    } else if (c instanceof Node) {
      el.appendChild(c);
    } else {
      el.appendChild(document.createTextNode(String(c)));
    }
  };
  /**
   * Removes every child of an element so it can be filled again.
   *
   * @param {HTMLElement} el - The element to empty.
   * @returns {HTMLElement} The same element, now empty.
   */
  AR.clear = function (el) {
    while (el.firstChild) {
      el.removeChild(el.firstChild);
    }
    return el;
  };
  /**
   * Finds the element each page script draws its content into.
   *
   * @returns {HTMLElement|null} The `#root` element, or null when the page has none.
   */
  AR.root = function () {
    return document.getElementById('root');
  };
  /**
   * Replaces whatever is in the page's root (usually a loading skeleton) with the real content and clears its busy flag.
   *
   * @param {HTMLElement} root - The element to fill.
   * @param {Child} node - The content to put in it.
   */
  AR.show = function (root, node) {
    AR.clear(root);
    root.removeAttribute('aria-busy');
    AR.append(root, node);
  };
  /**
   * Reads the id the server put on the `<main>` element for pages about one thing, such as an endpoint.
   *
   * @returns {string} The id, or an empty string when the page has none.
   */
  AR.mainId = function () {
    return document.getElementById('main').getAttribute('data-id') || '';
  };
  /**
   * Tells whether WhatsApp is turned on in the server configuration, as the page shell reports it.
   *
   * @returns {boolean} True when WhatsApp sending is switched on.
   */
  AR.whatsappEnabled = function () {
    return document.body.getAttribute('data-whatsapp') === '1';
  };

  /* ---------- plain text helpers ---------- */
  /**
   * Strips markup from a stored message so lists show readable text instead of tags.
   *
   * @param {string|null|undefined} s - The stored message text.
   * @returns {string} The text without markup, with runs of whitespace collapsed.
   */
  AR.plain = function (s) {
    const d = new DOMParser().parseFromString(String(s || ''), 'text/html');
    return (d.body.textContent || '').replace(/\s+/g, ' ').trim();
  };
  /**
   * Takes the first line of a stored message, as plain text, for use as a list title.
   *
   * @param {string|null|undefined} s - The stored message text.
   * @returns {string} The first line without markup.
   */
  AR.headline = function (s) {
    return AR.plain(String(s || '').split(/\r?\n/)[0]);
  };

  /* ---------- Telegram MarkdownV2 and WhatsApp text, rendered safely ---------- */
  const BS = String.fromCharCode(92),
    ZW = String.fromCharCode(0x200b);
  const MARK = { '*': 'b', _: 'i', '~': 's' };
  /**
   * Tells whether a single character is a letter or digit in any language, which decides if a `*` or `_` is formatting.
   *
   * @param {string} c - One character, or an empty string.
   * @returns {boolean} True for a letter or digit.
   */
  function alnum(c) {
    return !!c && (c.toLowerCase() !== c.toUpperCase() || (c >= '0' && c <= '9'));
  }
  /**
   * Tells whether a character is white space or missing.
   *
   * @param {string} c - One character, or an empty string.
   * @returns {boolean} True for a space, newline, tab or nothing.
   */
  function blank(c) {
    return c === ' ' || c === '\n' || c === '\t' || c === '';
  }
  /**
   * Removes the backslash escapes of Telegram MarkdownV2 from a piece of text.
   *
   * @param {string} s - The text that may hold escapes.
   * @param {boolean} md2 - True for MarkdownV2; other dialects are returned unchanged.
   * @returns {string} The text with each backslash dropped and its escaped character kept.
   */
  function unesc(s, md2) {
    if (!md2) {
      return s;
    }
    let o = '';
    for (let i = 0; i < s.length; i++) {
      if (s.charAt(i) === BS && i + 1 < s.length) {
        i++;
      }
      o += s.charAt(i);
    }
    return o;
  }
  /**
   * Appends text with `*bold*`, `_italic_`, `~strike~`, `code` and triple-backtick blocks (and, for MarkdownV2, backslash
   * escapes and `[text](url)` links) to `out` as DOM nodes. Nothing is ever parsed as HTML.
   *
   * @param {string} text - The message in Telegram or WhatsApp formatting.
   * @param {boolean} md2 - True to read it as Telegram MarkdownV2.
   * @param {Node} out - The node that receives the result.
   */
  function mdInto(text, md2, out) {
    let buf = '',
      i = 0;
    const n = text.length;
    /**
     * Writes the plain text collected so far into the output as one text node and starts collecting again.
     */
    function flush() {
      if (buf) {
        out.appendChild(document.createTextNode(buf));
        buf = '';
      }
    }
    /**
     * Looks for the next unescaped occurrence of a character.
     *
     * @param {string} ch - The character to look for.
     * @param {number} from - The index to start at.
     * @returns {number} The index of the character, or -1 when there is none.
     */
    function find(ch, from) {
      for (let j = from; j < n; j++) {
        if (md2 && text.charAt(j) === BS) {
          j++;
          continue;
        }
        if (text.charAt(j) === ch) {
          return j;
        }
      }
      return -1;
    }
    while (i < n) {
      const c = text.charAt(i);
      if (c === ZW) {
        i++;
        continue;
      }
      if (md2 && c === BS && i + 1 < n) {
        buf += text.charAt(i + 1);
        i += 2;
        continue;
      }
      const prev = i ? text.charAt(i - 1) : '';
      if (c === '`') {
        const triple = text.substr(i, 3) === '```';
        const e = triple ? text.indexOf('```', i + 3) : find('`', i + 1);
        if (e > i) {
          flush();
          let body = text.slice(i + (triple ? 3 : 1), e);
          if (triple && body.charAt(0) === '\n') {
            body = body.slice(1);
          }
          const el = document.createElement(triple ? 'pre' : 'code');
          el.textContent = unesc(body, md2).split(ZW).join('');
          out.appendChild(el);
          i = e + (triple ? 3 : 1);
          continue;
        }
      } else if (MARK[c]) {
        const uline = md2 && c === '_' && text.charAt(i + 1) === '_';
        const s0 = i + (uline ? 2 : 1);
        let j = s0;
        let close = -1;
        while ((j = find(c, j)) >= 0) {
          const okClose = md2
            ? j > s0 && (!uline || text.charAt(j + 1) === '_')
            : j > s0 && !blank(text.charAt(j - 1)) && !alnum(text.charAt(j + 1));
          if (okClose) {
            close = j;
            break;
          }
          j++;
        }
        const okOpen = md2 ? true : !alnum(prev) && !blank(text.charAt(s0)) && text.charAt(s0) !== c;
        if (okOpen && close > 0) {
          flush();
          const node = document.createElement(uline ? 'u' : MARK[c]);
          mdInto(text.slice(s0, close), md2, node);
          out.appendChild(node);
          i = close + (uline ? 2 : 1);
          continue;
        }
      } else if (md2 && c === '[') {
        const rb = find(']', i + 1);
        if (rb > 0 && text.charAt(rb + 1) === '(') {
          const rp = find(')', rb + 2);
          const url = rp > 0 ? unesc(text.slice(rb + 2, rp), md2) : '';
          if (/^https?:[/][/]/i.test(url)) {
            flush();
            const a = document.createElement('a');
            a.setAttribute('href', url);
            a.setAttribute('rel', 'noopener noreferrer');
            a.setAttribute('target', '_blank');
            mdInto(text.slice(i + 1, rb), md2, a);
            out.appendChild(a);
            i = rp + 1;
            continue;
          }
        }
      }
      buf += c;
      i++;
    }
    flush();
  }
  AR.mdInto = mdInto;
  /**
   * Works out how a stored message is written when the API does not say, so it can be shown the way it was sent.
   *
   * @param {{dialect?: string, message?: string, message_preview?: string, provider?: string}} d - The delivery.
   * @returns {string} `telegram_html`, `telegram_markdownv2`, `whatsapp` or `plain`.
   */
  AR.guessDialect = function (d) {
    if (d.dialect) {
      return d.dialect;
    }
    const msg = String(d.message || d.message_preview || '');
    if (d.provider === 'whatsapp') {
      return 'whatsapp';
    }
    if (d.provider === 'telegram') {
      if (/<\/?(b|i|u|s|a|code|pre|blockquote)[ >]/.test(msg)) {
        return 'telegram_html';
      }
      if (msg.indexOf(BS) >= 0) {
        return 'telegram_markdownv2';
      }
    }
    return 'plain';
  };
  /**
   * Makes the one-line title of a delivery for lists. Skipped deliveries get a plain reason instead of the server's internal text.
   *
   * @param {Delivery} d - The delivery.
   * @param {number} [max] - The most characters to keep before cutting with an ellipsis.
   * @returns {string} The title, or `Message` when nothing readable is left.
   */
  AR.preview = function (d, max) {
    let out;
    const rule = d.rule_name && d.rule_name !== 'default' ? d.rule_name : '';
    if (d.status === 'muted') {
      out = rule ? 'Muted by the rule “' + rule + '”' : 'Muted, so nothing was sent';
    } else if (d.status === 'suppressed') {
      out = 'Skipped: the same alert was just sent';
    } else {
      const line = String(d.message_preview || '').split('\n')[0];
      const dia = AR.guessDialect(d);
      if (dia === 'telegram_markdownv2' || dia === 'whatsapp') {
        const tmp = document.createElement('div');
        mdInto(line, dia === 'telegram_markdownv2', tmp);
        out = (tmp.textContent || '').replace(/\s+/g, ' ').trim();
      } else {
        out = AR.plain(line);
      }
    }
    return (max && out.length > max ? out.slice(0, max - 1) + '…' : out) || 'Message';
  };
  /**
   * Upper-cases the first letter of a word.
   *
   * @param {string|null|undefined} s - The text.
   * @returns {string} The text with a capital first letter.
   */
  AR.cap = function (s) {
    const str = String(s || '');
    return str.charAt(0).toUpperCase() + str.slice(1);
  };
  /**
   * Writes a count with the right noun form, such as `1 minute` or `3 minutes`.
   *
   * @param {number} n - The count.
   * @param {string} one - The noun for exactly one.
   * @param {string} [many] - The noun for other counts; `one` plus `s` when omitted.
   * @returns {string} The count and the noun.
   */
  AR.plural = function (n, one, many) {
    return n + ' ' + (n === 1 ? one : many || one + 's');
  };
  /**
   * Says how long ago a time was, in words (`just now`, `5 minutes ago`), or as a date when it is more than two weeks back.
   *
   * @param {string|null|undefined} iso - An ISO time.
   * @returns {string} The sentence, or an empty string when the time is missing or invalid.
   */
  AR.ago = function (iso) {
    if (!iso) {
      return '';
    }
    const t = Date.parse(iso);
    if (isNaN(t)) {
      return '';
    }
    const s = Math.max(0, Math.round((Date.now() - t) / 1000));
    if (s < 45) {
      return 'just now';
    }
    if (s < 3600) {
      return AR.plural(Math.round(s / 60), 'minute') + ' ago';
    }
    if (s < 86400) {
      return AR.plural(Math.round(s / 3600), 'hour') + ' ago';
    }
    if (s < 86400 * 14) {
      return AR.plural(Math.round(s / 86400), 'day') + ' ago';
    }
    return new Date(t).toLocaleDateString();
  };
  /**
   * Writes a time as a full date and time in the reader's own locale.
   *
   * @param {string|null|undefined} iso - An ISO time.
   * @returns {string} The date and time, or an empty string when it is missing or invalid.
   */
  AR.when = function (iso) {
    const t = Date.parse(iso || '');
    return isNaN(t) ? '' : new Date(t).toLocaleString();
  };

  /**
   * Formats a time for a table cell in the reader's own time zone: `Today 14:32`, `Yesterday 09:05` or `Dec 3, 14:32`
   * (with the year when it is not this year).
   *
   * @param {string|null|undefined} iso - An ISO time.
   * @param {Date} [now] - The current time; only tests pass it.
   * @returns {string} The short text, or an empty string when the time is missing or invalid.
   */
  AR.timeText = function (iso, now) {
    const t = Date.parse(iso || '');
    if (isNaN(t)) {
      return '';
    }
    const d = new Date(t);
    const ref = now || new Date();
    const clock = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    const day = new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
    const today = new Date(ref.getFullYear(), ref.getMonth(), ref.getDate()).getTime();
    const dayMs = 86400000;
    if (day === today) {
      return 'Today ' + clock;
    }
    if (day === today - dayMs) {
      return 'Yesterday ' + clock;
    }
    const opts = { month: 'short', day: 'numeric' };
    if (d.getFullYear() !== ref.getFullYear()) {
      opts.year = 'numeric';
    }
    return d.toLocaleDateString([], opts) + ', ' + clock;
  };
  /**
   * Builds the time cell used by every table: a `<time>` element with the short text, the exact time (with seconds and
   * time zone) as its tooltip, and the relative text (`5 minutes ago`) next to it in a quieter style.
   *
   * @param {string|null|undefined} iso - An ISO time.
   * @returns {HTMLElement} The cell content; an empty span when the time is missing.
   */
  AR.dateTime = function (iso) {
    const text = AR.timeText(iso);
    if (!text) {
      return AR.h('span', { class: 'muted', text: '-' });
    }
    const exact = new Date(Date.parse(iso)).toLocaleString([], {
      year: 'numeric',
      month: 'short',
      day: 'numeric',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      timeZoneName: 'short'
    });
    return AR.h(
      'span',
      { class: 'when' },
      AR.h('time', { datetime: iso, title: exact, text: text }),
      AR.h('span', { class: 'rel', text: AR.ago(iso) })
    );
  };
  /**
   * Reads a small setting that this browser remembers (page size, chosen window). This is the only place that touches
   * browser storage; when storage is blocked the fallback is used.
   *
   * @param {string} key - The setting name, such as `alertRelay.pageSize`.
   * @param {string} fallback - The value to use when nothing is stored.
   * @returns {string} The stored value or the fallback.
   */
  AR.pref = function (key, fallback) {
    try {
      const v = window.localStorage.getItem(key);
      return v === null ? fallback : v;
    } catch (e) {
      return fallback;
    }
  };
  /**
   * Remembers a small setting in this browser. Failures (storage blocked or full) are ignored on purpose: the setting
   * simply is not remembered.
   *
   * @param {string} key - The setting name.
   * @param {string} value - The value to keep.
   */
  AR.setPref = function (key, value) {
    try {
      window.localStorage.setItem(key, value);
    } catch (e) {
      /* not remembered */
    }
  };

  /* ---------- API client ---------- */
  let csrf = '';
  let sessionInfo = null;

  /**
   * The error that `AR.api` throws. It keeps what the server said and can turn it into a sentence for the person.
   *
   * @class
   * @param {number} status - The HTTP status, or 0 when the server could not be reached.
   * @param {string} [code] - The short error code, such as `not_found`.
   * @param {string} [message] - The server's own message, kept for choosing a friendly text.
   * @param {{[key: string]: string}} [fields] - Problems by field name.
   * @param {number} [retryAfter] - Seconds to wait before trying again, when the server said so.
   */
  function ApiError(status, code, message, fields, retryAfter) {
    this.status = status;
    this.code = code || '';
    this.serverMessage = message || '';
    this.fields = fields || {};
    this.retryAfter = retryAfter || 0;
  }
  ApiError.prototype = Object.create(Error.prototype);
  ApiError.prototype.name = 'ApiError';
  /**
   * Says what happened and what to do next in plain words, never a raw code.
   *
   * @returns {string} A sentence that is safe to show.
   */
  ApiError.prototype.friendly = function () {
    const m = (this.serverMessage || '').toLowerCase();
    switch (this.code) {
      case 'network':
        return "We can't reach the server. Check your connection and try again.";
      case 'unauthenticated':
        return 'Your session ended. Sign in again to continue.';
      case 'forbidden_csrf':
        return 'This page was open for too long. Reload it and try again.';
      case 'rate_limited':
        return 'Too many tries. Wait a minute and try again.';
      case 'validation_failed':
        return 'Some answers need fixing. Check the fields marked in red.';
      case 'template_error':
        return 'The message text has a mistake. Fix it and try again.';
      case 'payload_too_large':
        return 'That is too big to save. Make it shorter and try again.';
      case 'not_found':
        return 'That no longer exists. It may have been deleted. Go back and reload the list.';
      case 'unavailable':
        return 'The server or a service it needs is busy. Wait a moment and try again.';
      case 'conflict':
        if (m.indexOf('name') >= 0 || m.indexOf('duplicate') >= 0 || m.indexOf('exists') >= 0) {
          return 'You already have one with that name. Pick a different name.';
        }
        if (m.indexOf('reference') >= 0 || m.indexOf('in use') >= 0 || m.indexOf('used') >= 0) {
          return 'Something still uses this. Remove it from those endpoints first.';
        }
        if (m.indexOf('disabled') >= 0) {
          return 'This destination is turned off on the server.';
        }
        return 'That is not possible right now. Reload the page and try again.';
      case 'bad_request':
        return 'The server did not understand that. Reload the page and try again.';
      default:
        if (this.status >= 500) {
          return 'Something went wrong on the server. Try again; if it keeps happening, check the server logs.';
        }
        return "That didn't work. Try again.";
    }
  };
  AR.ApiError = ApiError;
  /**
   * Gets a sentence for any caught error, even one that is not an `ApiError`.
   *
   * @param {Error|ApiError|null|undefined} e - The caught error.
   * @returns {string} A sentence that is safe to show.
   */
  AR.errText = function (e) {
    return e && e.friendly ? e.friendly() : 'Something went wrong. Reload the page and try again.';
  };

  /**
   * Sends the browser to the sign-in page and brings it back to the current page afterwards.
   */
  function goLogin() {
    const here = location.pathname + location.search;
    location.href = '/login?next=' + encodeURIComponent(here);
  }

  /**
   * Reads the signed-in session, keeps its CSRF token for later writes, and goes to the sign-in page when there is none.
   *
   * @async
   * @returns {Promise<{username: string, csrf_token: string}>} The session information.
   * @throws {ApiError} When the server cannot be reached, the session ended, or the answer is an error.
   */
  async function loadSession() {
    let res;
    try {
      res = await fetch('/api/v1/auth/session', {
        credentials: 'same-origin',
        headers: { Accept: 'application/json' }
      });
    } catch (e) {
      throw new ApiError(0, 'network');
    }
    if (res.status === 401) {
      goLogin();
      throw new ApiError(401, 'unauthenticated');
    }
    if (!res.ok) {
      throw new ApiError(res.status, 'internal');
    }
    sessionInfo = await res.json();
    csrf = sessionInfo.csrf_token || '';
    return sessionInfo;
  }
  /**
   * Returns the signed-in session, reading it from the server only the first time.
   *
   * @async
   * @returns {Promise<{username: string, csrf_token: string}>} The session information.
   * @throws {ApiError} When the session cannot be read.
   */
  AR.session = async function () {
    return sessionInfo || loadSession();
  };

  /**
   * Calls the admin JSON API. It adds the CSRF token to writes, signs the person out when the session ended, and retries
   * once when the token was stale.
   *
   * @async
   * @param {string} method - The HTTP method, such as `GET` or `PATCH`.
   * @param {string} path - The path after `/api/v1`, starting with a slash.
   * @param {*} [body] - Anything that can be turned into JSON; sent as the request body.
   * @param {object} [options] - Switches for special calls.
   * @param {boolean} [options.noCSRF] - True to skip the CSRF token.
   * @param {boolean} [options.noRedirect] - True to stay on the page when the session ended.
   * @param {boolean} [options.retried] - Set by the helper itself on its one retry.
   * @returns {Promise<*>} The parsed JSON answer, or null for an empty answer.
   * @throws {ApiError} When the server cannot be reached or answers with an error.
   */
  AR.api = async function (method, path, body, options) {
    const opts = options || {};
    const headers = { Accept: 'application/json' };
    const mutating = method !== 'GET' && method !== 'HEAD';
    if (mutating && !opts.noCSRF) {
      if (!csrf) {
        await loadSession();
      }
      headers['X-CSRF-Token'] = csrf;
    }
    if (body !== undefined) {
      headers['Content-Type'] = 'application/json';
    }
    let res;
    try {
      res = await fetch('/api/v1' + path, {
        method: method,
        headers: headers,
        credentials: 'same-origin',
        body: body !== undefined ? JSON.stringify(body) : undefined
      });
    } catch (e) {
      throw new ApiError(0, 'network');
    }
    let data = null;
    const ct = res.headers.get('Content-Type') || '';
    if (res.status !== 204 && ct.indexOf('json') >= 0) {
      try {
        data = await res.json();
      } catch (e) {
        data = null;
      }
    }
    if (res.ok) {
      return data;
    }
    const e = (data && data.error) || {};
    const code = e.code || '';
    if (res.status === 401 && !opts.noRedirect) {
      goLogin();
    }
    if (res.status === 403 && code === 'forbidden_csrf' && !opts.retried) {
      csrf = '';
      sessionInfo = null;
      return AR.api(method, path, body, Object.assign({}, opts, { retried: true }));
    }
    throw new ApiError(res.status, code, e.message, e.fields, parseInt(res.headers.get('Retry-After') || '0', 10));
  };

  /* ---------- meta (providers, sources) ---------- */
  let metaPromise = null;
  /**
   * Reads the first of several possible key names from an object, because older servers spelled some keys differently.
   *
   * @param {object|null|undefined} o - The object to read.
   * @param {string[]} names - The key names to try, in order.
   * @returns {*} The first value that is not undefined, or undefined.
   */
  function pick(o, names) {
    for (let i = 0; i < names.length; i++) {
      if (o && o[names[i]] !== undefined) {
        return o[names[i]];
      }
    }
    return undefined;
  }
  AR.SERVICE_LABEL = { telegram: 'Telegram', whatsapp: 'WhatsApp' };
  AR.SOURCES = {
    grafana: { label: 'Grafana', blurb: "Alerts from Grafana's built-in alerting." },
    alertmanager: { label: 'Alertmanager', blurb: 'Alerts from Prometheus Alertmanager.' },
    auto: { label: 'Auto-detect', blurb: 'We work it out when the first alert arrives. Works for both.' }
  };
  /**
   * Gives the name of an alert sender (`grafana`, `alertmanager`, `auto`) as the person should read it.
   *
   * @param {string} s - The sender key.
   * @returns {string} The display name.
   */
  AR.sourceLabel = function (s) {
    return (AR.SOURCES[s] && AR.SOURCES[s].label) || AR.cap(s);
  };
  /**
   * Gives the name of a destination service (`telegram`, `whatsapp`) as the person should read it.
   *
   * @param {string} s - The service key.
   * @returns {string} The display name.
   */
  AR.serviceLabel = function (s) {
    return AR.SERVICE_LABEL[s] || AR.cap(s);
  };
  /**
   * Loads the server's list of destination services and their extra fields once, and shares the answer afterwards.
   *
   * @returns {Promise<{providers: Provider[], raw: object}>} The services in one tidy shape, and the untouched answer.
   * @throws {ApiError} When the meta call fails.
   */
  AR.meta = function () {
    if (!metaPromise) {
      metaPromise = AR.api('GET', '/meta').then(function (m) {
        let raw = pick(m, ['providers', 'Providers']) || [];
        if (!Array.isArray(raw)) {
          raw = Object.keys(raw).map(function (k) {
            return Object.assign({ name: k }, raw[k]);
          });
        }
        const providers = raw.map(function (p) {
          const name = pick(p, ['name', 'Name', 'service']) || '';
          const fields = pick(p, ['fields', 'Fields']) || [];
          return {
            name: name,
            label: pick(p, ['display_name', 'DisplayName', 'label']) || AR.serviceLabel(name),
            needsConnection: !!pick(p, ['needs_connection', 'NeedsConnection']),
            enabled: pick(p, ['enabled', 'Enabled']) !== false,
            fields: fields.map(function (f) {
              return {
                key: pick(f, ['key', 'Key']),
                label: pick(f, ['label', 'Label']),
                type: pick(f, ['type', 'Type']),
                required: !!pick(f, ['required', 'Required']),
                enum: pick(f, ['enum', 'Enum']) || [],
                def: pick(f, ['default', 'Default']),
                help: pick(f, ['help', 'Help'])
              };
            })
          };
        });
        return { providers: providers, raw: m };
      });
    }
    return metaPromise;
  };

  /* ---------- toasts, copy, confirm ---------- */
  /**
   * Shows a short message at the bottom of the screen that goes away by itself (errors stay longer).
   *
   * @param {string} msg - The sentence to show.
   * @param {string} [kind] - Pass `bad` for an error.
   */
  AR.toast = function (msg, kind) {
    const box = document.getElementById('toasts');
    if (!box) {
      return;
    }
    const t = AR.h('div', { class: 'toast' + (kind === 'bad' ? ' bad' : ''), text: msg });
    box.appendChild(t);
    setTimeout(
      function () {
        if (t.parentNode) {
          t.parentNode.removeChild(t);
        }
      },
      kind === 'bad' ? 8000 : 4000
    );
  };

  /**
   * Copies text to the clipboard, falling back to a hidden text field on pages without clipboard access. The button says
   * `Copied` for two seconds; if copying fails a toast tells the person to copy by hand.
   *
   * @async
   * @param {string} text - What to copy.
   * @param {HTMLElement|null} [btn] - The button to show the `Copied` feedback on.
   */
  AR.copy = async function (text, btn) {
    let ok = false;
    try {
      if (navigator.clipboard && window.isSecureContext) {
        await navigator.clipboard.writeText(text);
        ok = true;
      }
    } catch (e) {
      ok = false;
    }
    if (!ok) {
      const ta = AR.h('textarea', { class: 'offscreen', readOnly: true, 'aria-hidden': 'true', tabindex: '-1' });
      ta.value = text;
      document.body.appendChild(ta);
      ta.select();
      try {
        ok = document.execCommand('copy');
      } catch (e) {
        ok = false;
      }
      ta.remove();
    }
    if (!ok) {
      AR.toast("Couldn't copy automatically. Select the text and copy it yourself.", 'bad');
      return;
    }
    if (btn) {
      const old = btn.getAttribute('data-label') || btn.textContent;
      btn.setAttribute('data-label', old);
      btn.textContent = 'Copied';
      clearTimeout(btn._t);
      btn._t = setTimeout(function () {
        btn.textContent = old;
      }, 2000);
    }
  };

  /**
   * Shows a value in a box that wraps long text, with a Copy button that says `Copied` afterwards.
   *
   * @param {string} text - The value to show and copy.
   * @param {string} [label] - What it is, used in the button's accessible name.
   * @returns {HTMLElement} The line.
   */
  AR.copyLine = function (text, label) {
    const btn = AR.h('button', {
      class: 'btn small',
      type: 'button',
      text: 'Copy',
      'aria-label': 'Copy ' + (label || 'this')
    });
    btn.addEventListener('click', function () {
      AR.copy(text, btn);
    });
    return AR.h('span', { class: 'copy-line' }, AR.h('code', { text: text }), btn);
  };
  /**
   * Puts a button into its saving state (disabled, `Saving...`) and gives back the function that ends that state.
   *
   * @param {HTMLElement} btn - The save button.
   * @returns {function(boolean): void} A function to call when the save ends: pass true for `Saved` for a moment, false to restore the button.
   */
  AR.saving = function (btn) {
    const old = btn.getAttribute('data-label') || btn.textContent;
    btn.setAttribute('data-label', old);
    btn.disabled = true;
    btn.textContent = 'Saving...';
    return function (ok) {
      btn.disabled = false;
      btn.textContent = ok ? 'Saved' : old;
      if (ok) {
        setTimeout(function () {
          btn.textContent = old;
        }, 1800);
      }
    };
  };

  /**
   * Asks the person to confirm an action in a dialog that names the thing concerned. Escape counts as Cancel.
   *
   * @param {object} o - What to ask.
   * @param {string} o.title - The question, for example `Delete "Production alerts"?`.
   * @param {string} [o.body] - One sentence explaining the effect.
   * @param {string} [o.ok] - The text of the confirm button; `OK` by default.
   * @param {boolean} [o.danger] - True to style the confirm button as destructive.
   * @returns {Promise<boolean>} True when the person confirmed, false when they cancelled.
   */
  AR.confirm = function (o) {
    return new Promise(function (resolve) {
      const dlg = AR.h('dialog', { 'aria-labelledby': 'dlg-title' });
      /**
       * Closes the confirm dialog and settles the promise.
       *
       * @param {boolean} v - True for confirm, false for cancel.
       */
      function done(v) {
        dlg.close();
        dlg.remove();
        resolve(v);
      }
      const okBtn = AR.h('button', {
        class: 'btn ' + (o.danger ? 'danger' : 'primary'),
        type: 'button',
        text: o.ok || 'OK',
        /**
         * Confirms the dialog.
         */
        onclick: function () {
          done(true);
        }
      });
      dlg.appendChild(AR.h('h2', { id: 'dlg-title', text: o.title }));
      if (o.body) {
        dlg.appendChild(AR.h('p', { text: o.body }));
      }
      dlg.appendChild(
        AR.h(
          'div',
          { class: 'row end' },
          AR.h('button', {
            class: 'btn',
            type: 'button',
            text: 'Cancel',
            /**
             * Cancels the dialog.
             */
            onclick: function () {
              done(false);
            }
          }),
          okBtn
        )
      );
      dlg.addEventListener('cancel', function (ev) {
        ev.preventDefault();
        done(false);
      });
      document.body.appendChild(dlg);
      if (typeof dlg.showModal === 'function') {
        dlg.showModal();
        okBtn.focus();
      } else {
        dlg.remove();
        resolve(window.confirm(o.title));
      }
    });
  };

  /* ---------- badges, route ---------- */
  /**
   * Makes a status badge: a small label whose icon and colour come from its kind, so state is never shown by colour alone.
   *
   * @param {string} kind - `ok`, `warn`, `bad`, `info` or empty.
   * @param {string} text - The words to show.
   * @returns {HTMLElement} The badge.
   */
  AR.badge = function (kind, text) {
    return AR.h('span', { class: 'badge ' + (kind || ''), text: text });
  };
  /**
   * Makes a small pill of text, coloured by its kind.
   *
   * @param {string} kind - `ok`, `warn`, `bad`, `info` or empty.
   * @param {string} text - The words to show.
   * @returns {HTMLElement} The chip.
   */
  AR.chip = function (kind, text) {
    return AR.h('span', { class: 'chip ' + (kind || ''), text: text });
  };
  /**
   * Draws the small picture of where alerts come from and go to, with a line between the two that shows the state.
   *
   * @param {string} source - The sender key.
   * @param {string} service - The destination service key.
   * @param {string} [state] - `ok`, `warn`, `bad` or `idle`; `ok` by default.
   * @param {boolean} [big] - True for the larger version.
   * @returns {HTMLElement} The picture, with an accessible name such as `Grafana to Telegram`.
   */
  AR.route = function (source, service, state, big) {
    return AR.h(
      'span',
      {
        class: 'route' + (big ? ' big' : ''),
        role: 'img',
        'aria-label': AR.sourceLabel(source) + ' to ' + AR.serviceLabel(service)
      },
      AR.h('span', { class: 'node', 'aria-hidden': 'true', text: AR.sourceLabel(source) }),
      AR.h('span', { class: 'wire', 'data-state': state || 'ok', 'aria-hidden': 'true' }),
      AR.h('span', { class: 'node', 'aria-hidden': 'true', text: AR.serviceLabel(service) })
    );
  };
  /**
   * Builds the box shown when a page cannot load, with a friendly sentence and an optional Try again button.
   *
   * @param {Error|ApiError|null|undefined} err - What went wrong.
   * @param {function(): void} [retry] - What the Try again button does; no button when omitted.
   * @returns {HTMLElement} The notice.
   */
  AR.errorBox = function (err, retry) {
    const msg = err && err.friendly ? err.friendly() : 'Something went wrong. Reload the page and try again.';
    return AR.h(
      'div',
      { class: 'notice bad', role: 'alert' },
      AR.h('p', { text: msg }),
      retry ? AR.h('button', { class: 'btn small', type: 'button', text: 'Try again', onclick: retry }) : null
    );
  };

  /* ---------- deliveries in plain language ---------- */
  const CHIPS = {
    pending: ['info', 'Sending'],
    leased: ['info', 'Sending'],
    delivered: ['ok', 'Delivered'],
    dead: ['bad', 'Failed'],
    muted: ['', 'Skipped (muted)'],
    suppressed: ['', 'Skipped (repeat)'],
    cancelled: ['', 'Cancelled']
  };
  /**
   * Tells whether a message is only queued because its service (WhatsApp) is not connected. Such a message is not being sent,
   * so it must not say `Sending`.
   *
   * @param {Delivery|null|undefined} d - The delivery.
   * @returns {boolean} True when it is waiting for the service to connect.
   */
  AR.waitingForProvider = function (d) {
    if (!d || (d.status !== 'pending' && d.status !== 'leased')) {
      return false;
    }
    const text = [d.last_error, d.last_error_kind].join(' ').toLowerCase();
    return (
      d.last_error_kind === 'not_connected' || text.indexOf('not connected') >= 0 || text.indexOf('not_connected') >= 0
    );
  };
  /**
   * Makes the chip that names a delivery status in plain words. Pass the delivery to get `Waiting for WhatsApp` where that applies.
   *
   * @param {string} status - The delivery status.
   * @param {Delivery} [d] - The delivery, to detect a wait for the service.
   * @returns {HTMLElement} The chip.
   */
  AR.statusChip = function (status, d) {
    if (d && AR.waitingForProvider(d)) {
      return AR.chip('warn', 'Waiting for ' + (AR.serviceLabel(d.provider || '') || 'the destination'));
    }
    const c = CHIPS[status] || ['', AR.cap(status)];
    return AR.chip(c[0], c[1]);
  };
  /**
   * Shows tags as small `name=value` chips.
   *
   * @param {{[key: string]: string}|null|undefined} tags - Tag name to value.
   * @returns {HTMLElement|null} The chips, or null when there are no tags.
   */
  AR.tagChips = function (tags) {
    const names = Object.keys(tags || {}).sort();
    if (!names.length) {
      return null;
    }
    const box = AR.h('span', { class: 'tag-chips' });
    names.forEach(function (n) {
      box.appendChild(AR.h('span', { class: 'chip tag', title: 'Tag ' + n, text: n + '=' + tags[n] }));
    });
    return box;
  };
  /**
   * Explains in one sentence why a delivery failed or is waiting, and what to do about it, by reading the error texts it carries.
   *
   * @param {Delivery|null|undefined} d - The delivery, ideally with its attempt log.
   * @returns {string} The sentence, or an empty string when nothing is wrong.
   */
  AR.whyFailed = function (d) {
    if (!d) {
      return '';
    }
    const log = d.attempts_log || [];
    const last = log.length ? log[log.length - 1] : {};
    const text = [d.last_error, last.error, last.provider_code, d.dead_reason].join(' ').toLowerCase();
    const svc = AR.serviceLabel(d.provider || '');
    if (d.status === 'pending' || d.status === 'leased') {
      if (d.last_error || d.last_error_kind) {
        if (
          text.indexOf('not connected') >= 0 ||
          text.indexOf('not_connected') >= 0 ||
          d.last_error_kind === 'not_connected'
        ) {
          return "WhatsApp isn't connected, so this message is waiting. Open the WhatsApp page and pair your phone.";
        }
        return 'The last try did not work. Alert Relay will try again by itself.';
      }
      return '';
    }
    if (d.status !== 'dead' && !d.last_error) {
      return '';
    }
    if (text.indexOf('not connected') >= 0 || text.indexOf('not_connected') >= 0) {
      return "WhatsApp isn't connected. Open the WhatsApp page, pair your phone, then press Retry.";
    }
    if (/(^|[^0-9])401|unauthorized|token/.test(text) && (d.provider === 'telegram' || text.indexOf('telegram') >= 0)) {
      return 'Telegram did not accept the bot token. Replace the token in Settings, then press Retry.';
    }
    if (/chat not found|chat_id|chat id|telegram_400|bad request/.test(text)) {
      return "Telegram can't find that chat. Check the chat ID on the endpoint, then press Retry.";
    }
    if (/403|forbidden|blocked|kicked|not a member|not enough rights|can't write|cannot write/.test(text)) {
      return "The bot isn't allowed to post in that chat. Add it to the chat and let it write messages, then press Retry.";
    }
    if (/429|too many|rate/.test(text)) {
      return svc + ' asked us to slow down. Press Retry in a few minutes.';
    }
    if (/invalid|jid|phone|recipient|destination|config/.test(text)) {
      return 'The destination looks wrong. Check the phone number or chat ID on the endpoint, then press Retry.';
    }
    if (d.dead_reason === 'expired') {
      return 'The message waited too long to be sent and was dropped. Press Retry to send it now.';
    }
    if (d.dead_reason === 'exhausted') {
      return (
        'Alert Relay tried several times and ' +
        (svc || 'the destination') +
        ' kept failing. Check the destination, then press Retry.'
      );
    }
    return (svc || 'The destination') + ' refused the message. Check the destination settings, then press Retry.';
  };
  /**
   * Names the endpoint a delivery belongs to for display.
   *
   * @param {Delivery} d - The delivery.
   * @param {{[key: string]: string}|null} [names] - Endpoint names by endpoint id.
   * @returns {string} The endpoint name, or `Endpoint` when it is unknown.
   */
  AR.deliveryTarget = function (d, names) {
    return (names && names[d.endpoint_id]) || 'Endpoint';
  };

  /* ---------- sign out ---------- */
  /**
   * Ends the session on the server (ignoring a failure, since the cookie may already be gone) and goes to the sign-in page.
   *
   * @async
   */
  AR.signOut = async function () {
    try {
      await AR.api('POST', '/auth/logout', undefined, { noRedirect: true });
    } catch (e) {
      /* the cookie may already be gone */
    }
    location.href = '/login';
  };
})();
