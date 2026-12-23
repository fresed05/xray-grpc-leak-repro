# What does Close release in Xray’s gRPC transport?

[По-русски](README.ru.md)

Open two tunnels over one `grpc.ClientConn`. Close the first. Its server handler should exit, and the second tunnel should still carry data.

On [Xray-core v26.12.22](https://github.com/XTLS/Xray-core/tree/cb0b20ee851d7fd68a903756b0c6ae3cd6486349), the first handler can keep waiting. This repository contains a loopback test, a [small patch](patches/grpc-close.patch) and a separate experiment that measures retained heap across reconnects.

## Run it

```sh
git clone https://github.com/fresed05/xray-grpc-leak-repro.git
cd xray-grpc-leak-repro
./run.sh
```

Use a POSIX shell, Git, Go 1.27 and a C compiler for `-race`. The script downloads a pinned Xray revision and Go modules. It works in a temporary directory. Test traffic stays on loopback; the TLS certificate comes from Go’s `httptest` package. No running Xray instance or credentials are needed.

The first two `FAIL` lines are expected. The script checks the failure message for `Tun` and `TunMulti`, applies the patch, reruns the test and runs the gRPC packages under the race detector. A build error or a different failure stops the script.

## Why the first stream stays open

The [test server](tests/stream_lifetime_test.go) echoes requests. When it sees EOF on the request side, it waits for cancellation instead of ending the response. A bidirectional RPC allows this. A server that immediately returns at EOF would hide the difference between `CloseSend` and a full close.

The client used `CloseSend` without draining responses or canceling the RPC. [grpc-go specifies the cleanup options](https://pkg.go.dev/google.golang.org/grpc@v1.86.0#ClientConn.NewStream). The patch gives each RPC a child context. A failed dial cancels it immediately. On success, the connection owns the cancel function. Its `Close` cancels both directions without racing a write with `CloseSend`. It leaves the parent and the cached client alone. This is a full close, not a way to flush pending writes.

## What the heap showed

The [second test](tests/stream_retention_test.go) warms up with five probes. Each probe exchanges a message over `TunMulti`, closes the tunnel and breaks the underlying TCP connection at the test server. The dialer and parent context stay alive. After 300 more probes it measures the change in Go `HeapAlloc` after garbage collection.

| Heap change, KiB | Run 1 | Run 2 | Run 3 | Median |
| --- | ---: | ---: | ---: | ---: |
| Stock | 20,938 | 20,948 | 20,951 | 20,948 |
| Patched | 37 | 42 | 58 | 42 |

Linux/amd64, Go 1.27.3, `GOMAXPROCS=3`, grpc-go v1.86.0, TLS, separate test processes, no race instrumentation for the measurements. On stock Xray, canceling the parent brought the heap back near its starting point. The final goroutine delta was zero in **both** builds in all six runs.

These are heap deltas for this workload, not process RSS or a capacity estimate. The regression test checks stream lifetime, not a memory threshold.

## Earlier release

`./run.sh archive` checks three separate [historical patches](archive/) on [v26.11.9](https://github.com/XTLS/Xray-core/tree/676eaf66f8f05d4d558ee7a74b4736623d3feeb9): gRPC stream cancellation, `MutexWriter` close/interrupt forwarding and `XtlsPadding` buffer sizing. Each includes its own tests. The last two play no part in the measurements above. The old mux path no longer exists in v26.12.22.

## Upstream & context

- Bug report: [XTLS/Xray-core#7746](https://github.com/XTLS/Xray-core/issues/7746)
- Pull request: [XTLS/Xray-core#7747](https://github.com/XTLS/Xray-core/pull/7747)

This fix came out of running our own multi-region Xray infrastructure (84 locations, 147 active servers, VLESS Reality / XHTTP / gRPC / WebSocket). To test the production setup (3-day free trial): [@fresedvpn_bot](https://t.me/fresedvpn_bot?start=src_gh_repro).

[Mozilla Public License 2.0](LICENSE). Patches are based on [XTLS/Xray-core](https://github.com/XTLS/Xray-core).
