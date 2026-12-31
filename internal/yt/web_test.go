package yt

import (
	"context"
	"net/http"
	"reflect"
	"testing"
)

func text(s string) map[string]any { return map[string]any{"runs": []any{map[string]any{"text": s}}} }

func video(id, title, length string) map[string]any {
	r := map[string]any{"videoId": id, "title": text(title), "ownerText": text("Chan - Topic"),
		"thumbnail": map[string]any{"thumbnails": []any{map[string]any{"url": "https://i.ytimg.com/vi/" + id + "/hq720.jpg"}}}}
	if length != "" {
		r["lengthText"] = map[string]any{"simpleText": length}
	}
	return map[string]any{"videoRenderer": r}
}

func lockup(id, kind string) map[string]any {
	return map[string]any{"lockupViewModel": map[string]any{"contentId": id, "contentType": kind,
		"metadata": map[string]any{"lockupMetadataViewModel": map[string]any{"title": map[string]any{"content": "New shape"},
			"metadata": map[string]any{"contentMetadataViewModel": map[string]any{"metadataRows": []any{map[string]any{
				"metadataParts": []any{map[string]any{"text": map[string]any{"content": "Maker"}}}}}}}}},
		"contentImage": map[string]any{"thumbnailViewModel": map[string]any{
			"image": map[string]any{"sources": []any{map[string]any{"url": "https://i.ytimg.com/x.jpg"}}},
			"overlays": []any{map[string]any{"thumbnailOverlayBadgeViewModel": map[string]any{"thumbnailBadges": []any{
				map[string]any{"thumbnailBadgeViewModel": map[string]any{"text": "4:05"}}}}}}}}}}
}

func TestSearchVideos(t *testing.T) {
	_, c := newFake(t, func(ep string, body map[string]any, r *http.Request) any {
		if r.Header.Get("Cookie") != "" {
			t.Error("cookies sent")
		}
		if body["continuation"] == "P2" {
			return map[string]any{"x": []any{video(id(1), "Again", "1:00"), lockup(id(3), "LOCKUP_CONTENT_TYPE_VIDEO"),
				lockup("PLsomelist", "LOCKUP_CONTENT_TYPE_PLAYLIST")}}
		}
		if body["params"] != searchVideos || body["query"] != "q" {
			t.Errorf("%v", body)
		}
		return map[string]any{"contents": []any{video(id(1), "One", "10:00:01"), video(id(2), "Live now", ""),
			map[string]any{"reelShelfRenderer": map[string]any{"items": []any{video(id(8), "Short", "0:20")}}}, cont("P2")}}
	})
	l, err := c.SearchVideos(context.Background(), "q")
	if err != nil || len(l) != 2 {
		t.Fatalf("%+v %v", l, err)
	}
	if l[0].ID != id(1) || l[0].Artist != "Chan" || l[0].Seconds != 36001 {
		t.Errorf("%+v", l[0])
	}
	if want := (Track{ID: id(3), Title: "New shape", Artist: "Maker", Seconds: 245, Thumb: "https://i.ytimg.com/x.jpg"}); !reflect.DeepEqual(l[1], want) {
		t.Errorf("%+v", l[1])
	}
}

func TestSearchVideosFallsBack(t *testing.T) {
	_, c := newFake(t, func(ep string, body map[string]any, r *http.Request) any {
		if str(body, "context", "client", "clientName") == "WEB" {
			return map[string]any{"contents": []any{map[string]any{"aNewShape": 1}}}
		}
		if body["params"] != searchMusicVideos {
			t.Errorf("%v", body)
		}
		return shelf(track(id(4), "From Music", "A", "", "3:00", true))
	})
	if l, err := c.SearchVideos(context.Background(), "q"); err != nil || len(l) != 1 || l[0].ID != id(4) {
		t.Fatalf("%+v %v", l, err)
	}
}

func TestRadio(t *testing.T) {
	panel := func(i, title string) map[string]any {
		return map[string]any{"playlistPanelVideoRenderer": map[string]any{"videoId": i, "title": text(title), "lengthText": text("2:00"),
			"longBylineText": map[string]any{"runs": []any{run("A", pageArtist, "U"), run(" & ", "", ""), run("B", pageArtist, "U"), run("Rec", pageAlbum, "M")}}}}
	}
	_, c := newFake(t, func(ep string, body map[string]any, r *http.Request) any {
		if ep != "next" || body["playlistId"] != "RDAMVM"+id(1) {
			t.Errorf("%s %v", ep, body)
		}
		return map[string]any{"contents": []any{panel(id(1), "One"), map[string]any{"playlistPanelVideoWrapperRenderer": map[string]any{
			"counterpart": []any{map[string]any{"counterpartRenderer": panel(id(7), "The video")}}, "primaryRenderer": panel(id(2), "Two")}}}}
	})
	l, err := c.Radio(context.Background(), id(1))
	if err != nil || len(l) != 2 || l[1].ID != id(2) || l[1].Artist != "A, B" || l[1].Album != "Rec" || l[1].Seconds != 120 {
		t.Fatalf("%+v %v", l, err)
	}
}

func TestPickAudio(t *testing.T) {
	f := func(url, mime string, rate int, name string, def, drc bool) map[string]any {
		m := map[string]any{"url": url, "mimeType": mime, "bitrate": float64(rate), "isDrc": drc}
		if name != "" {
			m["audioTrack"] = map[string]any{"displayName": name, "audioIsDefault": def}
		}
		return m
	}
	pick := func(format string, l ...any) string {
		s, _ := pickAudio(map[string]any{"streamingData": map[string]any{"adaptiveFormats": l}}, format, Player{})
		return s.URL
	}
	if got := pick("m4a", f("dub", "audio/mp4", 200, "French", true, false), f("orig", "audio/mp4", 100, "English original", false, false),
		f("desc", "audio/mp4", 300, "English descriptive", false, false)); got != "orig" {
		t.Error(got)
	}
	plain := []any{f("drc", "audio/mp4", 130, "", false, true), f("aac", "audio/mp4", 129, "", false, false), f("opus", "audio/webm", 160, "", false, false)}
	if got := pick("m4a", plain...); got != "aac" {
		t.Error(got)
	}
	if got := pick("opus", plain...); got != "opus" {
		t.Error(got)
	}
	if got := pick("m4a", plain[2]); got != "opus" {
		t.Error(got)
	}
}
