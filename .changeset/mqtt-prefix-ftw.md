---
"ftw": minor
---

FTW's MQTT topics move from `forty-two-watts/` to `ftw/`: state, commands
and status, for example `ftw/cmd/mode` and `ftw/state/plan_json`. FTW's
entities in Home Assistant follow by themselves and keep their IDs and
history. Automations that publish or subscribe to the old topics directly
must change to `ftw/`. FTW clears the old retained status when it connects,
so nothing shows the old prefix as online.
