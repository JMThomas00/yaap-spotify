package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/JMThomas00/yaap/sdk"
)

// Liking, saving and following go through /me/library by URI: a toggle checks first, then saves or removes.
func TestLibrary(t *testing.T) {
	var mu sync.Mutex
	lib := map[string]bool{"spotify:album:A": true}
	var calls []string
	p := signedIn(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		uris := strings.Split(r.URL.Query().Get("uris"), ",")
		calls = append(calls, r.Method+" "+r.URL.Path+" "+strings.Join(uris, ","))
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/me/library/contains":
			var out []bool
			for _, u := range uris {
				out = append(out, lib[u])
			}
			json.NewEncoder(w).Encode(out)
		case r.URL.Path == "/v1/me/library" && (r.Method == "PUT" || r.Method == "DELETE"):
			for _, u := range uris {
				lib[u] = r.Method == "PUT"
			}
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	got, err := p.library(ctx, sdk.LibraryRequest{Action: "toggle", IDs: []string{"spotify:track:T", "spotify:album:A", "spotify:artist:R"}})
	if err != nil || len(got.Saved) != 3 || !got.Saved[0] || got.Saved[1] || !got.Saved[2] {
		t.Fatalf("toggle: %v %v", got, err)
	}
	if !lib["spotify:track:T"] || lib["spotify:album:A"] || !lib["spotify:artist:R"] {
		t.Errorf("library now: %v", lib)
	}
	want := []string{"GET /v1/me/library/contains spotify:track:T,spotify:album:A,spotify:artist:R",
		"PUT /v1/me/library spotify:track:T,spotify:artist:R", "DELETE /v1/me/library spotify:album:A"}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Errorf("calls:\n%s", strings.Join(calls, "\n"))
	}
	calls = nil
	if got, _ := p.library(ctx, sdk.LibraryRequest{Action: "save", IDs: []string{"spotify:track:T"}}); !got.Saved[0] || len(calls) != 1 {
		t.Errorf("saving what's saved: one check, nothing sent: %v %v", got, calls)
	}
	if got, _ := p.library(ctx, sdk.LibraryRequest{Action: "status", IDs: []string{"spotify:album:A"}}); got.Saved[0] {
		t.Error("status")
	}
	if _, err := p.library(ctx, sdk.LibraryRequest{Action: "save", IDs: []string{"music/album/x"}}); err == nil {
		t.Error("not a Spotify URI")
	}
	p.c.tok.Scope = strings.ReplaceAll(scopes, "user-follow-modify", "")
	if _, err := p.library(ctx, sdk.LibraryRequest{Action: "toggle", IDs: []string{"spotify:artist:R"}}); err == nil || !strings.Contains(err.Error(), "Sign in again") {
		t.Errorf("an older sign-in: %v", err)
	}
	if _, err := p.library(ctx, sdk.LibraryRequest{Action: "toggle", IDs: []string{"spotify:track:T"}}); err != nil {
		t.Errorf("a song needs only user-library-modify: %v", err)
	}
}
