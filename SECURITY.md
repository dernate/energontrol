# Security Policy

This library sends commands to wind turbines. Please report anything that could
make it act wrongly or be abused, including a command reported as successful that
was not.

## Supported versions

| Version | Security fixes |
| ------- | -------------- |
| v2      | yes            |
| v1      | no             |

## Reporting a vulnerability

Use GitHub's private vulnerability reporting: **Security** tab of this repository,
**Report a vulnerability**. Please do not open a public issue or pull request.

Include:

- the affected version or commit, and the Go version;
- what happens, what you expected, and what an attacker or a faulty server would
  need to cause it;
- steps to reproduce against a local test server, ideally as a Go test;
- logs or messages that help, with addresses, park numbers and user ids removed.

**Never test or demonstrate anything against a real SCADA system or wind farm**,
not even with read requests. Use only a test server that you run yourself on your
own machine.

## Operating the library

The control session of the SCADA coordinates who is commanding a plant. It does
not authenticate anyone and does not encrypt anything, so do not rely on it for
protection. Keep the SCADA endpoint off untrusted networks: reach it through a
VPN, or over TLS where the server offers it.
