/**
 * The tags editor shown in the Advanced section of an endpoint page. Tags are short name=value labels that go with
 * every alert; this file lets the person edit them with live checks, see the address and header forms that carry
 * them, and save them. It adds `ui.tagsEditor`.
 *
 * @file Tags editor script.
 */
(function () {
  'use strict';
  const AR = window.AR;
  const h = AR.h;
  const ui = AR.ui;

  const MAX_TAGS = 20;
  const NAME_RE = /^[a-z][a-z0-9_]{0,31}$/;
  const MAX_VALUE = 128;
  /* Names that look like credentials are refused by the server, so they never end up in chat messages. */
  const RESERVED = [
    'secret',
    'token',
    'key',
    'password',
    'passwd',
    'auth',
    'authorization',
    'api_key',
    'apikey',
    'signature'
  ];
  const HEADER_PREFIX = 'X-Alert-Relay-Tag-';

  /**
   * Removes control characters and spaces from a tag value, the same way the server does, so what the person sees
   * is what gets stored.
   *
   * @param {string} v - The value as typed.
   * @returns {string} The cleaned value.
   */
  function cleanValue(v) {
    let out = '';
    for (const ch of String(v)) {
      const code = ch.codePointAt(0);
      const isControl = code <= 0x1f || (code >= 0x7f && code <= 0x9f);
      if (!isControl && !/\s/.test(ch) && code !== 0xa0) {
        out += ch;
      }
    }
    return out;
  }

  /**
   * Checks a tag name against the rules the server enforces.
   *
   * @param {string} n - The tag name, already trimmed and in lower case.
   * @returns {string} A plain sentence saying what is wrong, or an empty string when the name can be used.
   */
  function checkName(n) {
    if (!NAME_RE.test(n)) {
      return 'Start with a letter, then use only small letters, numbers and _ (up to 32 characters).';
    }
    if (RESERVED.indexOf(n) >= 0) {
      return 'This name is kept for secrets, so it cannot be used as a tag.';
    }
    return '';
  }
  /**
   * Checks a tag value: it must not be empty after cleaning and must not be too long.
   *
   * @param {string} v - The value as typed.
   * @returns {string} A plain sentence saying what is wrong, or an empty string when the value can be used.
   */
  function checkValue(v) {
    const c = cleanValue(v);
    if (!c) {
      return 'Give it a value.';
    }
    if (Array.from(c).length > MAX_VALUE) {
      return 'Keep the value to ' + MAX_VALUE + ' characters or fewer.';
    }
    return '';
  }

  /**
   * Builds the Tags section: one row per tag, buttons to add and save, and the address and header text that carry
   * the tags. It saves with a PATCH of the endpoint and announces success with an `ar:tags-saved` event.
   *
   * @param {Endpoint} ep - The endpoint whose tags are edited.
   * @returns {HTMLElement} The section element.
   */
  ui.tagsEditor = function (ep) {
    const base = '/endpoints/' + encodeURIComponent(ep.id);
    const root = h('div');
    const rowsBox = h('div', { class: 'tag-rows' });
    const rows = [];
    const general = h('p', { class: 'field-error', role: 'alert', hidden: true });
    const count = h('p', { class: 'help', 'aria-live': 'polite' });
    const addBtn = h('button', { class: 'btn small', type: 'button', text: 'Add a tag' });
    const saveBtn = h('button', { class: 'btn primary', type: 'submit', text: 'Save tags' });
    const urlHost = h('div', { 'aria-live': 'polite' });
    const urlField = ui.copyField('Your webhook URL with tags', ep.url || '', {
      help: 'Add the tags to the end of the address, for senders that cannot set headers.'
    });
    const headerField = ui.copyField('Or send each tag as a header', '', {
      help: 'One line per tag. Use this when the sender lets you add headers.'
    });
    const urlBox = h('div', { class: 'stack tag-url', hidden: true }, urlField, headerField);
    const noTagsNote = h('p', { class: 'muted', text: 'Add a tag above to see how to send it with the address.' });
    urlHost.appendChild(urlBox);
    urlHost.appendChild(noTagsNote);

    /**
     * Collects the tags that are complete and valid right now, ignoring blank, broken and duplicate rows.
     *
     * @returns {{[key: string]: string}} Tag name to cleaned value.
     */
    function valid() {
      const out = {};
      rows.forEach(function (r) {
        const n = r.nameIn.value.trim().toLowerCase();
        if (n && !checkName(n) && !checkValue(r.valIn.value) && !(n in out)) {
          out[n] = cleanValue(r.valIn.value);
        }
      });
      return out;
    }

    /**
     * Rewrites the address-with-tags and the header lines from the valid rows, and hides them when there are none.
     *
     * @returns {void}
     */
    function refreshUrls() {
      const t = valid();
      const names = Object.keys(t);
      urlBox.hidden = !names.length;
      noTagsNote.hidden = names.length > 0;
      if (!names.length) {
        return;
      }
      const url = ep.url || '';
      const q = names
        .map(function (n) {
          return n + '=' + encodeURIComponent(t[n]);
        })
        .join('&');
      const ta = urlField.querySelector('textarea');
      ta.value = url + (url.indexOf('?') >= 0 ? '&' : '?') + q;
      ta.rows = ta.value.length > 36 ? 2 : 1;
      const hd = headerField.querySelector('textarea');
      hd.value = names
        .map(function (n) {
          return HEADER_PREFIX + n + ': ' + t[n];
        })
        .join('\n');
      hd.rows = Math.min(names.length, 6);
    }

    /**
     * Shows the problem of each row. Until a field has been touched its "missing" problem stays quiet, unless
     * `showAll` is set. It also updates the tag counter, the add button and the generated address.
     *
     * @param {boolean} showAll - True to show every problem, as when the person presses Save.
     * @returns {boolean} True when every filled-in row is usable (blank rows are ignored).
     */
    function check(showAll) {
      const seen = {};
      let ok = true;
      rows.forEach(function (r) {
        const n = r.nameIn.value.trim().toLowerCase();
        const v = r.valIn.value;
        if (!n && !v.trim()) {
          r.set('');
          return;
        }
        let msg = '',
          loud = '';
        if (!n) {
          loud = 'Give the tag a name.';
        } else {
          msg = checkName(n);
          if (!msg && seen[n]) {
            msg = 'This name is used twice.';
          }
          seen[n] = true;
          if (!msg) {
            loud = checkValue(v);
          }
        }
        if (msg || loud) {
          ok = false;
        }
        if (!msg && loud && (showAll || (n ? r.touchedValue : r.touched))) {
          msg = loud;
        }
        r.set(msg);
      });
      const total = rows.length;
      count.textContent = AR.plural(total, 'tag') + ' of ' + MAX_TAGS + ' allowed.';
      addBtn.disabled = total >= MAX_TAGS;
      refreshUrls();
      return ok;
    }

    /**
     * Adds one editable name and value row to the form and remembers it.
     *
     * @param {string} name - The starting tag name, or an empty string for a new row.
     * @param {string} value - The starting tag value, or an empty string.
     * @returns {{touched: boolean, touchedValue: boolean, nameIn: HTMLInputElement, valIn: HTMLInputElement, err: HTMLElement, el: HTMLElement, set: Function}} The row record, including its element.
     */
    function addRow(name, value) {
      const r = { touched: false, touchedValue: false };
      r.nameIn = h('input', {
        type: 'text',
        'aria-label': 'Tag name',
        placeholder: 'env',
        value: name || '',
        autocomplete: 'off',
        spellcheck: 'false',
        maxlength: '40'
      });
      r.valIn = h('input', {
        type: 'text',
        'aria-label': 'Tag value',
        placeholder: 'prod',
        value: value || '',
        autocomplete: 'off',
        spellcheck: 'false'
      });
      r.err = h('p', { class: 'field-error', role: 'alert', hidden: true });
      /**
       * Shows or clears the problem text under this row and marks the name field as invalid or valid for screen readers.
       *
       * @param {string} [msg] - The problem to show, or nothing to clear it.
       * @returns {void}
       */
      r.set = function (msg) {
        r.err.textContent = msg || '';
        r.err.hidden = !msg;
        r.nameIn.setAttribute('aria-invalid', msg ? 'true' : 'false');
      };
      const rm = h('button', {
        class: 'btn small',
        type: 'button',
        text: 'Remove',
        'aria-label': 'Remove this tag',
        /**
         * Removes this row and rechecks the rest.
         *
         * @returns {void}
         */
        onclick: function () {
          r.el.remove();
          rows.splice(rows.indexOf(r), 1);
          check(false);
        }
      });
      r.nameIn.addEventListener('input', function () {
        r.touched = true;
        check(false);
      });
      r.nameIn.addEventListener('blur', function () {
        const l = r.nameIn.value.trim().toLowerCase();
        if (l !== r.nameIn.value) {
          r.nameIn.value = l;
        }
        check(false);
      });
      r.valIn.addEventListener('input', function () {
        r.touchedValue = true;
        check(false);
      });
      r.el = h(
        'div',
        { class: 'tag-row', role: 'group', 'aria-label': 'Tag' },
        h(
          'div',
          { class: 'tag-line' },
          r.nameIn,
          h('span', { class: 'tag-eq', 'aria-hidden': 'true', text: '=' }),
          r.valIn,
          rm
        ),
        r.err
      );
      rows.push(r);
      rowsBox.appendChild(r.el);
      return r;
    }

    Object.keys(ep.tags || {})
      .sort()
      .forEach(function (n) {
        addRow(n, ep.tags[n]);
      });

    addBtn.addEventListener('click', function () {
      if (rows.length >= MAX_TAGS) {
        return;
      }
      const r = addRow('', '');
      check(false);
      r.nameIn.focus();
    });

    const form = h('form', { novalidate: true }, rowsBox, count, general, h('div', { class: 'row' }, addBtn, saveBtn));
    form.addEventListener('submit', async function (ev) {
      ev.preventDefault();
      general.hidden = true;
      if (!check(true)) {
        general.textContent = 'Fix the tags marked above, then save.';
        general.hidden = false;
        return;
      }
      const body = {};
      rows.forEach(function (r) {
        const n = r.nameIn.value.trim().toLowerCase();
        if (n) {
          body[n] = cleanValue(r.valIn.value);
        }
      });
      const finish = AR.saving(saveBtn);
      let ok = false;
      try {
        const res = await AR.api('PATCH', base, { tags: body });
        ep.tags = (res && (res.tags || (res.endpoint && res.endpoint.tags))) || body;
        AR.toast(Object.keys(ep.tags).length ? 'Tags saved.' : 'Saved. This endpoint has no tags.');
        document.dispatchEvent(new CustomEvent('ar:tags-saved'));
        ok = true;
      } catch (e) {
        const left = [];
        const fields = e.fields || {};
        Object.keys(fields).forEach(function (k) {
          if (k.indexOf('tags.') === 0) {
            const name = k.slice(5);
            const hit = rows.filter(function (r) {
              return r.nameIn.value.trim().toLowerCase() === name.toLowerCase();
            })[0];
            if (hit) {
              hit.set(fields[k]);
              return;
            }
          }
          if (k === 'tags' || k.indexOf('tags.') === 0) {
            left.push(fields[k]);
          }
        });
        general.textContent = left.length ? left.join(' ') : AR.errText(e);
        general.hidden = false;
      } finally {
        finish(ok);
      }
    });

    root.appendChild(
      h('p', {
        class: 'muted',
        text: 'Tags are short labels, like env=prod, that go with every alert this endpoint receives. Use them in your message text as {{.Tags.env}} and in rules as "Tag". A sender can add or change tags for one alert with the address or headers shown below.'
      })
    );
    root.appendChild(form);
    root.appendChild(urlHost);
    check(false);
    return root;
  };
})();
