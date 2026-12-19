package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	dlnet "desklink/internal/net"
)

// While the computer is locked, GNOME Shell inhibits remote access and
// Mutter closes every screen cast (docs/desktop.md, "The lock screen"). A
// session that sees the computer lock therefore pauses instead of ending:
// it keeps the client's connection, drops the client's input and waits for
// the unlock. Locking also removes the client's own screen, so Mutter turns
// the desk's monitors on with the lock screen; whoever is at the desk can
// unlock there and use the desk beside the client's screen
// (docs/desktop.md, "Locking during a session").

const (
	// lockPoll is how often a session reads whether the computer is locked.
	lockPoll = 500 * time.Millisecond
	// lockReadTimeout bounds one read of the lock.
	lockReadTimeout = 2 * time.Second
)

// lockSettle is how long a session whose pipeline failed waits to see the
// computer locked before it counts the failure as one: GNOME closes the
// cast as it locks, and the cast may close before logind's LockedHint
// changes. A variable so tests can shorten it.
var lockSettle = 2 * time.Second

// GNOME lets screen casts start again only once it has put the lock screen
// away, which may come a moment after logind reports the unlock, so a
// session that shows its screen again after an unlock tries a refused cast
// again every resumeRetry for up to resumeWait. Variables so tests can
// shorten them.
var (
	resumeRetry = 300 * time.Millisecond
	resumeWait  = 3 * time.Second
)

// errLocked refuses what a paused session cannot do.
var errLocked = errors.New("the computer is locked: unlock it at the desk, or with Unlock from Here")

// locked reads whether the computer is locked.
func (s *session) locked(ctx context.Context) (bool, error) {
	if s.d.locks == nil {
		return false, errors.New("no lock to read")
	}
	ctx, cancel := context.WithTimeout(ctx, lockReadTimeout)
	defer cancel()
	return s.d.locks.Locked(ctx)
}

// watchLock tells the control loop whenever the computer locks or unlocks
// until ctx ends (onLockChange).
func (s *session) watchLock(ctx context.Context) {
	if s.d.locks == nil {
		return
	}
	last, err := s.locked(ctx)
	known := err == nil
	t := time.NewTicker(lockPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		locked, err := s.locked(ctx)
		if err != nil || (known && locked == last) {
			continue
		}
		known, last = true, locked
		s.noteLock(locked)
	}
}

// noteLock queues a lock change for the control loop, replacing one it has
// not taken yet.
func (s *session) noteLock(locked bool) {
	select {
	case <-s.lockEvents:
	default:
	}
	select {
	case s.lockEvents <- locked:
	default:
	}
}

// lockedWithin reports whether the computer is locked or locks within limit.
func (s *session) lockedWithin(ctx context.Context, limit time.Duration) bool {
	if s.d.locks == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	t := time.NewTicker(lockPoll / 5)
	defer t.Stop()
	for {
		if locked, err := s.locked(ctx); err == nil && locked {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		}
	}
}

// pipelineFailed ends the session for a failure of its video pipeline enc,
// unless the computer locked: GNOME closed the cast, and the session pauses
// instead. A pipeline the session has replaced or stopped to pause no
// longer counts.
func (s *session) pipelineFailed(enc videoEncoder, err error) {
	s.encMu.Lock()
	current := s.enc == videoPipeline(enc)
	s.encMu.Unlock()
	if !current || s.inputIsPaused() {
		return
	}
	if s.lockedWithin(s.ctx, lockSettle) {
		s.noteLock(true)
		return
	}
	s.cancel(err)
}

// onLockChange answers the computer locking or unlocking during the
// session, in the control loop.
func (s *session) onLockChange(ctx context.Context, locked bool) {
	switch {
	case locked && !s.paused && s.capture != nil:
		s.pause(ctx)
	case !locked && s.paused:
		s.resume(ctx, s.clientUnlocked)
	}
}

// pause stops showing the client the desktop while the computer is locked.
// The client's input stops first and every key it held is released, so no
// key reaches the lock screen from the client; then the pipeline stops and
// the cast, which GNOME has closed, is let go. A virtual screen goes with
// its cast: once Mutter has taken it out of the layout, the desk's monitors
// are on (Mutter turns them on itself, and the session does if it did not),
// showing the lock screen. The session keeps what it showed, to show it
// again after the unlock (resume).
func (s *session) pause(ctx context.Context) {
	slog.Info("the computer locked during the session; waiting for it to be unlocked")
	s.pauseInput()
	s.pausedOwn, s.pausedMirror = s.ownScreen(), s.mirroring()
	s.paused, s.clientUnlocked = true, false
	if !s.stopPipeline() {
		s.cancel(errPipelineStuck)
		return
	}
	if s.capture.Virtual {
		s.letVirtualScreenGo(ctx)
	} else {
		stepCtx, cancel := teardownContext(ctx)
		if err := s.d.stopCast(stepCtx, s.capture); err != nil {
			slog.Debug("close the screencast GNOME stopped for the lock", "err", err)
		}
		cancel()
	}
	s.useCapture(nil)
	s.captured, s.standIn = "", ""
	s.sendSessionInfo(ctx)
}

// letVirtualScreenGo lets go of the virtual screen of a paused session:
// GNOME has closed its cast, and nothing touches the layout until Mutter
// has taken the monitor out of it (waitVirtualGone). The desk's monitors
// come on with the lock screen; if Mutter left them off, the session turns
// them on as before the session.
func (s *session) letVirtualScreenGo(ctx context.Context) {
	stepCtx, cancel := teardownContext(ctx)
	if err := s.d.stopCast(stepCtx, s.capture); err != nil {
		slog.Debug("close the screencast GNOME stopped for the lock", "err", err)
	}
	cancel()
	stepCtx, cancel = teardownContext(ctx)
	defer cancel()
	gone := s.waitVirtualGone(stepCtx)
	if !gone && s.captured != "" {
		s.closedVirtual = append(s.closedVirtual, s.captured)
	}
	if gone && s.turnedDeskOff && s.deskStillOff(stepCtx) {
		slog.Warn("the desk's monitors stayed off as the computer locked; turning them on")
		s.restoreDesk(stepCtx)
	}
	s.ownAlone, s.ownPrimary, s.turnedDeskOff = false, false, false
	s.deskArranged = nil
}

// resume shows the client its screen again once the computer is unlocked:
// its own screen, or the monitor it mirrored. byClient says the client
// unlocked it (unlockFromClient); the session then goes on as before the
// lock. Otherwise the unlock came from the desk, since the client's input
// was dropped meanwhile: someone there typed the password, so the session
// hands the desk to them (handToDesk) and places the client's screen beside
// the desk's monitors, which stay on.
func (s *session) resume(ctx context.Context, byClient bool) {
	if !byClient {
		s.handToDesk()
	}
	slog.Info("the computer was unlocked during the session; showing the client its screen again", "at_desk", !byClient)
	err := s.startCaptureAgain(ctx)
	if err == nil {
		err = s.startPipeline(ctx)
	}
	if err == nil && s.capture.Virtual {
		err = s.placeNewScreen(ctx)
	}
	if err != nil {
		if ctx.Err() == nil {
			s.cancel(fmt.Errorf("show the client its screen after the unlock: %w", err))
		}
		return
	}
	s.paused, s.clientUnlocked = false, false
	s.resumeInput()
	s.sendSessionInfo(ctx)
}

// startCaptureAgain starts the cast of what the session showed before the
// lock, trying again while GNOME refuses it (resumeWait). A virtual screen
// that cannot start leaves the session mirroring, as at a session's start.
func (s *session) startCaptureAgain(ctx context.Context) error {
	start := func() error {
		if s.pausedOwn {
			return s.startVirtualCapture(ctx)
		}
		return s.startMonitorCapture(ctx, s.pausedMirror)
	}
	deadline := time.Now().Add(resumeWait)
	err := start()
	for err != nil && ctx.Err() == nil && time.Now().Before(deadline) {
		slog.Debug("start the cast again after the unlock", "err", err)
		select {
		case <-ctx.Done():
		case <-time.After(resumeRetry):
		}
		err = start()
	}
	if err != nil && s.pausedOwn && ctx.Err() == nil {
		slog.Warn("no virtual screen after the unlock; mirroring a monitor instead", "err", err)
		err = s.startMonitorCapture(ctx, s.pausedMirror)
	}
	return err
}

// handToDesk makes the session one that found the desk unlocked, for an
// unlock at the desk: whoever unlocked it is there, so the session owes no
// relock and does not lock the desk when it ends, also when its client
// asked (lock_after); the desk's monitors stay on, and GNOME's top bar stays
// on the desk. The client may still turn the desk off or move the primary.
func (s *session) handToDesk() {
	s.wasLocked, s.lockAfter, s.deskOffByClient = false, false, false
	desk := false
	s.primaryChoice = &desk
	s.d.relock.forget()
}

// useDesk answers a use_desk message: it locks the computer, so the
// session pauses and the desk's monitors come on with the lock screen,
// where whoever is at the desk can unlock it.
func (s *session) useDesk(ctx context.Context) {
	if s.paused {
		return
	}
	if s.d.locks == nil {
		s.reportError(ctx, errors.New("the computer cannot be locked"))
		return
	}
	lockCtx, cancel := context.WithTimeout(ctx, unlockTimeout)
	defer cancel()
	if err := s.d.locks.LockSession(lockCtx); err != nil {
		s.reportError(ctx, fmt.Errorf("lock the computer: %w", err))
	}
}

// unlockFromClient answers an unlock message while the session is paused:
// it unlocks the computer as a session start does and goes on as before
// the lock, the desk's monitors off beside the client's own screen as for
// a desk the session found locked. The relock is recorded before the
// unlock, so a desklinkd that dies right after it still locks the desk on
// its next start.
func (s *session) unlockFromClient(ctx context.Context) {
	if !s.paused {
		return
	}
	if s.d.locks == nil {
		s.reportError(ctx, errors.New("the computer cannot be unlocked"))
		return
	}
	unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlockTimeout)
	defer cancel()
	s.d.relock.owe(unlockCtx)
	// An unlock whose reply was lost may have worked: the session then
	// counts the unlock as the client's when the lock watch reports it.
	s.wasLocked, s.clientUnlocked = true, true
	if _, err := s.d.locks.UnlockSession(unlockCtx); err != nil {
		s.reportError(ctx, fmt.Errorf("unlock the computer: %w", err))
		return
	}
	s.resume(ctx, true)
}

// pauseInput stops the client's input: once it returns, no injection of the
// client's is under way and none starts until resumeInput. Every key,
// button and pen contact the client held is released.
func (s *session) pauseInput() {
	s.inputGate.Lock()
	s.inputPaused = true
	s.inputGate.Unlock()
	if err := s.d.injector.ReleaseAll(); err != nil {
		slog.Warn("release held keys as the computer locked", "err", err)
	}
}

// resumeInput lets the client's input through again.
func (s *session) resumeInput() {
	s.inputGate.Lock()
	s.inputPaused = false
	s.inputGate.Unlock()
}

// inputIsPaused reports whether the client's input is dropped.
func (s *session) inputIsPaused() bool {
	s.inputGate.RLock()
	defer s.inputGate.RUnlock()
	return s.inputPaused
}

// pausedState is SessionInfo.Paused.
func (s *session) pausedState() string {
	if s.paused {
		return dlnet.PausedLocked
	}
	return ""
}

// allowedWhilePaused reports whether a paused session takes a message of
// type t: those that change nothing on the locked desktop. A switch of the
// screen, a launch and the like are refused.
func allowedWhilePaused(t string) bool {
	switch t {
	case dlnet.MsgUnlock, dlnet.MsgUseDesk, dlnet.MsgResize, dlnet.MsgQuality, dlnet.MsgMaxFPS, dlnet.MsgTiles,
		dlnet.MsgKeepAwake, dlnet.MsgLockAfter, dlnet.MsgMic, dlnet.MsgClipboard, dlnet.MsgClipboardRequest, dlnet.MsgReqIDR:
		return true
	}
	return false
}

// resizePaused answers a resize message while the session is paused: the
// client's own screen gets the new size when it comes back (resume), so a
// tablet turned meanwhile gets a screen of its new shape.
func (s *session) resizePaused(ctx context.Context, w, h int) {
	if !s.pausedOwn {
		s.reportError(ctx, errors.New("only the client's own screen can change its size"))
		return
	}
	if w < minStreamDim || w > maxStreamDim || h < minStreamDim || h > maxStreamDim {
		s.reportError(ctx, fmt.Errorf("a %dx%d screen is outside %d to %d pixels a side", w, h, minStreamDim, maxStreamDim))
		return
	}
	w, h = w&^1, h&^1
	if w != s.captureW || h != s.captureH {
		s.newLadder(w, h)
		s.pointerMu.Lock()
		s.screenW, s.screenH = w, h
		s.pointerMu.Unlock()
	}
	s.sendSessionInfo(ctx)
}
