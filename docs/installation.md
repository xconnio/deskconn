# Installation and local configuration

```bash
# On Apple Silicon macOS and Linux.
curl -fsSL https://get.deskconn.com/install.sh | sh
```

```powershell
# On Windows.
irm https://get.deskconn.com/install.ps1 | iex
```

For a minimal installation, which serves no apps or features until you turn them on with `desk setup`, pass
`--minimal` (`-Minimal` on Windows):

```bash
curl -fsSL https://get.deskconn.com/install.sh | sh -s -- --minimal
```

```powershell
& ([scriptblock]::Create((irm https://get.deskconn.com/install.ps1))) -Minimal
```

On Linux, this installs one binary, `deskconn`, to `~/.local/lib/exec`, with `desk` on your `PATH`
(`~/.local/bin/desk`) a symlink to it. It's the CLI, and `desk serve managed|standalone` runs the daemon:

| Command                    | Role                                                                                                 |
|----------------------------|------------------------------------------------------------------------------------------------------|
| `desk`                     | The CLI                                                                                              |
| `desk serve managed`       | User daemon, run by the `deskconn` systemd user service at login                                     |
| `desk serve standalone`    | User daemon serving the machine directly, without the cloud (see below)                              |
| `desk serve privileged`    | Privileged helper (`deskconn-rootd`), started by `desk vpn` with `sudo` as `deskconn-rootd.service`  |

`desk serve privileged` is hidden: only `desk vpn` runs it. Plain `desk serve` and its `--mode` flag still work
for a few releases, printing a notice that names the new form.

On macOS, the user daemon runs as the
`com.deskconn.deskconn` launchd agent in your login session, with logs in
`~/Library/Logs/deskconn/deskconn.log`. The root helper and VPN serving are unavailable on macOS.
DeskConn needs Full Disk Access (System Settings > Privacy & Security > Full Disk Access):
without it, macOS asks separately the first time the daemon reads each protected folder (Desktop, Documents,
Downloads, external drives, ...).

On Windows, this installs the same binary to `%LOCALAPPDATA%\deskconn`, along with the [Wintun](https://www.wintun.net)
driver that `deskconn vpn connect` uses, adds it to your `PATH`, and registers the user daemon as the `DeskConn` scheduled
task, which starts at logon. Use `deskconn` there instead of `desk` — `desk` is reserved by Windows for Display Settings
(`desk.cpl`) and can't be safely overridden.

On Linux, the daemon's logs are in the journal: `journalctl --user -u deskconn`.

`deskconn vpn connect` brings up a UAC prompt, and while a tunnel is up Windows asks the tunnel's DNS resolvers first
(a Linux exit node's own, or public resolvers through a Windows one), though its smart multi-homed name resolution may
still send lookups to other adapters' resolvers too. `deskconn vpn serve` needs no prompt or driver: it runs inside the
daemon, as a userspace NAT that carries TCP, UDP and ping.

## Choosing what the machine serves

A new machine serves every app and feature: each stays on until it's disabled. `desk setup` lists them, ticked when
they're on, for you to untick what this machine shouldn't serve. Without a terminal, pass the choice:
`desk setup --enable files,terminal,ports`, `--all` or `--none`. The minimal installation (`--minimal`, or
`-Minimal` on Windows) runs `desk setup --none` on a machine that wasn't set up yet, so it serves nothing until you
turn things on; reinstalling over a set-up machine keeps its choice either way. Apps and features that show up
later, in an update or from another process, start on, unless `desk setup` left something off: then what it didn't
enable stays off, until it's enabled.

| Id                 | Kind    | What enabling it lets clients do                                    |
|--------------------|---------|---------------------------------------------------------------------|
| `files`            | app     | Browse, copy, edit and mount files (`desk file`)                    |
| `terminal`         | app     | Shells and persistent terminals (`desk shell`)                      |
| `resource-monitor` | app     | See and signal processes, list installed apps                       |
| `text-editor`      | app     | Edit text files and see their git changes (needs `files`)           |
| `code-review`      | app     | Review uncommitted changes and commits in git repos (needs `files`) |
| `claude`, `codex`  | app     | List, resume and remove agent sessions (needs `terminal`; listed if installed) |
| `ports`            | feature | Port forwarding to and from the machine (`desk port`)               |
| `ssh-agent`        | feature | SSH agent forwarding into shells (needs `terminal`)                 |
| `logs`             | feature | Stream the daemon's logs (`desk machine logs`)                      |
| `notify`           | feature | Show notifications sent to the machine (`desk notify`)              |
| `share`            | feature | Share files, folders and secrets by link (`desk share`)             |
| `vpn`              | feature | Serve as a VPN exit node (`desk vpn serve`)                         |

While one is off, the daemon doesn't register its procedures at all. Apps other processes register, like
deskconn-media's, follow the same rule; a manifest app is enabled when it's registered. The machine's owner and
admins can change them remotely as well, in the web app's settings or with `desk app`:

```sh
desk app disable office terminal notify files   # no shell, notifications or file browser
desk app enable office --all                     # everything on
desk app disable office --all                    # everything off
```

Disabling one disables what needs it too (Terminal takes SSH agent forwarding, Claude and Codex with it).

## Authentication

All cloud connections use CryptoSign (Ed25519). `desk auth login` generates a
keypair and prints a URL and a code. Open the URL on any device, log in, enter
the code and approve, and the CLI stores the private key in `~/.deskconn/id_ed25519`.
The private key never leaves the machine. Pass `--no-browser` to only print the URL.

## Credential files

All credentials and configuration are stored under `~/.deskconn/`:

| File                    | Contents                                                                |
|-------------------------|-------------------------------------------------------------------------|
| `credentials.json`      | Machine attach credentials (realm, authid, keypair) used by the daemon  |
| `id_ed25519`            | CLI private key, username, and key expiry                               |
| `id_ed25519.pub`        | CLI public key, username, and account name                              |
| `config.yml`            | Machine list and aliases, and standalone machines (`desk machine add`) with their private keys or passwords |
| `standalone-users.db`   | Standalone mode's users added through its API, with their keys and salted password hashes |
| `principals.json`       | Local CryptoSign principals (used by the local WAMP router)             |
| `capabilities.json`     | Which apps and features are enabled (`desk setup`, `desk app enable`), whether the machine was set up, and whether apps that show up later start off |
| `manifests/`            | Registered manifest apps                                                |
| `settings.db`           | Each user's frontend settings kept on the machine (open windows, dock)  |
| `deskconn.sock`         | Local Unix socket, or private Windows endpoint credentials              |

