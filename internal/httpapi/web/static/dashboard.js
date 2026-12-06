/**
 * The Home page: one sentence that says whether everything works, four big numbers for a chosen time window, the
 * newest messages, and a short list of endpoints. A fresh install sees a three-step "Get started" card instead.
 * The page refreshes itself every 30 seconds while the tab is visible.
 *
 * @file Home page (dashboard).
 */
(function () {
  'use strict';
  const AR = window.AR;
  const h = AR.h;
  const ui = AR.ui;

  const WINDOWS = [
    { value: '24h', label: 'Last 24 hours', words: 'the last 24 hours' },
    { value: '7d', label: 'Last 7 days', words: 'the last 7 days' },
    { value: '30d', label: 'Last 30 days', words: 'the last 30 days' }
  ];
  const WINDOW_KEY = 'alertRelay.window';
  const REFRESH_MS = 30000;
  // Messages that wait longer than this make the banner say that sending is slow.
  const SLOW_QUEUE_SECONDS = 300;
  const LATEST_ROWS = 8;
  const ENDPOINT_ROWS = 5;

  /**
   * Finds the window this browser last used, or the default of 24 hours.
   *
   * @returns {string} `24h`, `7d` or `30d`.
   */
  function startWindow() {
    const v = AR.pref(WINDOW_KEY, '24h');
    return WINDOWS.some(function (w) {
      return w.value === v;
    })
      ? v
      : '24h';
  }

  /**
   * Gives the plain-language name of a window for use inside a sentence.
   *
   * @param {string} value - `24h`, `7d` or `30d`.
   * @returns {string} For example `the last 7 days`.
   */
  function windowWords(value) {
    const w = WINDOWS.filter(function (x) {
      return x.value === value;
    })[0];
    return w ? w.words : 'the last 24 hours';
  }

  /**
   * Writes a number with thousands separators for the reader's locale.
   *
   * @param {number|undefined} n - The count.
   * @returns {string} The formatted number, `0` when missing.
   */
  function num(n) {
    return Number(n || 0).toLocaleString();
  }

  /**
   * Loads everything the page shows. A failed server-status call does not stop the page: it comes back as null and the
   * banner says that the check could not be done.
   *
   * @param {string} win - The window, `24h`, `7d` or `30d`.
   * @returns {Promise<{dash: DashboardStats, status: object|null, latest: Delivery[], eps: Endpoint[]}>} The data.
   * @throws {ApiError} When the numbers or the endpoint list cannot be loaded.
   * @async
   */
  async function loadAll(win) {
    const res = await Promise.all([
      AR.api('GET', '/dashboard?window=' + encodeURIComponent(win)),
      AR.api('GET', '/endpoints'),
      AR.api('GET', '/deliveries?limit=' + LATEST_ROWS),
      AR.api('GET', '/system/status').catch(function () {
        return null;
      })
    ]);
    return {
      dash: res[0],
      eps: (res[1] && res[1].items) || [],
      latest: (res[2] && res[2].items) || [],
      status: res[3]
    };
  }

  /**
   * Works out what needs attention, in plain words, each with a place to fix it. Provider and queue problems only
   * count when an endpoint that is turned on really uses them.
   *
   * @param {{dash: DashboardStats, status: object|null, eps: Endpoint[]}} d - The loaded data.
   * @param {string} win - The chosen window.
   * @returns {Array<{text: string, href: string, action: string}>} The problems; empty when all is well.
   */
  function problems(d, win) {
    const out = [];
    const failed = d.dash.messages.failed;
    if (failed > 0) {
      out.push({
        text: AR.plural(failed, 'message') + ' could not be sent in ' + windowWords(win) + '.',
        href: '/deliveries?status=dead',
        action: 'See why'
      });
    }
    const st = d.status;
    if (!st) {
      out.push({ text: 'The server status could not be checked.', href: '/settings#status', action: 'Open settings' });
      return out;
    }
    if (st.database && st.database.ok === false) {
      out.push({ text: 'The database is not answering.', href: '/settings#status', action: 'Open settings' });
    }
    const used = {};
    d.eps.forEach(function (e) {
      if (e.enabled) {
        used[e.service] = true;
      }
    });
    (st.providers || []).forEach(function (p) {
      if (!used[p.name] || p.state === 'ok' || p.state === 'connected') {
        return;
      }
      const name = AR.serviceLabel(p.name) || p.name;
      out.push({
        text: name + ' is not connected.',
        href: p.name === 'whatsapp' ? '/whatsapp' : '/settings#bots',
        action: p.name === 'whatsapp' ? 'Open WhatsApp' : 'Open settings'
      });
    });
    const q = st.queue || {};
    if (q.workers_healthy === false || (q.oldest_pending_age_seconds || 0) > SLOW_QUEUE_SECONDS) {
      out.push({
        text: 'Messages are waiting longer than usual to be sent.',
        href: '/deliveries?status=' + encodeURIComponent('pending,leased'),
        action: 'See waiting messages'
      });
    }
    return out;
  }

  /**
   * Builds the status banner: green when nothing needs attention, amber with the reasons and a button for each when
   * something does.
   *
   * @param {Array<{text: string, href: string, action: string}>} list - The problems found by `problems`.
   * @returns {HTMLElement} The banner.
   */
  function banner(list) {
    if (!list.length) {
      return h(
        'section',
        { class: 'banner ok', 'aria-labelledby': 'h-banner' },
        h('span', { class: 'banner-mark', 'aria-hidden': 'true', text: '✓' }),
        h('h2', { id: 'h-banner', text: 'Everything is working' })
      );
    }
    return h(
      'section',
      { class: 'banner warn', 'aria-labelledby': 'h-banner' },
      h('span', { class: 'banner-mark', 'aria-hidden': 'true', text: '!' }),
      h(
        'div',
        { class: 'banner-body' },
        h('h2', { id: 'h-banner', text: 'Something needs attention' }),
        h(
          'ul',
          { class: 'banner-list' },
          list.map(function (p) {
            return h(
              'li',
              null,
              h('span', { text: p.text }),
              h('a', { class: 'btn small', href: p.href, text: p.action, 'aria-label': p.action + ': ' + p.text })
            );
          })
        )
      )
    );
  }

  /**
   * Builds one big-number card.
   *
   * @param {string} label - What is counted, for example `Failed`.
   * @param {number} n - The count.
   * @param {string} help - One plain sentence about the number.
   * @param {object} [o] - Options.
   * @param {string} [o.href] - Makes the whole card a link to this address.
   * @param {boolean} [o.bad] - Colours the card red (used for a failed count above zero).
   * @returns {HTMLElement} The list item that holds the card.
   */
  function card(label, n, help, o) {
    const opts = o || {};
    const inner = [
      h('span', { class: 'stat-label', text: label }),
      h('strong', { class: 'stat-num', text: num(n) }),
      h('span', { class: 'stat-help', text: help })
    ];
    const cls = 'stat' + (opts.bad ? ' bad' : '');
    if (opts.href) {
      return h('li', null, h('a', { class: cls, href: opts.href }, inner));
    }
    return h('li', null, h('div', { class: cls }, inner));
  }

  /**
   * Builds the four big-number cards for the chosen window.
   *
   * @param {DashboardStats} dash - The numbers from the server.
   * @returns {HTMLElement} The list of cards.
   */
  function cards(dash) {
    const failed = dash.messages.failed;
    return h(
      'ul',
      { class: 'stats', 'aria-label': 'Numbers for ' + windowWords(dash.window) },
      card('Alerts received', dash.alerts.received, 'Alerts that Grafana or Alertmanager sent to you.'),
      card('Messages delivered', dash.messages.delivered, 'Messages that reached Telegram or WhatsApp.'),
      card('Waiting to send', dash.messages.waiting, 'Messages in line to be sent, or being sent right now.'),
      card('Failed', failed, failed > 0 ? 'Could not be sent. Open to see why.' : 'Nothing has failed.', {
        href: '/deliveries?status=dead',
        bad: failed > 0
      })
    );
  }

  /**
   * Builds the Latest messages section: the newest messages in the shared table and a link to all of them.
   *
   * @param {Delivery[]} latest - The newest messages.
   * @param {Endpoint[]} eps - The endpoints, to show their names.
   * @returns {HTMLElement} The section.
   */
  function latestSection(latest, eps) {
    const names = {};
    eps.forEach(function (e) {
      names[e.id] = e.name;
    });
    return h(
      'section',
      { class: 'block', 'aria-labelledby': 'h-latest' },
      h('h2', { id: 'h-latest', text: 'Latest messages' }),
      latest.length
        ? h('div', { class: 'table-wrap' }, ui.messagesTable(latest, { names: names, caption: 'Latest messages' }))
        : h('p', { class: 'muted', text: 'No messages yet. They show up here as soon as an alert arrives.' }),
      h('a', { class: 'more-link', href: '/deliveries', text: 'See all messages' })
    );
  }

  /**
   * Builds the short list of endpoints with a link to the rest.
   *
   * @param {Endpoint[]} eps - All endpoints.
   * @returns {HTMLElement} The section.
   */
  function endpointsSection(eps) {
    const list = h('ul', { class: 'list' });
    eps.slice(0, ENDPOINT_ROWS).forEach(function (e) {
      const dest = ui.destLabel ? ui.destLabel(e) : '';
      list.appendChild(
        h(
          'li',
          null,
          h('a', { class: 'title', href: '/endpoints/' + encodeURIComponent(e.id), text: e.name, title: e.name }),
          e.enabled ? AR.badge('ok', 'On') : AR.badge('', 'Off'),
          h(
            'div',
            { class: 'meta' },
            AR.route(e.source, e.service, e.enabled ? 'ok' : 'idle'),
            dest ? h('span', { class: 'dest-line', text: 'To ' + dest }) : null
          )
        )
      );
    });
    return h(
      'section',
      { class: 'block', 'aria-labelledby': 'h-eps' },
      h('h2', { id: 'h-eps', text: 'Your endpoints' }),
      list,
      h('a', {
        class: 'more-link',
        href: '/endpoints',
        text: eps.length > ENDPOINT_ROWS ? 'See all ' + eps.length + ' endpoints' : 'Manage endpoints'
      })
    );
  }

  /**
   * Builds the card for a fresh install: three steps, each with a button.
   *
   * @returns {HTMLElement} The card.
   */
  function getStarted() {
    const steps = [
      {
        text: 'Connect Telegram or WhatsApp',
        links: [['/settings#bots', 'Connect Telegram']].concat(
          AR.whatsappEnabled() ? [['/whatsapp', 'Connect WhatsApp']] : []
        )
      },
      { text: 'Create an endpoint', links: [['/endpoints/new', 'Create an endpoint']] },
      { text: 'Point Grafana or Alertmanager at it', links: [['/help', 'See how']] }
    ];
    const ol = h('ol', { class: 'checklist' });
    steps.forEach(function (s, i) {
      ol.appendChild(
        h(
          'li',
          null,
          h('span', { class: 'mark', 'aria-hidden': 'true', text: String(i + 1) }),
          h('span', { class: 'what', text: s.text }),
          h(
            'span',
            { class: 'actions' },
            s.links.map(function (l) {
              return h('a', {
                class: 'btn small' + (i === 0 ? ' primary' : ''),
                href: l[0],
                text: l[1],
                'aria-label': l[1] + ': ' + s.text
              });
            })
          )
        )
      );
    });
    return h(
      'section',
      { class: 'firstrun', 'aria-labelledby': 'h-start' },
      h('h2', { id: 'h-start', text: 'Get started' }),
      h('p', { class: 'muted', text: 'Three steps, about a minute for the first two.' }),
      ol
    );
  }

  /**
   * Builds the row of window buttons.
   *
   * @param {string} current - The chosen window.
   * @param {function(string): void} pick - Called with the new window when a button is pressed.
   * @returns {HTMLElement} The button group.
   */
  function windowSwitch(current, pick) {
    const box = h('div', { class: 'filters', role: 'group', 'aria-label': 'Time window' });
    WINDOWS.forEach(function (w) {
      box.appendChild(
        h('button', {
          class: 'fchip',
          type: 'button',
          text: w.label,
          'data-window': w.value,
          'aria-pressed': w.value === current ? 'true' : 'false',
          /**
           * Chooses this window.
           */
          onclick: function () {
            pick(w.value);
          }
        })
      );
    });
    return box;
  }

  /**
   * Builds the page and starts the refresh timer.
   *
   * @returns {void}
   */
  function start() {
    const root = AR.root();
    let win = startWindow();
    let inflight = false;
    let queued = false;
    let timer = 0;
    let lastSig = '';
    let lastAt = 0;
    const bannerBox = h('div', { class: 'banner-box' });
    const cardsBox = h('div');
    const restBox = h('div');
    const updated = h('p', { class: 'muted small updated' });
    const switchBox = h('div', { class: 'switch-row' });
    const shell = h('div', null, bannerBox, switchBox, cardsBox, restBox);

    /**
     * Marks the chosen window button as pressed.
     */
    function paintSwitch() {
      AR.clear(switchBox);
      switchBox.appendChild(windowSwitch(win, pick));
      switchBox.appendChild(updated);
    }

    /**
     * Switches to another window, remembers it and reloads the numbers.
     *
     * @param {string} value - `24h`, `7d` or `30d`.
     */
    function pick(value) {
      if (value === win) {
        return;
      }
      win = value;
      AR.setPref(WINDOW_KEY, value);
      paintSwitch();
      refresh(true);
    }

    /**
     * Draws the loaded data into the page.
     *
     * @param {{dash: DashboardStats, status: object|null, latest: Delivery[], eps: Endpoint[]}} d - The data.
     */
    function draw(d) {
      AR.clear(bannerBox);
      AR.clear(cardsBox);
      AR.clear(restBox);
      const fresh = d.dash.endpoints.total === 0;
      switchBox.hidden = fresh;
      const list = problems(d, win);
      if (!fresh || list.length) {
        bannerBox.appendChild(banner(list));
      }
      if (fresh) {
        restBox.appendChild(getStarted());
        return;
      }
      cardsBox.appendChild(cards(d.dash));
      restBox.appendChild(latestSection(d.latest, d.eps));
      restBox.appendChild(endpointsSection(d.eps));
    }

    /**
     * Loads the data and redraws when it changed (or when no link has the keyboard focus, so the relative times stay
     * fresh). Only one load runs at a time; a request that arrives meanwhile runs right after.
     *
     * @param {boolean} first - True for the first load and for a window change: errors are shown in the page.
     * @returns {Promise<void>} Resolves when the load is finished.
     * @async
     */
    async function refresh(first) {
      if (inflight) {
        queued = true;
        return;
      }
      inflight = true;
      try {
        const d = await loadAll(win);
        const sig = JSON.stringify({
          dash: d.dash.messages,
          req: d.dash.requests,
          a: d.dash.alerts,
          e: d.eps,
          l: d.latest,
          p: d.status && d.status.providers,
          q: d.status && d.status.queue,
          db: d.status && d.status.database,
          w: win
        });
        const focusInside = shell.contains(document.activeElement) && document.activeElement !== document.body;
        if (first || sig !== lastSig || !focusInside) {
          draw(d);
        }
        lastSig = sig;
        lastAt = Date.now();
        updated.textContent =
          'Updated ' + new Date().toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
        if (first) {
          AR.show(root, shell);
        }
      } catch (e) {
        if (first || !lastAt) {
          AR.show(
            root,
            AR.errorBox(e, function () {
              refresh(true);
            })
          );
        } else {
          updated.textContent = 'Could not refresh. Trying again soon.';
        }
      } finally {
        inflight = false;
        if (queued) {
          queued = false;
          refresh(true);
        }
      }
    }

    /**
     * Arms the next automatic refresh, only while the tab is visible.
     */
    function schedule() {
      window.clearTimeout(timer);
      timer = 0;
      if (document.visibilityState === 'visible') {
        timer = window.setTimeout(tick, REFRESH_MS);
      }
    }

    /**
     * Runs one automatic refresh and arms the next.
     *
     * @returns {Promise<void>} Resolves when the refresh is done.
     * @async
     */
    async function tick() {
      timer = 0;
      await refresh(false);
      schedule();
    }

    document.addEventListener('visibilitychange', function () {
      if (document.visibilityState !== 'visible') {
        window.clearTimeout(timer);
        timer = 0;
        return;
      }
      if (Date.now() - lastAt >= REFRESH_MS) {
        refresh(false);
      }
      schedule();
    });
    paintSwitch();
    refresh(true).then(schedule);
  }
  start();
})();
