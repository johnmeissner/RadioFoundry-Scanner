# RadioFoundry Scanner

Windows software that listens to a radio running [RadioFoundry](https://radiofoundry.org) firmware, records
each call with its DMR details (radio ID, talkgroup, contact names, talker alias), and uploads it to one or
more [ThinLine Radio](https://github.com/Thinline-Dynamic-Solutions/ThinLineRadio) servers (it also works
with Rdio Scanner, which uses the same upload API).

It's one `rfscanner.exe` with nothing to install. It runs a dashboard at <http://127.0.0.1:8095>. It never
opens a browser by itself: double-click its tray icon, or go to that address.

## How it gets the audio and call data

RadioFoundry exposes call data over its **debug link** (the `GET_VIEW` `core` and `dmr_call` sections:
caller and target IDs, group or private call, contact names, talker alias, encryption, emergency, RSSI,
GPS). Decoded audio leaves the radio only as **USRP voice over UDP**, when the radio is a USB network
adapter. Audio over the serial port is designed in the firmware but [not built yet](https://github.com/RadioFoundry/RadioFoundry/blob/main/docs/spec/usb-audio.md),
so the program has three modes:

| Mode | Call data | Audio | Needs |
|---|---|---|---|
| **USB network** | debug link over UDP 3334 | the radio's own decoded audio, USRP on UDP 32001 | USB radio, firmware with `CONFIG_USB_NETWORK` and `CONFIG_NET_USRP` |
| **MMDVM hotspot** | decoded from the DMR bursts (link control, embedded LC, talker alias) | decoded on the PC from the bursts (AMBE+2) | firmware with the hotspot (on by default); serial port or USB network |
| **Serial** | debug link over the COM port | a PC sound card input wired to the radio's speaker or accessory audio | any RadioFoundry firmware with the debug link (on by default) |

In USB network mode the audio is the radio's vocoder output. In MMDVM hotspot mode the radio passes every DMR
burst it hears and this program decodes the voice itself, so it works on radios without USB audio, such as the
**DM-32UV** on its programming cable, with no audio wiring. Serial mode also covers FM, with an audio cable.

### MMDVM hotspot mode (DM-32UV and other radios without USB audio)

The radio runs as a **receive-only** MMDVM modem: the program sends GET_VERSION, SET_FREQ (RX = TX),
SET_CONFIG (simplex, DMR, the color code), SET_MODE DMR and then GET_STATUS every 250 ms. It never sends DMR
data, CW ID or anything else the radio would transmit.

- **Frequency and color code** default to the radio's current channel (read over the debug link before the
  hotspot starts); set them under Settings > Connection to listen elsewhere.
- **Per call:** caller and target IDs, group or private call, encryption and emergency flags from the voice
  header (BPTC(196,96), RS(12,9)); talker alias from the embedded link control; late-entry calls get their IDs
  from the embedded LC or the terminator; caller names come from the radio's DMR ID database (debug link IDDB,
  which the radio answers between hotspot frames).
- **Voice** is decoded with a Go port of mbelib's AMBE+2 decoder, checked to match mbelib's output
  (`THIRD_PARTY.md`).
- DM-32UV: connect the programming cable, pick its COM port. The radio's screen shows hotspot mode while the
  program is connected and returns to normal about 20 s after it disconnects.
- **DMR data in the log** (Settings > Connection > DMR data log): text messages (ETSI short data, UDT, ETSI IP
  text on UDP 5016, Motorola TMS on UDP 4007; rate 1/2, 3/4 and 1 blocks, confirmed or not), call alerts, radio
  checks, emergency alarms, private call requests, GPS positions sent during voice calls, NMEA and LRRP location
  reports, ARS registrations. "Messages" logs what people send; "Everything" adds preambles, ACKs, registrations
  and other signaling. A packet whose blocks arrived damaged is logged as damaged.
  Example: `DMR: text message 3123456 -> 3987654: "Net tonight at 8 on TG 3100"`.
- **Broken transmissions**: a call stays one call through a fade of up to 2 s (Settings > Recording > DMR fades):
  the bursts lost in it become silence of the same length, so the recording keeps real time; voice frames too
  damaged to correct are concealed by the decoder (it repeats the last good sound briefly, then mutes). The call
  line in the log says how much was bridged, e.g. `[1 fade(s) bridged, 1.0s, 3 damaged voice frames concealed]`.
  If the voice that comes back is from someone else, it's a new call. In USB network and serial modes the same
  setting joins a DMR call that drops and resumes with the same caller and target.
- Both timeslots: a hotspot hears both slots of a repeater output, but standard MMDVM simplex passes up one
  call at a time, all labeled slot 2. Firmware with RadioFoundry's both-slots uplink (description ending in
  `SLOTS1`; the `dual-slot-uplink` branch of [the firmware fork](https://github.com/johnmeissner/RadioFoundry/tree/dual-slot-uplink))
  sends slot 1 apart. The scanner turns that on when the radio offers it: calls on TS1 and TS2 are recorded and
  uploaded separately, even when they overlap, and the log and call list show the slot. The log says which way it
  runs at connect. The request (MMDVM command `D7`) only chooses how received bursts are labeled, and the
  transmit guard allows nothing else.
- Limits: DMR only (no FM in this mode).
  Talkgroup names from the codeplug aren't available in this mode (ThinLine labels new talkgroups "TG n").

### Getting the radio into USB network mode

On the radio: **Settings > Connections > USB network at start**, or **Tools > USB network** for this
session. Or connect in serial mode and click **Switch radio to USB network** on the dashboard (debug link
RADIO op 25). Windows 11 binds the network adapter by itself; Windows 10 uses the radio's built-in WinNCM
descriptor. The program finds the radio from the adapter's address (the PC gets `13.x.y.z`, the radio
`12.x.y.z`) or you can type its IP.

The program only listens. The one thing it sends on the audio port is a periodic keyup-0 "ping" so the
radio sends its audio to this PC; it never sends keyup 1, so it can't key the transmitter.

## Making transmission impossible

Three independent layers, each enough on its own in normal use:

1. **The program never asks to transmit.** It sends no DMR data, CW ID, PTT, key presses or USRP keyup 1.
2. **A command filter** (`internal/txguard`) sits on the radio port and refuses, before the wire, every
   command not on a short allowlist: MMDVM GET_VERSION, GET_STATUS, SET_CONFIG, SET_MODE (idle / DMR), SET_FREQ;
   debug link PING, VERSION, GET_VIEW, IDDB and three RADIO operations (TX limit "block", TX inhibit on, USB
   mode switch). A bug elsewhere in the program can't get a transmit command through; refusals are logged and
   counted on the dashboard.
3. **The radio's own lock**, set on every connect and read back before anything else runs:
   - the **test TX limit "block"** (debug link RADIO op 35). RadioFoundry checks it wherever it keys the
     transmitter: PTT, DMR replies, roaming probes, APRS, the hotspot, CW ID. It lives in RAM, so a power cycle
     clears it; the program checks it while connected and puts it back if the radio restarted.
   - optionally the **saved TX inhibit** (RADIO op 24, setting 5): the same hold, kept after power off, so the
     radio stays receive-only even away from the PC, side key included. RadioFoundry's menus have no switch for
     it; **Release saved TX inhibit** on the dashboard clears it.

   If neither can be verified the program refuses to connect (Settings > Connection can allow it).

Beyond software: firmware locks can't cover a radio running other firmware. For a radio that must never
transmit, keep it on RadioFoundry with the saved TX inhibit on and receive-only channels in the codeplug. Don't
pull the antenna as a safeguard: if a radio does key up without an antenna, its power amplifier can be damaged; a
dummy load is the safe way to bench-test.

## Setup

1. Download `rfscanner.exe` from the [latest release](../../releases/latest) (or build it, below) and run it. Windows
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

Uploaded files are named the way SDRTrunk names its Rdio Scanner / ThinLine uploads: the call's local start time
as `yyyyMMdd_HHmmss.SSS`, e.g. `20261129_220913.512.wav`. Local copies keep descriptive names
(`20261130_042231_TG3100_SRC3123456.wav`).

## Reliability

- Every upload is written to a spool folder first and deleted only when the server accepts it. Network or
  server outages are retried (5 s up to every 10 min, for 24 h); uploads left over when the program
  closed are sent at the next start. Rejected uploads (bad key, missing system) go to `spool\failed`, and
  **Retry failed uploads** sends them again.
- With **Keep copies** on, every call is also saved as WAV + JSON under `recordings\<date>\`.
- The link reconnects by itself if the radio is unplugged or rebooted.

Settings, the log, the spool and recordings live in `%APPDATA%\RadioFoundryScanner`.

## Remote access

The dashboard listens on every network interface (port 8095) so you can run the radio from another computer or
your phone, over your LAN or a VPN such as NetBird or WireGuard.

- **Password.** Other devices must log in; until a password is set (Settings > Remote, on the PC itself) they get
  only the login page and can't log in. The PC itself (127.0.0.1) doesn't need the password unless you untick
  that. Passwords are stored as PBKDF2-SHA256 hashes; five wrong tries from one address lock it out for a while.
  Sessions last 30 days; changing the password ends them all.
- **API keys never leave the PC.** The browser sees them masked; saving the form keeps the stored key.
- **HTTPS.** Tick HTTPS under Settings > Remote. By default the dashboard uses the **newest valid Let's Encrypt
  certificate already on the PC**: from the Windows certificate store (`LocalMachine\WebHosting`,
  `LocalMachine\My`, `CurrentUser\My`, where win-acme and Certify The Web put them), or certbot's
  `/etc/letsencrypt/live` on Linux. The private key stays in the store: Windows makes the signatures, so
  non-exportable keys work. Renewals are picked up within 6 hours, without a restart. Set **Domain** to choose
  among several certificates. Open the dashboard by the certificate's name (e.g. `https://scanner.example.com:8095`):
  by IP address the browser will warn about the name. With no usable Let's Encrypt certificate, or with
  "Self-signed" chosen, the program makes its own.
  - A key in `LocalMachine` is readable only by administrators, SYSTEM and the account that created it: use
    **Start at boot** (runs as SYSTEM), or give your account read access: `certlm.msc` > the certificate > All
    Tasks > Manage Private Keys. Keys kept by the older CryptoAPI providers (common for RSA from win-acme and
    IIS) are opened through CNG's software key storage provider.
  - When a certificate isn't used, Settings > Remote says which ones were found and why each was skipped.
- Windows asks whether to let the program through the firewall the first time: allow the networks you'll use.
- To keep it on this PC only, untick "allow access from other devices".

## Tray icon, starting at boot, staying awake

`rfscanner.exe` is a windowed program: it shows an icon in the notification area (double-click: open the
dashboard; right-click: open, connect / disconnect, exit; the tooltip shows the link and the call being heard).
Starting it again while it runs does nothing (the running copy carries on). It never opens a browser by itself;
`-open-browser` makes it open the dashboard at start.

Settings > Connection:

- **Start at boot**: a scheduled task (`RadioFoundry Scanner`, Task Scheduler) starts it at boot as SYSTEM,
  before anyone logs in, with your settings file. Windows asks for administrator permission once. The task has no
  time limit (Task Scheduler stops tasks after 3 days by default), runs on battery, and is restarted if it fails.
  Running as SYSTEM, it can read Let's Encrypt keys kept for the machine. When you log in, a tray icon joins the
  copy started at boot (its Exit stops that copy until the next boot). Serial mode's sound card capture may not
  work at boot, before a user session; USB network and MMDVM hotspot modes do.
- **Start at logon**: starts with your logon, tray icon only.
- **Keep this PC from sleeping** (on by default): a sleeping PC stops listening.

Turning either start option on removes Windows' "downloaded from the internet" mark from the exe, which can
otherwise hold an unattended start at a security prompt.

The log is `%APPDATA%\RadioFoundryScanner\rfscanner.log`; started from a command prompt it also prints there.

## Command line

```
rfscanner.exe [-config path] [-listen 0.0.0.0:8095] [-open-browser] [-no-tray] [-service] [-version]
```

## Building

Go 1.22 or later, standard library only:

```
GOOS=windows GOARCH=amd64 go build -ldflags "-s -w -H windowsgui" -o rfscanner.exe ./cmd/rfscanner
go test ./...
```

GitHub Actions builds `rfscanner.exe` (and an ARM64 build) on every push to `main`. The version is in `VERSION`:
when it names a version that hasn't been released yet, the build is published as release `v<VERSION>` with the exes
and their SHA-256 sums; bump `VERSION` to release. Downloads: [releases](../../releases/latest).

### Testing without a radio

`tools/radiosim` imitates a RadioFoundry radio (debug link + USRP audio, or a serial pty on Linux; with
`-mmdvm`, an MMDVM hotspot sending real DMR bursts with AMBE+2 voice, talker alias and ID lookups) playing a
script of calls; `tools/fakethinline` is a stand-in upload endpoint with ThinLine's validation rules.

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
| `internal/mmdvm` | the receive-only MMDVM hotspot session and the call tracker |
| `internal/dmr` | DMR bursts: voice frames, link control, embedded LC, talker alias |
| `internal/ambe` | AMBE+2 voice decoder (port of mbelib) |
| `internal/recorder` | cutting audio into calls and attaching metadata |
| `internal/thinline` | ThinLine `/api/call-upload` client |
| `internal/txguard` | the command allowlist on the radio port |
| `internal/app` | the connection, talkgroup mapping, the upload spool |
| `internal/web` | the dashboard, login, HTTPS |
| `internal/desktop` | tray icon, start with Windows, error boxes (Win32) |
| `internal/certstore` | finding the newest Let's Encrypt certificate (Windows store via CNG, certbot) |

## Limits

- One radio per running copy (run more copies with different `-config` and `-listen` for more radios;
  only one can use UDP 32001 at a time, so additional radios need serial mode).
- The USRP wire format follows RadioFoundry's implementation (big-endian header, little-endian samples).
  RadioFoundry notes it's still to be confirmed against a live AllStar node.
- Serial-mode audio capture uses the Windows waveIn API; device names are cut to 31 characters by Windows.

MIT licensed. The AMBE+2 decoder is ported from mbelib and the DMR interleave table is from DSD, both ISC
licensed; see `THIRD_PARTY.md`.
