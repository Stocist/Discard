# Discard

Discard is a self-hosted chat application for private friend groups on Tailscale. A single Go server provides the API, WebSocket text chat, WebRTC voice and screen sharing, and the built Svelte frontend; PostgreSQL stores application data.

## Stack

|Component|Technology|
|-|-|
|Backend|Go 1.27, pgx, Gorilla WebSocket|
|Frontend|SvelteKit 3, Svelte 5, TypeScript, Vite 8|
|Database|PostgreSQL 17|
|Voice and screen sharing|Pion WebRTC with embedded TURN fallback|
|Authentication|Tailscale identity, with a development-only bypass|
|Deployment|Single binary, Docker, or Docker Compose|

## Requirements

- Go 1.27
- Node.js 24.19 or newer and npm 11
- PostgreSQL 17
- `ffmpeg`, `yt-dlp`, and `cwebp` for media processing
- Tailscale for normal authentication and private-network access

## Development

Create a PostgreSQL database and start the backend:

```bash
export DATABASE_URL='postgres://localhost:5432/discard?sslmode=disable'
export DISCARD_DEV=true
go run ./cmd/discard
```

In another terminal, install the frontend dependencies and start Vite:

```bash
cd web
npm ci
npm run dev
```

Open `https://localhost:5173`. Development mode exposes fixed test identities through `?dev_user=0` to `?dev_user=3`; never enable `DISCARD_DEV` in production.

## Testing

```bash
go test -race ./...
go vet ./...
cd web
npm ci
npm run check
node --test worker.test.mjs
npm run build
```

The Playwright suite requires PostgreSQL, the backend on port 4000, and the Vite HTTPS server on port 5173:

```bash
cd web
npx playwright install chromium
npm run test:e2e
```

The browser suite checks mobile navigation and invitations, chat reconnects, bidirectional audio over direct ICE and forced TURN, camera video, repeated screen sharing, and call recovery. It uses synthetic microphone, camera and screen tracks and mutes playback. Run one worker at a time because the tests share four dev accounts.

To repeat the suite in Chromium, Firefox and WebKit, use a WebRTC-enabled WebKit build on macOS. Run these commands in `web/`.

```bash
npx playwright install chromium firefox webkit
E2E_BROWSERS=all npm run test:e2e
```

### Sharing your screen

Click **Share Screen** in the voice controls. Pick the mode, resolution and audio source, then click **Choose screen** to open the browser picker. Cancel or press Escape to return to the call. **Motion** targets up to 30 frames per second for video and games. **Text** targets up to 15 and favors readable detail. Auto chooses a bitrate budget from the capture size. The 720p, 1080p and 4K choices limit the capture size where supported. The browser may reduce quality further when the connection or encoder is busy.

- **Tab audio** is the default. Pick a browser tab and enable its sound in the browser's picker. Discard discards sound from other or unidentified surfaces in this mode.
- **Computer audio** requests broader capture where supported. It can include notifications and other people's voices. Check what the browser offers before sharing.
- **No audio** requests video alone. If the browser supplies no usable sound track, the share continues as **Video only**.

Click **Sharing audio** to mute the outgoing stream sound for everyone. Viewers can mute the stream or adjust its volume locally. **Deafen** silences other microphones and mutes your own while leaving the stream audible. Undeafen restores your manual mic setting. Unmuting while deafened also turns off Deafen.

### Sessions and voice recovery

The icons next to a name show which kinds of devices are online. Multiple tabs on one desktop share an icon. Select the icons next to your own name to see your individual sessions, the current tab and which session has voice. Only your account sees those details. Device types are inferred from browser information.

One account can have one active voice call. Joining elsewhere asks for confirmation first. Moving the call releases capture on the old device and shows a notice there. **Disconnect voice** in the session list ends the displayed call and leaves chat connected.

- **Brief network interruption** keeps the media connection alive when possible. The same tab reclaims signalling and answers any outstanding offer. If the media connection also expires, rejoin the call manually.
- **Page refresh** rejoins the previous voice channel with your last mute and deafen settings. Camera and screen capture stay off. The browser may ask for microphone permission. The restore request expires after two minutes and cannot take over a different active call.
- **Closing a tab or choosing Disconnect** leaves the call. Hiding a tab or switching to a different chat keeps voice active.

Every signed-in window keeps one WebSocket open. Server and channel changes, voice rosters and unread counts update across sessions. Chat contents stay scoped to subscribers. After reconnecting, the app fetches current state and recent messages. A tab stores unsent text drafts by account and channel in session storage. Files need to be reattached after a reload.

A browser will not use a TURN server on a loopback address, and the backend offers TURN at the host a request came in on. For the TURN test to pass, start Vite with `API_TARGET` set to the machine's own network address instead of `localhost`, for example `API_TARGET=http://192.0.2.10:4000 npm run dev -- --host 127.0.0.1`. CI does the same.

## Releases

[GitHub Releases](https://github.com/Stocist/Discard/releases) provides the server archives and checksums. The [container package](https://github.com/users/Stocist/packages/container/package/discard) targets Linux on amd64 and arm64. Pin a version such as `ghcr.io/stocist/discard:v0.1.0` for repeatable installs. Access to the package depends on its GitHub visibility.

For an upgrade, back up PostgreSQL and uploads first. Keep the existing Tailscale state and secret configuration. Reload open tabs together with the server update. If you use a reverse proxy, preserve the public Host for HTTP requests and WebSocket upgrades, and only trust forwarded client addresses from a local proxy.

## Docker Compose

Set the required secrets in an ignored `.env` file:

```dotenv
TS_AUTHKEY=tskey-auth-...
TURN_SECRET=replace-with-a-random-secret
```

Then start the Tailscale sidecar, application, and PostgreSQL:

```bash
docker compose up -d --build
```

Keep the `tailscale/` directory beside the Compose file. Enable HTTPS on the tailnet and supply a valid key for the first login. The Tailscale sidecar reads [the Serve configuration](tailscale/serve.json) and uses the node's certificate domain. Discard and the sidecar restart automatically unless stopped manually. Preserve the Tailscale state volume to reuse the node identity. PostgreSQL data and uploads also live in named volumes. Compose publishes no host ports.

For a native installation, run [Tailscale Serve](https://tailscale.com/docs/reference/tailscale-cli/serve) separately from Discard. Choose a free HTTPS port and leave existing routes intact. For example, `tailscale serve --bg --https=8443 http://127.0.0.1:4000` persists that route across Tailscale restarts. Remove just this example route with `tailscale serve --https=8443 off`. A foreground Serve session lasts only as long as the command runs.

## Configuration

|Variable|Default|Purpose|
|-|-|-|
|`PORT`|`4000`|Backend HTTP port|
|`DATABASE_URL`|`postgres://localhost:5432/discard?sslmode=disable`|PostgreSQL connection string|
|`UPLOAD_DIR`|`./uploads`|Uploaded-file directory|
|`DISCARD_DEV`|`false`|Disable Tailscale authentication and expose fixed development users|
|`DISCARD_PRODUCTION`|`false`|Prevent accidental use of development authentication in production|
|`TAILSCALE_API_URL`|Local Tailscale API|Override the identity API endpoint|
|`TAILSCALE_API_TOKEN`|Unset|Authenticate to the macOS Tailscale local API|
|`TURN_SECRET`|Random per startup|Shared secret used for ephemeral TURN credentials|
|`TURN_PUBLIC_IP`|Auto-detected tailnet IP|Override the client-reachable TURN relay address|
|`TURN_PORT`|`3478`|Embedded UDP TURN listener port|
|`API_TARGET`|`http://localhost:4000`|Vite development proxy target|

Set a persistent `TURN_SECRET` in deployed environments. Set `TURN_PUBLIC_IP` when automatic tailnet-address discovery is not suitable.

Before upgrading an existing installation, check the password portion of `DATABASE_URL`. Percent-encode reserved characters once. For example, the password `a+b@c#d%` becomes `a%2Bb%40c%23d%25`. Pass the raw password to `DISCARD_DB_PASS` on a fresh install. The installer handles URL encoding and preserves existing environment files. Generated hexadecimal passwords need no changes.

## Blocking Behavior

- Blocking prevents direct-message creation, sending, and editing in both directions.
- Existing direct-message history remains available, and either participant may delete their own messages.
- Presence is hidden in both directions.
- Shared-server messages remain visible. Only the blocker sees the blocked author's name and avatar anonymized.
- Unblocking restores direct-message sending without deleting or recreating the conversation.

## Production Build

```bash
make build
```

`make build` produces `bin/discard` with the static app embedded. The local build and Ubuntu installer use the Go overlay generated by `npm run build` to embed `web/build` without changing the tracked development placeholder. Docker copies the built files into its Go build stage. For backend-only development, use `make build-backend` with Vite.
