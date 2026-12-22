# Deploying riftwii-meet on Debian or Ubuntu

The server is one static binary and needs no database, no config file and
no secrets (it makes a random key each time it starts, so a restart just
makes consoles ask again). Only the optional stats reporting, below, takes a
secret.

1. **Build** (on any machine with Go 1.22+):

   ```sh
   make linux            # makes riftwii-meet-linux-amd64
   ```

   For another CPU, run the `go build` line from the Makefile with
   `GOARCH=arm64` (or what you need).

2. **Install** on the server. Copy the files to your own home directory
   (not /tmp, where other users could swap them), then install them:

   ```sh
   scp riftwii-meet-linux-amd64 deploy/riftwii-meet.service you@server:
   ssh you@server
   sudo install -m 0755 ~/riftwii-meet-linux-amd64 /usr/local/bin/riftwii-meet
   sudo install -m 0644 ~/riftwii-meet.service /etc/systemd/system/
   rm ~/riftwii-meet-linux-amd64 ~/riftwii-meet.service
   ```

3. **Open the port** (UDP only):

   ```sh
   sudo ufw allow 53781/udp      # if you use ufw
   ```

   Also open UDP 53781 in any cloud or hosting firewall.

4. **Start it**:

   ```sh
   sudo systemctl daemon-reload
   sudo systemctl enable --now riftwii-meet
   systemctl status riftwii-meet
   journalctl -u riftwii-meet -f
   ```

5. **Check it**: the port should be listening and the log should say so.

   ```sh
   sudo ss -ulpn | grep 53781
   journalctl -u riftwii-meet -n 5
   ```

## The public room list (optional)

Start the server with `-http 127.0.0.1:8781` to serve the read-only room
list (`/v1/rooms`, `/v1/stats`, see docs/PROTOCOL.md, "Room list"). It is
plain HTTP and **listens only on localhost**; the server warns if you bind
anything else. Publish it through the HTTPS reverse proxy already on the
box, at a path or subdomain you choose. Add the flag to `ExecStart`, then
`sudo systemctl daemon-reload && sudo systemctl restart riftwii-meet`.
Allowed origins for the website: `-http-origin https://riftwii.com`
(the default).

Caddy, at a subdomain (substitute your own host name):

```
meet.example.org {
    reverse_proxy 127.0.0.1:8781
}
```

Caddy, at a path on an existing site (`handle_path` removes the prefix):

```
example.org {
    handle_path /meet/* {
        reverse_proxy 127.0.0.1:8781
    }
}
```

nginx, at a path in an existing HTTPS `server` block:

```
location /meet/ {
    proxy_pass http://127.0.0.1:8781/;
    proxy_set_header Host $host;
    limit_except GET HEAD { deny all; }
}
```

With the subdomain example the list is at `https://meet.example.org/v1/rooms`;
with the two path examples it is at `https://HOST/meet/v1/rooms`. Check it
with `curl -s` on that URL. The UDP port still needs to be open as before;
the HTTP port 8781 must not be.

## Stats reporting (optional)

The server can send counts to a private stats collector (see README.md for
what is sent). It is off unless both flags are given. Put the collector's
Bearer secret (at least 32 bytes) in a file only root can read:

```sh
sudo install -d -m 0700 /etc/riftwii-meet
sudo install -m 0600 /dev/null /etc/riftwii-meet/report.secret
sudoedit /etc/riftwii-meet/report.secret
```

The service runs as a throwaway user, so hand it the file as a systemd
credential. `sudo systemctl edit riftwii-meet`, and add (with your
collector's address):

```ini
[Service]
LoadCredential=report-secret:/etc/riftwii-meet/report.secret
ExecStart=
ExecStart=/usr/local/bin/riftwii-meet -listen :53781 -report-url https://COLLECTOR -report-secret-file ${CREDENTIALS_DIRECTORY}/report-secret
```

Keep any other flags you use on that `ExecStart` line, then `sudo systemctl
restart riftwii-meet`. The secret travels in the request, so the URL
must be `https`; plain `http://IP:PORT` is accepted only for localhost or a
loopback or private IP address. The server follows no
redirects and uses no proxy from the environment. It logs only when
reports start failing or work again. The unit allows IPv4 only, so the
collector needs an IPv4 address.

## Running beside another server on the same machine

It is a separate service. The unit runs as its own throwaway user
(`DynamicUser`, with its own state and private tmp) and listens on its own
UDP port, **53781**. Before starting it, check nothing else is listening on
that port:

```sh
sudo ss -ulpn | grep 53781    # no output means the port is free
```

If something is there, either stop that or start this server on another
port with `-listen :PORT` in `ExecStart` and tell the RiftWii menu code the
same port. Restarting or stopping one service does not touch the other.

## Settings

Change limits by adding flags to `ExecStart` (`riftwii-meet -h` lists
them), then `sudo systemctl daemon-reload && sudo systemctl restart
riftwii-meet`. Restarting closes every room.

The log is at the default level (`info`) and holds no IP addresses, only
short keyed tags and room serial numbers. `-log-level debug` logs full
addresses; use it only briefly and tell users if you do.

Keep it behind your host's normal DDoS protection. The server limits what
each address can do, but cannot stop a flood of packets from reaching the
machine.

## Updating

Replace `/usr/local/bin/riftwii-meet` and `sudo systemctl restart riftwii-meet`.
