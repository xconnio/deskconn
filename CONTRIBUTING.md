# Contributing

## Packages

DeskConn is one binary: the `desk` CLI, and with `serve` the machine's daemons. Each package
owns one side of that.

| Package                 | Owns                                                                              |
|-------------------------|-----------------------------------------------------------------------------------|
| `cmd/deskconn`          | CLI parsing, user-facing output, and starting the daemons, installs and updates   |
| `cmd/deskconn/top`      | The `desk top` terminal UI                                                        |
| `internal/deskconn`     | Client operations the CLI runs against a machine: shell, files, mounts, ports, VPN, agents, logs, and choosing how to reach the machine |
| `internal/userd`        | The user daemon: the handlers it serves, and the machine side of the features without a package of their own |
| `internal/terminal`     | Persistent terminal sessions: the workers that own their shells, and the terminal emulator that restores their screens |
| `internal/agent`        | Finding the Claude Code and Codex sessions on this machine                        |
| `internal/thumbnail`    | Image, video and PDF thumbnails                                                   |
| `internal/notify`       | Notifications: showing one on this machine's desktop, per platform                |
| `internal/share`        | Shares through share.deskconn.com: links and keys, making one, and the machine's store and serving of them |
| `internal/rootd`        | Privileged operations: TUN devices, routes, DNS and firewall for the VPN          |
| `internal/vpnhelper`    | The client and protocol of rootd's socket, used by the CLI, the daemon and rootd  |
| `internal/vpnwin`       | What the VPN client needs from Windows: the Wintun device, routes and DNS          |
| `internal/connectivity` | Connection policy and lifecycle: cloud and standalone serving, connecting to machines and to the local daemon, credentials, machine identity, reconnects |
| `internal/common`       | The contract between client and machine: procedure names, stream messages, framing and payload encryption, and the CLI's config |
| `appkit`                | Public SDK for external DeskConn applications                                     |

Generic protocol, transport, routing and bridging belong in XConn, not here. DeskConn and the
DeskConn Hub don't import each other.

### Dependency rules

- `cmd/deskconn` may import anything here. Nothing imports it.
- `internal/common` imports no other package here. `internal/connectivity` imports only
  `internal/common`.
- `internal/deskconn` and `internal/userd` are the two ends of each feature. What both need, such
  as a procedure name or a message type, goes in `internal/common`. `internal/deskconn` never
  imports `internal/userd`; `internal/userd` uses `internal/deskconn` only where the daemon makes
  a client's request to another machine on the CLI's behalf (uploads, in `uploadproxy.go`).
- A feature's package (`internal/notify`, `internal/share`, `internal/terminal`, `internal/agent`)
  imports only `internal/common`, never `internal/userd`, `internal/deskconn` or another
  feature's package. What it needs of the daemon is passed in, as functions or a small struct
  of them (`share.Host`), not imported.
- `appkit` only re-exports from internal packages; its exported names are public API, so keep them
  compatible.

### Where code goes

- A helper used by one feature belongs in that feature's package, next to its only callers.
  `internal/common` is for what both ends of a connection have to agree on; don't add utilities
  to it.
- Keep command handlers in `cmd/deskconn` short: parse flags, call a function in
  `internal/deskconn`, print the result. Resolve the machine argument with
  `deskconn.MachineRealm` (and `deskconn.ParseMachinePath` for `machine:path`), and to reach a
  machine use `deskconn.ConnectMachineSession` with the mode `deskconn.DefaultMode` resolves
  rather than connecting in the command. Logic that can be tested without a terminal belongs in
  the package it serves.
- In the side packages, a feature's files share a prefix (`shell*.go`, `file*.go`, `mount*.go`,
  `portstream*.go`, `iptunnel*.go`, `agent*.go`, `terminal*.go`). In a feature's own package,
  files are named for what they do (`share/store.go`, `share/serve.go`) and names don't repeat
  the package's (`share.Store`, not `share.ShareStore`). Platform variants use build suffixes
  (`_linux.go`, `_darwin.go`, `_windows.go`, `_unix.go`).
- Procedure names, roles, permissions, config paths and wire formats are shared with machines,
  apps and the Hub running other versions. Moving code must not change them.
- `cloudQUICAddress` is set at build time with
  `-ldflags "-X github.com/xconnio/deskconn/internal/common.cloudQUICAddress=host:port"`: keep it
  in `internal/common`.

## Features

A feature's logic is a package of its own in `internal/`, named for the feature. The packages
on either side only connect it:

| Where                                | What                                                                     |
|--------------------------------------|--------------------------------------------------------------------------|
| `internal/<feature>`                 | The feature: its rules, state, protocol logic and tests                  |
| `internal/common/<feature>.go`       | Its procedure names, roles and wire types: what client, machine, apps and the Hub agree on |
| `internal/userd/<feature>.go`        | The daemon's handlers: decrypt, check the caller's role, call the package, encrypt the answer |
| `internal/deskconn/<feature>.go`     | The client: resolve and connect to the machine, call the package and the procedures |
| `internal/connectivity/<feature>.go` | Only if the feature changes what a role may call, or serves on the local socket |
| `cmd/deskconn/<feature>.go`          | Flags and output                                                         |

`internal/notify` and `internal/share` are laid out this way, and so is a new feature: start with
its package. Shell sessions are `internal/terminal`, and agents `internal/agent`. The older
features below still live as files in the side packages; move one into a package of its own
when it's next reworked, in a commit of its own.

| Feature                | `cmd/deskconn`                          | `internal/deskconn`                                                        | `internal/userd`                                                    | Package                 |
|------------------------|-----------------------------------------|----------------------------------------------------------------------------|---------------------------------------------------------------------|-------------------------|
| Notifications          | `notify.go`                             | `notify.go`                                                                | `notify.go`                                                         | `internal/notify`       |
| Shares                 | `share.go`                              | `share.go`                                                                 | `share.go`                                                          | `internal/share`        |
| Shell                  | `shell.go`, `shellsession.go`           | `shellclient.go`, `shell_*.go`, `terminalclient.go`, `terminalattach.go`   | `shell*.go`, `terminalstream.go`                                    | `internal/terminal`     |
| Agents                 | `agent.go`                              | `agent*.go`, `bundle.go`                                                   | `agent*.go`, `bundle.go`                                            | `internal/agent`        |
| Files and FUSE mounts  | `file.go`, `mount*.go`                  | `file*.go`, `machinepath.go`, `mount*.go`                                  | `file*.go`, `mountfs*.go`, `remotepath.go`, `thumbcache.go`, `uploadproxy.go` | `internal/thumbnail` (thumbnails only) |
| Port forwarding        | `port.go`                               | `portstreamclient.go`                                                      | `portstream.go`                                                     |                         |
| VPN                    | `vpn*.go`, `rootd.go`                   | `iptunnel*.go`, `dnsroute.go`, `rootd.go`                                  | `iptunnel*.go`, `datagram.go`                                       | `internal/rootd`, `internal/vpnhelper`, `internal/vpnwin` |
| Application management | `app.go`                                | `machine.go` (`CallMachine`)                                               | `capabilities.go`, `manifestapps.go`, `externalapps.go`, `apps*.go` |                         |
| Machines               | `machine.go`, `standalone.go`           | `machine*.go`, `standalone.go`, `helpers.go`, `format.go`                  | `machineinfo.go`, `info.go`, `battery.go`, `swap_*.go`              |                         |

A feature's tests sit in its package and test it directly; the side packages' tests check only
their wiring (roles, encryption, registration). What every feature shares stays in the side
packages: the daemon's key exchange, stream dispatch and session state in `internal/userd`, and
the machine session and mode in `internal/deskconn`. Don't copy those into a feature's package.

## Building and testing

The XConn native SDK is needed once:

```sh
make native-sdk
```

Then:

```sh
make build                      # bin/deskconn and bin/desk
make test                       # go test -count=1 ./... -v
make lint                       # golangci-lint
go test ./internal/userd -run TestBeginShellSession   # one package or test
```

Tests live next to the code they cover, as `_test.go` files in the same directory. Before sending
a change that touches platform-specific files, check the other platforms build:

```sh
GOOS=windows go vet ./...
GOOS=darwin go vet ./...
```

Keep moves of code and changes to it in separate commits, so a move can be reviewed as one.
