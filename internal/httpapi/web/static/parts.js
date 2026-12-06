/**
 * Shared building blocks for the Alert Relay admin pages.
 *
 * @file Used by several pages. It adds `AR.ui` with the form field helpers, the copy box, the safe message bubble, the setup guide, the test message panel, the destination form
 * and the endpoint status summary.
 */
(function () {
  'use strict';
  const AR = window.AR;
  const h = AR.h;
  const ui = {};
  AR.ui = ui;
  let uid = 0;
  /**
   * Makes an element id that is unique on the page, so labels and help text can point at their control.
   *
   * @param {string} p - A short prefix such as `f` or `copy`.
   * @returns {string} The prefix, a dash and a counter, for example `f-3`.
   */
  function nextId(p) {
    uid += 1;
    return p + '-' + uid;
  }

  /* ---------- fields ---------- */
  /**
   * Wraps a form control with its label and optional help text. The `path` is the API field name, so a server
   * error for that field can be shown next to it.
   *
   * @param {object} o - What to build.
   * @param {HTMLElement} o.input - The control (input, select or textarea).
   * @param {string} o.label - The visible label.
   * @param {string} [o.id] - The id for the control; one is made when missing.
   * @param {string} [o.help] - A hint shown under the control.
   * @param {string} [o.path] - The API field path, such as `destination.chat_id`.
   * @returns {FormField} The field wrapper.
   */
  ui.field = function (o) {
    const id = o.id || nextId('f');
    const input = o.input;
    input.id = id;
    const helpId = id + '-help';
    const f = h(
      'div',
      { class: 'field', 'data-path': o.path || '' },
      h('label', { for: id, text: o.label }),
      input,
      o.help ? h('p', { class: 'help', id: helpId, text: o.help }) : null
    );
    if (o.help) {
      input.setAttribute('aria-describedby', helpId);
    }
    return f;
  };
  /**
   * Builds a single-line text field (also used for password and number fields).
   *
   * @param {object} o - What to build.
   * @param {string} o.label - The visible label.
   * @param {string} [o.id] - The control id.
   * @param {string} [o.help] - A hint shown under the control.
   * @param {string} [o.path] - The API field path.
   * @param {string} [o.type] - The input type; `text` by default.
   * @param {string} [o.name] - The control name.
   * @param {string} [o.value] - The starting value.
   * @param {string} [o.placeholder] - Grey example text.
   * @param {string} [o.inputmode] - The on-screen keyboard hint, such as `numeric`.
   * @param {string} [o.min] - The smallest number, for number fields.
   * @param {string} [o.max] - The largest number, for number fields.
   * @param {boolean} [o.required] - True to mark the control as required.
   * @returns {FormField} The field wrapper.
   */
  ui.text = function (o) {
    return ui.field({
      id: o.id,
      label: o.label,
      help: o.help,
      path: o.path,
      input: h('input', {
        type: o.type || 'text',
        name: o.name || '',
        value: o.value || '',
        placeholder: o.placeholder || '',
        autocomplete: 'off',
        spellcheck: 'false',
        autocapitalize: 'none',
        inputmode: o.inputmode,
        min: o.min,
        max: o.max,
        required: o.required
      })
    });
  };
  /**
   * Builds a drop-down field.
   *
   * @param {object} o - What to build.
   * @param {Array<{value: string, label: string}>} o.options - The choices.
   * @param {string} o.label - The visible label.
   * @param {string} [o.value] - The value that starts selected.
   * @param {string} [o.id] - The control id.
   * @param {string} [o.name] - The control name.
   * @param {string} [o.help] - A hint shown under the control.
   * @param {string} [o.path] - The API field path.
   * @returns {FormField} The field wrapper.
   */
  ui.select = function (o) {
    const sel = h(
      'select',
      { name: o.name || '' },
      o.options.map(function (op) {
        return h('option', { value: op.value, text: op.label, selected: String(op.value) === String(o.value) });
      })
    );
    return ui.field({ id: o.id, label: o.label, help: o.help, path: o.path, input: sel });
  };
  /**
   * Finds the real control inside a field wrapper.
   *
   * @param {FormField} field - A field built by `ui.field`, `ui.text` or `ui.select`.
   * @returns {HTMLInputElement|HTMLSelectElement|HTMLTextAreaElement|null} The control, or null if there is none.
   */
  ui.control = function (field) {
    return field.querySelector('input,select,textarea');
  };
  /**
   * Shows an error under a field and marks its control as invalid for screen readers. A closed `Advanced`
   * section around the field is opened so the error cannot stay hidden.
   *
   * @param {FormField} field - The field with the problem.
   * @param {string} msg - The sentence to show.
   */
  ui.setError = function (field, msg) {
    ui.clearError(field);
    field.classList.add('bad');
    const det = field.closest('details');
    if (det) {
      det.open = true;
    }
    const c = ui.control(field);
    const id = (c && c.id ? c.id : nextId('f')) + '-err';
    field.appendChild(h('p', { class: 'field-error', id: id, text: msg }));
    if (c) {
      c.setAttribute('aria-invalid', 'true');
      c.setAttribute('aria-describedby', id);
    }
  };
  /**
   * Removes the error from one field.
   *
   * @param {FormField} field - The field to clean up.
   */
  ui.clearError = function (field) {
    field.classList.remove('bad');
    const e = field.querySelector('.field-error');
    if (e) {
      e.remove();
    }
    const c = ui.control(field);
    if (c) {
      c.removeAttribute('aria-invalid');
    }
  };
  /**
   * Makes typing into any field of a container clear that field's error, with a single listener for the whole form.
   *
   * @param {HTMLElement} container - The form, or any element that holds fields.
   */
  ui.autoClear = function (container) {
    /**
     * Clears the error of the field the person just edited.
     *
     * @param {Event} ev - An input or change event from inside the form.
     */
    const fn = function (ev) {
      const f = ev.target.closest && ev.target.closest('.field');
      if (f && f.classList.contains('bad')) {
        ui.clearError(f);
      }
    };
    container.addEventListener('input', fn);
    container.addEventListener('change', fn);
  };
  /**
   * Removes the errors from every field in a container.
   *
   * @param {HTMLElement} container - The form, or any element that holds fields.
   */
  ui.clearErrors = function (container) {
    container.querySelectorAll('.field').forEach(ui.clearError);
  };
  const REQUIRED = {
    name: 'Give it a name.',
    'destination.chat_id': 'Enter the chat ID where messages should appear.',
    'destination.to': 'Enter the phone number or group that should receive messages.',
    connection_id: 'Pick a Telegram bot, or add a new one.',
    secret: 'Paste the bot token from @BotFather.',
    'auth.username': 'Enter a username (letters and numbers, no colon).',
    'auth.header_name': 'Enter a header name, for example X-Alert-Token.',
    source: 'Choose where the alerts come from.'
  };
  /**
   * Turns a server validation message into a plain sentence that says what to do next.
   *
   * @param {string} path - The API field path the message is about.
   * @param {string} raw - The server's message.
   * @returns {string} A sentence for the person.
   */
  ui.friendly = function (path, raw) {
    const m = String(raw || '');
    const low = m.toLowerCase();
    let r;
    if (/^is required/.test(low)) {
      return REQUIRED[path] || 'This is required.';
    }
    if ((r = low.match(/must be 1 to (\d+) characters/))) {
      return 'Use between 1 and ' + r[1] + ' characters.';
    }
    if (low.indexOf('valid telegram credential') >= 0 || (path === 'secret' && low.indexOf('valid') >= 0)) {
      return "That doesn't look like a bot token. Copy the whole token from @BotFather; it looks like 123456789:AA... .";
    }
    if (path === 'destination.chat_id') {
      if (low.indexOf('non-zero') >= 0 || low.indexOf('numeric') >= 0 || low.indexOf('string or an integer') >= 0) {
        return 'Use the chat number (groups start with -, like -1001234567890) or a public channel name like @mychannel.';
      }
    }
    if (
      path === 'destination.to' &&
      (low.indexOf('valid') >= 0 || low.indexOf('digits') >= 0 || low.indexOf('jid') >= 0)
    ) {
      return 'Use a phone number with the country code, like +4915112345678, or a group ID that ends in @g.us.';
    }
    if (path === 'destination.thread_id') {
      return 'Enter a topic number, or leave it empty.';
    }
    if (low.indexOf('connection not found') >= 0 || low.indexOf('different provider') >= 0) {
      return 'That bot is not available any more. Pick another bot or add a new one.';
    }
    if (low.indexOf('provider disabled') >= 0) {
      return 'This destination is turned off on the server. Pick another one.';
    }
    if (path === 'repeat_suppress_seconds') {
      return 'Pick one of the listed options.';
    }
    if (path === 'auth.header_name') {
      return 'That header name is not allowed. Try something like X-Alert-Token (not Authorization or Host).';
    }
    if (path === 'auth.username') {
      return 'Enter a username without a colon, up to 128 characters.';
    }
    if (path === 'mute_until') {
      return 'Enter a valid date and time, or leave it empty.';
    }
    if (path === 'template') {
      return 'The message text has a mistake: ' + m;
    }
    return AR.cap(m);
  };
  /**
   * Puts server field errors next to their fields and moves focus to the first one.
   *
   * @param {HTMLElement} container - The form that holds the fields.
   * @param {{[key: string]: string}} fields - Field path to server message.
   * @returns {string[]} The messages that matched no field, so the caller can show them elsewhere.
   */
  ui.showErrors = function (container, fields) {
    const rest = [];
    let first = null;
    Object.keys(fields || {}).forEach(function (path) {
      const msg = ui.friendly(path, fields[path]);
      const f = container.querySelector('.field[data-path="' + path + '"]');
      if (f) {
        ui.setError(f, msg);
        if (!first) {
          first = f;
        }
      } else {
        rest.push(msg);
      }
    });
    if (first) {
      const c = ui.control(first);
      if (c) {
        c.focus();
      }
    }
    return rest;
  };

  /**
   * Builds a read-only box with a Copy button for a value such as an address or a secret.
   *
   * @param {string} label - The visible label.
   * @param {string} value - The text to show and copy.
   * @param {object} [opts] - Extra settings.
   * @param {string} [opts.help] - A hint shown under the box.
   * @param {boolean} [opts.primary] - True to style the button as the main action.
   * @param {string} [opts.button] - The button text; `Copy` by default.
   * @returns {HTMLElement} The field.
   */
  ui.copyField = function (label, value, opts) {
    const o = opts || {};
    const id = nextId('copy');
    // A read-only textarea wraps long addresses instead of cutting them off at the edge.
    const input = h('textarea', {
      class: 'copyval',
      id: id,
      value: value,
      readOnly: true,
      rows: String(value).length > 36 ? 2 : 1,
      spellcheck: 'false',
      'aria-describedby': o.help ? id + '-help' : null
    });
    const btn = h('button', {
      class: 'btn' + (o.primary ? ' primary' : ''),
      type: 'button',
      text: o.button || 'Copy',
      /**
       * Copies the box content and lets the button say `Copied`.
       */
      onclick: function () {
        AR.copy(input.value, btn);
      }
    });
    input.addEventListener('focus', function () {
      input.select();
    });
    return h(
      'div',
      { class: 'field' },
      h('label', { for: id, text: label }),
      h('div', { class: 'inline' }, input, btn),
      o.help ? h('p', { class: 'help', id: id + '-help', text: o.help }) : null
    );
  };

  /* ---------- message bubble (safe rendering of Telegram HTML) ---------- */
  const HTML_OK = {
    b: 1,
    strong: 1,
    i: 1,
    em: 1,
    u: 1,
    ins: 1,
    s: 1,
    strike: 1,
    del: 1,
    code: 1,
    pre: 1,
    a: 1,
    blockquote: 1
  };
  /**
   * Copies a parsed Telegram HTML message into a target, keeping only a short list of harmless tags and `http(s)`
   * links. Everything else is dropped but its text is kept, so a message can never inject markup or scripts.
   *
   * @param {Node} node - The parsed source node.
   * @param {Node} out - Where the safe copy is added.
   */
  function walk(node, out) {
    node.childNodes.forEach(function (n) {
      if (n.nodeType === 3) {
        out.appendChild(document.createTextNode(n.nodeValue));
        return;
      }
      if (n.nodeType !== 1) {
        return;
      }
      const tag = n.tagName.toLowerCase();
      if (!HTML_OK[tag]) {
        walk(n, out);
        return;
      }
      const el = document.createElement(tag);
      if (tag === 'a') {
        const href = n.getAttribute('href') || '';
        if (/^https?:\/\//i.test(href)) {
          el.setAttribute('href', href);
          el.setAttribute('rel', 'noopener noreferrer');
          el.setAttribute('target', '_blank');
        }
      }
      walk(n, el);
      out.appendChild(el);
    });
  }
  /**
   * Draws a message the way the chat app would show it, without ever treating the text as markup.
   *
   * @param {string} text - The message text as sent.
   * @param {string} dialect - `telegram_html`, `telegram_markdownv2`, `whatsapp`, or anything else for plain text.
   * @returns {HTMLElement} The message bubble.
   */
  ui.bubble = function (text, dialect) {
    const b = h('div', { class: 'bubble' });
    if (dialect === 'telegram_html') {
      const doc = new DOMParser().parseFromString(String(text || ''), 'text/html');
      walk(doc.body, b);
    } else if (dialect === 'telegram_markdownv2' || dialect === 'whatsapp') {
      AR.mdInto(String(text || ''), dialect === 'telegram_markdownv2', b);
    } else {
      b.textContent = String(text || '');
    }
    return b;
  };

  /**
   * Puts the real secret into a guide text that holds the `<SECRET>` placeholder.
   *
   * @param {string} s - The guide text.
   * @param {string} [secret] - The secret, when it is known.
   * @returns {string} The text with the placeholder replaced, or unchanged without a secret.
   */
  function fill(s, secret) {
    return secret ? String(s).split('<SECRET>').join(secret) : String(s);
  }
  /**
   * Shows the step-by-step setup instructions for the sender of an endpoint (Grafana or Alertmanager), loaded
   * from the server. When the endpoint accepts both, tabs let the person choose.
   *
   * @param {string} endpointId - The endpoint id.
   * @param {object} [opts] - Extra settings.
   * @param {string} [opts.secret] - The secret to write into the steps instead of `<SECRET>`.
   * @returns {HTMLElement} A box that fills in when the instructions arrive.
   */
  ui.guide = function (endpointId, opts) {
    const o = opts || {};
    const box = h('div', { class: 'guide' }, h('p', { class: 'muted', text: 'Loading the instructions...' }));
    AR.api('GET', '/endpoints/' + encodeURIComponent(endpointId) + '/setup')
      .then(function (s) {
        const guides = s.guides || [];
        AR.clear(box);
        if (!guides.length) {
          box.appendChild(
            h('p', {
              class: 'muted',
              text: 'There is no step-by-step guide for this source. Use the address and the secret above.'
            })
          );
          return;
        }
        const body = h('div');
        const tabs = h('div', { class: 'tabs', role: 'group', 'aria-label': 'Choose your tool' });
        /**
         * Shows the guide for one tool: its steps, example files and notes.
         *
         * @param {number} i - The index of the guide to show.
         */
        function pick(i) {
          AR.clear(body);
          const g = guides[i];
          body.appendChild(h('h3', { text: g.title || AR.sourceLabel(g.source) }));
          body.appendChild(
            h(
              'ol',
              { class: 'guide-steps' },
              (g.steps || []).map(function (st) {
                return h('li', { text: fill(st, o.secret) });
              })
            )
          );
          (g.snippets || []).forEach(function (sn) {
            const text = fill(sn.content, o.secret);
            const pre = h('pre', { class: 'code', tabindex: '0' }, h('code', { text: text }));
            const cp = h('button', {
              class: 'btn small',
              type: 'button',
              text: 'Copy',
              /**
               * Copies the example file and lets the button say `Copied`.
               */
              onclick: function () {
                AR.copy(text, cp);
              }
            });
            const fm = String(sn.title || '').match(/\(([^)]+)\)/);
            body.appendChild(
              h(
                'details',
                null,
                h('summary', {
                  text: 'Show example file for advanced setups (' + (fm ? fm[1] : sn.title || 'example') + ')'
                }),
                pre,
                cp
              )
            );
          });
          notesFor(g).forEach(function (n) {
            body.appendChild(h('p', { class: 'help', text: n }));
          });
          Array.prototype.forEach.call(tabs.children, function (b, k) {
            b.setAttribute('aria-pressed', k === i ? 'true' : 'false');
          });
        }
        // Server notes can mention a specific tool. Show a note only under the tool it is about,
        // and say it in plain words.
        /**
         * Picks the server notes that belong to one tool and rewrites the technical ones in plain words.
         *
         * @param {{source: string}} g - The guide being shown.
         * @returns {string[]} The notes to show under it.
         */
        function notesFor(g) {
          const out = [];
          (s.notes || []).forEach(function (n) {
            const low = String(n).toLowerCase();
            const other = guides.some(function (x) {
              return x.source !== g.source && low.indexOf(AR.sourceLabel(x.source).toLowerCase()) >= 0;
            });
            const mine = low.indexOf(AR.sourceLabel(g.source).toLowerCase()) >= 0;
            if (other && !mine) {
              return;
            }
            if (low.indexOf('wrong secret') >= 0) {
              out.push(
                'If the secret is wrong, ' +
                  AR.sourceLabel(g.source) +
                  ' drops that alert and does not try again. Fix the setting and wait for the next alert.'
              );
            } else if (low.indexOf('public_url') >= 0) {
              out.push('If the address above looks wrong, ask whoever runs this server to set its public address.');
            } else {
              out.push(n);
            }
          });
          return out;
        }
        if (guides.length > 1) {
          guides.forEach(function (g, i) {
            tabs.appendChild(
              h('button', {
                type: 'button',
                text: AR.sourceLabel(g.source),
                /**
                 * Switches to the guide for this tab's tool.
                 */
                onclick: function () {
                  pick(i);
                }
              })
            );
          });
          box.appendChild(
            h('p', { class: 'help', text: 'This endpoint accepts both. Choose the tool you are setting up.' })
          );
          box.appendChild(tabs);
        }
        box.appendChild(body);
        pick(0);
        if (!o.secret) {
          box.appendChild(
            h('p', {
              class: 'help',
              text: 'Where you see <SECRET>, type your secret. If you lost it, create a new one above.'
            })
          );
        }
      })
      .catch(function (e) {
        AR.clear(box);
        box.appendChild(AR.errorBox(e));
      });
    return box;
  };

  /**
   * Waits for a while.
   *
   * @param {number} ms - How long, in milliseconds.
   * @returns {Promise<void>} Resolves after the wait.
   */
  function sleep(ms) {
    return new Promise(function (r) {
      setTimeout(r, ms);
    });
  }
  /**
   * Builds the panel that sends a real, marked test message through an endpoint and then tells the person
   * whether it arrived, using the delivery status.
   *
   * @param {string} endpointId - The endpoint to test.
   * @param {object} [opts] - Extra settings.
   * @param {string} [opts.service] - The destination service, used to name it in the messages.
   * @returns {HTMLElement} The panel.
   */
  ui.testPanel = function (endpointId, opts) {
    const o = opts || {};
    const out = h('div', { 'aria-live': 'polite' });
    const btn = h('button', { class: 'btn primary', type: 'button', text: 'Send test message' });
    const svc = AR.serviceLabel(o.service || '');
    /**
     * Shows one status message in the panel, replacing the previous one.
     *
     * @param {string} kind - A notice style: an empty string, `warn`, `ok` or `bad`.
     * @param {string} title - The bold first line.
     * @param {string} [extra] - A second line.
     */
    function say(kind, title, extra) {
      AR.clear(out);
      out.appendChild(
        h(
          'div',
          { class: 'notice ' + kind + ' pop' },
          h('p', null, h('strong', { text: title })),
          extra ? h('p', { text: extra }) : null
        )
      );
    }
    /**
     * Sends the test message and then checks the delivery about once a second, for up to half a minute, until
     * it is delivered, fails or is skipped.
     *
     * @async
     */
    async function run() {
      btn.disabled = true;
      say('', 'Sending a test message...');
      try {
        const r = await AR.api('POST', '/endpoints/' + encodeURIComponent(endpointId) + '/test', {});
        const ids = (r && r.delivery_ids) || [];
        if (!ids.length) {
          say(
            'warn',
            'Nothing was sent.',
            'The test was received, but a mute rule or a setting stopped it from being sent.'
          );
          return;
        }
        for (let i = 0; i < 30; i++) {
          await sleep(i === 0 ? 400 : 1000);
          const d = await AR.api('GET', '/deliveries/' + encodeURIComponent(ids[0]));
          if (d.status === 'delivered') {
            AR.clear(out);
            out.appendChild(
              h(
                'div',
                { class: 'notice ok pop' },
                h(
                  'p',
                  null,
                  h('strong', { text: 'Delivered.' }),
                  ' Check your ' + (svc || 'chat') + ' for the test message.'
                ),
                h('p', null, h('a', { href: '/deliveries/' + encodeURIComponent(d.id), text: 'See the delivery' }))
              )
            );
            return;
          }
          if (d.status === 'dead' || d.status === 'cancelled') {
            AR.clear(out);
            out.appendChild(
              h(
                'div',
                { class: 'notice bad pop', role: 'alert' },
                h('p', null, h('strong', { text: "The test message didn't arrive." })),
                h('p', { text: AR.whyFailed(d) || 'Check the destination and try again.' }),
                h('p', null, h('a', { href: '/deliveries/' + encodeURIComponent(d.id), text: 'See details' }))
              )
            );
            return;
          }
          if (d.status === 'muted' || d.status === 'suppressed') {
            say('warn', 'Nothing was sent.', 'A mute rule matched the test message.');
            return;
          }
          if (i === 3 && (d.last_error || d.last_error_kind)) {
            say('warn', 'Still trying...', AR.whyFailed(d));
          }
        }
        say(
          'warn',
          'This is taking longer than usual.',
          'The message is still on its way. Look at Messages in a minute to see the result.'
        );
      } catch (e) {
        let msg = e.friendly ? e.friendly() : 'Something went wrong.';
        if (e.code === 'conflict' && e.fields && e.fields.service) {
          msg = 'This destination is turned off on the server, so nothing can be sent.';
        }
        AR.clear(out);
        out.appendChild(h('div', { class: 'notice bad', role: 'alert' }, h('p', { text: msg })));
      } finally {
        btn.disabled = false;
        btn.textContent = 'Send test message again';
      }
    }
    btn.addEventListener('click', run);
    return h(
      'div',
      null,
      h('p', { text: 'Send a message right now to check that everything works. It is marked as a test.' }),
      h('div', { class: 'row' }, btn),
      out
    );
  };

  /* ---------- destination form ---------- */
  const PARSE = [
    { value: 'HTML', label: 'Rich text (recommended)' },
    { value: 'MarkdownV2', label: 'Rich text, MarkdownV2 style' },
    { value: 'none', label: 'Plain text' }
  ];
  const NEW_BOT = '__new__';

  /**
   * Describes a destination service on its choice card.
   *
   * @param {{name: string, off?: boolean}} p - A provider from the meta response.
   * @returns {string} One short sentence, or an empty string for a service without a blurb.
   */
  function serviceBlurb(p) {
    if (p.name === 'telegram') {
      return 'Send to a Telegram chat, group or channel.';
    }
    if (p.off) {
      return 'Turn on WhatsApp first.';
    }
    return p.name === 'whatsapp' ? 'Send to a WhatsApp number or group.' : '';
  }

  /**
   * Builds the destination part of the endpoint form: the choice of service, the Telegram bot and chat, the
   * WhatsApp number or group, and any other provider's fields.
   *
   * @param {object} o - What to build.
   * @param {string} [o.service] - Locks the form to one service when set.
   * @param {Endpoint} [o.initial] - An endpoint (or the start of one) whose service, bot and destination fill the form.
   * @param {{state: string}|null} [o.whatsapp] - The WhatsApp link state, used to offer pairing first.
   * @returns {Promise<{el: HTMLElement, root: HTMLElement, service: function(): string, check: function(): {[key: string]: string}, setValue: function(string): void, newBotToken: function(): string, useConnection: function(string): void, get: function(): {service: string, connection_id: string, destination: EndpointDestination}}>} The form element and the functions to read, check and fill it.
   * @throws {ApiError} When the list of providers cannot be loaded.
   */
  ui.destinationForm = async function (o) {
    const meta = await AR.meta();
    let conns;
    try {
      conns = ((await AR.api('GET', '/connections')) || {}).items || [];
    } catch (e) {
      conns = [];
    }
    const init = o.initial || {};
    const dest = init.destination || {};
    // WhatsApp is always offered so people can find it. While it is turned off the card
    // is disabled, because the server refuses to create endpoints for it.
    const waOff = !AR.whatsappEnabled();
    let services = meta.providers.filter(function (p) {
      return p.enabled && p.name !== 'whatsapp';
    });
    if (!services.length) {
      services = [{ name: 'telegram', label: 'Telegram' }];
    }
    services.push({ name: 'whatsapp', label: 'WhatsApp', off: waOff });
    const state = { service: o.service || init.service || services[0].name };
    const el = h('div');
    const parts = h('div');
    let tgConn, tgToken, tgChat, tgMode, tgThread, tgPrev, waTo;
    const connList = conns.filter(function (c) {
      return (c.provider || 'telegram') === 'telegram';
    });
    let generic = {};

    /**
     * Builds the cards where the person chooses Telegram, WhatsApp or another service.
     *
     * @returns {HTMLElement} The fieldset with the cards.
     */
    function choiceCards() {
      return h(
        'fieldset',
        null,
        h('legend', { text: 'Where should the messages go?' }),
        h(
          'div',
          { class: 'choices' },
          services.map(function (p) {
            const r = h('input', {
              type: 'radio',
              name: 'service',
              value: p.name,
              checked: p.name === state.service,
              disabled: !!p.off,
              /**
               * Switches the form to the chosen service and tells the page, so it can redraw its preview.
               */
              onchange: function () {
                state.service = p.name;
                draw();
                el.dispatchEvent(new CustomEvent('servicechange', { bubbles: true }));
              }
            });
            return h(
              'label',
              { class: 'choice' },
              r,
              h(
                'span',
                { class: 'box' },
                h('b', { text: p.label || AR.serviceLabel(p.name) }),
                h('span', { text: serviceBlurb(p) })
              )
            );
          })
        ),
        waOff
          ? h(
              'p',
              { class: 'help', id: 'wa-off-hint' },
              'WhatsApp is switched off on this server. ',
              h('a', { href: '/whatsapp', text: 'See how to turn it on' }),
              '.'
            )
          : null
      );
    }

    /**
     * Draws the Telegram fields: bot, new bot token, chat, message style, topic and link previews.
     */
    function drawTelegram() {
      const opts = connList.map(function (c) {
        return { value: c.id, label: c.name + (c.secret_hint ? ' (ends in ' + c.secret_hint + ')' : '') };
      });
      opts.push({ value: NEW_BOT, label: 'Add a new bot...' });
      let cur = NEW_BOT;
      if (
        init.connection_id &&
        connList.some(function (c) {
          return c.id === init.connection_id;
        })
      ) {
        cur = init.connection_id;
      } else if (connList.length) {
        cur = connList[0].id;
      }
      tgConn = ui.select({
        label: 'Telegram bot',
        path: 'connection_id',
        name: 'connection',
        options: opts,
        value: cur,
        help: 'The bot that posts the messages.'
      });
      tgToken = ui.text({
        label: 'Bot token',
        path: 'secret',
        type: 'password',
        name: 'token',
        placeholder: '123456789:AA...',
        help: 'Open Telegram, message @BotFather, send /newbot, and paste the token it gives you.'
      });
      tgChat = ui.text({
        label: 'Chat ID',
        path: 'destination.chat_id',
        name: 'chat_id',
        value: dest.chat_id || '',
        placeholder: '-1001234567890',
        help: 'Add your bot to the chat first. Use the chat number (groups start with -), or @name for a public channel. See Help if you are not sure.'
      });
      tgMode = ui.select({
        label: 'Message style',
        path: 'destination.parse_mode',
        name: 'parse_mode',
        options: PARSE,
        value: dest.parse_mode || 'HTML'
      });
      tgThread = ui.text({
        label: 'Topic number (optional)',
        path: 'destination.thread_id',
        name: 'thread_id',
        type: 'number',
        inputmode: 'numeric',
        min: '0',
        value: dest.thread_id ? String(dest.thread_id) : '',
        help: 'Only for groups with topics. Leave empty otherwise.'
      });
      tgPrev = h(
        'label',
        { class: 'check' },
        h('input', { type: 'checkbox', name: 'no_preview', checked: !!dest.disable_web_page_preview }),
        h('span', { text: 'Do not show link previews' })
      );
      const tokenWrap = h('div', null, tgToken);
      /**
       * Shows the token field only while `Add a new bot...` is chosen.
       */
      function toggle() {
        tokenWrap.hidden = ui.control(tgConn).value !== NEW_BOT;
      }
      const chooser = ui.destChooser
        ? ui.destChooser({
            service: 'telegram',
            field: tgChat,
            /**
             * Tells the chat chooser which bot is selected.
             *
             * @returns {string} The connection id, or an empty string while a new bot is being added.
             */
            getConnection: function () {
              const c = ui.control(tgConn).value;
              return c === NEW_BOT ? '' : c;
            }
          })
        : null;
      ui.control(tgConn).addEventListener('change', function () {
        toggle();
        if (chooser) {
          chooser.refresh();
        }
      });
      toggle();
      parts.appendChild(tgConn);
      parts.appendChild(tokenWrap);
      parts.appendChild(chooser ? chooser.el : tgChat);
      parts.appendChild(
        h(
          'details',
          null,
          h('summary', { text: 'More Telegram options' }),
          tgMode,
          tgThread,
          h('div', { class: 'field' }, tgPrev)
        )
      );
    }

    /**
     * Draws the WhatsApp number or group field, and a pairing hint when WhatsApp is not linked yet.
     */
    function drawWhatsApp() {
      waTo = ui.text({
        label: 'Phone number or group',
        path: 'destination.to',
        name: 'to',
        value: dest.to || '',
        placeholder: '+4915112345678',
        help: 'A phone number with the country code, like +4915112345678, or a group ID that ends in @g.us.'
      });
      const chooser = ui.destChooser
        ? ui.destChooser({ service: 'whatsapp', field: waTo, whatsapp: o.whatsapp })
        : null;
      parts.appendChild(chooser ? chooser.el : waTo);
      const st = o.whatsapp;
      const state2 = st && (st.state || (st.info && st.info.state));
      if (st && state2 !== 'connected') {
        parts.appendChild(
          h(
            'p',
            { class: 'notice warn' },
            "WhatsApp isn't linked yet. You can create the endpoint now, but messages wait until you ",
            h('a', { href: '/whatsapp', text: 'pair your phone' }),
            '.'
          )
        );
      }
    }

    /**
     * Draws the fields that any other destination provider declares in the meta response.
     */
    function drawGeneric() {
      const p = meta.providers.filter(function (x) {
        return x.name === state.service;
      })[0];
      generic = {};
      ((p && p.fields) || []).forEach(function (f) {
        const v = dest[f.key] !== undefined ? String(dest[f.key]) : f.def || '';
        const node =
          f.type === 'enum'
            ? ui.select({
                label: f.label || f.key,
                path: 'destination.' + f.key,
                options: (f.enum || []).map(function (x) {
                  return { value: x, label: x };
                }),
                value: v,
                help: f.help
              })
            : ui.text({
                label: f.label || f.key,
                path: 'destination.' + f.key,
                value: v,
                help: f.help,
                type: f.type === 'int' ? 'number' : 'text'
              });
        generic[f.key] = { node: node, type: f.type };
        parts.appendChild(node);
      });
    }

    /**
     * Redraws the fields below the service cards for the service that is chosen now.
     */
    function draw() {
      AR.clear(parts);
      if (state.service === 'telegram') {
        drawTelegram();
      } else if (state.service === 'whatsapp') {
        drawWhatsApp();
      } else {
        drawGeneric();
      }
    }
    if (!o.service && services.length > 1) {
      el.appendChild(choiceCards());
    } else if (!o.service) {
      /* a single destination needs no choice */
    }
    el.appendChild(parts);
    draw();

    /**
     * Reads a form field and trims it.
     *
     * @param {FormField} f - A field built by `ui.text` or `ui.select`.
     * @returns {string} The trimmed value.
     */
    function val(f) {
      return ui.control(f).value.trim();
    }
    /**
     * Finds the text field that holds the chat or number for a service.
     *
     * @param {string} service - `telegram` or `whatsapp`.
     * @returns {FormField|null} The field, or null for a service with no such field.
     */
    function fieldFor(service) {
      if (service === 'telegram') {
        return tgChat;
      }
      return service === 'whatsapp' ? waTo : null;
    }
    return {
      el: el,
      /**
       * Tells which service is chosen.
       *
       * @returns {string} The service name, such as `telegram`.
       */
      service: function () {
        return state.service;
      },
      /**
       * Checks the form before anything is sent and finds the fields that are still empty.
       *
       * @returns {{[key: string]: string}} API field path to a sentence; empty when all is well.
       */
      check: function () {
        const errs = {};
        if (state.service === 'telegram') {
          if (val(tgConn) === NEW_BOT && !val(tgToken)) {
            errs.secret = 'Paste the bot token from @BotFather.';
          }
          if (!val(tgChat)) {
            errs['destination.chat_id'] = 'Enter the chat ID where messages should appear.';
          }
        } else if (state.service === 'whatsapp') {
          if (!val(waTo)) {
            errs['destination.to'] = 'Enter the phone number or group that should receive messages.';
          }
        }
        return errs;
      },
      /**
       * Puts a chosen chat or number into the field, as if it was typed.
       *
       * @param {string} v - The chat id or phone number.
       */
      setValue: function (v) {
        const f = fieldFor(state.service);
        if (!f) {
          return;
        }
        const c = ui.control(f);
        c.value = v;
        c.dispatchEvent(new Event('input', { bubbles: true }));
      },
      /**
       * Reads the token of a bot that is being added.
       *
       * @returns {string} The token, or an empty string when an existing bot is used.
       */
      newBotToken: function () {
        return state.service === 'telegram' && val(tgConn) === NEW_BOT ? ui.control(tgToken).value.trim() : '';
      },
      /**
       * Selects a bot in the list, adding it as an option first when it is not there yet.
       *
       * @param {string} id - The connection id.
       */
      useConnection: function (id) {
        if (!tgConn) {
          return;
        }
        const sel = ui.control(tgConn);
        if (
          !Array.prototype.some.call(sel.options, function (op) {
            return op.value === id;
          })
        ) {
          sel.insertBefore(h('option', { value: id, text: 'Your new bot' }), sel.firstChild);
        }
        sel.value = id;
        sel.dispatchEvent(new Event('change'));
      },
      /**
       * Reads the whole form into the shape the API expects.
       *
       * @returns {{service: string, connection_id: string, destination: EndpointDestination}} The service, the bot (empty for a new one) and the destination.
       */
      get: function () {
        const out = { service: state.service, connection_id: '', destination: Object.assign({}, dest) };
        if (state.service === 'telegram') {
          const c = val(tgConn);
          out.connection_id = c === NEW_BOT ? '' : c;
          const d = out.destination;
          d.chat_id = val(tgChat);
          d.parse_mode = val(tgMode);
          const t = parseInt(val(tgThread), 10);
          if (t > 0) {
            d.thread_id = t;
          } else {
            delete d.thread_id;
          }
          d.disable_web_page_preview = tgPrev.querySelector('input').checked;
        } else if (state.service === 'whatsapp') {
          out.destination.to = val(waTo);
        } else {
          Object.keys(generic).forEach(function (k) {
            const v = ui.control(generic[k].node).value;
            out.destination[k] = generic[k].type === 'int' ? parseInt(v, 10) || 0 : v;
          });
        }
        return out;
      },
      root: parts
    };
  };

  /**
   * Works out the one badge, wire colour and next action that describe an endpoint. It uses the server's
   * per-endpoint stats; when they are absent it falls back to the newest delivery the caller knows about.
   *
   * @param {Endpoint} ep - The endpoint.
   * @param {{state: string}|null} wa - The WhatsApp link state, or null when unknown or not relevant.
   * @param {Delivery} [last] - The newest finished delivery, used when the endpoint has no stats.
   * @returns {{kind: string, label: string, wire: string, lastAt?: string, action: {text: string, href: string}}} The badge style and text, the wire style, the time of the last alert and the action link.
   */
  ui.endpointStatus = function (ep, wa, last) {
    const href = '/endpoints/' + encodeURIComponent(ep.id);
    if (!ep.enabled) {
      return { kind: '', label: 'Paused', wire: 'idle', action: { text: 'Turn on', href: href + '#advanced' } };
    }
    if (ep.service === 'whatsapp' && wa && wa.state && wa.state !== 'connected' && wa.state !== 'pairing') {
      return {
        kind: 'warn',
        label: 'Needs pairing',
        wire: 'warn',
        action: { text: 'Pair WhatsApp', href: '/whatsapp' }
      };
    }
    const st = ep.stats;
    let lastStatus,
      lastAt = '',
      hasRequest = false;
    if (st) {
      lastStatus = st.last_delivery_status || '';
      lastAt = st.last_request_at || '';
      hasRequest = !!lastAt;
    } else if (last) {
      lastStatus = last.status;
      lastAt = last.created_at;
      hasRequest = true;
    }
    const failedHref = '/deliveries?endpoint=' + encodeURIComponent(ep.id) + '&status=dead';
    if (lastStatus === 'dead') {
      return {
        kind: 'bad',
        label: 'Last alert failed',
        wire: 'bad',
        lastAt: lastAt,
        action: { text: 'See why', href: failedHref }
      };
    }
    if (lastStatus === 'pending' || lastStatus === 'leased') {
      return { kind: 'info', label: 'Sending', wire: 'ok', lastAt: lastAt, action: { text: 'Open', href: href } };
    }
    if (lastStatus === 'delivered' || hasRequest) {
      return { kind: 'ok', label: 'Working', wire: 'ok', lastAt: lastAt, action: { text: 'Open', href: href } };
    }
    return { kind: 'info', label: 'Waiting for the first alert', wire: 'idle', action: { text: 'Set up', href: href } };
  };
  /**
   * Writes a short sentence about the last 24 hours of an endpoint.
   *
   * @param {Endpoint} ep - The endpoint.
   * @returns {string} For example `Last 24 hours: 3 delivered, 1 failed`, or an empty string when unknown.
   */
  ui.statsLine = function (ep) {
    const st = ep.stats;
    if (!st) {
      return '';
    }
    /**
     * Formats a count, capping big numbers.
     *
     * @param {number} v - The count.
     * @returns {string} The number, or `1000+`.
     */
    function n(v) {
      return v >= 1000 ? '1000+' : String(v);
    }
    const parts = [];
    if (st.delivered_24h) {
      parts.push(n(st.delivered_24h) + ' delivered');
    }
    if (st.dead_24h) {
      parts.push(n(st.dead_24h) + ' failed');
    }
    if (st.pending) {
      parts.push(n(st.pending) + ' waiting');
    }
    return parts.length ? 'Last 24 hours: ' + parts.join(', ') : '';
  };

  ui.sleep = sleep;
})();
