# Deploy Sigmo on Linux

Follow the [quick start](README.md#quick-start) to install the binary or run
Docker Compose. Sigmo needs read and write access to the modem's QMI or MBIM
device. Managing cellular connections also requires permission to configure
network interfaces and routes.

## Authentication

A fresh installation has no sign-in requirement. Restrict access to port
`9527` during setup. The [Compose file](compose.yaml) and [systemd unit](init/systemd/sigmo.service)
both start Sigmo on all interfaces by default. For local access only, use
`--listen-address=127.0.0.1:9527`. Run `sigmo --help` to see all startup options.

Choose a method in **Settings → Authentication**. Use **Test** before saving.
For remote access, use HTTPS. If you run a reverse proxy, preserve the public
`Host` and pass the original scheme in `X-Forwarded-Proto`.

### One-time codes

Add and enable a delivery channel under **Settings → Notification**. Select
**OTP** in **Authentication** and choose where to send login codes. You can
use different channels for SMS forwarding and login codes.

### OIDC

1. Register a confidential client with the callback URL
   `https://<Sigmo host>/api/v1/auth/oidc/callback`.
2. Select **OIDC** and enter the HTTPS issuer, client ID, client secret, and
   allowed subject identifiers (`sub`).

### Cloudflare Access

1. Protect Sigmo with a Cloudflare Access self-hosted application and block
   direct access to the origin.
2. Enable Managed OAuth and Dynamic Client Registration with
   `https://sigmo.952007.xyz/auth/callback` as the callback for iOS.
3. Select **Cloudflare Access** in Sigmo and enter the team URL, application
   audience (`AUD`), and allowed subject identifiers (`sub`).

## systemd

The [service](init/systemd/sigmo.service) runs as root and uses the same
binary and database paths as the [Linux binary example](README.md#linux-binary).
Stop the foreground process first. From the repository root, run the following
commands to start Sigmo and enable it at boot.

```sh
sudo install -m 0644 init/systemd/sigmo.service /etc/systemd/system/sigmo.service
sudo systemctl daemon-reload
sudo systemctl enable --now sigmo
```

## Updates

Sigmo stores settings, messages, and call history in `sigmo.db`. Keep
`device.identity` beside the database to retain device authorization.

| Installation                    | Data directory                                   |
| ------------------------------- | ------------------------------------------------ |
| Linux binary example or systemd | `/var/lib/sigmo`                                 |
| Docker Compose                  | `./data` beside `compose.yaml`                   |
| Binary without `--db-path`      | `$XDG_DATA_HOME/sigmo` or `~/.local/share/sigmo` |

Standalone releases check for signed updates on GitHub. If you still use the
former Pro download service, stop Sigmo, replace the executable with the
[latest release](https://github.com/damonto/sigmo/releases/latest), and restart
with the same database path. [Development builds](https://github.com/damonto/sigmo/releases/tag/dev)
are also available.

For Docker Compose, run these commands in the directory containing `compose.yaml`.

```sh
docker compose pull
docker compose up -d
```

## Sharing a modem

Sigmo reuses the system QMI or MBIM proxy when available. Otherwise, it
provides a shared proxy for root and clients running as the Sigmo user.
Use `qmicli -p` or `mbimcli -p` with the modem's device path. Reconnect clients
of the built-in proxy after restarting Sigmo.

With host networking, the container and host can share the same proxy.
Keep the device mounts in [compose.yaml](compose.yaml) so Sigmo can discover
and access the modem.

### Local Vesta cards on Linux

A modem can use a remote USIM even when its firmware cannot route eSIM
management commands to that card. Enable the reader's Unix socket to send
those commands directly to Vesta while the modem continues to handle USIM
authentication. The QMI proxy needs no extensions.

- Add `--uim-remote-unix-socket --slot 1` to the Vesta Remote UIM command.
  Use a single-port card and configure a download identity for provisioning.
- Run both processes under the same UID with access to the same device
  nodes and the same private directory at `/run/vesta`. If Vesta cannot
  create it, pre-create it with mode `0700` and the reader's UID as owner.
  Bind-mount this directory at `/run/vesta` in any container.
- Wait for the first acknowledged card response and check the EID and active
  ICCID. A modem can still be reading SIM files after reporting the ICCID.
  Inventory requests retry for up to 45 seconds if the reader reports a busy
  exchange on the first attempt, or six seconds during activation. These
  retries only apply to reads. If the reader remains unavailable, the request
  returns HTTP 503.

The service remembers a reader assignment until it restarts. A missing
reader or conflicting EID blocks management to avoid writing to a different
SIM. To return to a physical SIM, stop the reader, check for stale sockets,
restart the service and verify the card again.

Reads, notification delivery, SM-DS discovery and downloads can run online.
Enabling, disabling, renaming or deleting a profile interrupts service.
After a lost reply, check the profile list and pending notifications before
trying again. The service never automatically replays a write.

For TS.43 transfers, use an independent network connection. The carrier
may require source deletion before installation. Confirm the exact source
ICCID before approving deletion. With no fallback profile, the source
modem may lose service. Check both cards and the carrier order after an
interruption.

## Build from source

Install the Go version in [go.mod](go.mod), plus Node.js and Bun as described
in the [Web guide](apps/web/README.md). From the repository root, build the
web interface before starting the server.

```sh
(cd apps/web && bun install --frozen-lockfile && bun run build --mode prod)
go run . --listen-address=127.0.0.1:9527 --db-path=./sigmo.db --debug
```

For a local container image, run `docker build -t sigmo:local .`.
