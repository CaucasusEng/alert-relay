/**
 * A tiny clean file: it must pass every rule.
 *
 * @file Self-test sample that has to lint clean.
 */
(function () {
  'use strict';

  /**
   * Picks a label for a count.
   *
   * @param {number} n - How many things there are.
   * @returns {string} The label.
   */
  function label(n) {
    const word = n === 1 ? 'thing' : 'things';
    return n + ' ' + word;
  }

  document.body.textContent = label(2);
})();
