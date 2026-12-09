---
"ftw": minor
---

A Modbus driver can be given longer to answer. Set `timeout_s` under its
`capabilities.modbus` (1 to 30 seconds; the default stays 5) for a device
slower than most, such as a gateway on weak Wi-Fi whose answers arrive just
after Core has given up and redialled.
