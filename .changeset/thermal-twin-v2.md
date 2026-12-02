---
"ftw": patch
---

Thermal twin v2 adds typed emitter profiles (`electric_floor`, `hydronic`, `room_air`) with bounded information-form RLS, Huber outlier weighting, frozen/phantom-limit sensor guards, and hydronic flow-temperature input (`*_flow_temp_c`). Shadow planning adds closed-loop rollout metrics (`sim_*`) alongside optional `PeakRelief.NoTimeCap` and a standalone `cmd/heat-replay` benchmark tool.
