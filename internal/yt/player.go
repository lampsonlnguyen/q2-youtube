package yt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Player is an InnerTube client that the player API answers with plain stream URLs: one that
// needs neither YouTube's JavaScript (to decipher signatures) nor a PO token. Which clients do
// changes over time, so the list can be replaced from a file (LoadPlayers) without a new build.
type Player struct {
	Name      string `json:"clientName"`
	Version   string `json:"clientVersion"`
	ID        int    `json:"clientId"` // X-YouTube-Client-Name
	UserAgent string `json:"userAgent"`
	// Extra goes into context.client as it is (deviceMake, osName, androidSdkVersion …).
	Extra map[string]any `json:"extra,omitempty"`
}

// DefaultPlayers are yt-dlp's JS-less clients as of December 2026: visionOS first (its default),
// then the Quest's and the iPhone's apps.
func DefaultPlayers() []Player {
	return []Player{
		{Name: "VISIONOS", Version: "1.02", ID: 101,
			UserAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 15_7_3) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Safari/605.1.15",
			Extra:     map[string]any{"deviceMake": "Apple", "deviceModel": "RealityDevice17,1", "osName": "visionOS", "osVersion": "26.5.23O471"}},
		{Name: "ANDROID_VR", Version: "1.65.10", ID: 28,
			UserAgent: "com.google.android.apps.youtube.vr.oculus/1.65.10 (Linux; U; Android 12L; eureka-user Build/SQ3A.220605.009.A1) gzip",
			Extra:     map[string]any{"deviceMake": "Oculus", "deviceModel": "Quest 3", "androidSdkVersion": 32, "osName": "Android", "osVersion": "12L"}},
		{Name: "IOS", Version: "21.26.4", ID: 5,
			UserAgent: "com.google.ios.youtube/21.26.4 (iPhone16,2; U; CPU iOS 18_3_2 like Mac OS X;)",
			Extra:     map[string]any{"deviceMake": "Apple", "deviceModel": "iPhone16,2", "osName": "iPhone", "osVersion": "18.3.2.22D82"}},
	}
}

// LoadPlayers reads a JSON list of Players from path; the defaults when there is no file.
func LoadPlayers(path string) ([]Player, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return DefaultPlayers(), nil
	}
	if err != nil {
		return DefaultPlayers(), err
	}
	var p []Player
	if err := json.Unmarshal(b, &p); err != nil || len(p) == 0 {
		return DefaultPlayers(), fmt.Errorf("%s: %v", path, err)
	}
	return p, nil
}

// Stream is one song's audio as YouTube serves it.
type Stream struct {
	URL       string
	Mime      string // audio/mp4 or audio/webm
	Itag      int
	Size      int64 // 0 when YouTube didn't say
	Bitrate   int
	Expires   time.Time
	UserAgent string // the player client's: googlevideo checks it against the URL
	Client    string
}

// Ext is the file extension for the stream's container.
func (s Stream) Ext() string {
	if strings.HasPrefix(s.Mime, "audio/webm") {
		return "webm"
	}
	return "m4a"
}

// Resolve asks each player client in turn for videoID's audio. format is "m4a" (AAC, the
// default) or "opus" (WebM); the other is taken when a client has only that.
func (c *Client) Resolve(ctx context.Context, videoID, format string) (Stream, error) {
	if !ValidID(videoID) {
		return Stream{}, ErrUnplayable
	}
	var errs []string
	for _, p := range c.Players {
		s, err := c.resolveWith(ctx, p, videoID, format)
		if err == nil {
			return s, nil
		}
		if ctx.Err() != nil {
			return Stream{}, ctx.Err()
		}
		errs = append(errs, p.Name+": "+err.Error())
	}
	return Stream{}, fmt.Errorf("%w (%s)", ErrUnplayable, strings.Join(errs, "; "))
}

func (c *Client) resolveWith(ctx context.Context, p Player, videoID, format string) (Stream, error) {
	client := map[string]any{"clientName": p.Name, "clientVersion": p.Version, "hl": "en", "timeZone": "UTC", "utcOffsetMinutes": 0}
	if p.UserAgent != "" {
		client["userAgent"] = p.UserAgent
	}
	for k, v := range p.Extra {
		client[k] = v
	}
	body := map[string]any{
		"context": map[string]any{"client": client},
		"videoId": videoID,
		"playbackContext": map[string]any{"contentPlaybackContext": map[string]any{
			"html5Preference": "HTML5_PREF_WANTS"}},
		"contentCheckOk": true,
		"racyCheckOk":    true,
	}
	h := http.Header{}
	h.Set("User-Agent", p.UserAgent)
	h.Set("Origin", ytOrigin)
	h.Set("X-YouTube-Client-Name", strconv.Itoa(p.ID))
	h.Set("X-YouTube-Client-Version", p.Version)
	resp, err := c.askPlayer(ctx, h, body, false)
	if err != nil {
		return Stream{}, err
	}
	if st := str(resp, "playabilityStatus", "status"); st != "OK" {
		why := str(resp, "playabilityStatus", "reason")
		if why == "" {
			why = st
		}
		return Stream{}, errors.New(why)
	}
	return pickAudio(resp, format, p)
}

// pickAudio is the best audio-only format of the answer: the video's own language before a dub or
// an audio description, then format's container, then plain sound before DRC, then the bitrate.
func pickAudio(resp map[string]any, format string, p Player) (Stream, error) {
	want := "audio/mp4"
	if format == "opus" {
		want = "audio/webm"
	}
	var best Stream
	bestRank := [4]int{-1}
	for _, f := range asList(get(resp, "streamingData", "adaptiveFormats")) {
		mime := str(f, "mimeType")
		u := str(f, "url")
		if !strings.HasPrefix(mime, "audio/") || u == "" { // a signatureCipher needs the JS player
			continue
		}
		s := Stream{URL: u, Mime: mime, UserAgent: p.UserAgent, Client: p.Name}
		s.Itag, _ = strconv.Atoi(str(f, "itag"))
		s.Size, _ = strconv.ParseInt(str(f, "contentLength"), 10, 64)
		s.Bitrate, _ = strconv.Atoi(str(f, "bitrate"))
		s.Expires = expiry(u)
		rank := [4]int{trackRank(f), 0, 1, s.Bitrate}
		if strings.HasPrefix(mime, want) {
			rank[1] = 1
		}
		if get(f, "isDrc") == true {
			rank[2] = 0
		}
		for i := range rank {
			if rank[i] != bestRank[i] {
				if rank[i] > bestRank[i] {
					best, bestRank = s, rank
				}
				break
			}
		}
	}
	if best.URL != "" {
		return best, nil
	}
	if str(resp, "videoDetails", "isLive") == "true" || get(resp, "videoDetails", "isLive") == true {
		return Stream{}, errors.New("live streams can't be played")
	}
	return Stream{}, errors.New("no audio format with a plain URL")
}

// trackRank orders a video's audio tracks: the original, the default, any other, a description.
func trackRank(f any) int {
	if get(f, "audioTrack") == nil {
		return 3 // the video has one track
	}
	name := strings.ToLower(str(f, "audioTrack", "displayName"))
	switch {
	case strings.Contains(name, "descriptive"):
		return 0
	case strings.Contains(name, "original"):
		return 3
	case get(f, "audioTrack", "audioIsDefault") == true:
		return 2
	}
	return 1
}

func expiry(u string) time.Time {
	if pu, err := url.Parse(u); err == nil {
		if e, err := strconv.ParseInt(pu.Query().Get("expire"), 10, 64); err == nil {
			return time.Unix(e, 0)
		}
	}
	return time.Now().Add(5 * time.Hour)
}

// Fetch is bytes [start, end] of a stream (end -1: to its end), as googlevideo serves them.
func (c *Client) Fetch(ctx context.Context, s Stream, start, end int64) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", s.URL, nil)
	if err != nil {
		return nil, err
	}
	if s.UserAgent != "" {
		req.Header.Set("User-Agent", s.UserAgent)
	}
	rng := "bytes=" + strconv.FormatInt(start, 10) + "-"
	if end >= 0 {
		rng += strconv.FormatInt(end, 10)
	}
	req.Header.Set("Range", rng)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != 200 && res.StatusCode != 206 {
		io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		res.Body.Close()
		return nil, &APIError{Endpoint: "stream", HTTP: res.StatusCode}
	}
	return res, nil
}

// Streams keeps resolved streams until shortly before they expire, so a seek or a replay asks
// YouTube's player API once.
type Streams struct {
	C *Client

	mu    sync.Mutex
	cache map[string]Stream
	// one resolve at a time per song: the player opens a URL several times as it starts
	wait map[string]chan struct{}
}

// Get is videoID's stream in format ("m4a" or "opus"), from the cache while it is good for
// another 20 minutes.
func (s *Streams) Get(ctx context.Context, videoID, format string) (Stream, error) {
	key := videoID + "/" + format
	for {
		s.mu.Lock()
		if s.cache == nil {
			s.cache, s.wait = map[string]Stream{}, map[string]chan struct{}{}
		}
		if st, ok := s.cache[key]; ok && time.Until(st.Expires) > 20*time.Minute {
			s.mu.Unlock()
			return st, nil
		}
		if w, ok := s.wait[key]; ok {
			s.mu.Unlock()
			select {
			case <-w:
				continue
			case <-ctx.Done():
				return Stream{}, ctx.Err()
			}
		}
		w := make(chan struct{})
		s.wait[key] = w
		s.mu.Unlock()
		st, err := s.C.Resolve(ctx, videoID, format)
		s.mu.Lock()
		delete(s.wait, key)
		close(w)
		if err == nil {
			if len(s.cache) > 200 {
				s.cache = map[string]Stream{}
			}
			s.cache[key] = st
		}
		s.mu.Unlock()
		return st, err
	}
}

// Cached is videoID's stream when Get would answer with it at once.
func (s *Streams) Cached(videoID, format string) (Stream, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.cache[videoID+"/"+format]
	return st, ok && time.Until(st.Expires) > 20*time.Minute
}

// Put keeps st as videoID's stream in format.
func (s *Streams) Put(videoID, format string, st Stream) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil {
		s.cache, s.wait = map[string]Stream{}, map[string]chan struct{}{}
	}
	s.cache[videoID+"/"+format] = st
}

// Forget drops videoID's stream, as when googlevideo refused it.
func (s *Streams) Forget(videoID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.cache {
		if strings.HasPrefix(k, videoID+"/") {
			delete(s.cache, k)
		}
	}
}
