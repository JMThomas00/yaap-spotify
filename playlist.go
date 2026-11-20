package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/JMThomas00/yaap/sdk"
)

// makePlaylist makes a playlist in your Spotify (create) or puts songs onto one of yours (add). Songs and podcast
// episodes both go on; anything else is left off.
func (p *plugin) makePlaylist(ctx context.Context, r sdk.PlaylistRequest) (sdk.PlaylistResult, error) {
	var uris []string
	for _, id := range r.IDs {
		if strings.HasPrefix(id, "spotify:track:") || strings.HasPrefix(id, "spotify:episode:") {
			uris = append(uris, id)
		}
	}
	var pl struct {
		ID     string  `json:"id"`
		Name   string  `json:"name"`
		Images []image `json:"images"`
	}
	switch r.Action {
	case "create":
		name := strings.TrimSpace(r.Name)
		if name == "" {
			return sdk.PlaylistResult{}, errors.New("a playlist needs a name")
		}
		body := map[string]any{"name": name, "public": r.Public, "description": orStr(r.Description, "Made in YAAP Radio")}
		err := p.c.api(ctx, "POST", "/me/playlists", body, &pl)
		if err != nil && strings.Contains(err.Error(), "Not Found") { // older API: the user's own path
			var me struct {
				ID string `json:"id"`
			}
			if e := p.c.api(ctx, "GET", "/me", nil, &me); e == nil {
				err = p.c.api(ctx, "POST", "/users/"+me.ID+"/playlists", body, &pl)
			}
		}
		if err != nil {
			return sdk.PlaylistResult{}, signInAgain(err)
		}
	case "add":
		pl.ID = strings.TrimPrefix(r.Playlist, "spotify:playlist:")
		if pl.ID == "" {
			return sdk.PlaylistResult{}, errors.New("add to which playlist?")
		}
	default:
		return sdk.PlaylistResult{}, fmt.Errorf("playlist: create or add, not %q", r.Action)
	}
	added := 0
	for i := 0; i < len(uris); i += 100 { // Spotify takes 100 at a time
		batch := uris[i:min(i+100, len(uris))]
		err := p.c.api(ctx, "POST", "/playlists/"+pl.ID+"/items", map[string]any{"uris": batch}, nil)
		if err != nil && strings.Contains(err.Error(), "Not Found") {
			err = p.c.api(ctx, "POST", "/playlists/"+pl.ID+"/tracks", map[string]any{"uris": batch}, nil)
		}
		if err != nil {
			return sdk.PlaylistResult{Playlist: plItem(pl.ID, pl.Name, pl.Images), Added: added}, signInAgain(err)
		}
		added += len(batch)
	}
	return sdk.PlaylistResult{Playlist: plItem(pl.ID, pl.Name, pl.Images), Added: added}, nil
}

func plItem(id, name string, im []image) sdk.Item {
	return sdk.Item{ID: "spotify:playlist:" + id, Kind: "playlist", Title: name, Art: art(im), Open: "playlist/" + id}
}
