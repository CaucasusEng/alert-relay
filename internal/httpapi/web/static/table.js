/**
 * Tables and paging for the Alert Relay admin pages.
 *
 * @file Adds `AR.ui.table` (a real table that turns into stacked cards on a phone), `AR.ui.messagesTable` (the table of
 * messages used on the Home, Messages and endpoint pages) and `AR.ui.pager` (rows per page, Newer and Older buttons and
 * the "Showing 26 to 50 of 240 messages" line). It needs `core.js` and `parts.js`.
 */
(function () {
  'use strict';
  const AR = window.AR;
  const h = AR.h;
  const ui = AR.ui;

  /**
   * Builds a table with a hidden caption and column headers. On a narrow screen the style sheet shows each row as a
   * card and writes the column name in front of every value (from the `data-label` attribute).
   *
   * @param {object} o - What to build.
   * @param {Array<{key: string, label: string, className?: string}>} o.columns - The columns, left to right.
   * @param {Array<{[key: string]: Child}>} o.rows - One object per row: the key of a column maps to what goes in the cell.
   * @param {string} o.caption - A short name for the table, read out by screen readers.
   * @returns {HTMLTableElement} The table.
   */
  ui.table = function (o) {
    const head = h(
      'tr',
      { role: 'row' },
      o.columns.map(function (c) {
        return h('th', { scope: 'col', role: 'columnheader', class: c.className || '', text: c.label });
      })
    );
    const body = h(
      'tbody',
      null,
      o.rows.map(function (row) {
        return h(
          'tr',
          { role: 'row' },
          o.columns.map(function (c) {
            return h('td', { role: 'cell', class: c.className || '', 'data-label': c.label }, row[c.key]);
          })
        );
      })
    );
    return h(
      'table',
      { class: 'dtable', role: 'table' },
      h('caption', { class: 'offscreen', text: o.caption }),
      h('thead', null, head),
      body
    );
  };

  /**
   * Builds the table of messages: Time, Endpoint (optional), Message, Status and Alerts. A failed message also shows
   * a plain sentence about why it failed under its text.
   *
   * @param {Delivery[]} items - The messages, newest first.
   * @param {object} [o] - Options.
   * @param {{[key: string]: string}} [o.names] - Endpoint names by id; when missing the Endpoint column is left out.
   * @param {string} [o.caption] - The table's hidden name; `Messages` by default.
   * @returns {HTMLTableElement} The table.
   */
  ui.messagesTable = function (items, o) {
    const opts = o || {};
    const names = opts.names || null;
    const columns = [{ key: 'time', label: 'Time', className: 'c-time' }];
    if (names) {
      columns.push({ key: 'endpoint', label: 'Endpoint', className: 'c-endpoint' });
    }
    columns.push(
      { key: 'message', label: 'Message', className: 'c-message' },
      { key: 'status', label: 'Status', className: 'c-status' },
      { key: 'alerts', label: 'Alerts', className: 'c-alerts' }
    );
    const rows = items.map(function (d) {
      const why = d.status === 'dead' ? AR.whyFailed(d) : '';
      return {
        time: AR.dateTime(d.created_at),
        endpoint: names ? names[d.endpoint_id] || 'Endpoint' : null,
        message: h(
          'div',
          { class: 'msg' },
          h('a', {
            class: 'title',
            href: '/deliveries/' + encodeURIComponent(d.id),
            text: AR.preview(d, 90),
            title: AR.preview(d, 400)
          }),
          d.is_test ? AR.chip('info', 'Test') : null,
          why ? h('p', { class: 'why', text: why }) : null
        ),
        status: AR.statusChip(d.status, d),
        alerts: String(d.alert_count || 0)
      };
    });
    return ui.table({ columns: columns, rows: rows, caption: opts.caption || 'Messages' });
  };

  /**
   * Builds the paging bar under a table: a Rows per page choice, the line `Showing 26 to 50 of 240 messages`, and Newer
   * and Older buttons. Call `update` after every load to refresh the line and the buttons.
   *
   * @param {object} o - What to build.
   * @param {number[]} o.sizes - The rows-per-page choices.
   * @param {number} o.size - The chosen size.
   * @param {string} o.noun - What the rows are, in the singular, for the line of text (`message`).
   * @param {function(number): void} o.onSize - Called with the new size when the person picks one.
   * @param {function(): void} o.onNewer - Called when Newer is pressed.
   * @param {function(): void} o.onOlder - Called when Older is pressed.
   * @returns {{el: HTMLElement, update: function({from: number, to: number, total: number, hasNewer: boolean, hasOlder: boolean}): void, setBusy: function(boolean): void}} The bar and its controls.
   */
  ui.pager = function (o) {
    const select = h(
      'select',
      { name: 'size', id: 'pager-size' },
      o.sizes.map(function (n) {
        return h('option', { value: String(n), text: String(n), selected: n === o.size });
      })
    );
    select.addEventListener('change', function () {
      o.onSize(Number(select.value));
    });
    const status = h('p', { class: 'range', role: 'status', 'aria-live': 'polite' });
    const newer = h('button', { class: 'btn', type: 'button', text: 'Newer', onclick: o.onNewer });
    const older = h('button', { class: 'btn', type: 'button', text: 'Older', onclick: o.onOlder });
    const el = h(
      'nav',
      { class: 'pager', 'aria-label': 'Pages' },
      h('div', { class: 'pager-size' }, h('label', { for: 'pager-size', text: 'Rows per page' }), select),
      status,
      h('div', { class: 'pager-btns' }, newer, older)
    );
    let busy = false;
    let last = null;
    /**
     * Applies the busy flag and the page position to the two buttons.
     */
    function paint() {
      newer.disabled = busy || !last || !last.hasNewer;
      older.disabled = busy || !last || !last.hasOlder;
      select.disabled = busy;
      el.setAttribute('aria-busy', busy ? 'true' : 'false');
    }
    return {
      el: el,
      /**
       * Shows where the person is in the list and enables the buttons that lead somewhere.
       *
       * @param {{from: number, to: number, total: number, hasNewer: boolean, hasOlder: boolean}} s - The position.
       */
      update: function (s) {
        last = s;
        status.textContent = s.total
          ? 'Showing ' + s.from + ' to ' + s.to + ' of ' + AR.plural(s.total, o.noun)
          : 'No ' + o.noun + 's';
        paint();
      },
      /**
       * Disables the controls while a page is loading.
       *
       * @param {boolean} on - True while loading.
       */
      setBusy: function (on) {
        busy = on;
        paint();
      }
    };
  };
})();
