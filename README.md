# YouTube for Q2 Pod

YouTube as a music player on the Shanling Q2. Search any video or YouTube Music song, stream its
audio and save it to the card. It runs on the Q2 alone: no computer, and no account needed.

It opens from **Streaming → YouTube** and needs Q2 Pod 2.0 or later.

> 2.0.0 passes its tests and stress tests against a simulated YouTube and firmware. It has no confirmed
> playback on a real Q2 against live YouTube yet: reports welcome.

## What it does

- **Search** all of YouTube (covers, live sets, mixes), or YouTube Music's songs. Each search has
  the other kind one press away, and recent searches are kept.
- **Explore**, with no account: new releases, charts, moods and genres, and what's trending. Albums,
  playlists and artists open from it.
- **Artist search:** in YouTube Music's songs, an artist's name lists that artist's songs. Karaoke, tributes
  and covers that say so are left out unless you search for them.
- **Streaming** through the Q2's own player, with Now Playing, seeking and covers: 128 kbps AAC, or Opus.
- **Autoplay.** A search result is followed by music like it, for as long as you listen.
- **Favorites** with Now Playing's heart, and **Recently Played**.
- **Downloads** as tagged M4A files in `YouTube/<Channel>/`, which the Q2's library scans in.
- **Offline:** downloaded songs play without Wi-Fi, from the app or the Library (below).
- **Hold Play/Pause** on a song for Start Radio, Favorite and Download. Now Playing's ⋯ has the same.
- **Quick skips and seeks:** the next songs are kept ready, and what came of a song stays in memory. A
  dropped connection goes on from the same place.
- **The quality you receive** (`128k` or `Opus`) shows beside Wi-Fi where there is room, and in full in Now
  Playing's ⋯.
- **An account, if you want one:** Home, your YouTube Music library, Liked Songs, playlists, albums, artists,
  subscriptions and podcasts.
- **Settings → Stop YouTube** pauses its music, ends the app and frees its memory.

Live streams, Shorts and videos that need a sign-in or an age check don't play.

## Install

Unzip `q2-youtube-v2.0.0.zip` at the root of the microSD card. It makes a hidden `.youtube` folder.
It installs over version 1, whose PC companion is no longer used. Videos that version saved stay in
`Videos/YouTube`.

## Offline

**Download** a song (hold Play/Pause on it), or **Download All** on Favorites, Liked Songs or a playlist.
Without Wi-Fi:

- **Downloaded Songs**, and each downloaded playlist under **Downloads**, play and shuffle as usual.
- **Favorites**, **Recently Played** and your library still open. They play the songs marked *Downloaded*
  and leave out the rest.
- **Search** looks through your downloaded songs.
- Downloads you ask for wait, and start once Wi-Fi is back and the app is open.

A downloaded song plays from the card with Wi-Fi too. If Wi-Fi goes while a queue of both kinds plays,
the music stops at the first song that isn't downloaded: press a song again to go on with the ones that are.

New searches, Start Radio, autoplay and changes to your account need Wi-Fi.

## Account (optional)

**Account → Sign In**, then press it again for the address and PIN. Open the address on a computer on
the same Wi-Fi and paste your browser's YouTube Music cookie, as the page explains. Or copy a
`cookies.txt` to the card's `.youtube` folder and open the app: it is read once and deleted.

The cookie works as your Google sign-in for YouTube. It is kept **unencrypted** on the card, in
`.youtube/userdata/auth.json`, and the sign-in page is plain HTTP on your own network. Anyone with the
card could use it, so a secondary account is safer. Searching videos and streaming never send it.

## If songs don't play

1. **Settings → Last playback problem** has YouTube's reason.
2. If a song shows but stays silent, turn on **Settings → Compatibility Mode**. Seeking stops working.
3. If everything stopped at once, YouTube probably changed something. Streams come from YouTube's
   player API for clients that need no JavaScript (visionOS, Quest, iPhone), as yt-dlp's do. Newer
   client details from yt-dlp's `_base.py` can go in `.youtube/players.json`, with no new build:

   ```json
   [{"clientName":"VISIONOS","clientVersion":"1.02","clientId":101,"userAgent":"…","extra":{"deviceMake":"Apple"}}]
   ```

The log is `/tmp/q2-youtube.log` on the Q2. `.youtube/userdata/log.txt` on the card has crashes, slow starts,
songs that stopped partway, low memory and Bluetooth silences, without addresses or cookies.

With Bluetooth headphones, q2-ytmusic reports that the sound can go silent after a seek or a skip in an online
song. The cause isn't known. This app streams the same way, and takes Wi-Fi gently while headphones are linked.

This uses YouTube's unofficial API. Playing or saving audio outside YouTube's own apps is against its
terms of service.

## Build

```sh
go test ./...
sh packaging/build.sh    # dist/q2-youtube-vX.Y.Z.zip
```

It needs Go 1.22 or later and python3, and no other dependency.

GitHub Actions checks formatting, runs vet and race tests, and builds the Q2 ZIP on pull requests
and pushes to `main`. Download test builds from the workflow's artifacts.

To publish, bump `version` in `cmd/q2-youtube/main.go` and push to `main`. After the checks pass,
Actions creates the matching tag and release with the ZIP attached. Versions with a dash such as
`2.0.0-beta.1` become prereleases. Existing releases are left untouched.

You can also run **Build and release** manually on `main` or push a matching tag such as `v2.0.0`.
Pull requests only build and test.

| Path | What |
| --- | --- |
| `internal/yt` | YouTube: search, radio, library, streams |
| `cmd/q2-youtube/pages.go`, `song.go` | the Q2's pages and menus |
| `cmd/q2-youtube/relay.go`, `queue.go` | the local relay the player streams from, and its queue |
| `cmd/q2-youtube/heads.go`, `ahead.go`, `heard.go` | the next songs made ready, reading ahead, what came of a song |
| `cmd/q2-youtube/explore.go`, `library.go` | Home and Explore, the library's sections |
| `cmd/q2-youtube/pace.go`, `bluetooth.go`, `stuck.go`, `memory.go` | what goes in the card's log, and low memory |
| `cmd/q2-youtube/update.go` | changing to a new version copied to the card |
| `cmd/q2-youtube/download.go`, `art.go`, `store.go` | downloads, thumbnails, favorites and history |
| `cmd/q2-youtube/offline.go` | playing downloads without Wi-Fi |
| `packaging` | launcher, manifest, icons, build |

## Credits

Built on [q2-ytmusic](https://github.com/jgalvez21/q2-ytmusic) by jgalvez21 (MIT), which worked out
on-device streaming, and through it on q2-subsonic and q2-filebrowser (MIT). See [NOTICE](NOTICE).
This app is GPL-3.0.
