package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"desklink/internal/desktop"
	dlnet "desklink/internal/net"
)

// fakeLocks is the user's session lock. Locking it does what GNOME does: m
// loses every cast, and Mutter takes the virtual monitor out and lays out
// the desk (fakeMutter.lock).
type fakeLocks struct {
	mu        sync.Mutex
	locked    bool
	m         *fakeMutter
	lockCalls int
	// failUnlock is returned by the next UnlockSession, which then leaves
	// the session locked.
	failUnlock error
}

func (l *fakeLocks) Locked(context.Context) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.locked, nil
}

func (l *fakeLocks) LockSession(context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lockCalls++
	if !l.locked {
		l.locked = true
		l.m.lock()
	}
	return nil
}

func (l *fakeLocks) UnlockSession(context.Context) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.failUnlock; err != nil {
		l.failUnlock = nil
		return l.locked, err
	}
	was := l.locked
	l.locked = false
	l.m.castClosed = false
	return was, nil
}

// unlockAtDesk is someone typing the password at the desk.
func (l *fakeLocks) unlockAtDesk() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.locked = false
	l.m.castClosed = false
}

// lock closes every cast as GNOME does when the computer locks; Mutter
// takes a virtual monitor out of the layout at once and lays out the desk.
func (m *fakeMutter) lock() {
	m.castClosed = true
	m.log = append(m.log, "lock")
	for node, c := range m.casts {
		delete(m.casts, node)
		if strings.HasPrefix(c, "Meta-") {
			m.removeVirtual(c)
		}
	}
}

// lockFixture gives a session from fixture its lock and a client, and
// starts its pipeline.
func lockFixture(t *testing.T, f sessionFixture, m *fakeMutter) (*fakeLocks, func() dlnet.SessionInfo) {
	t.Helper()
	locks := &fakeLocks{m: m}
	f.s.d.locks = locks
	f.s.lockEvents = make(chan bool, 1)
	ws := connectClient(t, f)
	if err := f.s.startPipeline(f.s.ctx); err != nil {
		t.Fatal(err)
	}
	m.log = nil
	return locks, func() dlnet.SessionInfo { return readSessionInfo(t, ws) }
}

// lockDuringSession locks the computer and lets the session see it.
func lockDuringSession(t *testing.T, f sessionFixture, locks *fakeLocks) {
	t.Helper()
	if err := locks.LockSession(f.s.ctx); err != nil {
		t.Fatal(err)
	}
	f.s.onLockChange(f.s.ctx, true)
	if f.s.ctx.Err() != nil {
		t.Fatalf("the session ended as the computer locked: %v", context.Cause(f.s.ctx))
	}
}

// besideDesk is the desk's layout from before the session with a new
// virtual screen at 200 % to its right, primary or not.
func besideDesk(primary bool) desktop.DisplayLayout {
	l := beside(primary)
	l.Logical[2].Monitors[0].ModeID = "v1"
	return l
}

// TestALockPausesTheSession: GNOME stops every screen cast while the
// computer is locked. The session keeps its client instead of ending, drops
// the client's input so none of it reaches the lock screen, and the desk's
// monitors come on with the lock screen.
func TestALockPausesTheSession(t *testing.T) {
	f, m := ownScreenFixture(t, true)
	locks, info := lockFixture(t, f, m)
	f.s.HandleInput(1, keyDown(keyCtrl))
	if !f.in.held(keyCtrl) {
		t.Fatal("the client's key did not reach the desk before the lock")
	}
	if !f.s.useDeskOffered() {
		t.Error("a session keeping a locked desk dark does not offer Use the Desk")
	}

	lockDuringSession(t, f, locks)
	if f.in.held(keyCtrl) {
		t.Error("the key the client held is still down at the lock screen")
	}
	if !f.s.paused || f.s.capture != nil || f.s.enc != nil {
		t.Errorf("paused %v, capture %v, pipeline %v; want a paused session with no cast or pipeline", f.s.paused, f.s.capture, f.s.enc)
	}
	if got := m.layout(t); !got.Equal(deskBefore()) {
		t.Errorf("layout %+v, want the desk's monitors on as before the session", got.Logical)
	}
	got := info()
	if got.Paused != dlnet.PausedLocked || got.Screen != dlnet.ScreenOwn || got.Scale != 2 || got.DeskOff != nil || got.Primary != nil || got.UseDesk {
		t.Errorf("the client heard paused %q, screen %q at %v, desk off %v, primary %v, use desk %v; "+
			"want locked, its own screen at 2, and no switches", got.Paused, got.Screen, got.Scale, got.DeskOff, got.Primary, got.UseDesk)
	}

	f.s.HandleInput(2, keyDown(30))
	if f.in.held(30) {
		t.Error("a key the client sent while the computer was locked reached the desk")
	}
	if err := f.s.typeText(f.s.ctx, dlnet.Message{Payload: json.RawMessage(`{"text":"hunter2"}`)}); !errors.Is(err, errLocked) {
		t.Errorf("typing while locked: %v, want %v", err, errLocked)
	}
	f.s.onLockChange(f.s.ctx, true)
	if len(m.pipelines) != 1 || f.s.ctx.Err() != nil {
		t.Errorf("a second lock report started %d pipelines or ended the session (%v)", len(m.pipelines), f.s.ctx.Err())
	}
}

// TestAnUnlockAtTheDeskGivesTheClientItsScreenBesideTheDesk: the client's
// input is dropped while the computer is locked, so an unlock comes from
// the desk. Whoever typed the password is there: the client's screen comes
// back beside the desk's monitors, which stay on with the top bar, and the
// session owes no relock, also when the client asked for one.
func TestAnUnlockAtTheDeskGivesTheClientItsScreenBesideTheDesk(t *testing.T) {
	f, m := ownScreenFixture(t, true)
	f.s.lockAfter = true
	f.relock.owe(f.s.ctx)
	locks, info := lockFixture(t, f, m)
	lockDuringSession(t, f, locks)
	info()

	locks.unlockAtDesk()
	f.s.onLockChange(f.s.ctx, false)
	if f.s.paused || f.s.ctx.Err() != nil {
		t.Fatalf("paused %v, session ended %v; want the session going on", f.s.paused, context.Cause(f.s.ctx))
	}
	if got := m.layout(t); !got.Equal(besideDesk(false)) {
		t.Errorf("layout %+v, want the desk as before with the client's screen beside it and the primary on the desk", got.Logical)
	}
	if len(m.pipelines) != 2 || m.pipelines[1].NodeID != f.s.capture.NodeID {
		t.Errorf("%d pipelines, want a second one on the new cast", len(m.pipelines))
	}
	got := info()
	if got.Paused != "" || got.DeskOff == nil || *got.DeskOff || got.Primary == nil || *got.Primary || got.UseDesk || got.LockAfter {
		t.Errorf("the client heard paused %q, desk off %v, primary %v, use desk %v, lock after %v; "+
			"want the desk on and switchable, the primary on the desk, no lock after", got.Paused, got.DeskOff, got.Primary, got.UseDesk, got.LockAfter)
	}
	if f.s.wasLocked || f.relock.recorded() {
		t.Errorf("found locked %v, relock recorded %v; want neither, since someone at the desk unlocked it", f.s.wasLocked, f.relock.recorded())
	}
	f.s.HandleInput(3, keyDown(keyCtrl))
	if !f.in.held(keyCtrl) {
		t.Error("the client's keys do not reach the desk after the unlock")
	}
	if _, err := f.s.switchDesk(f.s.ctx, true); err != nil {
		t.Errorf("the client cannot turn off the desk it handed over: %v", err)
	}

	f.s.cleanup()
	if n := f.ctl.locks.Load(); n != 0 {
		t.Errorf("the end of the session locked the desk %d times, want none: someone is at it", n)
	}
}

// TestUnlockFromHereKeepsTheDeskDark: the client may unlock the computer
// itself, as when it locked by mistake from far away. The session then goes
// on as before the lock: the desk dark beside the client's screen, and
// locked again when the session ends.
func TestUnlockFromHereKeepsTheDeskDark(t *testing.T) {
	f, m := ownScreenFixture(t, true)
	locks, info := lockFixture(t, f, m)
	lockDuringSession(t, f, locks)
	info()

	f.s.handleMessage(f.s.ctx, dlnet.Message{Type: dlnet.MsgUnlock})
	if f.s.paused || f.s.ctx.Err() != nil {
		t.Fatalf("paused %v, session ended %v; want the session going on", f.s.paused, context.Cause(f.s.ctx))
	}
	if !m.st.DeskOff(virtualConnector) || !slices.Contains(m.log, "switch off the rest") {
		t.Errorf("layout %+v (%q), want the client's screen alone and the desk switched off", m.st.Logical, m.log)
	}
	if got := info(); got.Paused != "" || got.DeskOff != nil || !got.UseDesk {
		t.Errorf("the client heard paused %q, desk off %v, use desk %v; want Use the Desk again and no desk switch", got.Paused, got.DeskOff, got.UseDesk)
	}
	if !f.s.wasLocked || !f.relock.recorded() {
		t.Errorf("found locked %v, relock recorded %v; want both", f.s.wasLocked, f.relock.recorded())
	}
	f.s.cleanup()
	if n := f.ctl.locks.Load(); n != 1 {
		t.Errorf("the end of the session locked the desk %d times, want once", n)
	}

	t.Run("an unlock whose reply was lost still counts as the client's", func(t *testing.T) {
		f, m := ownScreenFixture(t, true)
		locks, _ := lockFixture(t, f, m)
		lockDuringSession(t, f, locks)
		locks.failUnlock = errors.New("no reply")
		f.s.unlockFromClient(f.s.ctx)
		locks.unlockAtDesk() // the unlock went through after all
		f.s.onLockChange(f.s.ctx, false)
		if !f.s.wasLocked || !m.st.DeskOff(virtualConnector) {
			t.Errorf("found locked %v, desk off %v; want the session to go on as one that found the desk locked", f.s.wasLocked, m.st.DeskOff(virtualConnector))
		}
	})
}

// TestAMirroringSessionShowsItsMonitorAgainAfterTheUnlock.
func TestAMirroringSessionShowsItsMonitorAgainAfterTheUnlock(t *testing.T) {
	f, m := mirrorFixture(t)
	locks, info := lockFixture(t, f, m)
	lockDuringSession(t, f, locks)
	if got := info(); got.Paused != dlnet.PausedLocked || got.Screen != dlnet.ScreenMirror || got.Mirroring != "eDP-1" {
		t.Errorf("the client heard paused %q, screen %q mirroring %q; want locked, mirroring eDP-1", got.Paused, got.Screen, got.Mirroring)
	}
	locks.unlockAtDesk()
	f.s.onLockChange(f.s.ctx, false)
	if f.s.paused || f.s.captured != "eDP-1" || f.s.capture == nil || f.s.capture.Virtual {
		t.Errorf("paused %v, recording %q; want eDP-1 mirrored again", f.s.paused, f.s.captured)
	}
	if want := []string{"lock", "stop cast", "record eDP-1"}; !slices.Equal(m.log, want) {
		t.Errorf("Mutter did %q, want %q", m.log, want)
	}
}

// TestAPausedSessionRefusesToChangeTheDesktop: while the computer is
// locked, a paused session changes nothing on the desktop, but a turned
// tablet still gets a screen of its new shape once it is unlocked.
func TestAPausedSessionRefusesToChangeTheDesktop(t *testing.T) {
	f, m := ownScreenFixture(t, true)
	locks, info := lockFixture(t, f, m)
	lockDuringSession(t, f, locks)
	info()
	m.log = nil
	for _, msg := range []dlnet.Message{
		{Type: dlnet.MsgLaunch, Payload: json.RawMessage(`{"id":"org.gnome.Terminal.desktop"}`)},
		{Type: dlnet.MsgScale, Payload: json.RawMessage(`{"scale":1.5}`)},
		{Type: dlnet.MsgDesk, Payload: json.RawMessage(`{"off":false}`)},
		{Type: dlnet.MsgStream, Payload: json.RawMessage(`{"screen":"mirror"}`)},
	} {
		f.s.handleMessage(f.s.ctx, msg)
	}
	if len(m.log) != 0 || f.s.scale != 2 || f.s.ctx.Err() != nil {
		t.Errorf("a paused session did %q, scale %v, ended %v; want nothing done", m.log, f.s.scale, f.s.ctx.Err())
	}
	f.s.handleMessage(f.s.ctx, dlnet.Message{Type: dlnet.MsgResize, Payload: json.RawMessage(`{"width":1600,"height":2560}`)})
	if len(m.pipelines) != 1 {
		t.Errorf("a resize while locked started %d pipelines, want none", len(m.pipelines)-1)
	}
	locks.unlockAtDesk()
	f.s.onLockChange(f.s.ctx, false)
	if last := m.pipelines[len(m.pipelines)-1]; last.CaptureWidth != 1600 || last.CaptureHeight != 2560 {
		t.Errorf("the screen came back at %dx%d, want 1600x2560", last.CaptureWidth, last.CaptureHeight)
	}
}

// TestUseTheDeskLocksTheComputer.
func TestUseTheDeskLocksTheComputer(t *testing.T) {
	f, m := ownScreenFixture(t, true)
	locks, _ := lockFixture(t, f, m)
	f.s.handleMessage(f.s.ctx, dlnet.Message{Type: dlnet.MsgUseDesk})
	if locks.lockCalls != 1 || !locks.locked {
		t.Fatalf("use_desk locked the computer %d times, want once", locks.lockCalls)
	}
	f.s.onLockChange(f.s.ctx, true)
	if !f.s.paused || m.st.DeskOff(virtualConnector) {
		t.Errorf("paused %v, desk off %v; want the session paused and the desk on with the lock screen", f.s.paused, m.st.DeskOff(virtualConnector))
	}
	f.s.handleMessage(f.s.ctx, dlnet.Message{Type: dlnet.MsgUseDesk})
	if locks.lockCalls != 1 {
		t.Errorf("use_desk while paused locked the computer again")
	}
	f2, _ := ownScreenFixture(t, false)
	if f2.s.useDeskOffered() {
		t.Error("a session beside an unlocked desk offers Use the Desk")
	}
}

// TestAPipelineThatFailsAsTheComputerLocksPausesTheSession: GNOME closes
// the cast as it locks, which can fail the pipeline before the lock shows
// in logind; the session waits a moment for the lock before it ends.
func TestAPipelineThatFailsAsTheComputerLocksPausesTheSession(t *testing.T) {
	saved := lockSettle
	lockSettle = 50 * time.Millisecond
	t.Cleanup(func() { lockSettle = saved })
	f, m := ownScreenFixture(t, true)
	locks, _ := lockFixture(t, f, m)
	enc := f.s.enc.(videoEncoder)
	if err := locks.LockSession(f.s.ctx); err != nil {
		t.Fatal(err)
	}
	f.s.pipelineFailed(enc, errors.New("stream error"))
	if f.s.ctx.Err() != nil {
		t.Fatalf("the session ended: %v", context.Cause(f.s.ctx))
	}
	select {
	case locked := <-f.s.lockEvents:
		if !locked {
			t.Error("the control loop heard an unlock")
		}
	default:
		t.Error("the control loop heard nothing of the lock")
	}

	f2, m2 := ownScreenFixture(t, false)
	lockFixture(t, f2, m2)
	f2.s.pipelineFailed(f2.s.enc.(videoEncoder), errors.New("stream error"))
	if f2.s.ctx.Err() == nil {
		t.Error("a pipeline that failed with the computer unlocked did not end the session")
	}
	f3, m3 := ownScreenFixture(t, false)
	lockFixture(t, f3, m3)
	old := f3.s.enc.(videoEncoder)
	f3.s.stopPipeline()
	f3.s.pipelineFailed(old, errors.New("stream error"))
	if f3.s.ctx.Err() != nil {
		t.Error("a pipeline the session had stopped ended it")
	}
}
