# Sigmo Web

The Vue client is built by Vite and embedded in the Go binary by [fs.go](fs.go).
Run the Web commands below from `apps/web`. Use the Node version specified in
[package.json](package.json) and Bun with the checked-in lockfile.

## Development

```sh
bun install --frozen-lockfile
bun run dev
```

The development proxy forwards `/api` and WebSockets to `http://127.0.0.1:9527`
by default. Set `SIGMO_DEV_BACKEND` to select a different test backend. Use local
fixtures for automated tests. Backend WebRTC media uses UDP ports 40000–40100.

## State ownership

- [App.vue](src/App.vue) keeps calls, incoming transfers and update monitoring
  alive across routes. Keep audio cleanup with the owning session. Display-only
  polling can pause in a hidden tab.
- [The router](src/router/index.ts) checks access before resolving navigation.
  [Page guards](src/composables/useNavigationGuard.ts) distinguish dirty drafts
  from in-progress operations. Discarding requires an explicit choice. A running
  download requires completion or cancellation. A browser unload warning cannot
  guarantee completion after the window closes.
- [Device resources](src/composables/useModemResource.ts) share reads by modem
  within a session. `load` uses an existing snapshot, `refresh` fetches or joins a
  pending read, and `invalidate` ensures a read starts after a write. Inventory is
  a separate snapshot. Never resolve a mutation's target from a route after an
  await. Check the original visit as well as the modem and SIM identifiers.
- [The HTTP adapter](src/lib/fetch.ts) owns VueUse requests and cancellation.
  Endpoints return plain values. Validate data before using it for editable
  settings. Empty success may be undefined. Keep quiet background reads separate
  from expected restart failures. Session expiry is handled at startup.
- [Message history](src/composables/useCommunicationHistory.ts) merges arrivals
  by message ID. [Scrolling](src/composables/useMessageScroll.ts) preserves the
  reading position during pagination. Only visibility triggers read receipts.
- [MCP settings](src/composables/useMCPSettings.ts) loads each section independently.
  Missing permissions or inventory must keep key creation disabled.

## Verification

```sh
bun run check:lint
bun run test:unit --run
bun run type-check
bun run build --mode prod
bunx playwright install chromium
bun run test:e2e
```

The browser suite serves the current `dist` on a dedicated loopback port. Rebuild
after source changes. HTTP requests and WebSockets use test fixtures. `check:lint`
is read-only. `bun run lint` and `bun run format` can rewrite files.

From the repository root, run `python3 scripts/sync-http-contract.py --check` for
HTTP changes and `go build -o /tmp/sigmo-web-check .` after rebuilding embedded
assets. The build workflow validates the Web artifact before uploading it.

## Asset and browser checks

Keep rectangular flags for RegionFlag and load eSIM installation and scanning on
demand. Compare production builds using the same mode, counting directly linked
HTML assets separately from worker precache entries. These sets overlap. File size
does not measure startup latency. A missing chunk offers a reload under user control.

For release testing, check keyboard focus, mobile navigation and 200% browser zoom.
With a test backend, keep an old tab open across a worker upgrade, open an uncached
route, and verify unsaved edits survive dismissing the recovery prompt. Verify call
audio, ringing and reconnect behavior with test peers before changing media ownership.
