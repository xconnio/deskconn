# Self-hosting

Run your own cloud, then build `deskconn` pointed at it.

### 1. Run the cloud

- **Router:** [XConn](https://github.com/xconnio/xconn) with [`deploy/cloud-router/router.yaml`](../deploy/cloud-router/router.yaml).
  Point its certificate and `iam.store` paths at local files, and replace the authorized keys with your own.
- **Service:** [deskconn-services](https://github.com/xconnio/deskconn-services), with its own SQLite database.
  With `X_DEBUG=true` it logs one-time passwords instead of emailing them.
- **Web app:** [deskconn-web](https://github.com/xconnio/deskconn-web), for sign-up and approving logins.

### 2. Build the binaries against it

```bash
make build CLOUD_QUIC_ADDRESS=127.0.0.1:8081   # builds bin/deskconn and bin/desk
```

`CLOUD_QUIC_ADDRESS` is the router's QUIC address, baked in as the default. For a stack on another machine, use its
`host:port`. Local addresses (`127.0.0.1`, `localhost`, `::1`) skip TLS verification, because the local router uses a
self-signed certificate; any other host needs a router certificate the client trusts.

Setting `DESKCONN_CLOUD_QUIC_ADDRESS` at runtime overrides the built-in address without rebuilding:

```bash
DESKCONN_CLOUD_QUIC_ADDRESS=127.0.0.1:8081 desk ls
```

WebRTC uses a public STUN server only. To also relay through your own TURN server, set it in the environment.
`DESKCONN_TURN_URL` accepts a comma-separated list:

```bash
export DESKCONN_TURN_URL=turn:turn.example.com:3478 DESKCONN_TURN_USERNAME=<user> DESKCONN_TURN_PASSWORD=<password>
```

The deskconn service doesn't inherit your shell's environment; add the variables to it with
`systemctl --user edit deskconn`:

```ini
[Service]
Environment=DESKCONN_TURN_URL=turn:turn.example.com:3478
Environment=DESKCONN_TURN_USERNAME=<user>
Environment=DESKCONN_TURN_PASSWORD=<password>
```

### 3. Create an account and attach

Sign up in your web app; the one-time password is in the service's log.

Then follow [Getting started](../README.md#getting-started) from step 2 with the binaries from `bin/`, and run the daemon in the
foreground:

```bash
systemctl --user stop deskconn   # if the official release is installed; it shares ~/.deskconn
bin/desk machine attach   # approved in the browser
bin/desk auth login       # approved again: attach does not log the CLI in
bin/desk serve managed
```

Don't run `desk self update` on these builds: it installs the official release, which connects to
`api.deskconn.com`.

