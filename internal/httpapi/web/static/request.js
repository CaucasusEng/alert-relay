/**
 * Alert Relay admin: the page of one received alert. It says in plain words what became of the alert, shows
 * when it arrived and which tags it carried, links to a preview with the person's own message text, and offers the
 * original alert body while it is still kept.
 *
 * @file One received alert.
 */
(function () {
  'use strict';
  const AR = window.AR;
  const h = AR.h;
  const id = AR.mainId();

  const OUTCOME = {
    accepted: ['ok', 'Accepted and queued for sending.'],
    duplicate: ['', 'The same alert was already received, so it was not sent twice.'],
    suppressed: ['', 'Skipped because the same alert was sent a moment ago.'],
    muted: ['', 'Muted by a rule, so nothing was sent.'],
    unrecognized: [
      'warn',
      'This does not look like a Grafana or Alertmanager alert, so it was not sent. Check what the sender posts.'
    ],
    invalid: ['warn', 'The alert could not be read, so it was not sent.'],
    backpressure: ['warn', 'The server was too busy and asked the sender to try again later.'],
    rate_limited: ['warn', 'Too many requests arrived at once, so some were refused.'],
    error: ['bad', 'Something went wrong on the server while handling this alert.']
  };

  /**
   * Fetches the received alert named in the address and draws the page, or an error box with a retry button.
   *
   * @returns {Promise<void>} Resolves once the page is drawn.
   * @async
   */
  async function load() {
    const root = AR.root();
    try {
      const r = await AR.api('GET', '/requests/' + encodeURIComponent(id));
      const q = r.request || r;
      const o = OUTCOME[q.outcome] || ['', AR.cap(q.outcome || '')];
      const page = h(
        'div',
        { class: 'stack' },
        h('h1', { text: 'Received alert' }),
        h('p', { class: 'notice ' + o[0], text: o[1] }),
        h(
          'dl',
          { class: 'kv' },
          h('dt', { text: 'Alert ID' }),
          h('dd', null, AR.copyLine(String(q.id || id), 'the alert ID')),
          h('dt', { text: 'Received' }),
          h('dd', { text: AR.when(q.created_at || q.received_at) }),
          h('dt', { text: 'Looks like' }),
          h('dd', { text: q.source_detected ? AR.sourceLabel(q.source_detected) : 'Unknown' }),
          h('dt', { text: 'Alerts in it' }),
          h('dd', { text: String(q.alert_count || 0) }),
          AR.tagChips(q.tags) ? h('dt', { text: 'Tags' }) : null,
          AR.tagChips(q.tags) ? h('dd', null, AR.tagChips(q.tags)) : null
        ),
        q.endpoint_id && q.payload
          ? h(
              'p',
              null,
              h('a', {
                class: 'btn',
                href:
                  '/endpoints/' +
                  encodeURIComponent(q.endpoint_id) +
                  '?sample_request=' +
                  encodeURIComponent(id) +
                  '#message',
                text: 'Preview my message text with this alert'
              })
            )
          : null
      );
      if (q.payload) {
        let text = q.payload;
        try {
          text = JSON.stringify(typeof q.payload === 'string' ? JSON.parse(q.payload) : q.payload, null, 2);
        } catch (e) {
          text = String(q.payload);
        }
        page.appendChild(
          h(
            'details',
            null,
            h('summary', { text: 'Show the alert as it arrived' }),
            h('pre', { class: 'code', tabindex: '0' }, h('code', { text: text }))
          )
        );
      } else {
        page.appendChild(
          h('p', { class: 'muted', text: 'The original alert was removed after the retention period.' })
        );
      }
      AR.show(root, page);
    } catch (e) {
      AR.show(root, AR.errorBox(e, load));
    }
  }
  load();
})();
