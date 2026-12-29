package main

// The Spotify Web API: sign-in (OAuth with PKCE, no client secret: the user's own developer app), the token kept in
// the plugin's data folder and refreshed as needed, and the few calls the station needs.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The API's addresses (variables so tests can use a fake Spotify).
var (
	accountsURL = "https://accounts.spotify.com"
	apiURL      = "https://api.spotify.com/v1"
)

const scopes = "streaming user-follow-read user-read-recently-played user-read-playback-state user-modify-playback-state user-read-currently-playing user-library-read " +
	"playlist-read-private playlist-read-collaborative user-read-private playlist-modify-private playlist-modify-public user-library-modify user-follow-modify"

type token struct {
	Access  string    `json:"access_token"`
	Refresh string    `json:"refresh_token"`
	Expires time.Time `json:"expires"`
	Scope   string    `json:"scope"`
}

type client struct {
	mu       sync.Mutex
	clientID string
	redirect string
	file     string // the token, 0600
	tok      *token
	who      string
	http     *http.Client

	// a sign-in in progress
	verifier, state string
	srv             *http.Server
	authErr         string
}

func newClient(dataDir string) *client {
	c := &client{file: filepath.Join(dataDir, "token.json"), http: &http.Client{Timeout: 20 * time.Second}}
	if b, err := os.ReadFile(c.file); err == nil {
		var t token
		if json.Unmarshal(b, &t) == nil && t.Refresh != "" {
			c.tok = &t
		}
	}
	return c
}

func (c *client) configure(clientID, redirect string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clientID, c.redirect = strings.TrimSpace(clientID), strings.TrimSpace(redirect)
}

func (c *client) save() {
	if c.tok == nil {
		_ = os.Remove(c.file)
		return
	}
	b, _ := json.Marshal(c.tok)
	tmp := c.file + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, c.file)
	}
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// begin starts a sign-in: a listener on the redirect address, and the address for the browser.
func (c *client) begin() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.clientID == "" {
		return "", errors.New("first set the Client ID of your Spotify developer app (this plugin's settings)")
	}
	u, err := url.Parse(c.redirect)
	if err != nil || u.Scheme != "http" || (u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost") {
		return "", errors.New("the Redirect URI must be http://127.0.0.1:<port>/<path> (and listed in your app)")
	}
	if c.srv != nil {
		_ = c.srv.Close()
	}
	ln, err := net.Listen("tcp", u.Host)
	if err != nil {
		return "", fmt.Errorf("can't listen on %s for Spotify's answer (%v); is something else using it?", u.Host, err)
	}
	c.verifier, c.state, c.authErr = random(48), random(16), ""
	sum := sha256.Sum256([]byte(c.verifier))
	mux := http.NewServeMux()
	path := u.Path
	if path == "" {
		path = "/"
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		msg := "Signed in: you can close this tab and go back to YAAP Radio."
		switch {
		case q.Get("state") != c.state:
			msg = "That sign-in doesn't match the one YAAP started. Try again from YAAP."
		case q.Get("error") != "":
			msg = "Spotify said: " + q.Get("error") + ". Try again from YAAP."
		default:
			if err := c.exchange(q.Get("code")); err != nil {
				msg = "Couldn't finish signing in: " + err.Error()
			}
		}
		c.mu.Lock()
		if !strings.HasPrefix(msg, "Signed in") {
			c.authErr = msg
		}
		c.mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><title>YAAP Radio</title><body style=\"font-family:sans-serif;padding:3em\"><h2>YAAP Radio · Spotify</h2><p>%s</p>", msg)
		go func() { time.Sleep(time.Second); _ = srv.Close() }()
	})
	c.srv = srv
	go func() { _ = srv.Serve(ln) }()
	go func() { // a sign-in left open stops listening after ten minutes
		time.Sleep(10 * time.Minute)
		_ = srv.Close()
	}()
	q := url.Values{"client_id": {c.clientID}, "response_type": {"code"}, "redirect_uri": {c.redirect},
		"code_challenge_method": {"S256"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
		"state": {c.state}, "scope": {scopes}}
	return accountsURL + "/authorize?" + q.Encode(), nil
}

func (c *client) exchange(code string) error {
	c.mu.Lock()
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {c.redirect},
		"client_id": {c.clientID}, "code_verifier": {c.verifier}}
	c.mu.Unlock()
	t, err := c.tokenCall(form)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.tok, c.who = t, ""
	c.save()
	c.mu.Unlock()
	return nil
}

func (c *client) tokenCall(form url.Values) (*token, error) {
	res, err := c.http.PostForm(accountsURL+"/api/token", form)
	if err != nil {
		return nil, fmt.Errorf("can't reach Spotify: %v", err)
	}
	defer res.Body.Close()
	var b struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Expires int    `json:"expires_in"`
		Scope   string `json:"scope"`
		Error   string `json:"error_description"`
	}
	_ = json.NewDecoder(res.Body).Decode(&b)
	if res.StatusCode != 200 || b.Access == "" {
		return nil, fmt.Errorf("Spotify said: %s", orStr(b.Error, res.Status))
	}
	return &token{Access: b.Access, Refresh: b.Refresh, Expires: time.Now().Add(time.Duration(b.Expires-60) * time.Second), Scope: b.Scope}, nil
}

// access is a working access token, refreshed when it's run out. (Spotify may hand back a new refresh token:
// it's kept.)
func (c *client) access() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tok == nil {
		return "", errors.New("not signed in to Spotify (Settings → Plugins → Spotify → Sign in)")
	}
	if time.Now().Before(c.tok.Expires) {
		return c.tok.Access, nil
	}
	c.mu.Unlock()
	t, err := c.tokenCall(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.tok.Refresh}, "client_id": {c.clientID}})
	c.mu.Lock()
	if err != nil {
		return "", fmt.Errorf("Spotify's sign-in ran out (%v): sign in again", err)
	}
	if t.Refresh == "" {
		t.Refresh = c.tok.Refresh
	}
	c.tok = t
	c.save()
	return t.Access, nil
}

func (c *client) signOut() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tok, c.who = nil, ""
	c.save()
}

// api calls the Web API; out may be nil. 204 is fine; 401 once retries with a fresh token; 429 (too many
// requests: development mode's allowance is small, and a whole artist is many calls) waits as long as Spotify
// says (up to 20 s at a time, a minute in all) and tries again.
func (c *client) api(ctx context.Context, method, path string, body, out any) error {
	waited := time.Duration(0)
	for try := 0; try < 8; try++ {
		tok, err := c.access()
		if err != nil {
			return err
		}
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, apiURL+path, rd)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("can't reach Spotify: %v", err)
		}
		data, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
		res.Body.Close()
		switch {
		case res.StatusCode == 401 && try == 0:
			c.mu.Lock()
			if c.tok != nil {
				c.tok.Expires = time.Time{}
			}
			c.mu.Unlock()
			continue
		case res.StatusCode == 429 && waited < time.Minute:
			wait := 2 * time.Second
			if s, err := strconv.Atoi(res.Header.Get("Retry-After")); err == nil && s > 0 {
				wait = time.Duration(s) * time.Second
			}
			if wait > 20*time.Second {
				return errors.New("Spotify: too many requests just now (it asks to wait " + wait.String() + "); try again in a bit")
			}
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return ctx.Err()
			}
			waited += wait
			continue
		case res.StatusCode == 204 || res.StatusCode == 202:
			return nil
		case res.StatusCode >= 300:
			var e struct {
				Error struct {
					Message string `json:"message"`
					Reason  string `json:"reason"`
				} `json:"error"`
			}
			_ = json.Unmarshal(data, &e)
			msg := orStr(e.Error.Message, res.Status)
			if e.Error.Reason == "PREMIUM_REQUIRED" || res.StatusCode == 403 && strings.Contains(strings.ToLower(msg), "premium") {
				msg = "playing needs Spotify Premium"
			}
			return fmt.Errorf("Spotify: %s", msg)
		}
		if out != nil && len(data) > 0 {
			return json.Unmarshal(data, out)
		}
		return nil
	}
	return errors.New("Spotify: not signed in")
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
