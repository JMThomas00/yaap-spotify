package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JMThomas00/yaap/sdk"
)

// signedIn is a plugin talking to a fake API (h), signed in already.
func signedIn(t *testing.T, h http.HandlerFunc) *plugin {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	accountsURL, apiURL = srv.URL, srv.URL+"/v1"
	p := &plugin{settings: map[string]string{}}
	p.c = newClient(t.TempDir())
	p.c.tok = &token{Access: "AT", Refresh: "RT", Expires: time.Now().Add(time.Hour), Scope: scopes}
	return p
}

// A song Spotify can't play says so before any sound: the stream ends (it held the station at 0:00 until a skip).
func TestUnplayableBeforeAnySound(t *testing.T) {
	p := &plugin{settings: map[string]string{}}
	p.c = newClient(t.TempDir())
	s := newSpot(p, t.TempDir())
	ended := func(ev, uri string) bool {
		sg := &song{uri: "spotify:track:T", wake: make(chan struct{}, 1)}
		s.cur = sg
		s.event(map[string]string{"PLAYER_EVENT": ev, "URI": uri})
		sg.mu.Lock()
		defer sg.mu.Unlock()
		return sg.ended
	}
	if !ended("unavailable", "spotify:track:T") {
		t.Error("unavailable, this song: ended")
	}
	if !ended("stopped", "spotify:track:T") {
		t.Error("stopped, this song: ended")
	}
	if ended("stopped", "spotify:track:BEFORE") {
		t.Error("the song before stopping as this one starts: not this one's end")
	}
	if ended("stopped", "") {
		t.Error("no uri, no sound yet: could be the song before")
	}
}

// A song that ended pauses Spotify, unless the next one has started already (a late pause silenced it).
func TestLatePauseSparesTheNextSong(t *testing.T) {
	var mu sync.Mutex
	pauses := 0
	p := signedIn(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/me/player/pause" {
			mu.Lock()
			pauses++
			mu.Unlock()
		}
		w.WriteHeader(204)
	})
	s := newSpot(p, t.TempDir())
	old := &song{uri: "spotify:track:A", wake: make(chan struct{}, 1)}
	next := &song{uri: "spotify:track:B", wake: make(chan struct{}, 1)}
	s.cur = next
	s.endSong(old)
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	if pauses != 0 {
		t.Errorf("the next song is on: no pause, got %d", pauses)
	}
	mu.Unlock()
	s.endSong(next)
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if pauses != 1 {
		t.Errorf("the song on now ended: one pause, got %d", pauses)
	}
}

// Someone else's playlist: Spotify gives its name, never its songs. The list says so, and opening it explains.
func TestSomeoneElsesPlaylist(t *testing.T) {
	p := signedIn(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/me":
			fmt.Fprint(w, `{"id": "j"}`)
		case "/v1/me/playlists":
			fmt.Fprint(w, `{"total": 3, "items": [
				{"id": "MINE", "name": "Candles & Compiles", "owner": {"id": "j", "display_name": "Jordan"}, "items": {"total": 40}},
				{"id": "THEIRS", "name": "Cyberpunk Lofi", "owner": {"id": "x", "display_name": "Elle"}, "items": {"total": 90}},
				{"id": "SHARED", "name": "Road Trip", "owner": {"id": "y", "display_name": "Sam"}, "collaborative": true, "items": {"total": 12}}]}`)
		case "/v1/playlists/THEIRS":
			fmt.Fprint(w, `{"name": "Cyberpunk Lofi", "owner": {"display_name": "Elle"}}`)
		case "/v1/playlists/THEIRS/items":
			w.WriteHeader(403)
			fmt.Fprint(w, `{"error": {"status": 403, "message": "Forbidden"}}`)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	pg, err := p.browse(ctx, sdk.BrowseRequest{Path: "playlists"})
	if err != nil {
		t.Fatal(err)
	}
	notes := map[string]string{}
	for _, it := range pg.Sections[0].Items {
		notes[it.Title] = it.Note
	}
	if strings.Contains(notes["Candles & Compiles"], "someone else's") || strings.Contains(notes["Road Trip"], "someone else's") {
		t.Errorf("yours and collaborative ones play: %v", notes)
	}
	if !strings.Contains(notes["Cyberpunk Lofi"], "Spotify won't share its songs") {
		t.Errorf("someone else's is marked: %v", notes)
	}
	_, err = p.browse(ctx, sdk.BrowseRequest{Path: "playlist/THEIRS"})
	if !errors.Is(err, errNotYours) {
		t.Errorf("opening it explains, not just 'Forbidden': %v", err)
	}
}
