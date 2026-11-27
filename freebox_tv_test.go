package main

import (
	"strings"
	"testing"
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
