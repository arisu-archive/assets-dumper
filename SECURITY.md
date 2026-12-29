# Security Policy

Please do not disclose security vulnerabilities, exploit steps, or proof-of-concept payloads in a public issue or pull request.

## Current reporting limitations

- GitHub private vulnerability reporting (GitHub Security Advisories) is **not currently enabled** on this repository.
- This repository does **not** currently have a verified public security contact email address.

## How to report a vulnerability

1. Open a minimal public issue on `arisu-archive/assets-dumper` requesting a private channel with the maintainers. **Do not include** vulnerability details, reproduction steps, affected internal paths, or proof-of-concept files in that public issue.
2. If you already have an established private contact with a repository maintainer, reach out directly through that channel instead of opening an issue.
3. Once a private channel is arranged, share:
   - The affected commit SHA or CLI build version (`assets-dumper --version`)
   - The affected surface (CLI command, `pkg/*` SDK package, or GitHub Actions workflow)
   - Minimal reproduction steps and observed impact
   - Any safe mitigation or patch already tested

## Handling sensitive material

Never include credentials, GitHub App private keys, personal access tokens, SQLCipher keys, or personal data in any issue, pull request, log attachment, or security report.

## Maintenance notes

If GitHub private vulnerability reporting is enabled or a verified maintainer security contact is established in the future, update this file to point directly to that channel.
