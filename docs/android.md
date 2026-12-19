# Android client

Package and application ID `com.desklink.client`; minimum SDK 31, target SDK
35, built for the Galaxy Tab S9 (Snapdragon 8 Gen 2, hardware AV1 and HEVC
Main10 decoding). The APK from `make apk` is `bin/desklink.apk`, signed with
the local debug key.

## Connecting

The tablet pairs only by scanning the QR code that `desklinkd pair` shows
(address, port, PIN, certificate fingerprint and the host's other
addresses). The app pins that fingerprint for the whole exchange, so only the
desktop that showed the code can take part. There is no typed-PIN pairing:
without a pinned certificate, whoever answered could take the client's proof,
test all 10⁶ PINs offline (the PIN only feeds a key derivation it can
recompute) and then pair with the real desktop. A code without a well-formed
fingerprint (64 hex digits) is refused with its own message, and
`ControlClient.pair` refuses to run without a pinned fingerprint. **Scan
QR**, **Pair** or **Pair again** on a host, and **Pair** on a host found
on the network all open the scanner. The code decides which host it
pairs (`planPairing`): the saved host with the code's certificate (the same
machine on any network), else the host whose Pair was tapped, else a saved
host at the code's address and port, else a new host named after the
announcement it was found by. The code's certificate always wins; when the
host found on the network announced another one, or the chosen host had
another one pinned, the result message says so, and the paired host
becomes the one the main page shows. **Add host** saves an address only,
for the health check; pairing it still needs the QR code.

A host is one machine, recognised by its certificate fingerprint, with the
address that answered last and up to seven others (`HostProfile.addresses`,
newest first, `MAX_ADDRESSES` = 8 in all): those in the pairing QR code, in
every `/health` answer of a paired host, and those mDNS announces once they
answered. Unspecified, loopback, multicast and broadcast IP literals are
never kept or probed. The health check and Connect ask every address for
`/health` at once with the pinned certificate and use the first that answers,
so a LAN address beats a VPN one, and the winner becomes the host's main
address. An address where the session got the WebSocket but no UDP datagram
(HTTPS gets through but a firewall drops UDP) is used by its reconnects only
when no other address answers (`AddressChoice`). An unpaired host has no certificate from a QR code to pin, so for
it only the address that answered is kept, not the addresses or MAC its
`/health` reports. Entries with the same fingerprint (a machine paired on
two networks) are merged into one at startup and after pairing: the oldest
entry survives with its name and remembered levels and takes the new
pairing, MAC and address. While the main page is shown, NSD browses for
`_desklink._tcp`. Anyone on the network can announce any name and
fingerprint, so an announcement proves nothing: a paired host announced at a
new address gets that address only once it answers `/health` there, on the
saved port, with the pinned certificate; an unknown one appears under **Nearby**
with a Pair button that opens the scanner, until NSD has
reported it lost on every network it was found on. Wake-on-LAN sends towards
every address and fails only when no packet could be sent. **Forget** asks
for confirmation, then asks a paired host to forget this tablet (`DELETE
/pair`, up to 8 s) and removes the host here whether or not it answered. Only a 200 confirms the removal: the host answers
401 both for a device it no longer knows and for a token it rejects (its
clock moved, say). After a 401, as when the host did not answer, the message
says only this tablet's profile was removed and which `desklinkd peers
remove` to run on the host.

`AppViewModel` owns the host profiles (`HostStore`, SharedPreferences, peer key
wrapped by an AES-GCM Keystore key), each host's settings (below) and the
running `StreamSession`. A session calls `/health`, stamps a bearer token with the
host's time, opens the WebSocket, sends `hello` on the socket whose open
callback fired, and on `session` derives the media keys and starts
`UdpTransport`. The stream shows only once the first authenticated datagram
from the host arrives, which takes about one round trip because the host
echoes the client's first keepalive at once. If none arrives within 5 s, a
first connection ends with a message that a firewall or VPN may be blocking
UDP, instead of showing a blank stream. The decoder exists while both the
session description and the `SurfaceView` surface are available, and it is
rebuilt when the size or codec changes.

Presets (`StreamPreset`, with a line under the chooser explaining the
selected one): Auto (the default) asks for QP 12 at 120 fps and lets the
host lower the frame rate, then the quantizer, and the size only as a last
resort (docs/desktop.md); Sharp asks for the same with `fixed`, so the host
never changes it; Crisp QP 18 at 120 fps, Balanced QP 20 at 60 fps, Office
Saver QP 24 at 60 fps. Auto stays the default for new installs too: on a
clean link it streams exactly what Sharp does (the same size, rate and
quantizer, so the same bytes and text), and on a poor one it gets softer
where Sharp stalls. Every preset streams at the stream view's size in
physical pixels (`streamSizeFor`: the full screen with the system bars
hidden, each side made even and within 320 to 4096), so the picture reaches
the screen pixel for pixel: 2560×1600 on the
Tab S9, 1920×1200 when Samsung's power saving switches it to FHD+, 1600×2560
in portrait. The size comes from the stream screen's layout, or from the
window's bounds (`MainActivity.reportWindowSize`) if the hello goes out
before that. With Auto the app remembers the level per host and network (its kind,
VPN, Wi-Fi, LAN or cellular, plus its default gateway, so home and office
Wi-Fi differ without the location permission an SSID needs; hence
`ACCESS_NETWORK_STATE`) by its size and frame rate, and starts the next
session there (a level saved before networks were told apart by gateway
serves until the network has its own). It remembers at most one level below
the top (`levelToRemember`), which keeps the full size, so one bad moment
does not blur every later session; the host applies the same limit to a
lower level an older version saved. The stats panel shows the level, such
as "Auto 2/5 · QP 12".
Clipboard text over 256 KB is not sent, since the host would refuse it. The
codec defaults to AV1 when the device has a hardware AV1 decoder; a host
whose saved choice is AV1 gets HEVC on a tablet without one
(`AppViewModel.codecOf`).

### Settings per computer

Every saved host keeps its own settings (`HostSettings`, stored as JSON
under `settings:<profile id>` by `HostStore`): Quality, Codec, Screen,
Desk Sound, Sharp Colour, Exact Text, Touch, Trackpad speed and Scroll speed,
the own screen's Scale, Keep awake, Lock the desk, Tablet Mic, Primary screen and
Screens Off. So the office desk can mirror at Balanced while the home
PC gets the tablet's own screen at Auto. Only Fingerprint or PIN to
connect, the keyboard shortcuts service, the stats overlay and the HUD
pill's place belong to the tablet and stay the same for every host. A
session starts with its host's settings, and each change in its HUD
applies at once and is saved for that host, so the next session starts
where this one left off (HUD, below).

A host saved before settings were kept per computer has none of its own
and reads the values every host shared then, from the old keys
(`preset`, `screen`, `play_audio` and so on), which nothing writes any
more; so nothing changes for the user until they change a setting, which
saves the host's own copy. A newly added or paired host starts with a copy
of the settings of the host last chosen on the main page
(`HostStore.startSettings` from `selectedHost`), or the shared values for
a first host. A host that is forgotten, or folded into an older entry of
the same machine, loses its settings. A value this version does not know,
such as a preset added later and then rolled back, falls back to that
setting's default without losing the others (`HostSettings.Storage`,
`coerceInputValues`).

Primary screen and Screens Off are remembered too and go out in every
`hello` as `primary` and `desk_off`: a computer where the tablet is an
extra monitor at the desk keeps GNOME's top bar on the desk, and one where
the desk's screens were turned off has them turned off again as the next
session starts, mirroring or not.

While the network the tablet's data crosses is metered (mobile data, a
phone's hotspot; `NET_CAPABILITY_NOT_METERED` absent), the main page
shows a slim banner under its top bar with what a
stream costs, from the host's measurements in docs/desktop.md: at QP 12
(Auto and Sharp) about 7 MB a minute of desktop work (6.7 MB measured at
60 fps, some 400 MB an hour), about 0.2 MB a minute on a still screen
(26 kbit/s), and the desktop's sound about 1 MB a minute (128 kbit/s). The
app watches the best network that is not a VPN
(`registerBestMatchingNetworkCallback` with `NET_CAPABILITY_NOT_VPN`), the
one a VPN's packets cross: a VPN app that never calls `setMetered(false)`
counts as metered even on Wi-Fi.

**Connect** shows Wake when needed, then Reach, Start the picture and
First frame. Each completed row shows how long it took, and Reach also
shows the address that answered. The picture stage ends when authenticated
UDP arrives. The page stays up until the decoder or the Sharp Colour
renderer submits its first frame to the surface. If media arrives but no
frame follows within 15 seconds, the app ends the session. Failures stay
on their stage with instructions and a **Try again** button. **Cancel**
stops the connection.

### Main page

The main page is for picking a computer and connecting (`HostsScreen`);
each computer's settings and the tablet's own have pages of their own
(below). In landscape it is a list and a detail, as docs/design.md draws
it. On the left, under 48 dp of air, the big title "DeskLink" says the
state ("1 of 2 computers online"); the saved hosts follow as 64 dp rows,
each a status dot, the name as the computer reports it and a short status,
with the selected one on Blue Tint (`AppViewModel.selectHost`, remembered,
else the first); unpaired hosts found on the network follow under
**Nearby**, a tap scanning the code; at the bottom sit **+ Add computer**,
which opens Pair Your Computer (below), with a spinner while a pairing
runs, and the gear for the tablet's settings.

The short status is "Online · 12 ms" (how long `/health` took to answer,
the TLS handshake included, so it reads as a comparison of addresses
rather than a round trip), "Asleep · Connect wakes it" with a grey dot when
no address answered and the MAC is known, "Did not answer", "desklinkd is
not running" or "Did not wake up" with a red one, "Waking up…" in yellow
and "Checking…" in grey, with "not paired" after it for an unpaired host.
`HostHealth.Offline` keeps why (`Why`: no answer, refused, not woken), how
many addresses were tried and the one that refused.

On the right is the selected host: its name in Title, the dot and status,
the advice to update desklinkd or the app when the protocol versions
differ, the metered network's note on Blue Tint ("Metered network: a
session uses about 400 MB an hour"; a tap shows the measurements), and,
for a paired host that failed rather than sleeps, a red banner with what
failed and what to check ("cm did not answer. It did not reply on any of
its 3 addresses. Check that it is on, and on the same network or VPN as
this tablet."; for a refusal the address and how to start desklinkd). Its
settings for the next session follow on two white cards, each saved for
that host as it changes: **Screen** as Auto, Second Desk and Mirror
segments and **Quality** as "Auto ›" with the preset in a few words under
it ("Adapts to the connection"), the menu listing every preset with its
explanation; then **Desk Sound**, **Exact Text** (disabled with "Needs
Sharp Colour" while that is off) and **Screens Off** ("Turns the desk's
monitors off", in every Screen mode). **All settings ›** opens the host's
settings page. At the
bottom is the page's one main action, full width: **Connect**, which wakes
a host that does not answer, **Try again** after a failure, or **Pair**
for an unpaired host; beside it **⋯** holds the less common actions:
**Check**, **Test connection**, **Wake** (while the host does not answer
and its MAC is known), **Pair again**, **Settings** (the host's settings
page), **Details** (a dialog with the full status, desklinkd's version, the
address with the port when it is not 9443, and the certificate's first 16
hex digits) and, apart and in red, **Forget**, which asks first in a dialog
with Cancel outlined and Forget filled in red. Menus are cards with a 1 dp
edge instead of a shadow.

In portrait the list alone fills the page, the big title in the top third:
each host is a card with its dot, name, status and its one action,
**Connect**, **Wake** while it sleeps or **Pair** before it is paired, and
a tap on the card opens the host's own page; Nearby, Add computer and the
gear follow as in landscape.

Before 0.59 this page held everything: the hosts as a list and the chosen
host's details beside them, the details' actions as a row of text buttons,
and under a "Settings for every computer" line every setting, in two
columns. The settings looked like the chosen host's, Connect was one small
button among some thirty controls, and Forget sat in a row with Check.
Until settings were kept per computer, a row above the cards held Quality,
Screen and Sound for whichever host the next session connected to. From 0.59 to 0.65 each host had a card, as many to a row
as fit, with its next session's choices behind a one-line summary ("Auto ·
Own screen · Sound on") and Connect on every card.

**Pair Your Computer** (`PairScreen`) is the first start, without saved
hosts, and where Add host leads. Its big title sits under 48 dp of air,
with "No computers yet" on the first start, and three numbered steps on
cards follow: Install desklinkd, with the `dnf install` command in a
terminal block; Show the code, with `desklinkd pair`; and Scan it, with
**Scan code**. The unpaired hosts found on this network follow under
"Found on this network", each with Pair, and last **Add by address** with
a line on when it is needed. On the first start a gear opens the tablet's
settings; from the main page "‹ DeskLink" goes back, and so does a pairing
that adds a host.

### Settings pages

A computer's own page (`HostSettingsScreen`) opens from **All settings ›**
or **Settings** in ⋯ on the main page, and from a tap on a computer's card
in portrait. "‹ DeskLink" goes back above the big title, which is the
computer's name, and its settings follow on white cards in the order a
session meets them. **When I Connect**: Screen as Auto, Second Desk and
Mirror segments with the chosen mode's explanation, Quality ("Auto ›" with
the preset in a few words), Screens Off, Desk Sound and Tablet Mic, which
asks for the permission the first time as the HUD does. **Second Desk**,
left out while the computer mirrors: Scale with − and + in 25 % steps and ✓
at 100 % and 200 %, and Primary screen. **Picture**: Codec, AV1 or HEVC, AV1
disabled with a line saying why without a hardware decoder; Sharp Colour;
Exact Text, disabled with "Needs Sharp Colour" while that is off. **Input**:
Touch, Tap to click or Trackpad; Trackpad speed, only in trackpad mode;
Scroll speed. **When I Leave**: Lock the desk and Keep it awake.
**Connection**: the addresses it is tried at, Wake-on-LAN (ready with the
MAC desklinkd reported, or not known yet), **Test connection ›**, and last,
in red, **Forget cm**, which asks first. A host forgotten while its page is
open takes the page with it.

The gear opens the tablet's own settings, the same for every computer, as
white cards under "Settings": **Security** (Fingerprint or PIN to connect,
disabled with a line saying why without a screen lock), **Input**
(Keyboard shortcuts with its state, a tap opening the service's page in
Android's accessibility settings) and **About** (**About DeskLink** with
the version, and **Share logs**). The keyboard shortcuts service and the
screen lock are read again whenever the app comes back, since the user
changes them in Android's settings.

**About** (`AboutScreen`) shows the icon as the launcher draws it (the
adaptive icon's two layers cropped to their safe zone), "DeskLink" with the
version and "Free software, MIT licence", a card saying in a few plain
sentences that DeskLink has no account, no cloud relay and no telemetry and
inviting the reader to read the code, change it and give it away, then
**Source code** (the repository in the browser), **Share logs** and
**Fonts**, which shows the bundled fonts' SIL Open Font Licence texts.

These pages and a computer's own page are at most 640 dp wide, in one
column, with "‹ DeskLink" (or "‹ Settings" on About) above the big title;
Android's back gesture returns too. Each row is a title, at most a short
line under it, and its control on the right; a row that opens something
ends in ›.

The main page is `HostsScreen`, a composable of `HostsUiState` and
`HostsActions` only; a host's settings page is `HostSettingsScreen` with
`HostSettingsUiState` and `HostSettingsActions`, bound to `AppViewModel` by
`HostSettingsRoute`; the tablet's settings page is `SettingsScreen` with
`SettingsUiState` and `SettingsActions` (`SettingsPanel` lays out the
groups). `HomeScreen` in `ConnectScreen.kt` binds the main page and the
tablet's settings to `AppViewModel`, shows one of the three pages, and
holds the dialogs. `make screenshots` renders them, the stats overlay and
the HUD with made-up state on the JVM (Robolectric's native graphics and
Roborazzi, 2560×1600 at 340 dpi, in `DeskLinkTheme`) into `bin/screenshots`; `make
android-check` leaves these tests out and nothing compares the images.

The pages follow the system's light or dark theme (`DeskLinkTheme` in
`Theme.kt`, also used by the share screen) with the design's own colours
(docs/design.md, Foundations), not the wallpaper's: `DeskTheme.colors`
holds its roles (Blue, Blue Ink, Blue Tint, Page, Card, Line, Text, Muted
text, Terminal, the status dots and red), and Material's colour scheme is
filled from them, so cards are white on the warm grey page without a tint.
The HUD uses the dark set in both themes. Type is Montserrat Medium for
titles, names, labels and numbers (tabular figures), Noto Sans for running
text and Noto Sans Mono for commands, bundled in `res/font` from Fedora's
font packages with their SIL Open Font Licence texts in
`assets/licences`; every shape has the one 18 dp radius. `PrimaryButton`
(Blue Ink with its gradient), `QuietButton` (Cancel) and `DangerButton`
(red, for what cannot be undone) replace Material's pill buttons. The
status and navigation bars' icons follow the theme: dark on the light
theme, light on the dark one and over the stream. The window's own theme
is a dark one, so without this the clock and icons were white on the light
pages. `ThemeTest` checks the three cases and the page after a session.

## Video

`HardwareDecoder` picks a hardware decoder for the MIME type, preferring one
that advertises `FEATURE_LowLatency`, and configures `KEY_LOW_LATENCY = 1`,
`KEY_OPERATING_RATE = 120`, realtime priority, an 8 MB input buffer and
Qualcomm's `vendor.qti-ext-dec-low-latency.enable`. When `configure` or
`start` throws, it releases that codec and tries again with fewer of these
options (`DecoderSetup`): without the vendor key, then also without
`KEY_LOW_LATENCY`, then also without operating rate and priority; only when
the last fails does the decoder fail to start. The log names each refused
setup, and the stats overlay the options the decoder went without. A codec
error saying the hardware is taken (`ERROR_INSUFFICIENT_RESOURCE`,
`ERROR_RECLAIMED`) drops no option, since none explains it: the session
releases the renderer, leaves Sharp Colour on and tries again after a
second, which counts towards the rebuild limit below, as when a hung
codec's release outlasts the 1 s the session waits for it. It runs
in asynchronous mode on its own thread and renders each output buffer as
soon as it is ready. The refresh rate the panel runs at is under Panel rate
below.

The video is laid out on whole physical pixels (`videoRect`, the
`placeVideo` layout modifier): centred and as large as fits without changing
its shape, except that a stream that fits and would grow by less than 5 %
(`SNAP_GROWTH`) keeps its own size with a thin border, since resampling
blurs text and a few percent gains nothing. A stream of the view's size
therefore lands at 0,0 at 1:1. The input view covers exactly the same
rectangle, so touches, the S-Pen and an uncaptured mouse map onto the frame
as before. The activity uses `adjustNothing`: the soft keyboard covers the
bottom of the video instead of resizing or panning the window, so the video
neither moves nor scales while typing, and the modifier bar sits above the
keyboard through the IME insets (`imePadding`, reported on Android 11 and
later whatever the soft input mode).

`FrameAssembler` (in `UdpTransport.kt`) reassembles fragments and releases
frames strictly in frame order. When the expected frame is still incomplete
and the newest frame is two IDs ahead, it counts the frame as lost, stops
releasing frames until a complete keyframe arrives, and the transport sends a
telemetry report with `NeedIDR = 1` at once. The decoder is never flushed, so
recovery costs about one round trip plus the keyframe's transmission. A
partial frame keeps one parity record per group, indexed by group, and
ignores a repeat; the first record fixes the frame's stride, and a record
with another stride is ignored. A fragment or parity record that arrives
checks only its own group, counting the missing members before it rebuilds
any payload, so recovering one fragment of a keyframe costs about as much as
receiving it whole (as on the laptop, `client.FrameAssembler`). The frames it
skips to reach the keyframe count as lost frames, and each start of a wait
for a keyframe (a lost frame, a decoder that asks, a new decoder) as a
keyframe request; both are totals for the session, across reconnects
(`MediaCounters`), in the stats overlay.

`UdpTransport` receives on a thread of its own, `desklink-receive`, at Java's
highest priority, which ART runs at `THREAD_PRIORITY_URGENT_DISPLAY` (nice
−8): every frame passes through it on its way to the decoder, so the UI,
coroutines on the shared pools and the garbage collector's helpers must not
delay it. It ranks above the decoder thread it feeds (`THREAD_PRIORITY_DISPLAY`)
and below the audio priorities, since it does far more work per packet
(decryption, parity rebuilds) than a thread at audio priority should.
Whether this shortens the delay on the Tab S9 has not been measured.

Before a datagram counts for anything, `UdpTransport` checks its sequence
number against a replay window, the same as the host's (`ReplayWindow`): a
number already seen, or 1024 or more behind the newest, is dropped. So a
duplicated or replayed datagram cannot skew loss, the clock estimate or the
receive deadline, and cannot feed the assembler twice.

A transient codec error asks for a keyframe. Any other error, or a codec that
rejects input, marks the decoder failed, and the session replaces it with a new
one built on the same surface. So does a hung decoder (`HangWatch`): one that
has taken no input for 5 s while a frame waited for it; frames keep coming at
least ten a second while the host streams, so each arrival checks. Without
this, a hung decoder would only fill its queue of 30 frames, clear it and
ask for keyframes for good. A codec that fails to configure or start is released at
once. Hardware decoders are few, so replacing a decoder waits (up to 1 s)
until the old codec is released before the new one is created. A session
replaces a failed or hung decoder at most 10 times within 5 minutes
(`RebuildLimit`); the next failure ends the session with a message to that
effect instead of rebuilding for good behind a frozen picture, while an
occasional failure in a long session never comes near the limit. With
Sharp Colour (below) a new decoder also gets a new renderer; recovery is
otherwise the same on both paths.

Each frame is timed from the moment the assembler completed it (when it is
handed to the decoder) to the decoder's output callback, matched by its
presentation time, the host's capture time (`DecodeClock`); the time
includes waiting for an input buffer. The stats show the mean and the 95th
percentile of each second's frames (`DecodeMeter`, nearest rank). Started,
the decoder reports itself (`DecoderReport`, in the log and the stats): its
name, the options it accepted, its vendor parameters
(`MediaCodec.getSupportedVendorParameters`), and whether it is rated for the
stream's size at the session's top frame rate (`DecoderCapability`): not
when `areSizeAndRateSupported` says no; otherwise by its performance points
when it lists any (`getSupportedPerformancePoints`, what Android's media
performance class is certified against), else by the frame rates it measured
at that size (`getAchievableFrameRatesFor`), else "rating unknown".

### Panel rate

The activity asks for the display's highest refresh rate while streaming
(`preferredDisplayModeId`), and the video surface's frame-rate hint is that
same highest rate (`Surface.setFrameRate`, `FRAME_RATE_COMPATIBILITY_DEFAULT`),
not the stream's: so a 60 fps preset, or a capped stream, keeps the panel and
with it touch and S-Pen sampling at 120 Hz. Power saving or Samsung's
"Standard" motion smoothness can still hold the panel at 60 Hz, and frames
above that would be encoded, sent and decoded for nothing. So while a session
runs, `PanelWatch` reads the panel every half second: the current mode's
refresh rate (`Display.getMode()`, not `Display.getRefreshRate()`, which may
report a frame-rate override or the content's rate and would follow the
capped stream down), the highest mode at the same resolution, and
`PowerManager.isPowerSaveMode`. Once the stream is on screen,
`PanelRateJudge` decides the rate the panel shows. When it offers no faster
mode at all (Samsung's "Standard" may hide the 120 Hz modes), that is its
highest mode's rate at once. Otherwise a sample below the highest mode
counts only when power saving is on or the screen was touched within the
last second (`MainActivity.dispatchTouchEvent`, the HUD included), because
Samsung's adaptive refresh rests at 60 Hz on a still screen and comes up at
a touch; three or more such samples over 3 s, none more than 1 s after the
one before, below the highest rate mean the panel is held at the highest of
them. Any sample at the highest rate (within 1 Hz, 119.88 counts as 120)
ends that at once. The main page is never judged. When the highest
rate changes during a session (the setting changed), the activity and the
video surface ask for the new one. While the rate the panel shows is below
the preset's rate, the session sends `max_fps` with it, and `max_fps` 0 once
the panel is free again; the host then runs the
encoder at that rate without changing its quality ladder (docs/desktop.md).
Each new connection of the session sends the cap again once its `session`
arrives, rather than in the hello, so a reconnect needs no new hello field
and an older host simply ignores the message. The cap shows in the stats
overlay, and the log notes every change of the panel's mode, power saving
and the cap.

## Sharp Colour

The stream is 4:2:0: luma (brightness) at every pixel, chroma (colour) once
per 2×2 pixels. Interpolating chroma, as the direct path's decoder and
compositor do, blurs the colour edges of coloured text. On a test image of
blue and red code on the dark theme's grey 28, encoded as desklinkd does at
QP 12, the mean error on and next to the letters is 13.01 levels (of 255),
against 1.10 for grey text. With **Sharp Colour** on (the default,
saved per host in `HostSettings`; the HUD switches it during a session) the session
draws through `GuidedRenderer`, which rebuilds chroma at every pixel from the
luma, as a guided filter does: around each chroma sample it fits chroma as a
straight line of luma over 5×5 chroma samples (10×10 pixels, regularised by a
luma variance of (2/255)²), interpolates the line's slope and intercept
bilinearly to each pixel and applies them to that pixel's own luma. On the
test image that cuts the error on coloured letters to 3.83 levels with the
same stream, and leaves grey text at 1.10; undoing the host converter's
code scale as well (below) makes them 3.76 and 1.03. `GuidedChromaTest`
runs the shaders' arithmetic on a decoded crop of it. Where two colours of equal
brightness meet, luma has no edge to follow and the fit can misplace colour:
on 3-pixel stripes of red and green with equal luma it is worse than plain
interpolation (15 against 11 levels).

The decoder then renders into a `SurfaceTexture`'s surface instead of the
`SurfaceView`'s. The renderer runs on its own thread with an OpenGL ES 3
context on the `SurfaceView`'s surface and reads each frame as an external
texture through `GL_EXT_YUV_target` (`__samplerExternal2DY2YEXT`), which
returns the stored Y, Cb and Cr instead of RGB, sampled with `GL_NEAREST` at
pixel centres so that every fetch is one stored sample. `GuidedShaders` has
three passes: per chroma sample, the 2×2 block's mean luma and the sample's
chroma into a half-size RGBA16F texture; per chroma sample, the window's
slope and intercept into a second one; per pixel, the interpolated line, then
BT.709 limited range to R'G'B' (`StreamColor`, with the 10-bit constants
64/876 and 512/896), written into an RGBA8888 buffer unchanged, so that, as
with the direct path's `COLOR_TRANSFER_SRGB`, nothing is re-curved.

The host's converter writes every code 257/256 of the standard one
(docs/desktop.md, Encoder), so read as standard every grey would come back
a level too red and too blue, and black would light the panel faintly
magenta, next to exact tiles that are true grey. `StreamColor` undoes the
scale: luma from black at 64.25, half a code lower because the encoder
truncates, over 879.4 codes; chroma codes 512 to 514 read as no colour,
since the converter writes a grey's chroma as 514 but the encoder rounds
flat areas to 512, and codes beyond are scaled back, joined below 512 by a
ramp so the mapping has no steps. `StreamColorTest` decodes the codes the
host's GPU writes; greys come back exact, colours within 0.75 levels, and
colours within a level of grey are pulled to grey. The direct path, which
the decoder converts, keeps the tint. Measured on a dark-theme image
through the real pipeline (docs/desktop.md, Exact tiles), background
pixels of tiles that hold text, 3 px or more from the letters, frame 11 of
a still picture (worst channel's mean error, pixels off by ≥ 1 and ≥ 2
levels):

| Grey | QP | Before | After |
|---|---|---|---|
| 0 | 12 | R +1.38, 94 %, 60 % | R +0.65, 71 %, 3 % |
| 28 | 12 | B +1.52, 97 %, 70 % | R +0.51, 66 %, 4 % |
| 36 | 12 | B +1.65, 96 %, 72 % | B +0.69, 74 %, 16 % |
| 0 | 25 | R +1.41, 91 %, 53 % | R +0.77, 71 %, 16 % |
| 28 | 25 | R +1.32, 95 %, 65 % | R +0.47, 74 %, 14 % |
| 36 | 25 | B +1.46, 96 %, 73 % | B +0.54, 79 %, 18 % |
| 0 | 38 | B +1.65, 95 %, 66 % | R +1.06, 76 %, 36 % |
| 28 | 38 | B +1.89, 96 %, 84 % | B +0.88, 86 %, 43 % |
| 36 | 38 | B +2.14, 96 %, 85 % | B +1.20, 91 %, 62 % |

In flat tiles, away from text, 2–18 % of pixels were off by one before and
0–17 % after, by two 0–16 % before and 0–8 % after; at QP 38 the encoder
itself lifts flat black to (1, 1, 1). The rest is compression, which exact
tiles over still text remove and the host's slower settling keeps from
flickering.

On the Tab S9 (Android 16, AV1) the frames also reach the renderer darker in
the shadows than the stream holds them: as if decoded with gamma 2.2 and
encoded again as sRGB, though the decoder is told the transfer is sRGB, the
setting that keeps the direct path right (`HardwareDecoder`). A grey chart on
the device, each grey drawn as an exact tile beside the same grey as video
(2026-11-26), followed that curve within half a level from 4 to 255: the dark
theme's 28 came out as 22, 12 as 4, 160 as 162. The exact tiles were right,
so every switch between tile and video showed as a dark box around text that
kept changing (a spinner, a clock, a counter in the top bar). Whether the
decoder or the GPU driver converts is not known; the host's AV1 stream
leaves its primaries, transfer and matrix unspecified (ffprobe), and the
conversion ignores the decoder's sRGB setting. `COMPOSE` undoes the curve on
each of R', G' and B' as its last step (`StreamColor.undoDarkening`);
`StreamColorTest` checks it against the curve for every grey and against the
chart's measurements. If an update stops the conversion, the video's shadows
come out too light instead (28 as 34), and the correction has to go.

The
`SurfaceView`'s buffer gets the stream's size (`setFixedSize`), so each stream
pixel is one buffer pixel and the compositor scales the buffer to the view,
as it does the decoder's buffers; the pinch zoom transforms the view as
before. `SurfaceTexture`'s transform matrix pulls a cropped picture's edges in
by a texel for the sake of filtering; `TextureMapping` takes that out again,
assuming the decoder crops from the top-left corner, so samples stay on texel
centres. A frame is drawn as soon as the decoder releases it (frames that
queued meanwhile are skipped) and queued with swap interval 0, so a newer
frame replaces one the display has not taken yet; drawing adds its own time,
not a frame, to the delay, and the delay in the stats counts from the swap.
Nothing is allocated per frame.

The session draws directly instead, as without the setting, when the
renderer cannot start (no OpenGL ES 3, no `GL_EXT_YUV_target`, a shader that
does not compile, no renderable RGBA16F, an odd stream size), when the decoder
does not start on its surface, when the first frame raises a GL error (a
decoder format the YUV sampler cannot read), when drawing throws or a swap
fails, and when drawing is too slow (`RenderBudget`): each frame's GPU time
(`GL_EXT_disjoint_timer_query`; without it the CPU time to submit the frame)
is compared with half a frame at 120 fps, 4.2 ms, and three seconds in a row
in which most frames took longer give up. The first 30 frames, which include
compiling the shaders, are not judged, and a second with fewer than 30 frames
breaks the run, because a GPU woken from idle draws its first frames slowly.
The reason is logged ("sharper colours off for this session") and shown in
the stats overlay, and the session draws directly until it ends; the next
Connect tries the renderer again.

### Overlay hook

`StreamSession.setVideoOverlay` gives a `VideoOverlay` to the session's
current and later renderers; the session uses it for exact text (below).
Its `draw(OverlayQuads, frameMicros)` runs on the render thread, with the
renderer's GL context current, after the video of every frame, and after
`StreamSession.redrawVideo()`, which draws the last frame again for an
overlay that changed between frames. `frameMicros` is the drawn frame's
presentation time, the host's capture time of that frame (0 when unknown).
`OverlayQuads.draw(texture, left, top, width, height, mask, maskWidth,
maskHeight)` draws a `GL_TEXTURE_2D` over that rectangle in stream pixels
from the stream's top-left corner, blended as premultiplied RGBA and sampled
with `GL_NEAREST` at highp coordinates (half floats could not tell
neighbouring texels of a 2560-pixel row apart), first row at the top, so a
texture of the rectangle's size lands 1:1 on the stream's pixels; it holds
the desktop's sRGB-encoded values, like the video. It is multiplied by the
red channel of `mask`, a texture spanning `maskWidth` × `maskHeight` stream
pixels from the same corner, sampled with `GL_LINEAR`; a mask within a 255th
of full counts as full, so where it is full the texture lands unchanged
(the window surface has no sRGB encoding and dithering is off, so nothing
else touches the values). The overlay may create and upload textures in `draw`; they die with the
context, and the renderer calls `release()` before its context goes away
(new decoder, fallback, end of session). Overlays are drawn only while
`StreamSession.rendering` is `VideoRendering.Guided`; the direct path has no
GL context to draw them in.

### Exact Text

With **Exact Text** on (saved per host in `HostSettings`, off by
default until the flicker of 0.54 is confirmed gone on the device; a switch
the user turned on stays on; it needs Sharp Colour, and the HUD switches
it during a session, HUD below) the hello asks for exact tiles, with `tiles_udp`, and while the
host's `session` says `tiles`, the session draws them over the video through
a `TileOverlay` (protocol and host side in docs/protocol.md and
docs/desktop.md). Once part of the screen has not changed for 200 ms
(longer where it keeps changing), its exact pixels replace the video's
there, so still text is pixel for pixel the desktop's, colour included; the
stats overlay shows how many tiles are drawn.

`TileLayer` decides what to draw, without GL, so `TileLayerTest` covers it.
Each frame's invalidation (which tiles it changed) comes in UDP packets with
the frame (`UdpTransport` hands them over on its receive thread), or as a
`tile_frame` message from a host before them; the layer maps its capture
time to the host's frame seq, and the renderer's `frameMicros` names the
frame on screen. A tile is drawn over a frame only once the invalidations of
that frame and of every frame since drawing started have arrived, the tile
is from that frame or an earlier one, and none of them listed it. A tile
listed by a frame goes when the renderer draws that frame, or any later one
when frames were skipped; without the frame's invalidation (late or lost)
no tile is drawn over it, and a late arrival redraws the frame with them. A
tile older than the newest invalidation of its part is discarded, whichever
arrived first, and an invalidation that arrives twice or late changes
nothing. Over UDP drawing starts at an invalidation of every tile; one that
never arrives (8 newer ones did, and none of the three packets that repeat
it) drops every older tile and sends `tiles` on, so the host sends them
again (docs/protocol.md has the rules). The last 512 frame times are kept,
about four seconds of frames.

Frames shown without their invalidation while tiles were drawn are what
flickers, so the session counts them (`MediaCounters.tileFramesHidden`,
across reconnects, once per frame however often it is redrawn): the stats
panel's Exact Text line reads "412 tiles drawn, hidden on 3 frames", and the
stream line in the log ends with "exact tiles hidden on 3 frames". A count
that stays at 0 while text sits still, and grows only on lost packets,
means the invalidations arrive in time.

`TileOverlay` keeps one RGBA texture of the stream's size with every tile at
its place and transparent elsewhere, drawn as one premultiplied quad, so a
full screen of tiles costs one draw call; each tile is uploaded once (at
most 64, 1 MB, per frame; the rest follow on a redraw), and a tile that goes
is cleared by a scissored `glClear` through a framebuffer on the texture. The
quad is drawn at stream pixels like the video, so the pinch zoom moves and
scales tiles with it. Tiles are decoded on the WebSocket's thread: zlib with
`Inflater` into exactly the size the records declare, then QOI into RGBA
(`TileWire`, `TileCodecTest` decodes the host's vectors).

The video's colours differ a little from the exact pixels, on the
background of text by a level or two once the tablet's darkening is undone
(Sharp Colour, above, has the measurements), which on an AMOLED panel shows near black as a 64-pixel
patch where a tile meets video or appears. So the quad is multiplied by a
mask, one byte per 8×8 block (`TileMask`, without GL, covered by
`TileMaskTest`), sampled with `GL_LINEAR` between block centres. A new tile
fades in over 120 ms (smoothstep) from the first frame it is drawn over,
while the overlay asks for a redraw at every display refresh
(`Choreographer` on the render thread). Inside a drawn tile, the blocks
along a side or at a corner that meets video (a tile not drawn, or one
still fading in) take that neighbour's opacity, so the tile's outer 4
pixels show the video and the next 8 blend into the tile; between two drawn
tiles and at the stream's edge nothing blends, and two tiles fading in
together blend as one. A tile its frame changes goes at once, with its
pixels, never fading out over the change; its neighbours blend toward it
from that frame. Only the changed tiles' blocks and their neighbours' are
uploaded. The blend does not hide a difference of one level: 8-bit output
without dithering still steps once, a few pixels further in; it softens
the larger ones near text.

A new connection or stream size gets a new `TileLayer`, since the host's seq
and tile numbers start afresh. When the renderer is rebuilt (a new surface or
decoder) its texture goes; the session then sends `tiles` on, and the host
invalidates every tile and sends the settled ones again. When the session
falls back to drawing directly, it sends `tiles` off and stops asking for
them: the direct path cannot tell which frame the compositor shows, so an
overlay View could not take a tile away with the frame that changes its part.

## The desk's pointer

Every hello asks the host to leave the pointer out of the video
(`hello.pointer`); a host that can (`session.pointer`, docs/desktop.md, The
pointer apart from the video) sends its shape as `cursor` messages and its
position as cursor datagrams instead, and the tablet draws it
(`PointerView`, between the video and the input view, in the same zoomed
layer). Pointing then no longer waits for the video's round trip: the
tablet's own input moves the drawn pointer as it goes out (`LocalPointer`,
fed from `AppViewModel`'s send path), the same way the host moves the real
one: relative motion in pixels of the client's screen (the top level's
size, which is the hello's), clamped to the frame, and absolute pointer and
pen positions. The view moves by its translation, a property of its render
node, so a move redraws nothing but the next frame. The desk's reports
count only after 300 ms without pointer input (`LocalPointer.IDLE_MS`, the
host's `pointerIdle`), when something else moved the pointer: someone at
the desk, or an app. The shape is drawn at the desk's size, one of its
pixels covering `span` of the video's width; until the first one arrives,
an arrow. Android's own pointer is hidden over the video meanwhile
(`InputView.hideSystemPointer`), so an uncaptured mouse does not show two.
Hosts without it keep the pointer in the video, as before 0.58.

## Input

All input goes through `InputView`, a transparent focusable view over the
video, and `InputMapper`. Android batches motion events and hands them to a
view once per frame, so a touch, the S-Pen or a mouse would wait up to a
refresh (8 ms at 120 Hz, 4 ms on average) before going to the host.
`InputView` asks for unbuffered dispatch (`View.requestUnbufferedDispatch`)
for keyboards, the touchscreen, the S-Pen and an uncaptured mouse, a captured
touchpad and a captured mouse (the button, pointer, position and trackball
source classes), and again for each touch-down's gesture, as moonlight found
the per-source request alone not enough for touch streams. Each event then
arrives as the device reports it, and goes out in a datagram of its own: more,
smaller input packets than before.

- **Hardware keyboard:** keys go to the desktop only while the stream is on
  screen (`StreamSession.State.Streaming`) with the HUD closed
  (`AppViewModel.keysToDesktop`); while the session connects or reconnects,
  or the HUD is open, every key stays with Android.
  `MainActivity.dispatchKeyEvent`, `InputView.dispatchKeyEventPreIme` and the
  soft keyboard's key events all go through `InputMapper.onKeyEvent`, which
  applies that rule. A key's
  release and repeats go where its press went (`KeySplit`): Shift pressed
  while the HUD is open and released after it closed is released in Android,
  and a key pressed for the desktop is released there even if the HUD
  opened meanwhile, so neither side keeps a key down. Hardware keyboards report
  the evdev code as the scan code, which is sent unchanged for keys that type
  a character, so the host's layout decides; otherwise `LinuxKeyCodes` maps
  the key code. A function key the keyboard's layout defines keeps its
  function. The Book Cover Keyboard Slim has no Esc key of its own: its
  top-left key sends the scan code of ` (41) and gives Esc only with Fn
  (KEY_FN_ESC, 465), as Samsung's layout `Vendor_04e8.kl` maps them. For
  coding, DeskLink swaps them on that keyboard (`escFirstKeyboard`): the
  plain key sends Esc and Fn with it types `. Volume and power keys stay with Android,
  and so does Back from non-keyboard sources (the system back gesture opens
  the HUD). Android keeps Win (Meta), every Win+key combination and Alt+Tab
  before any app sees them (checked with `getevent` on Android 16: the
  keyboard sends them, the activity never gets them). `KeyCaptureService`, an
  accessibility service the user switches on once (**Accessibility** beside
  "Keyboard shortcuts" on the tablet's settings page opens its page), receives physical keys before those
  shortcuts and hands them to `KeyCapture`, which takes a press for the
  desktop only while the activity is resumed and focused, the stream is on
  screen and the HUD is closed; otherwise it goes on to Android. `KeyCapture`
  keeps its own `KeySplit`, so a release follows its press there too, even
  when the activity has paused in between. It reads no window content and
  gets no accessibility events. An APK installed from a browser may need
  "Allow restricted settings" in its App info before Android lets the
  service be switched on.
- **Mouse and trackpad:** `requestPointerCapture()` while streaming with the
  HUD closed. Relative mouse motion (`AXIS_RELATIVE_X/Y` with history, on
  presses and releases too), wheels and buttons go straight through. The
  motion moves the desk's pointer as the same mouse at the desk would
  (`MouseAcceleration`): each sample, at its own time (nanoseconds from
  Android 14, milliseconds before), goes through a port of libinput 1.32's
  mouse filter at the desk's GNOME settings (`session.mouse`): the adaptive
  profile with two motion trackers, the velocity of the latest motion and
  Simpson's rule over it and the one before, which slows motion under
  0.07 counts/ms down to 30 %, leaves it 1:1 up to 0.4 counts/ms (moved by
  the speed setting) and speeds it up beyond that, to at most 2 + 1.5 ×
  speed times (twice at GNOME's default, 1.56 times at this desk's -0.3);
  or the flat profile's constant speed + 1. Android does not report a mouse's resolution, so a count is
  libinput's unit at its default 1000 dpi. The result, in GNOME's logical
  pixels, is multiplied by `session.mouse.scale` into the pixels of the
  tablet's screen the host takes motion in. Before 0.56 a count moved one
  physical pixel unaccelerated: at the own screen's 167 % about 60 % of a
  mouse's speed at the desk, and less still on quick movements. A host
  without `session.mouse` gets speed 0, adaptive, scale 1. Wheels
  send 120 units a notch (`WheelAccumulator`), and the fraction of a unit
  that a smooth-scrolling Bluetooth mouse reports is kept for the next step
  instead of being dropped; the host turns units into high-resolution and
  classic wheel events. Left, right, middle and Forward reach the desktop.
  The Back (thumb) button opens and closes the HUD instead (`MouseBack`):
  Android reports it as a button, as a Back key made from the button, or
  both, so the key toggles only when no button press came with it, and a
  mouse's Forward key is dropped because its button already went through. A
  captured touchpad reports finger positions, so it runs through its own
  `TouchGestureEngine`, scaled so a full swipe moves 1600 host pixels; a
  physical click suppresses the tap.
- **Uncaptured mouse:** while the HUD is open the pointer is released, so the
  mouse gets Android's own pointer and clicks the HUD; closing the HUD
  captures it again. A mouse over the video without capture (the HUD open,
  or capture lost) is handled as a mouse, not a finger (`AbsoluteMouse`): its
  position goes out as absolute pointer records like the S-Pen's, its
  buttons from Android's button state (every button, a click is a click),
  and its wheel and presses arrive through `onGenericMotionEvent`.
- **Touchscreen**, by the host's **Touch** setting (Input, on its settings page; the rail's Trackpad switches it, and "Trackpad · drag to move, tap to click" shows at the top for two seconds when it turns on, at a session's start too):
  - **Tap to click** (default, `DirectTouchEngine`), which works as on a
    phone: positions go out as absolute pointer records (kind 6, 0..65535
    across the video). A tap clicks where the finger touched; a second tap
    within 300 ms and 60 px reuses the first position so the desktop sees a
    double click. One or two fingers dragged past the slop scroll the window
    under where they went down, the content following the fingers
    (`FingerScroll`, below); a second finger landing during a one-finger
    scroll joins it from the pair's centre, without a jump, and a finger
    left after the other lifted scrolls on. A press held 500 ms without
    moving (`LONG_PRESS_MS`) right-clicks there when it lifts, and dragged
    after that holds the left button from where it went down (selecting
    text, moving windows); the tablet vibrates once the hold counts
    (`holdingStill`, `InputMapper.onHold`, `HapticFeedbackConstants.LONG_PRESS`).
    Two fingers tapped right-click at their centre, and a three-finger tap
    toggles the HUD. A second finger that lands during a drag releases the
    button and scrolls. Before 0.57 one finger dragged selected text and only
    two fingers scrolled: a drag started 150 ms after the touch, and a
    scroll whose second finger landed later than that, as when fingers go
    down one after the other to continue a scroll, selected text first.
  - **Trackpad** (`TouchGestureEngine`): one finger moves the cursor relative
    to where it is (Trackpad speed, shown under Touch in this mode), a tap clicks at the cursor, a double tap
    held down drags with the left button, two fingers scroll or right-click on
    tap, a three-finger tap toggles the HUD. A scroll lasts while exactly two
    fingers are down, as on a touchpad.
  A gesture finishes in the mode it started in.

  Scrolls (`FingerScroll`) go to a host whose session has `scroll_px` as
  pixel scroll records (kind 9): how far the fingers moved the content, in
  1/256 pixels of the tablet's screen, and a record with the finished flag
  when the fingers lift or the scroll otherwise ends. The desk scrolls them
  as a touchpad's (docs/desktop.md, Input), so the content moves exactly as
  far as the fingers, at once, and a scroll that ends fast runs on in apps
  with kinetic scrolling. They used to be wheel steps (3/120 of a notch a
  pixel), which apps move in coarse steps and browsers animate, so the page
  trailed the fingers; hosts without `scroll_px` still get those. A captured
  touchpad's two-finger scroll is scaled like its pointer movement
  (`scaledScroll`), since its units are not screen pixels.

  Every finger scroll, pixels or wheel steps, on the touchscreen in both
  modes and from a captured touchpad, is multiplied by the host's **Scroll
  speed** (`HostSettings.scrollSpeed`, 0.2× to 2×, default 0.5×; the
  session sheet changes it at once). The desk's apps take pixel scrolls as
  a touchpad's and may scroll further than the distance; at 1× (0.63)
  scrolling felt too fast on the tablet. A mouse
  wheel is not multiplied: its notches scroll as the same mouse at the desk
  would.

  In both modes, three fingers swiped up, left or right send GNOME's
  touchpad gestures as their shortcuts (`Swipe`): up opens the overview
  (Super), left goes to the next workspace (Super+Page Down) and right to the
  previous one (Super+Page Up). A swipe fires once per gesture, as soon as
  the fingers' centre has travelled 120 px (about 11 mm on the Tab S9) along
  one axis (`SwipeTracker.SWIPE_PX`); the longer axis decides, and a swipe
  down sends nothing. The movement itself never reaches the desktop (three
  moving fingers used to scroll in Tap to click), so a three-finger tap,
  lifted within 400 ms without moving past the slop, still toggles the HUD.
  A captured touchpad does not swipe, since it reports in its own units.

  While the session mirrors a monitor (`session.screen` is `mirror`), two
  fingers also pinch to zoom the video on the tablet, from 1x to 4x, around
  the pinch's centre (`VideoZoom`). The own screen is drawn 1:1 for the
  tablet, so it never zooms. Two moving fingers pinch when the distance
  between them changes by 32 px (about 3 mm, `TwoFingerGesture.PINCH_SLOP`)
  before their centre moves past the slop, or by more than their centre
  moved, as when one finger stays still; otherwise they scroll as before.
  While the video is zoomed, every two-finger movement pans or zooms it and
  none scrolls the desktop, but a two-finger tap still right-clicks; a zoom
  below 1.05x counts as 1x. Nothing about the zoom reaches the host: the
  `SurfaceView` is scaled and moved in a graphics layer clipped to the
  video's area, and the input view stays as it was, so touch, S-Pen and
  uncaptured-mouse positions are mapped back through the zoom
  (`Zoom.absX`/`absY`) and the desktop receives the point shown under the
  finger. The trackpad's relative cursor movement is not scaled by the zoom.
  The zoom resets when a session starts and when it stops mirroring.
- **S-Pen:** hover and touch become absolute pen events normalised to the video
  area, with historical samples batched into one packet; the barrel button is
  a right click. Each touching sample carries its pressure, and a tilt record
  goes before a sample whose tilt moved by half a degree or more since the
  last one sent (`PenAxes` converts Android's tilt and orientation into
  tilt towards x and y, as Chromium does for web pointer events). Android sends HOVER_EXIT just before a hovering pen touches
  down, so "left proximity" is sent only if no pen event follows within 80 ms.
  Taps are held still (`PenTapSteadier`): a pen wobbles a few pixels as it
  lands and lifts, and GTK takes two clicks for a double click only within
  about 5 logical pixels (some 1 mm here), so a double tap on a word would
  often miss. For 100 ms after the pen touches down, a position within 20 px
  (about 2 mm) of where it landed is sent as the touch-down position, the
  lift included; once it moves further or the time is up, positions pass
  through until it lifts, and never snap back. When the last touch stayed a
  tap (it lifted while still held), a touch within 150 ms and 50 px of that
  lift lands where the lift was sent, so the second tap of a double tap
  clicks on the first; after a stroke the next touch lands where it
  touches, so handwriting's quick next stroke is not joined to the last.
  Hover, pressure and tilt pass through unchanged; the first 20 px of a
  stroke drawn within 100 ms are the one thing held back, which matters for
  drawing, not for office work. Fingers keep their own second-tap snap
  (300 ms, 60 px).
- **Soft keyboard:** `InputView` is the text field; a row of the
  desktop's keys sits above it on the page's grey, Esc, Tab, Ctrl, Alt and
  Super on the left and the arrows on the right, as white keys with a 1 dp
  edge, and Ctrl, Alt and Super latch for the next key, in Blue Ink while
  latched. Every change the keyboard makes is an edit: backspaces,
  then new text (`TextEdit`). Composing text, a word the keyboard builds and
  may change while it is typed, becomes edits against what it last typed
  (`ComposingText`, counting code points, so an emoji is one backspace).
  `TextRoute` decides how an edit travels. Plain ASCII goes as key taps on a
  US layout, with the other keys over UDP. Any other text (accents, other
  alphabets, emoji, dictated sentences) goes, when the host types text
  (`session.keysyms`), as `type` messages of at most 1000 code points, the
  edit's backspaces in the message as U+0008 so they cannot overtake or trail
  it, and the host types it as keysyms: right on any host layout that has the
  characters, dropped by Mutter where it lacks them (docs/desktop.md). A mixed
  edit such as "café " goes whole as text. Older hosts, and every edit while a
  modifier is latched (its shortcut needs a key), get key taps as before, and
  characters without a US key are lost there.
  The keyboard covers the bottom of the video, which keeps its size and place
  (see Video).

`UdpTransport` sends input on one sender thread, in packets of at most 104
records, and every 250 ms it sends a snapshot of the held keys, buttons and pen
state (`HeldInput`) so the host can lift anything whose release was lost.
Typed text keeps each character's press and release in one packet. When keys
stop reaching the session (the window loses focus, the activity pauses, the
HUD opens or the soft keyboard is shown), `releaseHeld` sends a release for
every held button, the pen and every held key, then the now empty snapshot.
It runs on the same sender thread as input, so it follows everything sent
before it, and a key let go outside DeskLink does not stay down on the
desktop. After the transport closes, further sends are dropped instead of
failing; sends queued before the close still go out.

Text goes over the WebSocket and keys over UDP, so `StreamSession.typeText`
sends a `type` message from the sender thread (`UdpTransport.sendInOrder`):
every key queued before it has left by then. The thread then waits until
OkHttp has written the message to the socket (`awaitWritten`, at most
100 ms; `send` only queues it for OkHttp's writer) and 20 ms longer
(`TEXT_LEAD_MS`, room for a segment Nagle's algorithm holds until the last
one is acknowledged), so keys typed after the text reach the host after it;
the host holds keys back only while it types text it has received
(docs/protocol.md). Input queued meanwhile waits those few milliseconds;
microphone frames do not go through this thread. A clipboard image going to
the host leaves at most one part in OkHttp's queue (Clipboard images), so
the write the thread waits for is not stuck behind a whole image.

## HUD

During a session the desktop gets the whole screen (docs/design.md, A
session): DeskLink draws only its pill on a side edge, light and frosted,
20 × 38 dp with a grip, and a touch within 24 dp of it still takes it
(`SessionPill`). A tap on the pill opens the session's tools (`hudOpen`): a
rail along the same edge, centred at the pill's height (`ToolRail`), with
icons and labels for Close tools, Keyboard, Trackpad, Apps (Win+A, GNOME's
app grid), Windows (Win, GNOME's overview), Screenshot (the desktop's Print
Screen key), Clipboard to computer, Clipboard to tablet, Stats, Settings and,
below a line and in red, Disconnect. The tools scroll in short windows.
Keyboard, Trackpad and Stats sit on Blue Tint while on. Keyboard, Trackpad,
Apps, Windows and Screenshot close the tools. A tap beside the rail closes
it, and that tap does not reach the desktop.

The rail's Settings button opens the settings sheet on the pill's side: 368 dp
wide, the screen's full height less an 8 dp margin, frosted white with a
1 dp edge. At the top are the host's name and one status line, a dot in
the link grade's colour with the grade, round trip and frame rate ("●
Excellent · 9 ms · 120 fps"; the other numbers are in the stats panel),
and ✕, which closes the tools. The session's tools are light in both
system themes (`HudTheme`), as panels over the desktop are in the design;
"frosted" is white at 92 %, since Compose cannot blur the decoder's
SurfaceView behind it, so the panels are more opaque than the design's
86 % instead.

The settings follow as one-line rows on grey groups, as on the settings
pages, in three groups, then Input: the trackpad's speed in trackpad mode and the scroll
speed. Each change applies to
the session at once and is saved for the session's host (Settings per
computer, above). A long press on a row, or the mouse pointer over it,
shows its full explanation above it without changing the setting.

Quality, Codec and Screen change what the host streams. A host whose
`session` says `stream` changes them in place when the HUD sends `stream`
(the preset's `fps`, `qp`, `auto` and `fixed`, the remembered `start` with
Auto, and the new `codec`, or `screen` with the mirrored `monitor`) and
answers with `session`; the decoder is rebuilt when the codec or size in it
changes, and the stream screen follows a new screen mode as after a
reconnect. To an older host the app connects again, which asks for the
host's saved settings (`AppViewModel.connectAgain`), as the Mode segments
always did before. `HelloBuilder` keeps every change, so a reconnect after
a dropped link asks for it too.

- **Screen**, when the host reports `session.screen`: **Mode**, Second Desk
  or Mirror, which saves the other choice for the host and switches the
  session, closing the sheet, since the screen under it changes. While
  mirroring, when the host lists more than one monitor in
  `session.monitors`, **Monitor** opens a menu of them by connector with
  their size: a tap switches the session to that monitor at once
  (`mirror`) and saves the choice per host (`HostStore.mirrorMonitor`),
  sent as `hello.monitor`, so the next mirroring session starts on it. On
  the own screen, **Scale** has − and + in 25 % steps from 100 to 200 %
  (saved, sent at once as `scale` and in the next `hello`); 100 % and 200 %
  carry a ✓, and the row's subtitle says that ✓ keeps every app sharp: at
  the fractional scales GNOME draws XWayland apps at 100 % and stretches
  them (`OwnScale.isSharp`). **Primary screen** says whether GNOME's top bar and
  overview are on the tablet's screen, which the host does by default; turned
  off, they go back to the desk, as when the tablet is an extra monitor at
  the desk (`primary`, saved and sent in each `hello`; shown only when the
  host reports `primary` in `session`, so a host that cannot move the
  primary shows no switch that does nothing). A 0.27.0 host leaves
  `primary` out while it is false, so with that host the switch shows only
  while it is on: update the host together with the app. **Screens Off**
  (`desk`, saved and sent in each `hello` as `desk_off`) turns the desk's
  monitors off, so GNOME moves every window onto the tablet's screen, and
  on again, which puts them back; while mirroring, the host shows a
  stand-in of the monitor's size instead (docs/desktop.md). It shows only
  when the host reports `desk_off`, so not for a session that found the
  desk locked, which keeps it dark, nor while mirroring on hosts before
  0.85. In its place such a session shows **Use the Desk** (when the host
  reports `use_desk`): a tap sends `use_desk`, which locks the computer, and
  closes the tools; the desk lights up with the lock screen, and once the
  password is typed there the tablet's screen comes back beside the desk
  ("Locked at the desk" below).
- **Picture**: **Quality**, a menu of the presets with their explanations;
  **Codec**, AV1 or HEVC, showing the codec the stream runs in, AV1
  disabled without a hardware decoder; **Sharp Colour**, which starts
  or stops the GPU renderer at once (`StreamSession.setSharperColours`;
  turned on, it tries again even after it gave up earlier in the session);
  and **Exact Text**, disabled while Sharp Colour is off.
  Exact Text turns the tiles on or off with `tiles` when the connection's
  hello asked for them; a host keeps them off for a connection whose hello
  did not, so turning them on then connects again
  (`StreamSession.applyTiles`).
- **Session**: **Desk Sound**, which starts or stops playback at once (see
  Sound); **Tablet Mic** (see Sound), only when the host reports `mic`
  in `session`; **Keep awake after disconnect**, a menu of Off, 1 h, 4 h,
  ∞ (until a client connects again) and Sleep (which suspends the computer
  20 s after the session unless the tablet reconnects), sent as
  `keep_awake` and in the next `hello`; and **Lock the desk when I
  disconnect** (`lock_after`, sent in each `hello`).
- **Input**: **Trackpad speed**, a slider, in trackpad mode, and **Scroll
  speed**, a slider from 0.2× to 2×, in both modes.

**Disconnect**, an outlined button with red text, sits at the bottom, apart
from the rest. Everything between the header and Disconnect scrolls when
the window is too short for it: in portrait on the Tab S9 the sheet fits,
and in landscape the Session group and the Input sliders are a scroll
away. There is no app list: GNOME's own app grid and search do that job.
The sheet is a Material `Surface`, so every touch on it stays with it; a
tap beside it closes the tools. The stream screen shows the pill only
while the session streams; while it connects or reconnects, that screen
shows a spinner, the state and Cancel instead.

Until 0.79 the pill was a dark tab (☰) and the tools were eight tiles at
the top of a dark sheet on the right edge.

The sheet is `HudSheet`, a composable of `HudUiState` and `HudActions`
only. `hudUiState` decides what it shows from the session's state, the link
statistics and the session host's settings (`HudStateTest`); `HudSheetTest`
drives the sheet on Robolectric (a tap flips a switch, a long press only
explains it, a menu choice applies); and `StreamHud` binds it to
`AppViewModel` for the session's host (`StreamSession.hostId`), asking for
the microphone permission when needed. `make screenshots` renders it too,
with the Keep awake menu and a long-press explanation open.

Drag the pill to move it: when let go it sticks to the nearer side edge at
that height, and the place is remembered; the rail and the sheet open on
that side. Only the pill takes touches.

The stats overlay (off by default; the rail's Stats turns it on) sits in
the top-left corner. The translucent pill (`StatsPill`) shows a dot coloured
by the link grade and the frame rate, such as "● 120". The grade
comes from round trip and loss (Excellent under 30 ms and 0.5 %, Good under
80 ms and 2 %, Fair under 150 ms and 5 %, else Poor; the host starts adapting
at 2 % loss), so the dot turns amber and red as the link suffers. A tap on
the pill opens the details panel (`StatsPanel`, fed a `StatsDetails`) and a
tap on the panel closes it. The panel shows the grade and four groups of
labelled values:

- **Link:** frame rate, bitrate, round trip, loss, the delay from capture on
  the host to the decoder releasing the frame to the screen, or with Sharper
  colours to the renderer queueing it (averaged over a second; the screen
  adds up to one refresh, about 8 ms; "–" until a frame has been shown), and
  the data received in this session (kept across reconnects).
- **Picture:** the stream's codec, size and rate, the auto level and QP,
  what the host shows (`session.display`, such as "own 2560x1600 screen at
  200%"), and where the picture lands in physical pixels: the capture size
  (the own screen's mode, the top of the ladder, or the mirrored monitor's
  mode from `session.monitors`), the encoded size, and the rectangle the
  decoder's output fills on the screen with its position, then "1:1" when
  it lands pixel for pixel or the factor the screen scales it with, such as
  "×0.63" (`shownRect`, `shownScale`). That rectangle is the video's place
  with the size `surfaceChanged` reports for the SurfaceView's buffer,
  enlarged and moved by a pinch zoom. With exact tiles, the tiles drawn
  and the frames that hid them because their invalidation had not arrived
  (Exact Text, above).
- **Decoder** (Video, Panel rate): decode time mean and 95th percentile
  ("3.1 ms (p95 5.2)"), frames lost and keyframes asked; with Sharper
  colours on, the renderer's last second ("1.3 ms GPU (max 2.1)") or why
  the session draws directly; then the decoder's name, the stream's size at
  the session's top rate with "rated", "not rated" or "rating unknown", and
  the low-latency options the decoder refused, if any.
- **Display:** the panel's rate with ", power saving" while it is on, the
  frame-rate cap the session asks for ("none" without one),
  `Build.SOC_MODEL` and Android's media performance class
  (`Build.VERSION.MEDIA_PERFORMANCE_CLASS`, "none" when the device declares
  none).

Below the groups, `StatsCharts` draws the last minute of FPS, Mbps, round
trip, loss and delay as small line charts, three to a row, each on its own
scale: it names the metric, shows the current value and the top of its
scale (the smallest round number above both the values and a minimum, such
as 2 % for loss, so a quiet link does not fill the chart), and puts the
newest sample at the right edge. Delay has gaps until a frame has been
shown. The history (`StreamSession.history`, 60 samples) comes from
`UdpTransport.samples`, one `LinkStats` a second; the 250 ms loss-only
updates of `stats` are left out, and the two update `stats` atomically
(`MutableStateFlow.update`), so one never overwrites the other's change. It
spans reconnects. The pill and the panel are drawn without a Material
`Surface`, which would swallow touches meant for the desktop around them;
every touch on the pill or the panel, a drag included, stays with them, and
the rest of the screen reaches the desktop.

While a pinch has zoomed a mirrored monitor (see Input), a chip at the top
centre of the screen shows the zoom level, such as "2.0×", and Reset; a tap
on it shows the whole video again. It is drawn the same way as the stats
overlay, so only the chip takes taps, and it disappears at 1x.

## Screen

A host's **Screen** (its card's next-session dialog or its settings page)
chooses what its sessions show (`hello.screen`): **Auto** (default) gives
the tablet its own screen, of the tablet's size in pixels at 200 %, when
the computer is locked as it connects, and otherwise mirrors the monitor
last chosen in the HUD, or else the one closest to the tablet's shape,
without changing anything at the desk; **Second Desk** always adds the
tablet's screen (the desk's monitors flicker once); **Mirror** never does.
While streaming, the HUD's Mode segments (Second Desk, Mirror) save the
other choice for the host and switch the session in place, or connect again
to a host without `session.stream` (HUD, above).

When the tablet rotates during an own-screen session, the stream view's
size changes (the activity handles orientation changes itself), and once
the new size has held for 0.8 s (`ScreenResizer`, `AppViewModel.followView`;
a rotation can report a size on its way) the app sends `resize` with it. The
host starts the own screen again at that size (docs/desktop.md) and resends
`session`; until then the old stream is letterboxed. The app also checks
when a session starts streaming, in case the tablet turned while it
connected, and reconnects ask for the size the view has then
(`HelloBuilder.size`). A size the host refused is asked for again only after
the view went back to the screen's size. Mirroring ignores rotation: the
landscape stream is letterboxed on a portrait screen, and a pinch zooms it.

## Sound

With a host's **Desk Sound** on (the default) the `hello` asks for the desktop's
sound (`hello.audio`), which the host moves off the desk's speakers to its
own output (docs/desktop.md), and `AudioPlayer` plays it. With Sound off the
hello does not ask, so the desk's speakers keep playing. The HUD's Sound
switch changes it during the session (`StreamSession.setPlayAudio`): it
starts or stops the player and sends `stream` with `audio`, so the host
starts sending the sound, or stops and gives the desk its speakers back,
without a reconnect; the player follows `session.audio` (`updateAudio`).
A host without `session.stream` cannot add the sound to a running session,
so turning it on there connects again; turning it off only stops the
tablet playing, and the desk's speakers stay silent until the session
ends. Each Opus packet is decoded by
`MediaCodec` (`audio/opus`, configured with a generated OpusHead, 2.5 ms
pre-skip and 80 ms seek pre-roll) and written to Android's standard media
mixer through an `AudioTrack`. The mixer handles sample-rate conversion
and mixes desktop sound with other media on the tablet. The track asks for
a 100 ms buffer, with 120 ms and 240 ms fallbacks. Its start threshold is
30 ms, so playback can start before the buffer fills. After that
`AudioCatchUp` keeps the queue near 40 ms: a Wi-Fi hiccup holds packets back and then delivers
them at once, and without catching up the queue would stay that much longer
(near 80 ms) for the rest of the session. Every packet is decoded, so the
Opus decoder's state stays whole; a decoded packet is then dropped rather
than played when more than 80 ms would be queued, when the queue has stayed
above 40 ms for half a second and the packet is silence (every sample below
64, about −54 dBFS), which nobody hears, or, when it has stayed above for
2 s, at most one packet of sound every 250 ms, a 10 ms skip each, so music
that never pauses catches up too. Late or repeated packets (by the 16-bit
counter) are dropped. The decoder runs on its own `HandlerThread` at
`THREAD_PRIORITY_AUDIO`, since with so little queued a decode delayed by the
UI would be heard; the log's audio lines count the packets dropped to catch
up and the track's underruns.

The HUD's **Tablet Mic** switch (off by default, saved for the host) lets desk apps hear
the tablet as "DeskLink microphone" (docs/desktop.md). The first time it is
turned on, the app asks for `RECORD_AUDIO`; if that is refused the switch
stays off and a message says that the permission is needed to send your
voice to the desk and where to allow it (Apps › DeskLink › Permissions),
since Android stops showing the dialog after repeated refusals. Turning it
on sends `mic {"on":true}` and later hellos ask with `mic` (only while the
permission is still granted, `MicPolicy.ask`); capture starts once
`session.mic` reports the microphone, and turning the switch off stops
capture at once, before the host answers. The switch shows on only while
both the user wants it and the host plays it.

`MicCapture` records with `AudioRecord` at 48 kHz mono from the
`VOICE_COMMUNICATION` source, which applies the platform's echo
cancellation against what the tablet plays (otherwise the desktop's sound
coming out of the tablet would go back into a call) and its noise
suppression; `AcousticEchoCanceler` and `NoiseSuppressor` are also switched
on where the device offers them. It feeds 20 ms chunks of 16-bit PCM to
MediaCodec's `audio/opus` encoder (built in from Android 10, so always there
at the minimum SDK 31) at 32 kbit/s; the encoder emits 20 ms packets, and
its header buffer (flagged codec config, "OpusHead" or Android's "AOPUSHDR")
is never sent (`MicFrames`). Each packet goes out as a type-7 datagram on
the session's `UdpTransport` with the time its chunk was recorded, sent at
once from the microphone's thread rather than through the input sender:
a `type` message holds that thread for at least 20 ms (below), longer than
the host's jitter buffer waits for a late frame. Sealing and sequence
numbers are safe from any thread. One thread does all of it and frees the
recorder and codec when it stops.

Capture runs only while the switch is on, the host reports `mic`, the
permission is granted and the activity is started (`MicPolicy.capture`); it
stops when the session ends or reconnects (and starts again with the new
session), when the switch goes off and when the app goes to the background
(`onStop`), and resumes when it comes back. There is no foreground service:
Android 11 and later give a background app silence from the microphone
unless a foreground service of type `microphone` holds it, and the video,
decoder and input stop in the background anyway, after which the host ends
the session for lack of datagrams. Keeping only the microphone alive would
need the whole UDP session in a foreground service with a notification; the
desk's virtual microphone simply goes quiet while the tablet is away.

## Wi-Fi

While a session streams, the app holds a `WIFI_MODE_FULL_LOW_LATENCY` Wi-Fi
lock (permission `WAKE_LOCK`), so the radio does not doze between packets and
add jitter; Android applies it only while the app is in the foreground with
the screen on, and the app releases it on disconnect.

## Reconnecting

When the WebSocket of a session that has streamed fails (the tablet changed
networks, the host's daemon restarted), or no authenticated datagram has
arrived for 10 s although the WebSocket is up (the host sends a keepalive
every 2 s besides video), `StreamSession` connects again instead of ending.
It makes ten attempts after 0.5, 1, 2, 3, 5, 5, 8, 10, 10 and 15 s, about a
minute in all. The video surface stays in place under a grey tint with the
attempt number at the top. The session starts again at the Auto Quality level
it had settled on, at most one below the top. Each attempt asks every known
address for `/health` with the pinned certificate, as Connect does, then opens the WebSocket and UDP against the
address that answered and saves it as the host's main address, so a tablet
that moved from the LAN to the VPN reconnects at the VPN address. An attempt
succeeds when the host's first datagram arrives; without one within 5 s the
next attempt runs. A first connection whose UDP never worked tries the
host's other addresses the same way before it fails, and fails at once when
only that address answers. Each attempt's `hello` carries the scale and keep
awake as last changed from the HUD (`HelloBuilder`), not as the session
started, and a frame-rate cap in force goes out again as `max_fps` once the
attempt's `session` arrives (Panel rate). The WebSocket of an attempt that was given up stays open
until a later connection has replaced its session on the host (or the
session ends), so the host hands the session over instead of ending it and
locking the desk in between. If the app itself did not run for over 3 s
(Android froze it in the background), the 5 s and 10 s deadlines start again
instead of counting that pause as silence.

A rejected token (HTTP 401), a normal close by the host and Disconnect end
the session as before; so does an error message from the host during an
attempt, and an error with reason `replaced` at any time: another device took
the session over, and reconnecting would take the desk back from it. Callbacks and the stored socket belong to one attempt: callbacks from
an attempt that was given up are ignored, and its socket, if it opens late,
is closed without sending `hello`. The Android clipboard is sent when the app
regains focus (Android only lets the focused app read it), and text from the
host replaces the Android clipboard.

## Locked at the desk

While the computer is locked during a session (`session.paused` is
`locked`: someone pressed Super+L at the desk, or Use the Desk), GNOME
stops the screen cast and the host drops the tablet's input, so the
password is typed at the desk (docs/desktop.md, "Locking during a
session"). The session stays connected: the last frame stays under the
reconnect's grey, with a card at the top (`LockedOverlay`) that says
"Locked at the desk. Unlock there to use both screens." and offers
**Unlock from Here** (`unlock`), for a lock the user did not mean, which
brings the tablet's screen back with the desk dark as before, and
**Disconnect**. Once the computer is unlocked the host describes the
session again without `paused` and the card goes. Unlocked at the desk, the
tablet's screen comes back beside the desk's monitors, GNOME's top bar stays
on the desk, and Screens Off and Primary screen appear as beside an
unlocked desk. Hosts before this end the session when the computer locks.

## Clipboard images

Every `hello` says the tablet takes clipboard images up to 8 MiB
(`clipboard_images`, `ClipboardImages.DEFAULT_LIMIT`), and the host says in
`session` how large an image it takes; the tablet sends images only to a host
that says so, so an older host keeps getting text as before, and an image
clip goes to it as text (its URI) as it always did. An image travels as
`clipboard` messages of at most 512 KiB of PNG each (docs/protocol.md), so the
WebSocket's pings get through between them. `ImageAssembler` joins the host's
parts, with the same rules and test cases as the host's: a part out of order,
a part count that changes, more than 8 MiB or a result that is not a PNG drops
the image. A complete image from the host is saved as the only file in the
cache's `clipboard/` directory (deleting the one before) and put on the
Android clipboard as a content URI of the app's `FileProvider`
(`${applicationId}.files`, which shares only that directory and grants the
pasting app read access); apps paste images only from a content URI.

When the clip's first item has a URI and the clip offers an `image/*` type,
Send clipboard and the automatic push on focus read it through the
`ContentResolver` off the main thread: a PNG is sent as it is, any other type
is decoded with `BitmapFactory` and encoded as PNG (more than 16 megapixels
counts as too large, rather than risking the memory to decode it). An image
larger than the host's limit is not sent; only Send clipboard says so, as for
long text. The automatic push skips an image it already sent (same URI and
clip timestamp) and one that came from the host (the app's own `FileProvider`
URI). The parts go out one at a time, each once OkHttp's queue for the
WebSocket is empty (`ImagePacer`), so a `type` message sent meanwhile waits
behind at most one part (some 700 KB), not seconds of image on a slow link,
and keys typed after it are not held back that long; a part that waits 30 s,
or a connection that changes, gives the image up. While an earlier image is
still going out, the next is refused with a message, so two images' parts
never interleave.

## Sending files

DeskLink is a share target (`ShareActivity`, `ACTION_SEND` and
`ACTION_SEND_MULTIPLE` for any MIME type): choosing DeskLink in Android's
share sheet sends the shared files to a paired computer's download folder,
without a session and without the main screen. Only `content://` URIs are
taken, since a `file://` URI would let another app make DeskLink send the
app's own private files. Shared text without a file goes as a `.txt` file
named after the share's subject, or `Shared text.txt`. Each file's name and
size come from the sharing app's `OpenableColumns`; the name is cut to its
last path element and, when there is none, becomes `file` with the extension
of its MIME type (`SharedNames`). The Send to Desk sheet lists the files and
paired computers. The first computer is selected, with Downloads shown
beside it. **Send to <computer>** starts the transfer, even when only one
computer is paired. With none, the sheet explains how to pair one.

Sending asks every address of the host for `/health` with the pinned
certificate at once and uses the first that answers, as Connect does, but
does not wake a sleeping host; if none answers, the screen says so and the
send button stays available for another try. The files then go one after the
other, because the host takes one upload per device at a time, each with a fresh bearer token
from its own `/health`: `POST /files?name=…` with the file streamed from the
`ContentResolver` in 64 KiB writes, never held in memory
(`ControlClient.sendFile`; Content-Length when the size is known, chunked
otherwise), and with `Expect: 100-continue`, so a file the host refuses is
not sent and its answer is not lost to a reset connection. Each file shows its progress (bytes, and percent when the size is
known, updated every 256 KiB) and then the name the host chose and the
computer it was saved on. The sheet shows the host's error for a file that
is too large, a full disk or an upload already running. It explains a rejected
token (pair again) or a host too old to receive files (404 or 405,
`UploadAnswer`). After a failure or a cancel, Send retries the remaining
files. The transfer lives in `ShareViewModel`, so rotating the
screen keeps it; Cancel, Back or closing the screen cancels it, which ends the
request. Switching to another app leaves it running while Android keeps the
app alive. Sending does not ask for the fingerprint or PIN even with that
setting on: it does not unlock the desk or give control of it.

## Wake-on-LAN

`/health` reports the MAC of the interface holding the advertised address;
the app stores it. **Connect** on a host that does not answer `/health` sends
magic packets every 10 s and polls `/health` every 2 s for up to 90 s, then
starts the session; the host's status shows "Waking up…" meanwhile. **Wake** sends one
round of packets; it shows beside Connect while the host does not answer
and its MAC is known. A host whose address refuses the connection is on, but
desklinkd is not running there: typically the login screen after a reboot
or after a crash without automatic login (docs/desktop.md, "Staying up").
**Check** and **Connect** say so at once, instead of "no answer" or a
90-second wake: a machine that refuses is already on. A wake that started
because nothing answered keeps polling after the first refusal, since
desklinkd can start a few seconds after the network comes up. The page marks
Wake done and continues Reach. If the deadline passes after a refusal, the
Reach stage explains that desklinkd was unavailable. Packets go to UDP port 9 at 255.255.255.255 (the LAN the
tablet is on), the host's /24 broadcast and the host address. Across WireGuard the broadcast only reaches the
LAN if the router forwards it; the FRITZ!Box can instead wake a device from
its own web interface.

## Fingerprint or PIN

Connecting unlocks the desk without its password, so anyone holding the
unlocked tablet could unlock it. With **Fingerprint or PIN to
connect** on (Security, on the tablet's settings page; off by default, `HostStore.appLock`), Connect, which also
wakes a host that does not answer, first shows Android's `BiometricPrompt`
with a strong biometric or the device's PIN, pattern or password allowed
(`BIOMETRIC_STRONG | DEVICE_CREDENTIAL`, permission `USE_BIOMETRIC`). Only
success connects; cancelling does nothing, and any other error shows its
message. The session's own reconnects and the HUD's screen switch do not
ask again, because the Connect that started the session did, and Wake does
not ask, because waking leaves the desk locked. Turning the setting off asks
too, or anyone holding the tablet could switch it off and connect. Without
a screen lock (`KeyguardManager.isDeviceSecure` false) Android has no
credential to ask for: the switch shows off and disabled with a line saying
so, nothing asks, and the saved choice applies again once a screen lock is
set up. `AppLock.asks` decides from the setting, the screen lock and what
triggered the check (Connect, a reconnect, or turning the setting off).

## Connection test and logs

A host's ⋮ menu on the main page holds **Test connection**, and the tablet's settings page's About **Share logs**.

**Test connection** asks every address of the host
(`HostProfile.candidates()`) for `/health` at once with the pinned
certificate, as Connect does, but waits for all of them, up to 5 s each
(the 3 s connect timeout usually ends an unreachable one first). A dialog
lists each address: answered in N ms with the host name and desklinkd
version, refused (the machine is on without desklinkd), timed out, or the
innermost error message, such as a certificate that does not match. The
quickest answer is marked "fastest", the address Connect would pick. For an
address that answered, the test also sends an authenticated UDP probe to the
host's media port (`udp_port` in `/health`; `UdpProbe`, up to three tries
within 1.5 s) and shows whether the stream can reach it: answered in N ms,
no answer (a firewall or the VPN drops UDP there, so the address cannot
stream; its dot turns red), or not testable with an older host. The test
saves nothing.

The host's details say when desklinkd and the app speak different protocol
versions (`protocol` in `/health`, `ControlProtocol.advice`): which side to
update, because the newer side's features only hide.

**Share logs** reads the app's own recent log, which an app may do without
a permission (`logcat -d -t 2000 --pid=<own pid> -s DeskLink`, given 5 s),
and hands it to Android's share sheet as plain text (`ACTION_SEND`,
`text/plain`). `LogReport` puts the app version, Android version, device
model, the chip (`Build.SOC_MANUFACTURER`, `SOC_MODEL`) with the media
performance class and the hardware AV1 and HEVC decoders, the panel's
resolution, current rate, offered rates and power saving, and the time
first, keeps the newest lines within 100 KB, because the
share sheet's Binder transaction fails at about 1 MB, and says how many
older lines it left out. Only the DeskLink tag is read: the app's own lines
hold no token, pairing key or clipboard text, while nobody checked the
framework's lines in the same process. A bearer token or a Keystore-wrapped
key that a line might still quote (a parse error of the saved hosts quotes
their JSON) is masked anyway. So that the log tells how a stream went, a
session logs its decoder's report when each decoder starts, the panel's mode
and power saving whenever they change, every change of the frame-rate cap,
and every 30 s a line of the stream's numbers ("stream: 118 fps, 22.1 Mbps,
4 ms RTT, 0.0 % loss, 14 ms delay, decode 3.1 ms mean 5.2 ms p95, 0 frames
lost, 1 keyframe requests", with exact tiles followed by ", exact tiles
hidden on 0 frames").

## Commands

```bash
make apk            # bin/desklink.apk
make android-check  # APK, JVM tests, lint
make install        # adb install -r bin/desklink.apk
make screenshots    # the main page, stats overlay and HUD as PNGs in bin/screenshots
make logs           # adb logcat -s DeskLink, the app's one tag (LOG_TAG)
```

Devices tested: none yet; the JVM tests cover the protocol, crypto, frame
assembly, the replay window, the receive deadline, held-input release, the
key map, gestures, how touches map through the zoom, the fingerprint-or-PIN
decision, the connection test's rows, the shared log's trimming, clipboard
image parts, the upload URL and answers, shared file names, the stream
size, the video's place and the stats' geometry, rotation debouncing, the
renderer's colour conversion against the host's, its chroma arithmetic on a
decoded frame, the SurfaceTexture crop mapping and when it gives up, the
decoder's setup retries, hang detection, rebuild limit, decode timing and
rating, the panel judgement and frame-rate cap, S-Pen tap steadying, the
main page's host selection and the sound's catch-up. The renderer's speed,
colours and zoom on the Tab S9 have
not been checked on the device, nor have unbuffered input, the panel
judgement against Samsung's motion smoothness settings, the smaller sound
buffer, the receive thread's priority and the redesigned main page with its
settings and the stats overlay (seen only as `make screenshots` renders them).
