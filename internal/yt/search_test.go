package yt

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type song struct{ title, artist, artistID, album string }

func songRow(id string, s song) map[string]any {
	run := func(text, browse, page string) map[string]any {
		r := map[string]any{"text": text}
		if browse != "" {
			r["navigationEndpoint"] = map[string]any{"browseEndpoint": map[string]any{"browseId": browse,
				"browseEndpointContextSupportedConfigs": map[string]any{"browseEndpointContextMusicConfig": map[string]any{"pageType": page}}}}
		}
		return r
	}
	col := func(runs ...any) map[string]any {
		return map[string]any{"musicResponsiveListItemFlexColumnRenderer": map[string]any{"text": map[string]any{"runs": runs}}}
	}
	return map[string]any{"musicResponsiveListItemRenderer": map[string]any{"playlistItemData": map[string]any{"videoId": id},
		"flexColumns": []any{col(run(s.title, "", "")), col(run(s.artist, s.artistID, pageArtist), run(" • ", "", ""), run(s.album, "MPRE", pageAlbum))}}}
}

func rowsOf(prefix string, songs []song) []any {
	var out []any
	for i, s := range songs {
		out = append(out, songRow((prefix + "00000000000")[:10]+string(rune('a'+i)), s))
	}
	return out
}

func searchClient(t *testing.T, cookie string, refuseSignedIn bool) *Client {
	found := []song{
		{"Vogue", "Madonna", "UCmad", "Vogue"}, {"Hung Up", "Madonna", "UCmad", "Confessions"}, {"Frozen", "Madonna", "UCmad", "Ray of Light"},
		{"Madonna Mix", "Somebody Else", "UCelse", "Mix"}, {"La Isla Bonita (Karaoke Version)", "Karaoke Hits", "UCkar", "Karaoke"},
		{"Like a Virgin (Tribute to Madonna)", "The Players", "UCpl", "Hits"}, {"Cover Me", "Björk", "UCbj", "Post"},
		{"Frozen (Cover)", "Someone", "UCs", "X"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuseSignedIn && r.Header.Get("Cookie") != "" {
			w.WriteHeader(401)
			return
		}
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		shelf := func(rows []any, more map[string]any) map[string]any {
			m := map[string]any{"contents": rows}
			for k, v := range more {
				m[k] = v
			}
			return map[string]any{"contents": map[string]any{"musicShelfRenderer": m}}
		}
		var out map[string]any
		switch {
		case strings.HasSuffix(r.URL.Path, "/search") && r.URL.Query().Get("ctoken") == "more":
			out = shelf(rowsOf("p2", []song{{"Second page", "Björk", "UCbj", "Post"}}), nil)
		case strings.HasSuffix(r.URL.Path, "/search"):
			out = shelf(rowsOf("p1", found), map[string]any{"continuations": []any{map[string]any{"nextContinuationData": map[string]any{"continuation": "more"}}}})
		case b["browseId"] == "UCmad":
			out = shelf(nil, map[string]any{"bottomEndpoint": map[string]any{"browseEndpoint": map[string]any{"browseId": "VLOLAKmad"}}})
		case b["browseId"] == "VLOLAKmad":
			out = shelf(rowsOf("pl", []song{{"Vogue", "Madonna", "UCmad", "Vogue"}, {"Deeper", "Madonna", "UCmad", "Erotica"},
				{"Not hers", "Other", "UCo", "Y"}, {"Holiday", "Madonna", "UCmad", "Madonna"}, {"Hung Up", "Madonna", "UCmad", "Z"}}), nil)
		default:
			t.Errorf("asked %s %v", r.URL, b)
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	c := New(srv.Client(), cookie, "", "")
	c.MusicBase = srv.URL
	return c
}

func titles(t []Track) string {
	var s []string
	for _, x := range t {
		s = append(s, x.Title)
	}
	return strings.Join(s, "; ")
}

func TestSearch(t *testing.T) {
	for _, tc := range []struct{ q, want string }{
		{"madonna", "Vogue; Deeper; Holiday; Hung Up"},
		{"Maddona", "Vogue; Deeper; Holiday; Hung Up"},
		{"vogue", "Vogue; Hung Up; Frozen; Madonna Mix; Cover Me; Second page"},
		{"karaoke", "Vogue; Hung Up; Frozen; Madonna Mix; La Isla Bonita (Karaoke Version); Cover Me; Second page"},
	} {
		got, err := searchClient(t, "", false).SearchSongs(context.Background(), tc.q)
		if err != nil || titles(got) != tc.want {
			t.Errorf("%s: %v\n got %s\nwant %s", tc.q, err, titles(got), tc.want)
		}
	}
	// a sign-in YouTube refuses doesn't stop a search
	got, err := searchClient(t, "SAPISID=a/b; SID=c", true).SearchSongs(context.Background(), "madonna")
	if err != nil || len(got) != 4 {
		t.Errorf("refused sign-in: %v, %d songs", err, len(got))
	}
}

// A song found without the sign-in has no library tokens: its own page gives them.
func TestLibraryTokensFromSongPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := func(s string) map[string]any {
			return map[string]any{"feedbackEndpoint": map[string]any{"feedbackToken": s}}
		}
		json.NewEncoder(w).Encode(map[string]any{"contents": map[string]any{"playlistPanelVideoRenderer": map[string]any{"videoId": "aaaaaaaaaaa",
			"menu": map[string]any{"items": []any{map[string]any{"toggleMenuServiceItemRenderer": map[string]any{"defaultIcon": map[string]any{"iconType": "BOOKMARK_BORDER"},
				"defaultServiceEndpoint": tok("ADD"), "toggledServiceEndpoint": tok("REM")}}}}}}})
	}))
	defer srv.Close()
	c := New(srv.Client(), "SAPISID=a/b", "", "")
	c.MusicBase = srv.URL
	got, err := c.WithLibraryTokens(context.Background(), Track{ID: "aaaaaaaaaaa", Title: "X"})
	if err != nil || got.LibAdd != "ADD" || got.LibRemove != "REM" {
		t.Fatalf("%+v %v", got, err)
	}
}
