# RadioFoundry Scanner

Windows software that listens to a radio running [RadioFoundry](https://radiofoundry.org) firmware, records
each call with its DMR details (radio ID, talkgroup, contact names, talker alias), and uploads it to one or
more [ThinLine Radio](https://github.com/Thinline-Dynamic-Solutions/ThinLineRadio) servers (it also works
with Rdio Scanner, which uses the same upload API).

It's one `rfscanner.exe` with nothing to install. It runs a dashboard in your browser at
<http://127.0.0.1:8095>.

## How it gets the audio and call data

RadioFoundry exposes call data over its **debug link** (the `GET_VIEW` `core` and `dmr_call` sections:
caller and target IDs, group or private call, contact names, talker alias, encryption, emergency, RSSI,
GPS). Decoded audio leaves the radio only as **USRP voice over UDP**, when the radio is a USB network
adapter. Audio over the serial port is designed in the firmware but [not built yet](https://github.com/RadioFoundry/RadioFoundry/blob/main/docs/spec/usb-audio.md),
so the program has two modes:

| Mode | Call data | Audio | Needs |
|---|---|---|---|
| **USB network** (recommended) | debug link over UDP 3334 | the radio's own decoded audio, USRP on UDP 32001 | firmware with `CONFIG_USB_NETWORK` and `CONFIG_NET_USRP` |
| **Serial** | debug link over the COM port | a PC sound card input wired to the radio's speaker or accessory audio | any RadioFoundry firmware with the debug link (on by default) |

In network mode the audio is the vocoder's output, bit for bit, so it's the best quality and needs no
cabling. Serial mode is for firmware without USRP, or radios without USB.

### Getting the radio into USB network mode

On the radio: **Settings > Connections > USB network at start**, or **Tools > USB network** for this
session. Or connect in serial mode and click **Switch radio to USB network** on the dashboard (debug link
RADIO op 25). Windows 11 binds the network adapter by itself; Windows 10 uses the radio's built-in WinNCM
descriptor. The program finds the radio from the adapter's address (the PC gets `13.x.y.z`, the radio
`12.x.y.z`) or you can type its IP.

The program only listens. The one thing it sends on the audio port is a periodic keyup-0 "ping" so the
radio sends its audio to this PC; it never sends keyup 1, so it can't key the transmitter.

## Setup

1. Download `rfscanner.exe` from the [releases](../../releases) (or build it, below) and run it. Windows
   may ask to allow it through the firewall: allow **private networks**, as the radio's audio comes in over
   UDP.
2. In the dashboard, **Settings > Servers**: enter your ThinLine server URL (e.g.
   `https://scanner.example.com`), an upload **API key** from the ThinLine admin panel, and the **System
   ID** the calls belong to. Use **Send test call** to check it (it uploads a 2-second tone to the
   talkgroup you enter).
3. **Settings > Connection**: pick the mode (and in serial mode the COM port and audio input), then
   **Connect**.

With ThinLine's **auto-populate** on for the system, new talkgroups and units appear by themselves,
labeled with the contact names from the radio's codeplug and the callers' talker aliases.

## Upload rules

| Call | Default | Talkgroup on ThinLine |
|---|---|---|
| DMR group call | uploaded | the DMR talkgroup |
| DMR private call | skipped | optional: the target radio's ID, or one fixed talkgroup |
| Encrypted | skipped | |
| FM | uploaded | 90000 + channel number (VFO: 90000 + the frequency's kHz digits), or one fixed talkgroup |
| P25 / NXDN | group calls by talkgroup | optional fallback talkgroup |

The unit's label is the talker alias, or the contact name. Fields sent: `key`, `system`, `systemLabel`,
`site`, `talkgroup`, `talkgroupLabel`, `talkgroupName`, `talkgroupTag`, `talkgroupGroup`, `dateTime`
(Unix ms), `duration`, `frequency`, `sources` (`[{"src":id,"pos":0,"tag":alias}]`), `audio` (WAV, 8 kHz
mono 16-bit), `audioName`, `audioType`.

## Reliability

- Every upload is written to a spool folder first and deleted only when the server accepts it. Network or
  server outages are retried (5 s up to every 10 min, for 24 h); uploads left over when the program
  closed are sent at the next start. Rejected uploads (bad key, missing system) go to `spool\failed`, and
  **Retry failed uploads** sends them again.
- With **Keep copies** on, every call is also saved as WAV + JSON under `recordings\<date>\`.
- The link reconnects by itself if the radio is unplugged or rebooted.

Settings, the log, the spool and recordings live in `%APPDATA%\RadioFoundryScanner`.

## Command line

```
rfscanner.exe [-config path] [-listen 127.0.0.1:8095] [-no-browser] [-version]
```

`-listen 0.0.0.0:8095` serves the dashboard to your LAN. It has no login and shows your API keys, so only
do that on a network you trust.

## Building

Go 1.22 or later, standard library only:

```
GOOS=windows GOARCH=amd64 go build -ldflags "-s -w" -o rfscanner.exe ./cmd/rfscanner
go test ./...
```

GitHub Actions builds `rfscanner.exe` on every push (see the workflow's artifacts) and attaches it to a
release when you push a `v*` tag.

### Testing without a radio

`tools/radiosim` imitates a RadioFoundry radio (debug link + USRP audio, or a serial pty on Linux) playing
a script of calls; `tools/fakethinline` is a stand-in upload endpoint with ThinLine's validation rules.

```
go run ./tools/fakethinline -key test-key &
go run ./tools/radiosim -addr 127.0.0.2 &
go run ./cmd/rfscanner      # radio IP 127.0.0.2, server http://127.0.0.1:3000, key test-key
```

## Layout

| Path | What |
|---|---|
| `internal/debuglink` | RadioFoundry debug link framing (CRC-16/CCITT-FALSE) and client |
| `internal/transport` | COM ports (Win32), the UDP 3334 stream, finding the radio |
| `internal/usrp` | USRP audio receiver |
| `internal/audio` | sound card capture (winmm) for serial mode |
| `internal/radio` | polling the radio's state and call data |
| `internal/recorder` | cutting audio into calls and attaching metadata |
| `internal/thinline` | ThinLine `/api/call-upload` client |
| `internal/app` | the connection, talkgroup mapping, the upload spool |
| `internal/web` | the dashboard |

## Limits

- One radio per running copy (run more copies with different `-config` and `-listen` for more radios;
  only one can use UDP 32001 at a time, so additional radios need serial mode).
- The USRP wire format follows RadioFoundry's implementation (big-endian header, little-endian samples).
  RadioFoundry notes it's still to be confirmed against a live AllStar node.
- Serial-mode audio capture uses the Windows waveIn API; device names are cut to 31 characters by Windows.

MIT licensed.
