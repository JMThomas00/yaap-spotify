// yaap-spotify: a YAAP Radio player plugin. Your Spotify (Premium, your own developer app's Client ID) in YAAP's
// library browser (search, liked songs); a Spotify song plays in the Spotify app on this computer (or a Connect
// device you name) while the station waits, and the plugin says the moment it ends (pausing Spotify, so it doesn't
// carry on into songs of its own), so the DJ's next break follows. Nothing is mixed with Spotify's audio.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/JMThomas00/yaap/sdk"
)

type plugin struct {
	c        *client
	sp       *spot  // librespot: Spotify played in YAAP
	mode     string // "yaap" (librespot) or "device" (a phone, a speaker, the Spotify app) when it started
	mu       sync.Mutex
	settings map[string]string
	playing  string             // the track the station handed over, while it plays
	cancel   context.CancelFunc // its watcher
	me       string             // your Spotify user id, once asked
}

func main() {
	if os.Getenv("PLAYER_EVENT") != "" { // run by librespot (--onevent): pass the event on
		eventMain()
		return
	}
	p := &plugin{settings: map[string]string{}}
	sdk.Serve(sdk.Plugin{
		Hello: func(ctx context.Context, h sdk.Hello) (sdk.Welcome, error) {
			p.c = newClient(h.DataDir)
			p.apply(h.Settings)
			p.mode = orStr(h.Settings["plays"], "yaap")
			provides := []string{"search", "player", "auth", "browse", "playlist", "library"}
			if p.mode == "yaap" { // songs are resolved to their sound (librespot) and played by the station itself
				p.sp = newSpot(p, h.DataDir)
				if err := p.sp.serve(); err != nil {
					return sdk.Welcome{}, err
				}
				provides = append(provides, "resolve")
			}
			go p.sayWho()
			return sdk.Welcome{Protocol: sdk.Protocol, Provides: provides,
				Sources: []sdk.Source{{ID: "search", Name: "Spotify"}, {ID: "liked", Name: "Liked songs"}}}, nil
		},
		Settings: func(ctx context.Context, s map[string]string) error {
			p.apply(s)
			if orStr(s["plays"], "yaap") != p.mode { // the other way of playing: start again (the station restarts it)
				go func() { time.Sleep(300 * time.Millisecond); os.Exit(0) }()
				return nil
			}
			go p.sayWho()
			return nil
		},
		Search:   p.search,
		Resolve:  p.resolve,
		Browse:   p.browse,
		Player:   p.player,
		Auth:     p.auth,
		Playlist: p.makePlaylist,
		Library:  p.library,
	})
}

func (p *plugin) apply(s map[string]string) {
	p.mu.Lock()
	p.settings = s
	p.mu.Unlock()
	p.c.configure(s["client_id"], orStr(s["redirect"], "http://127.0.0.1:43827/spotify/callback"))
}

func (p *plugin) get(k string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.settings[k]
}

// sayWho puts "Signed in as …" (or what to do) on the plugin's page.
func (p *plugin) sayWho() {
	a, _ := p.auth(context.Background(), "status")
	if a.SignedIn {
		sdk.Status("Signed in as " + a.Who)
	} else {
		sdk.Status(a.Message)
	}
}

// ---------- sign-in ----------

func (p *plugin) auth(ctx context.Context, action string) (sdk.AuthStatus, error) {
	switch action {
	case "begin":
		if p.sp != nil && p.c.tok != nil && missingScopes(p.c.tok.Scope) == "" && !p.sp.remembered() { // step two: librespot's own
			u, err := p.sp.beginLogin()
			if err != nil {
				return sdk.AuthStatus{}, err
			}
			return sdk.AuthStatus{URL: u, Message: "One more approval, for playing in YAAP (librespot signs in once and remembers it)."}, nil
		}
		u, err := p.c.begin()
		if err != nil {
			return sdk.AuthStatus{}, err
		}
		return sdk.AuthStatus{URL: u, Message: "Approve YAAP Radio in your browser (it opens by itself; or open this address)."}, nil
	case "sign_out":
		p.c.signOut()
		sdk.Status("Signed out")
		return sdk.AuthStatus{Message: "Signed out."}, nil
	}
	if p.c.clientID == "" {
		return sdk.AuthStatus{Message: "Set your developer app's Client ID, then sign in."}, nil
	}
	if p.c.tok == nil {
		msg := "Not signed in: Sign in below."
		if p.c.authErr != "" {
			msg = p.c.authErr
		}
		return sdk.AuthStatus{Message: msg}, nil
	}
	var me struct {
		Name    string `json:"display_name"`
		ID      string `json:"id"`
		Product string `json:"product"`
	}
	if err := p.c.api(ctx, "GET", "/me", nil, &me); err != nil {
		return sdk.AuthStatus{Message: err.Error()}, nil
	}
	who := orStr(me.Name, me.ID)
	if me.Product != "" && me.Product != "premium" {
		who += " (" + me.Product + ": playing needs Premium)"
	}
	if m := missingScopes(p.c.tok.Scope); m != "" { // a newer version asks for more (followed artists, recently played)
		return sdk.AuthStatus{Who: who, Message: "Signed in as " + who + "; Sign in again to allow " + m}, nil
	}
	if p.sp != nil && !p.sp.remembered() { // librespot (playing in YAAP) needs its own approval, once
		return sdk.AuthStatus{Who: who, Message: "Signed in as " + who + "; playing in YAAP needs one more approval: Sign in"}, nil
	}
	return sdk.AuthStatus{SignedIn: true, Who: who}, nil
}

// ---------- search ----------

type track struct {
	ID       string `json:"id"`
	URI      string `json:"uri"`
	Name     string `json:"name"`
	Duration int    `json:"duration_ms"`
	Explicit bool   `json:"explicit"`
	Artists  []struct {
		Name string `json:"name"`
	} `json:"artists"`
	Album struct {
		URI     string  `json:"uri"`
		Name    string  `json:"name"`
		Release string  `json:"release_date"`
		Images  []image `json:"images"`
	} `json:"album"`
}

func (t track) item() sdk.Item {
	remember(t.URI, t.Album.URI)
	var a []string
	for _, x := range t.Artists {
		a = append(a, x.Name)
	}
	it := sdk.Item{ID: t.URI, Kind: "track", Title: t.Name, Artist: strings.Join(a, ", "), Album: t.Album.Name,
		Duration: float64(t.Duration) / 1000}
	if len(t.Album.Release) >= 4 {
		it.Year = t.Album.Release[:4]
	}
	if len(t.Album.Images) > 0 {
		it.Art = t.Album.Images[0].URL
	}
	if t.Explicit {
		it.Note = "explicit"
	}
	return it
}

func (p *plugin) search(ctx context.Context, q sdk.SearchRequest) ([]sdk.Item, error) {
	limit := max(1, min(q.Limit, 50))
	var out []sdk.Item
	if q.Source == "liked" { // your liked songs, newest first; the words narrow them down
		words := strings.Fields(strings.ToLower(q.Query))
		for off := 0; off < 500 && len(out) < limit; off += 50 {
			var page struct {
				Items []struct {
					Track track `json:"track"`
				} `json:"items"`
				Next string `json:"next"`
			}
			if err := p.c.api(ctx, "GET", fmt.Sprintf("/me/tracks?limit=50&offset=%d", off), nil, &page); err != nil {
				return nil, err
			}
			for _, x := range page.Items {
				it := x.Track.item()
				hay := strings.ToLower(it.Title + " " + it.Artist + " " + it.Album)
				ok := true
				for _, w := range words {
					ok = ok && strings.Contains(hay, w)
				}
				if ok && len(out) < limit {
					out = append(out, it)
				}
			}
			if page.Next == "" {
				break
			}
		}
		return out, nil
	}
	var res struct {
		Tracks struct {
			Items []track `json:"items"`
		} `json:"tracks"`
	}
	v := url.Values{"q": {q.Query}, "type": {"track"}, "limit": {fmt.Sprint(min(limit, 10))}}
	if err := p.c.api(ctx, "GET", "/search?"+v.Encode(), nil, &res); err != nil {
		return nil, err
	}
	for _, t := range res.Tracks.Items {
		out = append(out, t.item())
	}
	return out, nil
}

// resolve: a Spotify song as the station's own sound (librespot), at an address opened only when it's on.
func (p *plugin) resolve(ctx context.Context, r sdk.ResolveRequest) (sdk.Playable, error) {
	if p.sp == nil {
		return sdk.Playable{}, errors.New("Spotify plays on a device (this plugin's settings), not in YAAP")
	}
	if r.Keep {
		return sdk.Playable{}, errors.New("Spotify songs can't be downloaded")
	}
	kind, id, ok := strings.Cut(strings.TrimPrefix(r.ID, "spotify:"), ":")
	if !ok || (kind != "track" && kind != "episode") {
		return sdk.Playable{}, errors.New("not a Spotify track or episode")
	}
	it := sdk.Item{ID: r.ID, Kind: kind}
	if k := r.Item; k != nil && k.ID == r.ID && k.Title != "" && k.Duration > 0 { // known already: no lookup
		it = *k
		it.Kind = kind
	} else if kind == "track" {
		var t track
		if err := p.c.api(ctx, "GET", "/tracks/"+id, nil, &t); err != nil {
			return sdk.Playable{}, err
		}
		it = t.item()
	} else {
		var e struct {
			Name     string `json:"name"`
			Duration int    `json:"duration_ms"`
			Show     struct {
				Name string `json:"name"`
			} `json:"show"`
		}
		if err := p.c.api(ctx, "GET", "/episodes/"+id, nil, &e); err != nil {
			return sdk.Playable{}, err
		}
		it = sdk.Item{ID: r.ID, Kind: "episode", Title: e.Name, Artist: e.Show.Name, Duration: float64(e.Duration) / 1000}
	}
	return sdk.Playable{URL: p.sp.base + "/play/" + url.PathEscape(r.ID), Format: RawFormat, Item: it}, nil
}

// ---------- playing ----------

type device struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Active bool   `json:"is_active"`
}

func (p *plugin) devices(ctx context.Context) ([]device, error) {
	var d struct {
		Devices []device `json:"devices"`
	}
	err := p.c.api(ctx, "GET", "/me/player/devices", nil, &d)
	return d.Devices, err
}

// device is where songs play: the one named in the settings, else the Spotify app on this computer (opened if it
// isn't running and the settings allow it).
func (p *plugin) device(ctx context.Context) (device, error) {
	want := strings.ToLower(p.get("device"))
	host, _ := os.Hostname()
	pickOne := func(ds []device) (device, bool) {
		for _, d := range ds {
			if want != "" && strings.ToLower(d.Name) == want {
				return d, true
			}
		}
		if want == "" {
			for _, d := range ds {
				if d.Type == "Computer" && strings.EqualFold(d.Name, host) {
					return d, true
				}
			}
			for _, d := range ds {
				if d.Type == "Computer" {
					return d, true
				}
			}
		}
		return device{}, false
	}
	ds, err := p.devices(ctx)
	if err != nil {
		return device{}, err
	}
	if d, ok := pickOne(ds); ok {
		return d, nil
	}
	if want != "" {
		return device{}, fmt.Errorf("no Spotify device called %q is on (Spotify sees: %s)", p.get("device"), names(ds))
	}
	if p.get("open_app") == "off" {
		return device{}, errors.New("the Spotify app isn't open on this computer")
	}
	if err := openApp(); err != nil {
		return device{}, err
	}
	sdk.Status("Opening the Spotify app…")
	for i := 0; i < 30; i++ { // it shows up as a device a few seconds after it opens
		time.Sleep(time.Second)
		if ds, err = p.devices(ctx); err == nil {
			if d, ok := pickOne(ds); ok {
				return d, nil
			}
		}
	}
	return device{}, errors.New("opened the Spotify app, but it didn't show up as a device: sign in to it?")
}

func names(ds []device) string {
	var n []string
	for _, d := range ds {
		n = append(n, d.Name)
	}
	if len(n) == 0 {
		return "nothing"
	}
	return strings.Join(n, ", ")
}

// openApp starts the Spotify desktop app, on its own (it keeps running after the plugin).
func openApp() error {
	bin, err := exec.LookPath("spotify")
	if err != nil {
		return errors.New("the Spotify app isn't installed on this computer (or name a device in the settings)")
	}
	cmd := exec.Command(bin)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd.Start()
}

type playback struct {
	Playing  bool   `json:"is_playing"`
	Progress int    `json:"progress_ms"`
	Item     track  `json:"item"`
	Device   device `json:"device"`
}

func (p *plugin) now(ctx context.Context) (playback, error) {
	var pb playback
	err := p.c.api(ctx, "GET", "/me/player", nil, &pb)
	return pb, err
}

func (p *plugin) player(ctx context.Context, r sdk.PlayerRequest) (sdk.PlayerStatus, error) {
	switch r.Action {
	case "play":
		if !strings.HasPrefix(r.ID, "spotify:track:") {
			return sdk.PlayerStatus{}, errors.New("not a Spotify track")
		}
		d, err := p.device(ctx)
		if err != nil {
			return sdk.PlayerStatus{}, err
		}
		_ = p.c.api(ctx, "PUT", "/me/player/shuffle?state=false&device_id="+url.QueryEscape(d.ID), nil, nil)
		if err := p.c.api(ctx, "PUT", "/me/player/play?device_id="+url.QueryEscape(d.ID),
			map[string]any{"uris": []string{r.ID}}, nil); err != nil {
			return sdk.PlayerStatus{}, err
		}
		p.watch(r.ID)
		sdk.Status("Playing on " + d.Name)
		return sdk.PlayerStatus{State: "playing"}, nil
	case "stop", "pause":
		p.mu.Lock()
		mine := p.playing
		if r.Action == "stop" && (r.ID == "" || r.ID == mine) && p.cancel != nil {
			p.cancel()
			p.playing = ""
		}
		p.mu.Unlock()
		if pb, err := p.now(ctx); err == nil && pb.Playing && (mine == "" || pb.Item.URI == mine) {
			_ = p.c.api(ctx, "PUT", "/me/player/pause", nil, nil)
		}
		return sdk.PlayerStatus{State: "stopped"}, nil
	case "resume":
		return sdk.PlayerStatus{State: "playing"}, p.c.api(ctx, "PUT", "/me/player/play", nil, nil)
	case "devices":
		ds, err := p.devices(ctx)
		var n []string
		for _, d := range ds {
			n = append(n, d.Name)
		}
		return sdk.PlayerStatus{Devices: n}, err
	}
	pb, err := p.now(ctx)
	if err != nil {
		return sdk.PlayerStatus{}, err
	}
	st := sdk.PlayerStatus{State: "paused", Position: float64(pb.Progress) / 1000, Duration: float64(pb.Item.Duration) / 1000}
	if pb.Playing {
		st.State = "playing"
	}
	if pb.Item.URI != "" {
		it := pb.Item.item()
		st.Item = &it
	}
	return st, nil
}

// PollEvery: how often a handed-over song is checked (closer to the end, more often).
var PollEvery = time.Second

// watch follows the song the station handed over and says when it's over: at its end (Spotify paused there, so it
// doesn't play on into songs of its own), or when something else took its place (you changed it in the app).
func (p *plugin) watch(uri string) {
	p.mu.Lock()
	if p.cancel != nil {
		p.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.playing, p.cancel = uri, cancel
	p.mu.Unlock()
	go func() {
		defer cancel()
		started := false
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(PollEvery):
			}
			pb, err := p.now(ctx)
			if err != nil {
				continue // a hiccup: look again
			}
			switch {
			case pb.Item.URI == uri && pb.Playing:
				started = true
				left := time.Duration(pb.Item.Duration-pb.Progress) * time.Millisecond
				if left < 1500*time.Millisecond { // the last moments: stop it right at the end
					select {
					case <-ctx.Done():
						return
					case <-time.After(max(0, left-250*time.Millisecond)):
					}
					_ = p.c.api(context.Background(), "PUT", "/me/player/pause", nil, nil)
					p.ended(uri)
					return
				}
			case started && pb.Item.URI != uri: // it moved on (or you picked something else in the app)
				_ = p.c.api(context.Background(), "PUT", "/me/player/pause", nil, nil)
				p.ended(uri)
				return
			case started && !pb.Playing && pb.Progress == 0: // it finished and stopped by itself
				p.ended(uri)
				return
			}
		}
	}()
}

func (p *plugin) ended(uri string) {
	p.mu.Lock()
	if p.playing == uri {
		p.playing = ""
	}
	p.mu.Unlock()
	sdk.Ended(uri)
	sdk.Status("Ready")
}

// missingScopes names what the saved sign-in doesn't allow yet ("" when it has every permission).
func missingScopes(have string) string {
	got := map[string]bool{}
	for _, s := range strings.Fields(have) {
		got[s] = true
	}
	names := map[string]string{"user-follow-read": "your followed artists", "user-read-recently-played": "recently played",
		"streaming": "playing", "user-library-read": "your library", "playlist-read-private": "your playlists",
		"playlist-modify-private": "making playlists", "playlist-modify-public": "making playlists",
		"user-library-modify": "liking and saving", "user-follow-modify": "following artists"}
	var out []string
	said := map[string]bool{}
	for _, s := range strings.Fields(scopes) {
		if n := orStr(names[s], s); !got[s] && !said[n] {
			said[n] = true
			out = append(out, n)
		}
	}
	return strings.Join(out, ", ")
}
