/**
 * Alert Relay admin: the sign-in page. It checks the form, posts the credentials, explains a refusal in plain
 * words, and sends the person on to the page they asked for. It also publishes `AR.safeNext` so the redirect rule
 * can be reused and tested.
 *
 * @file Sign-in page.
 */
(function () {
  'use strict';
  const AR = window.AR;
  const form = document.getElementById('login-form');
  const errBox = document.getElementById('login-error');

  /**
   * Tells whether a "next" address holds a character that browsers treat specially while parsing a URL. Browsers
   * drop tab and newline characters, so "/%09/evil.example" would otherwise become a protocol-relative address;
   * control characters and backslashes are therefore refused before any parsing.
   *
   * @param {string} n - The raw "next" value from the address bar.
   * @returns {boolean} True when it holds a control character, a DEL-range character or a backslash.
   */
  function hasUnsafeChar(n) {
    for (let i = 0; i < n.length; i++) {
      const c = n.charCodeAt(i);
      if (c < 32 || (c >= 127 && c <= 159) || c === 92) {
        return true;
      }
    }
    return false;
  }
  /**
   * Works out where to go after signing in. The "next" value is used only when it parses to this site's own origin
   * and is not the login page itself; the result is rebuilt from the parsed parts. Anything else goes home.
   *
   * @param {string|null} raw - The "next" query value, if any.
   * @param {string} origin - This site's origin: the scheme, host and port that the page was loaded from.
   * @returns {string} A same-site path with its query and hash, or the home page (`/`).
   */
  function safeNext(raw, origin) {
    const home = '/';
    const n = String(raw || '');
    if (!n || hasUnsafeChar(n)) {
      return home;
    }
    let u;
    try {
      u = new URL(n, origin);
    } catch (e) {
      return home;
    }
    if (u.origin !== origin) {
      return home;
    }
    if (u.pathname === '/login' || u.pathname.indexOf('/login/') === 0) {
      return home;
    }
    return u.pathname + u.search + u.hash;
  }
  AR.safeNext = safeNext;
  /**
   * Reads the page the person wanted before they were sent to sign in.
   *
   * @returns {string} A safe same-site path to open after sign-in.
   */
  function next() {
    return safeNext(new URLSearchParams(location.search).get('next'), location.origin);
  }
  /**
   * Shows a sign-in problem above the form.
   *
   * @param {string} msg - A plain sentence that says what went wrong and what to do.
   */
  function fail(msg) {
    errBox.textContent = msg;
    errBox.hidden = false;
  }

  form.addEventListener('submit', async function (ev) {
    ev.preventDefault();
    errBox.hidden = true;
    const u = form.elements.username.value.trim();
    const p = form.elements.password.value;
    if (!u || !p) {
      fail('Enter your username and your password.');
      return;
    }
    const btn = form.querySelector('button[type=submit]');
    btn.disabled = true;
    try {
      await AR.api('POST', '/auth/login', { username: u, password: p }, { noRedirect: true, noCSRF: true });
      location.href = next();
    } catch (e) {
      if (e.status === 401) {
        fail("That username or password isn't right. Check them and try again.");
      } else if (e.status === 429) {
        fail(
          'Too many tries. Wait ' +
            (e.retryAfter > 0 ? Math.ceil(e.retryAfter / 60) + ' minute(s)' : 'a minute') +
            ' and try again.'
        );
      } else if (e.status === 404) {
        fail('The admin area is turned off on this server.');
      } else {
        fail(e.friendly ? e.friendly() : 'Sign-in failed. Try again.');
      }
      form.elements.password.value = '';
      form.elements.password.focus();
    } finally {
      btn.disabled = false;
    }
  });
})();
