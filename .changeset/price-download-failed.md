---
"ftw": patch
---

When the box cannot download today's electricity prices, the price card now says so and says by when FTW tries again ("Today's prices could not be downloaded. FTW tries again by 14:05."). Before, it said "No prices published for today." `/api/prices` carries `fetch_failed_at_ms` and `retry_by_ms` while the last download of today's prices has failed.
