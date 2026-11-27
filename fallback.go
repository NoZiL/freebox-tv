package main

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// M3UEntry is one channel of an external M3U playlist.
type M3UEntry struct {
	Name  string
	Attrs map[string]string
	URL   string
	// NeedsHeaders is set when the entry only plays with a custom user agent or referrer,
	// which Jellyfin's M3U tuner can't send.
	NeedsHeaders bool
}

var attrRe = regexp.MustCompile(`([A-Za-z0-9-]+)="([^"]*)"`)

// ParseM3U reads an extended M3U playlist.
func ParseM3U(r io.Reader) []M3UEntry {
	var out []M3UEntry
	var cur *M3UEntry
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "#EXTINF:"):
			e := M3UEntry{Attrs: map[string]string{}}
			head := line
			if i := strings.LastIndex(line, `"`); i >= 0 {
				head = line[i:]
			}
			if _, name, ok := strings.Cut(head, ","); ok {
				e.Name = strings.TrimSpace(name)
			}
			for _, m := range attrRe.FindAllStringSubmatch(line, -1) {
				e.Attrs[strings.ToLower(m[1])] = m[2]
			}
			if e.Attrs["http-user-agent"] != "" || e.Attrs["http-referrer"] != "" {
				e.NeedsHeaders = true
			}
			cur = &e
		case strings.HasPrefix(line, "#EXTVLCOPT:"):
			if cur != nil {
				cur.NeedsHeaders = true
			}
		case line == "" || strings.HasPrefix(line, "#"):
		default:
			if cur != nil {
				cur.URL = line
				out = append(out, *cur)
				cur = nil
			}
		}
	}
	return out
}

var accentRepl = strings.NewReplacer(
	"à", "a", "â", "a", "ä", "a", "é", "e", "è", "e", "ê", "e", "ë", "e",
	"î", "i", "ï", "i", "ô", "o", "ö", "o", "ù", "u", "û", "u", "ü", "u", "ç", "c",
)

var bracketRe = regexp.MustCompile(`\([^)]*\)|\[[^]]*\]`)

// normName reduces a channel name to lowercase ASCII letters and digits: "TF1 Séries Films" -> "tf1seriesfilms".
func normName(s string) string {
	s = accentRepl.Replace(strings.ToLower(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// matchKeys are the names an entry can match a Freebox channel by: the tvg-id
// stem ("TF1SeriesFilms.fr@SD" -> "tf1seriesfilms") and the display name without
// "(1080p)" or "[Geo-blocked]".
func (e M3UEntry) matchKeys() []string {
	var keys []string
	if id := e.Attrs["tvg-id"]; id != "" {
		stem, _, _ := strings.Cut(id, ".")
		stem, _, _ = strings.Cut(stem, "@")
		if k := normName(stem); k != "" {
			keys = append(keys, k)
		}
	}
	if k := normName(bracketRe.ReplaceAllString(e.Name, "")); k != "" {
		keys = append(keys, k)
	}
	return keys
}

// FallbackIndex groups playable fallback entries by match key, in playlist order.
func FallbackIndex(entries []M3UEntry) map[string][]M3UEntry {
	idx := map[string][]M3UEntry{}
	for _, e := range entries {
		if e.NeedsHeaders || !strings.HasPrefix(e.URL, "http") {
			continue
		}
		seen := map[string]bool{}
		for _, k := range e.matchKeys() {
			if !seen[k] {
				idx[k] = append(idx[k], e)
				seen[k] = true
			}
		}
	}
	return idx
}

// FetchM3U downloads and parses a playlist.
func FetchM3U(ctx context.Context, client *http.Client, url string) ([]M3UEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &APIError{Status: resp.StatusCode, Path: url}
	}
	return ParseM3U(io.LimitReader(resp.Body, 32<<20)), nil
}

// StreamAlive checks that a fallback URL answers 200, and for HLS that it returns a playlist.
// Public streams often turn 403 or start asking for tokens; dead ones are skipped.
func StreamAlive(ctx context.Context, client *http.Client, url string) bool {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	head := make([]byte, 7)
	n, _ := io.ReadFull(resp.Body, head)
	if strings.Contains(strings.ToLower(url), ".m3u8") {
		return string(head[:n]) == "#EXTM3U"
	}
	return n > 0
}
