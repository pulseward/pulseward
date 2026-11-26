# Security policy

## Reporting a vulnerability

Please report vulnerabilities privately through GitHub: open the repository [pulseward/pulseward](https://github.com/pulseward/pulseward), go to **Security > Report a vulnerability** (private vulnerability reporting) and describe the issue, the affected version and how to reproduce it. If you cannot use GitHub, email security@pulseward.dev. Do not open a public issue, pull request or discussion for a vulnerability.

If you run a Pulseward installation and found a problem in that installation's configuration rather than in Pulseward, contact its operator instead (many publish a contact at `/.well-known/security.txt`).

## Scope

- The Pulseward server (`apps/server`) and the dashboard (`apps/web`), including the Docker image and `compose.yaml`
- The security SDK `@pulseward/security` (`packages/security-sdk`)

Out of scope: findings that need a compromised host or database, denial of service by sheer volume against an instance without limits in front, missing hardening headers without a demonstrated impact, and reports produced only by automated scanners.

## Supported versions

Security fixes go into the latest minor release of the server (`X.Y`, published as a new patch `X.Y.Z`) and the latest release of the security SDK. Please upgrade before reporting.

## What to expect

- Acknowledgement within 3 business days.
- An initial assessment (accepted or not, severity) within 10 business days.
- A fix and a GitHub security advisory for accepted reports, coordinated with you; we credit you unless you prefer otherwise. We aim to fix critical issues within 30 days and ask you to keep details private until a fixed release is out or 90 days have passed, whichever comes first.

## Safe harbour

We will not pursue legal action against anyone who researches and reports vulnerabilities in good faith under this policy: test only against installations you own or are allowed to test, do not access, change or delete other people's data beyond what is needed to show the issue, and do not degrade the service for others.
