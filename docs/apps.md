# Adding an app

Apps beyond the daemon's own (Files, Terminal, Resource Monitor, Text Editor) run as their own processes, like
[deskconn-media](https://github.com/xconnio/deskconn-media) and
[deskconn-remote-control](https://github.com/xconnio/deskconn-remote-control).
An app needs no code in deskconn: it connects to the daemon's local socket, registers its procedures there, and
tells the daemon which apps it serves. The daemon lists them to clients (the web app shows an app only while
it's listed and enabled), owners and admins enable or disable them (`desk app enable|disable`), and xconn exposes
their procedures over routed and direct connections.

1. **Connect** to the local daemon with `appkit.Connect` (realm `local.deskconn`).
   This uses a Unix socket, or authenticated loopback yamux on Windows.
   Reconnect when the daemon restarts.
2. **Register a key exchange.** deskconn only supports end-to-end encrypted apps: the daemon refuses an app without one.
   Clients call it with their X25519 public key and get the app's; both sides derive their keys with HKDF-SHA256,
   `frontendToBackend` for requests and `backendToFrontend` for results. Every other procedure takes its request as a
   single encrypted JSON argument (nonce + ChaCha20-Poly1305 ciphertext, empty or absent when there is none) and returns
   a single encrypted JSON result. Keys are per caller session.
3. **Register the apps** by calling `local.deskconn.app.register` with a JSON list:

   ```json
   [{"id": "pictures", "name": "Pictures", "key_exchange": "com.deskconn.media.key.exchange",
     "requires": ["files"]}]
   ```

   `requires` are apps this one can't work without (it's disabled with them). Like everything the machine serves, an
   app starts enabled unless `desk setup` left something off (see
   [choosing what the machine serves](installation.md#choosing-what-the-machine-serves)); it's disabled with
   `desk setup` on the machine or by an owner or admin. Ids must be unique on the machine. The apps are listed until
   the app's session leaves.
4. **Follow enabled apps.** Call `com.deskconn.capabilities.list` for every app's
   `{"id", "name", "kind", "enabled", "key_exchange", "requires"}`; `kind` is `app` for apps and `feature` for what
   clients use without an app of its own (port forwarding, logs, VPN, ...), which the web app keeps out of its launcher. It's end-to-end encrypted with the daemon's own key exchange,
   `com.deskconn.key.exchange` (`appkit.ProcedureKeyExchange`). Subscribe to
   `com.deskconn.capabilities.on_change`, published with the same list whenever an app is enabled or
   disabled. Register an app's procedures while it's enabled and unregister them while it's disabled; keep the key
   exchange registered.

Procedures under `com.deskconn.` are reachable by remote clients (and `com.deskconn.admin.` by
the machine's owner and admins only), and so are the app prefixes the Hub allows
(`com.deskconn.remotecontrol.` and `com.deskconn.media.`), so the key exchange and the app's procedures go under one of them.
Everything else on the socket, such as `local.deskconn.*`, stays local.

In Go, the `github.com/xconnio/deskconn/appkit` package has what an app needs: the connection (`appkit.Connect`), the
procedures above, and `appkit.Encryption`, which does step 2:

```go
session, err := appkit.Connect(ctx, cfgDirectory)
enc := appkit.NewEncryption()
if err := enc.Register(session, "com.deskconn.media.key.exchange"); err != nil {
    return err
}
handler := enc.Encrypted(func(ctx context.Context, req []byte) (any, error) {
    // req is the decrypted JSON request; the result is sent back as encrypted JSON.
    return map[string]string{"hello": "world"}, nil
})
resp := session.Register("com.deskconn.media.hello", handler).Execute()
```

A client finds the app's key exchange in the apps list, then calls it before the app's procedures:

```go
keys, err := appkit.ClientKeyExchange(session, keyExchange)
result, err := appkit.EncryptedCall(session, "com.deskconn.media.hello", nil, keys)
```

### Manifest apps

An app that only needs a UI over procedures other apps already serve can be a manifest app instead: a directory of
YAML with an `app.yaml` at its root, which clients render with
[deskconn-app-engine](https://github.com/xconnio/deskconn-app-engine). It runs no process of its own. Owners and admins
register it on a machine, where it's stored in `~/.deskconn/manifests` and listed, enabled and disabled like any
other app:

```bash
desk app register office ./remote-control
desk app ls office
desk app unregister office remote-control
```

`desk app` goes through the local daemon. The procedures that list, watch, enable, register and unregister apps are all
end-to-end encrypted, so the router in between can't read them.
