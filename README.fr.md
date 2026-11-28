# freebox-tv

[English](README.md) · **Français**

![TV en direct dans Jellyfin avec le guide Freebox](docs/guide.png)

La TV Freebox dans Jellyfin (ou tout client qui accepte un tuner M3U et un guide XMLTV). Un
petit conteneur (environ 11 Mo, environ 25 Mo de RAM) sur le même réseau local que la Freebox
fournit :

| Point d'accès | Contenu |
|---|---|
| `/playlist.m3u` | Les chaînes que vous recevez, avec numéros, noms et logos Freebox, meilleure qualité uniquement (hd > auto > sd > ld) |
| `/epg.xml` | Guide XMLTV construit depuis l'EPG de la Freebox (7 jours par défaut), lié au `tvg-id` de la playlist |
| `/stream/<namespace>/<service>` | La chaîne en direct en MPEG-TS sur HTTP, relayée depuis le RTSP de la Freebox |
| `/img/...` | Logos des chaînes et visuels des programmes, relayés depuis la Freebox |
| `/status` | Nombre de chaînes, âge du guide, relais actifs et spectateurs (JSON) |
| `/health` | Sonde de vie |

## Pourquoi un relais

La `playlist.m3u` de la Freebox contient des URL RTSP qui ne fonctionnent qu'en **UDP** : la
box répond `461 Unsupported Transport` au RTSP sur TCP. Dans un réseau Docker en mode bridge,
les paquets RTP renvoyés par la box sont perdus au passage du NAT, et Jellyfin reste bloqué sur
« Waiting before probing the live stream ». freebox-tv tourne en `network_mode: host`, reçoit
lui-même l'UDP et sert du HTTP simple, joignable depuis n'importe quel conteneur.

La box envoie du MPEG-TS dans du RTP (payload type 33, RFC 2250) : le relais se contente de le
déballer ([gortsplib](https://github.com/bluenviron/gortsplib)). Pas de ffmpeg, pas de
remuxage, toutes les pistes audio et le télétexte sont conservés. Les spectateurs d'une même
chaîne partagent une seule session RTSP, gardée 10 s après le départ du dernier pour que
Jellyfin (qui sonde le flux puis le lit) ne l'ouvre pas deux fois.

## Numéros et logos des chaînes

Les chaînes gardent leur numéro Freebox. La Freebox liste chaque région de France 3 deux
fois, en 3.1 à 3.24 et sur son propre numéro (902 à 926) : freebox-tv prend le numéro propre,
seule France 3 nationale est donc sur le 3. Les régions ne diffèrent d'elle que pendant les
journaux régionaux ; mettez la vôtre en favori dans Jellyfin (les favoris sont propres à
chaque utilisateur).

La Freebox ne fournit que des logos en 68x60, flous dans Jellyfin. Par défaut
(`LOGOS=iptv-org`), freebox-tv cherche le nom des chaînes dans la base de chaînes
d'[iptv-org](https://github.com/iptv-org/database), téléchargée une fois par jour, et prend son
logo quand le lien répond (environ deux tiers des chaînes, régions de France 3 comprises). Les
autres gardent le logo Freebox. `LOGOS=freebox` n'utilise que les logos Freebox, sans aucune
requête extérieure.

## Groupes TF1 et M6

La Freebox annonce TF1, M6, W9, TMC, TFX, LCI, TF1 Séries Films et 6ter comme disponibles,
mais ne fournit aucun flux pour elles : ces groupes refusent le multiposte. Si `FALLBACK_M3U`
est défini, freebox-tv prend uniquement ces chaînes dans une playlist externe (par exemple
`countries/fr.m3u` d'[iptv-org](https://github.com/iptv-org/iptv)), vérifie que chaque flux
candidat répond, et place le premier flux actif sous le numéro, le logo et le guide Freebox.

`FALLBACK_CHANNELS` est la liste autorisée ; par défaut, ces huit chaînes gratuites de la TNT.
Les chaînes payantes trouvées dans des playlists publiques sont des flux piratés : ne les
ajoutez pas. Les flux de secours sont des URL tierces qui peuvent disparaître ou exiger un
jeton à tout moment ; la liste est reconstruite toutes les 15 minutes et les flux morts sont
retirés. Une antenne et un tuner TNT restent le moyen fiable de recevoir ces chaînes.

## Lancer

```yaml
services:
  freebox-tv:
    image: ghcr.io/nozil/freebox-tv:latest
    network_mode: host # obligatoire : le RTSP de la Freebox est UDP uniquement
    environment:
      FALLBACK_M3U: https://iptv-org.github.io/iptv/countries/fr.m3u # facultatif
    restart: unless-stopped

  jellyfin:
    # ...
    extra_hosts:
      - "host.docker.internal:host-gateway"
```

Dans Jellyfin : **Tableau de bord → TV en direct** (Dashboard → Live TV)

1. Tuner : type **M3U Tuner**, URL `http://host.docker.internal:8765/playlist.m3u`.
2. Fournisseur du guide TV : **XMLTV**, fichier ou URL `http://host.docker.internal:8765/epg.xml`.
3. Lancez une fois **Actualiser le guide** (Refresh Guide, dans les tâches planifiées) ; les
   premières 24 h de guide sont prêtes moins d'une minute après le démarrage.

Utilisez dans les deux URL l'adresse par laquelle Jellyfin joint freebox-tv : la playlist et le
guide reprennent le `Host` de la requête pour les liens des flux, logos et visuels.

### Sans Docker (macOS, Windows, Linux)

Sur macOS et Windows, Docker Desktop fait tourner les conteneurs dans une VM, où rien ne
garantit que le flux UDP de la Freebox arrive : utilisez plutôt le binaire natif. Téléchargez
l'archive de votre système dans les [releases](https://github.com/nozil/freebox-tv/releases),
puis lancez `freebox-tv` (ou `freebox-tv.exe`) sur une machine du réseau de la Freebox. La
configuration passe par les mêmes variables d'environnement. Dans Jellyfin, indiquez
`http://<cette machine>:8765/playlist.m3u` et `/epg.xml`.

- Windows : autorisez freebox-tv dans le pare-feu quand il le demande (réseaux privés) ; le
  flux arrive en UDP entrant.
- macOS : le binaire n'est pas signé. Lancez une fois `xattr -d com.apple.quarantine
  freebox-tv`, et autorisez les connexions entrantes si le pare-feu le demande.

## Configuration

| Variable | Défaut | |
|---|---|---|
| `FREEBOX_HOST` | `mafreebox.freebox.fr` | Adresse de la Freebox (une IP évite de dépendre de son DNS) |
| `PORT` / `LISTEN_ADDR` | `8765` / `:8765` | Adresse d'écoute HTTP ; `LISTEN_ADDR` l'emporte (ex. `127.0.0.1:8765`) |
| `BOUQUET_ID` | premier bouquet | Bouquet TV Freebox |
| `FALLBACK_M3U` | non défini | Playlist pour les chaînes que la box ne relaie pas ; non défini désactive le secours |
| `FALLBACK_CHANNELS` | `TF1,M6,W9,TMC,TFX,LCI,TF1 Séries Films,6ter` | Chaînes autorisées à l'utiliser, par nom Freebox |
| `LOGOS` | `iptv-org` | `iptv-org` : logos plus nets depuis la base d'iptv-org quand elle en a un qui fonctionne ; `freebox` : uniquement les logos 68x60 de la box |
| `EPG_DAYS` | `7` | Jours de guide ; la box en fournit environ 8. Une reconstruction fait une requête par bloc de 2 h, soit environ 6 min pour 7 jours au rythme par défaut |
| `EPG_PACING` | `4s` | Pause entre deux appels EPG ; la box répond 429 aux rafales |
| `EPG_REFRESH` | `3h` | Intervalle de reconstruction du guide ; chaque reconstruction fait glisser la fenêtre, les nouvelles heures arrivent à ce rythme |
| `LINEUP_REFRESH` | `15m` | Intervalle de reconstruction de la liste des chaînes (et vérification du secours) |
| `STREAM_LINGER` | `10s` | Durée pendant laquelle un relais reste ouvert après son dernier spectateur |
| `LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |

## Limites

- Avec le réseau hôte, le port HTTP est joignable depuis le réseau local. Le contenu est le
  service local de la Freebox elle-même, mais fixez `LISTEN_ADDR` sur une adresse précise si
  cela compte pour vous.
- La Freebox sert un nombre limité de flux simultanés.
- Seule l'API TV Freebox sans authentification est utilisée ; rien n'est appairé avec la box.
- Avec `LOGOS=iptv-org`, freebox-tv télécharge chaque jour la base d'iptv-org (environ 14 Mo)
  et vérifie chaque lien de logo, puis Jellyfin télécharge les logos depuis leurs hébergeurs.
- Développé avec l'API Freebox OS v16 (Freebox Ultra).

## Développer

```sh
mise install              # go, actionlint, goreleaser
mise run check            # vet, tests, build, lint des workflows et de la config de release : ce que lance la CI
mise run release:snapshot # toutes les archives de release dans dist/, rien n'est publié
go run .                  # contre votre Freebox, sur le réseau hôte
```

Un tag `v*` publie `ghcr.io/nozil/freebox-tv` (copie sur Docker Hub) pour linux/amd64 et
linux/arm64, et une release
GitHub avec les archives natives pour Linux, macOS et Windows (amd64, arm64).

## Licence

MIT
