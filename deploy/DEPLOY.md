# Deploying riftwii-meet on Debian or Ubuntu

The server is one static binary and needs no database, no config file and
no secrets (it makes a random key each time it starts, so a restart just
makes consoles ask again).

1. **Build** (on any machine with Go 1.22+):

   ```sh
   make linux            # makes riftwii-meet-linux-amd64
   ```

   For another CPU, run the `go build` line from the Makefile with
   `GOARCH=arm64` (or what you need).

2. **Install** on the server:

   ```sh
   scp riftwii-meet-linux-amd64 server:/tmp/riftwii-meet
   scp deploy/riftwii-meet.service server:/tmp/
   ssh server
   sudo install -m 0755 /tmp/riftwii-meet /usr/local/bin/riftwii-meet
   sudo install -m 0644 /tmp/riftwii-meet.service /etc/systemd/system/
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
