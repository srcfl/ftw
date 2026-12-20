---
"ftw": minor
---

Add optional passive standby failover mode (`standby:` in `config.yaml`) so a
secondary FTW box on the same LAN can observe the site passively, verify its
own device connectivity (self-fencing), and take over actuation via manual
confirmation (default) or opt-in automatic failover if the primary box goes
offline or loses all healthy drivers.
