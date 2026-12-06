package main

// Pages to browse (YAAP's library browser): home, your library (liked songs, albums, artists, podcasts, new
// episodes, recently played), playlists, and inside them: a playlist, an album, an artist (every album and single,
// and their popular songs), a podcast's episodes, and search.
//
// What Spotify gives apps like this one (checked 2026-11): search 10 at a time per kind; artist albums 10 at a time;
// liked songs, saved albums, saved shows and playlists 50 at a time; playlists through /items. Not given to new
// apps: an artist's top tracks (search stands in), related artists, recommendations, new releases, Spotify's own
// playlists. "New episodes" isn't an API: it's built from the latest episodes of every show you follow.

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/JMThomas00/yaap/sdk"
)

const pageSize = 50

type image struct {
	URL string `json:"url"`
}

func art(imgs []image) string {
	if len(imgs) > 0 {
		return imgs[0].URL
	}
	return ""
}

type album struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Type    string  `json:"album_type"`
	Release string  `json:"release_date"`
	Total   int     `json:"total_tracks"`
	Images  []image `json:"images"`
	Artists []struct {
		Name string `json:"name"`
	} `json:"artists"`
}

func (a album) item() sdk.Item {
	var names []string
	for _, x := range a.Artists {
		names = append(names, x.Name)
	}
	it := sdk.Item{ID: "spotify:album:" + a.ID, Kind: "album", Title: a.Name, Artist: strings.Join(names, ", "),
		Art: art(a.Images), Open: "album/" + a.ID}
	if len(a.Release) >= 4 {
		it.Year = a.Release[:4]
	}
	if a.Type != "" && a.Type != "album" {
		it.Note = a.Type
	} else if a.Total > 0 {
		it.Note = fmt.Sprintf("%d songs", a.Total)
	}
	return it
}

type show struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Publisher string  `json:"publisher"`
	Images    []image `json:"images"`
	Total     int     `json:"total_episodes"`
}

type episode struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Release  string  `json:"release_date"`
	Duration int     `json:"duration_ms"`
	Images   []image `json:"images"`
	Resume   struct {
		Done bool `json:"fully_played"`
	} `json:"resume_point"`
	Show *show `json:"show"`
}

func (e episode) item(showName string) sdk.Item {
	if e.Show != nil && e.Show.ID != "" {
		remember("spotify:episode:"+e.ID, "spotify:show:"+e.Show.ID)
	}
	it := sdk.Item{ID: "spotify:episode:" + e.ID, Kind: "episode", Title: e.Name, Artist: showName,
		Duration: float64(e.Duration) / 1000, Art: art(e.Images)}
	if e.Release != "" {
		it.Note = e.Release
		if t, err := time.Parse("2006-01-02", e.Release); err == nil {
			it.Note = t.Format("Jan 2")
			if time.Since(t) < 72*time.Hour {
				it.Note += " · new"
			}
		}
	}
	if e.Resume.Done {
		it.Note += " · played"
	}
	return it
}

// browse is one page.
func (p *plugin) browse(ctx context.Context, r sdk.BrowseRequest) (sdk.Page, error) {
	off := r.Page * pageSize
	kind, id, _ := strings.Cut(r.Path, "/")
	switch kind {
	case "", "home":
		return p.home(ctx)
	case "library": // the sidebar: your library, then your playlists
		lib := sdk.Section{ID: "library", Title: "Library", Items: []sdk.Item{
			{Kind: "folder", Title: "Home", Open: "home"}, {Kind: "folder", Title: "Liked songs", Open: "liked"},
			{Kind: "folder", Title: "Albums", Open: "albums"}, {Kind: "folder", Title: "Artists", Open: "artists"},
			{Kind: "folder", Title: "Podcasts", Open: "shows"}, {Kind: "folder", Title: "New episodes", Open: "episodes"},
			{Kind: "folder", Title: "Recently played", Open: "recent"}}}
		page := sdk.Page{Title: "Spotify", Sections: []sdk.Section{lib}}
		if pl, err := p.browse(ctx, sdk.BrowseRequest{Path: "playlists"}); err == nil && len(pl.Sections) > 0 {
			page.Sections = append(page.Sections, pl.Sections[0])
		}
		return page, nil
	case "search":
		return p.searchPage(ctx, r.Query, r.Page)
	case "liked":
		var res struct {
			Items []struct {
				Track track `json:"track"`
			} `json:"items"`
			Total int    `json:"total"`
			Next  string `json:"next"`
		}
		if err := p.c.api(ctx, "GET", fmt.Sprintf("/me/tracks?limit=%d&offset=%d", pageSize, off), nil, &res); err != nil {
			return sdk.Page{}, err
		}
		sec := sdk.Section{ID: "songs", Title: "Liked songs", Total: res.Total, More: res.Next != ""}
		for _, x := range res.Items {
			sec.Items = append(sec.Items, x.Track.item())
		}
		return sdk.Page{Title: "Liked songs", Subtitle: fmt.Sprintf("%d songs", res.Total), Sections: []sdk.Section{sec}}, nil
	case "albums":
		var res struct {
			Items []struct {
				Album album `json:"album"`
			} `json:"items"`
			Total int    `json:"total"`
			Next  string `json:"next"`
		}
		if err := p.c.api(ctx, "GET", fmt.Sprintf("/me/albums?limit=%d&offset=%d", pageSize, off), nil, &res); err != nil {
			return sdk.Page{}, err
		}
		sec := sdk.Section{ID: "albums", Title: "Albums", Total: res.Total, More: res.Next != ""}
		for _, x := range res.Items {
			sec.Items = append(sec.Items, x.Album.item())
		}
		return sdk.Page{Title: "Your albums", Subtitle: fmt.Sprintf("%d saved", res.Total), Sections: []sdk.Section{sec}}, nil
	case "artists":
		var res struct {
			Artists struct {
				Items []struct {
					ID     string  `json:"id"`
					Name   string  `json:"name"`
					Images []image `json:"images"`
				} `json:"items"`
				Total int `json:"total"`
			} `json:"artists"`
		}
		if err := p.c.api(ctx, "GET", "/me/following?type=artist&limit=50", nil, &res); err != nil {
			return sdk.Page{}, signInAgain(err)
		}
		sec := sdk.Section{ID: "artists", Title: "Artists you follow", Total: res.Artists.Total}
		for _, a := range res.Artists.Items {
			sec.Items = append(sec.Items, sdk.Item{ID: "spotify:artist:" + a.ID, Kind: "artist", Title: a.Name, Art: art(a.Images), Open: "artist/" + a.ID})
		}
		sort.Slice(sec.Items, func(i, j int) bool { return strings.ToLower(sec.Items[i].Title) < strings.ToLower(sec.Items[j].Title) })
		return sdk.Page{Title: "Artists", Subtitle: fmt.Sprintf("%d followed", res.Artists.Total), Sections: []sdk.Section{sec}}, nil
	case "shows":
		shows, total, more, err := p.savedShows(ctx, off)
		if err != nil {
			return sdk.Page{}, err
		}
		sec := sdk.Section{ID: "shows", Title: "Podcasts", Total: total, More: more}
		for _, s := range shows {
			sec.Items = append(sec.Items, sdk.Item{ID: "spotify:show:" + s.ID, Kind: "show", Title: s.Name, Artist: s.Publisher,
				Art: art(s.Images), Open: "show/" + s.ID, Note: fmt.Sprintf("%d episodes", s.Total)})
		}
		return sdk.Page{Title: "Podcasts", Subtitle: fmt.Sprintf("%d followed", total), Sections: []sdk.Section{sec}}, nil
	case "episodes":
		items, err := p.newEpisodes(ctx)
		if err != nil {
			return sdk.Page{}, err
		}
		return sdk.Page{Title: "New episodes", Subtitle: "the latest from the podcasts you follow",
			Sections: []sdk.Section{{ID: "episodes", Title: "New episodes", Items: items}}}, nil
	case "recent":
		var res struct {
			Items []struct {
				Track    track  `json:"track"`
				PlayedAt string `json:"played_at"`
			} `json:"items"`
		}
		if err := p.c.api(ctx, "GET", "/me/player/recently-played?limit=50", nil, &res); err != nil {
			return sdk.Page{}, signInAgain(err)
		}
		sec := sdk.Section{ID: "recent", Title: "Recently played"}
		seen := map[string]bool{}
		for _, x := range res.Items {
			if !seen[x.Track.URI] {
				seen[x.Track.URI] = true
				sec.Items = append(sec.Items, x.Track.item())
			}
		}
		return sdk.Page{Title: "Recently played", Sections: []sdk.Section{sec}}, nil
	case "playlists":
		var res struct {
			Items []struct {
				ID     string  `json:"id"`
				Name   string  `json:"name"`
				Images []image `json:"images"`
				Owner  struct {
					ID   string `json:"id"`
					Name string `json:"display_name"`
				} `json:"owner"`
				Collaborative bool `json:"collaborative"`
				Items         struct {
					Total int `json:"total"`
				} `json:"items"`
				Tracks struct {
					Total int `json:"total"`
				} `json:"tracks"`
			} `json:"items"`
			Total int    `json:"total"`
			Next  string `json:"next"`
		}
		if err := p.c.api(ctx, "GET", fmt.Sprintf("/me/playlists?limit=%d&offset=%d", pageSize, off), nil, &res); err != nil {
			return sdk.Page{}, err
		}
		sec := sdk.Section{ID: "playlists", Title: "Playlists", Total: res.Total, More: res.Next != ""}
		me := p.myID(ctx)
		for _, x := range res.Items {
			n := max(x.Items.Total, x.Tracks.Total)
			note := fmt.Sprintf("%d songs", n)
			if me != "" && x.Owner.ID != me && !x.Collaborative {
				note += " · someone else's: Spotify won't share its songs"
			}
			sec.Items = append(sec.Items, sdk.Item{ID: "spotify:playlist:" + x.ID, Kind: "playlist", Title: x.Name,
				Artist: x.Owner.Name, Art: art(x.Images), Open: "playlist/" + x.ID, Note: note})
		}
		return sdk.Page{Title: "Playlists", Subtitle: fmt.Sprintf("%d", res.Total), Sections: []sdk.Section{sec}}, nil
	case "playlist":
		return p.playlist(ctx, id, off)
	case "album":
		return p.album(ctx, id, off)
	case "artist":
		return p.artist(ctx, id, r.Page)
	case "show":
		return p.showPage(ctx, id, off)
	}
	return sdk.Page{}, fmt.Errorf("no page %q", r.Path)
}

// signInAgain turns "Insufficient client scope" into what to do.
func signInAgain(err error) error {
	if strings.Contains(err.Error(), "scope") {
		return fmt.Errorf("this needs one more permission: Settings → Plugins → Spotify → Sign in again")
	}
	return err
}

// home: what's new first (episodes), then your playlists and albums (shortened), each opening the full page.
func (p *plugin) home(ctx context.Context) (sdk.Page, error) {
	page := sdk.Page{Title: "Spotify", Subtitle: "your library"}
	var wg sync.WaitGroup
	parts := make([]sdk.Section, 4)
	get := func(i int, path, title string, n int) {
		defer wg.Done()
		pg, err := p.browse(ctx, sdk.BrowseRequest{Path: path})
		if err != nil || len(pg.Sections) == 0 {
			return
		}
		s := pg.Sections[0]
		s.Title, s.ID = title, path
		if len(s.Items) > n {
			s.Items, s.More = s.Items[:n], true
		}
		parts[i] = s
	}
	wg.Add(4)
	go get(0, "episodes", "New episodes", 8)
	go get(1, "playlists", "Your playlists", 12)
	go get(2, "albums", "Your albums", 12)
	go get(3, "recent", "Recently played", 12)
	wg.Wait()
	for _, s := range parts {
		if len(s.Items) > 0 {
			page.Sections = append(page.Sections, s)
		}
	}
	return page, nil
}

// searchPage: songs, artists, albums, playlists and podcasts (10 of each per page: Spotify's limit).
func (p *plugin) searchPage(ctx context.Context, q string, pg int) (sdk.Page, error) {
	if strings.TrimSpace(q) == "" {
		return sdk.Page{Title: "Search", Sections: []sdk.Section{}}, nil
	}
	kind, q := qualifier(q)
	types := map[string]string{"": "track,artist,album,playlist,show", "song": "track", "artist": "artist", "album": "album",
		"playlist": "playlist", "podcast": "show"}[kind]
	if q == "" {
		return sdk.Page{Title: "Search", Sections: []sdk.Section{}}, nil
	}
	v := url.Values{"q": {q}, "type": {types}, "limit": {"10"}, "offset": {fmt.Sprint(pg * 10)}}
	var res struct {
		Tracks struct {
			Items []track `json:"items"`
			Total int     `json:"total"`
		} `json:"tracks"`
		Artists struct {
			Items []*struct {
				ID     string  `json:"id"`
				Name   string  `json:"name"`
				Images []image `json:"images"`
			} `json:"items"`
			Total int `json:"total"`
		} `json:"artists"`
		Albums struct {
			Items []*album `json:"items"`
			Total int      `json:"total"`
		} `json:"albums"`
		Playlists struct {
			Items []*struct {
				ID     string  `json:"id"`
				Name   string  `json:"name"`
				Images []image `json:"images"`
				Owner  struct {
					Name string `json:"display_name"`
				} `json:"owner"`
			} `json:"items"`
			Total int `json:"total"`
		} `json:"playlists"`
		Shows struct {
			Items []*show `json:"items"`
			Total int     `json:"total"`
		} `json:"shows"`
	}
	if err := p.c.api(ctx, "GET", "/search?"+v.Encode(), nil, &res); err != nil {
		return sdk.Page{}, err
	}
	songs := sdk.Section{ID: "songs", Title: "Songs", Total: res.Tracks.Total, More: res.Tracks.Total > (pg+1)*10}
	for _, t := range res.Tracks.Items {
		songs.Items = append(songs.Items, t.item())
	}
	artists := sdk.Section{ID: "artists", Title: "Artists", Total: res.Artists.Total, More: res.Artists.Total > (pg+1)*10}
	for _, a := range res.Artists.Items {
		if a != nil {
			artists.Items = append(artists.Items, sdk.Item{ID: "spotify:artist:" + a.ID, Kind: "artist", Title: a.Name, Art: art(a.Images), Open: "artist/" + a.ID})
		}
	}
	albums := sdk.Section{ID: "albums", Title: "Albums", Total: res.Albums.Total, More: res.Albums.Total > (pg+1)*10}
	for _, a := range res.Albums.Items {
		if a != nil {
			albums.Items = append(albums.Items, a.item())
		}
	}
	lists := sdk.Section{ID: "playlists", Title: "Playlists", Total: res.Playlists.Total, More: res.Playlists.Total > (pg+1)*10}
	for _, x := range res.Playlists.Items {
		if x != nil {
			lists.Items = append(lists.Items, sdk.Item{ID: "spotify:playlist:" + x.ID, Kind: "playlist", Title: x.Name, Artist: x.Owner.Name, Art: art(x.Images), Open: "playlist/" + x.ID})
		}
	}
	shows := sdk.Section{ID: "shows", Title: "Podcasts", Total: res.Shows.Total, More: res.Shows.Total > (pg+1)*10}
	for _, s := range res.Shows.Items {
		if s != nil {
			shows.Items = append(shows.Items, sdk.Item{ID: "spotify:show:" + s.ID, Kind: "show", Title: s.Name, Artist: s.Publisher, Art: art(s.Images), Open: "show/" + s.ID})
		}
	}
	secs := []sdk.Section{songs, artists, albums, lists, shows}
	if kind == "" && len(artists.Items) > 0 && namedBy(artists.Items[0].Title, q) { // you searched for an artist
		secs = []sdk.Section{artists, albums, songs, lists, shows}
	} else if kind == "" && len(albums.Items) > 0 && fold(albums.Items[0].Title) == fold(q) {
		secs = []sdk.Section{albums, songs, artists, lists, shows}
	}
	var out []sdk.Section
	for _, sec := range secs {
		if kind == "" || len(sec.Items) > 0 {
			out = append(out, sec)
		}
	}
	return sdk.Page{Title: "Search", Subtitle: q, Sections: out}, nil
}

// qualifier: "/artist radiohead" -> ("artist", "radiohead"): a search for only that kind (and pages further into
// it: Spotify gives 10 of each kind a page in development mode). Also "artist: radiohead".
func qualifier(q string) (kind, rest string) {
	q = strings.TrimSpace(q)
	word, rest, _ := strings.Cut(strings.TrimPrefix(q, "/"), " ")
	word = strings.TrimSuffix(strings.ToLower(word), ":")
	if !strings.HasPrefix(q, "/") && !strings.HasSuffix(strings.SplitN(q, " ", 2)[0], ":") {
		return "", q
	}
	k := map[string]string{"artist": "artist", "artists": "artist", "album": "album", "albums": "album", "song": "song",
		"songs": "song", "track": "song", "tracks": "song", "playlist": "playlist", "playlists": "playlist",
		"podcast": "podcast", "podcasts": "podcast", "show": "podcast", "episode": "podcast"}[word]
	if k == "" {
		return "", q
	}
	return k, strings.TrimSpace(rest)
}

// fold is a name for comparing: lower case, no "the ", no punctuation.
// namedBy: q is the name, or the start of it ("boards" for Boards of Canada; at least four letters, so "the"
// or "a" doesn't count).
func namedBy(name, q string) bool {
	n, f := fold(name), fold(q)
	return f != "" && (n == f || (len(f) >= 4 && strings.HasPrefix(n, f)))
}

func fold(s string) string {
	s = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "the ")
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (p *plugin) playlist(ctx context.Context, id string, off int) (sdk.Page, error) {
	var meta struct {
		Name        string  `json:"name"`
		Description string  `json:"description"`
		Images      []image `json:"images"`
		Owner       struct {
			Name string `json:"display_name"`
		} `json:"owner"`
	}
	if err := p.c.api(ctx, "GET", "/playlists/"+id+"?fields=name,description,images,owner(display_name)", nil, &meta); err != nil {
		return sdk.Page{}, err
	}
	var res struct {
		Items []struct {
			Track *track `json:"track"`
			Item  *track `json:"item"`
		} `json:"items"`
		Total int    `json:"total"`
		Next  string `json:"next"`
	}
	if err := p.c.api(ctx, "GET", fmt.Sprintf("/playlists/%s/items?limit=%d&offset=%d", id, pageSize, off), nil, &res); err != nil {
		if strings.Contains(err.Error(), "Forbidden") {
			return sdk.Page{}, errNotYours
		}
		return sdk.Page{}, err
	}
	sec := sdk.Section{ID: "songs", Title: "Songs", Total: res.Total, More: res.Next != ""}
	for _, x := range res.Items {
		t := x.Item
		if t == nil {
			t = x.Track
		}
		if t != nil && t.URI != "" {
			sec.Items = append(sec.Items, t.item())
		}
	}
	return sdk.Page{Title: meta.Name, Subtitle: fmt.Sprintf("%s · %d songs", meta.Owner.Name, res.Total), Art: art(meta.Images),
		Sections: []sdk.Section{sec}}, nil
}

func (p *plugin) album(ctx context.Context, id string, off int) (sdk.Page, error) {
	var a struct {
		album
		Tracks struct {
			Items []track `json:"items"`
			Total int     `json:"total"`
			Next  string  `json:"next"`
		} `json:"tracks"`
	}
	if err := p.c.api(ctx, "GET", "/albums/"+id, nil, &a); err != nil {
		return sdk.Page{}, err
	}
	head := a.album.item()
	sec := sdk.Section{ID: "songs", Title: "Songs", Total: a.Tracks.Total}
	tracks := a.Tracks.Items
	for next := off; next+len(tracks) < a.Tracks.Total && len(tracks) < 500; { // long albums: the rest, 50 at a time
		var more struct {
			Items []track `json:"items"`
		}
		if err := p.c.api(ctx, "GET", fmt.Sprintf("/albums/%s/tracks?limit=50&offset=%d", id, len(tracks)), nil, &more); err != nil || len(more.Items) == 0 {
			break
		}
		tracks = append(tracks, more.Items...)
	}
	for _, t := range tracks {
		t.Album.URI, t.Album.Name, t.Album.Images, t.Album.Release = "spotify:album:"+id, a.Name, a.Images, a.Release
		sec.Items = append(sec.Items, t.item())
	}
	return sdk.Page{Title: a.Name, Subtitle: strings.TrimSpace(head.Artist + " · " + head.Year + " · " + fmt.Sprintf("%d songs", a.Tracks.Total)),
		Art: head.Art, Sections: []sdk.Section{sec}}, nil
}

// artist: their popular songs (search stands in for top tracks, which Spotify keeps from new apps) and every
// album, single and compilation, newest first (fetched 10 at a time: Spotify's limit).
func (p *plugin) artist(ctx context.Context, id string, pg int) (sdk.Page, error) {
	// Albums 10 at a time (development mode's page), newest first as Spotify lists them; more as you scroll (the
	// section's More). Listing every album at once was up to 30 calls a view, and Spotify shut the door for hours.
	var res struct {
		Items []album `json:"items"`
		Total int     `json:"total"`
	}
	if err := p.c.api(ctx, "GET", fmt.Sprintf("/artists/%s/albums?include_groups=album,single,compilation&limit=10&offset=%d", id, pg*10), nil, &res); err != nil {
		return sdk.Page{}, err
	}
	disc := sdk.Section{ID: "albums", Title: "Albums & singles", Total: res.Total, More: (pg+1)*10 < res.Total}
	for _, al := range res.Items {
		disc.Items = append(disc.Items, al.item())
	}
	if pg > 0 { // more albums: the same section, further on
		return sdk.Page{Sections: []sdk.Section{disc, {ID: "songs", Title: "Popular"}}}, nil
	}
	var a struct {
		Name   string  `json:"name"`
		Images []image `json:"images"`
	}
	if err := p.c.api(ctx, "GET", "/artists/"+id, nil, &a); err != nil {
		return sdk.Page{}, err
	}
	pop := sdk.Section{ID: "songs", Title: "Popular"}
	v := url.Values{"q": {`artist:"` + a.Name + `"`}, "type": {"track"}, "limit": {"10"}}
	var top struct {
		Tracks struct {
			Items []track `json:"items"`
		} `json:"tracks"`
	}
	if p.c.api(ctx, "GET", "/search?"+v.Encode(), nil, &top) == nil {
		for _, t := range top.Tracks.Items {
			for _, x := range t.Artists {
				if strings.EqualFold(x.Name, a.Name) {
					pop.Items = append(pop.Items, t.item())
					break
				}
			}
		}
	}
	return sdk.Page{Title: a.Name, Subtitle: plural(res.Total, "album & single", "albums & singles"), Art: art(a.Images),
		Sections: []sdk.Section{disc, pop}}, nil // albums first (artist > albums > songs), Popular one Tab away
}

func (p *plugin) showPage(ctx context.Context, id string, off int) (sdk.Page, error) {
	var s show
	if err := p.c.api(ctx, "GET", "/shows/"+id, nil, &s); err != nil {
		return sdk.Page{}, err
	}
	var res struct {
		Items []*episode `json:"items"`
		Total int        `json:"total"`
		Next  string     `json:"next"`
	}
	if err := p.c.api(ctx, "GET", fmt.Sprintf("/shows/%s/episodes?limit=%d&offset=%d", id, pageSize, off), nil, &res); err != nil {
		return sdk.Page{}, err
	}
	sec := sdk.Section{ID: "episodes", Title: "Episodes", Total: res.Total, More: res.Next != ""}
	for _, e := range res.Items {
		if e != nil {
			remember("spotify:episode:"+e.ID, "spotify:show:"+id)
			sec.Items = append(sec.Items, e.item(s.Name))
		}
	}
	return sdk.Page{Title: s.Name, Subtitle: s.Publisher, Art: art(s.Images), Sections: []sdk.Section{sec}}, nil
}

func (p *plugin) savedShows(ctx context.Context, off int) ([]show, int, bool, error) {
	var res struct {
		Items []struct {
			Show show `json:"show"`
		} `json:"items"`
		Total int    `json:"total"`
		Next  string `json:"next"`
	}
	if err := p.c.api(ctx, "GET", fmt.Sprintf("/me/shows?limit=%d&offset=%d", pageSize, off), nil, &res); err != nil {
		return nil, 0, false, err
	}
	var out []show
	for _, x := range res.Items {
		out = append(out, x.Show)
	}
	return out, res.Total, res.Next != "", nil
}

var episodeCache struct {
	sync.Mutex
	at    time.Time
	items []sdk.Item
}

// newEpisodes: the three latest episodes of every show you follow, newest first (kept for ten minutes).
func (p *plugin) newEpisodes(ctx context.Context) ([]sdk.Item, error) {
	episodeCache.Lock()
	defer episodeCache.Unlock()
	if time.Since(episodeCache.at) < 10*time.Minute && episodeCache.items != nil {
		return episodeCache.items, nil
	}
	var shows []show
	for off := 0; off < 500; off += pageSize {
		s, total, _, err := p.savedShows(ctx, off)
		if err != nil {
			return nil, err
		}
		shows = append(shows, s...)
		if off+pageSize >= total {
			break
		}
	}
	type dated struct {
		it   sdk.Item
		when string
	}
	var mu sync.Mutex
	var all []dated
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for _, s := range shows {
		wg.Add(1)
		go func(s show) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			var res struct {
				Items []*episode `json:"items"`
			}
			if p.c.api(ctx, "GET", "/shows/"+s.ID+"/episodes?limit=3", nil, &res) != nil {
				return
			}
			mu.Lock()
			for _, e := range res.Items {
				if e != nil {
					remember("spotify:episode:"+e.ID, "spotify:show:"+s.ID)
					it := e.item(s.Name)
					if it.Art == "" {
						it.Art = art(s.Images)
					}
					all = append(all, dated{it, e.Release})
				}
			}
			mu.Unlock()
		}(s)
	}
	wg.Wait()
	sort.SliceStable(all, func(i, j int) bool { return all[i].when > all[j].when })
	var out []sdk.Item
	for _, d := range all {
		if len(out) >= 60 {
			break
		}
		out = append(out, d.it)
	}
	episodeCache.at, episodeCache.items = time.Now(), out
	return out, nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// errNotYours: Spotify gives apps like this one the songs of playlists you made or collaborate on, never anyone
// else's (checked 2026-12: every playlist of someone else's answers 403, even ones you follow; its name still comes).
var errNotYours = errors.New("Spotify only shares the songs of playlists you made (or collaborate on), not someone " +
	"else's. To play this one here, copy it in Spotify: open it, select all its songs (Ctrl+A), right-click → " +
	"Add to playlist → New playlist")

// myID is your Spotify user id (asked once; "" when Spotify doesn't answer).
func (p *plugin) myID(ctx context.Context) string {
	p.mu.Lock()
	id := p.me
	p.mu.Unlock()
	if id != "" {
		return id
	}
	var me struct {
		ID string `json:"id"`
	}
	if p.c.api(ctx, "GET", "/me", nil, &me) != nil {
		return ""
	}
	p.mu.Lock()
	p.me = me.ID
	p.mu.Unlock()
	return me.ID
}
