# FTW shared contracts

Core owns `registry.yaml` and `push-catalogue.yaml`. These files and their
future changes use Apache-2.0, as LICENSE states. They remain public when
the official clients are private.

The registry fixes field ids, capabilities, scopes, errors, source states
and history resolutions. The catalogue holds notification templates.
Edit these files here, then copy them byte for byte into
`ftw-app/protocol/` in a paired PR; the native apps and the web client in
`ftw-app/webApp/` both read that copy. Copy LICENSE too.
The clients compare their snapshots against a public Core checkout. Core
never needs a client checkout to build or test.

From `go/`, run `go generate ./internal/...` and the contract tests:

```bash
go test ./internal/appproto ./internal/apiauth ./internal/notifications
```

The generator tests reject stale constants and templates. The registry's
`modes:` must match `control.AllModes()`. Public wire types live in
`go/protocol/`; the Cloud protocol is in `docs/protocol-cloud.md`.

The clients are public again, under the AGPL, in
[srcfl/ftw-app](https://github.com/srcfl/ftw-app): the native apps, and the
web client in [`webApp/`](https://github.com/srcfl/ftw-app/tree/main/webApp).
The former `srcfl/ftw-webapp` repository is archived.
