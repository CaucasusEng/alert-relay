/**
 * Alert Relay admin: the page of one delivery. It shows the message that was sent (or why none was), what happened to
 * it, every try, and the actions Retry and Cancel sending where they make sense.
 *
 * @file One delivery.
 */
(function () {
  'use strict';
  const AR = window.AR;
  const h = AR.h;
  const ui = AR.ui;
  const id = AR.mainId();
  const base = '/deliveries/' + encodeURIComponent(id);

  const OUTCOME = {
    ok: 'Delivered',
    retry: 'Failed, will try again',
    permanent: 'Failed',
    deferred: 'Waiting (destination not ready)',
    rate_limited: 'Slowed down by the destination',
    exhausted: 'Failed, gave up',
    expired: 'Dropped, too old'
  };

  /**
   * Fetches the delivery named in the address and the name of its endpoint, then draws the page, or an error box with a
   * retry button. A deleted endpoint is not an error: the page just calls it "Endpoint".
   *
   * @returns {Promise<void>} Resolves once the page is drawn.
   * @async
   */
  async function load() {
    const root = AR.root();
    try {
      const r = await AR.api('GET', base);
      const d = r.delivery || r;
      let epName = 'Endpoint';
      try {
        const e = await AR.api('GET', '/endpoints/' + encodeURIComponent(d.endpoint_id));
        epName = (e.endpoint || e).name;
      } catch (x) {
        /* endpoint may be deleted */
      }
      render(root, d, epName);
    } catch (e) {
      AR.show(root, AR.errorBox(e, load));
    }
  }

  /**
   * Names a message by its outcome for the browser tab.
   *
   * @param {string} status - The delivery status.
   * @returns {string} For example `Delivered message`.
   */
  function titleWord(status) {
    if (status === 'delivered') {
      return 'Delivered message';
    }
    return status === 'dead' ? 'Failed message' : 'Message';
  }

  /**
   * Gives the page its heading in plain words.
   *
   * @param {{status: string}} d - The delivery.
   * @returns {string} A short heading such as `Delivered` or `Not delivered`.
   */
  function headline(d) {
    if (d.status === 'delivered') {
      return 'Delivered';
    }
    if (d.status === 'dead') {
      return 'Not delivered';
    }
    if (d.status === 'muted' || d.status === 'suppressed') {
      return 'Nothing was sent';
    }
    return AR.statusChip(d.status, d).textContent;
  }

  /**
   * Draws the whole page: the heading, the reason for a failure, the actions, the message or the reason it was skipped,
   * the details and the list of tries.
   *
   * @param {HTMLElement} root - The element to draw into.
   * @param {Delivery} d - The delivery, with its message and tries.
   * @param {string} epName - The name of its endpoint.
   */
  function render(root, d, epName) {
    const page = h('div', { class: 'stack' });
    document.title = titleWord(d.status) + ' - Alert Relay';
    page.appendChild(h('div', { class: 'head-row' }, h('h1', { text: headline(d) }), AR.statusChip(d.status, d)));
    const why = AR.whyFailed(d);
    if (why) {
      page.appendChild(
        h('p', { class: 'notice ' + (d.status === 'dead' ? 'bad' : 'warn') }, h('strong', { text: 'Why: ' }), why)
      );
    }

    const actions = h('div', { class: 'row' });
    if (d.status === 'dead' || d.status === 'cancelled') {
      actions.appendChild(
        h('button', {
          class: 'btn primary',
          type: 'button',
          text: 'Retry',
          /**
           * Queues the failed message again and reloads the page a moment later.
           *
           * @param {Event} ev - The click on the Retry button.
           * @returns {Promise<void>} Resolves once the request is done.
           * @async
           */
          onclick: async function (ev) {
            ev.target.disabled = true;
            try {
              await AR.api('POST', base + '/retry', {});
              AR.toast('Queued again. It will be sent in a moment.');
              setTimeout(load, 800);
            } catch (e) {
              AR.toast(AR.errText(e), 'bad');
              ev.target.disabled = false;
            }
          }
        })
      );
    }
    if (d.status === 'pending') {
      actions.appendChild(
        h('button', {
          class: 'btn',
          type: 'button',
          text: 'Cancel sending',
          /**
           * Cancels a message that is still waiting to be sent and reloads the page.
           *
           * @param {Event} ev - The click on the Cancel sending button.
           * @returns {Promise<void>} Resolves once the request is done.
           * @async
           */
          onclick: async function (ev) {
            ev.target.disabled = true;
            try {
              await AR.api('POST', base + '/cancel', {});
              AR.toast('Cancelled.');
              load();
            } catch (e) {
              AR.toast(AR.errText(e), 'bad');
              ev.target.disabled = false;
            }
          }
        })
      );
    }
    if (actions.children.length) {
      page.appendChild(actions);
    }

    const msg = d.message || d.message_preview || '';
    const dialect = AR.guessDialect(d);
    if (d.status === 'muted' || d.status === 'suppressed') {
      // Nothing was sent, so there is no message to show: explain why in plain words.
      const rule = d.rule_name && d.rule_name !== 'default' ? d.rule_name : '';
      const reason =
        d.status === 'muted'
          ? 'A mute stopped this alert' +
            (rule ? ' (the rule “' + rule + '”)' : '') +
            ', so nothing was sent to ' +
            AR.serviceLabel(d.provider) +
            '.'
          : 'The same alert was sent a moment ago, so this repeat was skipped and nothing was sent to ' +
            AR.serviceLabel(d.provider) +
            '.';
      page.appendChild(
        h(
          'p',
          { class: 'notice' },
          reason,
          ' ',
          h('a', {
            href: '/endpoints/' + encodeURIComponent(d.endpoint_id) + '#advanced',
            text: 'Change mutes and rules'
          }),
          '.'
        )
      );
    } else {
      page.appendChild(
        h(
          'section',
          { class: 'panel' },
          h('h2', { text: 'Message' }),
          ui.bubble(msg, dialect),
          h('p', {
            class: 'help',
            text:
              d.status === 'delivered'
                ? 'This is the message that was sent.'
                : 'This is the message Alert Relay tried to send.'
          })
        )
      );
    }

    const kv = h(
      'dl',
      { class: 'kv' },
      h('dt', { text: 'Endpoint' }),
      h('dd', null, h('a', { href: '/endpoints/' + encodeURIComponent(d.endpoint_id), text: epName })),
      h('dt', { text: 'Message ID' }),
      h('dd', null, AR.copyLine(d.id, 'the message ID')),
      h('dt', { text: 'Sent to' }),
      h('dd', { text: AR.serviceLabel(d.provider) }),
      h('dt', { text: 'Created' }),
      h('dd', { text: AR.when(d.created_at) + ' (' + AR.ago(d.created_at) + ')' }),
      d.delivered_at ? h('dt', { text: 'Delivered' }) : null,
      d.delivered_at ? h('dd', { text: AR.when(d.delivered_at) }) : null,
      h('dt', { text: 'Alerts in it' }),
      h('dd', { text: String(d.alert_count || 1) }),
      AR.tagChips(d.tags) ? h('dt', { text: 'Tags' }) : null,
      AR.tagChips(d.tags) ? h('dd', null, AR.tagChips(d.tags)) : null,
      d.is_test ? h('dt', { text: 'Type' }) : null,
      d.is_test ? h('dd', { text: 'Test message' }) : null,
      d.request_id ? h('dt', { text: 'Alert received' }) : null,
      d.request_id
        ? h(
            'dd',
            null,
            h('a', { href: '/requests/' + encodeURIComponent(d.request_id), text: 'See the alert that started this' })
          )
        : null
    );
    page.appendChild(h('section', { class: 'panel' }, h('h2', { text: 'Details' }), kv));

    const log = d.attempts_log || [];
    if (log.length) {
      const tb = h('tbody');
      log.forEach(function (a) {
        tb.appendChild(
          h(
            'tr',
            null,
            h('td', { 'data-label': 'Try', text: String(a.attempt_no) }),
            h('td', { 'data-label': 'When', text: AR.when(a.started_at) }),
            h('td', { 'data-label': 'Result', text: OUTCOME[a.outcome] || AR.cap(a.outcome) }),
            h('td', { 'data-label': 'Took', text: a.duration_ms ? a.duration_ms + ' ms' : '-' })
          )
        );
      });
      page.appendChild(
        h(
          'details',
          null,
          h('summary', { text: 'Every try (' + log.length + ')' }),
          h(
            'table',
            null,
            h(
              'thead',
              null,
              h(
                'tr',
                null,
                h('th', { text: 'Try' }),
                h('th', { text: 'When' }),
                h('th', { text: 'Result' }),
                h('th', { text: 'Took' })
              )
            ),
            tb
          )
        )
      );
    }
    AR.show(root, page);
  }
  load();
})();
