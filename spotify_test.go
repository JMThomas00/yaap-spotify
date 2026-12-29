package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JMThomas00/yaap/sdk"
)

// fakeSpotify is enough of Spotify: accounts (token), the API (me, search, liked, devices, play, pause, player).
type fakeSpotify struct {
	mu       sync.Mutex
	calls    []string
	progress int // ms into the song "playing"
	playing  string
	paused   bool
}

func (f *fakeSpotify) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		if r.URL.Path == "/api/token" {
			r.ParseForm()
			if r.Form.Get("code_verifier") == "" && r.Form.Get("grant_type") == "authorization_code" {
				w.WriteHeader(400)
				return
			}
			fmt.Fprintf(w, `{"access_token": "AT", "refresh_token": "RT", "expires_in": 3600, "scope": %q}`, scopes)
			return
		}
		if r.Header.Get("Authorization") != "Bearer AT" {
			w.WriteHeader(401)
			return
		}
		tr := `{"id": "1", "uri": "spotify:track:1", "name": "Teardrop", "duration_ms": 330000, "explicit": false,
			"artists": [{"name": "Massive Attack"}], "album": {"name": "Mezzanine", "release_date": "1998-04-20", "images": [{"url": "https://i/1.jpg"}]}}`
		switch r.URL.Path {
		case "/v1/me":
			fmt.Fprint(w, `{"display_name": "Jordan", "id": "j", "product": "premium"}`)
		case "/v1/search":
			fmt.Fprintf(w, `{"tracks": {"items": [%s]}}`, tr)
		case "/v1/me/tracks":
			fmt.Fprintf(w, `{"items": [{"track": %s}, {"track": {"id": "2", "uri": "spotify:track:2", "name": "Roads", "duration_ms": 304000, "artists": [{"name": "Portishead"}], "album": {"name": "Dummy"}}}], "next": ""}`, tr)
		case "/v1/me/playlists":
			var b map[string]any
			json.NewDecoder(r.Body).Decode(&b)
			fmt.Fprintf(w, `{"id": "P1", "name": %q}`, b["name"])
		case "/v1/playlists/P1/items":
			var b struct {
				URIs []string `json:"uris"`
			}
			json.NewDecoder(r.Body).Decode(&b)
			f.calls = append(f.calls, "items "+strings.Join(b.URIs, ","))
			w.WriteHeader(201)
			fmt.Fprint(w, `{"snapshot_id": "s"}`)
		case "/v1/me/player/devices":
			fmt.Fprint(w, `{"devices": [{"id": "phone", "name": "Pixel", "type": "Smartphone"}, {"id": "pc", "name": "Sequoia", "type": "Computer"}]}`)
		case "/v1/me/player/play":
			var b struct {
				URIs []string `json:"uris"`
			}
			json.NewDecoder(r.Body).Decode(&b)
			if r.URL.Query().Get("device_id") != "pc" || len(b.URIs) != 1 {
				t.Errorf("play should name the computer and one track: %s %v", r.URL.RawQuery, b.URIs)
			}
			f.playing, f.progress, f.paused = b.URIs[0], 0, false
			w.WriteHeader(204)
		case "/v1/me/player/shuffle":
			w.WriteHeader(204)
		case "/v1/me/player/pause":
			f.paused = true
			w.WriteHeader(204)
		case "/v1/me/player":
			f.progress += 110000 // each look: further along
			fmt.Fprintf(w, `{"is_playing": %v, "progress_ms": %d, "item": %s}`, !f.paused, min(f.progress, 329000), tr)
		default:
			http.NotFound(w, r)
		}
	})
}

func freePort(t *testing.T) int {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestSignInSearchAndPlay(t *testing.T) {
	f := &fakeSpotify{}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	accountsURL, apiURL = srv.URL, srv.URL+"/v1"
	PollEvery = 10 * time.Millisecond
	dir := t.TempDir()
	p := &plugin{settings: map[string]string{}}
	p.c = newClient(dir)
	redirect := fmt.Sprintf("http://127.0.0.1:%d/spotify/callback", freePort(t))
	p.apply(map[string]string{"client_id": "CID", "redirect": redirect})
	ctx := context.Background()

	if a, _ := p.auth(ctx, "status"); a.SignedIn {
		t.Fatal("not signed in yet")
	}
	a, err := p.auth(ctx, "begin")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(a.URL)
	q := u.Query()
	if q.Get("client_id") != "CID" || q.Get("code_challenge_method") != "S256" || q.Get("redirect_uri") != redirect {
		t.Fatalf("the sign-in address: %s", a.URL)
	}
	// the browser comes back with a code
	res, err := http.Get(redirect + "?code=abc&state=" + url.QueryEscape(q.Get("state")))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if a, _ := p.auth(ctx, "status"); !a.SignedIn || a.Who != "Jordan" {
		t.Fatalf("signed in: %+v", a)
	}
	if st, _ := os.Stat(filepath.Join(dir, "token.json")); st == nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the token is kept private: %v", st)
	}

	items, err := p.search(ctx, sdk.SearchRequest{Query: "teardrop", Limit: 5, Source: "search"})
	if err != nil || len(items) != 1 || items[0].ID != "spotify:track:1" || items[0].Artist != "Massive Attack" ||
		items[0].Year != "1998" || items[0].Duration != 330 || items[0].Art == "" {
		t.Fatalf("search: %+v %v", items, err)
	}
	liked, _ := p.search(ctx, sdk.SearchRequest{Query: "portishead", Limit: 5, Source: "liked"})
	if len(liked) != 1 || liked[0].Title != "Roads" {
		t.Fatalf("liked songs, narrowed by the words: %+v", liked)
	}

	pl, err := p.makePlaylist(ctx, sdk.PlaylistRequest{Action: "create", Name: "Late Night", IDs: []string{"spotify:track:1", "/music/local.flac", "spotify:episode:9"}})
	if err != nil || pl.Added != 2 || pl.Playlist.ID != "spotify:playlist:P1" || pl.Playlist.Title != "Late Night" {
		t.Fatalf("a playlist from the queue (Spotify's songs and episodes only): %+v %v", pl, err)
	}
	f.mu.Lock()
	if !strings.Contains(strings.Join(f.calls, "\n"), "items spotify:track:1,spotify:episode:9") {
		t.Errorf("the songs go onto it: %v", f.calls)
	}
	f.mu.Unlock()
	if _, err := p.player(ctx, sdk.PlayerRequest{Action: "play", ID: "spotify:track:1"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		p.mu.Lock()
		done := p.playing == ""
		p.mu.Unlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.paused {
		t.Error("at the song's end Spotify is paused (so it doesn't play on into its own picks)")
	}
	if p.playing != "" {
		t.Error("the song should be over")
	}
	if !strings.Contains(strings.Join(f.calls, "\n"), "PUT /v1/me/player/play?device_id=pc") {
		t.Errorf("it plays on the computer: %v", f.calls)
	}
}

func TestNotSignedIn(t *testing.T) {
	p := &plugin{settings: map[string]string{}}
	p.c = newClient(t.TempDir())
	p.apply(map[string]string{})
	if _, err := p.auth(context.Background(), "begin"); err == nil || !strings.Contains(err.Error(), "Client ID") {
		t.Errorf("without a Client ID, sign-in says what's missing: %v", err)
	}
	if _, err := p.search(context.Background(), sdk.SearchRequest{Query: "x"}); err == nil || !strings.Contains(err.Error(), "Sign in") {
		t.Errorf("searching before signing in says how: %v", err)
	}
}

func TestMissingScopes(t *testing.T) {
	if m := missingScopes(scopes); m != "" {
		t.Errorf("every scope: %q", m)
	}
	old := "playlist-read-private streaming playlist-read-collaborative user-modify-playback-state user-library-read user-read-playback-state user-read-currently-playing user-read-private"
	if m := missingScopes(old); m != "your followed artists, recently played, making playlists, liking and saving, following artists" {
		t.Errorf("an older sign-in: %q", m)
	}
}

func TestQualifier(t *testing.T) {
	for in, want := range map[string][2]string{"/artist radiohead": {"artist", "radiohead"}, "album: ok computer": {"album", "ok computer"},
		"/song creep": {"song", "creep"}, "re: stacks": {"", "re: stacks"}, "/nope x": {"", "/nope x"}, "massive attack": {"", "massive attack"}} {
		if k, r := qualifier(in); k != want[0] || r != want[1] {
			t.Errorf("qualifier(%q) = %q, %q", in, k, r)
		}
	}
}

// librespot 0.8.0 refuses bare-uri plays: a song is played from its album, and cut at its length (the album plays on).
func TestPlayFromTheAlbumAndCutAtTheEnd(t *testing.T) {
	var tr track
	if err := json.Unmarshal([]byte(`{"uri": "spotify:track:1", "name": "Teardrop", "album": {"uri": "spotify:album:M", "name": "Mezzanine"}}`), &tr); err != nil {
		t.Fatal(err)
	}
	tr.item()
	p := &plugin{settings: map[string]string{}}
	p.c = newClient(t.TempDir())
	s := newSpot(p, t.TempDir())
	if c := s.contextOf(context.Background(), "spotify:track:1"); c != "spotify:album:M" {
		t.Fatalf("the album it was listed on: %q", c)
	}
	b, _ := json.Marshal(playBody("spotify:track:1", "spotify:album:M"))
	if string(b) != `{"context_uri":"spotify:album:M","offset":{"uri":"spotify:track:1"}}` {
		t.Errorf("play the album from the song: %s", b)
	}
	if b, _ := json.Marshal(playBody("spotify:track:9", "")); string(b) != `{"uris":["spotify:track:9"]}` {
		t.Errorf("no album known: the song alone: %s", b)
	}
	sg := &song{uri: "spotify:track:1", wake: make(chan struct{}, 1)}
	s.cur = sg
	s.event(map[string]string{"PLAYER_EVENT": "playing", "URI": "spotify:track:1", "DURATION_MS": "10"})
	want := int64(10 * bytesPerMs)
	r, w := net.Pipe()
	go s.pump(r)
	chunk := make([]byte, 700)
	for i := 0; i < 4; i++ { // 2800 bytes: the song is 1764, then the album's next one
		w.Write(chunk)
	}
	w.Close()
	time.Sleep(50 * time.Millisecond)
	sg.mu.Lock()
	defer sg.mu.Unlock()
	got := int64(0)
	for _, c := range sg.chunks {
		got += int64(len(c))
	}
	if got != want || !sg.ended {
		t.Errorf("cut at its length: %d bytes of %d, ended %v", got, want, sg.ended)
	}
}

func TestSearchingAnArtistsNameOrItsStart(t *testing.T) {
	for _, c := range []struct {
		name, q string
		want    bool
	}{{"Boards of Canada", "Boards  of  Canada", true}, {"Boards of Canada", "boards", true},
		{"The xx", "xx", true}, {"Tool", "tool", true}, {"Toolroom", "too", false}, {"Bonobo", "Kiara", false}} {
		if got := namedBy(c.name, c.q); got != c.want {
			t.Errorf("namedBy(%q, %q) = %v", c.name, c.q, got)
		}
	}
}
