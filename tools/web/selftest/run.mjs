/**
 * Lints a deliberately bad sample and a clean sample with the real config and checks that each rule fires.
 *
 * Run it with `make lint-web-selftest`. It exits 1 when a rule that must catch a bad practice stays silent,
 * or when the clean sample is reported.
 *
 * @file Self-test of the web lint rules.
 */
import { ESLint } from 'eslint';
import { readFileSync } from 'node:fs';

const here = new URL('.', import.meta.url);
const eslint = new ESLint({ cwd: process.cwd(), overrideConfigFile: 'tools/web/eslint.config.mjs' });
// A path inside the linted directory, so the same rules apply as to the real pages.
const asPage = 'internal/httpapi/web/static/selftest-sample.js';

/** The rules the bad sample must trigger, with what each one stands for. */
const expected = {
  curly: 'if without braces',
  'no-unused-expressions': 'a ternary or && used as a statement',
  'no-nested-ternary': 'nested ternary',
  'no-restricted-properties': 'innerHTML',
  'no-restricted-syntax': 'string argument to setTimeout',
  'jsdoc/require-jsdoc': 'function without a JSDoc block',
  'no-var': 'var',
  eqeqeq: '== instead of ==='
};

const [bad] = await eslint.lintText(readFileSync(new URL('bad.js', here), 'utf8'), { filePath: asPage });
const [good] = await eslint.lintText(readFileSync(new URL('good.js', here), 'utf8'), { filePath: asPage });
const fired = new Set(bad.messages.map((m) => m.ruleId));
let failed = 0;
for (const [rule, what] of Object.entries(expected)) {
  const ok = fired.has(rule);
  failed += ok ? 0 : 1;
  console.log(`${ok ? 'ok  ' : 'FAIL'} ${rule} catches: ${what}`);
}
if (good.messages.length > 0) {
  failed += 1;
  console.log(
    'FAIL the clean sample was reported:',
    good.messages.map((m) => `${m.line}:${m.column} ${m.ruleId}`).join(', ')
  );
} else {
  console.log('ok   the clean sample passes');
}
console.log(failed ? `selftest failed: ${failed}` : 'selftest passed');
process.exit(failed ? 1 : 0);
