# Security policy

## Reporting a vulnerability

Report a suspected vulnerability privately: open the **Security** tab of this repository and choose **Report a vulnerability**. Do not open a public issue or pull request for it.

Include the affected package and version, what an attacker can do, and the smallest code or request that shows it. You will get an acknowledgement there, and the fix and its advisory are coordinated in the same private thread.

## Supported versions

Only the latest release receives security fixes. The module is at version 0, so a fix may ship together with an API change.

## Vendored code

`serveassets/vendored` holds pinned copies of htmx and Alpine.js (see [NOTICE](NOTICE)). A vulnerability in one of those libraries belongs upstream first; report it here as well if this module needs a new pin.
