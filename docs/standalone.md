# Standalone mode (no cloud)

`desk serve standalone` serves a machine directly, without an account or the cloud, to its users: with a
password, or with a key from `desk keygen`. Shell, files, ports, agents, logs and direct connections work as
usual.

## Quick start

On the machine, serve it to one user, an admin, on the default listeners: yamux on TCP port 18080 (without
TLS) and QUIC on UDP port 18081. Without `--public-key`, the password is typed in, never given on the command
line:

```bash
desk serve standalone                                  # you, password typed in
desk serve standalone --username alice                 # alice, password typed in
desk serve standalone --public-key KEY                 # you, with a key (desk keygen prints KEY)
desk serve standalone --username alice \
  --public-key KEY1 --public-key KEY2 --ask-password   # alice, a key or a password
```

At startup it logs the command to add the machine on a client, and how its admin adds more users:

```
standalone: alice (admin) logs in with a password
standalone: on a client:  desk machine add <machine> --url quic://<host>:18081 --cert-hash <fingerprint> --username alice
standalone: alice can add users while this runs:  desk machine user add <machine> <username> --public-key KEY
```

With no terminal to type a password in, give `--public-key`, or use a config file.

## Config file

Anything beyond one user and the default listeners goes in a config file, which can't be combined with the
quick-start flags:

```bash
desk serve standalone init                      # writes ./deskconn.yaml, with every setting explained
desk serve standalone --config deskconn.yaml
```

```yaml
tls:                        # the certificate every TLS listener uses
  cert: /etc/deskconn/cert.pem
  key: /etc/deskconn/key.pem
listen:                     # each transport listed is served
  yamux: 0.0.0.0:18080      # TCP, no TLS
  quic: 0.0.0.0:18081       # UDP, uses tls:
  webtransport:             # UDP, with its own certificate
    address: 0.0.0.0:18082
    cert: /etc/letsencrypt/live/desk.example.com/fullchain.pem
    key: /etc/letsencrypt/live/desk.example.com/privkey.pem
users:
  - username: alice
    password: change-me
    role: admin
  - username: bob
    authorized-keys:
      - 65160c38...
terminal:
  history: 16MiB            # each persistent terminal session's history; 0 keeps none
  history-total: 256MiB     # all sessions'
```

- A transport is served only if `listen:` lists it. Without `listen:` at all, yamux and QUIC are served on their
  default ports; an empty `listen: {}` or an unknown transport is an error.
- Without `tls:`, the TLS listeners use the machine's self-signed certificate, generated once and kept in
  `~/.deskconn`, which clients pin with `desk machine add --cert-hash`.
- A listener can have its own certificate instead, given as `address`, `cert` and `key`. Browsers accept a
  self-signed WebTransport certificate only by hash and only if it's valid for at most 14 days, so WebTransport
  may need a CA-issued certificate while QUIC keeps the long-lived pinned one. `cert` and `key` go together, on a
  listener and in `tls:`. yamux has no TLS, so it takes neither.
- Relative paths are relative to the config file.

`desk serve managed --config FILE` takes the same file with only `terminal:`.

## Adding the machine on a client

On the client, add the machine by name. Nothing connects yet, so the machine can be offline:

```bash
desk keygen                       # a key pair: the public key goes to the machine (--public-key or authorized-keys)
desk machine add office --url quic://203.0.113.5:18081 --username alice \
  --cert-hash <fingerprint> --private-key <private-key>
```

Then use it by name, like a machine of your account. Signed in or not, `desk ls` lists it with the mode
`standalone`:

```bash
desk shell office
desk machine ping office
desk file cp ./notes.txt office:/tmp/notes.txt
```

`--username` defaults to your user name on the client. Leave out `--private-key` to be asked for the user's
password instead, which `desk machine add` saves in `~/.deskconn/config.yml` (readable only by you) beside any
private key, so connecting never asks. Leave out `--cert-hash` to verify the machine's certificate against the
system's trusted CAs instead of pinning it. `--url yamux://203.0.113.5:18080` connects over yamux instead, for
networks that block UDP; it has no TLS, so there's no certificate to pin. `--url https://host:port` connects over
WebTransport. `desk machine remove office` removes the machine from the client again.

While the local daemon (`desk serve managed`) runs, commands reach a standalone machine through its persistent
connection, as they do a machine of your account: `desk machine connect office` connects ahead of time, `desk ls`
shows since when, and the daemon reconnects if the machine goes away, signed in or not. Without the daemon, each
command connects on its own, except `desk top`, which needs the daemon.

A standalone machine's name can't be a name, alias or the start of an ID of one of your account's machines. If one
of those gets the same name later, the CLI refuses to guess and `desk ls` warns about it: reach the managed machine
by its full ID, or remove the standalone machine and add it again under another name.

## Users

The machine's admins (the quick-start user, and the config file's users with `role: admin`) can add and remove
users while it's served, from any client that has the machine added as an admin:

```bash
desk machine user list office
desk machine user add office bob --public-key KEY      # bob logs in with that key
desk machine user add office carol                     # carol's password, typed in
desk machine user remove office bob
```

The users added are members, kept in `~/.deskconn/standalone-users.db` beside the fixed users, which only the
config file or the quick-start flags change. `desk machine user role` is for managed machines: a standalone
machine's admins are made in its config file.

Behind these are the `com.deskconn.admin.users.list`, `.add` and `.remove` procedures. They take plain
arguments, so any WAMP client that speaks yamux, QUIC or WebTransport can call them. Standalone mode doesn't serve
WebSocket or RawSocket: shell, files, ports and the other features that use streams need one of those transports.

## Older forms

`desk serve --mode standalone`, `--user`, `--transport`, the `--…-address` and `--tls-…` flags, and
`--terminal-history` still work for a few releases, each printing a notice that names its new form. So does a
config file with `mode:`, if it matches the subcommand, and with `tls-cert` and `tls-key` under `listen:`.
