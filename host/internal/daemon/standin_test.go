package daemon

import (
	"math"
	"slices"
	"testing"

	"desklink/internal/desktop"
	dlnet "desklink/internal/net"
)

// standInAlone is the layout with only the virtual screen on: at the
// origin, primary, at scale and in mode.
func standInAlone(scale float64, mode string) desktop.DisplayLayout {
	return desktop.DisplayLayout{LayoutMode: 1, Logical: []desktop.LogicalConfig{
		{Scale: scale, Primary: true, Monitors: []desktop.MonitorAssignment{{Connector: virtualConnector, ModeID: mode}}},
	}}
}

// standingIn checks that the session stands in for connector, a monitor of
// w x h at scale, with the desk's monitors off and its pipeline on the
// stand-in's cast.
func standingIn(t *testing.T, f sessionFixture, m *fakeMutter, connector string, w, h int, scale float64) {
	t.Helper()
	if got := m.layout(t); !got.Equal(standInAlone(scale, got.Logical[0].Monitors[0].ModeID)) || got.Logical[0].Monitors[0].Connector != virtualConnector {
		t.Errorf("layout %+v, want the stand-in alone at %v", got.Logical, scale)
	}
	last := m.pipelines[len(m.pipelines)-1]
	if last.NodeID != f.s.capture.NodeID || last.CaptureWidth != w || last.CaptureHeight != h || last.CaptureFPS != 120 {
		t.Errorf("the pipeline runs %+v, want the stand-in's cast at %dx%d, 120 fps", last, w, h)
	}
	if f.s.screenMode() != dlnet.ScreenMirror || f.s.mirroring() != connector {
		t.Errorf("the session reports %q mirroring %q, want %s mirrored", f.s.screenMode(), f.s.mirroring(), connector)
	}
	if d, p := f.s.deskOffState(), f.s.primaryState(); d == nil || !*d || p != nil || f.s.ownScale() != 0 {
		t.Errorf("desk off %v, primary %v, scale %v; want the desk off, which the client may turn on, and nothing else to switch", d, p, f.s.ownScale())
	}
	if f.s.ctx.Err() != nil {
		t.Errorf("the session ended: %v", f.s.ctx.Err())
	}
}

// mirroringItself checks that the session mirrors connector itself with
// the desk laid out as before the session.
func mirroringItself(t *testing.T, f sessionFixture, m *fakeMutter, connector string) {
	t.Helper()
	if f.s.capture.Virtual || f.s.captured != connector || f.s.standIn != "" {
		t.Errorf("shows %q (virtual %v, standing in for %q), want %s itself", f.s.captured, f.s.capture.Virtual, f.s.standIn, connector)
	}
	if got := m.layout(t); !got.Equal(deskBefore()) {
		t.Errorf("layout %+v, want the desk's from before", got.Logical)
	}
	if slices.ContainsFunc(m.st.Connectors(), func(c string) bool { return c == virtualConnector }) {
		t.Errorf("Mutter still lists the stand-in: %v", m.st.Connectors())
	}
	last := m.pipelines[len(m.pipelines)-1]
	if last.NodeID != f.s.capture.NodeID || last.CaptureWidth != 0 {
		t.Errorf("the pipeline runs %+v, want the mirror's cast", last)
	}
	if d := f.s.deskOffState(); d == nil || *d {
		t.Errorf("desk off %v, want false, which the client may switch", d)
	}
	if f.s.ctx.Err() != nil {
		t.Errorf("the session ended: %v", f.s.ctx.Err())
	}
}

func TestScreensOffWhileMirroring(t *testing.T) {
	f, m := mirrorFixture(t) // eDP-1: 2560x1600 at 133 %
	ws := connectClient(t, f)
	if d := f.s.deskOffState(); d == nil || *d {
		t.Fatalf("a mirroring session reports desk off %v, want false so the client offers Screens Off", d)
	}

	f.s.setDesk(f.s.ctx, true)
	if want := []string{"record virtual", "stop cast", "apply Meta-0", "switch off the rest"}; !slices.Equal(m.log, want) {
		t.Errorf("did %q, want %q: the stand-in's cast starts before the mirror's stops", m.log, want)
	}
	standingIn(t, f, m, "eDP-1", 2560, 1600, 1.3333333)
	if !f.s.deskOffByClient {
		t.Error("the client's choice was not recorded")
	}
	info := readSessionInfo(t, ws)
	if info.Screen != dlnet.ScreenMirror || info.Mirroring != "eDP-1" || info.DeskOff == nil || !*info.DeskOff ||
		info.Primary != nil || info.Scale != 0 || len(info.Monitors) != 0 {
		t.Errorf("the client heard screen %q mirroring %q, desk off %v, primary %v, scale %v, monitors %+v; want eDP-1 mirrored with the desk off",
			info.Screen, info.Mirroring, info.DeskOff, info.Primary, info.Scale, info.Monitors)
	}
	// The stand-in has eDP-1's size and scale, so the client's pointer
	// moves as it did over eDP-1, and the frame spans the whole desktop.
	if info.Mouse == nil || math.Abs(info.Mouse.Scale-4.0/3) > 1e-6 {
		t.Errorf("mouse %+v, want eDP-1's scale 4/3 on the 2560 wide client", info.Mouse)
	}
	for _, frame := range []int32{0, absMax} {
		if x, y := f.s.pointer.apply(frame, frame); math.Abs(float64(x-frame)) > 1 || math.Abs(float64(y-frame)) > 1 {
			t.Errorf("frame corner %d maps to %d,%d, want the desktop's corner", frame, x, y)
		}
	}

	m.log = nil
	f.s.setDesk(f.s.ctx, true)
	readSessionInfo(t, ws)
	if len(m.log) != 0 || len(m.pipelines) != 2 {
		t.Errorf("asking again did %q with %d pipelines, want nothing", m.log, len(m.pipelines))
	}

	f.s.setDesk(f.s.ctx, false)
	if want := []string{"apply DP-5 eDP-1 Meta-0", "stop cast", "record eDP-1"}; !slices.Equal(m.log, want) {
		t.Errorf("did %q, want %q: the desk on before the stand-in goes", m.log, want)
	}
	mirroringItself(t, f, m, "eDP-1")
	if info := readSessionInfo(t, ws); info.DeskOff == nil || *info.DeskOff || info.Mirroring != "eDP-1" || len(info.Monitors) != 2 {
		t.Errorf("the client heard desk off %v, mirroring %q, monitors %+v; want eDP-1 mirrored beside DP-5 with the desk on",
			info.DeskOff, info.Mirroring, info.Monitors)
	}
	if f.s.deskOffByClient {
		t.Error("the client's choice to turn the desk on was not recorded")
	}
}

func TestStandIn(t *testing.T) {
	t.Run("a remembered choice gives a mirroring session a stand-in from the start", func(t *testing.T) {
		f := newSessionFixture(t)
		m := newFakeMutter()
		useFakeMutter(f, m)
		f.s.width, f.s.height = 2560, 1600
		f.s.rememberChoices(dlnet.Hello{DeskOff: true})
		if err := f.s.startMonitorCapture(f.s.ctx, "DP-5"); err != nil {
			t.Fatal(err)
		}
		if err := f.s.startPipeline(f.s.ctx); err != nil {
			t.Fatal(err)
		}
		if err := f.s.placeNewScreen(f.s.ctx); err != nil {
			t.Fatal(err)
		}
		if want := []string{"record virtual", "apply Meta-0", "switch off the rest"}; !slices.Equal(m.log, want) {
			t.Errorf("did %q, want %q: DP-5 itself is never recorded", m.log, want)
		}
		standingIn(t, f, m, "DP-5", 2560, 1440, 1)
	})
	t.Run("a rotated monitor gets a stand-in on its side", func(t *testing.T) {
		f, m := mirrorFixture(t)
		turned := deskBefore()
		turned.Logical[1].Transform = 1
		m.set(turned)
		if err := f.s.switchMirrorDesk(f.s.ctx, true); err != nil {
			t.Fatal(err)
		}
		standingIn(t, f, m, "eDP-1", 1600, 2560, 1.3333333)
	})
	t.Run("Mutter refusing the stand-in alone leaves the monitor mirrored with the desk on", func(t *testing.T) {
		f, m := mirrorFixture(t)
		m.failApply = 1
		if err := f.s.switchMirrorDesk(f.s.ctx, true); err == nil {
			t.Error("the switch reported no error")
		}
		if want := []string{"record virtual", "stop cast", "apply failed", "apply DP-5 eDP-1 Meta-0", "stop cast", "record eDP-1"}; !slices.Equal(m.log, want) {
			t.Errorf("did %q, want %q", m.log, want)
		}
		mirroringItself(t, f, m, "eDP-1")
		if f.s.deskOffByClient {
			t.Error("the session records the desk off, which it is not")
		}
	})
	t.Run("a stand-in Mutter cannot start leaves the mirror running", func(t *testing.T) {
		f, m := mirrorFixture(t)
		node := f.s.capture.NodeID
		m.failCast = 1
		if err := f.s.switchMirrorDesk(f.s.ctx, true); err == nil {
			t.Error("the switch reported no error")
		}
		if len(m.log) != 0 || f.s.capture.NodeID != node || len(m.pipelines) != 2 || m.pipelines[1].NodeID != node {
			t.Errorf("did %q, pipelines %+v; want a new pipeline on the mirror's cast %d and nothing else", m.log, m.pipelines, node)
		}
		mirroringItself(t, f, m, "eDP-1")
	})
	t.Run("the end of the session turns the desk on before the stand-in goes", func(t *testing.T) {
		f, m := mirrorFixture(t)
		if err := f.s.switchMirrorDesk(f.s.ctx, true); err != nil {
			t.Fatal(err)
		}
		m.log = nil
		f.s.cleanup()
		if want := []string{"apply DP-5 eDP-1 Meta-0", "stop cast"}; !slices.Equal(m.log, want) {
			t.Errorf("did %q, want %q", m.log, want)
		}
		if got := m.layout(t); !got.Equal(deskBefore()) || len(m.casts) != 0 {
			t.Errorf("layout %+v with casts %v, want the desk's from before and no cast", got.Logical, m.casts)
		}
	})
	t.Run("a stand-in mirrors no other monitor until the desk is on", func(t *testing.T) {
		f, m := mirrorFixture(t)
		if err := f.s.switchMirrorDesk(f.s.ctx, true); err != nil {
			t.Fatal(err)
		}
		m.log = nil
		if err := f.s.switchMirror(f.s.ctx, "DP-5"); err == nil {
			t.Error("the switch succeeded")
		}
		if len(m.log) != 0 || f.s.mirroring() != "eDP-1" {
			t.Errorf("did %q, mirrors %q; want nothing done", m.log, f.s.mirroring())
		}
	})
	t.Run("a stand-in gives way to the own screen with the desk still off", func(t *testing.T) {
		f, m := mirrorFixture(t)
		f.s.scale = 2
		if err := f.s.switchMirrorDesk(f.s.ctx, true); err != nil {
			t.Fatal(err)
		}
		m.log = nil
		if err := f.s.switchStream(f.s.ctx, withScreen(dlnet.ScreenOwn, "")); err != nil {
			t.Fatal(err)
		}
		if want := []string{"apply DP-5 eDP-1 Meta-0", "stop cast", "record virtual", "apply Meta-0", "switch off the rest"}; !slices.Equal(m.log, want) {
			t.Errorf("did %q, want %q", m.log, want)
		}
		if got := m.layout(t); !got.Equal(standInAlone(2, "v1")) || f.s.screenMode() != dlnet.ScreenOwn || f.s.standIn != "" {
			t.Errorf("layout %+v in mode %q, standing in for %q; want the own screen alone at 200 %%", got.Logical, f.s.screenMode(), f.s.standIn)
		}
		if d := f.s.deskOffState(); d == nil || !*d {
			t.Errorf("desk off %v, want true, which the client may turn on", d)
		}
	})
	t.Run("a session that found the desk locked may turn on a desk it stood in for", func(t *testing.T) {
		f, m := mirrorFixture(t)
		f.s.wasLocked = true
		if err := f.s.switchMirrorDesk(f.s.ctx, true); err != nil {
			t.Fatal(err)
		}
		if d := f.s.deskOffState(); d == nil || !*d {
			t.Fatalf("desk off %v, want true, which the client may switch: the client chose to mirror the unlocked desk", d)
		}
		if err := f.s.switchMirrorDesk(f.s.ctx, false); err != nil {
			t.Fatal(err)
		}
		mirroringItself(t, f, m, "eDP-1")
	})
}
