# Browser connections to the cloud router

Use `xconn://api.deskconn.com` for the browser Hub URL. WebTransport connects to
`/xconn` over UDP 443. WebSocket connects to `/` over TCP 443. The host's nginx
terminates TLS and forwards the upgrade to the router on `127.0.0.1:8085`.

After deploying the router, add these locations to the existing HTTPS server
for `api.deskconn.com`. Keep the existing `/ws` location. Ordinary requests
to `/` continue to use the site's index.

```nginx
location = / {
    error_page 418 = @xconn;
    if ($http_upgrade ~* ^websocket$) { return 418; }
}

location @xconn {
    proxy_pass http://127.0.0.1:8085;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection "upgrade";
    proxy_read_timeout 3600s;
    proxy_send_timeout 3600s;
}
```

Run `nginx -t && systemctl reload nginx` on the host. Verify the upgrade in a
browser console on the site.

```js
const ws = new WebSocket('wss://api.deskconn.com/', ['io.xconn.1', 'wamp.2.msgpack'])
ws.onopen = () => {
  console.log(ws.protocol)
  ws.close()
}
```

Expect `io.xconn.1`. With UDP blocked, the web app should report `yamux` on
the XConn session and RPC byte streams should still work.
