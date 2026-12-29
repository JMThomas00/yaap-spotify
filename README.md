# Spotify for YAAP Radio

A player plugin for [YAAP Radio](https://github.com/JMThomas00/yaap): your Spotify in YAAP's library browser
(**Spotify** search and your **Liked songs**, Ctrl+L then `[` / `]`), and in requests
(`/play Teardrop by Massive Attack from Spotify`; a request that isn't on your shelf comes from Spotify first).

**Whole albums, playlists, artists and podcasts:** in the browser, `p` adds the highlighted one to the end of your
queue, `s` adds it shuffled, `P` / `S` replace the queue with it (an artist is their albums, oldest first; a podcast
is its newest episode). Search can say what it's after: `/artist tool`, `/album mezzanine`, `/song teardrop`,
`/playlist chill`, `/podcast darknet` (only that kind, paging further into it). `r` refreshes a page; New episodes
refreshes itself while it's on screen. **Playlists:** `/save Late Night` (or ask the DJ in chat) saves the queue
as a new playlist in your Spotify; `/play playlist Candles and Compiles` (or "put on my Candles and Compiles
playlist") plays one of yours. Saving needs the "making playlists" permission: Sign in again once (it asks).

**Liking, saving, following:** in the browser, `f` likes the highlighted song, saves an album, playlist or podcast
to your library, or follows an artist (`f` again undoes it); a ♥ marks what's in your library. On the main screen
`Alt+S` (or `/like`) likes the song on the air, and a ♥ shows beside NOW PLAYING. Sign in again once for the
"liking and saving" and "following artists" permissions (Spotify's `/me/library`, since February 2026).

**How a Spotify song airs:** YAAP can't mix Spotify's audio (and Spotify's terms don't allow it), so the station
hands over: the DJ's break plays, the station goes quiet, the song plays in the Spotify app on this computer (opened
if it isn't running), and the moment it ends the plugin pauses Spotify (so it doesn't carry on into its own picks)
and the station takes the air back. No crossfades or talk-ups on Spotify songs; a beat of silence either side.

**Needs:** Spotify **Premium** (playing through the API needs it) and **your own Spotify developer app**
(developer.spotify.com → Dashboard → Create app; any name; Redirect URI `http://127.0.0.1:43827/spotify/callback`;
API: Web API). Put its Client ID in the plugin's settings and **Sign in** (your browser opens once). No secret is
used: the sign-in is PKCE, and the token stays in the plugin's data folder (only your account can read it).

For your own listening: Spotify's Developer Terms are yours to accept with your app.

## Playing in YAAP (librespot 0.8.0)

Since 2026-11-17 librespot 0.8.0 refuses songs that Spotify's Web API sends it one at a time ("Restriction
violated"; fixed in librespot PR #1870, not yet released). So the plugin plays each song as "its album (or show),
starting at this song", and cuts the sound at the song's length, since the album would play on. When the album
isn't known, it plays the song alone, as before.

## Building
`./release.sh` builds the zips into `dist/`; `./release.sh publish` makes the GitHub release.
