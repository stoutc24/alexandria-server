# Radio stations

A station plays music from your own servers without end: an artist and the
artists like them, a genre, a decade, or a theme your AI named. Stations sit
in two rows, **Stations for you** and **From your library**, on each music
server's home, and on each music page in the car.

## The two station rows

Phone, tablet and computer build 1313 and later; Apple TV build 238; Samsung
TV and Fire TV.

**Stations for you** comes from what you play:

- **Your Mix**: your most-played artists of late and the artists like them.
- Six artist stations: your three most-played artists of late, and three
  more that change each day, drawn from your next fifteen.
- Up to two **Most played** artist stations (your all-time favorites), when
  the server reports how often you played each artist.
- Up to three genre stations.
- **Rediscover**: records you have played, but not in the last 90 days.
- On the phone, tablet and computer, the stations your AI named come last.

**From your library** comes from what the library holds:

- **Library Radio**: everything.
- **Deep Cuts**: records you have never played. Shown only when the server
  reports play counts.
- **New Arrivals**: records added in the last 90 days.
- A station for each decade that has at least eight records, six at most.
- Up to two more genre stations.
- On Plex, two **style** stations and one **mood** station that change each
  day ("Arena Rock Radio", "Mellow Radio"). A style or mood is offered when
  at least eight records by three or more artists carry it, and no more
  than three in ten of the library's records do. The app learns which ones
  qualify a few at a time, so they can take a few visits to appear.

A station appears only when the library has enough music for it, so a small
library shows fewer.

**The stations change each day.** To get a new set at once:

- Apple TV, Samsung TV, Fire TV: on the Music page go up to the row with
  Recommended, Library and Playlists, move right to **Refresh** and select
  it.
- Phone, tablet, computer: pull down on the music home.

Your Mix, your three most-played artists, Library Radio and the decades
stay where they are; the others change.

## What an artist station plays

"Ye Radio" plays, from what your servers hold:

- Ye, about a quarter of the records;
- artists your Plex server or Last.fm call similar to Ye, when you have
  their music;
- on Plex, records that share Ye's **styles**: the finer tags Plex keeps on
  each album, such as "Midwest Rap" or "Pop-Rap". A style that many of
  your albums carry counts for less than a rare one.

A genre alone ("Rap", "Pop/Rock") is too broad to go by: on Plex it no
longer brings a record in. On Jellyfin and Navidrome, which have no styles,
a record that only shares a genre joins only when your library holds fewer
than five albums by similar artists.

The heart of the station comes first: the artist, the artists like them
and the records closest in style. Records that only just share the
artist's styles come later. When the station has played everything it can,
it starts over in a new order rather than stopping.

**Stations for you** offers an artist's station only when your servers
hold at least six records it would play, by more than that one artist.

## Start a station from an artist's page

Open an artist on a Plex, Jellyfin or Navidrome music server and tap
**Start Station** under their name. The station plays from that server's
music and Now Playing opens. On the Apple TV and Samsung TV the button is
on Plex artist pages.

The button isn't shown for an author in an audiobooks library: stations
play music only. If that artist's station would be nothing but their own
records, you see "Not enough similar music for …" and nothing changes.

## Start a station from search

Type an artist's or a playlist's name in **Search**. The **Stations** row
at the top has "<Name> Radio" for each match; select one to start it. See
[Finding songs, artists, albums and playlists](search.md#stations-at-the-top-of-search).

## Playlist stations

"Road Trip Radio" is built from a playlist (phone, tablet and computer
build 1256 and later; Apple TV build 201; Samsung TV and Fire TV):

- the playlist's artists, up to twenty, those with the most songs on it
  first;
- the artists similar to its five most frequent artists, when you have
  their music;
- records from your library by any of them, not only the playlist's own
  songs.

A record never joins only because it shares a genre. A "Various Artists"
record is left out. Intros and skits are skipped, and a soundtrack keeps
only its own artist's songs, as on every station. No artist plays twice in
a row while others are left.

If the station would hold only one artist, you see "Not enough similar
music for … Radio." and nothing changes.

## Jellyfin and Navidrome stations on the TV apps

On the phone, tablet and computer apps, a Jellyfin or Navidrome station is
built the same way as a Plex one, from your library and Last.fm's similar
artists.

The Apple TV, Samsung TV and Fire TV apps ask the server for its own mix
instead:

- **Jellyfin:** its Instant Mix of the artist or playlist.
- **Navidrome:** its similar songs for the artist, or for the playlist's
  five most frequent artists. Navidrome finds similar artists through its
  Last.fm connection. If that is turned off on your server, the mix can
  come back empty, and you see "Not enough similar music".

Either way the app skips songs it has already played in this run, skips
intros, never plays one artist twice in a row while others are left, and
asks the server for more before the queue runs out.

## Genre, decade and AI stations

- **Genre** ("Rap Radio"): every artist with that genre.
- **Decade** ("1990s Radio"): records released in those ten years. From
  Alexandria 3.2.1 build 1253 and Apple TV build 196:
  - every artist with a record from that decade gets a turn before any
    artist plays again, so one artist or one genre cannot fill the station;
  - it plays two or three songs from a record at a time, not the whole
    record, and no artist more than about one song in eight;
  - what you play most only changes the order a little; every year of the
    decade counts the same;
  - records you played recently come later, not never;
  - your whole library counts, however large.
- **AI radio**: the genres and artists the AI named for that theme, and only
  those. From build 1253 the AI sees every artist in your library (with how
  many albums each has and their main genre), not just your top 40. For a
  very large library it sees an even sample across all of it. It never sees
  song titles: Alexandria picks the songs on your device.

**Compilations:** "Various Artists" records are left out of stations unless
you asked for one (for example Soundtrack Radio). From a soundtrack or a
compilation such as a "Legacy Collection", a station plays only the songs
by the record's own artist.

## Intros and skits are skipped

Stations leave out the pieces that open or link the tracks on an album:

- anything under one minute;
- tracks whose title marks them as one in brackets, at any length: for
  example "Phone Call (Skit)" or "Song [Interlude]";
- tracks called just Intro, Interlude, Skit or Outro that are under two
  and a half minutes. A longer one is usually a full song, so it plays.

Play the album itself to hear every track.

## A station that seems wrong

- **Odd artists in an artist station:** the similar-artist lists come from
  your Plex server and Last.fm. Last.fm is used only when it answers for
  the same artist: asked about "Ye", it answers for the band Yes, so its
  list is left out. On Jellyfin and Navidrome an artist with little
  similar data falls back to shared genre tags.
- **"Not enough similar music for …":** your library has too little music
  near that station. Pick another one. If the same station works on
  another device, open **You › Settings › Media index** on this one: the
  line under it counts the items indexed. Tap it to index everything now.
  Alexandria refreshes the index by itself only on Wi-Fi or a cable; a
  computer on a network cable was missed before the next builds.
- **No stations at all:** stations are built from your media index. Rebuild
  it under **You › Settings › Media index**.

Contact for questions or problems: stoutservers@gmail.com
