// Command freebox-tv serves Freebox TV to Jellyfin (or any M3U/XMLTV client):
// a channel playlist, an XMLTV guide from the Freebox EPG, and an RTSP (UDP) to
// HTTP MPEG-TS relay. Channels the Freebox won't relay can come from a fallback M3U.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"syscall"
	"time"
)

var version = "dev"

type config struct {
	Listen        string
	FreeboxHost   string
	BouquetID     int
	FallbackM3U   string
	FallbackAllow string
	Logos         string
	EPGDays       int
	EPGPacing     time.Duration
	EPGRefresh    time.Duration
	LineupRefresh time.Duration
	StreamLinger  time.Duration
	LogLevel      slog.Level
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func loadConfig() (config, error) {
	c := config{
		Listen:        env("LISTEN_ADDR", ":"+env("PORT", "8765")),
		FreeboxHost:   env("FREEBOX_HOST", "mafreebox.freebox.fr"),
		FallbackM3U:   os.Getenv("FALLBACK_M3U"),
		FallbackAllow: env("FALLBACK_CHANNELS", DefaultFallbackChannels),
	}
	var err error
	ints := []struct {
		key string
		def string
		dst *int
	}{{"BOUQUET_ID", "0", &c.BouquetID}, {"EPG_DAYS", "7", &c.EPGDays}}
	for _, i := range ints {
		if *i.dst, err = strconv.Atoi(env(i.key, i.def)); err != nil {
			return c, fmt.Errorf("%s: %w", i.key, err)
		}
	}
	durs := []struct {
		key string
		def string
		dst *time.Duration
	}{
		{"EPG_PACING", "4s", &c.EPGPacing},
		{"EPG_REFRESH", "3h", &c.EPGRefresh},
		{"LINEUP_REFRESH", "15m", &c.LineupRefresh},
		{"STREAM_LINGER", "10s", &c.StreamLinger},
	}
	for _, d := range durs {
		if *d.dst, err = time.ParseDuration(env(d.key, d.def)); err != nil {
			return c, fmt.Errorf("%s: %w", d.key, err)
		}
	}
	switch c.Logos = env("LOGOS", "iptv-org"); c.Logos {
	case "iptv-org", "freebox":
	default:
		return c, fmt.Errorf("LOGOS: %q, want iptv-org or freebox", c.Logos)
	}
	if err := c.LogLevel.UnmarshalText([]byte(env("LOG_LEVEL", "info"))); err != nil {
		return c, fmt.Errorf("LOG_LEVEL: %w", err)
	}
	return c, nil
}

var streamPathRe = regexp.MustCompile(`^[0-9]+$`)
var flavourRe = regexp.MustCompile(`^[a-z]*$`)

func baseURL(r *http.Request) string { return "http://" + r.Host }

func newMux(fb *Freebox, lineups *LineupBuilder, guide *Guide, hub *Hub) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })

	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		st := map[string]any{"version": version, "relays": hub.Status(), "guide_built": guide.BuiltAt()}
		if l := lineups.Current(); l != nil {
			n := 0
			for _, c := range l.Channels {
				if c.FallbackURL != "" {
					n++
				}
			}
			st["channels"], st["fallback_channels"], st["lineup_built"] = len(l.Channels), n, l.BuiltAt
		}
		w.Header().Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(st)
	})

	mux.HandleFunc("GET /playlist.m3u", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		l, err := lineups.Get(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
		fmt.Fprint(w, l.RenderM3U(baseURL(r)))
	})

	mux.HandleFunc("GET /epg.xml", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
		defer cancel()
		doc, err := guide.Get(ctx)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = w.Write(bytes.ReplaceAll(doc, []byte(baseURLMarker), []byte(baseURL(r))))
	})

	// GET also answers HEAD; the Freebox itself returns 404 to HEAD, which Jellyfin sends for logos.
	mux.HandleFunc("GET /img/{path...}", func(w http.ResponseWriter, r *http.Request) {
		rel := r.PathValue("path")
		if !validImgPath(rel) {
			http.Error(w, "invalid path", http.StatusBadRequest)
			return
		}
		fb.CopyImage(r.Context(), rel, w)
	})

	mux.HandleFunc("GET /stream/{ns}/{svc}", func(w http.ResponseWriter, r *http.Request) {
		ns, svc, fl := r.PathValue("ns"), r.PathValue("svc"), r.URL.Query().Get("flavour")
		if !streamPathRe.MatchString(ns) || !streamPathRe.MatchString(svc) || !flavourRe.MatchString(fl) {
			http.Error(w, "invalid stream", http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Type", "video/mp2t")
			return
		}
		hub.ServeStream(w, r, ns, svc, fl)
	})
	return mux
}

func healthcheck(listen string) int {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return 1
	}
	c := http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://127.0.0.1:" + port + "/health")
	if err != nil {
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		os.Exit(2)
	}
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "healthcheck":
			os.Exit(healthcheck(cfg.Listen))
		case "version":
			fmt.Println(version)
			return
		}
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel})))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	fb := &Freebox{Host: cfg.FreeboxHost, HTTP: &http.Client{Timeout: 20 * time.Second}}
	lineups := &LineupBuilder{FB: fb, BouquetID: cfg.BouquetID, FallbackM3U: cfg.FallbackM3U, FallbackAllow: ParseAllow(cfg.FallbackAllow), HTTP: &http.Client{Timeout: 20 * time.Second}}
	if cfg.Logos == "iptv-org" {
		lineups.Logos = &LogoSource{HTTP: &http.Client{Timeout: 2 * time.Minute}} // two JSON files, about 14 MB
	}
	guide := &Guide{FB: fb, Lineup: lineups, Days: cfg.EPGDays, Pacing: cfg.EPGPacing, Refresh: cfg.EPGRefresh}
	hub := &Hub{FreeboxHost: cfg.FreeboxHost, Linger: cfg.StreamLinger}

	go lineups.Run(ctx, cfg.LineupRefresh)
	go guide.Run(ctx)

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           newMux(fb, lineups, guide, hub),
		ReadHeaderTimeout: 10 * time.Second,
		// no WriteTimeout: streams are endless
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	slog.Info("freebox-tv listening", "addr", cfg.Listen, "freebox", cfg.FreeboxHost, "version", version, "fallback", cfg.FallbackM3U != "")
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("server", "err", err)
		os.Exit(1)
	}
}
