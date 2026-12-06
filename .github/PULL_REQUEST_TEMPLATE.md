## What does this change?

<!-- A few sentences: what is different for a user or an operator, and why. Link the issue: "Fixes #123". -->

## How did you check it?

<!-- Tests you added or ran, and what you tried by hand. Add a screenshot for anything visible in the admin (phone width too). -->

## Kind of change

- [ ] Bug fix
- [ ] New feature
- [ ] Documentation only
- [ ] Refactoring or tooling (no change in behaviour)

## Checklist

- [ ] `make fix` and `make check` pass.
- [ ] I added or updated tests (a bug fix has a test that failed before). Database code is covered for SQLite and PostgreSQL.
- [ ] I updated `docs/webhook/README.md` if a user can see the change. A new config key is in `schema.go`, `deploy/config.example.yaml`, the README table and the key count test.
- [ ] Web changes follow the lint rules (`make lint-web`) and work on a phone.
- [ ] No secrets, tokens, phone numbers or chat names in code, tests, fixtures, logs or screenshots.
- [ ] If this touches WhatsApp sending or contact lists, I considered the risk of account restrictions.
