package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

// iptv-org's channel database: names and logo URLs, refreshed upstream daily.
const (
	iptvChannelsURL = "https://iptv-org.github.io/api/channels.json"
	iptvLogosURL    = "https://iptv-org.github.io/api/logos.json"
	logoIndexMaxAge = 24 * time.Hour
	logoRetry       = time.Hour
)

// LogoSource maps Freebox channel names to sharper logos than the box's 68x60 ones.
type LogoSource struct {
	HTTP *http.Client

	mu      sync.Mutex
	index   map[string]string // normName -> logo URL
	fetched time.Time         // last attempt that should not be retried yet
	checked map[string]bool   // logo URL -> served an image; reset with the index
}

// For returns a working logo URL per channel name (keyed by normName), for the names
// iptv-org has one for. Each URL is checked once per index download, as the database
// carries some dead links; a channel whose logo fails keeps the Freebox one.
func (s *LogoSource) For(ctx context.Context, names []string) map[string]string {
	idx := s.Index(ctx)
	s.mu.Lock()
	var todo []string
	for _, n := range names {
		if u := idx[normName(n)]; u != "" {
			if _, done := s.checked[u]; !done {
				todo = append(todo, u)
			}
		}
	}
	s.mu.Unlock()

	results := make([]bool, len(todo))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i, u := range todo {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			results[i] = imageOK(ctx, s.HTTP, u)
		}()
	}
	wg.Wait()

	s.mu.Lock()
	defer s.mu.Unlock()
	for i, u := range todo {
		s.checked[u] = results[i]
		if !results[i] {
			slog.Debug("iptv-org logo unreachable, keeping the Freebox one", "url", u)
		}
	}
	out := map[string]string{}
	for _, n := range names {
		if u := idx[normName(n)]; u != "" && s.checked[u] {
			out[normName(n)] = u
		}
	}
	return out
}

func imageOK(ctx context.Context, c *http.Client, url string) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", "freebox-tv")
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK && strings.HasPrefix(resp.Header.Get("Content-Type"), "image/")
}

// Index returns the unchecked name -> logo URL map, downloading it at most once a day (once an hour
// after a failure). Nil means no index: the Freebox logos are used.
func (s *LogoSource) Index(ctx context.Context) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.fetched) < logoIndexMaxAge {
		return s.index
	}
	idx, err := s.fetch(ctx)
	if err != nil {
		slog.Warn("iptv-org logos unavailable, using Freebox logos", "err", err)
		s.fetched = time.Now().Add(logoRetry - logoIndexMaxAge)
		return s.index
	}
	s.index, s.fetched, s.checked = idx, time.Now(), map[string]bool{}
	slog.Info("iptv-org logos loaded", "names", len(idx))
	return s.index
}

func (s *LogoSource) fetch(ctx context.Context) (map[string]string, error) {
	var channels []iptvChannel
	var logos []iptvLogo
	if err := getJSON(ctx, s.HTTP, iptvChannelsURL, &channels); err != nil {
		return nil, err
	}
	if err := getJSON(ctx, s.HTTP, iptvLogosURL, &logos); err != nil {
		return nil, err
	}
	return buildLogoIndex(channels, logos), nil
}

func getJSON(ctx context.Context, c *http.Client, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

type iptvChannel struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	AltNames []string `json:"alt_names"`
	Country  string   `json:"country"`
	Closed   *string  `json:"closed"`
}

type iptvLogo struct {
	Channel string   `json:"channel"`
	Feed    *string  `json:"feed"`
	InUse   bool     `json:"in_use"`
	Tags    []string `json:"tags"`
	Width   int      `json:"width"`
	Format  string   `json:"format"`
	URL     string   `json:"url"`
}

// usableURL returns a raster URL for the logo: PNG and JPEG as they are, Wikimedia Commons
// SVGs through Wikimedia's 500 px PNG rendering. Other SVGs are skipped: Jellyfin may not
// display them.
func (l iptvLogo) usableURL() string {
	switch strings.ToUpper(l.Format) {
	case "PNG", "JPEG", "JPG":
		return l.URL
	case "SVG":
		const commons = "https://upload.wikimedia.org/wikipedia/commons/"
		rest, ok := strings.CutPrefix(l.URL, commons)
		if !ok || strings.HasPrefix(rest, "thumb/") {
			return ""
		}
		file := rest[strings.LastIndex(rest, "/")+1:]
		return commons + "thumb/" + rest + "/500px-" + file + ".png"
	}
	return ""
}

// better reports whether logo a suits a channel tile more than b: not a wide banner, then wider.
func (a iptvLogo) better(b iptvLogo) bool {
	ah, bh := hasTag(a.Tags, "horizontal"), hasTag(b.Tags, "horizontal")
	if ah != bh {
		return bh
	}
	return a.Width > b.Width
}

func hasTag(tags []string, t string) bool {
	for _, x := range tags {
		if x == t {
			return true
		}
	}
	return false
}

// buildLogoIndex keys each channel's best logo by its normalized names, and each regional
// feed's by name + feed ("France 3" + "Alsace" -> "france3alsace"). French channels win
// over others of the same name.
func buildLogoIndex(channels []iptvChannel, logos []iptvLogo) map[string]string {
	type feedKey struct{ channel, feed string }
	best := map[feedKey]iptvLogo{}
	for _, l := range logos {
		if !l.InUse || l.usableURL() == "" {
			continue
		}
		k := feedKey{l.Channel, ""}
		if l.Feed != nil && *l.Feed != "National" {
			k.feed = *l.Feed
		}
		if cur, ok := best[k]; !ok || l.better(cur) {
			best[k] = l
		}
	}
	byChannel := map[string][]feedKey{}
	for k := range best {
		byChannel[k.channel] = append(byChannel[k.channel], k)
	}

	index := map[string]string{}
	fromFR := map[string]bool{}
	set := func(key, url string, fr bool) {
		if key == "" {
			return
		}
		if _, ok := index[key]; ok && (fromFR[key] || !fr) {
			return
		}
		index[key], fromFR[key] = url, fr
	}
	for _, c := range channels {
		if c.Closed != nil {
			continue
		}
		fr := c.Country == "FR"
		for _, name := range append([]string{c.Name}, c.AltNames...) {
			for _, k := range byChannel[c.ID] {
				set(normName(name)+normName(k.feed), best[k].usableURL(), fr)
			}
		}
	}
	return index
}
