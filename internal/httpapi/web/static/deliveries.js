/**
 * Alert Relay admin: the table of messages. It offers status filter chips (All, Delivered, Waiting, Failed,
 * Skipped) and an endpoint filter, and pages through the messages with Newer and Older buttons, a Rows per page
 * choice and a line such as "Showing 26 to 50 of 240 messages". The filters and the page size are kept in the address,
 * so a reload or a shared link shows the same list.
 *
 * @file Table of messages with paging.
 */
(function () {
  'use strict';
  const AR = window.AR;
  const h = AR.h;
  const ui = AR.ui;

  const STATUS = [
    { value: '', label: 'All' },
    { value: 'delivered', label: 'Delivered' },
    { value: 'pending,leased', label: 'Waiting' },
    { value: 'dead', label: 'Failed' },
    { value: 'muted,suppressed', label: 'Skipped' }
  ];
  const SIZES = [10, 25, 50, 100];
  const SIZE_KEY = 'alertRelay.pageSize';
  const DEFAULT_SIZE = 25;

  /**
   * Picks the page size: the one in the address if it is allowed, else the one this browser remembers, else 25.
   *
   * @param {URLSearchParams} q - The query of the page address.
   * @returns {number} One of the allowed sizes.
   */
  function startSize(q) {
    const wanted = [q.get('size'), AR.pref(SIZE_KEY, '')];
    for (let i = 0; i < wanted.length; i += 1) {
      const n = Number(wanted[i]);
      if (SIZES.indexOf(n) >= 0) {
        return n;
      }
    }
    return DEFAULT_SIZE;
  }

  /**
   * Builds the page: reads the endpoint names for the filter, draws the filters, and loads the first page.
   *
   * @returns {Promise<void>} Resolves once the page is drawn.
   * @async
   */
  async function start() {
    const root = AR.root();
    const q = new URLSearchParams(location.search);
    let eps;
    try {
      eps = ((await AR.api('GET', '/endpoints')) || {}).items || [];
    } catch (e) {
      eps = [];
    }
    const names = {};
    eps.forEach(function (e) {
      names[e.id] = e.name;
    });

    let statusValue = q.get('status') || '';
    let size = startSize(q);
    // cursors[i] is the cursor that fetches page i (page 0 has none), so Newer can go back.
    let cursors = [''];
    let pageIdx = 0;
    let ticket = 0;
    const chips = h('div', { class: 'filters', role: 'group', 'aria-label': 'Show messages that are' });
    /**
     * Writes the filters and the page size into the address, so a reload or a shared link keeps them.
     */
    function syncUrl() {
      const p = new URLSearchParams();
      if (statusValue) {
        p.set('status', statusValue);
      }
      const ep = ui.control(epSel).value;
      if (ep) {
        p.set('endpoint', ep);
      }
      p.set('size', String(size));
      history.replaceState(null, '', location.pathname + '?' + p.toString());
    }
    /**
     * Redraws the status chips so that the chosen one shows as pressed.
     */
    function drawChips() {
      AR.clear(chips);
      STATUS.forEach(function (s) {
        chips.appendChild(
          h('button', {
            class: 'fchip',
            type: 'button',
            text: s.label,
            'aria-pressed': s.value === statusValue ? 'true' : 'false',
            /**
             * Picks this status as the filter and goes back to the first page.
             */
            onclick: function () {
              statusValue = s.value;
              drawChips();
              goFirst();
            }
          })
        );
      });
    }
    const epSel = ui.select({
      label: 'Endpoint',
      name: 'endpoint',
      value: q.get('endpoint') || '',
      options: [{ value: '', label: 'All endpoints' }].concat(
        eps.map(function (e) {
          return { value: e.id, label: e.name };
        })
      )
    });
    drawChips();
    const holder = h('div', { class: 'table-wrap', tabindex: '-1', 'aria-label': 'Messages' });
    const pager = ui.pager({
      sizes: SIZES,
      size: size,
      noun: 'message',
      /**
       * Applies a new page size, remembers it and shows the first page again.
       *
       * @param {number} n - The chosen number of rows per page.
       */
      onSize: function (n) {
        size = n;
        AR.setPref(SIZE_KEY, String(n));
        goFirst();
      },
      /**
       * Shows the page of newer messages.
       */
      onNewer: function () {
        if (pageIdx > 0) {
          pageIdx -= 1;
          load(true);
        }
      },
      /**
       * Shows the page of older messages.
       */
      onOlder: function () {
        if (cursors[pageIdx + 1]) {
          pageIdx += 1;
          load(true);
        }
      }
    });

    /**
     * Starts again from the newest message, after a filter or the page size changed.
     */
    function goFirst() {
      cursors = [''];
      pageIdx = 0;
      load(false);
    }

    /**
     * Fetches the current page for the current filters and draws it: the table and the paging line, or an empty
     * state when nothing matches, or an error box with a retry button when the request fails.
     *
     * @param {boolean} moveFocus - True after Newer or Older, so the keyboard and screen reader land on the table.
     * @returns {Promise<void>} Resolves once the rows are drawn.
     * @async
     */
    async function load(moveFocus) {
      ticket += 1;
      const mine = ticket;
      syncUrl();
      pager.setBusy(true);
      holder.setAttribute('aria-busy', 'true');
      const p = new URLSearchParams();
      p.set('limit', String(size));
      if (statusValue) {
        p.set('status', statusValue);
      }
      if (ui.control(epSel).value) {
        p.set('endpoint_id', ui.control(epSel).value);
      }
      if (cursors[pageIdx]) {
        p.set('cursor', cursors[pageIdx]);
      }
      try {
        const r = (await AR.api('GET', '/deliveries?' + p.toString())) || {};
        if (mine !== ticket) {
          return;
        }
        const items = r.items || [];
        const total = typeof r.total === 'number' ? r.total : items.length;
        cursors = cursors.slice(0, pageIdx + 1);
        if (r.next_cursor) {
          cursors[pageIdx + 1] = r.next_cursor;
        }
        AR.clear(holder);
        if (!items.length) {
          holder.appendChild(emptyState());
          pager.update({ from: 0, to: 0, total: 0, hasNewer: false, hasOlder: false });
          pager.el.hidden = true;
        } else {
          holder.appendChild(ui.messagesTable(items, { names: names }));
          pager.el.hidden = false;
          const from = pageIdx * size + 1;
          pager.update({
            from: from,
            to: from + items.length - 1,
            total: total,
            hasNewer: pageIdx > 0,
            hasOlder: Boolean(r.next_cursor)
          });
        }
        holder.setAttribute('aria-busy', 'false');
        pager.setBusy(false);
        if (moveFocus) {
          holder.focus();
        }
      } catch (e) {
        if (mine !== ticket) {
          return;
        }
        AR.clear(holder);
        holder.appendChild(
          AR.errorBox(e, function () {
            load(false);
          })
        );
        holder.setAttribute('aria-busy', 'false');
        pager.setBusy(false);
      }
    }

    /**
     * Builds what is shown when no message matches: a hint to change the filter, or the first-use text.
     *
     * @returns {HTMLElement} The empty-state box.
     */
    function emptyState() {
      const filtered = statusValue || ui.control(epSel).value;
      return h(
        'div',
        { class: 'empty' },
        h('h2', { text: filtered ? 'No messages match' : 'No messages yet' }),
        h('p', {
          text: filtered
            ? 'Try another filter.'
            : 'Messages show up here as soon as an alert arrives. You can send a test message from any endpoint.'
        }),
        filtered ? null : h('a', { class: 'btn primary', href: '/endpoints', text: 'Go to endpoints' })
      );
    }

    epSel.addEventListener('change', goFirst);
    AR.show(root, h('div', null, chips, h('div', { class: 'row' }, epSel), holder, pager.el));
    load(false);
  }
  start();
})();
