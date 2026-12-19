# Host desktop integration

## Session lifecycle (`internal/daemon/session.go`)

On an authenticated WebSocket the host waits for `hello`, then:

1. Wakes the monitors (`ScreenSaver.SimulateUserActivity`, Mutter
   `PowerSaveMode = 0`), unlocks the session (remembering whether logind's
   `LockedHint` said it was locked) and takes a ScreenSaver idle inhibitor.
   These steps log failures and continue. Unlocking and the inhibitor run to
   the end, within 5 s each, even if the client leaves meanwhile, so a lost
   reply cannot leave the desk unlocked without the duty to lock it again.
2. Chooses what the client sees (`hello.screen`): its own virtual screen
   (`own`), a mirrored monitor (`mirror`), or by default (`auto`) its own
   screen only when the session was locked as the client connected, and a
   mirrored monitor otherwise (below). If Mutter cannot make a virtual screen,
   it mirrors. No dialog appears either way, so a session starts with nobody
   at the desk.
3. Opens the UDP session, starts the pipeline (with the scan branch for exact
   tiles when the client asked for them), and sends `session` and `apps`.
   For a virtual screen it then sets the screen's scale once Mutter has added
   it to the layout, and turns the desk's monitors off if the session was
   locked as the client connected or the client asked (`hello.desk_off`); a
   mirroring session that turns them off shows a stand-in for its monitor
   ("Screens Off while mirroring"). Right after `session` it shows a
   notification at the desk, "<device> connected and unlocked this computer"
   or "<device> connected" (see "Notifications").
4. Serves control messages until the WebSocket closes, the pipeline fails or
   the client's UDP traffic stops. A computer that locks meanwhile pauses the
   session instead of ending it ("Locking during a session"). Clients send
   telemetry and held input every 250 ms and keepalives every 2 s, so when no
   authenticated datagram has come from the client for 10 s (`mediaTimeout`, counted from when `session` was
   sent), the UDP path is lost: the host sends `error` and ends the session,
   and `cleanup` releases held input and locks the desk again as usual.

A goroutine reads the WebSocket from the moment `hello` arrives, because
coder/websocket answers the client's pings only while reading and setup can
take several seconds. It reads with the connection's context, not
the session's: cancelling a pending read closes the connection, and a setup
error still has to reach the client. If the client leaves during setup, the
session ends quietly; an unexpected control-connection failure is logged as
a warning.

`cleanup` first takes control from the client: it cancels the session's
context, so `HandleInput` and the control loop drop whatever the client
still sends or has queued; closes the UDP session, which waits for a
datagram being handled and sends nothing more; and releases every held key,
button and pen contact (so Ctrl is not stuck after a dropped connection,
and no late key-down from the old client survives with a sequence number
that would make the next session's held-input snapshots look stale). A key,
button or pen contact counts as released only once its release is written
to uinput, on the device that got the press: a release that failed is sent
again by the next held-input snapshot, by cleanup or by the next session's
first snapshot, instead of leaving a key repeating. Then
it gives the desk back before anything that can hang: it locks the session
again if it was locked before, and turns the desk's monitors back on if the
session turned them off (they come back showing the lock screen, never the
unlocked desktop). Only then does it stop the video and sound pipelines,
waiting at most 5 s for each (`pipelineStopWait`): on 2026-11-24 a teardown
after a resume never returned, and with the old order the desk stayed dark
with every window on the tablet's screen while the next connection waited
for the cleanup. A teardown it stops waiting for goes on in the background,
tracked by the watchdog (see "Staying up"). Last it stops the screen cast,
restores the monitor layout and releases the idle inhibitor. Each of these
phases has its own 10 s for its D-Bus calls. When a new connection
replaces the session (the tablet roamed between networks), the old session
skips that relock and hands it to the new one, because locking between the two
would flash the lock screen and empty GNOME's clipboard. `sessionControl`
(`daemon/sessioncontrol.go`) keeps that duty safe: a new connection replaces
the running session only after its `hello` arrives, so one that drops or
stalls before then leaves the old session in control; and if a replacement
still fails before it took the relock over, the last session to end locks the
desk. From the `hello` on, the new connection reads its WebSocket, so it
answers the client's pings while it waits for the old session's cleanup:
on 2026-11-25 it read nothing during that wait, and the tablet gave up with
"sent ping but didn't receive pong". A client that leaves during the wait
gets no session, so the desk is not unlocked only to be locked again. A
client that sends more control messages than its session takes (64 waiting)
is disconnected, since a reader waiting for room would answer no pings and
miss the client leaving; clients send them only when the user acts. A
session that locks the desk as it finishes stays in control until the lock
is done, so a connection that comes meanwhile waits for it instead of
unlocking the desk under the lock, and a stopping daemon waits for it too.
When another device's connection replaces the session (the laptop connects
while the tablet streams), the old connection hears so at once, before the
cleanup: an `error` with reason `replaced` naming the new device. Its client
then ends the session instead of reconnecting, which would take the desk
back. The control reader reads with the connection's context, not the
session's, so the connection outlasts the replaced session long enough to
say so. The session's own messages to the client get a context of their own
too (`session.send`), and it sends nothing once it has ended: coder/websocket
closes a connection whose write's context ends during the write, which a
clipboard image going out in parts as the session is taken over would
otherwise do, and the notice would be lost. An image stops between parts once
the session has ended, and a message that waits behind another for longer
than its own deadline gives up without writing (`ControlConn.Send`). A
reconnect of the same device is not told. A resize or scale change
that finds the old video pipeline still stopping after `pipelineStopWait`
ends the session instead of starting another encoder on the same capture,
which could put two encoders' frames on one stream. If logind's
`LockedHint` cannot be read, the session counts as locked; a locked session
also counts as locked when the unlock call fails, since a reply lost on the
way may hide an unlock that worked, and locking a desk that stayed locked
changes nothing. Running apps are
left alone. When the daemon stops, it waits for the running session's cleanup
before closing D-Bus and the input devices.

## Screen capture

`desktop/screencast.go` uses `org.gnome.Mutter.ScreenCast`, the API
gnome-remote-desktop uses: `CreateSession`, `RecordVirtual` (or
`RecordMonitor(connector)` for the fallback) with `cursor-mode = embedded`
(the pointer drawn into the frames) or, for a client that draws the pointer
itself, `metadata` (below), then `Start`, and waits for the stream's
`PipeWireStreamAdded` signal (subscribed before `Start`) for the PipeWire node.
The stream's `Parameters` give the monitor's logical position and size for the
pointer map. `pipewiresrc path=<node>` reads the node from the user's PipeWire
daemon; no file descriptor is passed. Mutter stops the cast when the D-Bus
connection that created it closes, so a crashed daemon leaves nothing behind.

The screen-cast session belongs to a remote desktop session
(`org.gnome.Mutter.RemoteDesktop`), which types the client's text (Input,
below): `RemoteDesktop.CreateSession`, its `SessionId` property, then
`ScreenCast.CreateSession` with `remote-desktop-session-id` set to it. Mutter
then starts and stops the cast only through the remote desktop session
(`Start`, `Stop`; the screen-cast session's own answer "Must be started from
remote desktop session"), so `Capture` calls those, and the two sessions
end together: stopping either from GNOME's indicator closes both. If
Mutter makes no remote desktop session, or refuses a cast in it, the session
gets the plain screen cast of before, logs a warning and cannot type text
(`keysyms` stays unset). Mutter cannot stop a remote desktop session that
never started; one left by a cast that failed before `Start` goes with
desklinkd's bus connection and holds nothing until then (only `Start` makes
its virtual devices and the indicator's handle).

GNOME's screen-sharing indicator looks the same either way: GNOME Shell
shows one indicator for every handle that is not a recording, and its stop
button stops each (`js/ui/status/remoteAccess.js`). Mutter gives the remote
desktop session a handle of its own besides the cast's, which changes
nothing visible, and animations stay on (`disable-animations` is not set).

The ScreenCast portal is not used: it asks the user at the desk, and when
GNOME drops its restore token (after a monitor change, for example) the next
remote session would wait for a dialog nobody can answer. desklinkd runs in
the user's own session, which may call Mutter directly; the pairing PIN is
what authorises a device (see [security.md](security.md)).

### The pointer apart from the video (`video/cursorhook.c`, `daemon/pointerapart.go`)

With the pointer in the frames, every move of it waits for the whole round
trip: Mutter repaints, the GPU encodes, the frame crosses the network and
the client decodes and shows it. A client that draws the pointer itself
(`hello.pointer`, the tablet) gets casts with `cursor-mode = metadata`
instead, when desklinkd can read that metadata (`video.CursorHookReady`),
and `session.pointer` says so; the client then moves its copy with its own
input at once (docs/android.md). The laptop client does not ask: its own
mouse pointer stands in for the desk's.

Mutter then leaves the pointer out of the frames and describes it in each
PipeWire buffer's `SPA_META_Cursor`: its position in the cast's pixels and,
when it changed, a bitmap (RGBA, premultiplied) with its hotspot; a hidden
pointer, or one off a mirrored monitor, is a transparent 1x1 bitmap. When
only the pointer changed, the buffer carries no pixels. pipewiresrc drops
such buffers ("Buffer is empty, dropping this") and passes on no bitmap at
all, so desklinkd reads the metadata where every buffer passes: it defines
`pw_stream_dequeue_buffer` itself (`cursorhook.c`) and the Makefile links
desklinkd with `-Wl,--export-dynamic-symbol=pw_stream_dequeue_buffer` (cgo
refuses the flag in `#cgo LDFLAGS`; `make build` fails when the symbol is
not exported). The pipewire plugin, loaded later, then binds to desklinkd's
function ahead of libpipewire's; it calls libpipewire's own (found with
`dlopen(RTLD_NOLOAD)` and `dlsym`), reads the metadata and returns the
buffer unchanged. The structs are PipeWire's stable ABI, declared in the
file so the build needs no pipewire-devel. Measured on this desk
(2026-11-27, Mutter 51.1, PipeWire 1.6.12): two seconds of pointer movement
over a mirrored monitor gave 115 position reports and 8 shapes, and 49
encoded frames in 3.3 s, since moving the pointer no longer makes frames.
`TestLivePointerApart` (build tag `cursorprobe`, outside `make check`; its
comment has the command) repeats that check on an unlocked desk.

Without the exported symbol (a test binary, `go build` by hand) desklinkd
logs a warning at start and every client gets the pointer in the video. If
a later pipewiresrc stopped calling `pw_stream_dequeue_buffer`, no shape
would arrive and the tablet would draw a plain arrow where its input put
the pointer; desklinkd does not detect that.

The hook hands each report to the session (`video.SetCursorHandler`; an
unchanged position is not reported twice), which keeps only the newest
position and the shape not yet sent (`cursorRelay`) and sends from its own
goroutine: the shape as a `cursor` message over the control connection,
with how much of the frame's width one of its pixels covers, and the
position as a cursor datagram (UDP type 10), in 0..65535 across the frame
like the absolute pointer records (`cursorFrame`: the captured monitor's
place inside the frame, as in `pointerMap`, and its size in the cast's
pixels, its logical size times its scale in the logical layout mode). The
last position goes out again every 500 ms while the pointer rests.

The session keeps its own copy of where the client's input put the pointer
(`clientCursor`, Input below). When something else moves the pointer, as
someone at the desk, the report counts only once the client has sent no
pointer input for 300 ms (`pointerIdle`): the session's copy then moves
there, as the client's own copy does after the same time, so the client's
next move starts from the same place on both sides instead of jumping back.

### The session's own screen

A desk monitor streamed to a tablet is the wrong size: a 27-inch 2560×1440
monitor at 100 % shrinks to about 40 % on an 11-inch tablet, with black bars
for the other aspect ratio. A session can therefore get a virtual monitor of
exactly the client's size and rate (the top of its quality ladder, such as
2560×1600 at 120 Hz). Clients ask for their stream view's size in physical
pixels (the tablet's screen in either orientation, the laptop's window or
monitor), so the own screen reaches the client's screen pixel for pixel.
Mutter creates it from the stream: the pipeline puts
`video/x-raw(memory:DMABuf),width=…,height=…,max-framerate=…/1` after
`pipewiresrc`, and Mutter adds a "Virtual remote monitor" (`Meta-0`) of that
mode to the right of the others once the format is negotiated. Lower quality
levels keep the monitor's size and let `vapostproc` scale the stream. A
portrait screen gets the landscape ladder turned on its side (`ladder`), so
its rungs correspond to the landscape ones, and a `start` level remembered in
the other orientation is turned before the host looks it up (`turnedLike`).

Adding a monitor is not quiet: Mutter has no saved configuration for "the
desk's monitors plus a virtual one", so it lays the whole set out from
scratch, moving the desk's monitors for a moment (they flicker, and windows
can hop to another monitor). The session puts them back at once
(`desktop.PlanVirtual`: the layout from before the cast, the virtual monitor
right of the rightmost monitor), polling every 50 ms for the new monitor.
GNOME offers no way to avoid the moment: a configuration Mutter would reuse
can only be saved with the persistent method, which shows "Keep these display
settings?" at the desk. That is why `auto` uses the virtual screen only when
nobody is at the desk.

When the session was locked as the client connected, nobody is at the desk,
so the session turns the desk's monitors off instead of putting them back
(`DisplayLayout.Only`): it applies, with the temporary method, a
configuration whose only logical monitor is the virtual one, at 0,0 and
primary. Mutter disables every monitor that a configuration leaves out, and
it accepts a configuration only if the layout starts at 0,0 and has one
primary. GNOME then moves every window onto the virtual screen, so a window
left on the desk, such as a terminal that moved there when an earlier
session's virtual monitor went away, shows up on the client. If Mutter
refuses the configuration, the session falls back to the desk's layout with
the virtual monitor primary to its right. When the desk was unlocked,
someone may be there, and its monitors stay on as they were.

Taking a monitor out of the configuration does not switch it off by
itself. Mutter turns off the outputs of left-out monitors only when a
physical monitor draws its next frame (`configure_disabled_crtcs`, called
from the frame path in Mutter 51.2), and with the virtual monitor alone no
physical monitor draws, so until 0.86.9 the desk kept showing the frame from
just before the switch (seen on 2026-12-19: the wallpaper and a top bar
without extensions, drawn just after the unlock, on a DP-2 that Mutter no
longer listed as on, while KMS still had its CRTC active on one unchanging
framebuffer). After every layout that turns the desk off, the session
therefore sets Mutter's `PowerSaveMode` to 3 and back to 0
(`desktop.Bus.TurnOffLeftOut`): entering power saving switches off every
output on the GPU, and leaving it lights only the monitors that draw again.
Virtual monitors keep drawing during power saving, so the client's picture
goes on. If the call fails, the session logs a warning and goes on with the
desk showing that frame.

The session sets the virtual monitor's scale (`hello.scale`, 200 % by default
and also when the hello asks for one outside 1 to 3, the nearest scale Mutter
supports), so a 2560×1600 tablet gets a 1280×800-point interface. A `scale`
message changes it during the session (`desktop.RescaleVirtual`): the desk's
monitors stay as they are at that moment, including changes made at the desk
during the session, and only the virtual monitor gets the new scale, right of
the rightmost desk monitor; desk monitors the session turned off stay off,
with the virtual monitor alone at 0,0. A scale that rounds to the current one
changes nothing. Otherwise the session maps input again and restarts the
pipeline, because Mutter's cast of the virtual monitor stops delivering frames
after a scale change. Either way it resends `session` with the applied scale.
It makes the virtual monitor primary (GNOME's top bar, overview and
notifications move to it), also beside an unlocked desk
(`session.primaryWanted`): a session has its own screen only when the
client asked for it or nobody was at the desk. Until 0.59 the desk kept the
primary unless it was locked, so a client that asked for its own screen
beside an unlocked desk got an extra monitor with only the wallpaper, and
Super opened the overview on the desk, out of the client's sight. A
`primary` message moves the primary during the session
(`desktop.MovePrimary`): onto the virtual monitor, or back onto the desk
monitor that had it before the session, or the first desk monitor if that
one has gone, for a client used as an extra monitor at the desk. Nothing else moves,
so windows stay where they are. The session counts the move as its own
change: if the desk was still laid out as the session arranged it, the
arrangement now includes the move, so the end of the session restores the
layout from before the session, its primary included, as it would have
(below). With the desk's monitors off the virtual monitor stays primary, the
session refuses to move it and reports no `primary`, so clients show no
switch. A primary set this way survives a scale
change and a resize, and so does the client's choice to give it back: a
session that places its screen again uses the client's last choice, and
before any choice the default. Clients remember both switches per host and
send them in the next `hello` (`primary`, `desk_off`), and the session takes
them as if the client had sent `primary` and `desk` messages
(`session.rememberChoices`): the own screen starts with the primary on the
desk, or with the desk's monitors off, which the client may turn on again.
A desk the session found locked stays dark whatever the hello says.

A `resize` message gives the own screen a new size when the client's view
changed, as when the tablet rotates (`session.resizeOwnScreen`). Mutter
takes a virtual monitor's mode from the stream's caps only as the cast
starts, so the session stops the pipeline and the cast and starts both again
at the new size: if the session's desk monitors are off, it first turns them
on, as at the end of a session (`turnDeskOn`), so Mutter is never left
without a monitor; then it stops the cast, waits until the virtual monitor
has left the layout, starts a new virtual cast and pipeline, and places the
new screen with the same scale, the
desk's monitors off again if they were (found locked or turned off by the
client) and the client's primary choice. The quality ladder starts again for
the new size on the same rung from the client's quantizer, input maps onto
the new screen, relative motion is measured on the new size, and the session
resends `session`. The new quality controller keeps the old one's RTT
baseline and the lockout of a failed upward move, and counts reports only
2 s after the restart (`QualityController.Follow`), since the new pipeline
starts with a keyframe whose burst looks like congestion. Windows on the old
screen move to the primary monitor as it goes: with the desk's monitors off
they all come back to the new screen, but beside an unlocked desk they land
on the desk. A size the screen has already changes nothing; a mirroring
session refuses the message. Turning the desk's monitors on and stopping the
old cast run to the end even when the client leaves or another session takes
over meanwhile (godbus would not even send a call whose context has ended,
and a cast the session no longer knows would keep its virtual monitor, and
the desk dark, until desklinkd restarts); no new screen starts then. If the
new cast or pipeline cannot start, the session ends and its cleanup gives
the desk back. Each request restarts the screen, so clients wait until their
view's size has held for a moment before they send one.

Mutter gives a new virtual monitor the lowest `Meta-N` it does not list, so
once the old screen has gone the new one is `Meta-0` again; only an old
screen Mutter still listed when the wait timed out (`closedVirtual`) is
never taken for the new one, until Mutter stops listing it. Until 0.54.1
every closed screen's connector was skipped, so after a rotation the session
never found its new screen ("virtual screen did not appear in the layout"):
the screen kept Mutter's scale, and the session lost its connector, which
crashed gnome-shell at its end (below). A session that never found its
connector still turns the desk on with the one monitor on that is neither
the desk's nor a closed screen (`ownConnector`), and waits after stopping
the cast until no monitor but the desk's is listed.

On a desk the session found locked this means the desk's monitors come on
for the moment the screen is replaced, about a second, often less than a
monitor needs to show a picture again: they show the unlocked desktop that
the session otherwise keeps dark, with every window on it. Mutter cannot be
left without a monitor, and starting the new virtual monitor first would
make Mutter lay out every monitor again too, so the desk would flash either
way. Someone at the desk can glimpse the desktop during a rotation of the
tablet or a resize of the laptop's window; the desk's keyboard and mouse
work on the unlocked session all along, dark screens or not
(docs/security.md).

Beside the own screen, a `desk` message turns the desk's monitors off during
the session (a mirroring session uses a stand-in, "Screens Off while
mirroring" below), as for a desk the session found locked (`DisplayLayout.Only`), so GNOME moves every
window onto the client's screen: on Wayland nothing outside GNOME Shell can
move another program's windows, so this is the way to bring windows left on
the desk to the client. Turning them on again applies the layout from before
the session with the virtual monitor to its right, and GNOME puts the windows
back on the monitors they came from. Either switch restarts the video
pipeline on the same cast, as a scale change does: Mutter's cast of the
virtual monitor stops delivering frames when the layout changes around it
during the cast (with the desk turned off it sent two frames in the next
30 s, so the client's picture froze, through 0.63). Only a session whose client turned the
monitors off turns them on: a session that found the desk locked keeps them
dark, because the desk is unlocked while it runs, until someone locks the
computer and unlocks it at the desk ("Locking during a session"). Placing
the screen again keeps them off, and the end of the session turns them on as for a locked
desk (`session.giveDeskBack`). Input maps onto the virtual monitor's place in the
desktop like onto any monitor (below); with the desk's monitors off, that
place is the whole desktop.

At the end (`session.giveDeskBack`, before the pipeline stops), a session
that turned the desk's monitors off first turns them on again while the
virtual monitor still exists: the pre-connection layout, its primary included, with the virtual
monitor to its right, so Mutter is never left without a monitor
(`session.closeOwnScreen` does the rest once the pipeline has stopped). It skips
that step if Mutter has already closed the cast by itself (someone stopped
it from GNOME's screen-sharing indicator, the desk locked, or its PipeWire
stream failed), which `Capture.Open` sees because the cast's stream object
has left the bus. It asks for the stream, not the session: a screen-cast
session of a remote desktop session stays on the bus when only its stream
fails (Mutter 51, `on_stream_closed`).
Mutter frees the virtual monitor as soon as the cast closes but updates its
monitor list only later, when idle; until then it still reports the virtual
monitor, and a configuration applied in between crashes gnome-shell (Mutter
51, `meta_monitor_get_gamma_lut_size` on the freed monitor; on 2026-11-25
`meta_logical_monitor_get_scale`, when a session that had lost its screen's
connector restored the desk without waiting). So nothing applies a layout
after a virtual cast stops until `waitVirtualGone` sees the monitor leave
Mutter's list. Mutter turns
the desk's monitors on by itself, and the steps below run once the virtual
monitor has left the layout. Then it
stops the cast; the virtual monitor disappears and Mutter returns the desk's
monitors to the user's saved layout by itself. The session reapplies its
pre-connection layout only if that differs and the desk's monitors were still
laid out as the session arranged them just before the cast stopped
(`desktop.DeskUnchanged`); for a desk the session turned off, that means
every desk monitor was still off. If someone changed them during the
session, for example by plugging in a monitor, the session leaves the layout
to GNOME, which configures the connected monitors once the virtual one has
gone (below). If no desk monitor is on once the cast has stopped, the session
applies the pre-connection layout whatever changed. Mutter puts each window
back on the monitor it was opened on or last moved to by hand when that
monitor is on again, so windows from the desk return to it; the others move
to the desk's primary monitor when the virtual screen goes.

If desklinkd dies during a session, its D-Bus connection closes and Mutter
stops the cast. Destroying the virtual monitor makes Mutter configure the
remaining monitors itself: the user's saved configuration for the connected
monitors, otherwise a left-to-right layout of all of them, so the desk's
monitors come back on, though not in a pre-connection layout that was never
saved (Mutter 51: `on_virtual_monitor_destroyed`,
`meta_monitor_manager_ensure_configured`). A daemon that hangs without
exiting keeps the cast running, and the desk dark, until it is stopped.

A mirrored monitor is the hello's `monitor`, the client's last choice for
this host, when that monitor is on; otherwise `monitor` from the config when
it is connected, otherwise the monitor whose current shape is closest to the
client's, the primary one on a tie (`DisplayState.BestFit`): on a laptop with
a 16:9 external monitor and a 16:10 panel, a 16:10 tablet mirrors the panel.
Every `session` message lists the monitors that are on (`monitors`, without
the session's own screen) and the one mirrored (`mirroring`), for the
clients' monitor pickers. A `mirror` message switches a mirroring session to
another monitor that is on (`session.switchMirror`): the new cast starts
before the old one stops, so a monitor Mutter cannot record leaves the
session as it was; then the pipeline restarts on the new cast, input maps
onto the new monitor's place, and the session resends `session`. Mirroring
ignores the client's rotation: the stream keeps its size, and the client
letterboxes it.

### Screens Off while mirroring

A mirrored monitor has to stay on: Mutter casts what a monitor shows, and
GNOME draws no frames for monitors in power save, which is why the session
wakes them first. So a mirroring session turns the desk's monitors off with
a stand-in (`session.enterStandIn`): a virtual monitor of the size the
mirrored monitor shows the desktop at (its mode, turned when the monitor is
rotated, `DisplayState.ShownSize`), at the top quality level's rate, placed
alone at the monitor's scale with `DisplayLayout.Only`, as the own screen of
a locked desk is. GNOME moves every window onto it, those of the mirrored
monitor to the same places, so the client sees what mirroring showed while
the desk is dark. The session still reports `screen` `mirror` with the
monitor as `mirroring`, `desk_off` true and no monitor in `monitors`, so
clients keep their letterboxed picture and offer no other monitor until the
desk is on (a `mirror` message is refused meanwhile). `scale`, `primary` and
`resize` apply to the own screen only, as while mirroring, and the mouse
scale is the monitor's, which the stand-in shares.

The stand-in's cast starts before the mirror's stops, so a cast Mutter
cannot start leaves the session mirroring. Then the pipeline restarts on the
stand-in, which makes Mutter add it and lay out every monitor once (the desk
flickers, as for the own screen), and the session makes it the only monitor.
If Mutter refuses that layout, the stand-in would be an empty screen beside
the desk, so the session mirrors the monitor itself again and reports why
(`placeNewScreen`). Turning the desk on (`leaveStandIn`) gives it back as the
end of a session does (`leaveOwnScreen`: the monitors on while the stand-in
still exists, then the layout from before), which puts the windows back on
their monitors, and mirrors the monitor again, or the best one left if it
has gone. Each switch replaces the cast, so the picture pauses for about a
second.

A hello with `desk_off` gives a mirroring session its stand-in from the
start, and so does a `stream` switch to mirroring while the client has the
desk off. A switch from a stand-in to the own screen gives the desk back
first, then places the own screen with the desk off. Unlike the own screen
of a session that found the desk locked, a stand-in's desk may always come
on again: a client that mirrors a locked desk shows the unlocked desktop at
the desk anyway, as without Screens Off. The end of the session turns the
desk on before the stand-in goes, as for the own screen (`giveDeskBack`).

### Locking during a session (`daemon/lock.go`)

GNOME closes every screen cast while the computer is locked (see the lock
screen under "Typing text"), and its lock screen covers every monitor, the
client's own screen included: one login session cannot be locked at the desk
and unlocked on the client. So a session that found the desk locked keeps
the desk dark, and the way to use the desk during it goes through the lock.
Someone at the dark desk presses Super+L, or the client sends `use_desk`
(Use the Desk, offered while `session.use_desk` says the session keeps the
desk dark), which locks the computer through logind. GNOME stops the cast,
Mutter takes the own screen out of the layout and turns the desk's monitors
on with the lock screen. Whoever types the password there gets the desk,
and the client its screen beside it.

The session watches logind's `LockedHint` twice a second (`watchLock`,
`desktop.Bus.Locked`, which looks the session up once). A pipeline that
fails is first given 2 s to show a lock (`pipelineFailed`, `lockSettle`),
because the cast may close before `LockedHint` changes; a pipeline the
session has replaced or stopped no longer counts. When the computer locks,
the session pauses (`pause`) instead of ending:

- It stops the client's input first (`pauseInput`: injection holds a read
  lock, so once the write lock is taken none is under way) and releases
  every key, button and pen contact the client held, so no key of the
  client's reaches the lock screen and none repeats there. Text to type is
  refused, and so are `launch`, `stream`, `scale`, `primary`, `desk` and
  `mirror` (`allowedWhilePaused`); a `resize` sets the own screen's size
  for when it comes back, and quality changes only set the next pipeline's.
- It stops the pipeline and lets the cast go. For a virtual screen it waits
  until Mutter has taken the monitor out of the layout (`waitVirtualGone`);
  if the desk's monitors are then still off, it turns them on as before the
  session (`restoreDesk`). Nothing else in the layout changes.
- It keeps the client's connection, the sound, the microphone and the
  keepalives, and resends `session` with `paused` `locked`, the screen it
  will show again and no switches.

When `LockedHint` turns false the session shows its screen again (`resume`):
the same kind of screen as before the lock, a new virtual cast or the
monitor it mirrored, tried again for up to 3 s while GNOME still refuses
casts as it puts the lock screen away (`startCaptureAgain`). The client's
input was dropped, so an unlock the session sees came from the desk, and
whoever typed the password is there (`handToDesk`): the session counts as
one that found the desk unlocked, owes no relock and forgets `lock_after`,
so the desk stays unlocked when the client leaves; the desk's monitors stay
on, the client's screen goes right of them, and GNOME's top bar stays on the
desk. Placing the new screen makes Mutter lay out every monitor once, so the
desk flickers as at any Second Desk start. Screens Off and Primary screen
then work as beside an unlocked desk.

The client may unlock the computer itself while paused (`unlock`, Unlock
from Here), for a lock it did not mean: the session records the relock,
unlocks through logind as a session start does, and shows its screen as
before the lock, the desk's monitors off beside the own screen as for a desk
found locked. The desk shows the desktop for the moment between the unlock
and the new screen's layout, as at every connection to a locked desk. An
unlock whose reply was lost still counts as the client's when the watch sees
it. A client that disconnects while paused leaves the desk locked and lit.

Locking with the desk lit (an unlocked desk, or mirroring) pauses the session
the same way and brings it back beside the desk after an unlock there. A
reconnect while paused (the tablet changed networks) is a new session that
unlocks the desk and turns it dark again, as any connection to a locked desk
does.

### Changing the stream during a session (`daemon/stream.go`)

A `stream` message carries the stream part of a hello (the quality preset,
the codec, and own screen or mirror), so a client applies a setting changed
in its session sheet without connecting again; `session.stream` tells
clients the host takes it. The session changes only what differs
(`session.switchStream`):

- **Preset.** The quality controller is replaced by one for the new
  quantizer, rate, auto and fixed flags, with the same ladder top (the
  client's screen) and what the old one learned about the connection
  (`QualityController.Follow`). Auto starts at the level the client
  remembers for the network, or keeps the old controller's rung. A preset
  that changes only the quantizer sets it on the running encoder, which
  starts a new sequence with a keyframe; a level of another size or rate
  restarts the pipeline on the same cast. The own screen keeps its mode, as
  for every rate change.
- **Codec.** The pipeline restarts on the same cast with the other encoder,
  and clients replace their decoder when `session` names another codec.
- **Screen.** The session replaces the cast (`session.switchScreen`).
  Leaving the own screen gives the desk back as the end of a session does
  (`leaveOwnScreen`: `giveDeskBack`, then `closeOwnScreen`): monitors the
  session turned off come on while the virtual monitor still exists, and
  the layout from before the session returns once it has gone. The session
  then mirrors the message's `monitor`, or the best fit, with no capture
  size on the pipeline. A desk the session found locked comes on showing
  the unlocked desktop, as for a client that asks to mirror from the start.
  Going the other way, the session stops the mirror's cast and starts a
  virtual one, recording the desk's layout again, and places the new screen
  as at the start, with the client's primary and desk choices; if Mutter
  cannot add it, the session mirrors the same monitor again and reports
  why. `auto` resolves as at the start: the own screen only when the
  session found the desk locked.
- **Sound.** `audio` starts the desktop's sound for the client, moving it
  to the DeskLink output as for a hello that asks (see Sound), or stops it
  and makes the desk's own output the default again, as the end of a session
  does (`session.switchAudio`), whatever the picture's switch did. A route a
  stop could not undo is undone before the sound starts again, so the output
  to restore is never lost. The sound goes through `soundRouter`, which
  tests replace so they never change the default output of the machine
  running them.

A switch that fails once the old pipeline has stopped ends the session, and
its cleanup gives the desk back; one the session survives is answered with
`error` and then `session`, so the client shows what the session really
does.

## Staying up

desklinkd runs in the user's GNOME session, so two things keep it reachable:
systemd restarts the daemon while the session runs, and GDM opens a session
whenever there is none.

The user unit (`host/deploy/desklinkd.service`) restarts desklinkd after any
exit (`Restart=always`), waiting 2 s at first and up to 30 s between
attempts (`RestartSteps`, `RestartMaxDelaySec`), and never gives up
(`StartLimitIntervalSec=0`). It is `Type=notify`: desklinkd sends `READY=1`
once its control server and local socket listen (`daemon/watchdog.go`), then
asks its own `/health` every 10 s, pinned to its certificate, and sends
`WATCHDOG=1` each time that answers and no tracked operation has stalled:
a session's cleanup, a pipeline teardown cleanup stopped waiting for, the
start of a GStreamer pipeline (GStreamer changes its state synchronously,
where cancelling the session cannot reach), or the handling of a client's
control message or of a quality level change, that has run more than 30 s,
or a session's setup that has run more than 2 min (`daemon/stall.go`). A
session notices that it has ended only in its control loop, so a setup step
or a message whose handling hangs would otherwise keep the session, its
screen cast and its unlocked desk forever, with the next connection waiting
for it. Every setup step that waits on another process has a deadline of its
own: calls to Mutter's display configuration get 10 s when their caller gave
none (`boundedDisplay`), waking the display 5 s, moving the sound to the
DeskLink output 10 s. So an ordinary timeout fails the session and runs its
cleanup, and only a wait that nothing can cancel reaches the 2 min. A daemon
that hangs is
therefore killed (SIGABRT, so Go prints every goroutine's stack to the
journal, which names the call that hung) and restarted within
`WatchdogSec=30`. Its screen cast closes with its D-Bus connection, so Mutter
removes the virtual monitor and turns the desk's monitors on by itself
("If desklinkd dies during a session" above). A session that unlocked a
locked desk records the login session in `state.json` (`relock_session`)
before it unlocks the desk (when the desk is locked, its lock state cannot
be read, or the relock was handed over) and until the desk is locked again;
the state store keeps a change in memory only once the file is written, so
a save that failed is not mistaken for done when it is retried. So the next start locks a desk that a
killed or crashed run left open; a record from an earlier login is dropped
instead, so a session someone just opened is never locked. The probe goes to the control server's address, or to
127.0.0.1 when it listens on every address; if `allowed_subnets` leaves that
address out, the watchdog only checks that the process runs. The unit is
`PartOf` and `Requisite=graphical-session.target`: it stops with the session,
and a restart after the session ended fails instead of leaving a daemon that
would serve the next login with the old session's environment. The next
login starts it again. `ConditionUser=!gdm-greeter` and `!@system` keep it
out of the login screen's own session: the RPM's preset enables the unit for
every user, GDM's greeter user included, and a desklinkd started there
fought the user's for ports 9443 and 9444.

When the session ends (gnome-shell crashed, someone logged out) or the
computer boots, GDM shows its login screen and desklinkd is not running.
`desklinkd autologin on` makes GDM log the user in by itself, with both of
GDM's mechanisms, because neither covers everything:

- **Automatic login** (`AutomaticLoginEnable`, `AutomaticLogin`) logs in at
  once, but only once per GDM start (`did_automatic_login` in GDM 51's
  `gdm-manager.c`), so after a crash the login screen would wait.
- **Timed login** (`TimedLoginEnable`, `TimedLogin`, `TimedLoginDelay`, 10 s
  unless already set) logs in whenever the seat's login screen has been idle
  that long, at boot and after a session ended alike. Typing or picking
  another user on the login screen stops the countdown.

Both open the session through PAM's `gdm-autologin` service, so desklinkd
locks it at once (`autolock.go`): when logind's `Session.Service` is
`gdm-autologin` and the session started less than two minutes ago, it calls
`Session.Lock` every 2 s until `LockedHint` is set, for up to 30 s, because
GNOME Shell may not be listening yet. GNOME fades every new lock to black
(`ScreenShield.activate` always passes `fadeToBlack`), and gsd-power then
turns the monitors off, so someone at the desk after a reboot would find a
dark screen. desklinkd therefore moves its uinput pointer one pixel and back,
1 s and 3 s after the lock took (`showLockScreen`): GNOME counts that as user
activity, as it would a key press, lifts the black lightbox without
unlocking, and the lock screen stays until GNOME's usual idle blanking. No
D-Bus call does this in GNOME 51: `org.gnome.ScreenSaver` has no
`SimulateUserActivity`, and Mutter's `IdleMonitor.ResetIdletime` refuses
unless `MUTTER_DEBUG_RESET_IDLETIME` is set. A client's connection unlocks it as
usual and the session's cleanup locks it again. A daemon started later in the
day never locks the desk. Set `lock_after_autologin` to `false` for a machine
that logs in automatically on purpose and should stay open.

`desklinkd autologin on|off` writes `/etc/gdm/custom.conf`, the file GNOME
Settings' Automatic Login switch writes, through the hidden root command
`desklinkd gdm-login --user NAME on|off` run with `pkexec`: one
administrator's password, asked by GNOME's dialog in the session or in the
terminal over SSH. If pkexec fails, the error prints the same command for
`sudo`. `desktop.SetGDMLogin` changes only those keys of the `[daemon]`
section, in place, so the file keeps its other settings, comments, mode and
SELinux label; `off` turns off only what names this user. GDM reads the file
when it starts, so a change applies from the next boot.

Without either, desklinkd does not run until someone logs in, so a client
finds the computer on but refusing connections on port 9443, and the app says
so (docs/android.md, Wake-on-LAN). The daemon warns at startup when neither is
on, or when only automatic login is (a crash would then leave the desk at the
login screen); `desklinkd pair` shows it among its checks, and
`desklinkd autologin` alone explains the setting.

## Addresses and discovery

`/health` and the pairing code list every IPv4 address a client may use
(`daemon.addresses`: interfaces that are up, not container or VM bridges,
inside `allowed_subnets`, the advertised one first), so a client paired at
home also knows the office or VPN address. desklinkd also announces
`_desklink._tcp` with mDNS through Avahi's D-Bus API on every interface
(`desktop/mdns.go`), carrying the certificate fingerprint; Avahi withdraws it
when the daemon's D-Bus connection closes. Without avahi-daemon the
announcement is skipped with a warning.

## Keeping awake after a session (`daemon/keepawake.go`)

A running session keeps the computer awake with an idle inhibitor. So that a
job started from the client (a build, an agent in a terminal) can go on after
disconnecting, the client may ask (`hello.keep_awake`, or `keep_awake` during
the session) to keep the computer from suspending for 1 to 1440 minutes, or
until a client connects again. When the last session ends, the host takes
`org.gnome.SessionManager`'s inhibitor with only the suspend flag: the desk
still locks and the screen still blanks, only GNOME's automatic suspend
waits. The next session, the time running out, the daemon stopping, or
unpairing the device that asked for it releases it; a session that was
replaced leaves it to the one that took over, and a session ended by
unpairing its device does not take it.

`keep_awake` -2 (Sleep) does the opposite: when the last session ends, the
host asks logind to suspend the computer (`Manager.Suspend`, which logind
allows the user of an active local session without polkit) after 20 s
(`suspendGrace`). A paired device's connection that is admitted within that
time stops the countdown at once (`keepAwake.deferSuspend`): waiting for a
replaced session's cleanup, the hello and unlocking the desk can take longer
than the grace period. Its session's start then cancels the suspend, so a
client that lost its network and reconnects keeps the computer running; a
connection whose session never starts (its client left during the wait)
schedules it again with a fresh 20 s. A client that does not reconnect finds
the computer asleep, and Wake-on-LAN brings it back.

`lock_after` (in `hello` or during the session) locks the desk when the
session ends even when it was unlocked as the client came, as for a desk
the session found locked, but only when no session takes over
(`sessionControl.leave`). A session that takes over, such as the same tablet
reconnecting after a network change, is not handed it: it would count the
desk as found locked, turn the desk's monitors off and keep them off, and
pick the own screen for `auto`. A desk the session found locked is still
handed over as before. When the session ends with nobody taking over, the
desk locks; a client that reconnects after that finds a locked desk, and its
new session treats it like any desk it finds locked (own screen for `auto`,
desk monitors off): that is what locking it means. `lock_after` is recorded
in `state.json` like the relock of a desk found locked (`noteRelockOwed`), so
a desklinkd that dies before the session ends locks the desk on its next
start (`relockLeftover`); turning it off during the session drops the
record, and a session that a successor replaces drops it too, since the
successor records its own if its client asks.

## Session history (`desklinkd sessions`)

Each session that started is recorded when it ends in `sessions.json`, the
newest 100: the device, its address, when it started and ended, what it
showed (`session.display`), the lowest quality level the stream went down
to (counting the level it started at) and why it ended (client left, failed with the error, taken over by
another device, reconnected, device unpaired, desklinkd stopped).
`desklinkd sessions` lists them newest first. The journal keeps only
warnings by default, so this is where to look for which sessions ran and
whether the picture was degraded. On a terminal, the ENDED column alone is
coloured by `daemon.SessionEndOf`: green for a normal end (client left,
taken over, device unpaired, desklinkd stopped), yellow for a lost
connection (reconnected, or failed because nothing arrived over UDP) and
red for any other failure. A WebSocket that closes counts as the client
leaving, since the host cannot tell it from a lost network.

## Wake-on-LAN

Clients wake a sleeping or switched-off host with a magic packet to the MAC
that `/health` reports (the interface holding the advertised address). At
startup and in `desklinkd pair`, `desktop/wake.go` reads sysfs and says when waking
cannot work: the interface is Wi-Fi (`wireless/`), its MAC was changed
(`addr_assign_type` not 0, so it is not the address the card listens for
while asleep), or Wake-on-LAN is off (`device/power/wakeup` is `disabled`;
ethernet drivers set it when WoL is armed). The desklinkd RPM installs
`/usr/lib/NetworkManager/conf.d/60-desklink-wake-on-lan.conf`, which makes
NetworkManager arm magic-packet wake whenever a wired connection comes up
(a connection with its own `ethernet.wake-on-lan` keeps it), and arms the
wired cards that are already up with `ethtool -s <card> wol g`. Waking from
power-off also needs Wake-on-LAN enabled in the BIOS, and on some boards
"ErP" or deep-sleep power saving turned off.

## Unlocking

logind lets a session's owner call `org.freedesktop.login1.Session.Unlock`
without polkit, so the host looks up its user's graphical session
(`User.Display`) and unlocks that. GNOME Shell reacts to logind's `Unlock`
signal by dismissing the lock screen. There is no fallback to
`Manager.UnlockSessions`: it unlocks every session on the machine, other
users' included, and the end of the session locks only the user's own again.
If the session cannot be found or unlocked, it stays as it was (the stream
shows the lock screen, where the password can be typed from the client) and
the session warns why. logind's properties are read with
`Properties.Get` under the caller's deadline, since godbus's `GetProperty`
takes no context.

## Monitor layout

DeskLink never changes the desk's monitors' modes, positions or scales: GNOME
users see that as screens switching under them. The exception is a session
with its own screen that found the desk locked, which turns the desk's
monitors off until it ends or someone unlocks the computer at the desk
(above). A mirrored monitor is
streamed as it is and `vapostproc` scales it to the stream with black borders
for another shape. A layout saved in `state.json` by an older version (which
switched resolutions) is reapplied once at startup, only if the monitors
differ from it, and retried with fresh state when Mutter reports it stale.

## Encoder (`internal/video`)

```
pipewiresrc name=capture path do-timestamp keepalive-time=<half a frame> ! [own screen: size caps] ! queue max-size-buffers=2 leaky=downstream !
vapostproc add-borders=true ! video/x-raw(memory:VAMemory),format=P010_10LE,width,height,colorimetry=2:3:7:1 !
vaav1enc rate-control=cqp qp=<5×QP> key-int-max=1024 ref-frames=1 palette-mode=true target-usage=2 ! av1parse ! obu-stream/tu !
appsink sync=false max-buffers=8 drop=false
```

The HEVC variant uses `vah265enc rate-control=cqp qpi qpp b-frames=0` and
`h265parse config-interval=-1` to Annex B access units. Notes on the choices:

- `keepalive-time` makes pipewiresrc resend the last frame when Mutter
  sends none for half a frame interval (`resendAfterMs`: 4 ms at 120 fps,
  8 at 60, 16 at 30); `SetMaxFPS` changes it with the frame rate. The
  frame limiter below keeps a resend only to deliver a frame it dropped, or
  once 100 ms have passed since the last frame it kept (`staticResend`), so
  a still screen is still encoded ten times a second and a forced keyframe
  comes within 100 ms, as with the fixed `keepalive-time=100` before 0.55.2.
- `key-int-max=1024` is the longest GOP the encoders take: losses are
  repaired by forced keyframes, which clients ask for in every telemetry
  report until one arrives, so the periodic keyframe is only a backstop
  (every 17 s at 60 fps, 102 s on a static screen). At 120 frames it was the
  stream's heaviest load: in a minute of mixed desktop work at 60 fps it sent
  30 keyframes, 9.5 of the 13 MB; on a static screen a 272 KB keyframe every
  12 s (195 kbit/s, now 26).
- `target-usage=2` is the speed preset. On Mesa's radeonsi driver (RX 7800
  XT) it encodes a 2560×1600 frame, conversion included, in about half the
  time of the default 4: scrolling 5–8 ms against 13–14 ms (95th
  percentile 8–11 ms against 30–37), video 7–7.6 ms against 10.3–10.9, so
  120 fps fits. It costs 10–25 % more bytes while scrolling, 3 % on video, and
  0.1–0.3 dB on still text. 1 sent ten times the bytes while scrolling; 6
  and 7 take twice as long as 4.
- Rate control stays CQP. VBR looked attractive because changing `min-qp`
  does not restart the sequence, but on this driver `min-qp` and `max-qp`
  take effect only when the encoder reconfigures (a `qp` or `bitrate`
  change, which sends a keyframe), `cpb-size` has no effect, and a VBR
  keyframe uses the quantizer the screen had refined to: up to 695 KB at a
  floor of index 40, and 540 KB in the minute of work above, where CQP at
  index 60 sent the same bytes (6.6 against 6.7 MB). So the encoder offers
  no keyframe-free quality control besides the frame rate, and CQP keeps
  keyframe sizes predictable.
- A pad probe on the source's output (`frameLimiter`, `attachLimiter`)
  caps the frame rate at the client's request by dropping frames that
  arrive sooner than the interval, judged by their timestamps, before the
  queue, so the encoder and the exact-tiles scan get the same frames.
  `videorate` cannot do this: Mutter's screen cast has a variable frame rate
  (`framerate=0/1`), which videorate passes through. `Encoder.SetMaxFPS`
  changes the cap while running. A frame dropped for coming too soon is
  often the screen's last change: when the pointer stops, its final
  position, or the last key typed. Before 0.55.2 nothing sent it until
  pipewiresrc's resend 100 ms later, so below the 120 Hz capture rate (the
  60 and 30 fps levels, a panel held at 60 Hz) the pointer often stopped
  short and jumped to its place a tenth of a second later. Now a dropped
  frame's resend is kept as soon as the interval allows, at most half an
  interval later. The probe tells a resend from a new frame by its memory
  (`resendDetector`): pipewiresrc's resend is a copy of the last frame that
  shares its memory, and each new frame's memory is allocated while
  pipewiresrc still holds the one before, so it never has that address.
  This holds only in the order the source pushes buffers, before the queue
  may drop one, which is why the probe sits on the source; on other sources
  (the tests' `videotestsrc`, whose pool reuses buffers) every buffer counts
  as new.
- `colorimetry=2:3:7:1` is limited range with the BT.709 matrix and
  primaries and the sRGB transfer. Limited range is the range every decoder
  assumes. Full range is signalled in the AV1 header, but the Tab S9's
  Qualcomm decoder ignores it and shows the video as limited, which deepens
  blacks and oversaturates colours; at 10 bits limited range still has 877
  levels per channel. The transfer matches the captured desktop's, sRGB, so
  `vapostproc` converts only the matrix and range. With the BT.709 transfer
  (`2:3:5:1`, before 0.22) it re-encoded the sRGB values through the BT.709
  curve, which lifted every mid-tone (grey 128 became 10-bit luma 528
  instead of 504) and made the stream look washed out on every client.
  `TestConversionKeepsDesktopColours` checks the luma of flat colours on the
  GPU. The encoders signal only the range in the bitstream, so clients
  assume BT.709 for the rest.
- Mesa's `vapostproc` (radeonsi, 26.2.7) writes 8-bit studio levels into
  P010's 16-bit samples (black 16 as 0x1010, no colour 128 as 0x8080), of
  which the encoder keeps the top 10 bits, so every code is 257/256 of the
  standard one: black 64, white 943 instead of 940, a grey's chroma 514
  instead of 512. Read as standard, every grey comes back a level too red
  and too blue, (s+1, s, s+1), so black lights an AMOLED panel faintly
  magenta. The encoder keeps 514 where it codes content (palette blocks
  around text) but rounds flat areas, predicted from the frame's edge, to
  512, so the video mixes both. `vapostproc` has no setting that changes
  this, and the encoders take only NV12 and P010; the tablet's renderer
  undoes the scale (docs/android.md, Sharp Colour), and
  `TestConversionKeepsDesktopColours` pins the exact codes, so a driver
  that changes them fails `make check`.
- `palette-mode` is an AV1 screen-content tool that VCN supports; intra block
  copy is not supported by the driver and is left off.
- Dropping at the appsink would corrupt predicted frames, so it never drops.
- A frame's capture time, which clients use to show the delay, is taken at
  the same probe from the buffer's timestamp (running time when PipeWire
  delivered it) and matched to the encoded frame in order: nothing drops
  frames after the probe and there are no B-frames. The encoder's output
  timestamps cannot be used, because `vah265enc` restamps frames by count
  from 1000 hours.

`NeedIDR` and `req_idr` force a keyframe, at most one per 150 ms. A `quality`
message with a new size stops the pipeline, switches the monitor mode and
starts a new pipeline on a fresh PipeWire connection, so the old pipeline never
sees the capture change size. Starting and stopping happen without holding the
lock the UDP goroutine takes for keyframes and QP changes, so input keeps
flowing during a restart.

## Exact tiles (`internal/tiles`, `video/scan.go`)

Text in the AV1 stream is close to the desktop but not exact, and coloured
text loses colour detail to 4:2:0 before compression. When the client asks
(`hello.tiles`, docs/protocol.md), the host sends the exact pixels of every
64×64 tile of the stream that has not changed for 200 ms (`SettleDelay`;
longer for a tile that keeps changing, below), and says, for every encoded
frame, which of the tiles it sent that frame changed; the video still
carries every change and the first picture.

**Where the pixels come from.** pipewiresrc offers no damage information
(1.6 turns only the cursor position into metadata), so the host compares
pixels. With tiles asked for, the pipeline splits the capture:

```
pipewiresrc ... ! [size caps] ! queue max-size-buffers=2 leaky=downstream ! tee name=split ! <encoder as above, appsink async=false>
split. ! vapostproc name=scanpost add-borders=true !
  video/x-raw,format=BGRx,width,height,pixel-aspect-ratio=1/1 ! appsink name=scan sync=false async=false max-buffers=1 drop=false
```

Both branches run in the one queue's thread, the encoder's first, so the
scan never delays an encoded frame. In 0.50.0 the tee came before the queue
and each branch had a queue of its own, so the two `vapostproc` elements
worked on Mutter's DMA-BUFs in two threads at once; Mesa's VA
post-processor (radeonsi, Mesa 26.2.7) then crashed desklinkd within a
minute of a session, in `compositor_proc_process_frame` or while allocating
a surface. It did not crash on frames from a `vapostproc` offline, which
GStreamer passes as VA surfaces instead of importing them. One thread does
both jobs at the same rate offline (about 90 frames a second either way,
the test source's limit). Without a queue per branch, a sink waiting to
preroll would hold the thread the other branch needs, so both appsinks have
`async=false`. The scan's `vapostproc` scales and letterboxes as the
encoder's does, so a tile lands 1:1 on the stream's pixels, and downloads
BGRx to system memory; `TestScanBranchOnGPU` checks that the scanned pixels
are the source's and carry the timestamps of the frames the encoder
encodes. A probe at the scan's `vapostproc` drops frames before it works on
them while tiles are off (`Encoder.SetScanning`); the frame limiter at the
source has already dropped the frames above the encoder's rate. The appsink callback maps each frame through
C and releases it at once (the buffer trap in AGENTS.md); the tracker keeps
only hashes and copies of settling tiles.

**Settling and judging frames (`tiles.Tracker`).** Each scan hashes every
tile's red, green and blue bytes (xxHash64's round over four lanes; the
padding byte is ignored; rows of tiles shared among four goroutines) and
notes which changed. A tile unchanged for the settle delay is copied out of
the scan. Scans and encoded frames meet by the source timestamp, which both
branches see on the same buffer; the session reports each encoded frame
(`Frame.PTS`) to the tracker. For every encoded frame, in order, the tracker
judges which tracked tiles have a hash that differs in that frame's scan
(the frame's invalidation, docs/protocol.md), then starts tracking the tiles
captured from that scan, numbered with that frame's seq. While no tile is
tracked, nothing the client has can change, so the frame is judged as soon
as it is encoded, with an empty list, and its scan's captures are tracked
from it when the scan arrives. A frame whose scan was skipped (the scan's
probe dropped it, or 16 frames wait) invalidates every tile (`all`), as do
the first frame of a pipeline and timestamps that go backwards. A tile captured from a frame the encoder never encoded goes back
to settling and is captured again from the next scan. A change after a
capture but before its frame was encoded is still reported, by the frame
that carries it, so the client never keeps a tile over a frame that changed
it. With the pointer in the frames (`cursor-mode` embedded), a moving
pointer changes the tiles under it, which are resent once it rests; with
the pointer apart from the video it touches no tile.

**Tiles that keep changing.** The client draws the video again over a tile
that changed, and where the video's colours differ from the exact pixels
(below) a tile switched between the two shows as a patch, on an AMOLED
panel most of all near black. A caret blinking every 600 ms, a clock's
seconds or a spinner that pauses would switch every time. So a tile that
changes within 2 s of its capture (`briefTile`) has its settle delay
doubled each time, up to 3.2 s (`MaxSettleDelay`, 16 times the start): a
blinking caret's tile is sent once more after it starts blinking, then
stays video while it blinks and is sent 800 ms after it stops; a clock's
seconds stay video after their third change. Each 10 s
(`calmPeriod`) a tile stayed unchanged takes one doubling back when it next
changes. A tile that changes seconds after its capture keeps 200 ms, and
`all` (a reset or a skipped scan) slows no tile. The session log's tile
totals count the doublings (`slowed`).

**Where the video differs from the exact pixels**, measured offline on
this desk's GPU: a 2560×1600 dark-theme image (flat greys 0 to 64 with
light and coloured text) through the real pipeline at QP 12, 25 and 38,
decoded with dav1d (AV1 decoding is bit-exact) and converted with the
tablet renderer's arithmetic, against the exact pixels. In flat areas far
from text the video is within a level: 2–17 % of pixels off by one. On the
background of tiles that hold text it was off by one in 93–98 % of pixels,
by two in 48–87 %, biased (s+1, s, s+1): the converter's code scale
(Encoder, above), kept in the blocks that code text and lost in flat ones;
at QP 38 flat black also drifts to luma 66, (1, 1, 1). With the renderer
undoing the scale the bias there falls to +0.3–1.2 levels, and the pixels
off by two to 3–16 % at QP 12 (docs/android.md has the table); what is
left is compression, which a tile switched between exact and video still
shows, hence the slower settling above. Within a few pixels of letters
the video differs by up to 9 levels at QP 12 and 44 at QP 38 (ringing and
colour bleeding), which is what exact tiles are for. On the Tab S9 itself the
video also arrived up to 9 levels darker in the shadows, which showed as dark
boxes wherever tiles switched, until the tablet's renderer undid it
(docs/android.md, Sharp Colour).

**Sending (`tiles.Pacer`, `tiles.Writer`).** The pacer sends the most
recently settled tiles first and, among them, the smallest first, at most 16
tiles (48 KB of QOI ops) per `tile_data` message, within 2 MB/s
(`BudgetBytesPerSecond`, 16 Mbit/s) with a 64 KB burst, and only while fewer
than 128 KB wait for the WebSocket. A tile whose part changed before it went
out is dropped; one checked and queued under the tracker's lock stays ahead
of any `tile_frame` that invalidates it. A tile whose QOI ops exceed 1.5
bytes a pixel (photographs, gradients, which the video shows well) is not
sent and waits for its next change. The writer puts messages on the
WebSocket in order on its own goroutine, so neither GStreamer's threads nor
the pacer wait for the network; if 512 messages or 4 MB pile up it drops
them all, and everything after until the tracker's next invalidation with
`all`. A `tiles` message from the client restarts the tracker; the session
logs the tile totals at its end, with `udp` saying where the invalidations
went.

**Invalidations with the frames (`daemon/tiles.go`).** For a client whose
hello has `tiles_udp`, the session does not send an encoded frame at once:
it joins an outbox, in order, and goes out once the tracker has judged it,
with its invalidation, and the three before it, in a type 8 packet before
its fragments and again after its parity (`MediaSession.SendFrameWithTiles`,
docs/protocol.md). Whichever goroutine judged the frame sends it (the
scan's callback on the streaming thread, or the session's on a restart),
one at a time, so frames never change order; a frame encoded while tiles
are off waits behind the held ones and goes without a packet. Turning tiles
on or off and adding a frame to the tracker share a lock, so a frame never
waits for a judgement that will not come. A frame that could not go out
(before the client's first datagram) makes the next invalidation `all`,
which is where the client starts drawing. The encoder hands frame N over
before the scan of N starts in the same thread, so while the client may
have a tile, each frame waits for its scan: about 1 ms for the scan's
`vapostproc` to download it and 0.4 ms to hash it on four goroutines
(1.3 ms on one), measured at 2560×1600; while it has none (scrolling, a
playing video, a new session) frames go out at once. For other clients the
session sends each frame first and the tracker queues a `tile_frame` on the
writer when it is judged, as before.

**Cost, measured** on this desk (i9-11900KF, RX 7800 XT) at 2560×1600: the
scan costs about 1.45 ms of one core per frame, nearly all of it reading the
downloaded 16 MB once, so about 9 % of a core at 60 frames a second and 1.5 %
on a still screen (10 keepalive frames a second), now spread over four
goroutines; the encoder's latency was unchanged (median 11.3 ms with and
without the branch) and no encoded frame missed its scan. Sending each
frame with its invalidation adds the wait above (about 1.4 ms) to the
frames that wait. A full screen of settled text (the research's desktop image:
documents, a terminal, small text) is 399 KB in 63 messages, sent within
190 ms of settling; a sparse desktop is 12 KB. QOI and zlib for a full
screen take about 30 ms of CPU.

## Adapting to the connection (`video/quality.go`)

`QualityController` judges each telemetry report against the connection's own
history, for manual presets and Auto alike. Queueing delay is the RTT minus
the lowest RTT of the last minute, so a steady 30 ms office VPN path counts as
clean while a growing queue does not. RTT is measured every 2 s but reports
arrive every 250 ms, so delay counts as congestion only after two consecutive
late samples (40 ms of queueing); one late echo is not eight bad reports. A
report is bad at 2 % loss or with that delay, and clean under 0.5 % loss and
15 ms.

What blurs text is a smaller size, not a coarser quantizer. Measured on a
synthetic 2560×1600 desktop at 200 % through the real conversion and encoder
(AV1, decoded with dav1d; luma PSNR of 100 % text and of a document):

| Stream | 100 % text | Document | Keyframe | Video, 2 s of motion |
|---|---|---|---|---|
| 2560×1600, index 60 (QP 12, Auto and Sharp) | 43.4 dB | 46.7 dB | 336 KB | 3.6 Mbit/s |
| 2560×1600, index 90 (QP 18, the old floor) | 41.8 dB | 44.0 dB | 272 KB | 2.4 Mbit/s |
| 2560×1600, index 125 (QP 25, middle step) | 37.7 dB | 39.5 dB | ~200 KB | ~1 Mbit/s |
| 2560×1600, index 190 (QP 38, ceiling) | 32.2 dB | 34.9 dB | 139 KB | 0.5 Mbit/s |
| 2560×1600, index 220 | 30.4 dB | 30.2 dB | 118 KB | 0.4 Mbit/s |
| 1920×1200 at index 90, scaled up | 19.6 dB | 23.6 dB | 197 KB | |

Every full-size row keeps all of the text's edge detail; the coarse ones add
faint ringing. Past index 190 document and terminal text lose 4–5 dB a step
against about 2 dB before it, so 38 is the default `max_qp`. Scrolling costs
about 2 KB a frame at any quantizer and typing 50–300 bytes; keyframes and
video are the load. Every `qp` change makes the encoder start a new sequence
with a keyframe; a frame-rate change costs nothing.

- **Stepping down:** while the reports stay congested the controller sheds
  load in a fixed order. With Auto, first the frame rate at the full size,
  after 1 s of congestion per step (2560×1600 at 120, 60, then 30 fps); then
  the quantizer, after 2 s per step, in two large steps from the floor to the
  middle of the range and to `max_qp` (12 → 25 → 38; one keyframe each, where
  the old controller sent one every second, 2 at a time); only then the
  size, after 3 s at the ceiling and at most every 10 s, keeping the
  quantizer at the ceiling (1920×1200 at 30 fps, then 1280×800). A window
  counts as congested when its reports average 2 % loss or 75 % of them show
  delay, which catches bursty loss that single reports miss; each window
  starts after the last change and after the first congested report of the
  episode, so a brief burst long after the last loss does nothing.
- **Grace:** the reports in the second after a quantizer change and the two
  seconds after a size change (a pipeline restart) are not counted: they
  measure that change's own keyframe, which used to look like congestion,
  step the quality down again and fail every probe up.
- **Stepping up, sharpening when still:** after clean periods the
  controller undoes the steps in reverse order. A smaller size probes back
  up first, after 15 clean seconds, at the ceiling, where the full-size
  keyframe is small (139 KB). Then the quantizer returns to the floor in one
  step once the link has been clean for 5 s and the screen still for 1 s
  (no encoded frame above 128 bytes; an unchanged 2560×1600 frame is about
  35 bytes, a typed character or a blinking cursor 50–300), or after 20
  clean seconds if the screen never stills. Its keyframe then competes with
  nothing, and the frames after it refine a still screen to the floor's
  quality: in a minute of desktop work with congestion from 37 to 43 s,
  100 % text was at 37.7 dB on the middle step and back at 43.3 dB after
  the return at 48 s. The quantizer then stays at the floor while the user
  works: going coarse again whenever the screen moves would send a keyframe
  at the start of every scroll, while staying fine costs 15 % more while
  scrolling, nothing while typing, 22 % on a window switch and 48 % on video.
  Last, the frame rate probes back up, after 15 clean seconds per step.
  Each of these moves also goes ahead after 30 s without a congested
  report (`recoverCalmAfter`), although the reports were not clean: Wi-Fi's
  extra delay often lies between the clean threshold (15 ms) and the
  congested one (40 ms), and in 0.50.0, which waited for clean reports
  only, one congested moment kept a tablet on Wi-Fi at the coarsest
  quantizer, blurry and with muted colours, for many minutes.
- **Failed upward moves:** an upward move is watched for 15 s; if any
  second of reports after its grace averages congestion, it is undone at
  once and the next upward move waits for a lockout of 1 minute, doubling
  with each failure in a row up to 10 minutes; a move that holds resets it.
- **Applying a level:** the UDP goroutine only queues the new level; the
  session loop applies it, with the level's quantizer (setting that first on
  the old, larger pipeline would raise its bitrate). A frame-rate step changes
  the frame limiter in the running pipeline. A size step stops the pipeline,
  switches the monitor mode, remaps the pen and pointer and starts a new
  pipeline, so the client sees one keyframe's pause. Every change is reported
  in a `session` message with `level` and `levels`.
- **Frame-rate cap:** a client whose panel something holds below its
  highest rate (the tablet in power saving at 60 Hz) sends `max_fps`
  (docs/protocol.md). The ladder stays as the hello asked for it, so `start`
  and the levels clients remember keep their meaning; the encoder runs at
  the level's rate or the cap, whichever is lower (`video.CappedFPS`,
  `session.streamFPS`), through the same frame limiter a frame-rate step
  uses, so the cap costs no keyframe, and `session.fps` reports that rate.
  The own screen keeps its mode (120 Hz), since changing it would restart the cast;
  the limiter drops the frames above the cap before conversion and
  encoding. The controller (`SetFrameRateCap`) treats the levels of one size
  that the cap makes stream alike as one, the first of them: under a 60 fps
  cap the 120 and 60 fps levels stream alike, so a step down goes straight
  to 30 fps instead of a step that changes nothing and a lost second, a
  probe back up lands on the 120 fps level (which streams at 60), and a
  session that ends under the cap leaves the client remembering the top. A
  cap that rises or is lifted raises the rate at once and is watched like
  an upward move: congestion within 15 s puts the stream back on the
  level of the old rate with the usual lockout, and during a lockout the
  stream goes to that level at once. For a cap between the ladder's rates,
  such as 90, that level is the next slower one (60 fps). The session loop
  applies the controller's level as it is when it gets to it, so a level
  the UDP goroutine queued before the cap moved it changes nothing. A new
  ladder for a resized own screen keeps the cap.

Manual presets have a one-level ladder, so only the quantizer moves, between
their request and `max_qp`, with the same steps and the same return when
still. A `fixed` hello (the Sharp preset) changes nothing during the session:
the quantizer the client asked for, which may lie below `min_qp` down to 8
(`video.FixedMinQP`), at the top level. The clients remember the last level
per host and network (the Android network type, or the laptop's interface
name) by its size and frame rate, never more than one level below the top,
and send it as `start`; the host starts at the best rung no larger and no
faster (`LevelFor`), but at most one level below the top (`StartLevel`), so
every session starts at the full size even when the last one ended on a
bad link, or a client from before this rule remembered a smaller level. A
`start` with the top's frame rate or more starts at the top whatever its
size: clients ask for their view's size, so a session after one in a
smaller window or view remembers a smaller size, which says nothing about
the link.

In the minute of work above, encoded at 60 fps, the old settings (index 90,
120-frame GOP, speed preset 4) sent 13.0 MB with 30 keyframes on a clean
link and 35 keyframes with the congestion episode; the new ones (index 60,
1024-frame GOP, speed preset 2) sent 6.7 MB with 4 keyframes clean and 5.8
MB with 5 keyframes in the episode, with still text 1.5 dB sharper (100 %
text 43.3 against 41.8 dB) and encoding 6.7 ms a frame on average instead of
10.9. The measurement scripts are kept outside the repository; the numbers
come from an AMD RX 7800 XT with Mesa 26.2.7 and GStreamer 1.28.9.

## Sound (`desktop/audio.go`, `video/audio.go`)

When `hello.audio` is set, the session moves the desktop's sound to the
client. `RedirectAudio` loads a null sink named `desklink` ("DeskLink") with
`pactl load-module module-null-sink` and makes it the default output;
WirePlumber moves the streams that follow the default along with it, so the
desk's speakers fall silent. The previous default is saved in `state.json`
(`audio_default_sink`). `pulsesrc device=desklink.monitor` captures what
plays there with a 10 ms buffer, `opusenc frame-size=10 bitrate=128000
audio-type=restricted-lowdelay` encodes it, and each frame goes out as one
audio datagram (docs/protocol.md). If the sink cannot be made the default,
`RedirectAudio` restores the previous default and unloads the sink with a
5 s deadline of its own (a `set-default-sink` that timed out may still have
worked); if that fails too, the session keeps the route so its cleanup tries
again. Cleanup stops the pipeline, makes the
saved output the default again and unloads the sink; at startup the daemon
unloads any `desklink` null sink a crashed run left and restores the saved
default. If the null sink cannot be made, the default output's monitor
(`@DEFAULT_MONITOR@`) is streamed and the desk keeps playing; if capture
fails, the session goes on without sound. pactl talks to PipeWire through
pipewire-pulse; the RPM requires `pulseaudio-utils` and
`gstreamer1-plugins-good` (pulsesrc).

### The client's microphone (`desktop/microphone.go`, `video/microphone.go`, `daemon/microphone.go`)

When `hello.mic` or a `mic` message turns it on, `CreateMicrophone` gives
the desk a virtual microphone that desktop apps (calls, dictation) record:

1. `pactl load-module module-null-sink sink_name=desklink_mic_feed
   channel_map=mono` ("DeskLink microphone feed"), the output the session
   plays the client's sound into;
2. `pactl load-module module-remap-source source_name=desklink_mic
   master=desklink_mic_feed.monitor channel_map=mono` ("DeskLink
   microphone"), which turns that output's monitor into a proper
   `Audio/Source`, listed by apps that hide monitors;
3. `pactl set-default-source desklink_mic`, so apps that follow the default
   use it; WirePlumber moves streams that follow the default along.

A single null sink created with `media.class=Audio/Source/Virtual` would be
one device instead of two, but WirePlumber 0.5 links a playback stream to a
named target only when that target takes input, so `pulsesink
device=desklink_mic` falls back to the default output and the microphone
stays silent; both behaviours were checked against PipeWire 1.6.11 and
WirePlumber 0.5.19 in a private instance. The feed shows in GNOME's output
list while the microphone exists.

The previous default source is saved in `state.json` (`mic_default_source`).
If a step fails, what was made is removed again with a timeout of its own;
if that fails too, the session keeps the route and cleanup retries it.
`MicRoute.Restore` makes the previous source the default again only while
the virtual microphone still is (a source the user picked meanwhile stays;
pipewire-pulse's `@DEFAULT_SOURCE@` placeholder, which it reports when
there was no source, is never set), then unloads the remapped source before
its feed, clearing each part it has undone so a retry does only the rest. At
startup the daemon unloads every leftover `desklink_mic` remap and
`desklink_mic_feed` sink of a crashed run and restores the saved default.

`video.Microphone` plays the frames: `appsrc is-live=true format=time
max-buffers=3 leaky-type=downstream ! opusdec plc=true ! audioconvert !
audioresample ! audio/x-raw,rate=48000,channels=1 ! pulsesink
device=desklink_mic_feed sync=false buffer-time=40000 latency-time=10000`.
The stream's `node.dont-fallback`, `node.dont-reconnect` and `node.dont-move`
properties pin it to the microphone feed in WirePlumber. If the feed
disappears, the stream stops. Moving it to the default output could send
the tablet's microphone back through Desk Sound and cause feedback.
The UDP goroutine only puts each frame in a jitter buffer
(`video/jitter.go`, ordered by the 16-bit counter); a playout goroutine
hands the decoder one frame slot at a time, scheduled by the frames'
durations from their TOC bytes:

- playout starts once 40 ms is queued and starts at the oldest frame
  queued; more than 60 ms queued (a burst, or a client clock that runs fast)
  is dropped back to 40 ms, so the delay cannot grow;
- a frame whose turn has passed is dropped as late, never played late;
- a missing frame is concealed: a GAP event through the appsrc, queued in
  order with the buffers, makes opusdec run Opus packet-loss concealment
  for its duration;
- after 100 ms of concealment (the client stopped sending, as when the app
  goes to the background) playout stops, the output plays silence, and it
  starts again at the next frame that comes, 40 ms later; a counter more
  than 50 frames away from the expected one starts the buffer afresh.

Buffers are pushed through C (`gst_buffer_new_memdup`,
`gst_app_src_push_buffer`), so no go-gst wrapper holds a reference. The
UDP goroutine plays a frame only while the session's microphone is on, and
`session.cleanup` removes the microphone after the sound; turning it off
removes it at once. If it cannot be made, `session.mic` reports false (a
`mic` message also gets `error`; a hello does not, since an error before
the first datagram ends the session on the client).

## Clipboard

Mutter does not implement the wlroots or ext data-control protocols, so
`wl-paste --watch` exits at once on GNOME. The host tries it and, when it
fails, reads the clipboard 250 ms after a copy shortcut typed through
DeskLink (Ctrl+C, Ctrl+X, Ctrl+Shift+C, Ctrl+Insert) and on
`clipboard_request`. Copies made with the mouse reach the tablet through
"Get clipboard". Incoming text is written with `wl-copy`. On GNOME
wl-clipboard briefly maps a surface to get focus for each call. `wl-copy`
forks a child that serves the text until another program takes the
clipboard, and the child keeps `wl-copy`'s stdout and stderr open, so they go
to an unlinked temporary file, never a pipe: waiting for a pipe to close
waited for the child, and on 2026-11-25 hung the session for minutes.

Images go both ways as PNG, up to `max_clipboard_image_bytes` (default
8 MiB, at most 16 MiB, 0 for text only), with clients that say they take them
(docs/protocol.md, "Clipboard images"). For such a client a read first lists
the offered types (`wl-paste --list-types`, a second surface on GNOME); a
clipboard with `image/png` and no plain text is read with `wl-paste --type
image/png`, anything else as text, as before. The session sends the image
only up to the smaller of its own limit and the client's, and sends an image
it reads again only when it changed (by its SHA-256). An image from the
client is put on the clipboard with `wl-copy --type image/png`, behind the
same temporary file as text. A `clipboard_request` is answered off the
control loop, since an image's parts can take seconds on a slow link, and
one lock keeps two reads from interleaving their images' parts.

## Files from clients

`POST /files` (docs/protocol.md) saves a file a paired device sends in the
user's download folder: what `xdg-user-dir DOWNLOAD` prints, or
`~/Downloads` when it fails, prints nothing or prints the home directory
itself, which the XDG spec uses for a folder that is not set
(`desktop.DownloadDir`, asked again for each file). The folder is created if
missing. Saved files are readable by the user only (0600). No session is
needed: the tablet's share sheet and the laptop's Send file… work whether a
session runs or not, and a file does not unlock or wake the desk. Each saved
file shows "Saved <name> from <device>" at the desk, naming the folder;
clicking it, or its Show in Files button, opens the file manager with the
file selected. `max_upload_bytes` (default 2 GiB) limits a file; 0 refuses
every file.

Each saved file's path also goes on the desk's clipboard
(`daemon/savedpaths.go`), so it can be pasted where the file is needed, such
as a terminal or a chat, and the notice adds "path copied". A share's files
go together: a file whose upload started within 10 s of the same device's
previous saved file joins it, and the clipboard then holds all of the share's
paths, separated by spaces ("paths of 3 files copied"). A path a shell would
split or expand is in single quotes, as dropping files on a terminal pastes
them. Another device's file, a later share, or a share that would outgrow
the 256 KiB clipboard limit starts afresh. The write is `wl-copy`, as for
clipboard text, in the background after the reply, because the tablet starts
the share's next upload as soon as the reply arrives and the host takes one
upload per device at a time. When it fails, as it can while the desk is
locked, the notice leaves out "path copied". A clipboard write that finishes
after a newer file's is dropped, so the clipboard always ends with the newest
file's share.

## Notifications

`desktop.Notifier` shows notices through `org.freedesktop.Notifications` on
the session bus, as "DeskLink". Client-chosen names (the device's paired
name, a file name) go into the summary, which notification servers show as
plain text, with control and formatting characters removed and at most 64
characters (`daemon/notices.go`); the body, which GNOME Shell reads as markup,
is escaped. A notice about a file offers the `default` action (a click on the
notification) and a Show in Files button; the notifier listens for
`ActionInvoked` and calls `org.freedesktop.FileManager1.ShowItems`, which
Nautilus implements, so nothing is executed. It remembers the files of the
last 32 notices and forgets one when its notice closes.

A session announces itself with "<device> connected and unlocked this
computer" when its own unlock opened the desk, and "<device> connected"
otherwise (the desk was open, or another device's session had unlocked it).
A reconnect of the same device, which replaced its own session and kept the
desk as it was, shows nothing, so a tablet roaming between networks does not
fill the notification list. The notice is sent in the background with 5 s to
answer and stays in GNOME's notification list, so whoever comes back to the
desk sees who was connected. `notify_session_start: false` turns it off.

## App drawer

`.desktop` files are read from `/usr/share/applications`, the Flatpak export
directories and `~/.local/share/applications` (later directories override),
skipping `NoDisplay`, `Hidden` and non-applications. `pinned_apps` entries
come first; Bunk Terminal (`bunk-gui`) is the default and takes over the
installed `io.github.jsnjack.BunkGui.desktop` because its command line is
exactly `bunk-gui`. A pinned app takes over an entry with its ID, or the only
entry with exactly its command line; it never guesses between entries that
share an executable such as `flatpak`. Launches go
through `systemd-run --user --scope` (`app-desklink-<id>-<random>.scope`) and
`gio launch`, so apps outlive daemon restarts and get correct `Terminal=` and
D-Bus activation handling. Before launching, the session moves the pointer to
the middle of the screen the client sees: GNOME opens a new window on the
monitor under the pointer, which was otherwise wherever it was last, often a
desk monitor the client does not show.

## Input

Four uinput devices exist for the daemon's lifetime: a keyboard with keys
1–248, a relative mouse (five buttons, wheel and high-resolution wheel), a pen
tablet (`ABS_X`/`ABS_Y` 0..65535, `ABS_PRESSURE` 0..65535, `ABS_TILT_X`/`Y`
±9000 hundredths of a degree with a resolution of 5730 units per radian so
libinput reports degrees, `BTN_TOOL_PEN`, `BTN_TOUCH`) and an
absolute pointer for the laptop client (`ABS_X`/`ABS_Y` with mouse buttons,
which udev and libinput treat as a virtual machine's tablet mouse). The pen
and the pointer span the whole desktop, so the host maps the client's frame
coordinates (`daemon/pointer.go`): it removes the borders `vapostproc` added,
then places the captured monitor, looked up by connector so a resolution change
cannot leave the mapping stale, inside the bounding box of all monitors. This
mapping is untested on a multi-monitor desktop.

GNOME has one pointer for all monitors, so a client's relative motion (the
tablet's trackpad mode, a mouse on the tablet) would move it wherever it is,
often onto a monitor the client does not show, and scrolling would follow it
there. The session therefore keeps the client's own cursor position on its
screen (`daemon/cursor.go`): relative motion, in pixels of the client's
screen whatever size the stream has, moves that position within the frame
and is injected as an absolute pointer record, and a scroll or button
that no motion in the same packet placed is preceded by one, in case someone
at the desk moved the pointer meanwhile. Taps and the pen set the position the
trackpad continues from. Relative motion is not accelerated by the desktop
this way; the clients scale it. For a mouse the tablet captures, the session
says how a mouse at the desk would move (`session.mouse`, docs/protocol.md):
GNOME's mouse speed and acceleration profile, read once per session with
`gsettings get org.gnome.desktop.peripherals.mouse` (`ReadMouseSettings`;
speed 0, adaptive, when it fails), and how many pixels of the client's
screen one of GNOME's logical pixels is, since GNOME moves its pointer a
logical pixel per unit of accelerated motion in both layout modes: the own
screen's applied scale, or the mirrored monitor's scale times the client's
screen width over the monitor's (`DisplayState.ConnectorScale`).

Pixel scroll records (input kind 9) scroll as a touchpad's fingers do,
through the remote desktop session's virtual pointer that also types text
(`Capture.Scroll`, Mutter's `NotifyPointerAxis` with the finger source):
the content moves by the record's distance divided by that same scale, in
GNOME's logical pixels, so it stays under the client's fingers, and the
record that ends the scroll sends the finish flag, from which GTK and
browsers carry a fast scroll on. Mutter treats the deltas as libinput's
touchpad scroll values (`meta_seat_impl_notify_scroll_continuous_in_impl`),
which Wayland clients receive as axis values in surface pixels. The calls
go out without waiting for their replies, after the absolute pointer
record that places the pointer on the window (`confine`): that goes through
uinput and reaches Mutter's input thread directly, ahead of the D-Bus call.
`session.scroll_px` tells clients the session can; a session without a
remote desktop session turns the records into wheel steps, 3/120 of a
notch per pixel of the client's screen, the rate the tablet sent before.

Mouse buttons go to the device that moved the pointer last: after an
absolute pointer record (kind 6) left, right and middle clicks are written to
the absolute device, otherwise to the relative mouse. libinput reads each
device separately, so a click on the other device could be handled before the
move and land where the pointer was. A button is always released on the device
that pressed it.

Key repeats from Android are dropped; GNOME repeats held keys itself. The
injector records the sequence number of the packet that last changed each key,
button and the pen. It ignores an event from an older packet than that (UDP
can reorder a key's up before its down), and applies the client's held-input
snapshots (docs/protocol.md) only when they are newer. The numbers reset when a
session ends, since the next session counts from 1 again.

### Typing text (`desktop/remotedesktop.go`, `daemon/typing.go`)

Keys from the clients are evdev codes, which the host's layout turns into
characters, and the tablet's soft keyboard can only send the keys of a US
layout. Text that needs more arrives as `type` messages (docs/protocol.md),
typed through the remote desktop session's own virtual keyboard: each
character's keysym is pressed and released with `NotifyKeyboardKeysym`, in
order. `desktop.Keysym` picks the keysym as libxkbcommon's
`xkb_utf32_to_keysym` does (and gnome-remote-desktop with it): the code point
for ASCII and Latin-1, a legacy keysym where one exists (`Cyrillic_a` for
"а", `aogonek` for "ą", `EuroSign`), else 0x01000000 + code point; the
legacy table `keysyms_table.go` is generated from the installed libxkbcommon
(`go generate ./internal/desktop`). Newline and carriage return press Return,
tab Tab and U+0008 BackSpace; other control characters are skipped. The
calls go out without waiting for each reply (Mutter handles one connection's
calls in order), and a press always gets its release, even when the session
ends meanwhile; stopping the remote desktop session also releases what its
keyboard holds. The text is never logged: it may be a password.

What Mutter types depends on the active layout. Its native backend looks for
a key carrying the keysym in the current layout group only, at the levels
plain, Shift and AltGr, presses Shift or AltGr for it, and drops a keysym the
layout lacks with only a warning in the journal ("No keycode found for keyval
… in current group", `meta-virtual-input-device-native.c`); the D-Bus call
still succeeds. So on a German host "z", "ä" and "€" come out right, but "é"
on a US host, Cyrillic while a Latin layout is active, and emoji on any
host are dropped. A keysym at level four (Shift+AltGr) comes out without its
modifiers, and Caps Lock applies as usual. Typing what the layout lacks would
need Mutter's `SetKeymap`, which replaces the keymap for every keyboard of
the desk; it is not used.

The lock screen: GNOME Shell inhibits remote access while the session is
locked (session mode `unlock-dialog` has `allowScreencast` false, and
`main.js` calls `inhibit_remote_access`), and Mutter then closes every
screen-cast and remote desktop session and refuses new ones ("Session
creation inhibited"). Text therefore never reaches the lock screen's password
field. The session's cast closes with it, and the session pauses and drops
the client's keys too until the computer is unlocked ("Locking during a
session").

Keys and text keep the order the client sent them in (docs/protocol.md,
"Text and keys"): `readControl` puts `type` messages into a queue of their
own (`textQueue`), which a goroutine of the session types, and
`HandleInput` holds key records back while a text the host read before them
waits or is being typed, and 5 ms after its last keysym, since Mutter
answers each call once it has queued the key for its input thread and a
uinput key written at once could get there first. It never waits itself:
it runs on the UDP goroutine that every datagram shares, microphone frames
and keepalives included. A key record that must wait goes to a worker of the
session, and so does every input record after it, keys or not, until the
worker has injected them all, which keeps the client's order; then input is
injected at once again. Keys wait at most 1 s for one text, and records
behind the same text do not wait again; without waiting keys, the pointer,
buttons and the pen are injected at once. Cleanup waits for the worker before
it lifts every held key, so no key it injects stays down. Text that arrives
while a resize or mirror switch replaces the screen waits for the new
screen's cast, at most `captureTimeout` (15 s), instead of failing; the
switch waits for a text being typed to finish before it stops the old cast.

`/dev/uinput` belongs to root, and stock Fedora gives desktop users no access
to it (packages such as Solaar or Steam's device rules add it).
`deploy/60-desklink.rules`, installed by the desklinkd RPM, tags it `uaccess`,
so logind grants the user at the computer an ACL; the RPM applies it to the
existing node at install time with `udevadm trigger`.

## Configuration

`~/.config/desklink/config.json` (or `--config`), all fields optional:

```json
{
  "control_addr": "0.0.0.0:9443",
  "media_addr": "0.0.0.0:9444",
  "advertise_ip": "",
  "allowed_subnets": ["10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8"],
  "pinned_apps": [{"id": "bunk-gui", "name": "Bunk Terminal", "exec": "bunk-gui"}],
  "monitor": "",
  "wayland_display": "wayland-0",
  "min_qp": 12,
  "max_qp": 38,
  "lock_after_autologin": true,
  "notify_session_start": true,
  "max_upload_bytes": 2147483648,
  "max_clipboard_image_bytes": 8388608
}
```

`notify_session_start` shows a notification at the desk when a device
starts a session ("Notifications"). `max_upload_bytes` is the largest file a
device may send, 0 to refuse files ("Files from clients");
`max_clipboard_image_bytes` the largest clipboard image synced, at most
16 MiB, 0 for text only ("Clipboard").

`advertise_ip` goes into the pairing QR code and picks the interface whose MAC
`/health` reports for Wake-on-LAN. Empty means detected: the source address of
the default route, or else the first private address of an interface that is
up and not a container or VM bridge (`lxdbr*`, `docker*`, `virbr*`, …). Set it
when clients reach the host on another address, such as a VPN's. `monitor` is
the connector to mirror (`DP-1`, `eDP-1`; `gnome-monitor-config list` shows
them) when the client has chosen none; empty means the monitor shaped most
like the client's screen (see "The session's own screen"). Connections and datagrams from
outside `allowed_subnets` are closed or dropped before TLS or decryption. The
listeners bind IPv4 only. `min_qp` and `max_qp` bound the quantizer of
adaptive sessions on the HEVC scale (AV1 uses five times the value): the
finest a client may ask for and the coarsest the host goes to under
congestion before it lowers the size (see Adapting to the connection).
Fixed-quality sessions may go below `min_qp`, down to 8.

## Terminal output (`cmd/desklinkd`)

The commands print plain text in the style of docs/design.md: one idea per
line, aligned columns, a ✓, ! or ✗ at the start of every check and, after an
arrow, the command that fixes what is missing. Colour (`style.go`) only
repeats what the symbol says: a green ✓, a yellow !, a red ✗ and dim hints.
It is on only when standard output is a terminal and neither `NO_COLOR` nor
`TERM=dumb` is set, so logs and pipes get plain text.

`desklinkd pair` puts its text (how to use the code, the PIN with the time
it stops working, the fingerprint in groups of eight hex digits) beside the
QR code when the terminal is wide enough for both, about 112 columns, and
below it otherwise. The pairing line of JSON always stands on a line of its
own, so copying it never picks up part of the code. Its checks (encoder,
input, Wake-on-LAN, automatic login) come from `internal/doctor`; pair reads
them itself, on the same computer as the daemon, so the pairing ticket
carries no Wake-on-LAN note. It ends with "✓ Paired with" and the device, or
a ✗ line saying why no device paired, and then exits with status 1.

## Checking a computer (`desklinkd doctor`)

`desklinkd doctor` checks what a first run needs and ends with one sentence:
how many problems (✗) and warnings (!), whether DeskLink works, and what is
missing ("1 problem, 2 warnings. DeskLink works; HEVC is not available.").
It exits with status 1 only when a problem keeps DeskLink from working at
all. `internal/doctor` judges facts that `cmd/desklinkd/doctor.go` reads, so
the tests make the facts up and need no hardware.

| Group | Check | Read from | Blocks when |
|---|---|---|---|
| Desk | GNOME on Wayland | logind's graphical session (`Type`), `org.gnome.Shell` on the session bus | nobody is logged in, or the session is not GNOME on Wayland |
| Desk | Screen cast | `org.gnome.Mutter.ScreenCast` and `RemoteDesktop` on the session bus | either is missing |
| Desk | AV1 encoder, HEVC 10-bit | `video.ProbeEncoder`: GStreamer's registry, and whether the encoder takes P010 | neither encoder works |
| Desk | Input | `input.CheckAccess`: write access to `/dev/uinput`, and whether the udev rule is installed | it is not writable |
| Network | Listening | `/proc/net/{tcp,udp}{,6}` for the ports in `config.json`, and whether the daemon answers on its socket | another program holds a port |
| Network | Firewall | `firewall-cmd` queries for the zone of the advertised address's card | never: a warning |
| Network | Wake-on-LAN | `desktop.WakeFor` on `daemon.AdvertiseIP` | never: a warning |
| Staying up | Automatic login | `/etc/gdm/custom.conf` | never: a warning |
| Staying up | Service | `systemctl --user show desklinkd.service` | the unit is missing, stopped or failing, and desklinkd does not run by hand |
| Devices | n paired | the daemon's peer list, or `peers.json` when it does not run | never: a warning when none |

doctor changes nothing: it asks D-Bus only whether names have owners and
reads properties, checks access to `/dev/uinput` without opening it, reads
the encoders from the registry without opening the GPU, and runs only the
query forms of `firewall-cmd` and `systemctl`. Each question has a 5 s
deadline. A fact it cannot read gives a "cannot tell" warning, not a
verdict. A missing encoder is a problem even when the other works, as the
design guide shows, but it blocks only when both are missing.
