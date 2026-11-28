package main

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// LineupChannel is one channel of the playlist Jellyfin sees.
type LineupChannel struct {
	UUID   string
	Number int
	Name   string
	Logo   string // path under /img/, or empty
	// Sharper logo from iptv-org; wins over Logo.
	LogoURL string
	// Freebox RTSP source; empty for fallback channels.
	Namespace, Service, Flavour string
	// External stream for channels the Freebox doesn't relay (TF1 and M6 groups).
	FallbackURL string
}

// Lineup is the current channel list.
type Lineup struct {
	Channels []LineupChannel
	Info     map[string]ChannelInfo
	BuiltAt  time.Time
}

func (l *Lineup) UUIDs() map[string]bool {
	out := make(map[string]bool, len(l.Channels))
	for _, c := range l.Channels {
		out[c.UUID] = true
	}
	return out
}

var rtspRe = regexp.MustCompile(`^rtsp://[^/]+/fbxtv_pub/stream\?namespace=(\d+)&service=(\d+)(?:&flavour=([a-z]+))?$`)

var qualityRank = map[string]int{"hd": 0, "auto": 1, "sd": 2, "ld": 3}

// pickStream returns the best quality Freebox stream: hd, then auto, sd, ld.
func pickStream(streams []Stream) (ns, svc, flavour string, ok bool) {
	best := 1 << 30
	for _, s := range streams {
		m := rtspRe.FindStringSubmatch(s.RTSP)
		if m == nil {
			continue
		}
		rank, known := qualityRank[s.Quality]
		if !known {
			rank = 99
		}
		if rank < best {
			best, ns, svc, flavour, ok = rank, m[1], m[2], m[3], true
		}
	}
	return
}

// LineupBuilder builds the lineup from the Freebox bouquet plus an optional fallback M3U.
type LineupBuilder struct {
	FB          *Freebox
	BouquetID   int // 0: first bouquet the Freebox lists
	FallbackM3U string
	// Channels (normalized names) allowed to use the fallback. Only free-to-air
	// channels belong here: pay channels from public lists are pirated streams.
	FallbackAllow map[string]bool
	HTTP          *http.Client // for the fallback playlist and its streams
	Logos         *LogoSource  // nil: Freebox logos only

	mu      sync.RWMutex
	current *Lineup
	ready   chan struct{}
	once    sync.Once
}

func (b *LineupBuilder) init() { b.once.Do(func() { b.ready = make(chan struct{}) }) }

// Get waits (bounded by ctx) for the first lineup.
func (b *LineupBuilder) Get(ctx context.Context) (*Lineup, error) {
	b.init()
	select {
	case <-b.ready:
	case <-ctx.Done():
		return nil, fmt.Errorf("lineup not ready: %w", ctx.Err())
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.current, nil
}

// Current returns the latest lineup without waiting, or nil.
func (b *LineupBuilder) Current() *Lineup {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.current
}

func (b *LineupBuilder) Run(ctx context.Context, every time.Duration) {
	b.init()
	for {
		wait := every
		if err := b.Refresh(ctx); err != nil {
			slog.Error("lineup refresh failed", "err", err)
			wait = time.Minute
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
	}
}

func (b *LineupBuilder) Refresh(ctx context.Context) error {
	b.init()
	id := b.BouquetID
	if id == 0 {
		bqs, err := b.FB.Bouquets(ctx)
		if err != nil {
			return err
		}
		if len(bqs) == 0 {
			return fmt.Errorf("freebox lists no TV bouquet")
		}
		id = bqs[0].ID
	}
	bouquet, err := b.FB.BouquetChannels(ctx, id)
	if err != nil {
		return err
	}
	info, err := b.FB.Channels(ctx)
	if err != nil {
		return err
	}
	orderBouquet(bouquet)

	var fallback map[string][]M3UEntry
	if b.FallbackM3U != "" {
		entries, err := FetchM3U(ctx, b.HTTP, b.FallbackM3U)
		if err != nil {
			slog.Warn("fallback playlist unavailable, keeping Freebox channels only", "err", err)
		} else {
			fallback = FallbackIndex(entries)
		}
	}

	var logos map[string]string
	if b.Logos != nil {
		names := make([]string, 0, len(bouquet))
		for _, bc := range bouquet {
			if bc.Available {
				names = append(names, info[bc.UUID].Name)
			}
		}
		logos = b.Logos.For(ctx, names)
	}

	lineup := &Lineup{Info: info, BuiltAt: time.Now()}
	seen := map[string]bool{}
	var nFallback int
	var missing []string
	for _, bc := range bouquet {
		if !bc.Available || seen[bc.UUID] {
			continue
		}
		meta := info[bc.UUID]
		ch := LineupChannel{UUID: bc.UUID, Number: bc.Number, Name: meta.Name, Logo: imgRel(meta.LogoURL)}
		if ch.Name == "" {
			ch.Name = bc.UUID
		}
		ch.LogoURL = logos[normName(ch.Name)]
		if ns, svc, fl, ok := pickStream(bc.Streams); ok {
			ch.Namespace, ch.Service, ch.Flavour = ns, svc, fl
		} else if len(bc.Streams) == 0 && b.FallbackAllow[normName(ch.Name)] {
			// Free-to-air but not relayed by the box (TF1 and M6 groups refuse multiposte).
			url := b.pickFallback(ctx, fallback, ch.Name)
			if url == "" {
				missing = append(missing, ch.Name)
				continue
			}
			ch.FallbackURL = url
			nFallback++
		} else {
			continue
		}
		seen[bc.UUID] = true
		lineup.Channels = append(lineup.Channels, ch)
	}
	sort.SliceStable(lineup.Channels, func(i, j int) bool { return lineup.Channels[i].Number < lineup.Channels[j].Number })

	b.mu.Lock()
	b.current = lineup
	b.mu.Unlock()
	select {
	case <-b.ready:
	default:
		close(b.ready)
	}
	slog.Info("lineup built", "bouquet", id, "channels", len(lineup.Channels), "fallback", nFallback)
	if len(missing) > 0 {
		slog.Warn("fallback channels without a live stream", "channels", missing)
	}
	return nil
}

// orderBouquet puts main entries (sub-number 0) before sub-numbered ones, each by number, so
// the first entry kept per channel is its own number. The Freebox lists each France 3 region
// twice, as 3.1 to 3.24 and on its own number (902 to 926): the region keeps 902 to 926 and
// only the national France 3 stays on 3. A sub-numbered entry still counts when its channel
// has no main number.
func orderBouquet(bouquet []BouquetChannel) {
	sort.SliceStable(bouquet, func(i, j int) bool {
		a, b := bouquet[i], bouquet[j]
		if (a.SubNumber == 0) != (b.SubNumber == 0) {
			return a.SubNumber == 0
		}
		if a.Number != b.Number {
			return a.Number < b.Number
		}
		return a.SubNumber < b.SubNumber
	})
}

// DefaultFallbackChannels are the free-to-air TNT channels the Freebox doesn't relay.
const DefaultFallbackChannels = "TF1,M6,W9,TMC,TFX,LCI,TF1 Séries Films,6ter"

func ParseAllow(list string) map[string]bool {
	out := map[string]bool{}
	for _, n := range strings.Split(list, ",") {
		if k := normName(n); k != "" {
			out[k] = true
		}
	}
	return out
}

func (b *LineupBuilder) pickFallback(ctx context.Context, idx map[string][]M3UEntry, name string) string {
	for _, e := range idx[normName(name)] {
		if StreamAlive(ctx, b.HTTP, e.URL) {
			return e.URL
		}
		slog.Debug("fallback stream dead", "channel", name, "url", e.URL)
	}
	return ""
}

const baseURLMarker = "__BASE_URL__"

// RenderM3U writes the playlist; Freebox channels point at this server's /stream relay.
func (l *Lineup) RenderM3U(baseURL string) string {
	var b strings.Builder
	b.WriteString("#EXTM3U\n")
	for _, c := range l.Channels {
		esc := html.EscapeString
		fmt.Fprintf(&b, `#EXTINF:-1 tvg-id="%s" tvg-name="%s" tvg-chno="%d"`, esc(c.UUID), esc(c.Name), c.Number)
		if c.LogoURL != "" {
			fmt.Fprintf(&b, ` tvg-logo="%s"`, esc(c.LogoURL))
		} else if c.Logo != "" {
			fmt.Fprintf(&b, ` tvg-logo="%s/img/%s"`, baseURL, c.Logo)
		}
		fmt.Fprintf(&b, ` group-title="Freebox TV",%d - %s`+"\n", c.Number, c.Name)
		if c.FallbackURL != "" {
			b.WriteString(c.FallbackURL + "\n")
			continue
		}
		fmt.Fprintf(&b, "%s/stream/%s/%s", baseURL, c.Namespace, c.Service)
		if c.Flavour != "" {
			b.WriteString("?flavour=" + c.Flavour)
		}
		b.WriteString("\n")
	}
	return b.String()
}
