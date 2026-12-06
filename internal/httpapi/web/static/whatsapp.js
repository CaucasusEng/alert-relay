/**
 * The WhatsApp page of the admin UI: shows the link state, drives pairing with a live QR code over server-sent events, offers log out and re-pair, and shows the list of people and groups once a phone is linked.
 *
 * @file The WhatsApp page script.
 */
(function () {
  'use strict';
  const AR = window.AR;
  const h = AR.h;

  let st = { state: 'disconnected', paired: false, phone: '', pushName: '', reason: '' };
  let qr = null; // {png, expires}
  let note = ''; // last pairing message shown to the user
  let people = null; // the "Your people and groups" panel, built once and kept across redraws
  let wasConnected = false;
  let es = null;
  let tick = 0;
  const root = AR.root();

  /**
   * Turns a WhatsApp status answer into one flat object. The status can arrive with its fields at the top or nested under `info`, and the flags can be real booleans or the strings "true"/"false", so the page reads them in one place.
   *
   * @param {object} s - The status from the status call or from a `status` server event.
   * @returns {WhatsAppStatus} The state, whether a phone is paired, the phone number, the push name and the reason.
   */
  function norm(s) {
    const info = s.info || {};
    /**
     * Reads a flag that may be a boolean or the text "true".
     *
     * @param {boolean|string|undefined} v - The raw flag.
     * @returns {boolean} True only for `true` or "true".
     */
    function flag(v) {
      return v === true || v === 'true';
    }
    return {
      state: s.state || info.state || 'disconnected',
      paired: flag(info.paired !== undefined ? info.paired : s.paired),
      phone: info.phone || s.phone || '',
      pushName: info.push_name || s.push_name || '',
      reason: info.reason || s.reason || ''
    };
  }

  /**
   * Stops listening for live pairing events and stops the countdown timer, so nothing keeps running after pairing ends or the page is left.
   */
  function closeStream() {
    if (es) {
      es.close();
      es = null;
    }
    clearInterval(tick);
    tick = 0;
  }

  /**
   * Starts listening to the server's live events (QR codes, progress, success and errors) while a phone is being paired. Any earlier stream is closed first.
   */
  function openStream() {
    closeStream();
    es = new EventSource('/api/v1/whatsapp/events');
    /**
     * Registers a handler for one kind of server event and parses its JSON data, ignoring the browser's own data-less connection errors.
     *
     * @param {string} name - The event name, such as `qr` or `success`.
     * @param {function(object): void} fn - Called with the parsed event data (an empty object when it was not valid JSON).
     */
    function on(name, fn) {
      es.addEventListener(name, function (ev) {
        // A native connection error has no data; only a server-sent event does.
        if (typeof ev.data !== 'string') {
          return;
        }
        let d;
        try {
          d = JSON.parse(ev.data || '{}');
        } catch (e) {
          d = {};
        }
        fn(d);
      });
    }
    on('status', function (d) {
      st = norm(d);
      if (st.state !== 'pairing') {
        qr = null;
      }
      draw();
    });
    on('qr', function (d) {
      qr = { png: d.png, expires: Date.now() + (d.expires_in || 20) * 1000 };
      st.state = 'pairing';
      note = '';
      draw();
    });
    on('success', function () {
      qr = null;
      note = 'Linked. Finishing up...';
      draw();
      closeStream();
      waitConnected();
    });
    on('timeout', function () {
      qr = null;
      st.state = 'disconnected';
      note = 'The code ran out before it was scanned. Press "Pair phone" to get a new one.';
      draw();
      closeStream();
    });
    on('error', function (d) {
      qr = null;
      note = 'Pairing did not work' + (d.message ? ': ' + d.message : '.') + ' Press "Pair phone" to try again.';
      draw();
      closeStream();
      setTimeout(refresh, 500);
    });
    /**
     * Handles a broken event connection. The browser retries by itself, so this only acts when the server closed the stream for good: it stops listening and reads the status again.
     */
    es.onerror = function () {
      // EventSource retries by itself; stop when the server closed it for good.
      if (es && es.readyState === EventSource.CLOSED) {
        closeStream();
        refresh();
      }
    };
  }

  /**
   * After a successful link WhatsApp drops the connection once and reconnects, which takes a few seconds. This keeps asking for the status until it is connected, and gives up with a message after about 30 seconds.
   */
  function waitConnected() {
    let tries = 0;
    (async function poll() {
      tries++;
      try {
        st = norm(await AR.api('GET', '/whatsapp/status'));
      } catch (e) {
        /* retry below */
      }
      if (st.state === 'connected') {
        note = '';
        draw();
        return;
      }
      if (tries >= 30) {
        note = 'Linked, but the connection did not come up yet. Press Reconnect, or reload this page in a minute.';
        draw();
        return;
      }
      setTimeout(poll, 1000);
    })();
  }

  /**
   * Reads the current WhatsApp status, redraws the page, and starts the live stream when a pairing is in progress. Shows an error box with a retry button if the status cannot be read.
   *
   * @async
   * @returns {Promise<void>} Resolves once the page is drawn.
   */
  async function refresh() {
    try {
      st = norm(await AR.api('GET', '/whatsapp/status'));
    } catch (e) {
      AR.show(root, AR.errorBox(e, refresh));
      return;
    }
    draw();
    if (st.state === 'pairing' && !es) {
      openStream();
    }
  }

  /**
   * Runs one action on the WhatsApp link (pair, re-pair, log out, reconnect, cancel) and then updates the page. A pairing that is already running is joined instead of reported as an error.
   *
   * @async
   * @param {string} path - The action name appended to `/whatsapp/`, such as `pair` or `logout`.
   * @param {string} okMsg - A short toast to show on success, or an empty string for none.
   * @param {boolean} stream - True when the action starts pairing, so the live stream must be opened.
   * @returns {Promise<void>} Resolves when the action and the redraw are done.
   */
  async function act(path, okMsg, stream) {
    note = '';
    try {
      await AR.api('POST', '/whatsapp/' + path, {});
      if (okMsg) {
        AR.toast(okMsg);
      }
      if (stream) {
        st.state = 'pairing';
        openStream();
        draw();
      } else {
        refresh();
      }
    } catch (e) {
      if (e.code === 'conflict' && stream) {
        openStream();
        return;
      }
      AR.toast(AR.errText(e), 'bad');
      refresh();
    }
  }

  /**
   * Picks the status badge for the current state, so the person sees the state in words and an icon.
   *
   * @returns {HTMLElement} A badge such as "Connected" or "Needs pairing".
   */
  function badge() {
    switch (st.state) {
      case 'connected':
        return AR.badge('ok', 'Connected');
      case 'pairing':
        return AR.badge('info', 'Waiting for scan');
      case 'logged_out':
        return AR.badge('warn', 'Needs pairing');
      default:
        if (!st.paired) {
          return AR.badge('warn', 'Needs pairing');
        }
        return AR.badge('warn', 'Not connected');
    }
  }

  /**
   * Builds a button for the connection panel.
   *
   * @param {string} text - The label.
   * @param {string} kind - An extra style class such as `primary` or `danger`, or an empty string.
   * @param {function(MouseEvent): (void|Promise<void>)} fn - Called when the button is pressed.
   * @returns {HTMLElement} The button.
   */
  function btn(text, kind, fn) {
    return h('button', { class: 'btn' + (kind ? ' ' + kind : ''), type: 'button', text: text, onclick: fn });
  }

  /**
   * Draws the whole page from the current state: the connection card with the buttons that fit the state, the list of people and groups (or the hint to pair first), and the risk note. The list panel is built once and kept across redraws.
   */
  function draw() {
    clearInterval(tick);
    tick = 0;
    if (st.state === 'connected') {
      note = '';
    } // a pairing message is stale once connected
    const page = h('div', { class: 'stack' });
    const head = h(
      'div',
      { class: 'panel' },
      h('div', { class: 'head-row' }, h('h2', { text: 'Connection' }), badge())
    );
    const actions = h('div', { class: 'row' });

    if (st.state === 'connected') {
      head.appendChild(
        h(
          'p',
          null,
          'Linked to ',
          h('strong', { text: st.phone ? '+' + st.phone.replace(/^\+/, '') : 'your phone' }),
          st.pushName ? ' (' + st.pushName + ')' : '',
          '. Messages can be sent now.'
        )
      );
      actions.appendChild(
        btn('Re-pair with another phone', '', function () {
          act('repair', '', true);
        })
      );
      actions.appendChild(
        btn('Log out', 'danger', async function () {
          if (
            !(await AR.confirm({
              title: 'Log out of WhatsApp?',
              body: 'Alert Relay stops sending to WhatsApp until you pair a phone again. Waiting messages stay queued.',
              ok: 'Log out',
              danger: true
            }))
          ) {
            return;
          }
          act('logout', 'Logged out.', false);
        })
      );
    } else if (st.state === 'pairing') {
      head.appendChild(
        h('p', {
          text: 'On your phone, open WhatsApp, go to Settings, then Linked devices, then Link a device. Point the camera at this code.'
        })
      );
      const box = h('div');
      if (qr && qr.png) {
        const img = h('img', { class: 'qr', alt: 'WhatsApp pairing code. Scan it with your phone.', src: qr.png });
        const count = h('p', { class: 'help' });
        /**
         * Updates the "A fresh code appears in about N seconds" line under the QR code.
         */
        function upd() {
          const s = Math.max(0, Math.round((qr.expires - Date.now()) / 1000));
          count.textContent =
            s > 0
              ? 'A fresh code appears in about ' + s + ' seconds. You do not need to reload.'
              : 'Getting a fresh code...';
        }
        upd();
        tick = setInterval(upd, 1000);
        box.appendChild(img);
        box.appendChild(count);
      } else {
        box.appendChild(h('p', { class: 'muted', text: 'Getting a code...' }));
      }
      head.appendChild(box);
      actions.appendChild(
        btn('Cancel', '', function () {
          closeStream();
          qr = null;
          act('pair/cancel', '', false);
        })
      );
    } else if (st.state === 'logged_out') {
      head.appendChild(
        h(
          'p',
          { class: 'notice bad', role: 'alert' },
          'WhatsApp was unlinked from your phone, so messages cannot be sent. Messages are waiting and go out as soon as you pair again.'
        )
      );
      actions.appendChild(
        btn('Pair phone', 'primary', function () {
          act('pair', '', true);
        })
      );
    } else if (!st.paired) {
      head.appendChild(h('p', { text: 'No phone is linked yet. Pair one to send alerts to WhatsApp.' }));
      actions.appendChild(
        btn('Pair phone', 'primary', function () {
          act('pair', '', true);
        })
      );
    } else {
      const why =
        {
          stream_replaced:
            'WhatsApp is open in another place, which took over the connection. Press Reconnect to use it here again.',
          client_outdated:
            'WhatsApp no longer accepts this version of Alert Relay. Update Alert Relay, then press Reconnect.',
          temporary_ban:
            'WhatsApp has paused this number for a while. Sending resumes by itself. Send less to avoid this.',
          owned_by_other_instance: 'Another copy of Alert Relay is using this WhatsApp link right now.'
        }[st.reason] ||
        'The connection dropped. Alert Relay is trying to reconnect. If it stays like this, press Reconnect.';
      head.appendChild(h('p', { class: 'notice warn' }, why));
      actions.appendChild(
        btn('Reconnect', 'primary', function () {
          act('reconnect', 'Reconnecting...', false);
        })
      );
      actions.appendChild(
        btn('Pair again', '', function () {
          act('repair', '', true);
        })
      );
    }
    if (note) {
      head.appendChild(h('p', { class: 'notice', role: 'status', text: note }));
    }
    if (actions.children.length) {
      head.appendChild(actions);
    }
    page.appendChild(head);

    if (st.state === 'connected') {
      if (!people) {
        people = AR.ui.destPanel({ service: 'whatsapp' });
      } else if (!wasConnected) {
        people.reload();
      }
      page.appendChild(people.el);
    } else {
      page.appendChild(
        h(
          'section',
          { class: 'panel', 'aria-labelledby': 'h-dest' },
          h('h2', { id: 'h-dest', text: 'Your people and groups' }),
          h('p', { class: 'muted', text: 'Pair your phone to see your people and groups.' })
        )
      );
    }
    wasConnected = st.state === 'connected';

    page.appendChild(
      h(
        'aside',
        { class: 'notice warn', 'aria-label': 'Risk note' },
        h(
          'p',
          null,
          h('strong', { text: 'Please read: ' }),
          "WhatsApp doesn't offer an official way to do this. Alert Relay uses an unofficial connection, which WhatsApp's rules may not allow, and the number you link could be blocked."
        ),
        h('p', {
          text: 'Use a separate number if you can, only message people who expect it, and keep the volume low.'
        })
      )
    );
    AR.show(root, page);
  }

  window.addEventListener('pagehide', closeStream);
  refresh();
})();
