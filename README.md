# Raspberry Pi 1B Radio Station

A standalone Go service that turns local MP3 files into one continuous HTTP audio stream.
Only the executable and a music directory are required at runtime: no CGO, FFmpeg,
Icecast, or child processes. The target platform is a Raspberry Pi 1B with ARMv6,
32-bit Linux, 512 MB RAM, and up to five listeners. Verify resource limits and
long-running behavior on the target device.

## Prepare music

Supported format: **MPEG-1 Layer III, CBR 128 or 192 kbit/s, 44,100 Hz, two channels**
(stereo, joint stereo, or dual channel). Prepare files on another computer, for example:

```sh
ffmpeg -i input.flac -map 0:a:0 -vn -ar 44100 -ac 2 \
  -c:a libmp3lame -b:a 192k -write_xing 0 -id3v2_version 3 output.mp3
```

Bitrates may differ between tracks. The service forwards original MP3 frames without
transcoding, but each file must have a constant bitrate; VBR is rejected. Frame duration
is the same at both supported bitrates, so the listener queue's time limit is unchanged.

Point the service at prepared MP3 files, not a directory of source FLAC files. At startup,
every `.mp3` or `.MP3` file is fully validated, one frame at a time. Large libraries can
take time to scan. Files are sorted by name without regard to case, with the Russian
letter yo sorted alongside ye. Subdirectories and symbolic links are excluded.

The parser checks frame headers and lengths, format parameters, side information
(big_values, tables, blocks, regions, and lengths), and bit reservoir references.
Leading ID3v2.2/2.3/2.4 tags are skipped after checking synchsafe size, flags, and the
v2.4 footer; a complete trailing ID3v1 tag is skipped. APE and other trailing data are
rejected. CRC fields count toward frame length, but checksums are not verified.
The parser does not decode Huffman data or verify audible quality.

Corruption handling is strict: **zero resynchronization attempts**. Junk between frames,
invalid headers, truncated frames, or invalid tag sizes exclude the file, with a reason
in the log. The parser does not search for incidental sync words. An empty or unsupported
library causes exit code 1. If an on-air file changes and reading fails, that version is
excluded. When no files remain, the service closes connections and exits with code 1.

The directory is rescanned after each track, including after a read error. New and
changed files are validated and added; removed files are excluded. Size, modification
time, and file identity are cached, so unchanged files are not reread. Rejected versions
are checked again when they change. The current track finishes and listener connections
remain open. New files join the remaining cycle: `sequential` sorts it, while `shuffle`
keeps its existing order and inserts new files at random positions. Unchanged files
already played do not repeat within the cycle.

A temporary directory read failure preserves the queue and logs the error. A successful
scan with no supported files stops the service. Validating large new files can delay a
transition. Copy uploads with a `.tmp` extension and rename them to `.mp3` when complete,
or move completed files into the directory.

## Build and run locally

Requires Go 1.22 or newer, preferably a current stable release. There are no external Go dependencies.

```sh
go test ./...
CGO_ENABLED=0 go build -trimpath -o bin/radio ./cmd/radio
RADIO_MUSIC_DIR=/absolute/path/music ./bin/radio
```

PowerShell:

```powershell
$env:CGO_ENABLED='0'
go build -trimpath -o bin/radio.exe ./cmd/radio
$env:RADIO_MUSIC_DIR=(Join-Path $PWD 'music')
.\bin\radio.exe
```

Playback pauses when there are no listeners. The first listener resumes it; the last
disconnection pauses it at a frame boundary. Reconnecting continues the same track
from the saved position. Disconnecting one of several listeners does not pause the
shared stream. Waiting for events does not poll the directory or run a continuous timer.

`sequential` repeats the sorted queue. `shuffle` plays each file once per cycle and,
when there is more than one file, avoids starting a cycle with the previous cycle's
last track. A single file repeats. Restarting creates a new queue.

## Configuration

| Variable | Default | Meaning |
| --- | --- | --- |
| `RADIO_MUSIC_DIR` | required | Readable music directory |
| `RADIO_LISTEN_ADDR` | `:8000` | Empty host for all interfaces, an IP address, or `localhost`, followed by port 1–65535; IPv6 is supported |
| `RADIO_WEB_PORT` | port from `RADIO_LISTEN_ADDR` (8000) | Web server port 1–65535; overrides the address's port for the panel, stream, and API |
| `RADIO_PLAYLIST_MODE` | `sequential` | `sequential` or `shuffle` |
| `RADIO_MAX_LISTENERS` | `5` | Integer 1–1024; the hardware target is at most five listeners |
| `RADIO_WRITE_TIMEOUT` | `5s` | Positive Go duration, such as `500ms` or `5s` |
| `RADIO_LOG_LEVEL` | `info` | `info` or `debug` |

An empty optional variable uses its default. Invalid configuration is rejected before
broadcasting starts. Logs go to stdout/stderr, or the journal under systemd. The `info`
level records startup, track changes, excluded files, connections, disconnections, and
disconnection reasons. Frames are not logged individually.

## HTTP interface and players

### Control panel

Open `http://<host>:8000/`, replacing `<host>` with your device's address. The interface
uses Go `html/template` and htmx 2.0.11. Templates, CSS, audio/status JavaScript, and a
local htmx copy are embedded with `go:embed`. Node.js, npm, and CDN access are unnecessary.
The htmx license is in `web/static/js/HTMX-LICENSE.txt`.

The panel shows audio connection count, the current MP3 name, broadcast state, position,
and total track duration in minutes and seconds. The library also shows validated file
durations. `GET /ui/status` refreshes the status fragment once per second. Opening the
panel does not count as a listener or start playback. The listen control connects the
browser to the shared stream; disconnecting releases that connection. Position describes
the generator, so device audio can lag because of buffering. Pausing preserves position;
a track change resets it.

The seek slider changes the **shared broadcast for every listener**. It previews the
target time while dragging and sends the command on release or keyboard adjustment.
Status refreshes do not replace the slider while it is being used. Seeking while paused
preserves the new position until a listener connects. Seeking to the end advances to the
next track during playback.

`POST /ui/seek` (HTML) and `POST /api/seek` (JSON response) accept `track` (current filename)
and `seconds` through a URL-encoded form or query string. Example:
`POST /api/seek?track=song.mp3&seconds=90`. Responses are 202 for acceptance, 409 for a
stale track name, and 400 for negative, nonnumeric, or out-of-range positions. Position
is rounded to the nearest MP3 frame (about 26 ms). `/status` includes `durationSeconds`
and `seekRevision`; the revision increases after a seek is applied. On confirmation,
the browser reconnects to discard old buffered audio. Other players may retain their
own delay. The server clears queued frames from the old position and sends up to 20
preceding frames to restore decoder state, so audio can begin about 0.52 seconds before
the selected time.

Duration comes from the exact frame count during validation. A sparse seek index is
built at the same time, with one entry per 256 frames (about 6.7 seconds). Seeking reads
at most 256 frames plus preroll, without rescanning the file. Metadata is cached with the
file version and updated after uploads or changes. Duration calculation does not repeat
the initial library validation.

The next-track control switches the shared broadcast without closing audio connections
and resets position. While paused, it selects the next track immediately but sends no
frames until a listener connects. With one track, it restarts that track. It follows the
current queue order, or alphabetical order after manual file selection. Commands are
`POST /ui/next` (HTML) and `POST /api/next` (JSON response): 202 means accepted; 409 means
no track is selected or a switch is already pending. Opening the panel without listeners
does not select a track.

Each file has a play control (`POST /ui/play?name=...`, or `POST /api/play?name=...`).
It starts that file from the beginning for every listener; selecting the current file
restarts it. A file can also be selected during the initial pause and will wait for the
first listener. Manual selection changes playback to alphabetical order until restart,
even if configured as `shuffle`; `/status.mode` reports the effective mode. The last file
wraps to the first. Uploads and deletions preserve the next file relative to the current
track's name. A manually copied file that has not been validated is checked before selection.

`GET /ui/library` loads the library, which refreshes after actions or through the refresh
control. It lists regular MP3 files in the music directory. Manually copied files are
validated at the next track boundary; appearing in the list does not guarantee support.

Uploads (`POST /ui/upload`) accept up to 20 files and 512 MiB per multipart request,
using the `files` form field. Audio is streamed to disk, checked by the MP3 parser, and
only then published under its final name. One invalid file rejects the entire batch and
removes temporary files. Existing names are never overwritten. The UI shows transfer
progress, followed by server-side validation. Validated tracks enter the queue immediately,
even while paused, without stopping the broadcast. Publishing uses hard links, so the
music directory needs a supporting filesystem such as ext4 or NTFS.

Deletion (`POST /ui/delete?name=...`) requires browser confirmation. The current track,
including while paused, and the last available validated track cannot be deleted: wait
for a track change or upload another file first. Other files are removed from disk and
the queue immediately. Deletion is permanent and does not use a recycle bin.

JSON API:

- `GET /api/media` returns an array such as
  `[{"name":"song.mp3","size":12345,"current":false,"durationSeconds":42.057}]`.
  Duration is omitted for files not yet validated.
- `POST /api/media` accepts the same multipart form.
- `DELETE /api/media?name=song.mp3` deletes a file.

Mutation responses have the form `{"message":"...","error":false}`. Unsupported format
returns 422; a name/current/last-track conflict returns 409; an oversized request returns
413. Path-containing and special names are rejected. Symbolic links are neither included
nor deleted. Browser mutations from a different origin are rejected. There is no
authentication; the panel and API are intended for a trusted local network.

The service needs write access to the music directory. The installer creates
`/var/lib/radio/media` owned by `radio:radio` with mode `0750`.
`StateDirectory=radio` permits writes under `/var/lib/radio` with `ProtectSystem=strict`.

### Stream and status endpoints

Open `http://<host>:8000/radio.mp3` in a player supporting direct MP3 over HTTP.
Replace `<host>` in these examples before running them:

```sh
mpv --no-video 'http://<host>:8000/radio.mp3'
curl 'http://<host>:8000/health'
curl 'http://<host>:8000/status'
```

`GET /radio.mp3` returns 200, `Content-Type: audio/mpeg`, and `Cache-Control: no-store`,
without Content-Length or compression. Frames are flushed regularly and one response
continues across file boundaries. Range is ignored. There is no ICY metadata, even with
`Icy-MetaData: 1`. An exceeded listener limit or unavailable generator returns 503 before audio.

`GET /health` returns 200 and `{"status":"ready"}` while streaming or paused: a pause
does not prevent new listeners. Before readiness or after shutdown it returns 503 and
`{"status":"unavailable"}`.

`GET /status` returns an atomic snapshot without filesystem I/O or blocking the generator:

```json
{"state":"streaming","track":"song.mp3","listeners":1,"tracks":12,"mode":"shuffle","uptimeSeconds":120,"positionSeconds":42.057,"durationSeconds":180.036,"seekRevision":0}
```

`state` describes the generator, not audio at a listener's device. Other states are
`paused` (no listeners), `starting`, and `unavailable`. Before the first listener,
the current track name is empty. Unknown paths return 404. Unsupported methods on the
stream/status endpoints return 405 with `Allow: GET`; HEAD is unsupported too.
The service serves its panel and assets, but not complete original MP3 files.
Direct connections are recommended because proxies can add buffering.

## Timing, buffering, and joining mid-track

Each frame contains 1152 samples and lasts `1152 / 44100` seconds. The generator waits
on an accumulated deadline using Go time.Time's monotonic component, carries fractional
nanoseconds forward, and preserves the timeline across files. Pausing retains read
position, the current frame, and decoder history. Resuming shifts the deadline by the
idle duration without sending a catch-up burst. A new listener receives the normal
20-frame preroll, potentially repeating about 0.52 seconds before the saved position.
Network write time is not added to frame duration. A stall longer than 250 ms rebases
the deadline to the current time and logs a warning, preventing a long catch-up burst.
Such a stall is not continuous playback.

The generator holds one frame being read and a history of 20 complete frames (about
0.522 seconds). On connection, history is atomically added to the listener's queue,
followed by the same live frames everyone else receives. This is preroll rather than
playback from the track's beginning. MPEG-1 main_data_begin is a nine-bit reference
(up to 511 bytes); a supported frame contains at least 379 bytes of main data. Two
preceding frames provide enough reservoir data for subsequent decoding. Initial preroll
frames may sound distorted; 20 frames also allow decoder state to settle. This strategy
has been checked with a short FFmpeg run using reservoir-enabled MP3 files; specific
players and audible playback need separate verification.

Each listener has 74 queued frames plus one being written: **about 1.959 seconds**,
including preroll. Frames are immutable and shared between queues. Queue overflow
disconnects the client, releases the queue, and interrupts the current write with a
deadline. The timeout is renewed per frame; a response-wide WriteTimeout is not used
for the live stream. Request cancellation interrupts a blocked write, and the watcher
exits with the handler. OS/TCP and player buffers are outside the application's queue.

There is no crossfade or gapless guarantee: encoder delay/padding remains in the audio.
Players can have different delays. RSS also depends on the Go runtime and filename
count/length: paths and metadata stay in memory while audio is read from disk. The sparse
index adds one metadata entry per 256 frames. Verify the 64 MB memory target and CPU
headroom on the Pi.

## Cross-compile and install on a Pi

Linux/macOS:

```sh
GOOS=linux GOARCH=arm GOARM=6 CGO_ENABLED=0 \
  go build -trimpath -ldflags='-s -w' -o bin/radio-linux-armv6 ./cmd/radio
```

PowerShell (clear GOOS/GOARCH/GOARM afterward before running local tests):

```powershell
$env:GOOS='linux'; $env:GOARCH='arm'; $env:GOARM='6'; $env:CGO_ENABLED='0'
go build -trimpath -ldflags='-s -w' -o bin/radio-linux-armv6 ./cmd/radio
Remove-Item Env:GOOS,Env:GOARCH,Env:GOARM
```

### Installation and upgrades

The service uses the following filesystem layout:

| Path | Purpose | Owner and mode |
| --- | --- | --- |
| `/opt/radio/` | `radio` executable with embedded panel | `root:root`, directory and executable `0755` |
| `/etc/radio/` | Administrative configuration | `root:root`, `0755` |
| `/etc/radio/radio.env` | systemd environment file | `root:radio`, `0640` |
| `/var/lib/radio/` | Mutable service state | `radio:radio`, `0750` |
| `/var/lib/radio/media/` | MP3 files, panel uploads and deletions | `radio:radio`, `0750`; MP3 files `0640` |
| `/etc/systemd/system/radio-web.service` | Service unit | `root:root`, `0644` |

The current version reads only `RADIO_*` environment variables and does not use
`settings.json`. Future persistent panel settings belong in `/var/lib/radio/settings.json`,
owned by `radio:radio` with mode `0640`. The service never modifies the environment file.
It uses systemd's environment-file format, not a shell script; do not add `export` or commands.

Prepare a staging directory on the build computer (PowerShell). Replace `<user>` and
`<host>` before running the copy command:

```powershell
New-Item -ItemType Directory -Force bin/deploy-stage/music | Out-Null
Copy-Item bin/radio-linux-armv6 bin/deploy-stage/
Copy-Item deploy/install.sh,deploy/radio-web.service,deploy/radio.env.example bin/deploy-stage/
Copy-Item music/*.mp3 bin/deploy-stage/music/
scp -r bin/deploy-stage '<user>@<host>:/tmp/'
```

For upgrades, the staging `music` directory may be empty. On a Pi with 32-bit Linux and
systemd, run:

```sh
sudo sh /tmp/deploy-stage/install.sh /tmp/deploy-stage
systemctl status radio-web.service --no-pager
curl http://localhost:8000/health
journalctl -u radio-web.service -f
```

The installer creates the `radio` account if missing, verifies the unit using
`systemd-analyze verify`, runs `daemon-reload`, enables automatic startup, and restarts
the service. Initial installation needs at least one supported MP3; an empty library
causes an error exit. Validating large files can take around a minute; wait for `/health`
to report ready. Existing administrator configuration and music are preserved. The
previous executable is copied to `/opt/radio/radio.previous`; staged tracks are added
only when their names do not already exist.

The unit reads `/etc/radio/radio.env`, runs without root privileges from `/opt/radio`,
and uses `Restart=on-failure`, `RestartSec=5s`, and `TimeoutStopSec=5s`. Executables and
administrative configuration are read-only to the service; state under `/var/lib/radio`
is writable. For a music directory outside that tree, add `ReadWritePaths=/absolute/path`
with `sudo systemctl edit radio-web.service`, grant the `radio` account access, and run
`sudo systemctl daemon-reload`. A directory under `/home` also requires revisiting
`ProtectHome`. Change the address or port with `sudoedit /etc/radio/radio.env`, then run
`sudo systemctl restart radio-web.service`.

Ports below 1024 require additional configuration. Typically use an unprivileged port
and a reverse proxy with TLS if needed. Logs go to the journal. Back up `/etc/radio` and
`/var/lib/radio`; do not expose the state directory as a static web root. SIGINT/SIGTERM
cancel the generator and close streams and the HTTP server. Players can reconnect to
the same URL after restart; automatic reconnection depends on the player.

## Woodpecker CI

See the [Woodpecker deployment guide](docs/woodpecker.md) for the test/build/deploy
pipeline, required secrets, existing service layout, health checks, and rollback behavior.

## Validation and diagnostics

```sh
go test ./...
go test -race ./...   # supported host with a C compiler; not ARMv6
go vet ./...
go test ./internal/mp3 -fuzz=FuzzReader -fuzztime=30s
```

## References and scope

[Go ARM](https://go.dev/wiki/GoArm) documents GOARM=6 for ARMv6.
The [Raspberry Pi documentation](https://www.raspberrypi.com/documentation/computers/raspberry-pi.html)
and [BCM2835 documentation](https://github.com/raspberrypi/documentation/blob/master/documentation/asciidoc/computers/processors/bcm2835.adoc)
describe the target hardware.
[ID3v2.4](https://id3.org/id3v2.4.0-structure) describes tag sizes and footers;
[The Theory Behind MP3](https://www.mp3-tech.org/programmer/docs/mp3_theory.pdf) covers side
information and the reservoir;
[net/http ResponseController](https://pkg.go.dev/net/http#ResponseController) covers deadlines and flushing.

Outside this version's scope: FLAC/AAC/OGG streaming, transcoding, crossfade, microphone
input, scheduling, a queue-management API, ICY metadata, authentication, public Internet
hosting, and saving playback position to disk.
