# Agent guide: freebox-tv

Freebox TV for Jellyfin: M3U lineup, XMLTV guide, RTSP (UDP) to HTTP MPEG-TS relay. One Go
package at the root; user docs in `README.md`, translated in `README.fr.md` (change both together).

## Commands
`mise install` (go, actionlint, goreleaser), then `mise run check` (fmt, vet, `go test -race`,
build, actionlint, `goreleaser check`): the only list of checks, CI runs it. `go run .` needs host networking and a Freebox on the LAN.

## Files
- `freebox.go` Freebox API client (429 backoff), image proxy
- `lineup.go` channel list, stream choice, fallback merge, M3U render
- `fallback.go` external M3U parsing, name matching, stream liveness
- `logos.go` iptv-org logo index (daily), logo link checks
- `epg.go` paced EPG fetch, XMLTV render
- `stream.go` relay hub: one gortsplib session per channel, fan-out, linger
- `main.go` config (env), HTTP routes, `healthcheck` subcommand for the image

## Rules (do not violate)
1. The Freebox RTSP is UDP-only (TCP gets 461). Don't add a TCP fallback or drop `network_mode: host` from the docs.
2. `FALLBACK_CHANNELS` defaults to free-to-air channels only. Never add pay channels to the default or the docs: public playlists carry pirated streams for those.
3. Stay under the EPG rate limit: one `by_time` call per `EPG_PACING`, never in parallel.
4. Never block in the gortsplib packet callback; `broadcast` drops slow viewers instead.
5. Changes to `stream.go` or a gortsplib bump get a test against a real Freebox (ffprobe a `/stream` URL, two viewers on one channel, `/status`), not only `go test`.
6. User-visible changes get a `CHANGELOG.md` line under Unreleased.
