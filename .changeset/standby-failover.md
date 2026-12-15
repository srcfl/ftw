---
"ftw": minor
---

Add optional passive standby failover mode (`standby:` in `config.yaml`) so a
secondary FTW box on the same LAN can observe the site passively and
automatically take over actuation if the primary box goes offline.
