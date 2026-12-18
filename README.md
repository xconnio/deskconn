# DeskConn

DeskConn makes your computers accessible from a CLI, web browser, or mobile app.
Open shells, manage files, forward ports, and use remote applications through
one interface, whether your machines are nearby or on another network.

Built on [XConn](https://github.com/xconnio/xconn), DeskConn automatically attempts
a direct peer-to-peer connection to your machine, using the Hub's routed path
while it connects or when a direct connection isn't available. Use the hosted
service, self-host the stack, or run a machine in standalone mode without an
account.

## Capabilities

- **Shells and commands:** open interactive terminals and run remote commands.
- **Files:** browse, upload, download, and edit files on your machines.
- **Sharing:** share a file, folder or secret as a link to share.deskconn.com, for anyone with
  the link or only for named users; it downloads straight from your machine while it's online.
- **Networking:** forward ports and connect through VPN exit nodes.
- **Machine tools:** inspect resources and logs, and manage agent sessions.
- **Notifications:** show a notification on one of your machines, for example when a long
  task finishes: `desk notify laptop "Build done"`.
- **Extensible apps:** connect separate application processes to the local daemon,
  or provide YAML interfaces for existing procedures.

Feature availability varies by operating system; see the
[platform and installation notes](docs/installation.md).

## How it works

The daemon runs on each managed machine and exposes its tools to clients.
Clients automatically attempt a direct connection, with the relay router
providing a routed fallback.

```mermaid
flowchart LR
    C["CLI / Web / Mobile"]
    H["DeskConn Hub<br/>Relay router"]
    D["Machine daemon"]
    A["Local apps"]

    C <-->|"Routed fallback"| H
    H <--> D
    C <-->|"Automatic direct connection"| D
    D <-->|"Local connection"| A
```

Direct connections currently use WebRTC.

This repository contains the `desk` CLI and machine daemon in one executable,
plus the `appkit` package used by external applications.
The cloud router runs [XConn](https://github.com/xconnio/xconn) with
[`deploy/cloud-router`](deploy/cloud-router). The
[cloud service](https://github.com/xconnio/deskconn-services),
[web client](https://github.com/xconnio/deskconn-web), and
[mobile client](https://github.com/xconnio/deskconn-mobile) live in separate
repositories.

## Installation

On Apple Silicon macOS and Linux:

```sh
curl -fsSL https://get.deskconn.com/install.sh | sh
```

On Windows, use PowerShell:

```powershell
irm https://get.deskconn.com/install.ps1 | iex
```

On Windows, use `deskconn` in place of `desk` in the examples below.

Every app and feature starts on; turn off what the machine shouldn't serve with `desk setup`. For a minimal
installation, with everything off until you turn it on, pass the installer `--minimal` (`-Minimal` on Windows):

```sh
curl -fsSL https://get.deskconn.com/install.sh | sh -s -- --minimal
```

```powershell
& ([scriptblock]::Create((irm https://get.deskconn.com/install.ps1))) -Minimal
```

See [choosing what the machine serves](docs/installation.md#choosing-what-the-machine-serves).

See [installation details](docs/installation.md) for service management, platform
limitations, and configuration paths.

## Getting started

1. Create an account at [web.deskconn.com](https://web.deskconn.com) or in the mobile app.
2. On each machine you want to reach, attach it to your account. It prints a URL and a code:
   open the URL on any device (it opens in your browser when it can), log in, enter the code
   and approve. This works over SSH too:

   ```sh
   desk machine attach
   ```

   That approval is for the attach alone: it doesn't log the CLI in on that machine.

3. On the computer you connect from, log in the CLI. This is its own approval, done the same
   way:

   ```sh
   desk auth login
   ```

   When your account has no machines yet, login offers to attach this computer too, without
   asking you to approve again.

4. Find your machines and open a shell:

   ```sh
   desk ls
   desk shell <machine>
   ```

Use `desk top` for an interactive view of your machines, or `desk --help` to
explore the other commands.

To share, pass the link `desk share` prints:

```sh
desk share ~/report.pdf                         # anyone with the link, for 7 days
desk share laptop:photos --for a@example.com    # only that user, once signed in
echo "db-pass" | desk share --secret            # revealed once
desk share --secret DB_USER=app DB_PASS=db-pass # key-value pairs, in one link
desk share --secret A=1 B=2 --hide B            # B is dots on the page until shown
desk share --secret --hide-all < .env           # all hidden, and out of the shell history
desk share --list                               # --all adds expired, used up and revoked ones
desk share --revoke <id>
```

Whoever opens a shared folder browses it live, one folder at a time, with thumbnails and image,
video and audio previews streamed from this machine, and saves its files one by one; only that
folder is reachable, never what's beside it or behind a symlink. Thumbnails of videos and PDFs
need `ffmpeg` and `pdftocairo` (poppler-utils) here, as in the Files app.

## Deployment and apps

- [Standalone mode](docs/standalone.md): serve a machine directly using configured
  users, without an account or the Hub.
- [Self-hosting](docs/self-hosting.md): run your own router, cloud service and web app.
- [Adding an app](docs/apps.md): expose local application procedures and build
  manifest-based interfaces.

## Development

Building requires Go, cgo, a C compiler, pkg-config, and the XConn native SDK.
See [native build instructions](docs/native-xconn.md) for platform setup and
custom SDK locations.

```sh
make native-sdk
make build
make test
make lint
```

On Linux and macOS, `make build` produces `bin/deskconn` and `bin/desk`; on Windows,
it produces `bin/deskconn.exe`. See the [self-hosting guide](docs/self-hosting.md)
to build against your own router.
