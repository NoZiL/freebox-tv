package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"
)

const epgStep = 2 * time.Hour // the Freebox serves the guide in 2 h blocks aligned on UTC

// Guide keeps the XMLTV document rendered from the Freebox EPG.
type Guide struct {
	FB      *Freebox
	Lineup  *LineupBuilder
	Days    int
	Pacing  time.Duration // between EPG calls; the box answers 429 to bursts
	Refresh time.Duration

	mu      sync.RWMutex
	doc     []byte
	builtAt time.Time
	ready   chan struct{}
	once    sync.Once
}

func (g *Guide) init() { g.once.Do(func() { g.ready = make(chan struct{}) }) }

// Get waits (bounded by ctx) for the first guide and returns it.
func (g *Guide) Get(ctx context.Context) ([]byte, error) {
	g.init()
	select {
	case <-g.ready:
	case <-ctx.Done():
		return nil, fmt.Errorf("guide not ready: %w", ctx.Err())
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.doc, nil
}

func (g *Guide) BuiltAt() time.Time {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.builtAt
}

func (g *Guide) Run(ctx context.Context) {
	g.init()
	for {
		wait := g.Refresh
		if err := g.build(ctx); err != nil {
			slog.Error("guide refresh failed", "err", err)
			wait = time.Minute
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
	}
}

type progKey struct {
	uuid string
	date int64
	id   string
}

// build fetches the guide block by block. The first 24 h are published as soon as
// they're in, so Jellyfin gets a guide within a minute of startup.
func (g *Guide) build(ctx context.Context) error {
	lineup, err := g.Lineup.Get(ctx)
	if err != nil {
		return err
	}
	uuids := lineup.UUIDs()
	step := int64(epgStep.Seconds())
	now := time.Now().Unix() / step * step
	start, fastEnd, end := now-step, now+24*3600, now+int64(g.Days)*24*3600

	progs := map[progKey]Programme{}
	published := false
	for ts := start; ts <= end; ts += step {
		chunk, err := g.FB.EPGByTime(ctx, ts)
		if err != nil {
			return fmt.Errorf("epg block %d: %w", ts, err)
		}
		for uuid, byID := range chunk {
			if !uuids[uuid] {
				continue
			}
			for _, p := range byID {
				if p.Date == 0 || p.Duration == 0 || p.Title == "" {
					continue
				}
				progs[progKey{uuid, p.Date, p.ID}] = p
			}
		}
		if !published && ts >= fastEnd {
			g.publish(lineup, progs, "24h")
			published = true
		}
		select {
		case <-time.After(g.Pacing):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	g.publish(lineup, progs, fmt.Sprintf("%dd", g.Days))
	return nil
}

func (g *Guide) publish(l *Lineup, progs map[progKey]Programme, label string) {
	doc, err := renderXMLTV(l, progs)
	if err != nil {
		slog.Error("render xmltv", "err", err)
		return
	}
	g.mu.Lock()
	g.doc, g.builtAt = doc, time.Now()
	g.mu.Unlock()
	select {
	case <-g.ready:
	default:
		close(g.ready)
	}
	slog.Info("guide built", "span", label, "channels", len(l.Channels), "programmes", len(progs), "bytes", len(doc))
}

type xmltvDoc struct {
	XMLName    xml.Name         `xml:"tv"`
	Generator  string           `xml:"generator-info-name,attr"`
	Channels   []xmltvChannel   `xml:"channel"`
	Programmes []xmltvProgramme `xml:"programme"`
}

type xmltvChannel struct {
	ID          string     `xml:"id,attr"`
	DisplayName string     `xml:"display-name"`
	Icon        *xmltvIcon `xml:"icon,omitempty"`
}

type xmltvIcon struct {
	Src string `xml:"src,attr"`
}

type xmltvText struct {
	Lang  string `xml:"lang,attr"`
	Value string `xml:",chardata"`
}

type xmltvEpisode struct {
	System string `xml:"system,attr"`
	Value  string `xml:",chardata"`
}

type xmltvProgramme struct {
	Start    string        `xml:"start,attr"`
	Stop     string        `xml:"stop,attr"`
	Channel  string        `xml:"channel,attr"`
	Title    xmltvText     `xml:"title"`
	SubTitle *xmltvText    `xml:"sub-title,omitempty"`
	Desc     *xmltvText    `xml:"desc,omitempty"`
	Category *xmltvText    `xml:"category,omitempty"`
	Episode  *xmltvEpisode `xml:"episode-num,omitempty"`
	Icon     *xmltvIcon    `xml:"icon,omitempty"`
}

func xmltvTime(unix int64) string { return time.Unix(unix, 0).UTC().Format("20060102150405 -0700") }

func fr(s string) *xmltvText {
	if s == "" {
		return nil
	}
	return &xmltvText{Lang: "fr", Value: s}
}

func icon(apiURL string) *xmltvIcon {
	if rel := imgRel(apiURL); rel != "" {
		return &xmltvIcon{Src: baseURLMarker + "/img/" + rel}
	}
	return nil
}

// episodeNum renders xmltv_ns ("season-1.episode-1."), leaving unknown parts empty.
func episodeNum(season, episode int) *xmltvEpisode {
	if season <= 0 && episode <= 0 {
		return nil
	}
	part := func(n int) string {
		if n <= 0 {
			return ""
		}
		return fmt.Sprint(n - 1)
	}
	return &xmltvEpisode{System: "xmltv_ns", Value: part(season) + "." + part(episode) + "."}
}

func renderXMLTV(l *Lineup, progs map[progKey]Programme) ([]byte, error) {
	doc := xmltvDoc{Generator: "freebox-tv"}
	for _, c := range l.Channels {
		ch := xmltvChannel{ID: c.UUID, DisplayName: c.Name}
		if c.LogoURL != "" {
			ch.Icon = &xmltvIcon{Src: c.LogoURL}
		} else if c.Logo != "" {
			ch.Icon = &xmltvIcon{Src: baseURLMarker + "/img/" + c.Logo}
		}
		doc.Channels = append(doc.Channels, ch)
	}
	keys := make([]progKey, 0, len(progs))
	for k := range progs {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].uuid != keys[j].uuid {
			return keys[i].uuid < keys[j].uuid
		}
		if keys[i].date != keys[j].date {
			return keys[i].date < keys[j].date
		}
		return keys[i].id < keys[j].id
	})
	for _, k := range keys {
		p := progs[k]
		pic := p.PictureBig
		if pic == "" {
			pic = p.Picture
		}
		doc.Programmes = append(doc.Programmes, xmltvProgramme{
			Start:    xmltvTime(p.Date),
			Stop:     xmltvTime(p.Date + p.Duration),
			Channel:  k.uuid,
			Title:    xmltvText{Lang: "fr", Value: p.Title},
			SubTitle: fr(p.SubTitle),
			Desc:     fr(p.Desc),
			Category: fr(p.CategoryName),
			Episode:  episodeNum(p.SeasonNumber, p.EpisodeNumber),
			Icon:     icon(pic),
		})
	}
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}
