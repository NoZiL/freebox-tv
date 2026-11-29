# Changelog

## Unreleased

## v0.2.0 (2026-11-29)

- French README (`README.fr.md`).
- The image is also published on Docker Hub.
- France 3 regions use their own Freebox numbers (902 to 926) instead of all sharing 3; only
  the national France 3 is on 3.
- Sharper channel logos from iptv-org's database where it has a working one (`LOGOS=iptv-org`,
  the default); `LOGOS=freebox` keeps the box's 68x60 logos.
- README screenshot.
- The guide covers 7 days by default (`EPG_DAYS`, was 3); the Freebox serves about 8.

## v0.1.0 (2026-11-27)

- First version: M3U lineup and XMLTV guide from the Freebox TV API, RTSP (UDP) to HTTP
  MPEG-TS relay shared between viewers, optional fallback playlist for the TF1 and M6 groups.
- Native binaries for Linux, macOS and Windows (amd64, arm64) attached to each GitHub release.
