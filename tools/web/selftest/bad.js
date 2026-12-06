/* Deliberately bad code. tools/web/selftest/run.mjs lints it and checks that every rule below fires. */
(function () {
  'use strict';
  var legacy = 1;
  function undocumented(a) {
    if (a) return legacy;
    a ? console.log('yes') : console.log('no');
    a && console.log('short circuit');
    const nested = a ? 1 : legacy ? 2 : 3;
    if (a == 1) {
      return nested;
    } else {
      return 0;
    }
  }
  document.body.innerHTML = '<b>' + undocumented(1) + '</b>';
  setTimeout('undocumented(1)', 10);
})();
