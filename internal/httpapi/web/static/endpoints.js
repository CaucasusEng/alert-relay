/**
 * The endpoints page of the admin UI: a list of endpoints with one status badge and one action each, a status strip with the facts that matter today, and a first-run checklist for new users.
 *
 * @file The endpoints list page script.
 */
(function () {
  'use strict';
  const AR = window.AR;
  const h = AR.h;

  /**
   * Reads the WhatsApp link state for the status strip and the row badges. It stays quiet when WhatsApp is switched off or the call fails, because the endpoint list must still load.
   *
   * @async
   * @returns {Promise<{state: string, paired: (boolean|undefined)}|null>} The state and whether a phone is paired, or null when WhatsApp is off or unreadable.
   */
  async function waStatus() {
    if (!AR.whatsappEnabled()) {
      return null;
    }
    try {
      const s = await AR.api('GET', '/whatsapp/status');
      const info = s.info || s;
      return {
        state: s.state || info.state,
        paired: info.paired === undefined ? undefined : info.paired === true || info.paired === 'true'
      };
    } catch (e) {
      return null;
    }
  }
  /**
   * Takes the list out of a list answer, so a missing or empty answer counts as no items.
   *
   * @param {{items?: Array}|null|undefined} r - An API list answer.
   * @returns {Array} The items, or an empty array.
   */
  function items(r) {
    return (r && r.items) || [];
  }

  /**
   * Builds the three short facts at the top of the page: whether WhatsApp is connected, how many messages failed in the last 24 hours (with a link to see why), and when the last alert came in. Each fact uses words and an icon, never colour alone.
   *
   * @param {Endpoint[]} eps - All endpoints, with their 24-hour stats.
   * @param {{state: string}|null} wa - The WhatsApp state, or null when WhatsApp is off.
   * @returns {HTMLElement} The list of facts.
   */
  function statusStrip(eps, wa) {
    const ul = h('ul', { class: 'strip', 'aria-label': 'Status' });
    if (wa) {
      const connected = wa.state === 'connected';
      let waBadge = AR.badge('warn', 'Not connected');
      if (connected) {
        waBadge = AR.badge('ok', 'Connected');
      } else if (wa.state === 'pairing') {
        waBadge = AR.badge('info', 'Waiting for scan');
      }
      const li = h('li', null, h('span', { class: 'muted', text: 'WhatsApp' }), waBadge);
      if (!connected) {
        li.appendChild(h('a', { href: '/whatsapp', text: wa.state === 'pairing' ? 'Finish' : 'Pair phone' }));
      }
      ul.appendChild(li);
    }
    let failed = 0,
      lastAt = '';
    eps.forEach(function (e) {
      const st = e.stats || {};
      failed += st.dead_24h || 0;
      if (st.last_request_at && (!lastAt || Date.parse(st.last_request_at) > Date.parse(lastAt))) {
        lastAt = st.last_request_at;
      }
    });
    ul.appendChild(
      h(
        'li',
        null,
        h('span', { class: 'muted', text: 'Last 24 hours' }),
        failed ? AR.badge('bad', (failed >= 1000 ? '1000+' : failed) + ' failed') : AR.badge('ok', 'Nothing failed'),
        failed ? h('a', { href: '/deliveries?status=dead', text: 'See why' }) : null
      )
    );
    ul.appendChild(
      h(
        'li',
        null,
        h('span', { class: 'muted', text: 'Last alert' }),
        lastAt ? h('strong', { text: AR.ago(lastAt) }) : AR.badge('info', 'None yet')
      )
    );
    return ul;
  }

  /**
   * Builds the first-run checklist: connect a messaging service, create an endpoint, send a test, and paste the address into the sender. Each step ticks itself from real data. It returns nothing once every step is done, so the checklist goes away by itself.
   *
   * @param {Endpoint[]} eps - All endpoints.
   * @param {Connection[]} conns - The saved Telegram bots.
   * @param {Delivery[]} deliveries - Recent deliveries, used to see whether a test or a real alert went through.
   * @param {{state: string}|null} wa - The WhatsApp state, or null when WhatsApp is off.
   * @returns {HTMLElement|null} The checklist, or null when all steps are done.
   */
  function firstRun(eps, conns, deliveries, wa) {
    const haveConn = conns.length > 0 || (wa && wa.state === 'connected');
    const haveEp = eps.length > 0;
    const haveTest = deliveries.length > 0;
    const haveReal = deliveries.some(function (d) {
      return !d.is_test;
    });
    const first = eps[0] ? '/endpoints/' + encodeURIComponent(eps[0].id) : '/endpoints/new';
    const steps = [
      { done: haveConn, text: 'Connect Telegram or WhatsApp', link: ['/settings#bots', 'Connect'] },
      { done: haveEp, text: 'Create an endpoint', link: ['/endpoints/new', haveEp ? 'Add another' : 'Create'] },
      { done: haveTest, text: 'Send a test message', link: haveEp ? [first, 'Send a test'] : null },
      {
        done: haveReal,
        text: 'Paste the address into Grafana or Alertmanager',
        link: haveEp ? [first, 'Show how'] : null
      }
    ];
    if (
      steps.every(function (s) {
        return s.done;
      })
    ) {
      return null;
    }
    const next = steps.filter(function (s) {
      return !s.done;
    })[0];
    const ol = h('ol', { class: 'checklist' });
    steps.forEach(function (s, i) {
      let action = h('span', { class: 'muted small', text: 'After the step above' });
      if (s.done) {
        action = AR.chip('ok', 'Done');
      } else if (s.link) {
        action = h('a', {
          class: 'btn small',
          href: s.link[0],
          text: s.link[1],
          'aria-label': s.link[1] + ': ' + s.text
        });
      }
      ol.appendChild(
        h(
          'li',
          { class: s.done ? 'done' : '' },
          h('span', { class: 'mark', 'aria-hidden': 'true', text: s.done ? '✓' : String(i + 1) }),
          h('span', { class: 'what' }, s.text, s.done ? h('span', { class: 'offscreen', text: ' (done)' }) : null),
          action
        )
      );
    });
    return h(
      'section',
      { class: 'firstrun', 'aria-labelledby': 'h-first' },
      h('h2', { id: 'h-first', text: haveEp ? 'Finish setting up' : 'You have no endpoints yet' }),
      h('p', {
        class: 'muted',
        text: haveEp
          ? 'Next: ' + next.text.charAt(0).toLowerCase() + next.text.slice(1) + '.'
          : 'Four steps, about a minute for the first two. Each one ticks off by itself.'
      }),
      ol
    );
  }

  /**
   * Loads the endpoints, the WhatsApp state, the bots and the recent deliveries together, then draws the status strip, the first-run checklist and the endpoint list. A failed load shows an error box with a retry button.
   *
   * @async
   * @returns {Promise<void>} Resolves once the page is drawn.
   */
  async function load() {
    const root = AR.root();
    try {
      const res = await Promise.all([
        AR.api('GET', '/endpoints'),
        waStatus(),
        AR.api('GET', '/connections').catch(function () {
          return { items: [] };
        }),
        AR.api('GET', '/deliveries?limit=50').catch(function () {
          return { items: [] };
        })
      ]);
      const eps = items(res[0]),
        wa = res[1],
        conns = items(res[2]),
        deliveries = items(res[3]);
      const page = h('div');
      // Older servers send no per-endpoint stats: derive the badge from recent deliveries instead.
      const latest = {};
      if (
        eps.some(function (e) {
          return !e.stats;
        })
      ) {
        deliveries.forEach(function (d) {
          if (d.status === 'pending' || d.status === 'leased' || d.status === 'muted' || d.status === 'suppressed') {
            return;
          }
          const cur = latest[d.endpoint_id];
          if (!cur || Date.parse(d.created_at) > Date.parse(cur.created_at)) {
            latest[d.endpoint_id] = d;
          }
        });
      }
      if (eps.length) {
        page.appendChild(statusStrip(eps, wa));
      }
      const fr = firstRun(eps, conns, deliveries, wa);
      if (fr) {
        page.appendChild(fr);
      }
      const newBtn = document.getElementById('new-endpoint');
      // One main action per screen: while the checklist leads, the header button steps back.
      if (newBtn && !eps.length) {
        newBtn.classList.remove('primary');
      }
      if (!eps.length) {
        AR.show(root, page);
        return;
      }
      const list = h('ul', { class: 'list' });
      eps.forEach(function (e) {
        const st = AR.ui.endpointStatus(e, wa, latest[e.id]);
        const line = AR.ui.statsLine(e);
        list.appendChild(
          h(
            'li',
            null,
            h('a', { class: 'title', href: '/endpoints/' + encodeURIComponent(e.id), text: e.name, title: e.name }),
            h('a', {
              class: 'btn small',
              href: st.action.href,
              text: st.action.text,
              'aria-label': st.action.text + ': ' + e.name
            }),
            h(
              'div',
              { class: 'meta' },
              AR.route(e.source, e.service, st.wire),
              AR.badge(st.kind, st.label),
              st.lastAt ? h('span', { text: 'Last alert ' + AR.ago(st.lastAt) }) : null,
              AR.ui.destLabel(e) ? h('span', { class: 'dest-line', text: 'To ' + AR.ui.destLabel(e) }) : null,
              line ? h('span', { text: line }) : null
            )
          )
        );
      });
      page.appendChild(list);
      AR.show(root, page);
    } catch (err) {
      AR.show(root, AR.errorBox(err, load));
    }
  }
  load();
})();
