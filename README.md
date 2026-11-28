# freebox-tv

**English** · [Français](README.fr.md)

![Jellyfin Live TV with the Freebox guide](docs/guide.png)

Freebox TV in Jellyfin (or any client that takes an M3U tuner and an XMLTV guide). One small
container (about 11 MB, about 25 MB of RAM) on the same LAN as the Freebox serves:

| Endpoint | What |
|---|---|
| `/playlist.m3u` | Channels you can watch, with Freebox numbers, names and logos, best quality only (hd > auto > sd > ld) |
| `/epg.xml` | XMLTV guide built from the Freebox's own EPG (7 days by default), keyed to the playlist's `tvg-id` |
| `/stream/<namespace>/<service>` | Live channel as HTTP MPEG-TS, relayed from the Freebox's RTSP |
| `/img/...` | Channel logos and programme pictures, proxied from the Freebox |
| `/status` | Lineup size, guide age, running relays and viewers (JSON) |
| `/health` | Liveness |

## Why a relay

The Freebox's `playlist.m3u` lists RTSP URLs that only work over **UDP**: the box answers `461
Unsupported Transport` to RTSP over TCP. Inside a Docker bridge network, the RTP packets the
box sends back are dropped by NAT, so Jellyfin hangs on "Waiting before probing the live
stream". freebox-tv runs with `network_mode: host`, receives the UDP itself, and serves plain
HTTP that any container can reach.

The box sends MPEG-TS inside RTP (payload type 33, RFC 2250), so the relay only unwraps it
([gortsplib](https://github.com/bluenviron/gortsplib)): no ffmpeg, no remux, every audio track and
the teletext kept. Viewers of the same channel share one RTSP session, kept 10 s after the
last one leaves so Jellyfin's probe-then-play doesn't open it twice.

## Channel numbers and logos

Channels keep their Freebox numbers. The Freebox lists each France 3 region twice, as 3.1 to
3.24 and on its own number (902 to 926): freebox-tv uses the own number, so only the national
France 3 is on 3. The regions differ from it only during the local news; mark yours as a
favourite in Jellyfin (favourites are per user).

The Freebox only serves 68x60 logos, blurry in Jellyfin. By default (`LOGOS=iptv-org`),
freebox-tv matches channel names against [iptv-org](https://github.com/iptv-org/database)'s
channel database, downloaded once a day, and uses its logo when the link answers (about two
thirds of the channels, the France 3 regions included). The others keep the Freebox logo.
`LOGOS=freebox` uses the Freebox logos only, with no outside requests.

## TF1 and M6 groups

The Freebox lists TF1, M6, W9, TMC, TFX, LCI, TF1 Séries Films and 6ter as available, but gives
no stream for them: those groups refuse multiposte. With `FALLBACK_M3U` set, freebox-tv takes
only those channels from an external playlist (for example
[iptv-org](https://github.com/iptv-org/iptv)'s `countries/fr.m3u`), checks each candidate
stream answers, and puts the first live one under the Freebox number, logo and guide.

`FALLBACK_CHANNELS` is the allowlist and defaults to those eight free-to-air channels. Pay
channels found in public playlists are pirated streams; don't add them. Fallback streams are
third-party URLs that can disappear or start asking for tokens at any time; the lineup is
rebuilt every 15 minutes and drops dead ones. An antenna and a DVB-T tuner remain the reliable
way to get these channels.

## Run it

```yaml
services:
  freebox-tv:
    image: ghcr.io/nozil/freebox-tv:latest
    network_mode: host # required: the Freebox RTSP is UDP-only
    environment:
      FALLBACK_M3U: https://iptv-org.github.io/iptv/countries/fr.m3u # optional
    restart: unless-stopped

  jellyfin:
    # ...
    extra_hosts:
      - "host.docker.internal:host-gateway"
```

In Jellyfin: **Dashboard → Live TV**

1. Tuner device: type **M3U Tuner**, URL `http://host.docker.internal:8765/playlist.m3u`.
2. TV guide data provider: **XMLTV**, file or URL `http://host.docker.internal:8765/epg.xml`.
3. Run **Refresh Guide** once (scheduled tasks); the first 24 h of guide are ready within a minute of startup.

Use the address Jellyfin reaches freebox-tv by in both URLs: the playlist and guide reuse the
request's `Host` for stream, logo and picture links.

### Without Docker (macOS, Windows, Linux)

Docker Desktop on macOS and Windows runs containers in a VM, where the Freebox's UDP stream is
not known to arrive: run the native binary instead. Download the archive for your system from
the [releases](https://github.com/nozil/freebox-tv/releases), then run `freebox-tv` (or
`freebox-tv.exe`) on a machine on the Freebox LAN. Configuration is the same environment
variables. Point Jellyfin at `http://<that machine>:8765/playlist.m3u` and `/epg.xml`.

- Windows: allow freebox-tv through the firewall when asked (private networks); the stream
  arrives as incoming UDP.
- macOS: the binary isn't signed. Run `xattr -d com.apple.quarantine freebox-tv` once, and allow
  incoming connections if the firewall asks.

## Configuration

| Variable | Default | |
|---|---|---|
| `FREEBOX_HOST` | `mafreebox.freebox.fr` | Freebox address (an IP avoids depending on its DNS) |
| `PORT` / `LISTEN_ADDR` | `8765` / `:8765` | HTTP listen address; `LISTEN_ADDR` wins (e.g. `127.0.0.1:8765`) |
| `BOUQUET_ID` | first bouquet | Freebox TV bouquet |
| `FALLBACK_M3U` | unset | Playlist for channels the box doesn't relay; unset disables the fallback |
| `FALLBACK_CHANNELS` | `TF1,M6,W9,TMC,TFX,LCI,TF1 Séries Films,6ter` | Channels allowed to use it, by Freebox name |
| `LOGOS` | `iptv-org` | `iptv-org`: sharper logos from iptv-org's database where it has a working one; `freebox`: the box's 68x60 logos only |
| `EPG_DAYS` | `7` | Days of guide; the box serves about 8. A rebuild makes one request per 2 h block, so 7 days take about 6 min at the default pacing |
| `EPG_PACING` | `4s` | Pause between EPG calls; the box answers 429 to bursts |
| `EPG_REFRESH` | `3h` | Guide rebuild interval; each rebuild slides the window, so new hours appear at this pace |
| `LINEUP_REFRESH` | `15m` | Channel list (and fallback check) rebuild interval |
| `STREAM_LINGER` | `10s` | How long a relay stays open after its last viewer |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |

## Limits

- Host networking means the HTTP port is reachable from the LAN. The content is the Freebox's
  own LAN service, but bind `LISTEN_ADDR` to a specific address if that matters to you.
- The Freebox serves a limited number of simultaneous streams.
- Only the unauthenticated Freebox TV API is used; nothing is paired with the box.
- With `LOGOS=iptv-org`, freebox-tv downloads iptv-org's database (about 14 MB) daily and
  checks each logo link, and Jellyfin downloads the logos from their hosts.
- Built against Freebox OS API v16 (Freebox Ultra).

## Develop

```sh
mise install            # go, actionlint, goreleaser
mise run check          # vet, test, build, lint workflows and release config: what CI runs
mise run release:snapshot # every release archive into dist/, nothing published
go run . # against your Freebox, on the host network
```

A `v*` tag publishes `ghcr.io/nozil/freebox-tv` (mirrored on Docker Hub) for linux/amd64 and
linux/arm64, and a GitHub
release with native archives for Linux, macOS and Windows (amd64, arm64).

## License

MIT
