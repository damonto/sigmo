# Sigmo

[![Latest release](https://img.shields.io/github/v/release/damonto/sigmo.svg)](https://github.com/damonto/sigmo/releases/latest)
[![Source license](https://img.shields.io/badge/source-MIT-yellow.svg)](LICENSE)

Sigmo (formerly Telmo) is a self-hosted cellular modem manager for Linux.
Use it from your browser, the [iOS app](apps/ios/README.md), or the HTTP API.

- **SIMs and eSIMs** — Switch SIM slots and download, activate, or delete eSIM profiles.
- **Messaging** — Send and receive SMS, run USSD codes, and forward messages
  to Telegram, email, or a webhook.
- **Mobile data** — Choose a network, reconnect automatically, and track data usage.

With **Sigmo Pro**, you can make calls over LTE (VoLTE) or Wi-Fi (VoWiFi)
and use eSIM Quick Transfer to move a line from a physical SIM or eSIM to a
new eSIM. These features require compatible hardware and carrier support.

## eSIM hardware

For 10% off, use `esimcyou` at [eSTK.me](https://store.estk.me?code=esimcyou)
or `DAMON` at [9eSIM](https://www.9esim.com/?coupon=DAMON).

## Quick start

Connect a QMI or MBIM modem to your Linux host, then choose an installation method.

> [!IMPORTANT]
> New installations allow access without signing in. Keep port `9527` private
> until you [set up authentication](DEPLOYMENT.md#authentication).

### Linux binary

The binary includes the web interface. This example is for x86-64 Linux.
For other architectures, choose the matching file from the
[latest release](https://github.com/damonto/sigmo/releases/latest).

```sh
curl -fLO https://github.com/damonto/sigmo/releases/latest/download/sigmo-linux-amd64.gz
gzip -d sigmo-linux-amd64.gz
sudo install -m 0755 sigmo-linux-amd64 /usr/local/bin/sigmo
sudo /usr/local/bin/sigmo --listen-address=127.0.0.1:9527 --db-path=/var/lib/sigmo/sigmo.db
```

### Docker Compose

Save [compose.yaml](compose.yaml) in an empty directory and run the command
below from there. The privileged container uses host networking, listens on
all interfaces, and stores data in `./data`.

```sh
docker compose up -d
```

### First use

Open [http://127.0.0.1:9527](http://127.0.0.1:9527) on the Linux host and
select your modem under **Devices**. Set up one-time codes (OTP), OIDC,
or Cloudflare Access under **Settings → Authentication**.

## Guides

- [Run as a systemd service](DEPLOYMENT.md#systemd) · [Share a modem](DEPLOYMENT.md#sharing-a-modem) · [Update Sigmo](DEPLOYMENT.md#updates)
- [Default route and DNS](internal/pkg/internet/DEFAULT_ROUTE.md) · [Dual dial on USB QMI modems](internal/pkg/internet/DEFAULT_ROUTE.md#dual-dial)
- [Build from source](DEPLOYMENT.md#build-from-source) · [Web](apps/web/README.md) · [iOS](apps/ios/README.md) · [Sigmo API](api/README.md)

## License

Sigmo's original source code is [MIT-licensed](LICENSE). The combined binary
includes GPLv3 libraries. See the [distribution requirements](THIRD_PARTY_NOTICES.md)
and [AMR codec notices](AMR_LICENSES.txt).
