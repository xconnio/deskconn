# Connect to the cloud router

Use `xconn://api.deskconn.com` for native and browser clients. XConn terminates
TLS on all four transports. QUIC and WebTransport reach UDP 443 directly.
On TCP 443, nginx reads the hostname from the TLS handshake (SNI) and
forwards the encrypted connection to the router on `127.0.0.1:8086`.
Native clients use Yamux there. Browsers use WebSocket with Yamux support.
The old plaintext WebSocket listener remains on `127.0.0.1:8085`.

## Host nginx configuration

The deployment workflow updates the router and Docker Compose. The host
manages nginx separately. Install `libnginx-mod-stream` and include
`/etc/nginx/deskconn-sni.conf` at the top level of `/etc/nginx/nginx.conf`,
outside `http`. The production file contains the following configuration.

```nginx
stream {
    map $ssl_preread_server_name $deskconn_target {
        api.deskconn.com 127.0.0.1:8086;
        default          127.0.0.1:8443;
    }
    log_format sni '$remote_addr [$time_local] $ssl_preread_server_name $upstream_addr $status';
    server {
        listen 443;
        listen [::]:443;
        ssl_preread on;
        proxy_pass $deskconn_target;
        proxy_timeout 1h;
        access_log /var/log/nginx/deskconn-sni.log sni;
    }
}
```

Only the stream listener binds public TCP 443. Other HTTPS sites must
listen on `127.0.0.1:8443 ssl` before reloading nginx. Keep the API's port
80 redirect. The API hostname no longer serves an nginx HTTPS index.
TCP backends see the proxy address. The stream log records the client IP.

## Verify the deployment

Run `nginx -t` on the host. After any nginx changes, reload with
`systemctl reload nginx`. Check that a native client can join
`com.deskconn` at `yamuxs://api.deskconn.com:443` to test TCP independently
of QUIC. Verify the WebSocket upgrade in a browser console on the site.

```js
const ws = new WebSocket('wss://api.deskconn.com/', ['io.xconn.1', 'wamp.2.msgpack'])
ws.onopen = () => {
  console.log(ws.protocol)
  ws.close()
}
```

Expect `io.xconn.1`. With UDP blocked, the web app should report `yamux` on
the XConn session and RPC byte streams should still work.
