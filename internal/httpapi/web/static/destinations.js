/**
 * Alert Relay admin: choosing a chat, contact or group from the ones a connection knows about. It exposes
 * `AR.destCache` (names seen in this browser tab), `ui.destLabel`, `ui.destinationPicker` (the dialog),
 * `ui.destPanel` (the list on the WhatsApp page) and `ui.destChooser` (the field with its button). Every name and
 * detail comes from outside, because a contact can call itself anything, so it is only ever put on the page with
 * textContent.
 *
 * @file Destination picker, list panel and chooser field.
 */
(function () {
  'use strict';
  const AR = window.AR;
  const h = AR.h;
  const ui = AR.ui;

  const KIND = { group: 'Group', supergroup: 'Group', channel: 'Channel', contact: 'Contact', private: 'Private chat' };
  const STORE = 'ar.dest.v1';
  const MAX_LIST = 500;
  const THROTTLE_MS = 10000;

  /* ---------- names we have seen in this browser session (no extra network calls) ---------- */
  let mem = null;
  /**
   * Gives the table of destination names seen in this browser tab. It is read from session storage once and then kept
   * in memory, so showing a friendly name never needs a network request.
   *
   * @returns {Record<string, string[]>} Key to `[name, kind]`, where the key comes from `k`.
   */
  function names() {
    if (mem) {
      return mem;
    }
    try {
      mem = JSON.parse(sessionStorage.getItem(STORE) || '{}') || {};
    } catch (e) {
      mem = {};
    }
    return mem;
  }
  /**
   * Builds the key under which a destination name is remembered. WhatsApp has one link per server, so its key ignores
   * the connection.
   *
   * @param {string} service - `telegram` or `whatsapp`.
   * @param {string} conn - The Telegram bot (connection) id, or an empty string.
   * @param {string} value - The stored chat id or number.
   * @returns {string} A key such as `telegram|abc|-100123`.
   */
  function k(service, conn, value) {
    return service + '|' + (service === 'whatsapp' ? '' : conn || '') + '|' + value;
  }
  /**
   * Saves the remembered names to session storage. When storage is full or blocked the names stay in memory only.
   */
  function persist() {
    try {
      sessionStorage.setItem(STORE, JSON.stringify(mem));
    } catch (e) {
      /* full or blocked: keep it in memory only */
    }
  }
  /**
   * Turns a destination kind into a lowercase word for a sentence.
   *
   * @param {string} kind - A kind such as `supergroup`.
   * @returns {string} For example `group`, or an empty string for an unknown kind.
   */
  function kindWord(kind) {
    return (KIND[kind] || '').toLowerCase();
  }

  AR.destCache = {
    /**
     * Remembers the names of the destinations in a list, so that stored ids can be shown by name later in this tab.
     *
     * @param {string} service - `telegram` or `whatsapp`.
     * @param {string} conn - The Telegram bot (connection) id, or an empty string.
     * @param {Destination[]} items - The destinations that were listed.
     */
    remember: function (service, conn, items) {
      const m = names();
      items.forEach(function (it) {
        if (it && typeof it.value === 'string') {
          m[k(service, conn, it.value)] = [String(it.name || ''), String(it.kind || '')];
        }
      });
      persist();
    },
    /**
     * Looks up the name of a stored destination. A WhatsApp number typed with a leading plus is also tried without it.
     *
     * @param {string} service - `telegram` or `whatsapp`.
     * @param {string} conn - The Telegram bot (connection) id, or an empty string.
     * @param {string} value - The stored chat id or number.
     * @returns {{name: string, kind: string}|null} The remembered name and kind, or null when it was never listed.
     */
    get: function (service, conn, value) {
      const m = names();
      // A number is often typed with a leading +, the list has it without.
      const v =
        m[k(service, conn, value)] ||
        (service === 'whatsapp' && value.charAt(0) === '+' ? m[k(service, conn, value.slice(1))] : null);
      return v && v[0] ? { name: v[0], kind: v[1] } : null;
    },
    /**
     * Says what to show for a stored destination: "Ops team (group)" when its name is known, else the raw value.
     *
     * @param {string} service - `telegram` or `whatsapp`.
     * @param {string} conn - The Telegram bot (connection) id, or an empty string.
     * @param {string} value - The stored chat id or number.
     * @returns {string} The friendly label, or the raw value, or an empty string when there is no value.
     */
    label: function (service, conn, value) {
      const c = value ? AR.destCache.get(service, conn, value) : null;
      if (!c) {
        return value || '';
      }
      const w = kindWord(c.kind);
      return c.name + (w ? ' (' + w + ')' : '');
    }
  };
  /**
   * Gives the friendly destination of an endpoint, or its raw value when the name is not known.
   *
   * @param {Endpoint} ep - The endpoint.
   * @returns {string} For example `Ops team (group)`.
   */
  ui.destLabel = function (ep) {
    const d = ep.destination || {};
    return AR.destCache.label(ep.service, ep.connection_id || '', String(d.chat_id || d.to || ''));
  };

  /* ---------- rows for browsing: a kind chip, a name, and two actions ---------- */
  const GROUPY = { group: 1, supergroup: 1, channel: 1 };
  /**
   * Tells whether a destination is a group-like chat (a group, supergroup or channel) rather than a person.
   *
   * @param {Destination} it - The destination.
   * @returns {boolean} True for groups, supergroups and channels.
   */
  function isGroup(it) {
    return !!GROUPY[it.kind];
  }
  /**
   * Builds the grey placeholder bars shown while a list loads, with a hidden "Loading..." text for screen readers.
   *
   * @returns {HTMLElement} The placeholder.
   */
  function skeleton() {
    return h(
      'div',
      { class: 'skel', role: 'status' },
      h('span', { class: 'offscreen', text: 'Loading...' }),
      h('i'),
      h('i'),
      h('i')
    );
  }
  /**
   * Builds the address of the new-endpoint page with this destination filled in.
   *
   * @param {string} service - `telegram` or `whatsapp`.
   * @param {string} conn - The Telegram bot (connection) id, or an empty string.
   * @param {string} value - The chat id or number, which is URL-encoded here.
   * @returns {string} A same-site address such as `/endpoints/new?service=whatsapp&to=4915112345678`.
   */
  function sendUrl(service, conn, value) {
    return (
      '/endpoints/new?service=' +
      encodeURIComponent(service) +
      '&to=' +
      encodeURIComponent(value) +
      (service === 'telegram' && conn ? '&connection=' + encodeURIComponent(conn) : '')
    );
  }
  /**
   * Builds one row of a browsing list: a kind chip, the name, the detail, and the buttons "Copy id" and
   * "Send alerts here".
   *
   * @param {string} service - `telegram` or `whatsapp`.
   * @param {string} conn - The Telegram bot (connection) id, or an empty string.
   * @param {Destination} it - The destination to show.
   * @returns {HTMLElement} A list item.
   */
  function browseRow(service, conn, it) {
    const name = it.name || it.value;
    const copy = h('button', {
      class: 'btn small',
      type: 'button',
      text: 'Copy id',
      'aria-label': 'Copy id of ' + name
    });
    copy.addEventListener('click', function () {
      AR.copy(it.value, copy);
    });
    return h(
      'li',
      { class: 'dest-row' },
      h(
        'div',
        { class: 'dest-main' },
        KIND[it.kind] ? h('span', { class: 'chip', text: KIND[it.kind] }) : null,
        h('span', { class: 'pick-name', text: name }),
        it.detail ? h('span', { class: 'pick-detail', text: it.detail }) : null
      ),
      h(
        'div',
        { class: 'dest-btns' },
        copy,
        h('a', {
          class: 'btn small',
          href: sendUrl(service, conn, it.value),
          text: 'Send alerts here',
          'aria-label': 'Send alerts to ' + name
        })
      )
    );
  }

  /* ---------- the picker dialog ---------- */
  /**
   * Finds the controls inside an element that can take keyboard focus right now, in page order.
   *
   * @param {HTMLElement} root - The element to search, such as the dialog.
   * @returns {HTMLElement[]} Enabled, visible buttons, inputs, links and tab-stops.
   */
  function focusables(root) {
    return Array.prototype.filter.call(root.querySelectorAll('button, input, a[href], [tabindex="0"]'), function (el) {
      return !el.disabled && !el.hidden && el.offsetParent !== null;
    });
  }

  /**
   * Opens the dialog for choosing a chat, contact or group. With `browse` it lists them with "Copy id" and "Send alerts
   * here" instead of picking one. The list is loaded from the server and can be searched and refreshed.
   *
   * @param {object} o - What to open.
   * @param {string} o.service - `telegram` or `whatsapp`.
   * @param {string} [o.connectionId] - The Telegram bot (connection) id; not used for WhatsApp.
   * @param {boolean} [o.browse] - True to browse instead of pick.
   * @param {function(Destination): void} [o.onPick] - Called with the destination the person chose.
   * @param {function(): void} [o.onType] - Called after the dialog closes when the person chose to type the id instead.
   */
  ui.destinationPicker = function (o) {
    const isWA = o.service === 'whatsapp';
    const thing = isWA ? 'contact or group' : 'chat';
    let title = 'Choose a chat';
    if (o.browse) {
      title = isWA ? 'Your people and groups' : 'Chats this bot can reach';
    } else if (isWA) {
      title = 'Choose a contact or group';
    }
    const opener = document.activeElement;
    const dlg = h('dialog', { class: 'picker', 'aria-labelledby': 'pick-title' });
    const search = h('input', {
      type: 'text',
      id: 'pick-search',
      'aria-label': 'Search by name',
      placeholder: 'Search by name',
      autocomplete: 'off',
      spellcheck: 'false'
    });
    const refresh = h('button', { class: 'btn small', type: 'button', text: 'Refresh' });
    const status = h('p', { class: 'help picker-status', 'aria-live': 'polite' });
    const note = h('p', { class: 'help picker-note', hidden: true });
    const body = h('div', { class: 'picker-body' });
    const typeBtn = h('button', { class: 'btn quiet', type: 'button', text: 'Or type it yourself' });
    const closeBtn = h('button', { class: 'btn small', type: 'button', text: 'Close', 'aria-label': 'Close' });
    const st = { items: [], loading: false, error: null, fetchedAt: '', timer: 0, serverQ: '', lock: 0 };

    /**
     * Closes the dialog if it is open.
     */
    function close() {
      if (dlg.open) {
        dlg.close();
      }
    }
    /**
     * Runs once the dialog has closed: removes it from the page, gives focus back to the control that opened it, and
     * then runs the "type it yourself" step if that was chosen.
     */
    function cleanup() {
      clearTimeout(st.timer);
      dlg.remove();
      if (opener && opener.focus && document.contains(opener)) {
        opener.focus();
      }
      if (st.after) {
        st.after();
      }
    }

    /**
     * Tells whether a destination fits a search text, looking at its name, detail and id.
     *
     * @param {Destination} it - The destination.
     * @param {string} q - The lowercase search text; empty matches everything.
     * @returns {boolean} True when it matches.
     */
    function matches(it, q) {
      return (
        !q || (String(it.name) + ' ' + String(it.detail || '') + ' ' + String(it.value)).toLowerCase().indexOf(q) >= 0
      );
    }
    /**
     * Builds one row of the list: a button that picks the destination, or a browsing row when `browse` is set.
     *
     * @param {Destination} it - The destination.
     * @returns {HTMLElement} A list item.
     */
    function row(it) {
      if (o.browse) {
        return browseRow(o.service, o.connectionId, it);
      }
      const kindLabel = KIND[it.kind] || '';
      return h(
        'li',
        null,
        h(
          'button',
          {
            class: 'pick-row',
            type: 'button',
            /**
             * Remembers the name, closes the dialog and hands the chosen destination to `onPick`.
             */
            onclick: function () {
              AR.destCache.remember(o.service, o.connectionId, [it]);
              close();
              o.onPick(it);
            }
          },
          kindLabel ? h('span', { class: 'chip', text: kindLabel }) : null,
          h('span', { class: 'pick-name', text: it.name || it.value }),
          it.detail ? h('span', { class: 'pick-detail', text: it.detail }) : null
        )
      );
    }
    /**
     * Draws the current state of the dialog: loading text, an error, the note, an empty message, or the matching rows.
     */
    function render() {
      AR.clear(body);
      note.hidden = true;
      if (st.loading && !st.items.length) {
        body.appendChild(
          h('p', {
            class: 'muted',
            role: 'status',
            text: 'Loading your ' + (isWA ? 'contacts and groups' : 'chats') + '...'
          })
        );
        return;
      }
      if (st.error) {
        renderError(st.error);
        return;
      }
      if (st.note) {
        note.textContent = st.note;
        note.hidden = false;
      }
      const q = search.value.trim().toLowerCase();
      const shown = st.items.filter(function (it) {
        return matches(it, q);
      });
      if (!st.items.length) {
        body.appendChild(
          h(
            'div',
            { class: 'empty small' },
            h('p', { text: 'Nothing to choose from yet.' }),
            h('p', {
              class: 'muted',
              text: isWA
                ? 'Your phone has not shared any contacts or groups with Alert Relay yet. You can still type a number or group ID yourself.'
                : 'You can still type the chat ID yourself.'
            })
          )
        );
        return;
      }
      if (!shown.length) {
        body.appendChild(
          h('p', {
            class: 'muted',
            text: 'No ' + thing + ' matches "' + search.value.trim() + '". Try a shorter search, or type it yourself.'
          })
        );
        return;
      }
      const ul = h('ul', { class: o.browse ? 'dest-list' : 'pick-list' });
      shown.forEach(function (it) {
        ul.appendChild(row(it));
      });
      body.appendChild(ul);
      if (st.items.length >= MAX_LIST) {
        body.appendChild(
          h('p', {
            class: 'help',
            text: 'Only the first ' + MAX_LIST + ' are listed. Type part of a name to find the rest.'
          })
        );
      }
    }
    /**
     * Explains in plain words why the list could not be loaded, with the next step (pair the phone, or try again).
     *
     * @param {ApiError} e - The error from the request.
     */
    function renderError(e) {
      let msg,
        extra = null;
      if (e.code === 'not_connected') {
        msg = "WhatsApp isn't linked yet, so there is nothing to choose from.";
        extra = h('a', { class: 'btn primary', href: '/whatsapp', text: 'Pair your phone' });
      } else if (e.code === 'not_found') {
        msg = 'That bot is not available any more. Close this and pick another bot.';
      } else if (e.code === 'provider_unavailable') {
        msg = (isWA ? 'WhatsApp' : 'Telegram') + " can't be reached right now. Try again in a moment.";
        extra = h('button', {
          class: 'btn',
          type: 'button',
          text: 'Try again',
          /**
           * Tries to load the list again.
           */
          onclick: function () {
            load(false);
          }
        });
      } else {
        msg = AR.errText(e);
        extra = h('button', {
          class: 'btn',
          type: 'button',
          text: 'Try again',
          /**
           * Tries to load the list again.
           */
          onclick: function () {
            load(false);
          }
        });
      }
      body.appendChild(h('div', { class: 'notice warn', role: 'alert' }, h('p', { text: msg }), extra));
    }
    /**
     * Sets the small status line under the search box.
     *
     * @param {string} [text] - The text, or nothing to clear it.
     */
    function setStatus(text) {
      status.textContent = text || '';
    }

    /**
     * Loads the list from the server. Several loads can overlap; only the newest one is used. A refresh that is too soon
     * after the last one is answered from the server cache, and then the Refresh button waits a few seconds.
     *
     * @param {boolean} force - True to ask the server to read the list again.
     * @param {string} [q] - A search text for the server, used only for very long lists.
     * @returns {Promise<void>} Resolves once the dialog is redrawn.
     * @async
     */
    async function load(force, q) {
      const mine = ++st.lock;
      st.loading = true;
      st.error = null;
      refresh.disabled = true;
      if (!st.items.length) {
        render();
      }
      setStatus(force ? 'Refreshing...' : '');
      const p = new URLSearchParams();
      p.set('service', o.service);
      if (!isWA && o.connectionId) {
        p.set('connection_id', o.connectionId);
      }
      if (q) {
        p.set('q', q);
      }
      if (force) {
        p.set('refresh', '1');
      }
      try {
        const r = await AR.api('GET', '/destinations?' + p.toString());
        if (mine !== st.lock) {
          return;
        }
        st.items = (r && r.items) || [];
        st.note = (r && r.note) || '';
        st.fetchedAt = (r && r.fetched_at) || '';
        AR.destCache.remember(o.service, o.connectionId, st.items);
        if (force && r && r.cached) {
          setStatus('Already up to date');
          st.holdUntil = Date.now() + THROTTLE_MS;
        } else {
          setStatus(st.fetchedAt ? 'Updated ' + AR.ago(st.fetchedAt) + '.' : '');
        }
        if (force && r && r.cached) {
          setTimeout(function () {
            if (dlg.isConnected) {
              refresh.disabled = st.loading;
            }
          }, THROTTLE_MS);
        }
      } catch (e) {
        if (mine !== st.lock) {
          return;
        }
        st.error = e;
        st.items = [];
        setStatus('');
      } finally {
        if (mine === st.lock) {
          st.loading = false;
          if (!(st.holdUntil && Date.now() < st.holdUntil)) {
            refresh.disabled = false;
          }
          render();
        }
      }
    }

    search.addEventListener('input', function () {
      render();
      clearTimeout(st.timer);
      // The whole list is searched here, instantly. Only a very long list is also searched on the
      // server, once the person stops typing.
      const q = search.value.trim();
      if (st.items.length >= MAX_LIST && q && q !== st.serverQ) {
        st.timer = setTimeout(function () {
          st.serverQ = q;
          load(false, q);
        }, 600);
      }
    });
    refresh.addEventListener('click', function () {
      st.holdUntil = 0;
      load(true);
    });
    closeBtn.addEventListener('click', close);
    typeBtn.addEventListener('click', function () {
      st.after = o.onType;
      close();
    });
    dlg.addEventListener('close', cleanup);
    dlg.addEventListener('keydown', function (ev) {
      if (ev.key === 'Tab') {
        const f = focusables(dlg);
        if (!f.length) {
          return;
        }
        const first = f[0],
          last = f[f.length - 1];
        if (ev.shiftKey && document.activeElement === first) {
          ev.preventDefault();
          last.focus();
        } else if (!ev.shiftKey && document.activeElement === last) {
          ev.preventDefault();
          first.focus();
        }
      } else if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
        const rows = Array.prototype.slice.call(dlg.querySelectorAll('.pick-row'));
        if (!rows.length) {
          return;
        }
        const i = rows.indexOf(document.activeElement);
        let next = i <= 0 ? -1 : i - 1;
        if (ev.key === 'ArrowDown') {
          next = i < 0 ? 0 : Math.min(rows.length - 1, i + 1);
        }
        ev.preventDefault();
        if (next < 0) {
          search.focus();
        } else {
          rows[next].focus();
        }
      }
    });

    dlg.appendChild(h('div', { class: 'picker-head' }, h('h2', { id: 'pick-title', text: title }), closeBtn));
    dlg.appendChild(h('div', { class: 'picker-tools' }, search, refresh));
    dlg.appendChild(status);
    dlg.appendChild(note);
    dlg.appendChild(body);
    if (!o.browse) {
      dlg.appendChild(h('div', { class: 'picker-foot' }, typeBtn));
    }
    document.body.appendChild(dlg);
    dlg.showModal();
    search.focus();
    render();
    load(false);
  };

  /* ---------- the list on the WhatsApp page ---------- */
  /**
   * Builds the "Your people and groups" panel for the WhatsApp page. It loads its list once and again on `reload`.
   * It has All/Groups/People chips with counts, a search box and a Refresh button.
   *
   * @param {object} o - Options.
   * @param {string} [o.service] - The service to list; defaults to `whatsapp`.
   * @returns {{el: HTMLElement, reload: function(): void}} The panel and a function that loads the list again.
   */
  ui.destPanel = function (o) {
    const service = o.service || 'whatsapp';
    const el = h('section', { class: 'panel dest-panel', 'aria-labelledby': 'h-dest' });
    const search = h('input', {
      type: 'text',
      id: 'dest-search',
      'aria-label': 'Search your people and groups',
      placeholder: 'Search by name or number',
      autocomplete: 'off',
      spellcheck: 'false'
    });
    const refresh = h('button', { class: 'btn small', type: 'button', text: 'Refresh' });
    const status = h('p', { class: 'help', 'aria-live': 'polite' });
    const note = h('p', { class: 'help', hidden: true });
    const chips = h('div', { class: 'filters', role: 'group', 'aria-label': 'Show', hidden: true });
    const body = h('div', { class: 'dest-body' });
    const st = { items: [], filter: 'all', loading: false, error: null, hold: 0, lock: 0, note: '' };

    /**
     * Draws the All, Groups and People chips with their counts, and marks the chosen one as pressed.
     */
    function renderChips() {
      const g = st.items.filter(isGroup).length;
      const defs = [
        ['all', 'All', st.items.length],
        ['groups', 'Groups', g],
        ['people', 'People', st.items.length - g]
      ];
      AR.clear(chips);
      chips.hidden = !st.items.length;
      defs.forEach(function (d) {
        chips.appendChild(
          h('button', {
            class: 'fchip',
            type: 'button',
            text: d[1] + ' (' + d[2] + ')',
            'aria-pressed': st.filter === d[0] ? 'true' : 'false',
            /**
             * Shows only this kind of destination.
             */
            onclick: function () {
              st.filter = d[0];
              render();
            }
          })
        );
      });
    }
    /**
     * Draws the current state of the panel: a placeholder while loading, an error, the note, the chips, and the rows that
     * fit the chosen chip and the search text.
     */
    function render() {
      AR.clear(body);
      note.hidden = true;
      if (st.loading && !st.items.length) {
        body.appendChild(skeleton());
        chips.hidden = true;
        return;
      }
      if (st.error) {
        chips.hidden = true;
        renderError(st.error);
        return;
      }
      if (st.note) {
        note.textContent = st.note;
        note.hidden = false;
      }
      renderChips();
      if (!st.items.length) {
        body.appendChild(
          h(
            'div',
            { class: 'empty small' },
            h('p', { text: 'Nothing to show yet.' }),
            h('p', {
              class: 'muted',
              text: 'Your phone has not shared any contacts or groups with Alert Relay yet. Press Refresh in a minute, or type a number or group ID yourself when you create an endpoint.'
            })
          )
        );
        return;
      }
      const q = search.value.trim().toLowerCase();
      const shown = st.items.filter(function (it) {
        if (st.filter === 'groups' && !isGroup(it)) {
          return false;
        }
        if (st.filter === 'people' && isGroup(it)) {
          return false;
        }
        return (
          !q || (String(it.name) + ' ' + String(it.detail || '') + ' ' + String(it.value)).toLowerCase().indexOf(q) >= 0
        );
      });
      if (!shown.length) {
        body.appendChild(
          h('p', {
            class: 'muted',
            text: q ? 'Nothing matches "' + search.value.trim() + '". Try a shorter search.' : 'Nothing in this list.'
          })
        );
        return;
      }
      const ul = h('ul', { class: 'dest-list' });
      shown.slice(0, MAX_LIST).forEach(function (it) {
        ul.appendChild(browseRow(service, '', it));
      });
      body.appendChild(ul);
      if (shown.length > MAX_LIST) {
        body.appendChild(
          h('p', { class: 'help', text: 'Showing the first ' + MAX_LIST + '. Type part of a name to narrow it down.' })
        );
      }
    }
    /**
     * Explains in plain words why the list could not be loaded. When the phone is not linked it asks the person to pair
     * it; otherwise it offers to try again.
     *
     * @param {ApiError} e - The error from the request.
     */
    function renderError(e) {
      if (e.code === 'not_connected') {
        body.appendChild(h('p', { class: 'muted', text: 'Pair your phone to see your people and groups.' }));
        return;
      }
      const msg =
        e.code === 'provider_unavailable'
          ? "WhatsApp can't be reached right now. Try again in a moment."
          : AR.errText(e);
      body.appendChild(
        h(
          'div',
          { class: 'notice warn', role: 'alert' },
          h('p', { text: msg }),
          h('button', {
            class: 'btn',
            type: 'button',
            text: 'Try again',
            /**
             * Tries to load the list again.
             */
            onclick: function () {
              load(false);
            }
          })
        )
      );
    }
    /**
     * Loads the list from the server. Several loads can overlap; only the newest one is used. A refresh that is too soon
     * after the last one is answered from the server cache, and then the Refresh button waits a few seconds.
     *
     * @param {boolean} force - True to ask the server to read the list again.
     * @returns {Promise<void>} Resolves once the panel is redrawn.
     * @async
     */
    async function load(force) {
      const mine = ++st.lock;
      st.loading = true;
      st.error = null;
      refresh.disabled = true;
      if (!st.items.length) {
        render();
      }
      status.textContent = force ? 'Refreshing...' : '';
      const p = new URLSearchParams();
      p.set('service', service);
      if (force) {
        p.set('refresh', '1');
      }
      try {
        const r = await AR.api('GET', '/destinations?' + p.toString());
        if (mine !== st.lock) {
          return;
        }
        st.items = (r && r.items) || [];
        st.note = (r && r.note) || '';
        AR.destCache.remember(service, '', st.items);
        if (force && r && r.cached) {
          status.textContent = 'Already up to date';
          st.hold = Date.now() + THROTTLE_MS;
          setTimeout(function () {
            if (el.isConnected) {
              refresh.disabled = st.loading;
            }
          }, THROTTLE_MS);
        } else {
          status.textContent = r && r.fetched_at ? 'Updated ' + AR.ago(r.fetched_at) + '.' : '';
        }
      } catch (e) {
        if (mine !== st.lock) {
          return;
        }
        st.error = e;
        st.items = [];
        status.textContent = '';
      } finally {
        if (mine === st.lock) {
          st.loading = false;
          if (!(st.hold && Date.now() < st.hold)) {
            refresh.disabled = false;
          }
          render();
        }
      }
    }
    search.addEventListener('input', render);
    refresh.addEventListener('click', function () {
      st.hold = 0;
      load(true);
    });
    el.appendChild(h('div', { class: 'head-row' }, h('h2', { id: 'h-dest', text: 'Your people and groups' }), refresh));
    el.appendChild(
      h('p', {
        class: 'muted',
        text: 'Pick one when you create an endpoint, or press Send alerts here to start an endpoint for it.'
      })
    );
    el.appendChild(h('div', { class: 'dest-tools' }, search));
    el.appendChild(chips);
    el.appendChild(status);
    el.appendChild(note);
    el.appendChild(body);
    render();
    load(false);
    return {
      el: el,
      /**
       * Loads the list again, for example after the phone was paired.
       */
      reload: function () {
        load(false);
      }
    };
  };

  /* ---------- the field with its button, friendly name and raw id ---------- */
  /**
   * Wraps a chat or number field with a button that opens the picker, shows the friendly name of the chosen
   * destination, and keeps the raw id in a collapsed section.
   *
   * @param {object} o - Options.
   * @param {string} o.service - `telegram` or `whatsapp`.
   * @param {FormField} o.field - The text field that holds the chat id or number.
   * @param {function(): string} [o.getConnection] - Gives the chosen Telegram bot (connection) id.
   * @param {{state?: string, info?: {state?: string}}|null} [o.whatsapp] - The WhatsApp status, to tell whether the phone is paired.
   * @returns {{el: HTMLElement, refresh: function(): void}} The wrapper and a function that redraws the chosen name.
   */
  ui.destChooser = function (o) {
    const field = o.field;
    const input = ui.control(field);
    const isWA = o.service === 'whatsapp';
    const wrap = h('div', { class: 'dest-pick' });
    const chosen = h('p', { class: 'dest-chosen', hidden: true, 'aria-live': 'polite' });
    const hint = h('p', { class: 'help', role: 'status', hidden: true });
    const plainHost = h('div');
    const rawBody = h('div');
    const rawDetails = h(
      'details',
      { class: 'dest-raw', hidden: true },
      h('summary', { text: 'Show the raw id' }),
      rawBody
    );
    const st = o.whatsapp,
      waState = st && (st.state || (st.info && st.info.state));
    const needsPairing = isWA && st && waState && waState !== 'connected';
    let btn;
    if (needsPairing) {
      btn = h('a', { class: 'btn', href: '/whatsapp', text: 'Pair your phone first' });
    } else {
      btn = h('button', {
        class: 'btn',
        type: 'button',
        text: isWA ? 'Choose a contact or group' : 'Choose from my chats'
      });
    }

    /**
     * Moves the text field between its visible place and the collapsed "raw id" section.
     *
     * @param {boolean} on - True to put the field in the collapsed section.
     */
    function toRaw(on) {
      if (on) {
        rawBody.appendChild(field);
        rawDetails.hidden = false;
      } else {
        plainHost.appendChild(field);
        rawDetails.hidden = true;
      }
    }
    /**
     * Gives the Telegram bot (connection) id that is currently chosen.
     *
     * @returns {string} The id, or an empty string for WhatsApp or when none is chosen.
     */
    function conn() {
      if (isWA || !o.getConnection) {
        return '';
      }
      return o.getConnection();
    }
    /**
     * Redraws the "Sending to: name" line for the value in the field, and shows the raw id section when needed.
     */
    function show() {
      const v = input.value.trim();
      AR.clear(chosen);
      if (!rawDetails.hidden || v) {
        const c = v ? AR.destCache.get(o.service, conn(), v) : null;
        if (c) {
          chosen.hidden = false;
          chosen.appendChild(h('span', { class: 'muted', text: 'Sending to: ' }));
          chosen.appendChild(h('strong', { class: 'dest-name', text: c.name }));
          if (KIND[c.kind]) {
            chosen.appendChild(h('span', { class: 'chip', text: KIND[c.kind] }));
          }
          if (rawDetails.hidden) {
            toRaw(true);
          }
          return;
        }
        if (!rawDetails.hidden) {
          chosen.hidden = false;
          chosen.appendChild(
            h('span', { class: 'muted', text: v ? 'Sending to the id you typed.' : 'Nothing chosen yet.' })
          );
          return;
        }
      }
      chosen.hidden = true;
    }
    /**
     * Opens the raw id section and puts the cursor in the field, for a person who wants to type the id.
     */
    function typeMyself() {
      if (!rawDetails.hidden) {
        rawDetails.open = true;
      }
      input.focus();
    }
    if (btn.tagName === 'BUTTON') {
      btn.addEventListener('click', function () {
        hint.hidden = true;
        const c = conn();
        if (!isWA && !c) {
          hint.textContent = 'Pick a Telegram bot first.';
          hint.hidden = false;
          return;
        }
        ui.destinationPicker({
          service: o.service,
          connectionId: c,
          onType: typeMyself,
          /**
           * Puts the chosen destination into the field and tells the form that its value changed.
           *
           * @param {Destination} it - The destination the person chose.
           */
          onPick: function (it) {
            input.value = it.value;
            toRaw(true);
            show();
            input.dispatchEvent(new Event('input', { bubbles: true }));
            btn.focus();
          }
        });
      });
    }
    input.addEventListener('input', show);
    wrap.appendChild(chosen);
    plainHost.appendChild(field);
    wrap.appendChild(plainHost);
    wrap.appendChild(rawDetails);
    wrap.appendChild(h('div', { class: 'dest-actions' }, btn));
    wrap.appendChild(hint);
    show();
    return {
      el: wrap,
      /**
       * Redraws the chosen name, for example after another bot was selected.
       */
      refresh: function () {
        hint.hidden = true;
        show();
      }
    };
  };
})();
