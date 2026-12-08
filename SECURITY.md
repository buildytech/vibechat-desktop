# Security policy

## Reporting a vulnerability

Please report vulnerabilities privately to the maintainers of the [buildytech](https://github.com/buildytech)
organization, not in a public issue. Use **Security -> Report a vulnerability** on this repository (GitHub private vulnerability reporting is enabled),
or email **smartycab+buildyreport@mail.grokbot.com**. Do not include real keys, tokens or personal data in a report.

## Supported versions

Only the latest release gets fixes. Servers update themselves daily from official releases
([updates](docs/operations/updates.md)).

## How secrets are handled

[docs/concepts/security-and-keys.md](docs/concepts/security-and-keys.md) describes where every key and token lives,
what the agents can see, and the known weak spots (no encryption at rest, unsigned releases, a global login limit, and
others). Please read it before reporting something listed there as known.
