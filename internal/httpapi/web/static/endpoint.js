/**
 * The page of one endpoint: its address, setup guide, test button, latest messages and the Advanced settings, with the destination shown in the main part of the page and changeable in one click.
 *
 * @file The endpoint page script.
 */
(function () {
  'use strict';
  const AR = window.AR;
  const h = AR.h;
  const ui = AR.ui;
  const id = AR.mainId();
  const base = '/endpoints/' + encodeURIComponent(id);

  const REPEAT = [
    { value: '0', label: 'Send every message (default)' },
    { value: '300', label: 'Skip repeats within 5 minutes' },
    { value: '900', label: 'Skip repeats within 15 minutes' },
    { value: '3600', label: 'Skip repeats within 1 hour' },
    { value: '86400', label: 'Skip repeats within 1 day' }
  ];

  /**
   * Builds the visible "Sends to <name> (<kind>)" line with a Change button that opens the list of chats. Picking one saves the new destination at once. Names are looked up after the page is drawn, and a failed lookup is ignored: the raw value stays.
   *
   * @param {Endpoint} ep - The endpoint being shown. It is updated in place after a save.
   * @param {{state: string}|null} wa - The WhatsApp state for a WhatsApp endpoint, or null.
   * @returns {{el: HTMLElement, resolve: function(): void}} The element to place on the page, and a function that looks up the friendly name.
   */
  function destLine(ep, wa) {
    const isWA = ep.service === 'whatsapp',
      isTG = ep.service === 'telegram';
    /**
     * Reads where the endpoint sends to: the Telegram chat id or the WhatsApp number.
     *
     * @returns {string} The stored value, or an empty string when none is set.
     */
    function raw() {
      const d = ep.destination || {};
      return String(d.chat_id || d.to || '');
    }
    const name = h('strong', { class: 'dest-name' });
    const err = h('p', { class: 'notice bad', role: 'alert', hidden: true });
    const change = h('button', {
      class: 'btn small',
      type: 'button',
      text: 'Change',
      'aria-label': 'Change where messages are sent'
    });
    const line = h('p', { class: 'dest-now' }, h('span', { class: 'muted', text: 'Sends to ' }), name, change);
    /**
     * Shows the destination in words: the friendly name and kind when known, otherwise the raw value, or "nowhere yet".
     */
    function draw() {
      name.textContent = raw() ? ui.destLabel(ep) : 'nowhere yet';
    }
    /**
     * Opens the Advanced section and scrolls to it, for the cases the quick Change button cannot handle (typing an id by hand, or choosing a bot).
     */
    function openAdvanced() {
      const adv = document.getElementById('advanced');
      if (adv) {
        adv.open = true;
        adv.scrollIntoView();
      }
    }
    /**
     * Saves a chosen chat or contact as the new destination. Only the destination is sent, with the other destination fields kept (such as the Telegram message style). The button shows Saving then Saved, a toast confirms it, and a rejected save is shown next to the line.
     *
     * @async
     * @param {Destination} it - The chat or contact picked in the list.
     * @returns {Promise<void>} Resolves when the save is finished, successful or not.
     */
    async function save(it) {
      const finish = AR.saving(change);
      let ok = false;
      err.hidden = true;
      const dest = Object.assign({}, ep.destination || {});
      if (isWA) {
        dest.to = it.value;
      } else {
        dest.chat_id = it.value;
      }
      try {
        const res = await AR.api('PATCH', base, { destination: dest });
        Object.assign(ep, res.endpoint || res);
        ok = true;
        draw();
        AR.toast('Saved. Messages now go to ' + ui.destLabel(ep) + '.');
        document.dispatchEvent(new CustomEvent('ar:destination-saved', { detail: { value: it.value } }));
      } catch (e) {
        err.textContent = [AR.errText(e)]
          .concat(
            Object.keys(e.fields || {}).map(function (k) {
              return e.fields[k];
            })
          )
          .join(' ');
        err.hidden = false;
      } finally {
        finish(ok);
        change.focus();
      }
    }
    change.addEventListener('click', function () {
      err.hidden = true;
      if (isTG && !ep.connection_id) {
        err.textContent = 'This endpoint has no Telegram bot yet. Pick one under Advanced first.';
        err.hidden = false;
        openAdvanced();
        return;
      }
      ui.destinationPicker({
        service: ep.service,
        connectionId: isTG ? ep.connection_id : '',
        onPick: save,
        onType: openAdvanced
      });
    });
    draw();
    return {
      el: h('div', null, line, err),
      /**
       * Looks up the friendly name of the stored destination, once, after the page is drawn. It asks only when the name is not known already, only when WhatsApp is connected (or the Telegram bot is known), and ignores any failure.
       */
      resolve: function () {
        const v = raw();
        if (!v || AR.destCache.get(ep.service, ep.connection_id || '', v)) {
          return;
        }
        const p = new URLSearchParams();
        p.set('service', ep.service);
        if (isWA) {
          if (!(wa && wa.state === 'connected')) {
            return;
          }
        } else {
          if (!ep.connection_id) {
            return;
          }
          p.set('connection_id', ep.connection_id);
        }
        AR.api('GET', '/destinations?' + p.toString())
          .then(function (r) {
            AR.destCache.remember(ep.service, ep.connection_id || '', (r && r.items) || []);
            draw();
          })
          .catch(function () {
            /* the raw value stays; nothing to tell the person */
          });
      }
    };
  }

  /**
   * Loads the endpoint, its latest messages and, for WhatsApp, the link state, then draws the page. A failed load shows an error box with a retry button.
   *
   * @async
   * @returns {Promise<void>} Resolves once the page is drawn.
   */
  async function load() {
    const root = AR.root();
    try {
      const r = await AR.api('GET', base);
      const ep = r.endpoint || r;
      const dl = await AR.api('GET', '/deliveries?endpoint_id=' + encodeURIComponent(id) + '&limit=5').catch(
        function () {
          return { items: [] };
        }
      );
      const recent = (dl && dl.items) || [];
      let wa = null;
      if (ep.service === 'whatsapp' && AR.whatsappEnabled()) {
        try {
          const s = await AR.api('GET', '/whatsapp/status');
          wa = { state: s.state || (s.info && s.info.state) || '' };
        } catch (e) {
          wa = null;
        }
      }
      render(root, ep, recent, wa);
    } catch (e) {
      AR.show(root, AR.errorBox(e, load));
    }
  }

  /**
   * Draws the whole endpoint page: the address and secret, the setup guide, the test button, the latest messages, and the Advanced settings.
   *
   * @param {HTMLElement} root - The element that receives the page.
   * @param {Endpoint} ep - The endpoint.
   * @param {Delivery[]} recent - Its latest few deliveries.
   * @param {{state: string}|null} wa - The WhatsApp state for a WhatsApp endpoint, or null.
   */
  function render(root, ep, recent, wa) {
    document.title = ep.name + ' - Alert Relay';
    const last = recent.filter(function (d) {
      return d.status === 'dead' || d.status === 'delivered';
    })[0];
    const b = ui.endpointStatus(ep, wa, last);
    const page = h('div', { class: 'stack' });
    const dline = ep.service === 'whatsapp' || ep.service === 'telegram' ? destLine(ep, wa) : null;

    let destNode = null;
    if (dline) {
      destNode = dline.el;
    } else if (ui.destLabel(ep)) {
      destNode = h('p', { class: 'muted small', text: 'Sends to ' + ui.destLabel(ep) });
    }
    page.appendChild(
      h(
        'div',
        null,
        h('div', { class: 'head-row' }, h('h1', { text: ep.name }), AR.badge(b.kind, b.label)),
        AR.route(ep.source, ep.service, b.wire, true),
        destNode,
        b.lastAt || AR.ui.statsLine(ep)
          ? h('p', {
              class: 'muted small',
              text: [b.lastAt ? 'Last alert ' + AR.ago(b.lastAt) + '.' : '', AR.ui.statsLine(ep)]
                .filter(Boolean)
                .join(' ')
            })
          : null
      )
    );
    if (ep.service === 'whatsapp' && wa && wa.state && wa.state !== 'connected') {
      page.appendChild(
        h(
          'p',
          { class: 'notice warn' },
          "WhatsApp isn't connected, so messages wait. ",
          h('a', { href: '/whatsapp', text: 'Pair your phone' }),
          '.'
        )
      );
    }
    if (!ep.enabled) {
      page.appendChild(
        h(
          'p',
          { class: 'notice warn' },
          'This endpoint is turned off. Senders get an error and nothing is delivered. ',
          h('a', {
            href: '#advanced',
            text: 'Open Advanced to turn it on',
            /**
             * Opens the Advanced section instead of following the link, so the "turn it on" button is a click away.
             *
             * @param {MouseEvent} ev - The click.
             */
            onclick: function (ev) {
              ev.preventDefault();
              const adv = document.getElementById('advanced');
              if (adv) {
                adv.open = true;
                adv.scrollIntoView();
              }
            }
          }),
          '.'
        )
      );
    }

    /* Address and secret */
    const secretBox = h('div');
    const guideHost = h('div');
    /**
     * Shows the setup guide for the sender, with the secret filled in when it is known.
     *
     * @param {string} secret - The secret to put into the examples, or an empty string to show a placeholder.
     */
    function showGuide(secret) {
      AR.clear(guideHost);
      guideHost.appendChild(ui.guide(ep.id, { secret: secret }));
    }
    /**
     * Draws the secret area: a hint of the current secret, a notice and a button when an old secret is still valid, and the button that creates a new one.
     */
    function secretPart() {
      AR.clear(secretBox);
      const kids = [
        h('p', {
          class: 'muted',
          text: ep.secret_hint
            ? 'Secret: ends in ' + ep.secret_hint + '. For safety it is never shown again.'
            : 'The secret is never shown again.'
        })
      ];
      if (ep.previous_secret_expires_at) {
        kids.push(
          h(
            'p',
            { class: 'notice warn' },
            'The old secret still works until ' + AR.when(ep.previous_secret_expires_at) + '. ',
            h('button', {
              class: 'btn small',
              type: 'button',
              text: 'Stop the old secret now',
              /**
               * Ends the grace period of the old secret right away.
               *
               * @async
               * @returns {Promise<void>} Resolves when the call is done; a failure is shown as a toast.
               */
              onclick: async function () {
                try {
                  await AR.api('POST', base + '/secret/finish-rotation', {});
                  ep.previous_secret_expires_at = null;
                  AR.toast('The old secret no longer works.');
                  secretPart();
                } catch (e) {
                  AR.toast(AR.errText(e), 'bad');
                }
              }
            })
          )
        );
      }
      kids.push(
        h('button', {
          class: 'btn',
          type: 'button',
          text: 'Create a new secret',
          /**
           * Asks for confirmation, then creates a new secret and shows it once, together with a refreshed setup guide. The old secret keeps working for a day.
           *
           * @async
           * @returns {Promise<void>} Resolves when the call is done; a failure is shown as a toast.
           */
          onclick: async function () {
            const ok = await AR.confirm({
              title: 'Create a new secret?',
              body: 'The old secret keeps working for 1 day, so you have time to paste the new one into Grafana or Alertmanager.',
              ok: 'Create new secret'
            });
            if (!ok) {
              return;
            }
            try {
              const res = await AR.api('POST', base + '/secret/rotate', { grace_seconds: 86400 });
              ep.previous_secret_expires_at = res.previous_expires_at || null;
              AR.clear(secretBox);
              secretBox.appendChild(
                h(
                  'div',
                  { class: 'pop' },
                  ui.copyField('Your new secret', res.secret, {
                    primary: true,
                    help: 'Copy it now. It is shown only once.'
                  })
                )
              );
              if (ep.previous_secret_expires_at) {
                secretBox.appendChild(
                  h('p', {
                    class: 'help',
                    text: 'The old secret still works until ' + AR.when(ep.previous_secret_expires_at) + '.'
                  })
                );
              }
              showGuide(res.secret);
              if (guideDetails) {
                guideDetails.open = true;
              }
            } catch (e) {
              AR.toast(AR.errText(e), 'bad');
            }
          }
        })
      );
      kids.forEach(function (k) {
        secretBox.appendChild(k);
      });
    }
    secretPart();
    page.appendChild(
      h(
        'section',
        { class: 'panel', 'aria-labelledby': 'h-addr' },
        h('h2', { id: 'h-addr', text: 'Your address' }),
        ui.copyField('Address', ep.url, {
          primary: true,
          help:
            'Paste this where ' +
            (ep.source === 'auto'
              ? 'your alerts are sent from'
              : AR.sourceLabel(ep.source) + ' asks for a webhook URL') +
            '.'
        }),
        secretBox
      )
    );

    /* Guide */
    const guideDetails = h(
      'details',
      { open: ep.stats ? !ep.stats.last_request_at : !recent.length },
      h('summary', {
        text: 'How to set up ' + (ep.source === 'auto' ? 'Grafana or Alertmanager' : AR.sourceLabel(ep.source))
      }),
      guideHost
    );
    showGuide('');
    page.appendChild(h('section', { class: 'panel' }, guideDetails));

    /* Test */
    page.appendChild(
      h(
        'section',
        { class: 'panel', 'aria-labelledby': 'h-test' },
        h('h2', { id: 'h-test', text: 'Send a test message' }),
        ep.enabled
          ? ui.testPanel(ep.id, { service: ep.service })
          : h('p', { class: 'muted', text: 'Turn this endpoint on first, then you can send a test message.' })
      )
    );

    /* Latest messages */
    const latest = h(
      'section',
      { class: 'panel', 'aria-labelledby': 'h-last' },
      h('h2', { id: 'h-last', text: 'Latest messages' })
    );
    if (!recent.length) {
      latest.appendChild(
        h('p', { class: 'muted', text: 'Nothing yet. Messages show up here as soon as the first alert arrives.' })
      );
    } else {
      latest.appendChild(h('div', { class: 'table-wrap' }, ui.messagesTable(recent, { caption: 'Latest messages' })));
      latest.appendChild(
        h('a', {
          class: 'more-link',
          href: '/deliveries?endpoint=' + encodeURIComponent(ep.id),
          text: 'See all messages for this endpoint'
        })
      );
    }
    page.appendChild(latest);

    page.appendChild(advanced(ep));
    AR.show(root, page);
    if (dline) {
      dline.resolve();
    }
    if (
      location.hash === '#message' ||
      location.hash === '#advanced' ||
      new URLSearchParams(location.search).get('sample_request')
    ) {
      const adv = document.getElementById('advanced');
      if (adv) {
        adv.open = true;
        adv.scrollIntoView();
      }
    }
  }

  /**
   * Builds the Advanced section: name, sender and destination, message text, tags, skipping repeats, muting and rules, and turning the endpoint off or deleting it.
   *
   * @param {Endpoint} ep - The endpoint. It is updated in place after saves.
   * @returns {HTMLElement} The details element.
   */
  function advanced(ep) {
    const det = h('details', { class: 'advanced', id: 'advanced' }, h('summary', { text: 'Advanced' }));

    /* Basics */
    const basics = h(
      'div',
      { class: 'adv-section' },
      h('h3', { text: 'Name, source and destination' }),
      h('p', { class: 'muted', text: 'Loading...' })
    );
    /**
     * Builds the form for the name, the sender and the destination, and saves it. A new Telegram token creates a bot first. A save shows Saving then Saved and a toast, and a rejected save is shown next to the field.
     *
     * @async
     * @returns {Promise<void>} Resolves once the form is on the page.
     */
    async function drawBasics() {
      let wa = null;
      if (ep.service === 'whatsapp' && AR.whatsappEnabled()) {
        try {
          const s = await AR.api('GET', '/whatsapp/status');
          wa = { state: s.state };
        } catch (e) {
          wa = null;
        }
      }
      const dform = await ui.destinationForm({ service: ep.service, initial: ep, whatsapp: wa });
      // Changing the destination at the top of the page keeps this form in step.
      document.addEventListener('ar:destination-saved', function (ev) {
        dform.setValue(ev.detail.value);
      });
      const name = ui.text({ label: 'Name', path: 'name', name: 'name', value: ep.name });
      const src = ui.select({
        label: 'Where do the alerts come from?',
        path: 'source',
        name: 'source',
        value: ep.source,
        options: ['auto', 'grafana', 'alertmanager'].map(function (k) {
          return { value: k, label: k === 'auto' ? 'Auto-detect' : AR.sourceLabel(k) };
        })
      });
      const err = h('p', { class: 'notice bad', role: 'alert', hidden: true });
      const save = h('button', { class: 'btn primary', type: 'submit', text: 'Save changes' });
      const form = h(
        'form',
        { novalidate: true },
        name,
        src,
        h('h3', { text: 'Destination: ' + AR.serviceLabel(ep.service) }),
        dform.el,
        err,
        save
      );
      ui.autoClear(form);
      form.addEventListener('submit', async function (ev) {
        ev.preventDefault();
        ui.clearErrors(form);
        err.hidden = true;
        const errs = dform.check();
        if (!ui.control(name).value.trim()) {
          errs.name = 'Give it a name.';
        }
        if (Object.keys(errs).length) {
          ui.showErrors(form, errs);
          return;
        }
        const finish = AR.saving(save);
        let ok = false;
        try {
          const d = dform.get();
          let connId = d.connection_id;
          const token = dform.newBotToken();
          if (ep.service === 'telegram' && !connId && token) {
            const c = await AR.api('POST', '/connections', {
              provider: 'telegram',
              name: ui.control(name).value.trim() + ' bot',
              secret: token,
              config: {}
            });
            connId = (c.connection && c.connection.id) || c.id;
          }
          const body = {
            name: ui.control(name).value.trim(),
            source: ui.control(src).value,
            destination: d.destination
          };
          if (connId) {
            body.connection_id = connId;
          }
          const res = await AR.api('PATCH', base, body);
          Object.assign(ep, res.endpoint || res);
          AR.toast('Saved.');
          ok = true;
        } catch (e) {
          const rest = ui.showErrors(form, e.fields || {});
          err.textContent = [AR.errText(e)].concat(rest).join(' ');
          err.hidden = false;
        } finally {
          finish(ok);
        }
      });
      AR.clear(basics);
      basics.appendChild(h('h3', { text: 'Name, source and destination' }));
      basics.appendChild(form);
    }
    drawBasics().catch(function (e) {
      AR.clear(basics);
      basics.appendChild(AR.errorBox(e, drawBasics));
    });
    det.appendChild(basics);

    /* Message text */
    const msg = h(
      'div',
      { class: 'adv-section', id: 'message' },
      h('h3', { text: 'Message text' }),
      h('p', { class: 'muted', text: 'Change how each message looks. The preview updates as you type.' })
    );
    msg.appendChild(ui.templateEditor(ep, {}));
    det.appendChild(msg);

    /* Tags */
    det.appendChild(h('div', { class: 'adv-section', id: 'tags' }, h('h3', { text: 'Tags' }), ui.tagsEditor(ep)));

    /* Repeated alerts */
    const rep = ui.select({
      label: 'Skip repeats',
      path: 'repeat_suppress_seconds',
      name: 'repeat',
      value: String(ep.repeat_suppress_seconds || 0),
      options: REPEAT.concat(
        REPEAT.some(function (o) {
          return o.value === String(ep.repeat_suppress_seconds || 0);
        })
          ? []
          : [
              {
                value: String(ep.repeat_suppress_seconds),
                label: 'Skip repeats within ' + Math.round(ep.repeat_suppress_seconds / 60) + ' minutes'
              }
            ]
      ),
      help: 'Skips an identical alert that arrives again soon after the first one.'
    });
    const limErr = h('p', { class: 'notice bad', role: 'alert', hidden: true });
    const limSave = h('button', { class: 'btn primary', type: 'submit', text: 'Save' });
    const limForm = h('form', { novalidate: true }, rep, limErr, limSave);
    limForm.addEventListener('submit', async function (ev) {
      ev.preventDefault();
      ui.clearErrors(limForm);
      limErr.hidden = true;
      const finish = AR.saving(limSave);
      let ok = false;
      try {
        const res = await AR.api('PATCH', base, { repeat_suppress_seconds: parseInt(ui.control(rep).value, 10) || 0 });
        Object.assign(ep, res.endpoint || res);
        AR.toast('Saved.');
        ok = true;
      } catch (e) {
        const rest = ui.showErrors(limForm, e.fields || {});
        limErr.textContent = [AR.errText(e)].concat(rest).join(' ');
        limErr.hidden = false;
      } finally {
        finish(ok);
      }
    });
    det.appendChild(h('div', { class: 'adv-section' }, h('h3', { text: 'Repeated alerts' }), limForm));

    /* Muting and rules */
    det.appendChild(h('div', { class: 'adv-section' }, h('h3', { text: 'Muting and rules' }), ui.rulesEditor(ep)));

    /* On/off and delete */
    const power = h('button', {
      class: 'btn',
      type: 'button',
      text: ep.enabled ? 'Turn this endpoint off' : 'Turn this endpoint on'
    });
    power.addEventListener('click', async function () {
      try {
        await AR.api('PATCH', base, { enabled: !ep.enabled });
        location.reload();
      } catch (e) {
        AR.toast(AR.errText(e), 'bad');
      }
    });
    const del = h('button', { class: 'btn danger', type: 'button', text: 'Delete this endpoint' });
    del.addEventListener('click', async function () {
      const ok = await AR.confirm({
        title: 'Delete "' + ep.name + '"?',
        body: 'Grafana or Alertmanager will get an error when they send alerts here. This cannot be undone.',
        ok: 'Delete endpoint',
        danger: true
      });
      if (!ok) {
        return;
      }
      try {
        await AR.api('DELETE', base);
        location.href = '/endpoints';
      } catch (e) {
        AR.toast(AR.errText(e), 'bad');
      }
    });
    det.appendChild(
      h(
        'div',
        { class: 'adv-section' },
        h('h3', { text: 'Turn off or delete' }),
        h('p', {
          class: 'help',
          text: 'While an endpoint is off, senders get an error and nothing is delivered. To pause alerts without errors, use "Mute all alerts" above.'
        }),
        h('div', { class: 'row' }, power, del)
      )
    );
    return det;
  }

  load();
})();
