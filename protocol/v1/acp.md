# ACP transport discovery (`acp:1`)

A native client may offer `acp: [1]` in `hello.params.capabilities`. Selection of
`acp: 1` in the hello result is a read-only statement that a **new connection**
to the same listener can use Agent Client Protocol v1. It adds no native socket
methods and does not change the native v1 core or its schemas.

The native probe and ACP conversation are separate connections. A native
connection still starts with `hello`; an ACP connection starts with a JSON-RPC
2.0 `initialize` request. The first bounded frame selects the protocol for the
lifetime of that connection. Mixing native and ACP frames on one connection is
invalid.

`hush acp` is a disposable stdio relay, not an ACP session owner. Before
relaying, it requires `acp: 1` through the SDK so an older daemon fails before
receiving ACP bytes. The default managed backend keeps its normal startup;
an explicit socket remains attach-only. After startup, the relay bounds the
native probe and the ACP connection attempt with a single deadline. It checks
the socket identity across both connections before forwarding any bytes from
stdin. A mismatch ends the relay without retrying. ACP sessions, prompts,
observations and cancellation are owned by the backend and share the listener's
existing Unix-socket access controls.
