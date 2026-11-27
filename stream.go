package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
)

// The Freebox sends MPEG-TS in RTP (payload type 33, RFC 2250) over UDP only; it
// answers 461 to TCP. Each RTP payload is a run of 188-byte TS packets, so relaying
// is unwrapping: no ffmpeg, no remux. One RTSP session per channel is shared by all
// viewers, and kept for a short linger so Jellyfin's probe-then-play reuses it.

const subQueue = 4096 // RTP payloads (~1.3 KB each), a few seconds of HD

type subscriber struct {
	ch     chan []byte
	closed bool
}

type relay struct {
	key  string
	hub  *Hub
	mu   sync.Mutex
	subs map[*subscriber]struct{}

	client  *gortsplib.Client
	ready   chan struct{} // closed once PLAY succeeded or start failed
	err     error
	linger  *time.Timer
	stopped bool
	packets uint64
	started time.Time
}

// Hub owns the running relays, one per Freebox stream.
type Hub struct {
	FreeboxHost string
	Linger      time.Duration

	mu     sync.Mutex
	relays map[string]*relay
}

type RelayStatus struct {
	Key     string    `json:"key"`
	Viewers int       `json:"viewers"`
	Packets uint64    `json:"rtp_packets"`
	Started time.Time `json:"started"`
}

func (h *Hub) Status() []RelayStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []RelayStatus
	for _, r := range h.relays {
		r.mu.Lock()
		out = append(out, RelayStatus{Key: r.key, Viewers: len(r.subs), Packets: r.packets, Started: r.started})
		r.mu.Unlock()
	}
	return out
}

func (h *Hub) rtspURL(ns, svc, flavour string) string {
	u := fmt.Sprintf("rtsp://%s/fbxtv_pub/stream?namespace=%s&service=%s", h.FreeboxHost, ns, svc)
	if flavour != "" {
		u += "&flavour=" + flavour
	}
	return u
}

// subscribe joins (or starts) the relay for a stream and waits until it plays.
func (h *Hub) subscribe(ns, svc, flavour string) (*relay, *subscriber, error) {
	key := ns + "/" + svc + "/" + flavour
	h.mu.Lock()
	if h.relays == nil {
		h.relays = map[string]*relay{}
	}
	r := h.relays[key]
	if r != nil {
		r.mu.Lock()
		stopping := r.stopped
		r.mu.Unlock()
		if stopping { // lingered out and closing; start a fresh session
			r = nil
		}
	}
	if r == nil {
		r = &relay{key: key, hub: h, subs: map[*subscriber]struct{}{}, ready: make(chan struct{}), started: time.Now()}
		h.relays[key] = r
		go r.run(h.rtspURL(ns, svc, flavour))
	}
	s := &subscriber{ch: make(chan []byte, subQueue)}
	r.mu.Lock()
	if r.linger != nil {
		r.linger.Stop()
		r.linger = nil
	}
	r.subs[s] = struct{}{}
	r.mu.Unlock()
	h.mu.Unlock()

	select {
	case <-r.ready:
	case <-time.After(15 * time.Second):
		r.unsubscribe(s)
		return nil, nil, errors.New("timed out starting stream")
	}
	if r.err != nil {
		r.unsubscribe(s)
		return nil, nil, r.err
	}
	return r, s, nil
}

func (r *relay) run(url string) {
	err := r.play(url)
	r.mu.Lock()
	first := r.err == nil && !isClosed(r.ready)
	if first {
		r.err = err
		close(r.ready)
	}
	r.stopped = true
	for s := range r.subs {
		r.closeSub(s)
	}
	r.mu.Unlock()

	r.hub.mu.Lock()
	if r.hub.relays[r.key] == r {
		delete(r.hub.relays, r.key)
	}
	r.hub.mu.Unlock()
	if err != nil {
		slog.Warn("relay ended", "stream", r.key, "err", err)
	} else {
		slog.Info("relay stopped", "stream", r.key)
	}
}

func isClosed(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func (r *relay) play(url string) error {
	u, err := base.ParseURL(url)
	if err != nil {
		return err
	}
	udp := gortsplib.ProtocolUDP
	c := &gortsplib.Client{
		Scheme:   u.Scheme,
		Host:     u.Host,
		Protocol: &udp,
		// UDPReadBufferSize stays at the OS default: gortsplib fails SETUP when the
		// kernel caps the buffer below the request (net.core.rmem_max).
		// The box keeps no RTCP server ports open for us; RTP still comes from its announced ones.
		AnyPortEnable: true,
		OnPacketsLost: func(lost uint64) { slog.Debug("rtp packets lost", "stream", r.key, "lost", lost) },
	}
	if err := c.Start(); err != nil {
		return err
	}
	defer c.Close()

	desc, _, err := c.Describe(u)
	if err != nil {
		return fmt.Errorf("describe: %w", err)
	}
	var mts *format.MPEGTS
	medi := desc.FindFormat(&mts)
	if medi == nil {
		return errors.New("stream is not MPEG-TS over RTP")
	}
	if _, err := c.Setup(desc.BaseURL, medi, 0, 0); err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	dec, err := mts.CreateDecoder()
	if err != nil {
		return err
	}
	c.OnPacketRTP(medi, mts, func(pkt *rtp.Packet) {
		ts, err := dec.Decode(pkt)
		if err != nil || len(ts) == 0 {
			return
		}
		buf := make([]byte, 0, len(ts)*188)
		for _, p := range ts {
			buf = append(buf, p...)
		}
		r.broadcast(buf)
	})
	if _, err := c.Play(nil); err != nil {
		return fmt.Errorf("play: %w", err)
	}

	r.mu.Lock()
	r.client = c
	close(r.ready)
	stopped := r.stopped
	r.mu.Unlock()
	if stopped {
		return nil
	}
	slog.Info("relay playing", "stream", r.key)
	err = c.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped { // closed on purpose
		return nil
	}
	return err
}

func (r *relay) broadcast(buf []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.packets++
	for s := range r.subs {
		select {
		case s.ch <- buf:
		default:
			// A viewer that can't keep up gets dropped rather than fed a broken stream.
			slog.Warn("viewer too slow, dropping", "stream", r.key)
			r.closeSub(s)
			delete(r.subs, s)
		}
	}
}

func (r *relay) closeSub(s *subscriber) {
	if !s.closed {
		s.closed = true
		close(s.ch)
	}
}

func (r *relay) unsubscribe(s *subscriber) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.subs, s)
	r.closeSub(s)
	if len(r.subs) > 0 || r.stopped || r.linger != nil {
		return
	}
	r.linger = time.AfterFunc(r.hub.Linger, func() {
		r.mu.Lock()
		if len(r.subs) > 0 || r.stopped {
			r.mu.Unlock()
			return
		}
		r.stopped = true
		c := r.client
		r.mu.Unlock()
		if c != nil {
			c.Close()
		}
	})
}

// ServeStream relays one Freebox channel as an endless MPEG-TS HTTP response.
func (h *Hub) ServeStream(w http.ResponseWriter, req *http.Request, ns, svc, flavour string) {
	r, s, err := h.subscribe(ns, svc, flavour)
	if err != nil {
		slog.Warn("stream unavailable", "stream", ns+"/"+svc+"/"+flavour, "err", err)
		http.Error(w, "stream unavailable", http.StatusBadGateway)
		return
	}
	defer r.unsubscribe(s)
	slog.Info("viewer joined", "stream", r.key, "remote", req.RemoteAddr)
	defer slog.Info("viewer left", "stream", r.key, "remote", req.RemoteAddr)

	w.Header().Set("Content-Type", "video/mp2t")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	ctx := req.Context()
	for {
		var buf []byte
		var ok bool
		select {
		case buf, ok = <-s.ch:
			if !ok {
				return
			}
		case <-ctx.Done():
			return
		}
		if _, err := w.Write(buf); err != nil {
			return
		}
		// Drain what's queued before flushing: fewer syscalls at ~800 packets/s.
	drain:
		for range 64 {
			select {
			case more, ok := <-s.ch:
				if !ok {
					break drain
				}
				if _, err := w.Write(more); err != nil {
					return
				}
			default:
				break drain
			}
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
}
