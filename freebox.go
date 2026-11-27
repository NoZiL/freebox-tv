package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const apiPrefix = "/api/v16"

// Freebox is a client for the unauthenticated parts of the Freebox OS TV API.
type Freebox struct {
	Host string
	HTTP *http.Client
}

// APIError is a non-2xx answer from the Freebox.
type APIError struct {
	Status int
	Path   string
}

func (e *APIError) Error() string { return fmt.Sprintf("freebox %s: HTTP %d", e.Path, e.Status) }

var retryDelays = []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, 60 * time.Second}

// get fetches a Freebox path, backing off when the box rate-limits (HTTP 429).
func (f *Freebox) get(ctx context.Context, path string) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+f.Host+path, nil)
		if err != nil {
			return nil, err
		}
		resp, err := f.HTTP.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusTooManyRequests && attempt < len(retryDelays) {
			resp.Body.Close()
			d := retryDelays[attempt]
			slog.Warn("freebox rate limit, backing off", "path", path, "attempt", attempt+1, "delay", d)
			select {
			case <-time.After(d):
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if resp.StatusCode/100 != 2 {
			resp.Body.Close()
			return nil, &APIError{Status: resp.StatusCode, Path: path}
		}
		return resp, nil
	}
}

// getJSON fetches an API path and decodes the "result" member of the envelope.
func (f *Freebox) getJSON(ctx context.Context, path string, out any) error {
	resp, err := f.get(ctx, apiPrefix+path)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var env struct {
		Success   bool            `json:"success"`
		ErrorCode string          `json:"error_code"`
		Result    json.RawMessage `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		return fmt.Errorf("freebox %s: %w", path, err)
	}
	if !env.Success {
		return fmt.Errorf("freebox %s: api error %q", path, env.ErrorCode)
	}
	return json.Unmarshal(env.Result, out)
}

type Bouquet struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type BouquetChannel struct {
	Number    int      `json:"number"`
	SubNumber int      `json:"sub_number"`
	UUID      string   `json:"uuid"`
	Available bool     `json:"available"`
	Streams   []Stream `json:"streams"`
}

type Stream struct {
	RTSP    string `json:"rtsp"`
	Quality string `json:"quality"`
}

type ChannelInfo struct {
	Name    string `json:"name"`
	LogoURL string `json:"logo_url"`
}

type Programme struct {
	ID            string `json:"id"`
	Date          int64  `json:"date"`
	Duration      int64  `json:"duration"`
	Title         string `json:"title"`
	SubTitle      string `json:"sub_title"`
	Desc          string `json:"desc"`
	CategoryName  string `json:"category_name"`
	SeasonNumber  int    `json:"season_number"`
	EpisodeNumber int    `json:"episode_number"`
	Picture       string `json:"picture"`
	PictureBig    string `json:"picture_big"`
}

func (f *Freebox) Bouquets(ctx context.Context) ([]Bouquet, error) {
	var out []Bouquet
	return out, f.getJSON(ctx, "/tv/bouquets", &out)
}

func (f *Freebox) BouquetChannels(ctx context.Context, id int) ([]BouquetChannel, error) {
	var out []BouquetChannel
	return out, f.getJSON(ctx, fmt.Sprintf("/tv/bouquets/%d/channels", id), &out)
}

func (f *Freebox) Channels(ctx context.Context) (map[string]ChannelInfo, error) {
	var out map[string]ChannelInfo
	return out, f.getJSON(ctx, "/tv/channels", &out)
}

// EPGByTime returns the programmes airing in the 2 h block starting at ts, keyed by channel uuid.
func (f *Freebox) EPGByTime(ctx context.Context, ts int64) (map[string]map[string]Programme, error) {
	var out map[string]map[string]Programme
	return out, f.getJSON(ctx, fmt.Sprintf("/tv/epg/by_time/%d", ts), &out)
}

var imgPathRe = regexp.MustCompile(`^(channels|epg)/[A-Za-z0-9_./-]+$`)

// imgRel turns a Freebox image URL (/api/latest/tv/img/...) into the path served under /img/.
func imgRel(apiURL string) string {
	_, rel, ok := strings.Cut(apiURL, "/tv/img/")
	if !ok || !validImgPath(rel) {
		return ""
	}
	return rel
}

func validImgPath(rel string) bool {
	return imgPathRe.MatchString(rel) && !strings.Contains(rel, "..")
}

// CopyImage streams a channel logo or programme picture from the Freebox.
func (f *Freebox) CopyImage(ctx context.Context, rel string, w http.ResponseWriter) {
	resp, err := f.get(ctx, apiPrefix+"/tv/img/"+rel)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			http.Error(w, "upstream error", apiErr.Status)
			return
		}
		http.Error(w, "upstream error", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = io.Copy(w, resp.Body)
}
