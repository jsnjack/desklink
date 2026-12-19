package viewer

import (
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"desklink/internal/client"
	dlnet "desklink/internal/net"
)

// The host pauses a session while the computer is locked: GNOME stops
// every screen cast then, and the host drops this client's input, so the
// password is typed at the desk (docs/laptop.md, "Locked at the desk").

// lockedLine is what the paused session's card says.
const lockedLine = "Locked at the desk. Unlock there to use both screens."

// buildLockedCard builds the card shown over the last frame while the
// session is paused: one line, Unlock from Here and Disconnect.
func (v *streamView) buildLockedCard() *gtk.Box {
	label := gtk.NewLabel(lockedLine)
	label.SetWrap(true)
	unlock := gtk.NewButtonWithLabel("Unlock from Here")
	unlock.AddCSSClass("suggested-action")
	unlock.AddCSSClass("pill")
	unlock.SetTooltipText("Unlocks the computer from this laptop; the desk's monitors stay dark")
	unlock.ConnectClicked(v.unlockHere)
	leave := gtk.NewButtonWithLabel("Disconnect")
	leave.AddCSSClass("pill")
	leave.ConnectClicked(v.disconnect)
	buttons := gtk.NewBox(gtk.OrientationHorizontal, 12)
	buttons.SetHAlign(gtk.AlignCenter)
	buttons.Append(unlock)
	buttons.Append(leave)
	card := gtk.NewBox(gtk.OrientationVertical, 12)
	card.AddCSSClass("card")
	card.AddCSSClass("osd")
	card.SetHAlign(gtk.AlignCenter)
	card.SetVAlign(gtk.AlignStart)
	card.SetMarginTop(24)
	card.SetMarginStart(24)
	card.SetMarginEnd(24)
	inner := gtk.NewBox(gtk.OrientationVertical, 12)
	inner.SetMarginTop(16)
	inner.SetMarginBottom(16)
	inner.SetMarginStart(20)
	inner.SetMarginEnd(20)
	inner.Append(label)
	inner.Append(buttons)
	card.Append(inner)
	card.SetVisible(false)
	return card
}

// showPaused shows the locked card while the session is paused.
func (v *streamView) showPaused(info dlnet.SessionInfo) {
	v.lockedCard.SetVisible(info.Paused == dlnet.PausedLocked)
}

// unlockHere unlocks the computer from this laptop.
func (v *streamView) unlockHere() {
	v.request(func(s *client.Session) error { return s.Unlock() })
}

// useDesk locks the computer so that it can be unlocked at the desk.
func (v *streamView) useDesk() {
	v.request(func(s *client.Session) error { return s.UseDesk() })
}
