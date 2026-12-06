/**
 * The page for creating an endpoint: a short form (name, sender, destination, Advanced options) that can be prefilled from the address, followed by the copy, set up and test steps on the same page.
 *
 * @file The new endpoint page script.
 */
(function () {
  'use strict';
  const AR = window.AR;
  const h = AR.h;
  const ui = AR.ui;

  const AUTH = [
    { value: 'bearer', label: 'A secret token (simple, recommended)' },
    { value: 'basic', label: 'A username and password' },
    { value: 'header', label: 'A secret in a custom header' }
  ];
  const REPEAT = [
    { value: '0', label: 'Send every message (default)' },
    { value: '300', label: 'Skip repeats within 5 minutes' },
    { value: '900', label: 'Skip repeats within 15 minutes' },
    { value: '3600', label: 'Skip repeats within 1 hour' },
    { value: '86400', label: 'Skip repeats within 1 day' }
  ];

  /**
   * Tells whether a string holds an invisible control character (such as a line break or NUL).
   *
   * @param {string} s - Text taken from the address bar.
   * @returns {boolean} True when any character is below U+0020 or is U+007F.
   */
  function hasControlChar(s) {
    for (let i = 0; i < s.length; i++) {
      const code = s.charCodeAt(i);
      if (code < 0x20 || code === 0x7f) {
        return true;
      }
    }
    return false;
  }

  /**
   * Reads `?service=&to=&connection=` from the address, which the "Send alerts here" links fill in. It trusts nothing: an unknown service drops everything, a long or odd `to` is ignored, and the form itself only accepts a connection the person really has.
   *
   * @returns {{service: string, connection_id: string, destination: EndpointDestination, to: string}|null} What to put in the form, or null when there is nothing valid to prefill.
   */
  function prefill() {
    const q = new URLSearchParams(location.search);
    const svc = (q.get('service') || '').trim();
    if (svc !== 'whatsapp' && svc !== 'telegram') {
      return null;
    }
    if (svc === 'whatsapp' && !AR.whatsappEnabled()) {
      return null;
    }
    let to = (q.get('to') || '').trim();
    if (to.length > 200 || hasControlChar(to)) {
      to = '';
    }
    let destination = {};
    if (to) {
      destination = svc === 'whatsapp' ? { to: to } : { chat_id: to };
    }
    const conn = svc === 'telegram' ? (q.get('connection') || '').trim().slice(0, 100) : '';
    return {
      service: svc,
      connection_id: conn,
      destination: destination,
      to: to
    };
  }

  /**
   * Builds the new-endpoint form and wires it up: the name, the sender kind, the destination, and the Advanced options. It creates a Telegram bot first when a new token was pasted, then the endpoint, then shows the follow-up steps.
   *
   * @async
   * @returns {Promise<void>} Resolves once the form is on the page.
   */
  async function start() {
    const root = AR.root();
    const pf = prefill();
    let wa = null;
    if (AR.whatsappEnabled()) {
      try {
        const s = await AR.api('GET', '/whatsapp/status');
        wa = { state: s.state || (s.info && s.info.state) };
      } catch (e) {
        wa = null;
      }
    }
    const dform = await ui.destinationForm({ whatsapp: wa, initial: pf || undefined });
    const state = { source: 'auto', createdConnection: '' };

    const routeBox = h('div', { class: 'route-preview', 'aria-hidden': 'true' });
    /**
     * Redraws the small picture of sender and destination when either choice changes.
     */
    function drawRoute() {
      AR.clear(routeBox);
      routeBox.appendChild(AR.route(state.source, dform.service(), 'idle', true));
    }

    const name = ui.text({
      label: 'Name',
      path: 'name',
      name: 'name',
      placeholder: 'Production alerts',
      help: 'Anything that helps you recognise this endpoint later.'
    });
    const sourceSet = h(
      'fieldset',
      null,
      h('legend', { text: 'Where do your alerts come from?' }),
      h(
        'div',
        { class: 'choices' },
        ['auto', 'grafana', 'alertmanager'].map(function (k) {
          const r = h('input', {
            type: 'radio',
            name: 'source',
            value: k,
            checked: k === state.source,
            /**
             * Remembers the chosen sender kind and updates the picture.
             */
            onchange: function () {
              state.source = k;
              drawRoute();
            }
          });
          return h(
            'label',
            { class: 'choice' },
            r,
            h(
              'span',
              { class: 'box' },
              h('b', { text: k === 'auto' ? 'Not sure? Auto-detect' : AR.sourceLabel(k) }),
              h('span', { text: AR.SOURCES[k].blurb })
            )
          );
        })
      )
    );

    const authSel = ui.select({
      label: 'How should the sender prove it is allowed?',
      path: 'auth.mode',
      name: 'auth',
      options: AUTH,
      value: 'bearer',
      help: 'Most people keep the default.'
    });
    const userField = ui.text({
      label: 'Username',
      path: 'auth.username',
      name: 'username',
      placeholder: 'grafana',
      help: 'The sender will use this username together with the secret.'
    });
    const headerField = ui.text({
      label: 'Header name',
      path: 'auth.header_name',
      name: 'header_name',
      placeholder: 'X-Alert-Token',
      help: 'The name of the header that carries the secret.'
    });
    const userWrap = h('div', { hidden: true }, userField),
      headerWrap = h('div', { hidden: true }, headerField);
    ui.control(authSel).addEventListener('change', function () {
      const v = ui.control(authSel).value;
      userWrap.hidden = v !== 'basic';
      headerWrap.hidden = v !== 'header';
    });
    const repeat = ui.select({
      label: 'Repeated alerts',
      path: 'repeat_suppress_seconds',
      name: 'repeat',
      options: REPEAT,
      value: '0',
      help: 'Skips an identical alert that arrives again soon after the first one.'
    });

    const general = h('p', { class: 'notice bad', role: 'alert', hidden: true });
    const submit = h('button', { class: 'btn primary', type: 'submit', text: 'Create endpoint' });
    const form = h(
      'form',
      { novalidate: true, 'aria-label': 'New endpoint' },
      h('h1', { text: 'New endpoint' }),
      h('p', { class: 'lede', text: 'Three quick questions. You can change everything later.' }),
      routeBox,
      name,
      sourceSet,
      pf && pf.to
        ? h('p', {
            class: 'notice',
            role: 'status',
            text:
              'Sending to ' +
              AR.destCache.label(pf.service, pf.connection_id, pf.to) +
              '. Give the endpoint a name, then press Create.'
          })
        : null,
      dform.el,
      h(
        'details',
        { class: 'advanced' },
        h('summary', { text: 'Advanced' }),
        h('div', { class: 'adv-section' }, authSel, userWrap, headerWrap, repeat),
        h('p', { class: 'help', text: 'Message text, rules and muting are on the endpoint page after you create it.' })
      ),
      general,
      h('div', { class: 'row actions-bar' }, submit, h('a', { class: 'btn', href: '/endpoints', text: 'Cancel' }))
    );
    ui.autoClear(form);
    dform.el.addEventListener('servicechange', drawRoute);
    drawRoute();
    AR.show(root, form);
    ui.control(name).focus();

    form.addEventListener('submit', async function (ev) {
      ev.preventDefault();
      ui.clearErrors(form);
      general.hidden = true;
      const errs = dform.check();
      const nm = ui.control(name).value.trim();
      if (!nm) {
        errs.name = 'Give it a name, for example "Production alerts".';
      }
      const mode = ui.control(authSel).value;
      if (mode === 'basic' && !ui.control(userField).value.trim()) {
        errs['auth.username'] = 'Enter a username.';
      }
      if (mode === 'header' && !ui.control(headerField).value.trim()) {
        errs['auth.header_name'] = 'Enter the header name.';
      }
      if (Object.keys(errs).length) {
        ui.showErrors(form, errs);
        return;
      }

      submit.disabled = true;
      submit.textContent = 'Creating...';
      try {
        const d = dform.get();
        let connId = d.connection_id || state.createdConnection;
        const token = dform.newBotToken();
        if (d.service === 'telegram' && !connId && token) {
          const c = await AR.api('POST', '/connections', {
            provider: 'telegram',
            name: nm + ' bot',
            secret: token,
            config: {}
          });
          connId = (c.connection && c.connection.id) || c.id;
          state.createdConnection = connId;
        }
        const auth = { mode: mode };
        if (mode === 'basic') {
          auth.username = ui.control(userField).value.trim();
        }
        if (mode === 'header') {
          auth.header_name = ui.control(headerField).value.trim();
        }
        const body = {
          name: nm,
          source: state.source,
          service: d.service,
          destination: d.destination,
          template: '',
          enabled: true,
          auth: auth,
          repeat_suppress_seconds: parseInt(ui.control(repeat).value, 10) || 0,
          timezone: ''
        };
        if (connId) {
          body.connection_id = connId;
        }
        const res = await AR.api('POST', '/endpoints', body);
        done(res.endpoint, res.secret);
      } catch (e) {
        submit.disabled = false;
        submit.textContent = 'Create endpoint';
        const fields = e.fields || {};
        if (fields.secret === undefined && fields.token !== undefined) {
          fields.secret = fields.token;
          delete fields.token;
        }
        const rest = ui.showErrors(form, fields);
        general.textContent = [AR.errText(e)].concat(rest).join(' ');
        general.hidden = false;
      }
    });
  }

  /**
   * Shows the three steps that follow creating an endpoint: copy the address, paste it into Grafana or Alertmanager, and send a test message. The secret is known only here, so it is shown once and never stored.
   *
   * @param {Endpoint} ep - The endpoint that was just created.
   * @param {string} [secret] - The secret of the endpoint, shown only on this page.
   */
  function done(ep, secret) {
    const root = AR.root();
    const routeEl = AR.route(ep.source, ep.service, 'ok', true);
    const steps = h(
      'ol',
      { class: 'steps' },
      h(
        'li',
        null,
        h('h2', { text: 'Copy the address' }),
        h('p', {
          class: 'muted',
          text:
            'This is where ' +
            (ep.source === 'auto' ? 'Grafana or Alertmanager' : AR.sourceLabel(ep.source)) +
            ' will send alerts.'
        }),
        ui.copyField('Address', ep.url, { primary: true }),
        secret
          ? ui.copyField('Secret', secret, {
              help: 'The secret works like a password for this address. It is shown only now, so copy it before you leave this page.'
            })
          : null,
        ep.auth && ep.auth.mode === 'basic' ? ui.copyField('Username', ep.auth.username || '', {}) : null,
        ep.auth && ep.auth.mode === 'header' ? ui.copyField('Header name', ep.auth.header_name || '', {}) : null
      ),
      h('li', null, h('h2', { text: 'Paste it where the alerts come from' }), ui.guide(ep.id, { secret: secret })),
      h('li', null, h('h2', { text: 'Send a test message' }), ui.testPanel(ep.id, { service: ep.service }))
    );
    const page = h(
      'div',
      null,
      h('h1', { text: 'Your endpoint is ready' }),
      h(
        'p',
        { class: 'lede' },
        h('strong', { text: ep.name }),
        ' is saved. Follow these steps to start getting alerts.'
      ),
      routeEl,
      steps,
      h(
        'div',
        { class: 'row' },
        h('a', { class: 'btn primary', href: '/endpoints/' + encodeURIComponent(ep.id), text: "I'm done" }),
        h('a', { class: 'btn', href: '/endpoints', text: 'Back to endpoints' })
      )
    );
    AR.show(root, page);
    window.scrollTo(0, 0);
  }

  start().catch(function (e) {
    AR.show(
      AR.root(),
      AR.errorBox(e, function () {
        location.reload();
      })
    );
  });
})();
