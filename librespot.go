package main

// Playing in YAAP: librespot (an open-source Spotify player) runs in the background as the Spotify device
// "YAAP Radio", its sound sent here instead of to speakers. When the station opens a song's address
// (http://127.0.0.1:<port>/play/<uri>), the plugin asks Spotify to play it on that device and streams the sound
// to the station as it comes, until librespot says the song ended. The station plays it like any other song:
// its volume, EQ, visualizer and speakers. Autoplay is off, so Spotify never carries on into songs of its own.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/JMThomas00/yaap/sdk"
)

// DeviceName is how librespot shows up in Spotify.
const DeviceName = "YAAP Radio"

// RawFormat is what librespot sends: signed 16-bit, 44.1 kHz, stereo.
const RawFormat = "s16le:44100:2"

type spot struct {
	p       *plugin
	dataDir string

	mu       sync.Mutex
	cmd      *exec.Cmd
	running  bool
	lastErr  string
	listen   net.Listener
	base     string // http://127.0.0.1:<port>
	cur      *song  // the song being streamed to the station
	sock     string // librespot's events come back through this socket
	deviceID string
	// librespot's own sign-in (when Spotify won't take the plugin's for playing): Spotify's official app id, once;
	// librespot remembers it (credentials.json in its cache).
	needLogin bool
	login     *exec.Cmd
}

func (s *spot) cacheDir() string { return filepath.Join(s.dataDir, "librespot") }

// remembered: librespot has saved credentials from an earlier sign-in.
func (s *spot) remembered() bool {
	_, err := os.Stat(filepath.Join(s.cacheDir(), "credentials.json"))
	return err == nil
}

// beginLogin starts librespot's own sign-in (sound thrown away: it only signs in) and returns the address to open.
// When the sign-in is done, librespot saves it and this process is stopped; the real one starts from the saved one.
func (s *spot) beginLogin() (string, error) {
	bin, err := exec.LookPath("librespot")
	if err != nil {
		return "", errors.New("librespot isn't installed (on Arch: sudo pacman -S librespot)")
	}
	s.mu.Lock()
	if s.login != nil && s.login.Process != nil {
		_ = s.login.Process.Kill()
	}
	s.mu.Unlock()
	_ = os.MkdirAll(s.cacheDir(), 0o700)
	cmd := exec.Command(bin, "--name", DeviceName+" (signing in)", "--backend", "pipe", "--device", os.DevNull,
		"--enable-oauth", "--oauth-port", "5588", "--cache", s.cacheDir(), "--disable-discovery")
	cmd.Env = append(os.Environ(), "BROWSER=true") // YAAP opens the address itself
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	s.mu.Lock()
	s.login = cmd
	s.mu.Unlock()
	found := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if u, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "Browse to: "); ok {
				found <- u
				break
			}
		}
		_, _ = io.Copy(io.Discard, out)
	}()
	go func() { // signed in: librespot saved it; this one's job is done
		for i := 0; i < 600; i++ {
			if s.remembered() {
				time.Sleep(500 * time.Millisecond)
				_ = cmd.Process.Kill()
				s.mu.Lock()
				s.needLogin = false
				s.mu.Unlock()
				sdk.Status("Playing in YAAP (librespot) · signed in")
				return
			}
			time.Sleep(time.Second)
		}
		_ = cmd.Process.Kill()
	}()
	go func() { _ = cmd.Wait() }()
	select {
	case u := <-found:
		return u, nil
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		return "", errors.New("librespot didn't offer a sign-in address")
	}
}

// song is one song's sound on its way to the station.
type song struct {
	uri     string
	mu      sync.Mutex
	chunks  [][]byte
	ended   bool // librespot said it's over (more sound may still be waiting in chunks)
	gone    bool // the station hung up (skipped)
	started bool
	limit   int64 // its length in bytes, once librespot says it (an album plays on: the cut is made here)
	sent    int64 // bytes handed over so far
	wake    chan struct{}
}

// bytesPerMs is librespot's raw sound (s16le, 44.1 kHz, stereo) per millisecond.
const bytesPerMs = 44100 * 2 * 2 / 1000.0

// The album (or show) each song (or episode) is on, from the pages the plugin has listed: a song is played as
// "this album, from this song" (librespot 0.8.0 refuses Web API plays of bare uris since Spotify changed them on
// 2026-11-17: librespot PR #1870 fixes it, unreleased), and the cut at its length stops it there.
var contexts sync.Map // song uri -> album / show uri

func remember(uri, ctxURI string) {
	if uri != "" && ctxURI != "" {
		contexts.Store(uri, ctxURI)
	}
}

// contextOf is the album or show a song or episode is on: remembered, else asked of Spotify (once), else "".
func (s *spot) contextOf(ctx context.Context, uri string) string {
	if v, ok := contexts.Load(uri); ok {
		return v.(string)
	}
	kind, id, _ := strings.Cut(strings.TrimPrefix(uri, "spotify:"), ":")
	var x struct {
		Album struct {
			URI string `json:"uri"`
		} `json:"album"`
		Show struct {
			URI string `json:"uri"`
		} `json:"show"`
	}
	if err := s.p.c.api(ctx, "GET", "/"+kind+"s/"+id, nil, &x); err != nil {
		return ""
	}
	c := x.Album.URI
	if kind == "episode" {
		c = x.Show.URI
	}
	remember(uri, c)
	return c
}

// playBody is what asks Spotify to play uri: from its album or show when that's known, else the song alone.
func playBody(uri, ctxURI string) map[string]any {
	if ctxURI == "" {
		return map[string]any{"uris": []string{uri}}
	}
	return map[string]any{"context_uri": ctxURI, "offset": map[string]any{"uri": uri}}
}

func (s *song) push(b []byte) {
	s.mu.Lock()
	s.chunks = append(s.chunks, b)
	s.mu.Unlock()
	s.poke()
}

func (s *song) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func newSpot(p *plugin, dataDir string) *spot {
	return &spot{p: p, dataDir: dataDir, sock: filepath.Join(os.TempDir(), fmt.Sprintf("yaap-spotify-%d.sock", os.Getpid()))}
}

// serve starts the local address the station opens songs from, and the socket for librespot's events.
func (s *spot) serve() error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	s.listen, s.base = ln, "http://"+ln.Addr().String()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /play/", s.servePlay)
	go func() { _ = http.Serve(ln, mux) }()
	_ = os.Remove(s.sock)
	ev, err := net.Listen("unix", s.sock)
	if err != nil {
		return err
	}
	go func() {
		for {
			c, err := ev.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				var e map[string]string
				if json.NewDecoder(c).Decode(&e) == nil {
					s.event(e)
				}
			}()
		}
	}()
	return nil
}

// eventMain is this program run by librespot's --onevent: it passes the event on to the plugin and exits.
func eventMain() {
	sock := os.Getenv("YAAP_SPOTIFY_SOCK")
	if sock == "" {
		return
	}
	c, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		return
	}
	defer c.Close()
	e := map[string]string{}
	for _, k := range []string{"PLAYER_EVENT", "TRACK_ID", "URI", "POSITION_MS", "DURATION_MS"} {
		if v := os.Getenv(k); v != "" {
			e[k] = v
		}
	}
	_ = json.NewEncoder(c).Encode(e)
}

// event is librespot saying something happened: a song ended (or stopped, or another took its place).
func (s *spot) event(e map[string]string) {
	s.mu.Lock()
	cur := s.cur
	s.mu.Unlock()
	if cur == nil {
		return
	}
	ev := e["PLAYER_EVENT"]
	uri := e["URI"]
	if uri == "" && e["TRACK_ID"] != "" {
		uri = "spotify:track:" + e["TRACK_ID"]
	}
	if ms, err := strconv.ParseInt(e["DURATION_MS"], 10, 64); err == nil && ms > 0 && uri == cur.uri {
		cur.mu.Lock()
		if cur.limit == 0 {
			cur.limit = int64(float64(ms)*bytesPerMs) &^ 3 // whole frames
		}
		cur.mu.Unlock()
	}
	switch ev {
	case "playing", "track_changed":
		if uri != "" && uri != cur.uri && cur.started { // something else is on now: this one's done
			s.endSong(cur)
		}
	case "end_of_track", "stopped", "unavailable":
		cur.mu.Lock()
		started := cur.started // a "stopped" for the song before can arrive just as this one starts
		cur.mu.Unlock()
		// This very song (by its uri) ends it even before any sound: an unplayable song used to hold the station
		// silent at 0:00 until someone skipped it. With no uri, only once it has started.
		if (uri != "" && uri == cur.uri) || (started && uri == "") {
			if !started {
				sdk.Log("%s: %s before any sound", cur.uri, ev)
			}
			s.endSong(cur)
		}
	}
}

func (s *spot) endSong(cur *song) {
	cur.mu.Lock()
	cur.ended = true
	cur.mu.Unlock()
	cur.poke()
	go func() { // Spotify stays put: no carrying on into its own picks
		s.mu.Lock()
		newer := s.cur != nil && s.cur != cur
		s.mu.Unlock()
		if newer { // the next song has started already: a late pause would silence it
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = s.p.c.api(ctx, "PUT", "/me/player/pause?device_id="+url.QueryEscape(s.device()), nil, nil)
	}()
}

func (s *spot) device() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deviceID
}

// start runs librespot (once; again if it stopped), signed in with the plugin's own Spotify sign-in.
func (s *spot) start(ctx context.Context) error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	bin, err := exec.LookPath("librespot")
	if err != nil {
		return errors.New("librespot isn't installed (on Arch: sudo pacman -S librespot)")
	}
	self, _ := os.Executable()
	cache := s.cacheDir()
	_ = os.MkdirAll(cache, 0o700)
	args := []string{"--name", DeviceName, "--device-type", "computer", "--backend", "pipe", "--format", "S16",
		"--bitrate", "320", "--autoplay", "off", "--disable-discovery", "--initial-volume", "100", "--volume-ctrl", "fixed",
		"--enable-volume-normalisation", "--cache", cache, "--onevent", self}
	if !s.remembered() { // first time: try the plugin's own sign-in (it asks for the streaming permission)
		if s.needLogin {
			return errors.New("playing in YAAP needs one more sign-in: Settings → Plugins → Spotify → Sign in")
		}
		tok, err := s.p.c.access()
		if err != nil {
			return err
		}
		args = append(args, "--access-token", tok)
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), "YAAP_SPOTIFY_SOCK="+s.sock)
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	errOut, _ := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		return err
	}
	s.mu.Lock()
	s.cmd, s.running, s.lastErr, s.deviceID = cmd, true, "", ""
	s.mu.Unlock()
	go func() { // its log: the last error line is kept for the plugin's page
		sc := bufio.NewScanner(errOut)
		for sc.Scan() {
			l := sc.Text()
			if strings.Contains(l, "ERROR") || strings.Contains(l, "WARN") {
				sdk.Log("librespot: %s", l)
				s.mu.Lock()
				s.lastErr = l
				s.mu.Unlock()
			}
		}
	}()
	go s.pump(out)
	go func() {
		_ = cmd.Wait()
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
		sdk.Log("librespot stopped")
	}()
	// It shows up in Spotify's device list once it's signed in.
	for i := 0; i < 30; i++ {
		if ds, err := s.p.devices(ctx); err == nil {
			for _, d := range ds {
				if d.Name == DeviceName {
					s.mu.Lock()
					s.deviceID = d.ID
					s.mu.Unlock()
					sdk.Status("Playing in YAAP (librespot) · signed in")
					return nil
				}
			}
		}
		s.mu.Lock()
		alive, last := s.running, s.lastErr
		s.mu.Unlock()
		if !alive {
			if strings.Contains(last, "Bad credentials") || strings.Contains(last, "INVALID_CREDENTIALS") ||
				strings.Contains(last, "Login request was denied") { // Spotify won't take the plugin's sign-in for playing
				s.mu.Lock()
				s.needLogin = true
				s.mu.Unlock()
				_ = os.Remove(filepath.Join(s.cacheDir(), "credentials.json"))
				sdk.Status("Playing in YAAP needs one more sign-in (librespot's): Sign in below")
				return errors.New("playing in YAAP needs one more sign-in: Settings → Plugins → Spotify → Sign in")
			}
			return fmt.Errorf("librespot stopped: %s", orStr(last, "see the plugin's log"))
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("librespot didn't show up in Spotify as %q: %s", DeviceName, orStr(s.lastErr, "not signed in?"))
}

func (s *spot) stop() {
	s.mu.Lock()
	cmd := s.cmd
	s.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
}

// pump reads librespot's sound all the time (so it never stalls), handing it to the song being streamed.
func (s *spot) pump(r io.Reader) {
	buf := make([]byte, 64<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			s.mu.Lock()
			cur := s.cur
			s.mu.Unlock()
			if cur != nil {
				cur.mu.Lock()
				cur.started = true
				take, done := n, cur.ended
				if cur.limit > 0 && cur.sent+int64(take) >= cur.limit { // its end: what follows is the album's next song
					take, done = int(max(0, cur.limit-cur.sent)), true
				}
				cur.sent += int64(take)
				already := cur.ended
				cur.mu.Unlock()
				if take > 0 && !already {
					b := make([]byte, take)
					copy(b, buf[:take])
					cur.push(b)
				}
				if done && !already {
					s.endSong(cur)
				}
			}
		}
		if err != nil {
			return
		}
	}
}

// servePlay is the station opening a song: play it on "YAAP Radio" and stream its sound back until it ends.
func (s *spot) servePlay(w http.ResponseWriter, r *http.Request) {
	uri, err := url.PathUnescape(strings.TrimPrefix(r.URL.Path, "/play/"))
	if err != nil || !(strings.HasPrefix(uri, "spotify:track:") || strings.HasPrefix(uri, "spotify:episode:")) {
		http.Error(w, "not a Spotify track", 400)
		return
	}
	ctx := r.Context()
	if err := s.start(ctx); err != nil {
		sdk.Log("can't play %s: %v", uri, err)
		http.Error(w, err.Error(), 503)
		return
	}
	sg := &song{uri: uri, wake: make(chan struct{}, 1)}
	s.mu.Lock()
	old := s.cur
	s.cur = sg
	dev := s.deviceID
	s.mu.Unlock()
	if old != nil {
		old.mu.Lock()
		old.gone = true
		old.mu.Unlock()
		old.poke()
	}
	if err := s.p.c.api(ctx, "PUT", "/me/player/play?device_id="+url.QueryEscape(dev), playBody(uri, s.contextOf(ctx, uri)), nil); err != nil {
		if strings.Contains(err.Error(), "Restriction violated") { // librespot 0.8.0 now keeps refusing: a fresh one forgets it
			s.stop()
		}
		sdk.Log("play %s: %v", uri, err)
		http.Error(w, err.Error(), 502)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	fl, _ := w.(http.Flusher)
	quiet := time.Time{}               // after the end: when the sound last came
	asked, warned := time.Now(), false // no sound 12 s after asking: said in the log (the station gives up at 15)
	for {
		sg.mu.Lock()
		chunks := sg.chunks
		sg.chunks = nil
		ended, gone := sg.ended, sg.gone
		sg.mu.Unlock()
		for _, b := range chunks {
			if _, err := w.Write(b); err != nil { // the station hung up: skipped
				s.endSong(sg)
				return
			}
		}
		if !warned && quiet.IsZero() && len(chunks) == 0 && time.Since(asked) > 12*time.Second {
			warned = true
			s.mu.Lock()
			last := s.lastErr
			s.mu.Unlock()
			sdk.Log("no sound from librespot for %s after 12 s (its last warning: %s)", uri, orStr(last, "none"))
		}
		if len(chunks) > 0 {
			quiet = time.Now()
			if fl != nil {
				fl.Flush()
			}
		}
		if gone {
			return
		}
		if ended && time.Since(quiet) > 400*time.Millisecond { // over, and nothing more coming
			s.mu.Lock()
			if s.cur == sg {
				s.cur = nil
			}
			s.mu.Unlock()
			return
		}
		select {
		case <-ctx.Done():
			s.endSong(sg)
			return
		case <-sg.wake:
		case <-time.After(200 * time.Millisecond):
		}
	}
}
