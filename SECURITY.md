# Security policy

## Reporting a vulnerability

Please **do not** report security problems in public issues, discussions or pull requests.

Report them privately through GitHub:
[Report a vulnerability](https://github.com/enjoys-in/cal-dev/security/advisories/new)
(the **Security** tab of this repository → **Report a vulnerability**).

Include what you can of:

- the affected version or commit, and how CalDev was configured (without secrets);
- steps to reproduce, or a proof of concept;
- what an attacker could do with it.

We will acknowledge the report, keep you informed while we work on a fix, and credit you in the
advisory unless you prefer otherwise. Please give us reasonable time to release a fix before you
disclose the problem publicly.

## Supported versions

Security fixes go into the latest release. Run the latest version.

## Deployment notes

Most problems we see come from configuration. Before you expose CalDev to the internet:

- set a long random `AUTH_JWT_SECRET` (the server refuses to start with a placeholder) and set
  `AUTH_JWT_ISSUER`; anyone with the secret can sign in as any account;
- serve it over HTTPS and set `CALDEV_PUBLIC_URL` to that address;
- list only the browser origins you trust in `CORS_ALLOWED_ORIGINS`;
- keep PostgreSQL and Redis/Valkey on a private network;
- keep `ADMIN_API_KEY` empty unless you use the admin API, and long and random when you do;
- never set `ALLOW_INSECURE_DEFAULTS=true` outside local development.
