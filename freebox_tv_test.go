package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const sampleM3U = `#EXTM3U
#EXTINF:-1 tvg-id="TF1.fr@SD" tvg-logo="https://i.imgur.com/x.png" group-title="Entertainment",TF1 (1080p)
https://cdn.example/tf1/playlist.m3u8
#EXTINF:-1 tvg-id="M6.fr@HD" http-user-agent="Mozilla/5.0" group-title="Entertainment",M6 HD (1080p)
#EXTVLCOPT:http-user-agent=Mozilla/5.0
https://cdn.example/m6hd/index.m3u8
#EXTINF:-1 tvg-id="M6.fr@SD" group-title="Entertainment",M6 SD (1080p)
https://cdn.example/m6/playlist.m3u8
#EXTINF:-1 tvg-id="TF1SeriesFilms.fr@SD",TF1 Series Films (1080p)
https://cdn.example/tf1sf/playlist.m3u8
#EXTINF:-1 tvg-id="TMC.fr@HD",TMC HD (1080p) [Geo-blocked]
rtmp://example/tmc
`

func TestFallbackIndex(t *testing.T) {
	idx := FallbackIndex(ParseM3U(strings.NewReader(sampleM3U)))
	for name, want := range map[string]string{
		"TF1":              "https://cdn.example/tf1/playlist.m3u8",
		"M6":               "https://cdn.example/m6/playlist.m3u8", // the HD entry needs a user agent
		"TF1 Séries Films": "https://cdn.example/tf1sf/playlist.m3u8",
	} {
		got := idx[normName(name)]
		if len(got) != 1 || got[0].URL != want {
			t.Errorf("%s: got %+v, want %s", name, got, want)
		}
	}
	if len(idx["tmc"]) != 0 {
		t.Errorf("non-HTTP entry kept: %+v", idx["tmc"])
	}
}

func TestParseAllowDefault(t *testing.T) {
	allow := ParseAllow(DefaultFallbackChannels)
	for _, n := range []string{"TF1", "M6", "W9", "TMC", "TFX", "LCI", "TF1 Séries Films", "6ter"} {
		if !allow[normName(n)] {
			t.Errorf("%s not allowed by default", n)
		}
	}
	for _, n := range []string{"CANAL+", "Eurosport 1", "MTV"} {
		if allow[normName(n)] {
			t.Errorf("pay channel %s allowed by default", n)
		}
	}
}

func TestPickStream(t *testing.T) {
	ns, svc, fl, ok := pickStream([]Stream{
		{RTSP: "rtsp://mafreebox.freebox.fr/fbxtv_pub/stream?namespace=1&service=201", Quality: "auto"},
		{RTSP: "rtsp://mafreebox.freebox.fr/fbxtv_pub/stream?namespace=1&service=201&flavour=sd", Quality: "sd"},
		{RTSP: "rtsp://mafreebox.freebox.fr/fbxtv_pub/stream?namespace=1&service=201&flavour=hd", Quality: "hd"},
	})
	if !ok || ns != "1" || svc != "201" || fl != "hd" {
		t.Fatalf("got %s %s %s %v", ns, svc, fl, ok)
	}
	if _, _, _, ok := pickStream([]Stream{{RTSP: "rtsp://evil/other?x=1"}}); ok {
		t.Fatal("accepted a non-Freebox URL")
	}
}

func TestImgRel(t *testing.T) {
	if got := imgRel("/api/latest/tv/img/channels/logos68x60/uuid-webtv-201.png"); got != "channels/logos68x60/uuid-webtv-201.png" {
		t.Errorf("got %q", got)
	}
	for _, bad := range []string{"", "/api/latest/tv/img/../../etc/passwd", "/api/latest/tv/img/other/x.png", "https://x/y.png"} {
		if got := imgRel(bad); got != "" {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
}

func TestEpisodeNum(t *testing.T) {
	cases := map[[2]int]string{{3, 5}: "2.4.", {0, 5}: ".4.", {2, 0}: "1.."}
	for in, want := range cases {
		if got := episodeNum(in[0], in[1]); got == nil || got.Value != want {
			t.Errorf("%v: got %+v, want %s", in, got, want)
		}
	}
	if episodeNum(0, 0) != nil {
		t.Error("expected nil without season or episode")
	}
}

func TestRender(t *testing.T) {
	l := &Lineup{Channels: []LineupChannel{
		{UUID: "uuid-webtv-201", Number: 2, Name: "France 2", Logo: "channels/logos68x60/uuid-webtv-201.png", Namespace: "1", Service: "201", Flavour: "hd"},
		{UUID: "uuid-webtv-612", Number: 1, Name: "TF1 & co", FallbackURL: "https://cdn.example/tf1.m3u8"},
	}}
	m3u := l.RenderM3U("http://h:8765")
	for _, want := range []string{
		`tvg-id="uuid-webtv-201" tvg-name="France 2" tvg-chno="2" tvg-logo="http://h:8765/img/channels/logos68x60/uuid-webtv-201.png"`,
		"\nhttp://h:8765/stream/1/201?flavour=hd\n",
		`tvg-name="TF1 &amp; co"`,
		"\nhttps://cdn.example/tf1.m3u8\n",
	} {
		if !strings.Contains(m3u, want) {
			t.Errorf("playlist lacks %q:\n%s", want, m3u)
		}
	}
	doc, err := renderXMLTV(l, map[progKey]Programme{
		{"uuid-webtv-612", 1795780500, "a"}: {Date: 1795780500, Duration: 300, Title: "Journal <13h>", PictureBig: "/api/latest/tv/img/epg/programs/168x130/x.jpg"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<programme start="20261127115500 +0000" stop="20261127120000 +0000" channel="uuid-webtv-612">`,
		`<title lang="fr">Journal &lt;13h&gt;</title>`,
		`<icon src="` + baseURLMarker + `/img/epg/programs/168x130/x.jpg">`,
	} {
		if !strings.Contains(string(doc), want) {
			t.Errorf("guide lacks %q:\n%s", want, doc)
		}
	}
}

func TestOrderBouquet(t *testing.T) {
	bq := []BouquetChannel{
		{Number: 3, SubNumber: 1, UUID: "alsace"},
		{Number: 3, UUID: "national"},
		{Number: 903, UUID: "alsace"},
		{Number: 3, SubNumber: 30, UUID: "only-sub"},
		{Number: 2, UUID: "france2"},
	}
	orderBouquet(bq)
	var got []string
	seen := map[string]bool{}
	for _, c := range bq {
		if !seen[c.UUID] {
			seen[c.UUID] = true
			got = append(got, fmt.Sprintf("%d.%d %s", c.Number, c.SubNumber, c.UUID))
		}
	}
	want := "2.0 france2,3.0 national,903.0 alsace,3.30 only-sub"
	if strings.Join(got, ",") != want {
		t.Errorf("got %s, want %s", strings.Join(got, ","), want)
	}
}

func TestLogoIndex(t *testing.T) {
	str := func(s string) *string { return &s }
	closed := "2020-01-01"
	idx := buildLogoIndex([]iptvChannel{
		{ID: "France3.fr", Name: "France 3", Country: "FR"},
		{ID: "TF1.fr", Name: "TF1", AltNames: []string{"TF 1"}, Country: "FR"},
		{ID: "TF1.xx", Name: "TF1", Country: "XX"},
		{ID: "Old.fr", Name: "Old", Country: "FR", Closed: &closed},
	}, []iptvLogo{
		{Channel: "France3.fr", Feed: str("National"), InUse: true, Tags: []string{"horizontal"}, Width: 2000, Format: "PNG", URL: "https://x/f3-wide.png"},
		{Channel: "France3.fr", Feed: str("National"), InUse: true, Width: 960, Format: "PNG", URL: "https://x/f3.png"},
		{Channel: "France3.fr", Feed: str("Alsace"), InUse: true, Width: 1387, Format: "SVG", URL: "https://upload.wikimedia.org/wikipedia/commons/2/2b/F3_Alsace.svg"},
		{Channel: "France3.fr", Feed: str("Corse"), InUse: true, Width: 900, Format: "SVG", URL: "https://elsewhere/corse.svg"},
		{Channel: "TF1.fr", InUse: true, Width: 300, Format: "JPEG", URL: "https://x/tf1-fr.jpg"},
		{Channel: "TF1.fr", InUse: false, Width: 900, Format: "PNG", URL: "https://x/tf1-old.png"},
		{Channel: "TF1.xx", InUse: true, Width: 999, Format: "PNG", URL: "https://x/tf1-xx.png"},
		{Channel: "Old.fr", InUse: true, Width: 999, Format: "PNG", URL: "https://x/old.png"},
	})
	for name, want := range map[string]string{
		"France 3":        "https://x/f3.png", // not the banner
		"France 3 Alsace": "https://upload.wikimedia.org/wikipedia/commons/thumb/2/2b/F3_Alsace.svg/500px-F3_Alsace.svg.png",
		"France 3 Corse":  "",                     // SVG outside Wikimedia
		"TF1":             "https://x/tf1-fr.jpg", // French channel, logo in use
		"TF 1":            "https://x/tf1-fr.jpg",
		"Old":             "",
	} {
		if got := idx[normName(name)]; got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}

func TestLogoFor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ok.png" {
			w.Header().Set("Content-Type", "image/png")
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	s := &LogoSource{HTTP: srv.Client(), fetched: time.Now(), checked: map[string]bool{},
		index: map[string]string{"good": srv.URL + "/ok.png", "dead": srv.URL + "/gone.png"}}
	got := s.For(context.Background(), []string{"Good", "Dead", "Unknown"})
	if len(got) != 1 || got["good"] != srv.URL+"/ok.png" {
		t.Errorf("got %v", got)
	}
}
