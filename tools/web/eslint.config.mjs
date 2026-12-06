/**
 * ESLint rules for the admin web UI and its scripts.
 *
 * @file ESLint flat config for the admin web UI (internal/httpapi/web/static) and its Node test scripts.
 *
 * Policy: a rule is an error or it is off. An eslint-disable comment carries a one-line reason after
 * "--". `make lint-web` runs this with --max-warnings 0 and --report-unused-disable-directives.
 */
import js from '@eslint/js';
import globals from 'globals';
import jsdoc from 'eslint-plugin-jsdoc';
import { readFileSync } from 'node:fs';

/** The names declared with @typedef in types/api.js: the one place where the API shapes are described. */
const typeNames = [
  ...readFileSync(new URL('./types/api.js', import.meta.url), 'utf8').matchAll(/@typedef\s+\{.*\}\s+(\w+)/g)
].map((m) => m[1]);

/** Rules that keep the code simple and the control flow obvious. */
const clean = {
  curly: ['error', 'all'],
  'no-nested-ternary': 'error',
  // Together these flag `cond ? doA() : doB()` and `cond && doIt()` used as statements.
  'no-unused-expressions': ['error', { allowTernary: false, allowShortCircuit: false, allowTaggedTemplates: false }],
  'no-else-return': ['error', { allowElseIf: false }],
  'no-lonely-if': 'error',
  eqeqeq: ['error', 'always'],
  'no-var': 'error',
  'prefer-const': 'error',
  'no-undef': 'error',
  'no-unused-vars': ['error', { args: 'after-used', caughtErrors: 'none' }],
  'no-shadow': 'error',
  'no-implicit-globals': 'error',
  'no-eval': 'error',
  'no-implied-eval': 'error',
  'no-new-func': 'error',
  'no-script-url': 'error',
  'no-throw-literal': 'error',
  'no-return-assign': ['error', 'always'],
  'no-sequences': 'error',
  'no-multi-assign': 'error',
  'no-useless-return': 'error',
  'no-empty': 'error',
  'consistent-return': 'error',
  'default-case-last': 'error',
  radix: 'error',
  yoda: 'error',
  'max-depth': ['error', 4],
  'no-param-reassign': ['error', { props: false }],
  'prefer-template': 'off'
};

/** The "server strings only through textContent" rule, and no code from strings. */
const security = {
  'no-restricted-properties': [
    'error',
    { property: 'innerHTML', message: 'Use textContent or AR.h(): server strings must never be parsed as markup.' },
    { property: 'outerHTML', message: 'Use textContent or AR.h(): server strings must never be parsed as markup.' },
    { property: 'insertAdjacentHTML', message: 'Use AR.h() and appendChild.' },
    { property: 'srcdoc', message: 'srcdoc runs markup; do not use it.' },
    { object: 'document', property: 'write', message: 'document.write parses markup; use AR.h().' },
    { object: 'document', property: 'writeln', message: 'document.writeln parses markup; use AR.h().' }
  ],
  'no-restricted-syntax': [
    'error',
    {
      selector:
        'CallExpression[callee.name=/^(setTimeout|setInterval)$/][arguments.0.type=/^(Literal|TemplateLiteral|BinaryExpression)$/]',
      message: 'Pass a function to setTimeout/setInterval, never a string.'
    },
    {
      selector: 'CallExpression[callee.property.name="setAttribute"][arguments.0.value=/^(style|srcdoc|on.*)$/i]',
      message: 'Inline style, srcdoc and event-handler attributes break the strict CSP.'
    }
  ]
};

/** JSDoc on every named function, with precise types and plain-language descriptions. */
const docs = {
  'jsdoc/require-jsdoc': [
    'error',
    {
      publicOnly: false,
      require: {
        FunctionDeclaration: true,
        MethodDefinition: true,
        ArrowFunctionExpression: false,
        FunctionExpression: false
      },
      contexts: [
        // AR.x = function () {}  and  ui.x = async function () {}
        'ExpressionStatement > AssignmentExpression[right.type=/^(FunctionExpression|ArrowFunctionExpression)$/]',
        // const f = function () {}  and  const f = () => {}
        'VariableDeclaration[declarations.0.init.type=/^(FunctionExpression|ArrowFunctionExpression)$/]',
        // { method: function () {} }
        'ObjectExpression > Property[value.type=/^(FunctionExpression|ArrowFunctionExpression)$/]'
      ],
      checkConstructors: false
    }
  ],
  'jsdoc/require-param': ['error', { checkDestructured: false }],
  'jsdoc/require-param-type': 'error',
  'jsdoc/require-param-description': 'error',
  'jsdoc/require-returns': 'error',
  'jsdoc/require-returns-type': 'error',
  'jsdoc/require-returns-description': 'error',
  'jsdoc/require-description': ['error', { contexts: ['any'] }],
  'jsdoc/check-param-names': ['error', { checkDestructured: false }],
  'jsdoc/check-types': 'error',
  'jsdoc/check-tag-names': ['error', { definedTags: [] }],
  'jsdoc/check-alignment': 'error',
  'jsdoc/check-indentation': 'off',
  'jsdoc/valid-types': 'error',
  'jsdoc/no-undefined-types': ['error', { definedTypes: typeNames }],
  'jsdoc/require-file-overview': [
    'error',
    { tags: { file: { initialCommentsOnly: true, mustExist: true, preventDuplicates: true } } }
  ],
  'jsdoc/tag-lines': ['error', 'never', { startLines: 1 }],
  'jsdoc/multiline-blocks': 'error',
  'jsdoc/require-throws': 'error',
  'jsdoc/require-yields': 'error'
};

export default [
  { ignores: ['**/node_modules/**', 'tools/web/selftest/**', 'tools/web/types/**'] },
  {
    files: ['internal/httpapi/web/static/**/*.js'],
    languageOptions: {
      ecmaVersion: 2022,
      sourceType: 'script',
      // The page scripts share one namespace, window.AR, read into a local variable in each file.
      globals: { ...globals.browser }
    },
    plugins: { jsdoc },
    rules: { ...js.configs.recommended.rules, ...clean, ...security, ...docs }
  },
  {
    files: ['internal/httpapi/web/webtest/walkthrough/*.mjs', 'tools/web/eslint.config.mjs'],
    languageOptions: { ecmaVersion: 2023, sourceType: 'module', globals: { ...globals.node, ...globals.browser } },
    plugins: { jsdoc },
    rules: {
      ...js.configs.recommended.rules,
      ...clean,
      ...docs,
      'jsdoc/require-file-overview': ['error', { tags: { file: { initialCommentsOnly: true, mustExist: true } } }]
    }
  }
];
