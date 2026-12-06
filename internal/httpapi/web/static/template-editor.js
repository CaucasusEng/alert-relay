/**
 * The message text editor shown in the Advanced section of an endpoint page. It offers starter texts, a text box
 * with live checks (mistakes in red, hints in amber, each with its line), a preview of the finished message for an
 * example alert, and saving. It adds `ui.templateEditor`.
 *
 * @file Message text editor script.
 */
(function () {
  'use strict';
  const AR = window.AR;
  const h = AR.h;
  const ui = AR.ui;

  const WARN = {
    no_more_ref:
      'If a message has too many alerts, the extra ones are cut off. A short note saying how many were left out is added for you.',
    nesting_deep: 'This text has loops inside loops. Messages can get long and hard to read.',
    deep_nesting: 'This text has loops inside loops. Messages can get long and hard to read.',
    raw_on_data: 'Some alert text is inserted without being made safe. It can break the formatting.'
  };
  const HIDDEN_WARN = { unused_compact: true };
  const KEY_WARN = { unknown_label: true, unknown_annotation: true, unknown_tag: true };

  /**
   * Turns the server's "line 3: message" error text into a line number and a plain-language message.
   * The message is reworded when it only repeats an internal field name.
   *
   * @param {string} [text] - The error text from the server.
   * @returns {{line: number, message: string}} The line (0 when unknown) and the message.
   */
  function splitError(text) {
    const m = /^line (\d+):\s*(.*)$/.exec(text || '');
    const out = m ? { line: parseInt(m[1], 10), message: m[2] } : { line: 0, message: text || '' };
    out.message = out.message.replace(
      /can't evaluate field (\w+) in type [\w.]+\.?/,
      'There is no "$1" in the alert data.'
    );
    return out;
  }

  /**
   * Accepts the several shapes the list of example alerts can arrive in and makes one list for the dropdown.
   *
   * @param {Array|{items?: Array}|{[source: string]: string[]}} r - The answer of the samples request.
   * @returns {Array<{value: string, source: string, label: string}>} One entry per example, with the value to send back and a readable label.
   */
  function normSamples(r) {
    const arr = Array.isArray(r) ? r : (r && r.items) || [];
    if (!arr.length && r && typeof r === 'object') {
      Object.keys(r).forEach(function (src) {
        if (Array.isArray(r[src])) {
          r[src].forEach(function (n) {
            arr.push(typeof n === 'string' ? { source: src, name: n } : Object.assign({ source: src }, n));
          });
        }
      });
    }
    return arr.map(function (x) {
      let value, src, nm;
      if (typeof x === 'string') {
        value = x;
        src = x.split('/')[0];
        nm = x.split('/').slice(1).join('/') || x;
      } else {
        nm = x.name || x.fixture || '';
        src = x.source || (nm.indexOf('/') > 0 ? nm.split('/')[0] : '');
        value = x.id || (nm.indexOf('/') >= 0 ? nm : src + '/' + nm);
        if (nm.indexOf('/') >= 0) {
          nm = nm.split('/').slice(1).join('/');
        }
      }
      return { value: value, source: src, label: AR.sourceLabel(src) + ': ' + nm.replace(/_/g, ' ') };
    });
  }

  /**
   * Picks the message text out of a templates answer, which may be a plain string or an object.
   *
   * @param {string|{template?: string, text?: string, content?: string}} r - The answer of the default-template request.
   * @returns {string} The text, or an empty string when there is none.
   */
  function templateText(r) {
    if (typeof r === 'string') {
      return r;
    }
    return (r && (r.template || r.text || r.content)) || '';
  }

  /**
   * Builds the whole editor and starts loading its examples and starter texts in the background.
   *
   * @param {Endpoint} ep - The endpoint whose message text is edited.
   * @param {object} [opts] - Options.
   * @param {function(object): void} [opts.onSaved] - Called with the saved endpoint after a successful save.
   * @returns {HTMLElement} The editor element.
   */
  ui.templateEditor = function (ep, opts) {
    const o = opts || {};
    const root = h('div');
    const area = h('textarea', { id: 'tpl-text', spellcheck: 'false', 'aria-describedby': 'tpl-help', rows: '12' });
    const sampleSel = h('select', { id: 'tpl-sample' });
    const out = h('div', { 'aria-live': 'polite' });
    const errBox = h('p', { class: 'notice bad', role: 'alert', hidden: true });
    const diagErrors = h('div', { class: 'notice bad diag', id: 'tpl-errors', role: 'alert', hidden: true });
    const diagWarns = h('div', { class: 'notice warn diag', id: 'tpl-warnings', hidden: true });
    const diagNote = h('p', { class: 'notice diag-note', id: 'tpl-note', hidden: true });
    const startSel = h('select', { id: 'tpl-start', 'aria-describedby': 'tpl-start-help' });
    const startHelp = h('p', { class: 'help', id: 'tpl-start-help', text: '' });
    const startField = h(
      'div',
      { class: 'field', hidden: true },
      h('label', { for: 'tpl-start', text: 'Start from' }),
      startSel,
      startHelp
    );
    let starters = [];
    let baseline = '';
    let hasErrors = false;
    const saveBtn = h('button', { class: 'btn primary', type: 'button', text: 'Save message text' });
    const stdBtn = h('button', { class: 'btn', type: 'button', text: 'Use the standard message' });
    let stdText = null;
    let seq = 0,
      checkSeq = 0,
      timer = 0,
      samples = [];
    const requestId = new URLSearchParams(location.search).get('sample_request') || '';

    /**
     * Works out which kind of sender the chosen example alert belongs to, falling back to the endpoint's source.
     *
     * @returns {string} `grafana` or `alertmanager`.
     */
    function effectiveSource() {
      const v = sampleSel.value;
      const s = samples.filter(function (x) {
        return x.value === v;
      })[0];
      if (s && s.source) {
        return s.source;
      }
      return ep.source === 'auto' ? 'alertmanager' : ep.source;
    }
    /**
     * Fetches the built-in message text for this endpoint's service and the current example's sender.
     *
     * @async
     * @returns {Promise<string>} The standard text.
     * @throws {ApiError} When the server cannot give the default text.
     */
    async function loadDefault() {
      const r = await AR.api(
        'GET',
        '/templates/default?service=' +
          encodeURIComponent(ep.service) +
          '&source=' +
          encodeURIComponent(effectiveSource())
      );
      return templateText(r);
    }

    /**
     * Draws the preview: one message bubble per message the example would produce, with its length meter and notes.
     *
     * @param {{messages?: Array<object>}} r - The answer of the preview request.
     * @returns {void}
     */
    function renderPreview(r) {
      AR.clear(out);
      const msgs = (r && r.messages) || [];
      if (!msgs.length) {
        out.appendChild(h('p', { class: 'muted', text: 'No message would be sent for this example.' }));
        return;
      }
      msgs.forEach(function (m) {
        const box = h('div', { class: 'stack' });
        if (msgs.length > 1) {
          box.appendChild(h('h3', { text: m.rule_name || 'Message' }));
        }
        if (m.action === 'mute') {
          box.appendChild(h('p', { class: 'muted', text: 'This example would be muted, so nothing is sent.' }));
          out.appendChild(box);
          return;
        }
        box.appendChild(ui.bubble(m.text, m.dialect));
        if (m.max_len) {
          box.appendChild(
            h(
              'div',
              null,
              h('meter', {
                min: '0',
                max: String(m.max_len),
                value: String(m.visible_len || 0),
                'aria-label': 'Message length'
              }),
              h('p', { class: 'help', text: (m.visible_len || 0) + ' of ' + m.max_len + ' characters.' })
            )
          );
        }
        if (m.hidden > 0 || m.truncated) {
          box.appendChild(
            h('p', {
              class: 'help',
              text: 'This example is long, so ' + AR.plural(m.hidden || 0, 'alert') + ' were left out to fit.'
            })
          );
        }
        if (m.fallback) {
          box.appendChild(
            h('p', {
              class: 'notice warn',
              text: "The text couldn't be used for this example, so a basic message is shown instead."
            })
          );
        }
        out.appendChild(box);
      });
    }

    /**
     * Asks the server what the current text would produce for the chosen example, and shows it. A newer request
     * makes an older, slower answer to be ignored.
     *
     * @async
     * @returns {Promise<void>} Resolves when the preview or its error is shown.
     */
    async function preview() {
      const mine = ++seq;
      const text = area.value;
      const body = { service: ep.service, destination: ep.destination || {}, source: ep.source || 'auto' };
      if (text.trim()) {
        body.template = text;
        body.endpoint_id = ep.id;
      }
      if (sampleSel.value === '__request__' && requestId) {
        body.request_id = requestId;
      } else if (sampleSel.value && sampleSel.value !== '__request__') {
        body.sample = sampleSel.value;
      } else {
        out.textContent = 'Pick an example alert to see a preview.';
        return;
      }
      try {
        const r = await AR.api('POST', '/preview', body);
        if (mine !== seq) {
          return;
        }
        errBox.hidden = true;
        renderPreview(r);
      } catch (e) {
        if (mine !== seq) {
          return;
        }
        AR.clear(out);
        if (e.code === 'template_error') {
          errBox.hidden = true; // the mistake is listed under the text box
        } else if (e.code === 'rate_limited') {
          out.appendChild(
            h('p', {
              class: 'muted',
              text: 'Too many previews in a short time. The preview will work again in a moment.'
            })
          );
        } else {
          errBox.textContent = AR.errText(e);
          errBox.hidden = false;
        }
      }
    }

    /* ---- checks: errors (red) and warnings (amber), each with its line ---- */
    /**
     * Finds where a line of the text box starts and ends, so it can be selected.
     *
     * @param {number} n - The line number, counting from 1.
     * @returns {{start: number, end: number}} Character positions in the text box value.
     */
    function lineRange(n) {
      const lines = area.value.split('\n');
      let start = 0;
      for (let i = 0; i < n - 1 && i < lines.length; i++) {
        start += lines[i].length + 1;
      }
      return { start: start, end: start + (lines[n - 1] || '').length };
    }
    /**
     * Puts the cursor in the text box and selects a whole line, so the person sees what a hint is about.
     *
     * @param {number} n - The line number, counting from 1.
     * @returns {void}
     */
    function goLine(n) {
      const r = lineRange(n);
      area.focus();
      area.setSelectionRange(r.start, r.end);
    }
    /**
     * Swaps a misspelled name for the suggested one, near the reported position, then checks the text again.
     *
     * @param {Warning} w - A hint that carries the wrong name (`key`) and the suggestion (`suggest`).
     * @returns {void}
     */
    function applyFix(w) {
      const text = area.value;
      const r = lineRange(w.line || 1);
      const from = Math.max(r.start, r.start + (w.column || 1) - 3);
      let at = text.indexOf(w.key, from);
      if (at < 0 || at > r.end) {
        at = text.slice(r.start, r.end).indexOf(w.key) >= 0 ? r.start + text.slice(r.start, r.end).indexOf(w.key) : -1;
      }
      if (at < 0) {
        AR.toast('Could not find "' + w.key + '" in the text. Change it by hand.', 'bad');
        return;
      }
      area.value = text.slice(0, at) + w.suggest + text.slice(at + w.key.length);
      area.focus();
      area.setSelectionRange(at, at + w.suggest.length);
      run();
    }
    /**
     * Builds one line of the mistakes or hints list: a "Line N" button, the message, and a fix button when a
     * one-click fix is known.
     *
     * @param {Warning|{line: number, message: string, code: string}} w - The mistake or hint.
     * @param {function(Warning): void|null} onFix - Called when the fix button is pressed, or null to offer none.
     * @returns {HTMLElement} The list item.
     */
    function diagItem(w, onFix) {
      const li = h('li');
      if (w.line) {
        li.appendChild(
          h('button', {
            class: 'linkbtn',
            type: 'button',
            text: 'Line ' + w.line,
            'aria-label': 'Go to line ' + w.line,
            /**
             * Jumps to the line this item is about.
             *
             * @returns {void}
             */
            onclick: function () {
              goLine(w.line);
            }
          })
        );
      }
      li.appendChild(h('span', { class: 'diag-msg', text: (w.line ? ' ' : '') + (WARN[w.code] || w.message) }));
      if (onFix && w.suggest && w.key) {
        li.appendChild(
          h('button', {
            class: 'btn small',
            type: 'button',
            text: 'Use "' + w.suggest + '"',
            /**
             * Applies the suggested name.
             *
             * @returns {void}
             */
            onclick: function () {
              onFix(w);
            }
          })
        );
      }
      return li;
    }
    /**
     * Shows the red mistakes and amber hints under the text box, and turns the Save button off while there is a mistake.
     *
     * @param {Array<{line: number, message: string, code: string}>} errors - Mistakes that block saving.
     * @param {Warning[]} warnings - Hints that do not block saving.
     * @param {string} note - A neutral note shown below, or an empty string.
     * @returns {void}
     */
    function showDiag(errors, warnings, note) {
      AR.clear(diagErrors);
      AR.clear(diagWarns);
      hasErrors = errors.length > 0;
      diagErrors.hidden = !hasErrors;
      if (hasErrors) {
        diagErrors.appendChild(
          h(
            'p',
            null,
            h('strong', {
              text:
                errors.length === 1
                  ? 'There is a mistake. Fix it before saving.'
                  : 'There are mistakes. Fix them before saving.'
            })
          )
        );
        diagErrors.appendChild(
          h(
            'ul',
            null,
            errors.map(function (w) {
              return diagItem(w, null);
            })
          )
        );
      }
      diagWarns.hidden = !warnings.length;
      if (warnings.length) {
        diagWarns.appendChild(h('p', null, h('strong', { text: 'Worth a look. You can still save.' })));
        diagWarns.appendChild(
          h(
            'ul',
            null,
            warnings.map(function (w) {
              return diagItem(w, applyFix);
            })
          )
        );
      }
      diagNote.hidden = !note;
      diagNote.textContent = note || '';
      saveBtn.disabled = hasErrors;
      if (hasErrors) {
        saveBtn.setAttribute('aria-describedby', 'tpl-errors');
      } else {
        saveBtn.removeAttribute('aria-describedby');
      }
    }
    /**
     * Asks the server to check the current text and shows what it finds. A newer check makes an older answer be ignored.
     *
     * @async
     * @returns {Promise<void>} Resolves when the findings are shown.
     */
    async function check() {
      const mine = ++checkSeq;
      const text = area.value;
      if (!text.trim()) {
        showDiag([], [], '');
        return;
      }
      try {
        const r = await AR.api('POST', '/templates/validate', {
          template: text,
          endpoint_id: ep.id,
          source: ep.source || 'auto'
        });
        if (mine !== checkSeq) {
          return;
        }
        const warns = [];
        let note = '';
        ((r && r.warnings) || []).forEach(function (w) {
          if (HIDDEN_WARN[w.code]) {
            return;
          }
          if (w.code === 'keys_unchecked') {
            note = w.message;
            return;
          }
          warns.push(w);
        });
        // Mistakes in a name we do not know about come first; they are the ones people can fix with one click.
        warns.sort(function (a, b) {
          return (KEY_WARN[b.code] ? 1 : 0) - (KEY_WARN[a.code] ? 1 : 0) || (a.line || 0) - (b.line || 0);
        });
        showDiag([], warns, note);
      } catch (e) {
        if (mine !== checkSeq) {
          return;
        }
        if (e.code === 'template_error') {
          const se = splitError(e.fields && e.fields.template ? e.fields.template : e.serverMessage);
          showDiag([{ line: se.line, message: se.message || 'The text has a mistake.', code: 'error' }], [], '');
        } else if (e.code !== 'rate_limited') {
          showDiag([], [], '');
        }
      }
    }
    /**
     * Refreshes the preview and the checks right now.
     *
     * @returns {void}
     */
    function run() {
      clearTimeout(timer);
      preview();
      check();
    }
    /**
     * Refreshes the preview and the checks shortly after the person stops typing.
     *
     * @returns {void}
     */
    function later() {
      clearTimeout(timer);
      timer = setTimeout(run, 450);
    }
    document.addEventListener('ar:tags-saved', function () {
      if (root.isConnected) {
        check();
      }
    });

    /**
     * Decides whether it is fine to overwrite the text box. If the person changed the text since it was last filled in
     * for them, it asks first.
     *
     * @async
     * @param {string} what - What is about to replace the text, for the question, such as `the standard message`.
     * @returns {Promise<boolean>} True when the text may be replaced.
     */
    async function mayReplace(what) {
      if (area.value.trim() === '' || area.value === baseline) {
        return true;
      }
      return AR.confirm({
        title: 'Replace your text?',
        body:
          'You changed the message text. Using ' +
          what +
          ' replaces it. Your changes are lost unless you save them first.',
        ok: 'Replace my text'
      });
    }
    /**
     * Puts a text in the box as the new starting point and refreshes the preview and checks.
     *
     * @param {string} t - The new message text.
     * @returns {void}
     */
    function setText(t) {
      area.value = t;
      baseline = t;
      run();
    }

    area.addEventListener('input', later);
    sampleSel.addEventListener('change', preview);
    stdBtn.addEventListener('click', async function () {
      try {
        const t = await loadDefault();
        if (!(await mayReplace('the standard message'))) {
          return;
        }
        stdText = t;
        startSel.value = '';
        startHelp.textContent = '';
        setText(t);
      } catch (e) {
        AR.toast(AR.errText(e), 'bad');
      }
    });
    startSel.addEventListener('change', async function () {
      const st = starters.filter(function (x) {
        return x.id === startSel.value;
      })[0];
      if (!st) {
        startHelp.textContent = '';
        return;
      }
      if (!(await mayReplace('the "' + st.name + '" message'))) {
        startSel.value = '';
        startHelp.textContent = '';
        return;
      }
      startHelp.textContent = st.description || '';
      setText(st.template);
    });
    saveBtn.addEventListener('click', async function () {
      if (hasErrors) {
        return;
      }
      const finish = AR.saving(saveBtn);
      let ok = false;
      try {
        if (stdText === null) {
          try {
            stdText = await loadDefault();
          } catch (e) {
            stdText = null;
          }
        }
        const text = area.value;
        const send = text.trim() === '' || (stdText !== null && text.trim() === stdText.trim()) ? '' : text;
        const saved = await AR.api('PATCH', '/endpoints/' + encodeURIComponent(ep.id), { template: send });
        ep.template = send;
        ok = true;
        errBox.hidden = true;
        baseline = text;
        const nWarn = ((saved && saved.warnings) || []).filter(function (w) {
          return KEY_WARN[w.code];
        }).length;
        AR.toast(
          send === ''
            ? 'Saved. This endpoint uses the standard message.'
            : 'Message text saved.' +
                (nWarn ? ' ' + AR.plural(nWarn, 'name') + ' to check, listed under the text.' : '')
        );
        if (o.onSaved) {
          o.onSaved(saved);
        }
      } catch (e) {
        const line = e.code === 'template_error' && e.fields && e.fields.template;
        errBox.textContent = line ? 'There is a mistake in the text: ' + line : AR.errText(e);
        errBox.hidden = false;
      } finally {
        finish(ok);
        saveBtn.disabled = hasErrors;
      }
    });

    root.appendChild(startField);
    root.appendChild(
      h(
        'div',
        { class: 'field' },
        h('label', { for: 'tpl-text', text: 'Text of each message' }),
        area,
        h('p', {
          class: 'help',
          id: 'tpl-help',
          text: 'Words in double curly braces, like {{.Title}}, are replaced with details from the alert. Press "Use the standard message" to see how the built-in one works.'
        })
      )
    );
    root.appendChild(diagErrors);
    root.appendChild(diagWarns);
    root.appendChild(diagNote);
    root.appendChild(errBox);
    root.appendChild(h('div', { class: 'row' }, saveBtn, stdBtn));
    root.appendChild(
      h(
        'div',
        { class: 'field adv-section' },
        h('label', { for: 'tpl-sample', text: 'Preview with this example alert' }),
        sampleSel
      )
    );
    root.appendChild(out);

    (async function init() {
      try {
        const sr = await AR.api('GET', '/samples');
        samples = normSamples(sr);
      } catch (e) {
        samples = [];
      }
      let rel = samples.filter(function (s) {
        return ep.source === 'auto' || s.source === ep.source;
      });
      if (!rel.length) {
        rel = samples;
      }
      if (requestId) {
        sampleSel.appendChild(
          h('option', { value: '__request__', text: 'An alert you received earlier', selected: true })
        );
      }
      rel.forEach(function (s) {
        sampleSel.appendChild(h('option', { value: s.value, text: s.label }));
      });
      if (!rel.length && !requestId) {
        sampleSel.appendChild(h('option', { value: '', text: 'No example alerts available' }));
      }
      if (ep.template) {
        area.value = ep.template;
      } else {
        try {
          stdText = await loadDefault();
          area.value = stdText;
        } catch (e) {
          area.value = '';
        }
      }
      if (ep.template) {
        try {
          stdText = await loadDefault();
        } catch (e) {
          stdText = null;
        }
      }
      baseline = area.value;
      try {
        const meta = await AR.meta();
        const prov =
          ((meta.raw || {}).providers || []).filter(function (p) {
            return p.name === ep.service;
          })[0] || {};
        const st = prov.starter_templates || {};
        starters = st[ep.source] || st[effectiveSource()] || st.auto || [];
      } catch (e) {
        starters = [];
      }
      if (starters.length) {
        startSel.appendChild(h('option', { value: '', text: 'Pick a starting point...' }));
        starters.forEach(function (x) {
          startSel.appendChild(h('option', { value: x.id, text: x.name }));
        });
        startField.hidden = false;
      }
      run();
    })();
    return root;
  };
})();
