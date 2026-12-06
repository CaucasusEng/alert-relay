/**
 * The muting and rules section shown in the Advanced area of an endpoint page. It offers a quick "mute all alerts"
 * switch, lists the rules in the order they are checked, lets the person move, edit and delete them, and opens a
 * dialog to add or change a rule. It adds `ui.rulesEditor`.
 *
 * @file Muting and rules editor script.
 */
(function () {
  'use strict';
  const AR = window.AR;
  const h = AR.h;
  const ui = AR.ui;

  const QUICK = 'Muted from the web page';
  const OPS = [
    { value: 'eq', label: 'is' },
    { value: 'ne', label: 'is not' },
    { value: 'contains', label: 'contains' },
    { value: 're', label: 'matches the pattern' },
    { value: 'not_re', label: 'does not match the pattern' },
    { value: 'in', label: 'is one of (separate with commas)' },
    { value: 'not_in', label: 'is none of (separate with commas)' },
    { value: 'exists', label: 'is set' },
    { value: 'not_exists', label: 'is not set' }
  ];
  const OPTEXT = {
    eq: 'is',
    ne: 'is not',
    contains: 'contains',
    re: 'matches',
    not_re: 'does not match',
    in: 'is one of',
    not_in: 'is none of',
    exists: 'is set',
    not_exists: 'is not set'
  };
  const KINDS = [
    { value: 'label', label: 'Label' },
    { value: 'tag', label: 'Tag' },
    { value: 'annotation', label: 'Note (annotation)' },
    { value: 'receiver', label: 'Receiver' }
  ];
  const MUTE_FOR = [
    { value: '3600', label: 'for 1 hour' },
    { value: '28800', label: 'for 8 hours' },
    { value: '86400', label: 'for 1 day' },
    { value: '604800', label: 'for 1 week' },
    { value: '0', label: 'until I turn it back on' }
  ];

  /**
   * Accepts a list answer in either shape the server uses, a bare array or an object with an `items` array.
   *
   * @param {Array|{items?: Array}|null|undefined} r - The answer of a list request.
   * @returns {Array} The list, empty when there is none.
   */
  function items(r) {
    return Array.isArray(r) ? r : (r && r.items) || [];
  }

  /**
   * Describes one rule condition in plain words, such as `the label "severity" is "critical"`.
   *
   * @param {RuleCondition} c - The condition to describe.
   * @returns {string} A sentence fragment.
   */
  function condText(c) {
    const f = c.field || '';
    let what = f;
    if (f.indexOf('label.') === 0) {
      what = 'the label "' + f.slice(6) + '"';
    } else if (f.indexOf('annotation.') === 0) {
      what = 'the note "' + f.slice(11) + '"';
    } else if (f.indexOf('tag.') === 0) {
      what = 'the tag "' + f.slice(4) + '"';
    } else if (f === 'receiver') {
      what = 'the receiver';
    }
    const v = c.values && c.values.length ? c.values.join(', ') : c.value;
    return (
      what + ' ' + (OPTEXT[c.op] || c.op) + (c.op === 'exists' || c.op === 'not_exists' ? '' : ' "' + (v || '') + '"')
    );
  }
  /**
   * Describes a whole rule in one sentence: when it applies and what it does.
   *
   * @param {Rule} r - The rule to describe.
   * @returns {string} A sentence such as `When the alert is firing: send it.`
   */
  function summary(r) {
    const m = r.match || {},
      parts = [];
    if (m.status) {
      parts.push('the alert is ' + m.status);
    }
    if (m.sources && m.sources.length) {
      parts.push('it comes from ' + m.sources.map(AR.sourceLabel).join(' or '));
    }
    (m.conditions || []).forEach(function (c) {
      parts.push(condText(c));
    });
    const when = parts.length ? 'When ' + parts.join(' and ') : 'For every alert';
    let what;
    if (r.action === 'mute') {
      what = "don't send it" + (r.mute_until ? ' until ' + AR.when(r.mute_until) : '');
    } else {
      what =
        'send it' +
        (r.destination_override && Object.keys(r.destination_override).length ? ' to a different place' : '');
    }
    return when + ': ' + what + '.';
  }

  /**
   * Builds the muting and rules section. It loads the rules itself and redraws after every change.
   *
   * @param {Endpoint} ep - The endpoint whose rules are edited.
   * @returns {HTMLElement} The section element.
   */
  ui.rulesEditor = function (ep) {
    const root = h('div');
    const base = '/endpoints/' + encodeURIComponent(ep.id) + '/rules';
    let rules = [];

    /**
     * Fetches the rules again and redraws the section, or shows a retry box if the request fails.
     *
     * @async
     * @returns {Promise<void>} Resolves when the section is drawn.
     */
    async function reload() {
      try {
        rules = items(await AR.api('GET', base));
      } catch (e) {
        AR.clear(root);
        root.appendChild(AR.errorBox(e, reload));
        return;
      }
      draw();
    }
    /**
     * Sorts the rules by their position, which is the order they are checked in.
     *
     * @returns {Rule[]} A new sorted array; the loaded list is not changed.
     */
    function order() {
      return rules.slice().sort(function (a, b) {
        return (a.position || 0) - (b.position || 0);
      });
    }

    /**
     * Tells the server the new order of the rules.
     *
     * @async
     * @param {string[]} ids - Every rule id, in the new order.
     * @returns {Promise<void>} Resolves when the order is saved.
     * @throws {ApiError} When the server refuses the new order.
     */
    async function reorder(ids) {
      await AR.api('PUT', base + '/order', { rule_ids: ids });
    }

    /**
     * Creates the quick-mute rule and puts it first, so it wins over every other rule.
     *
     * @async
     * @param {number} seconds - How long to mute for; 0 or less means until the person turns it off.
     * @returns {Promise<void>} Resolves when the rule exists and is first.
     * @throws {ApiError} When the rule cannot be created or moved.
     */
    async function mute(seconds) {
      const body = {
        name: QUICK,
        enabled: true,
        match: {},
        action: 'mute',
        template: '',
        continue: false,
        mute_until: seconds > 0 ? new Date(Date.now() + seconds * 1000).toISOString() : null
      };
      const created = await AR.api('POST', base, body);
      const rule = created.rule || created;
      const ids = [rule.id].concat(
        order().map(function (r) {
          return r.id;
        })
      );
      await reorder(ids);
    }

    /**
     * Builds the "Mute all alerts" box: a notice with an Unmute button while a quick mute is active, otherwise a
     * duration picker with a Mute button.
     *
     * @returns {HTMLElement} The box.
     */
    function quickMute() {
      const active = order().filter(function (r) {
        return (
          r.name === QUICK &&
          r.enabled &&
          r.action === 'mute' &&
          (!r.mute_until || Date.parse(r.mute_until) > Date.now())
        );
      })[0];
      const box = h('div', { class: 'adv-section' }, h('h3', { text: 'Mute all alerts' }));
      if (active) {
        box.appendChild(
          h(
            'p',
            { class: 'notice warn' },
            'Alerts are muted ' +
              (active.mute_until ? 'until ' + AR.when(active.mute_until) : 'until you turn it back on') +
              '. Nothing is sent to your chat.'
          )
        );
        box.appendChild(
          h('button', {
            class: 'btn primary',
            type: 'button',
            text: 'Unmute now',
            /**
             * Removes the active quick-mute rule so alerts are sent again.
             *
             * @async
             * @returns {Promise<void>} Resolves when the rule is removed or the error is shown.
             */
            onclick: async function () {
              try {
                await AR.api('DELETE', base + '/' + encodeURIComponent(active.id));
                AR.toast('Alerts are on again.');
                reload();
              } catch (e) {
                AR.toast(AR.errText(e), 'bad');
              }
            }
          })
        );
        return box;
      }
      const sel = ui.select({
        label: 'Pause messages',
        name: 'mute_for',
        options: MUTE_FOR,
        value: '3600',
        help: 'Handy during maintenance. Alerts that arrive meanwhile are not sent.'
      });
      box.appendChild(sel);
      box.appendChild(
        h('button', {
          class: 'btn',
          type: 'button',
          text: 'Mute alerts',
          /**
           * Creates a quick-mute rule for the chosen length of time.
           *
           * @async
           * @param {Event} ev - The click event; its target is the Mute button, which is disabled while waiting.
           * @returns {Promise<void>} Resolves when the mute is set or the error is shown.
           */
          onclick: async function (ev) {
            ev.target.disabled = true;
            try {
              await mute(parseInt(ui.control(sel).value, 10) || 0);
              AR.toast('Alerts are muted.');
              reload();
            } catch (e) {
              AR.toast(AR.errText(e), 'bad');
              ev.target.disabled = false;
            }
          }
        })
      );
      return box;
    }

    /**
     * Builds the Rules box: the explanation, one row per rule with move, edit and delete buttons, and the button
     * that adds a rule. The quick-mute rule is left out because it has its own box.
     *
     * @returns {HTMLElement} The box.
     */
    function rulesList() {
      const list = order().filter(function (r) {
        return r.name !== QUICK;
      });
      const box = h(
        'div',
        { class: 'adv-section' },
        h('h3', { text: 'Rules' }),
        h('p', {
          class: 'help',
          text: 'Rules decide what happens to an alert. They are checked from top to bottom. The first match wins, unless you ask it to keep checking. Alerts that match nothing are sent as usual.'
        })
      );
      if (!list.length) {
        box.appendChild(h('p', { class: 'muted', text: 'You have no rules. Every alert is sent.' }));
      }
      const ul = h('ul', { class: 'list' });
      const all = order();
      list.forEach(function (r) {
        const idx = all.indexOf(r);
        /**
         * Makes the click handler that swaps this rule with its neighbour.
         *
         * @param {number} delta - -1 to move the rule up, 1 to move it down.
         * @returns {function(): Promise<void>} The click handler.
         */
        function move(delta) {
          return async function () {
            const ids = all.map(function (x) {
              return x.id;
            });
            const j = idx + delta;
            if (j < 0 || j >= ids.length) {
              return;
            }
            const t = ids[idx];
            ids[idx] = ids[j];
            ids[j] = t;
            try {
              await reorder(ids);
              reload();
            } catch (e) {
              AR.toast(AR.errText(e), 'bad');
            }
          };
        }
        ul.appendChild(
          h(
            'li',
            null,
            h(
              'div',
              null,
              h('strong', { text: r.name || 'Rule' }),
              ' ',
              r.enabled ? null : AR.chip('', 'Off'),
              r.action === 'mute' ? AR.chip('warn', 'Mutes') : null,
              h('div', { class: 'help', text: summary(r) })
            ),
            h(
              'div',
              { class: 'row' },
              h('button', {
                class: 'btn small',
                type: 'button',
                text: 'Move up',
                'aria-label': 'Move rule ' + r.name + ' up',
                disabled: idx === 0,
                onclick: move(-1)
              }),
              h('button', {
                class: 'btn small',
                type: 'button',
                text: 'Move down',
                'aria-label': 'Move rule ' + r.name + ' down',
                disabled: idx === all.length - 1,
                onclick: move(1)
              }),
              h('button', {
                class: 'btn small',
                type: 'button',
                text: 'Edit',
                'aria-label': 'Edit rule ' + r.name,
                /**
                 * Opens the rule editor for this rule.
                 *
                 * @returns {void}
                 */
                onclick: function () {
                  editor(r);
                }
              }),
              h('button', {
                class: 'btn small danger',
                type: 'button',
                text: 'Delete',
                'aria-label': 'Delete rule ' + r.name,
                /**
                 * Asks for confirmation, then deletes this rule and reloads the list.
                 *
                 * @async
                 * @returns {Promise<void>} Resolves when the rule is deleted or the person cancelled.
                 */
                onclick: async function () {
                  if (
                    !(await AR.confirm({
                      title: 'Delete the rule "' + (r.name || 'Rule') + '"?',
                      body: 'Alerts it matched are handled by the rules below it, or sent as usual.',
                      ok: 'Delete rule',
                      danger: true
                    }))
                  ) {
                    return;
                  }
                  try {
                    await AR.api('DELETE', base + '/' + encodeURIComponent(r.id));
                    reload();
                  } catch (e) {
                    AR.toast(AR.errText(e), 'bad');
                  }
                }
              })
            )
          )
        );
      });
      if (list.length) {
        box.appendChild(ul);
      }
      box.appendChild(
        h('button', {
          class: 'btn',
          type: 'button',
          text: 'Add a rule',
          /**
           * Opens the rule editor with an empty rule.
           *
           * @returns {void}
           */
          onclick: function () {
            editor(null);
          }
        })
      );
      return box;
    }

    /**
     * Redraws the section from the loaded rules.
     *
     * @returns {void}
     */
    function draw() {
      AR.clear(root);
      root.appendChild(quickMute());
      root.appendChild(rulesList());
    }

    /**
     * Opens a dialog with a form to add a rule or change one. Saving sends the rule to the server, closes the
     * dialog and reloads the list.
     *
     * @param {Rule|null} ruleArg - The rule to change, or null to add a new one.
     * @returns {void}
     */
    function editor(ruleArg) {
      const isNew = !ruleArg;
      const rule = ruleArg || { name: '', enabled: true, match: {}, action: 'deliver', continue: false };
      const m = rule.match || {};
      const dlg = h('dialog', { 'aria-labelledby': 'rule-title' });
      const name = ui.text({
        label: 'Rule name',
        path: 'name',
        name: 'name',
        value: rule.name,
        placeholder: 'Critical alerts only'
      });
      const action = ui.select({
        label: 'What should happen?',
        path: 'action',
        name: 'action',
        value: rule.action,
        options: [
          { value: 'deliver', label: 'Send the message' },
          { value: 'mute', label: "Don't send it (mute)" }
        ]
      });
      const status = ui.select({
        label: 'Only when the alert is',
        path: 'match.status',
        name: 'status',
        value: m.status || '',
        options: [
          { value: '', label: 'firing or resolved' },
          { value: 'firing', label: 'firing (a problem)' },
          { value: 'resolved', label: 'resolved (fixed)' }
        ]
      });
      const until = ui.text({
        label: 'Mute until (optional)',
        path: 'mute_until',
        name: 'mute_until',
        type: 'datetime-local',
        help: 'Leave empty to mute until you change the rule.'
      });
      if (rule.mute_until) {
        const d = new Date(rule.mute_until);
        if (!isNaN(d)) {
          ui.control(until).value = new Date(d.getTime() - d.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
        }
      }
      const untilWrap = h('div', { hidden: rule.action !== 'mute' }, until);
      const cont = h('input', { type: 'checkbox', name: 'continue', checked: !!rule.continue });
      const tpl = h('textarea', { id: 'rule-tpl', rows: '5', spellcheck: 'false' });
      tpl.value = rule.template || '';
      const override = ui.text({
        label: ep.service === 'whatsapp' ? 'Send to a different number or group' : 'Send to a different chat ID',
        path: 'destination_override',
        name: 'override',
        help: 'Optional. Leave empty to use the destination of the endpoint.'
      });
      const ov = rule.destination_override || {};
      ui.control(override).value = ov.chat_id || ov.to || '';
      const overrideWrap = h(
        'div',
        { hidden: rule.action === 'mute' },
        h(
          'details',
          null,
          h('summary', { text: 'Different message or destination' }),
          h(
            'div',
            { class: 'field' },
            h('label', { for: 'rule-tpl', text: 'Different message text (optional)' }),
            tpl,
            h('p', { class: 'help', text: 'Leave empty to use the endpoint message text.' })
          ),
          override
        )
      );
      ui.control(action).addEventListener('change', function () {
        const mu = ui.control(action).value === 'mute';
        untilWrap.hidden = !mu;
        overrideWrap.hidden = mu;
      });

      const condBox = h('div');
      const conds = [];
      /**
       * Adds one condition row to the form: what to look at, its name, the comparison and the value.
       *
       * @param {RuleCondition} [cond] - A saved condition to show, or nothing for an empty row.
       * @returns {void}
       */
      function addCond(cond) {
        const c = cond || {};
        const f = c.field || '';
        let kind = 'label',
          nm = '';
        if (f.indexOf('label.') === 0) {
          nm = f.slice(6);
        } else if (f.indexOf('annotation.') === 0) {
          kind = 'annotation';
          nm = f.slice(11);
        } else if (f.indexOf('tag.') === 0) {
          kind = 'tag';
          nm = f.slice(4);
        } else if (f === 'receiver') {
          kind = 'receiver';
        }
        const row = h('div', { class: 'row', role: 'group', 'aria-label': 'Condition' });
        const kindSel = h(
          'select',
          { 'aria-label': 'Look at', name: 'kind' },
          KINDS.map(function (k) {
            return h('option', { value: k.value, text: k.label, selected: k.value === kind });
          })
        );
        const nameIn = h('input', {
          type: 'text',
          'aria-label': 'Label, tag or note name',
          placeholder: 'severity',
          value: nm,
          hidden: kind === 'receiver'
        });
        /**
         * Changes the example text in the name and value boxes to suit the chosen kind of condition.
         *
         * @returns {void}
         */
        function hint() {
          let namePlaceholder = 'severity';
          if (kindSel.value === 'tag') {
            namePlaceholder = 'env';
          } else if (kindSel.value === 'annotation') {
            namePlaceholder = 'summary';
          }
          nameIn.placeholder = namePlaceholder;
          valIn.placeholder = kindSel.value === 'tag' ? 'prod' : 'critical';
        }
        const opSel = h(
          'select',
          { 'aria-label': 'Comparison', name: 'op' },
          OPS.map(function (o) {
            return h('option', { value: o.value, text: o.label, selected: o.value === (c.op || 'eq') });
          })
        );
        const valIn = h('input', {
          type: 'text',
          'aria-label': 'Value',
          placeholder: 'critical',
          value: (c.values && c.values.length ? c.values.join(', ') : c.value) || ''
        });
        /**
         * Hides the name box for the receiver kind and the value box for the comparisons that need no value.
         *
         * @returns {void}
         */
        function sync() {
          nameIn.hidden = kindSel.value === 'receiver';
          valIn.hidden = opSel.value === 'exists' || opSel.value === 'not_exists';
        }
        kindSel.addEventListener('change', function () {
          hint();
          sync();
        });
        opSel.addEventListener('change', sync);
        hint();
        sync();
        const rm = h('button', {
          class: 'btn small',
          type: 'button',
          text: 'Remove',
          'aria-label': 'Remove this condition',
          /**
           * Removes this condition row and forgets it.
           *
           * @returns {void}
           */
          onclick: function () {
            row.remove();
            conds.splice(conds.indexOf(entry), 1);
          }
        });
        const entry = { kindSel: kindSel, nameIn: nameIn, opSel: opSel, valIn: valIn };
        conds.push(entry);
        row.appendChild(kindSel);
        row.appendChild(nameIn);
        row.appendChild(opSel);
        row.appendChild(valIn);
        row.appendChild(rm);
        condBox.appendChild(row);
      }
      (m.conditions || []).forEach(addCond);

      const err = h('p', { class: 'notice bad', role: 'alert', hidden: true });
      const save = h('button', { class: 'btn primary', type: 'submit', text: isNew ? 'Add rule' : 'Save rule' });
      const form = h(
        'form',
        { novalidate: true },
        h('h2', { id: 'rule-title', text: isNew ? 'Add a rule' : 'Edit rule' }),
        name,
        action,
        status,
        h(
          'fieldset',
          null,
          h('legend', { text: 'And only when (optional)' }),
          condBox,
          h('button', {
            class: 'btn small',
            type: 'button',
            text: 'Add a condition',
            /**
             * Adds an empty condition row.
             *
             * @returns {void}
             */
            onclick: function () {
              addCond();
            }
          })
        ),
        untilWrap,
        overrideWrap,
        h(
          'label',
          { class: 'check' },
          cont,
          h('span', { text: 'Keep checking the rules below after this one matches' })
        ),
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
          save
        )
      );
      dlg.appendChild(form);
      dlg.addEventListener('close', function () {
        dlg.remove();
      });

      form.addEventListener('submit', async function (ev) {
        ev.preventDefault();
        ui.clearErrors(form);
        err.hidden = true;
        const nm = ui.control(name).value.trim();
        if (!nm) {
          ui.showErrors(form, { name: 'Give the rule a name.' });
          return;
        }
        const conditions = [];
        conds.forEach(function (c) {
          const kind = c.kindSel.value,
            op = c.opSel.value,
            v = c.valIn.value.trim(),
            n = c.nameIn.value.trim();
          if (kind !== 'receiver' && !n) {
            return;
          }
          const cond = { field: kind === 'receiver' ? 'receiver' : kind + '.' + n, op: op };
          if (op === 'in' || op === 'not_in') {
            cond.values = v
              .split(',')
              .map(function (x) {
                return x.trim();
              })
              .filter(Boolean);
          } else if (op !== 'exists' && op !== 'not_exists') {
            cond.value = v;
          }
          conditions.push(cond);
        });
        const act = ui.control(action).value;
        const mt = { conditions: conditions };
        if (ui.control(status).value) {
          mt.status = ui.control(status).value;
        }
        if (rule.match && rule.match.sources) {
          mt.sources = rule.match.sources;
        }
        const body = {
          name: nm,
          enabled: rule.enabled !== false,
          match: mt,
          action: act,
          template: act === 'deliver' ? tpl.value : '',
          continue: cont.checked
        };
        const ovv = ui.control(override).value.trim();
        if (act === 'deliver' && ovv) {
          body.destination_override = ep.service === 'whatsapp' ? { to: ovv } : { chat_id: ovv };
        }
        const uv = ui.control(until).value;
        body.mute_until = act === 'mute' && uv ? new Date(uv).toISOString() : null;
        const finish = AR.saving(save);
        let ok = false;
        try {
          let created, updated;
          if (isNew) {
            created = await AR.api('POST', base, body);
          } else {
            updated = await AR.api('PUT', base + '/' + encodeURIComponent(rule.id), body);
          }
          dlg.close();
          dlg.remove();
          const saved = isNew ? created : updated;
          const warns = ((saved && (saved.warnings || (saved.rule && saved.rule.warnings))) || []).filter(function (w) {
            return w.code === 'unknown_label' || w.code === 'unknown_annotation' || w.code === 'unknown_tag';
          });
          AR.toast(warns.length ? 'Rule saved. Check the message text: ' + warns[0].message : 'Rule saved.');
          ok = true;
          reload();
        } catch (e) {
          const rest = ui.showErrors(form, e.fields || {});
          err.textContent = [AR.errText(e)].concat(rest).join(' ');
          err.hidden = false;
        } finally {
          finish(ok);
        }
      });
      document.body.appendChild(dlg);
      dlg.showModal();
      ui.control(name).focus();
    }

    root.appendChild(h('p', { class: 'muted', text: 'Loading...' }));
    reload();
    return root;
  };
})();
