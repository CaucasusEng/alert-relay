# Security policy

## Reporting a vulnerability

Please do not report a security problem in a public issue or pull request.

Use GitHub's private reporting instead: open the repository's **Security** tab and choose **Report a vulnerability**. Describe what you found, how to reproduce it and what an attacker could do. Do not include real secrets, tokens or personal data.

You can expect an answer within a few days. Once the problem is confirmed, a fix is prepared in private and released with a note in the release description. Please give us a reasonable time to fix it before you publish details.

## Supported versions

Only the newest release receives security fixes. Before version 1.0, upgrade to the latest version for fixes.

## Good to know

- The WhatsApp provider uses an unofficial client (whatsmeow). WhatsApp can restrict accounts that automate messages; that is a risk of the protocol, not a vulnerability of this project. See the warning in [the guide](docs/webhook/README.md).
- The design and the checks already done are described in [docs/webhook/SECURITY-REVIEW.md](docs/webhook/SECURITY-REVIEW.md) and in the security model section of the guide.
