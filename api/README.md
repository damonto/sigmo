# Sigmo API

This Worker provides encrypted carrier configurations, carrier logos, native
push, and the iOS sign-in callback. It also owns Telegram device pairing and
signed Pro leases.
See [carrier configuration publishing](#carrier-configuration-publishing)
for the storage secret, upload script, and deployment commands. The R2 bucket must
stay private: do not enable an `r2.dev` hostname, public bucket access, or a custom
domain for it. The Worker keeps a normalized carrier catalog at
`carrier-logos/catalog.json` and serves proxied PNGs through `/logo/:plmn`.

The default API address is `https://sigmo.952007.xyz`.
Deploy this API update before releasing backends and clients that use the new
address. Problem Details type URIs also use `https://sigmo.952007.xyz/problems/`.

## Resources

Run the API commands from this directory with Bun and Node.js 22.19 or newer.
Use `bunx cf auth login` to authenticate before running remote commands.

The checked-in Worker configuration expects:

- D1 database: `sigmo` (the retired `sigmo-licenses` database remains available for migration recovery)
- private R2 bucket: `sigmo`
- Telegram bot username: `SigmoProBot`

Create new resources only when they do not already exist:

```bash
bunx cf d1 create --name sigmo
bunx cf r2 buckets create --name sigmo
```

If D1 is recreated, update the DB binding in `cloudflare.config.ts` and the
`migrate:production` script in `package.json` with the returned database ID.
Apply the schema before deploying the Worker:

```bash
bun run migrate:production
```

## Database access and migrations

Runtime CRUD uses the native `D1Database` binding through the concrete
`src/storage/authorization.ts` and `src/storage/push.ts` data-access types. Checked-in SQL files under `migrations/`
are the only database schema source and are applied with the Cloudflare CLI.

Create a migration after changing the data model, then review the generated SQL
before applying it:

```bash
bunx cf d1 migrations create describe_schema_change
bunx cf d1 migrations apply 939c5754-8109-47b5-b7e5-3342fd20487f --local
```

Replace `describe_schema_change` with a concise migration name. Local resource
data now lives in `.cloudflare/state/`. To reuse an existing Wrangler simulation,
stop the dev server and copy `.wrangler/state/` to `.cloudflare/state/` before
the first local run.

Queries use prepared statements and explicit result types. Device-limit
activation uses `D1Database.batch()` so its
[multi-statement operation remains atomic](https://developers.cloudflare.com/d1/worker-api/d1-database/#batch).
Session rotation uses a generation and refresh-token compare-and-swap in the
same batch that consumes its challenge.

Apply pending migrations in order while preserving the existing database.
Native push and Calls use incremental migrations `0004_native_push.sql` and
`0005_native_calls.sql`. Configuration delivery adds `0006_configuration_downloads.sql`. Deploy the gateway before the updated Go backend and
iOS app. The Worker and local backend use separate authentication boundaries;
see the [iOS client guide](../apps/ios/README.md).

## Source layout

`src/index.ts` exports the Worker lifecycle. Business modules use native
`Request` and `Response`; Hono stays in the HTTP layer.

| Directory        | Responsibility                                                   |
| ---------------- | ---------------------------------------------------------------- |
| `http/`          | Hono routes, middleware, Problem Details, bounded JSON parsing   |
| `license/`       | Pairing, challenges, leases, device proof and validation         |
| `push/`          | Installation/subscription resources, delivery and APNs transport |
| `storage/`       | Typed, prepared D1 queries and atomic state changes              |
| `security/`      | Cryptographic primitives                                         |
| `telegram/`      | Webhook, commands, messages, pagination and Bot API client       |
| `observability/` | Structured error logging                                         |

## Secrets and signing keys

Configure all required Worker secrets interactively so their values do not
appear in shell history:

```bash
bunx cf workers secrets update SIGMO_TELEGRAM_BOT_TOKEN --worker sigmo --type secret_text
bunx cf workers secrets update SIGMO_TELEGRAM_WEBHOOK_SECRET --worker sigmo --type secret_text
bunx cf workers secrets update SIGMO_LICENSE_PRIVATE_KEY --worker sigmo --type secret_text
bunx cf workers secrets update SIGMO_LICENSE_PUBLIC_KEY --worker sigmo --type secret_text
bunx cf workers secrets update SIGMO_CONFIG_ENCRYPTION_KEY --worker sigmo --type secret_text
bunx cf workers secrets update SIGMO_ADMIN_TELEGRAM_IDS --worker sigmo --type secret_text
bunx cf workers secrets update SIGMO_APNS_KEY_ID --worker sigmo --type secret_text
bunx cf workers secrets update SIGMO_APNS_TEAM_ID --worker sigmo --type secret_text
bunx cf workers secrets update SIGMO_APNS_PRIVATE_KEY --worker sigmo --type secret_text
```

Formats:

- `SIGMO_CONFIG_ENCRYPTION_KEY`: Base64-encoded 32-byte AES key for encrypted carrier objects.
- `SIGMO_LICENSE_PRIVATE_KEY`: Base64-encoded Ed25519 PKCS#8 private key.
- `SIGMO_LICENSE_PUBLIC_KEY`: Base64-encoded 32-byte raw Ed25519 public key.
- `SIGMO_ADMIN_TELEGRAM_IDS`: comma-separated positive Telegram numeric user
  IDs.

The license key pair signs device leases. It must be different from the release
key pair used by CI to sign update manifests. CI accepts a Base64 raw 64-byte
Ed25519 private key or Base64 PKCS#8 key as `SIGMO_RELEASE_PRIVATE_KEY`; release
binaries embed the corresponding Base64 raw 32-byte public key through
`SIGMO_RELEASE_PUBLIC_KEY`. CI verifies the manifest with that public key
before uploading the GitHub release.

Also configure these repository values for publishing:

- Secrets: `SIGMO_RELEASE_PRIVATE_KEY`, `SIGMO_RELEASE_PUBLIC_KEY`,
  and `SIGMO_LICENSE_PUBLIC_KEY`.
- Variable: `SIGMO_WORKER_URL` for device authorization and carrier configuration.
- Variable: `SIGMO_PUSH_GATEWAY_URL` for a separate native push gateway. Both
  API URLs default to `https://sigmo.952007.xyz` when unset or empty.

## Carrier configuration publishing

Keep `entitlement.json`, `wfc.json`, `ims.json`, and the optional `mdn.json`
for Pro phone-number lookup in a private directory. Reuse the existing
encryption key at `../scripts/sigmo-keys/config-encryption.raw.b64`. Keep the
key and carrier files out of version control.

Authenticate the Cloudflare CLI with R2 write access to the target bucket.
From `api/`, run the following commands to upload and deploy the configuration.

```sh
bun install --frozen-lockfile
bunx cf workers secrets update SIGMO_CONFIG_ENCRYPTION_KEY --worker sigmo --type secret_text < ../scripts/sigmo-keys/config-encryption.raw.b64
../scripts/publish-configs.sh /path/to/private/carrier-files --publish
bun run deploy:production
```

## Telegram webhook

Deploy first, then configure the bot webhook to:

```text
https://<worker-host>/v1/telegram-updates
```

Set Telegram's `secret_token` to the exact value stored in
`SIGMO_TELEGRAM_WEBHOOK_SECRET`. Keep both the bot token and webhook secret out
of command history and deployment logs.

Administrators can manage entitlements with:

```text
/grant <telegram_id> [max_devices] [expires_at]
/revoke <telegram_id>
/status <telegram_id>
/entitlements
/devices [telegram_id]
/revoke_device <device_id>
```

The optional `expires_at` argument uses `YYYY-MM-DD`. The Worker stores it as
the end of that UTC day (`23:59:59.999Z`). Omit it for a permanent entitlement.
`/entitlements` lists active, unexpired Telegram entitlements 10 at a time.
`/entitlements` and `/devices` use Telegram inline buttons for pagination; page
numbers are not command arguments.

Users can interact with the Bot through:

```text
/start [pairing_id]
/devices
/revoke_device <device_id>
```

Running `/start` without a pairing ID shows the user's numeric Telegram ID and
current entitlement status.

The Worker reconciles Telegram's command menu every hour through a Cron Trigger.
Regular private chats receive the user commands, while each configured
administrator chat receives the full command set. When an administrator is
removed from `SIGMO_ADMIN_TELEGRAM_IDS`, the next reconciliation deletes that
chat-specific menu so Telegram falls back to the regular menu.

Cloudflare Workers do not provide a process startup hook, so the Cron Trigger is
the automatic reconciliation point after a deployment. Command names,
descriptions, and help usage come from one catalog; BotFather does not need a
separate command update.

## Abuse protection

The Worker limits each device to three unexpired pairing resources and one
outstanding startup challenge. Production deployment must also apply Cloudflare
Rate Limiting rules to the public creation endpoints:

- `POST /v1/license-pairings`: limit by source IP.
- `POST /v1/license-challenges`: limit by source IP and, when available, the
  `deviceId` request field.
- `POST /v1/license-leases`: limit repeated invalid attempts by source IP.

Keep the Telegram webhook protected by its secret header; do not expose a WAF
exception that bypasses the Worker secret check.

## Import existing Pro users

Create a local SQL file that is not committed, with one row per Telegram numeric
user ID. Use an ISO 8601 UTC timestamp for `created_at` and `updated_at`:

```sql
INSERT INTO entitlements
  (telegram_id, status, expires_at, max_devices, created_at, updated_at)
VALUES
  (10001, 'active', NULL, 3, '2026-08-09T12:00:00Z', '2026-08-09T12:00:00Z');
```

Import it with:

```bash
bunx cf d1 query 939c5754-8109-47b5-b7e5-3342fd20487f --sql "$(cat ./entitlements.sql)"
```

Delete the local import file after verifying `/status <telegram_id>`.

## Verify and deploy

```bash
bun install --frozen-lockfile
bun run lint
bun run format:check
bun run type-check
bun run test
bun run dry-run
bun run deploy
```

From the repository root, run `python3 scripts/sync-http-contract.py --check`
to check the iOS copies of the shared problem catalog and contract fixtures.

Run `bun run types` to generate Worker types in `.cloudflare/types/` for your
editor. The lint and type-check scripts also generate these types.

Oxlint runs TypeScript-aware checks, including unhandled promises and unsafe
JSON access. Prettier checks source formatting; run `bun run format` to apply it.
Worker and Vitest entry points retain the default exports required by their
runtimes. Generated types and external JSON field names follow their providers.

## Pro feature activation

1. Deploy D1, private R2, Worker secrets, the Worker, and the Telegram webhook.
2. Import existing Telegram users or grant an entitlement with the administrator
   Bot commands. Users can run `/start` to confirm their Telegram ID and status.
3. Install Sigmo from [GitHub Releases](https://github.com/damonto/sigmo/releases).
4. Start device activation in Sigmo and open the Bot link. The Bot authorizes
   the device through `/start <pairing_id>`.

## Native push registration

Use `POST /v1/push-installations` to register an installation or update its
tokens. Read the installation's badge state with `GET /v1/push-installations/:id`.
Revoke delivery for a backend with `DELETE /v1/push-subscriptions/:id`.

## Native sign-in callback

The Worker hosts `/auth/callback` and `/.well-known/apple-app-site-association` on
`sigmo.952007.xyz`. The callback is a static fallback for iOS HTTPS browser
authentication and never reflects authorization parameters. Automatic invocation
logs and traces are disabled so callback queries do not enter request telemetry.

The AASA app ID must match the signing team and bundle ID in `apps/ios/project.yml`.
These routes need no new database migration or secret. See the
[Cloudflare Access configuration](../DEPLOYMENT.md#cloudflare-access) for provider
setup.
