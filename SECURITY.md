# Security policy

## Reporting a vulnerability

Please **do not open a public issue** for security problems. Use GitHub's private vulnerability reporting instead: on the repository page, go to **Security → Report a vulnerability**. Include:

* what you found and its impact,
* steps to reproduce (config, room setup, messages),
* the kith version (`kith version`).

We aim to acknowledge reports within 5 working days and to agree on a disclosure timeline with you. Credit is given in the release notes unless you prefer otherwise.

## Scope

In scope: kith's own code and default configuration, for example:

* bypassing write-tool approval, power-level checks or budgets;
* leaking secrets or E2EE keys;
* crossing room boundaries (memory or history reaching another room without a link);
* making PII reach the model while the filter is enabled;
* tampering with the audit log.

Prompt injection that only changes the *text* of an answer is a known limitation (see [docs/security.md](docs/security.md)). Report it if it defeats one of the controls listed there.

Out of scope: vulnerabilities in Synapse, Element, the MCP servers you connect, or the model provider. Please report those upstream.

## Verifying releases

Releases are signed with cosign (keyless) and ship SBOMs and build provenance. See [docs/operations.md](docs/operations.md#verifying-releases) for the commands.

## Supported versions

Until 1.0, only the latest release receives security fixes.
