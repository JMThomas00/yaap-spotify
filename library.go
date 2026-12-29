package main

// Your library: like a song, save an album, show, episode or playlist, follow an artist. Since February 2026
// Spotify has one endpoint for all of them, keyed by URI (an Item's id here): PUT /me/library saves,
// DELETE /me/library removes, GET /me/library/contains checks, at most 40 URIs a call.

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/JMThomas00/yaap/sdk"
)

const libraryBatch = 40

// libraryScope is the permission saving uri needs ("" = it can't be saved).
func libraryScope(uri string) string {
	switch kind := strings.Split(uri, ":"); {
	case len(kind) != 3 || kind[0] != "spotify":
		return ""
	case kind[1] == "artist" || kind[1] == "user":
		return "user-follow-modify"
	case kind[1] == "playlist":
		return "playlist-modify-public"
	case kind[1] == "track" || kind[1] == "album" || kind[1] == "episode" || kind[1] == "show" || kind[1] == "audiobook":
		return "user-library-modify"
	}
	return ""
}

func (p *plugin) library(ctx context.Context, r sdk.LibraryRequest) (sdk.LibraryResult, error) {
	if len(r.IDs) == 0 {
		return sdk.LibraryResult{Saved: []bool{}}, nil
	}
	for _, id := range r.IDs {
		if libraryScope(id) == "" {
			return sdk.LibraryResult{}, fmt.Errorf("%q isn't something Spotify keeps in a library", id)
		}
	}
	if r.Action != "status" { // a sign-in from before liking and following: ask for it again, plainly
		p.c.mu.Lock()
		have := ""
		if p.c.tok != nil {
			have = " " + p.c.tok.Scope + " "
		}
		p.c.mu.Unlock()
		for _, id := range r.IDs {
			if !strings.Contains(have, " "+libraryScope(id)+" ") {
				return sdk.LibraryResult{}, errors.New("liking, saving and following need a new permission: Settings → Plugins → Spotify → Sign in again")
			}
		}
	}
	saved, err := p.libraryContains(ctx, r.IDs)
	if err != nil || r.Action == "status" {
		return sdk.LibraryResult{Saved: saved}, err
	}
	var add, drop []string
	for i, id := range r.IDs {
		want := map[string]bool{"save": true, "remove": false, "toggle": !saved[i]}
		w, ok := want[r.Action]
		if !ok {
			return sdk.LibraryResult{}, fmt.Errorf("no library action %q (status, save, remove, toggle)", r.Action)
		}
		if w && !saved[i] {
			add = append(add, id)
		} else if !w && saved[i] {
			drop = append(drop, id)
		}
		saved[i] = w
	}
	if err := p.libraryChange(ctx, "PUT", add); err != nil {
		return sdk.LibraryResult{}, err
	}
	if err := p.libraryChange(ctx, "DELETE", drop); err != nil {
		return sdk.LibraryResult{}, err
	}
	return sdk.LibraryResult{Saved: saved}, nil
}

// libraryContains says which of uris are in your library.
func (p *plugin) libraryContains(ctx context.Context, uris []string) ([]bool, error) {
	out := make([]bool, 0, len(uris))
	for i := 0; i < len(uris); i += libraryBatch {
		batch := uris[i:min(i+libraryBatch, len(uris))]
		var got []bool
		if err := p.c.api(ctx, "GET", "/me/library/contains?uris="+url.QueryEscape(strings.Join(batch, ",")), nil, &got); err != nil {
			return nil, signInAgain(err)
		}
		if len(got) != len(batch) {
			return nil, errors.New("Spotify didn't say which are in your library")
		}
		out = append(out, got...)
	}
	return out, nil
}

// libraryChange saves (PUT) or removes (DELETE) uris.
func (p *plugin) libraryChange(ctx context.Context, method string, uris []string) error {
	for i := 0; i < len(uris); i += libraryBatch {
		batch := uris[i:min(i+libraryBatch, len(uris))]
		if err := p.c.api(ctx, method, "/me/library?uris="+url.QueryEscape(strings.Join(batch, ",")), nil, nil); err != nil {
			return signInAgain(err)
		}
	}
	return nil
}
