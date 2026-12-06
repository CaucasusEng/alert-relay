/**
 * The Settings page: the list of Telegram bots with their checks, the WhatsApp state, the server status and the
 * sign-out button. It builds three panels and puts them on the page once.
 *
 * @file Settings page script.
 */
(function () {
  'use strict';
  const AR = window.AR;
  const h = AR.h;
  const ui = AR.ui;

  /**
   * Turns a number of seconds into a rough, friendly length of time, such as `3 hours`.
   *
   * @param {number} seconds - The length of time in seconds. Negative values count as zero.
   * @returns {string} A short phrase in minutes, hours or days.
   */
  function dur(seconds) {
    const sec = Math.max(0, Math.round(seconds));
    if (sec < 90) {
      return 'a minute or less';
    }
    if (sec < 5400) {
      return Math.round(sec / 60) + ' minutes';
    }
    if (sec < 172800) {
      return Math.round(sec / 3600) + ' hours';
    }
    return Math.round(sec / 86400) + ' days';
  }
  /**
   * Reads the first of several possible number fields, because different server versions name them differently.
   *
   * @param {{[key: string]: *}|null|undefined} o - The object to read from.
   * @param {string[]} keys - Field names to try, in order.
   * @returns {number|null} The first value that is a number, or null when there is none.
   */
  function num(o, keys) {
    for (let i = 0; i < keys.length; i++) {
      if (o && typeof o[keys[i]] === 'number') {
        return o[keys[i]];
      }
    }
    return null;
  }

  /* ---------- WhatsApp ---------- */
  /**
   * Builds the WhatsApp line of the Connections panel: a badge with the current state and one button that leads
   * to the WhatsApp page. The state is filled in once the status request answers.
   *
   * @returns {HTMLElement} The row element.
   */
  function whatsappRow() {
    const badgeBox = h('span', null, AR.badge('', 'Checking...'));
    const detail = h('span', { class: 'muted', text: '' });
    const row = h(
      'div',
      { class: 'wa-row', id: 'whatsapp-row' },
      h('h3', { text: 'WhatsApp' }),
      h(
        'div',
        { class: 'head-row' },
        h('div', null, badgeBox, ' ', detail),
        h('a', {
          class: 'btn small',
          href: '/whatsapp',
          text: AR.whatsappEnabled() ? 'Open WhatsApp' : 'How to turn it on'
        })
      )
    );
    /**
     * Replaces the badge and the small text next to it.
     *
     * @param {string} kind - The badge colour: `ok`, `info`, `warn`, `bad` or an empty string.
     * @param {string} label - The badge text.
     * @param {string} [more] - A short sentence shown after the badge.
     * @returns {void}
     */
    function show(kind, label, more) {
      AR.clear(badgeBox);
      badgeBox.appendChild(AR.badge(kind, label));
      detail.textContent = more || '';
    }
    if (!AR.whatsappEnabled()) {
      show('', 'Turned off', 'Sending to WhatsApp is switched off on this server.');
      return row;
    }
    AR.api('GET', '/whatsapp/status')
      .then(function (r) {
        const info = r.info || {};
        const state = r.state || info.state || '';
        const paired = info.paired !== undefined ? info.paired : r.paired;
        const phone = info.phone || r.phone || '';
        if (state === 'connected') {
          show('ok', 'Connected', phone ? '+' + String(phone).replace(/^[+]/, '') : '');
        } else if (state === 'pairing') {
          show('info', 'Waiting for scan', 'Open the WhatsApp page to finish.');
        } else if (state === 'logged_out' || paired === false || paired === 'false') {
          show('warn', 'Needs pairing', 'No phone is linked yet.');
        } else {
          show('warn', 'Not connected', 'Trying to reconnect.');
        }
      })
      .catch(function () {
        show('warn', 'Unknown', 'Could not read the state. Open the WhatsApp page.');
      });
    return row;
  }

  /* ---------- Telegram bots ---------- */
  /**
   * Builds the Connections panel: the WhatsApp row, the list of Telegram bots and the form that adds a bot.
   *
   * @returns {HTMLElement} The panel section.
   */
  function bots() {
    const sec = h(
      'section',
      { class: 'panel', id: 'bots', 'aria-labelledby': 'h-bots' },
      h('h2', { id: 'h-bots', text: 'Connections' }),
      h('p', { class: 'muted', text: 'Where your alerts are sent to.' }),
      whatsappRow(),
      h('h3', { text: 'Telegram bots' }),
      h('p', {
        class: 'muted',
        text: 'Bots are the Telegram accounts that post your alerts. Create one by messaging @BotFather in Telegram.'
      })
    );
    const listBox = h('div');
    sec.appendChild(listBox);

    /**
     * Reads the saved Telegram bots and draws them with their actions, or shows a retry box if the request fails.
     *
     * @async
     * @returns {Promise<void>} Resolves when the list is drawn.
     */
    async function load() {
      try {
        const r = await AR.api('GET', '/connections');
        const items = ((r && r.items) || []).filter(function (c) {
          return !c.provider || c.provider === 'telegram';
        });
        AR.clear(listBox);
        if (!items.length) {
          listBox.appendChild(
            h('p', {
              class: 'muted',
              text: 'You have no bots yet. Add one below, or add it while you create an endpoint.'
            })
          );
        } else {
          const ul = h('ul', { class: 'list' });
          items.forEach(function (c) {
            const res = h('span', { class: 'help', 'aria-live': 'polite' });
            ul.appendChild(
              h(
                'li',
                null,
                h(
                  'div',
                  null,
                  h('strong', { text: c.name }),
                  c.secret_hint ? h('span', { class: 'muted', text: ' (token ends in ' + c.secret_hint + ')' }) : null,
                  ' ',
                  res
                ),
                h(
                  'div',
                  { class: 'row' },
                  h('button', {
                    class: 'btn small',
                    type: 'button',
                    text: 'See chats this bot can reach',
                    'aria-label': 'See chats this bot can reach: ' + c.name,
                    /**
                     * Opens the list of chats this bot can reach, for looking things up and copying ids (nothing is chosen).
                     *
                     * @returns {void}
                     */
                    onclick: function () {
                      AR.ui.destinationPicker({
                        service: 'telegram',
                        connectionId: c.id,
                        browse: true,
                        /**
                         * Does nothing: the browse list has no choosing step, but the picker expects a handler.
                         *
                         * @returns {void}
                         */
                        onPick: function () {
                          /* browse mode has no pick */
                        }
                      });
                    }
                  }),
                  h('button', {
                    class: 'btn small',
                    type: 'button',
                    text: 'Check',
                    'aria-label': 'Check bot ' + c.name,
                    /**
                     * Asks Telegram whether the saved token still works and shows the answer next to the bot name.
                     *
                     * @async
                     * @param {Event} ev - The click event; its target is the Check button, which is disabled while waiting.
                     * @returns {Promise<void>} Resolves when the answer is shown.
                     */
                    onclick: async function (ev) {
                      ev.target.disabled = true;
                      res.textContent = 'Checking...';
                      try {
                        const v = await AR.api('POST', '/connections/' + encodeURIComponent(c.id) + '/verify', {});
                        res.textContent = v.ok
                          ? 'Works' + (v.info ? ': ' + v.info : '')
                          : 'Telegram did not accept this token. Replace it.';
                      } catch (e) {
                        res.textContent = AR.errText(e);
                      } finally {
                        ev.target.disabled = false;
                      }
                    }
                  }),
                  h('button', {
                    class: 'btn small',
                    type: 'button',
                    text: 'Replace token',
                    'aria-label': 'Replace token of ' + c.name,
                    /**
                     * Opens the dialog for replacing this bot's token.
                     *
                     * @returns {void}
                     */
                    onclick: function () {
                      replaceToken(c, load);
                    }
                  }),
                  h('button', {
                    class: 'btn small danger',
                    type: 'button',
                    text: 'Delete',
                    'aria-label': 'Delete bot ' + c.name,
                    /**
                     * Asks for confirmation naming the bot, then deletes it and reloads the list.
                     *
                     * @async
                     * @returns {Promise<void>} Resolves when the bot is deleted or the person cancelled.
                     */
                    onclick: async function () {
                      if (
                        !(await AR.confirm({
                          title: 'Delete "' + c.name + '"?',
                          body: 'Endpoints that use this bot stop working until you pick another one.',
                          ok: 'Delete bot',
                          danger: true
                        }))
                      ) {
                        return;
                      }
                      try {
                        await AR.api('DELETE', '/connections/' + encodeURIComponent(c.id));
                        AR.toast('Bot deleted.');
                        load();
                      } catch (e) {
                        AR.toast(
                          e.code === 'conflict'
                            ? 'Some endpoints still use this bot. Change their bot first, then delete it.'
                            : AR.errText(e),
                          'bad'
                        );
                      }
                    }
                  })
                )
              )
            );
          });
          listBox.appendChild(ul);
        }
      } catch (e) {
        AR.clear(listBox);
        listBox.appendChild(AR.errorBox(e, load));
      }
    }

    const name = ui.text({
      label: 'Bot name',
      path: 'name',
      name: 'name',
      placeholder: 'Ops bot',
      help: 'Only for you, to tell bots apart.'
    });
    const tok = ui.text({
      label: 'Bot token',
      path: 'secret',
      type: 'password',
      name: 'token',
      placeholder: '123456789:AA...',
      help: 'The long text @BotFather gives you.'
    });
    const err = h('p', { class: 'notice bad', role: 'alert', hidden: true });
    const add = h('button', { class: 'btn primary', type: 'submit', text: 'Add bot' });
    const form = h('form', { novalidate: true }, h('h4', { text: 'Add a bot' }), name, tok, err, add);
    form.addEventListener('submit', async function (ev) {
      ev.preventDefault();
      ui.clearErrors(form);
      err.hidden = true;
      const errs = {};
      if (!ui.control(name).value.trim()) {
        errs.name = 'Give the bot a name.';
      }
      if (!ui.control(tok).value.trim()) {
        errs.secret = 'Paste the bot token.';
      }
      if (Object.keys(errs).length) {
        ui.showErrors(form, errs);
        return;
      }
      add.disabled = true;
      try {
        await AR.api('POST', '/connections', {
          provider: 'telegram',
          name: ui.control(name).value.trim(),
          secret: ui.control(tok).value.trim(),
          config: {}
        });
        ui.control(name).value = '';
        ui.control(tok).value = '';
        AR.toast('Bot added.');
        load();
      } catch (e) {
        const rest = ui.showErrors(form, e.fields || {});
        err.textContent = [AR.errText(e)].concat(rest).join(' ');
        err.hidden = false;
      } finally {
        add.disabled = false;
      }
    });
    ui.autoClear(form);
    sec.appendChild(form);
    load();
    return sec;
  }

  /**
   * Opens a dialog where the person pastes a new token for an existing bot.
   *
   * @param {Connection} c - The bot to change.
   * @param {function(): void} done - Called after the new token was saved, so the caller can refresh its list.
   * @returns {void}
   */
  function replaceToken(c, done) {
    const dlg = h('dialog', { 'aria-labelledby': 'rt-title' });
    const tok = ui.text({
      label: 'New bot token',
      path: 'secret',
      type: 'password',
      name: 'token',
      placeholder: '123456789:AA...'
    });
    const err = h('p', { class: 'notice bad', role: 'alert', hidden: true });
    const form = h(
      'form',
      { novalidate: true },
      h('h2', { id: 'rt-title', text: 'Replace the token of "' + c.name + '"' }),
      tok,
      err,
      h(
        'div',
        { class: 'row end' },
        h('button', {
          class: 'btn',
          type: 'button',
          text: 'Cancel',
          /**
           * Closes and removes the dialog without saving.
           *
           * @returns {void}
           */
          onclick: function () {
            dlg.close();
            dlg.remove();
          }
        }),
        h('button', { class: 'btn primary', type: 'submit', text: 'Replace token' })
      )
    );
    form.addEventListener('submit', async function (ev) {
      ev.preventDefault();
      ui.clearErrors(form);
      err.hidden = true;
      const v = ui.control(tok).value.trim();
      if (!v) {
        ui.showErrors(form, { secret: 'Paste the new token.' });
        return;
      }
      try {
        await AR.api('PUT', '/connections/' + encodeURIComponent(c.id) + '/secret', { secret: v });
        dlg.close();
        dlg.remove();
        AR.toast('Token replaced.');
        done();
      } catch (e) {
        const rest = ui.showErrors(form, e.fields || {});
        err.textContent = [AR.errText(e)].concat(rest).join(' ');
        err.hidden = false;
      }
    });
    dlg.appendChild(form);
    dlg.addEventListener('close', function () {
      dlg.remove();
    });
    document.body.appendChild(dlg);
    dlg.showModal();
    ui.control(tok).focus();
  }

  /* ---------- status ---------- */
  /**
   * Builds the Server status panel: version, uptime, queue sizes and how long received alerts are kept.
   *
   * @returns {HTMLElement} The panel section. It fills itself in when the status request answers.
   */
  function status() {
    const sec = h(
      'section',
      { class: 'panel', id: 'status', 'aria-labelledby': 'h-status' },
      h('h2', { id: 'h-status', text: 'Server status' })
    );
    const body = h('div', null, h('p', { class: 'muted', text: 'Loading...' }));
    sec.appendChild(body);
    // Received alert bodies are stored by default; say so, with the retention when the server tells us.
    const keep = h('p', {
      class: 'help',
      id: 'payload-note',
      text: 'Received alert bodies are kept for a few days so you can look at them. They can contain private details.'
    });
    sec.appendChild(keep);
    AR.api('GET', '/system/status')
      .then(function (s) {
        const q = s.queue || {};
        const pending = num(q, ['pending', 'depth', 'queued']);
        const dead = num(q, ['dead', 'failed']);
        const up = num(s, ['uptime_seconds', 'uptime']);
        const kv = h('dl', { class: 'kv' });
        /**
         * Adds one label and value to the status list, skipping values that are missing.
         *
         * @param {string} k - The label.
         * @param {*} v - The value; null, undefined and an empty string are skipped.
         * @returns {void}
         */
        function row(k, v) {
          if (v !== null && v !== undefined && v !== '') {
            kv.appendChild(h('dt', { text: k }));
            kv.appendChild(h('dd', { text: String(v) }));
          }
        }
        row('Version', s.version || (s.build && s.build.version));
        row('Running for', up === null ? '' : dur(up));
        row('Messages waiting', pending);
        row('Messages that failed', dead);
        const be = q.backend;
        if (be && be.driver === 'redis') {
          row(
            'Queue backend',
            be.up
              ? 'Redis (working)'
              : 'Redis is not reachable, using the database instead' + (be.detail ? ' (' + be.detail + ')' : '')
          );
        }
        let hrs = num(s.retention || {}, ['payloads_hours']);
        if (hrs === null) {
          const secs = num(s.retention || {}, ['payloads_seconds']);
          if (secs !== null) {
            hrs = Math.round(secs / 3600);
          }
        }
        if (hrs !== null && hrs > 0) {
          keep.textContent =
            'Received alert bodies are kept for ' +
            (hrs % 24 === 0 ? hrs / 24 + (hrs === 24 ? ' day' : ' days') : hrs + (hrs === 1 ? ' hour' : ' hours')) +
            ' so you can look at them. They can contain private details.';
        }
        AR.clear(body);
        body.appendChild(kv);
        if (dead > 0) {
          body.appendChild(h('p', null, h('a', { href: '/deliveries?status=dead', text: 'See the failed messages' })));
        }
      })
      .catch(function (e) {
        AR.clear(body);
        body.appendChild(AR.errorBox(e));
      });
    return sec;
  }

  /**
   * Builds the Your account panel with the signed-in user name and the Sign out button.
   *
   * @returns {HTMLElement} The panel section.
   */
  function account() {
    const who = h('span', { class: 'muted', text: '' });
    AR.session().then(
      function (s) {
        who.textContent = s.username ? 'Signed in as ' + s.username + '. ' : '';
      },
      function () {
        /* redirected */
      }
    );
    return h(
      'section',
      { class: 'panel', 'aria-labelledby': 'h-acct' },
      h('h2', { id: 'h-acct', text: 'Your account' }),
      h('p', null, who),
      h('button', { class: 'btn', type: 'button', text: 'Sign out', onclick: AR.signOut })
    );
  }

  const page = h('div', null, bots(), status(), account());
  AR.show(AR.root(), page);
  if (location.hash) {
    const t = document.getElementById(location.hash.slice(1));
    if (t) {
      t.scrollIntoView();
    }
  }
})();
