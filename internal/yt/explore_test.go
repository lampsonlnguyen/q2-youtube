package yt

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func twoRow(title, subtitle string, nav map[string]any) map[string]any {
	return map[string]any{"musicTwoRowItemRenderer": map[string]any{"title": map[string]any{"runs": []any{run(title, "", "")}},
		"subtitle": map[string]any{"runs": []any{run(subtitle, "", "")}}, "navigationEndpoint": nav}}
}

func browseTo(id string) map[string]any {
	return map[string]any{"browseEndpoint": map[string]any{"browseId": id}}
}

func carousel(strap, title string, more any, items ...any) map[string]any {
	h := map[string]any{"title": map[string]any{"runs": []any{run(title, "", "")}}, "strapline": map[string]any{"runs": []any{run(strap, "", "")}}}
	if more != nil {
		h["moreContentButton"] = map[string]any{"buttonRenderer": map[string]any{"navigationEndpoint": more}}
	}
	return map[string]any{"musicCarouselShelfRenderer": map[string]any{
		"header": map[string]any{"musicCarouselShelfBasicHeaderRenderer": h}, "contents": items}}
}

func sections(loggedIn, next string, shelves ...any) map[string]any {
	s := map[string]any{"contents": shelves}
	if next != "" {
		s["continuations"] = []any{map[string]any{"nextContinuationData": map[string]any{"continuation": next}}}
	}
	return map[string]any{
		"responseContext": map[string]any{"serviceTrackingParams": []any{map[string]any{"params": []any{map[string]any{"key": "logged_in", "value": loggedIn}}}}},
		"contents":        map[string]any{"sectionListRenderer": s}}
}

func TestHome(t *testing.T) {
	watch := map[string]any{"watchEndpoint": map[string]any{"videoId": id(5)}}
	_, c := newFake(t, func(ep string, body map[string]any, r *http.Request) any {
		if body["browseId"] != HomeID {
			t.Errorf("browse %v", body)
		}
		switch r.URL.Query().Get("ctoken") {
		case "":
			return sections("1", "T=1", carousel("José", "Listen again", nil,
				twoRow("Five", "Song", watch), twoRow("Album", "Album • X", browseTo("MPREb_1")),
				twoRow("A podcast", "Podcast", browseTo("MPSPPL1")), twoRow("Mix", "Mix • YouTube Music", browseTo("VLRDTMAK5uy_x"))))
		case "T=1":
			return map[string]any{"continuationContents": map[string]any{"sectionListContinuation": map[string]any{
				"continuations": []any{map[string]any{"nextContinuationData": map[string]any{"continuation": "T2"}}},
				"contents": []any{carousel("SIMILAR TO", "Zoé", browseTo("UCzoe"), twoRow("Caifanes", "Artist", browseTo("UCcai"))),
					carousel("", "Listen again", nil, track(id(6), "Six", "B", "C", "3:00", true)),
					carousel("", "Podcasts", nil, twoRow("A podcast", "Podcast", browseTo("MPSPPL1")))}}}}
		}
		return 500 // a page that fails leaves the shelves before it
	})
	s, err := c.BrowsePage(context.Background(), HomeID, "")
	if err != nil || len(s) != 3 {
		t.Fatalf("%d shelves, %v: %+v", len(s), err, s)
	}
	kinds := ""
	for _, i := range s[0].Items {
		kinds += i.Kind + ":" + i.ID + " "
	}
	if s[0].Title != "Listen again" || kinds != "song:"+id(5)+" album:MPREb_1 playlist:RDTMAK5uy_x " {
		t.Errorf("first shelf %q %s", s[0].Title, kinds)
	}
	if s[1].Title != "Similar to Zoé" || s[1].More == nil || s[1].More.ID != "UCzoe" || s[2].Title == "Listen again" {
		t.Errorf("shelves %+v", s[1:])
	}
}

// With cookies YouTube no longer takes, Explore opens without them; Home, which would be someone
// else's, says so.
func TestExploreSignedOut(t *testing.T) {
	_, c := newFake(t, func(ep string, body map[string]any, r *http.Request) any {
		return sections("0", "", carousel("", "Trending", nil, track(id(1), "One", "A", "B", "3:00", true)))
	})
	if s, err := c.BrowsePage(context.Background(), ExploreID, ""); err != nil || len(s) != 1 {
		t.Errorf("Explore: %v %v", s, err)
	}
	if _, err := c.BrowsePage(context.Background(), HomeID, ""); err != ErrSignedOut {
		t.Errorf("Home: %v", err)
	}
}

func TestDecodeSlim(t *testing.T) {
	m, err := decodeSlim(strings.NewReader(`{"a":[1,{"menu":{"x":[1,{"y":2}]},"b":"c"}],"trackingParams":"z","menu":[],"d":true,"e":null}`))
	if err != nil || str(m, "a", 1, "b") != "c" || get(m, "a", 1, "menu") != nil || m["menu"] != nil || m["d"] != true || len(m) != 3 {
		t.Errorf("%v %v", m, err)
	}
	for _, bad := range []string{"", "[]", `{"a":`, "<html>"} {
		if _, err := decodeSlim(strings.NewReader(bad)); err == nil {
			t.Errorf("%q decoded", bad)
		}
	}
}
