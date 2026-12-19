package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	stdnet "net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"desklink/internal/config"
	"desklink/internal/crypto"
	dlnet "desklink/internal/net"
)

func frag(id uint16, index, count uint16, key bool, data string) dlnet.VideoFragment {
	return dlnet.VideoFragment{FrameID: id, Index: index, Count: count, Keyframe: key, Data: []byte(data)}
}

func ids(frames []EncodedFrame) []uint16 {
	out := []uint16{}
	for _, f := range frames {
		out = append(out, f.ID)
	}
	return out
}

func feed(a *FrameAssembler, fs ...dlnet.VideoFragment) []uint16 {
	out := []uint16{}
	for _, f := range fs {
		out = append(out, ids(a.Add(f))...)
	}
	return out
}

// The same cases as FrameAssemblerTest.kt, so both clients recover alike.
func TestFrameAssembler(t *testing.T) {
	cases := []struct {
		name  string
		steps [][]dlnet.VideoFragment
		want  [][]uint16
		check func(*testing.T, *FrameAssembler)
	}{
		{
			name:  "waits for a keyframe",
			steps: [][]dlnet.VideoFragment{{frag(1, 0, 1, false, "p")}, {frag(2, 0, 1, true, "k"), frag(3, 0, 1, false, "p")}},
			want:  [][]uint16{{}, {2, 3}},
		},
		{
			name:  "holds a later frame until the earlier one completes",
			steps: [][]dlnet.VideoFragment{{frag(1, 0, 1, true, "k")}, {frag(2, 0, 2, false, "x"), frag(3, 0, 1, false, "p")}, {frag(2, 1, 2, false, "y")}},
			want:  [][]uint16{{1}, {}, {2, 3}},
		},
		{
			name: "declares loss two frames later and recovers at the next keyframe",
			steps: [][]dlnet.VideoFragment{
				{frag(1, 0, 1, true, "k"), frag(2, 0, 2, false, "half"), frag(3, 0, 1, false, "p")},
				{frag(4, 0, 1, false, "p")},
				{frag(5, 0, 1, false, "p")},
				{frag(6, 0, 1, true, "k"), frag(7, 0, 1, false, "p")},
			},
			want: [][]uint16{{1}, {}, {}, {6, 7}},
			check: func(t *testing.T, a *FrameAssembler) {
				if a.NeedKeyframe() {
					t.Error("still waiting after the keyframe")
				}
			},
		},
		{
			name:  "frame IDs wrap",
			steps: [][]dlnet.VideoFragment{{frag(65534, 0, 1, true, "k"), frag(65535, 0, 1, false, "p"), frag(0, 0, 1, false, "p"), frag(1, 0, 1, false, "p")}},
			want:  [][]uint16{{65534, 65535, 0, 1}},
		},
		{
			name:  "a forced keyframe drops until the next one",
			steps: [][]dlnet.VideoFragment{{frag(1, 0, 1, true, "k")}, nil, {frag(2, 0, 1, false, "p")}, {frag(3, 0, 1, true, "k")}},
			want:  [][]uint16{{1}, {}, {}, {3}},
		},
		{
			name:  "ignores fragments of delivered frames",
			steps: [][]dlnet.VideoFragment{{frag(1, 0, 1, true, "k"), frag(2, 0, 1, false, "p")}, {frag(1, 0, 1, true, "k")}},
			want:  [][]uint16{{1, 2}, {}},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := NewFrameAssembler()
			for i, step := range c.steps {
				if step == nil {
					a.ForceKeyframe()
				}
				if got := feed(a, step...); !reflect.DeepEqual(got, c.want[i]) {
					t.Errorf("step %d: frames %v, want %v", i, got, c.want[i])
				}
			}
			if c.check != nil {
				c.check(t, a)
			}
		})
	}
	t.Run("reassembles fragments in index order", func(t *testing.T) {
		a := NewFrameAssembler()
		var out []EncodedFrame
		for _, f := range []dlnet.VideoFragment{frag(5, 2, 3, true, "c"), frag(5, 0, 3, true, "a"), frag(5, 1, 3, true, "b")} {
			out = append(out, a.Add(f)...)
		}
		if len(out) != 1 || string(out[0].Data) != "abc" {
			t.Fatalf("frames %+v", out)
		}
	})
}

func TestDistance(t *testing.T) {
	cases := []struct {
		a, b uint16
		want int
	}{{0, 65535, 1}, {65535, 0, -1}, {20, 10, 10}}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%d-%d", c.a, c.b), func(t *testing.T) {
			if got := distance(c.a, c.b); got != c.want {
				t.Errorf("got %d, want %d", got, c.want)
			}
		})
	}
}

func TestLossMeter(t *testing.T) {
	t.Run("an empty window reports zero", func(t *testing.T) {
		var m LossMeter
		if got := m.Sample(); got != 0 {
			t.Errorf("got %d", got)
		}
	})
	var m LossMeter
	for _, s := range []uint32{1, 2, 4, 5} {
		m.Observe(s)
	}
	if got := m.Sample(); got != 2000 {
		t.Errorf("first window %d, want 2000", got)
	}
	for s := uint32(6); s <= 9; s++ {
		m.Observe(s)
	}
	if got := m.Sample(); got != 0 {
		t.Errorf("second window %d, want 0", got)
	}
}

func TestContentRectAndNormalize(t *testing.T) {
	cases := []struct {
		name         string
		widget       [2]float64
		px, py       float64
		wantX, wantY int32
	}{
		{"same aspect", [2]float64{1280, 800}, 640, 400, AbsMax / 2, AbsMax / 2},
		{"pillarboxed: left border clamps to 0", [2]float64{1600, 800}, 100, 400, 0, AbsMax / 2},
		{"letterboxed: centre of the picture", [2]float64{1280, 1000}, 640, 500, AbsMax / 2, AbsMax / 2},
		{"letterboxed: top of the picture", [2]float64{1280, 1000}, 0, 100, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := ContentRect(c.widget[0], c.widget[1], 2560, 1600)
			x, y := Normalize(c.px, c.py, r)
			if diff(x, c.wantX) > 1 || diff(y, c.wantY) > 1 {
				t.Errorf("(%v,%v) in %+v → (%d,%d), want (%d,%d)", c.px, c.py, r, x, y, c.wantX, c.wantY)
			}
		})
	}
}

func diff(a, b int32) int32 {
	if a > b {
		return a - b
	}
	return b - a
}

func TestButtonsAndKeys(t *testing.T) {
	buttons := map[uint]uint16{1: ButtonLeft, 2: ButtonMiddle, 3: ButtonRight, 8: ButtonSide, 9: ButtonExtra}
	for gdk, want := range buttons {
		t.Run(fmt.Sprintf("button %d", gdk), func(t *testing.T) {
			if got, ok := ButtonCode(gdk); !ok || got != want {
				t.Errorf("got %d %v, want %d", got, ok, want)
			}
		})
	}
	keys := []struct {
		keycode uint
		want    uint16
		ok      bool
	}{{9, 1, true}, {38, 30, true}, {133, 125, true}, {8, 0, false}, {300, 0, false}}
	for _, k := range keys {
		t.Run(fmt.Sprintf("keycode %d", k.keycode), func(t *testing.T) {
			if got, ok := EvdevFromKeycode(k.keycode); got != k.want || ok != k.ok {
				t.Errorf("got %d %v", got, ok)
			}
		})
	}
}

func TestScrollAccumulator(t *testing.T) {
	cases := []struct {
		name      string
		dx, dy    float64
		surface   bool
		wantH     int32
		wantWheel int32
	}{
		{"one wheel notch down", 0, 1, false, 0, -120},
		{"one notch right", 1, 0, false, 120, 0},
		{"20 touchpad pixels up", 0, -20, true, 0, 60},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var a ScrollAccumulator
			h, w := a.Add(c.dx, c.dy, c.surface)
			if h != c.wantH || w != c.wantWheel {
				t.Errorf("got (%d,%d), want (%d,%d)", h, w, c.wantH, c.wantWheel)
			}
		})
	}
	t.Run("fractions carry over", func(t *testing.T) {
		var a ScrollAccumulator
		_, w1 := a.Add(0, -0.1, true)
		_, w2 := a.Add(0, -0.3, true)
		if w1 != 0 || w2 != 1 {
			t.Errorf("got %d then %d, want 0 then 1", w1, w2)
		}
	})
}

func TestKeyTracker(t *testing.T) {
	var k KeyTracker
	if k.Press(29) {
		t.Error("first press reported as repeat")
	}
	if !k.Press(29) {
		t.Error("second press not reported as repeat")
	}
	k.Press(30)
	k.Release(30)
	up := k.ReleaseAll()
	if len(up) != 1 || up[0].Code != 29 || up[0].Flags != 0 {
		t.Errorf("release %+v", up)
	}
	if len(k.ReleaseAll()) != 0 {
		t.Error("released twice")
	}
}

func TestHeldInput(t *testing.T) {
	var h heldInput
	if got := h.snapshot(); len(got) != 1 || got[0].Flags != heldNone {
		t.Errorf("empty snapshot %+v", got)
	}
	h.observe(dlnet.InputEvent{Kind: dlnet.InputKey, Flags: 1, Code: 29})
	h.observe(dlnet.InputEvent{Kind: dlnet.InputMouseButton, Flags: 1, Code: ButtonLeft})
	h.observe(dlnet.InputEvent{Kind: dlnet.InputKey, Flags: 1, Code: 46})
	h.observe(dlnet.InputEvent{Kind: dlnet.InputKey, Flags: 0, Code: 46})
	want := []dlnet.InputEvent{
		{Kind: dlnet.InputHeld, Flags: heldKey, Code: 29},
		{Kind: dlnet.InputHeld, Flags: heldButton, Code: ButtonLeft},
	}
	if got := h.snapshot(); !reflect.DeepEqual(got, want) {
		t.Errorf("snapshot %+v, want %+v", got, want)
	}
	release := []dlnet.InputEvent{
		{Kind: dlnet.InputKey, Code: 29},
		{Kind: dlnet.InputMouseButton, Code: ButtonLeft},
	}
	if got := h.releaseAll(); !reflect.DeepEqual(got, release) {
		t.Errorf("release %+v, want %+v", got, release)
	}
	if got := h.snapshot(); len(got) != 1 || got[0].Flags != heldNone {
		t.Errorf("snapshot after release %+v, want none held", got)
	}
}

func TestStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts.json")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if hosts := s.Hosts(); len(hosts) != 1 || hosts[0].IP != DefaultIP {
		t.Fatalf("default hosts %+v", hosts)
	}
	p, err := s.Add("Office", "10.0.0.5", 9443)
	if err != nil {
		t.Fatal(err)
	}
	p.PeerID, p.Fingerprint, p.PeerKey = "peer", "fp", []byte{1, 2}
	if err := s.Update(p); err != nil {
		t.Fatal(err)
	}
	if err := s.ChangeSettings(p.ID, func(set *Settings) { set.Preset = "office" }); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := reopened.FindByAddress("10.0.0.5", 9443)
	if !ok || !got.Paired() || !bytes.Equal(got.PeerKey, []byte{1, 2}) {
		t.Errorf("reloaded %+v", got)
	}
	if Presets[0].ID != "auto" || !Presets[0].Auto {
		t.Error("auto must be the first, default preset")
	}
	if got := reopened.Settings(p.ID).PresetOf().ID; got != "office" {
		t.Errorf("preset %q", got)
	}
	level := Level{Width: 1920, Height: 1200, FPS: 60}
	if err := reopened.SetLevel(p.ID, "wg0", level); err != nil {
		t.Fatal(err)
	}
	if got, ok := reopened.Host(p.ID); !ok || got.Levels["wg0"] != level {
		t.Errorf("level not remembered: %+v", got)
	}
	if err := reopened.ChangeSettings(p.ID, func(set *Settings) { set.Codec = "hevc" }); err != nil || reopened.Settings(p.ID).Codec != "hevc" {
		t.Errorf("codec %q, %v", reopened.Settings(p.ID).Codec, err)
	}
	if err := reopened.Delete(p.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := reopened.Host(p.ID); ok {
		t.Error("host still saved after delete")
	}
}

func TestStoreSharedBetweenProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts.json")
	gui, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	desk := gui.Hosts()[0].ID
	if err := gui.ChangeSettings(desk, func(set *Settings) { set.Preset = "balanced" }); err != nil {
		t.Fatal(err)
	}
	cli, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.Add("Paired by CLI", "10.0.0.9", 9443); err != nil {
		t.Fatal(err)
	}
	if err := gui.ChangeSettings(desk, func(set *Settings) { set.Codec = "av1" }); err != nil {
		t.Fatal(err)
	}
	if _, ok := gui.FindByAddress("10.0.0.9", 9443); !ok {
		t.Error("the GUI's save dropped the host the CLI added")
	}
	if set := cli.Settings(desk); set.Preset != "balanced" || set.Codec != "av1" {
		t.Errorf("the CLI sees preset %q codec %q", set.Preset, set.Codec)
	}
}

func TestStoreRemembersTheScreenChoices(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts.json")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	first := s.Hosts()[0].ID
	t.Run("nothing is chosen at first", func(t *testing.T) {
		if set := s.Settings(first); set != (Settings{}) {
			t.Errorf("settings %+v, want none chosen and the microphone off", set)
		}
	})
	t.Run("choices survive reopening the store", func(t *testing.T) {
		err := s.ChangeSettings(first, func(set *Settings) {
			set.Screen, set.Scale, set.KeepAwake, set.Mic = dlnet.ScreenMirror, 1.75, dlnet.KeepAwakeUntilReturn, true
			set.PrimaryOnDesk, set.DeskOff = true, true
		})
		if err != nil {
			t.Fatal(err)
		}
		reopened, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		want := Settings{Screen: dlnet.ScreenMirror, Scale: 1.75, KeepAwake: dlnet.KeepAwakeUntilReturn, Mic: true, PrimaryOnDesk: true, DeskOff: true}
		if got := reopened.Settings(first); got != want {
			t.Errorf("settings %+v, want %+v", got, want)
		}
	})
	t.Run("the monitor to mirror is remembered per host", func(t *testing.T) {
		desk, err := s.Add("Desk", "10.0.0.1", DefaultPort)
		if err != nil {
			t.Fatal(err)
		}
		other, err := s.Add("Other", "10.0.0.2", DefaultPort)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetMonitor(desk.ID, "DP-5"); err != nil {
			t.Fatal(err)
		}
		reopened, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := reopened.Host(desk.ID); got.Monitor != "DP-5" {
			t.Errorf("desk mirrors %q, want DP-5", got.Monitor)
		}
		if got, _ := reopened.Host(other.ID); got.Monitor != "" {
			t.Errorf("another host mirrors %q, want no choice", got.Monitor)
		}
	})
}

func TestSettingsPerHost(t *testing.T) {
	// hosts.json from before settings were per host: store-wide settings and
	// two hosts without their own.
	const before = `{"hosts":[{"id":"home","name":"Home","ip":"10.0.0.1","port":9443},{"id":"work","name":"Work","ip":"10.0.0.2","port":9443}],
		"preset":"office","codec":"hevc","screen":"mirror","scale":1.5,"keep_awake":60,"lock_after":true,"mic":true}`
	open := func(t *testing.T) *Store {
		t.Helper()
		path := filepath.Join(t.TempDir(), "hosts.json")
		if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	old := Settings{Preset: "office", Codec: "hevc", Screen: dlnet.ScreenMirror, Scale: 1.5, KeepAwake: 60, LockAfter: true, Mic: true}
	t.Run("every host keeps the settings it had", func(t *testing.T) {
		s := open(t)
		for _, id := range []string{"home", "work"} {
			if got := s.Settings(id); got != old {
				t.Errorf("%s: settings %+v, want %+v", id, got, old)
			}
		}
	})
	t.Run("a change reaches only its host", func(t *testing.T) {
		s := open(t)
		if err := s.ChangeSettings("home", func(set *Settings) { set.Preset, set.Screen = "sharp", dlnet.ScreenOwn }); err != nil {
			t.Fatal(err)
		}
		if got := s.Settings("home"); got.Preset != "sharp" || got.Screen != dlnet.ScreenOwn || got.Codec != "hevc" {
			t.Errorf("home: settings %+v, want sharp and own with the rest as before", got)
		}
		if got := s.Settings("work"); got != old {
			t.Errorf("work: settings %+v, want %+v as before", got, old)
		}
	})
	t.Run("a host added later starts with the settings chosen last", func(t *testing.T) {
		s := open(t)
		if err := s.ChangeSettings("work", func(set *Settings) { set.Preset = "crisp" }); err != nil {
			t.Fatal(err)
		}
		added, err := s.Add("New", "10.0.0.3", DefaultPort)
		if err != nil {
			t.Fatal(err)
		}
		want := old
		want.Preset = "crisp"
		if got := s.Settings(added.ID); got != want {
			t.Errorf("new host: settings %+v, want %+v", got, want)
		}
		if err := s.ChangeSettings("home", func(set *Settings) { set.Mic = false }); err != nil {
			t.Fatal(err)
		}
		if got := s.Settings(added.ID); got != want {
			t.Errorf("new host after a change to another: settings %+v, want %+v", got, want)
		}
	})
	t.Run("a host that is not saved cannot change", func(t *testing.T) {
		s := open(t)
		if err := s.ChangeSettings("gone", func(*Settings) {}); err == nil {
			t.Error("changed the settings of a host that is not saved")
		}
	})
}

func TestPresetByID(t *testing.T) {
	if PresetByID("office").QP != 24 || PresetByID("unknown").ID != "auto" {
		t.Error("PresetByID did not find the preset or fall back to auto")
	}
	t.Run("sharp is the full size at a fixed fine quantizer", func(t *testing.T) {
		p := PresetByID("sharp")
		if !p.Fixed || p.Auto || p.QP != 12 || p.Width != 2560 || p.Height != 1600 || p.FPS != 120 {
			t.Errorf("sharp %+v", p)
		}
	})
	t.Run("auto starts at the same quantizer as sharp", func(t *testing.T) {
		if p := PresetByID("auto"); p.QP != PresetByID("sharp").QP || p.Fixed {
			t.Errorf("auto %+v", p)
		}
	})
}

func TestLevelToRemember(t *testing.T) {
	ladder := []Level{
		{Width: 2560, Height: 1600, FPS: 120}, {Width: 2560, Height: 1600, FPS: 60}, {Width: 2560, Height: 1600, FPS: 30},
		{Width: 1920, Height: 1200, FPS: 30}, {Width: 1280, Height: 800, FPS: 30},
	}
	cases := []struct {
		name string
		info dlnet.SessionInfo
		want Level
		ok   bool
	}{
		{"the top level is remembered", dlnet.SessionInfo{Auto: true, Level: 0, Levels: ladder}, ladder[0], true},
		{"one level below the top is remembered", dlnet.SessionInfo{Auto: true, Level: 1, Levels: ladder}, ladder[1], true},
		{"a lower level is remembered as one below the top", dlnet.SessionInfo{Auto: true, Level: 4, Levels: ladder}, ladder[1], true},
		{"manual quality remembers nothing", dlnet.SessionInfo{Level: 0, Levels: ladder[:1]}, Level{}, false},
		{"a level off the ladder remembers nothing", dlnet.SessionInfo{Auto: true, Level: 5, Levels: ladder}, Level{}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, ok := LevelToRemember(c.info); got != c.want || ok != c.ok {
				t.Errorf("got %v %v, want %v %v", got, ok, c.want, c.ok)
			}
		})
	}
}

func TestNetworkKey(t *testing.T) {
	if got := NetworkKey("127.0.0.1"); got != "lo" {
		t.Errorf("loopback network %q, want lo", got)
	}
}

func TestParsePairingCode(t *testing.T) {
	fp := strings.Repeat("ab", 32)
	cases := []struct {
		name string
		text string
		ok   bool
	}{
		{"valid", `{"ip":"192.168.178.11","port":9443,"pin":"123456","fingerprint":"` + fp + `","addresses":["10.0.0.2"]}`, true},
		{"surrounding whitespace", "\n {\"ip\":\"1.2.3.4\",\"port\":1,\"pin\":\"000000\",\"fingerprint\":\"" + fp + "\"} \n", true},
		{"upper-case fingerprint", `{"ip":"1.2.3.4","port":1,"pin":"000000","fingerprint":"` + strings.ToUpper(fp) + `"}`, true},
		{"no fingerprint", `{"ip":"1.2.3.4","port":9443,"pin":"123456"}`, false},
		{"empty fingerprint", `{"ip":"1.2.3.4","port":9443,"pin":"123456","fingerprint":""}`, false},
		{"short fingerprint", `{"ip":"1.2.3.4","port":9443,"pin":"123456","fingerprint":"ab12"}`, false},
		{"fingerprint not hex", `{"ip":"1.2.3.4","port":9443,"pin":"123456","fingerprint":"` + strings.Repeat("zz", 32) + `"}`, false},
		{"short PIN", `{"ip":"1.2.3.4","port":1,"pin":"12","fingerprint":"` + fp + `"}`, false},
		{"PIN not digits", `{"ip":"1.2.3.4","port":1,"pin":"12345a","fingerprint":"` + fp + `"}`, false},
		{"no address", `{"port":9443,"pin":"123456","fingerprint":"` + fp + `"}`, false},
		{"hostname instead of an address", `{"ip":"desk.example","port":9443,"pin":"123456","fingerprint":"` + fp + `"}`, false},
		{"port out of range", `{"ip":"1.2.3.4","port":70000,"pin":"123456","fingerprint":"` + fp + `"}`, false},
		{"a bare PIN", "123456", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, err := ParsePairingCode(c.text)
			if (err == nil) != c.ok {
				t.Fatalf("err %v, want ok=%v", err, c.ok)
			}
			if c.ok && code.Fingerprint != fp {
				t.Errorf("fingerprint %q, want it in lower case", code.Fingerprint)
			}
		})
	}
}

// fakeHost runs the host's real control and media servers with a session
// handler that answers hello, streams frames and records input.
type fakeHost struct {
	// silent, when set, is the UDP socket the session description points
	// the client at instead of the media server: nothing ever answers.
	silent  *stdnet.UDPConn
	addr    netip.AddrPort
	fp      string
	pairer  *crypto.Pairer
	media   *dlnet.MediaServer
	input   chan []dlnet.InputEvent
	control chan dlnet.Message
	hello   chan dlnet.Hello
	mic     chan dlnet.AudioPacket
	// arrivals records when input and text to type arrive, in order.
	arrivals chan arrival
	peers    *memPeers
	// uploads is the directory POST /files saves in; textOnly makes the
	// sessions announce no clipboard images, like an older host.
	uploads  string
	textOnly atomic.Bool
}

// arrival is input or text to type reaching the fake host, and when.
type arrival struct {
	what string
	at   time.Time
}

// fakeImageLimit is the largest clipboard image the fake host takes.
const fakeImageLimit = 2 << 20

type memPeers struct {
	mu    sync.Mutex
	peers map[string]config.Peer
}

func (m *memPeers) Get(id string) (config.Peer, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.peers[id]
	return p, ok
}

func (m *memPeers) Add(p config.Peer) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.peers[p.ID] = p
	return nil
}

func (m *memPeers) forget(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.peers, id)
	return nil
}

func (h *fakeHost) HandleInput(_ uint32, e []dlnet.InputEvent) {
	var real []dlnet.InputEvent
	for _, ev := range e {
		if ev.Kind != dlnet.InputHeld {
			real = append(real, ev)
		}
	}
	if len(real) > 0 {
		record(h.arrivals, arrival{"input", time.Now()})
		h.input <- real
	}
}
func (h *fakeHost) HandleTelemetry(dlnet.Telemetry)      {}
func (h *fakeHost) HandleRTT(time.Duration)              {}
func (h *fakeHost) HandleMicrophone(p dlnet.AudioPacket) { record(h.mic, p) }

func (h *fakeHost) ServeSession(ctx context.Context, conn *dlnet.ControlConn) {
	msg, err := conn.Receive(ctx)
	if err != nil || msg.Type != dlnet.MsgHello {
		return
	}
	var hello dlnet.Hello
	if err := json.Unmarshal(msg.Payload, &hello); err != nil {
		return
	}
	record(h.hello, hello)
	keys, err := crypto.DeriveSessionKeys(conn.Peer.Key, 42, fakeNonce)
	if err != nil {
		return
	}
	port := h.media.Port()
	var sess *dlnet.MediaSession
	if h.silent != nil {
		port = h.silent.LocalAddr().(*stdnet.UDPAddr).Port
	} else {
		if sess, err = h.media.Open(42, keys, conn.RemoteIP, h); err != nil {
			return
		}
		defer sess.Close()
	}
	info := dlnet.SessionInfo{SessionID: 42, UDPPort: port, HostNonce: fakeNonce, Codec: hello.Codec, Width: hello.Width, Height: hello.Height,
		Screen: hello.Screen, Scale: hello.Scale, KeepAwake: hello.KeepAwake, ClipboardImages: fakeImageLimit}
	if h.textOnly.Load() {
		info.ClipboardImages = 0
	}
	if err := conn.Send(ctx, dlnet.MsgSession, info); err != nil {
		return
	}
	if err := conn.Send(ctx, dlnet.MsgApps, []App{{ID: "bunk-gui", Name: "Bunk Terminal", Exec: "bunk-gui"}}); err != nil {
		return
	}
	if sess != nil {
		go func() {
			frame := bytes.Repeat([]byte("frame"), 1000)
			for ctx.Err() == nil {
				if err := sess.SendFrame(frame, true, time.Now()); err != nil {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
		}()
	}
	for {
		m, err := conn.Receive(ctx)
		if err != nil {
			return
		}
		if m.Type == dlnet.MsgTypeText {
			record(h.arrivals, arrival{"text", time.Now()})
		}
		h.control <- m
		// The host copies an image the client sent, and the client's
		// clipboard gets it back.
		var clip dlnet.Clipboard
		if m.Type == dlnet.MsgClipboard && json.Unmarshal(m.Payload, &clip) == nil && clip.IsImage() {
			if err := conn.Send(ctx, dlnet.MsgClipboard, clip); err != nil {
				return
			}
		}
		// Like the real host, answer a scale change with the session
		// description again, without the nonce.
		var c dlnet.ScaleChange
		if m.Type == dlnet.MsgScale && json.Unmarshal(m.Payload, &c) == nil {
			info.HostNonce, info.Scale = nil, c.Scale
			if err := conn.Send(ctx, dlnet.MsgSession, info); err != nil {
				return
			}
		}
	}
}

// The fake host's /health reports this MAC and these addresses: one another
// machine could use and four that no machine can answer at.
var (
	fakeMAC       = "aa:bb:cc:dd:ee:ff"
	fakeAddresses = []string{"192.0.2.10", "0.0.0.0", "255.255.255.255", "224.0.0.251", "169.254.1.1"}
)

// fakeNonce is the host nonce of every fake session.
var fakeNonce = bytes.Repeat([]byte{7}, 16)

func startFakeHost(t *testing.T) *fakeHost { return startFakeHostWith(t, nil) }

// startFakeHostWith starts a fake host whose sessions point the client at
// silent instead of the media server, when it is not nil.
func startFakeHostWith(t *testing.T, silent *stdnet.UDPConn) *fakeHost {
	t.Helper()
	dir := t.TempDir()
	tlsCfg, fp, err := dlnet.LoadOrCreateCert(filepath.Join(dir, "c"), filepath.Join(dir, "k"))
	if err != nil {
		t.Fatal(err)
	}
	allow := func(netip.Addr) bool { return true }
	media, err := dlnet.ListenMedia("127.0.0.1:0", allow)
	if err != nil {
		t.Fatal(err)
	}
	h := &fakeHost{silent: silent, fp: fp, pairer: crypto.NewPairer(fp, time.Now), media: media, input: make(chan []dlnet.InputEvent, 8), control: make(chan dlnet.Message, 8),
		hello: make(chan dlnet.Hello, 2), mic: make(chan dlnet.AudioPacket, 8), arrivals: make(chan arrival, 8),
		peers: &memPeers{peers: map[string]config.Peer{}}, uploads: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		if err := media.Close(); err != nil {
			t.Log(err)
		}
	})
	go func() {
		if err := media.Serve(ctx); err != nil {
			t.Log(err)
		}
	}()
	srv := &dlnet.ControlServer{
		Addr: "127.0.0.1:0", TLS: tlsCfg, Peers: h.peers, Pairer: h.pairer,
		Sessions: h, Allow: allow, Health: func() dlnet.Health {
			return dlnet.Health{Name: "desklinkd", Hostname: "desk", MAC: fakeMAC, Addresses: fakeAddresses, TimeMs: time.Now().UnixMilli()}
		},
		Forget:  h.peers.forget,
		Uploads: &dlnet.Uploads{Dir: func() (string, error) { return h.uploads, nil }, Limit: 1 << 20},
	}
	bound := make(chan stdnet.Addr, 1)
	go func() {
		if err := srv.Serve(ctx, func(a stdnet.Addr) { bound <- a }); err != nil {
			t.Log(err)
		}
	}()
	select {
	case a := <-bound:
		h.addr = netip.MustParseAddrPort(a.String())
	case <-time.After(2 * time.Second):
		t.Fatal("control server did not start")
	}
	return h
}

type recordedEvents struct {
	info   chan dlnet.SessionInfo
	ready  chan struct{}
	quiet  chan string
	apps   chan []App
	images chan []byte
	closed chan error
}

func newRecordedEvents() *recordedEvents {
	return &recordedEvents{
		info: make(chan dlnet.SessionInfo, 2), ready: make(chan struct{}, 4), quiet: make(chan string, 4),
		apps: make(chan []App, 2), images: make(chan []byte, 2), closed: make(chan error, 1),
	}
}

// record hands v to ch without blocking a network goroutine when the test
// does not read ch.
func record[T any](ch chan T, v T) {
	select {
	case ch <- v:
	default:
	}
}

func (r *recordedEvents) SessionInfo(i dlnet.SessionInfo) { record(r.info, i) }
func (r *recordedEvents) MediaReady()                     { record(r.ready, struct{}{}) }
func (r *recordedEvents) MediaQuiet(m string)             { record(r.quiet, m) }
func (r *recordedEvents) Apps(a []App)                    { record(r.apps, a) }
func (r *recordedEvents) Clipboard(string)                {}
func (r *recordedEvents) ClipboardImage(png []byte)       { record(r.images, png) }
func (r *recordedEvents) Notice(string)                   {}
func (r *recordedEvents) Closed(err error)                { record(r.closed, err) }

func TestPairAndStreamAgainstHostServers(t *testing.T) {
	h := startFakeHost(t)
	ip, port := h.addr.Addr().String(), int(h.addr.Port())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pin, _, err := h.pairer.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t.Run("a wrong fingerprint refuses to pair", func(t *testing.T) {
		if _, err := Pair(ctx, ip, port, pin, "00", "laptop"); !errors.Is(err, ErrFingerprintMismatch) {
			t.Errorf("err %v, want ErrFingerprintMismatch", err)
		}
	})
	res, err := Pair(ctx, ip, port, pin, h.fp, "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if res.Fingerprint != h.fp || len(res.PeerKey) != crypto.KeySize {
		t.Fatalf("pair result %+v", res)
	}
	profile := Profile{ID: "x", IP: ip, Port: port, PeerID: res.PeerID, Fingerprint: res.Fingerprint, PeerKey: res.PeerKey}

	frames := make(chan EncodedFrame, 16)
	ev := newRecordedEvents()
	req := Request{Codec: "av1", Width: 1920, Height: 1200, FPS: 60, QP: 12, Fixed: true, Screen: dlnet.ScreenOwn, Scale: 1.25, KeepAwake: 60, LockAfter: true, Monitor: "DP-5", Mic: true,
		Primary: new(false), DeskOff: true}
	s, err := Connect(ctx, profile, req, func(f EncodedFrame) {
		select {
		case frames <- f:
		default:
		}
	}, ev)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if info := wait(t, ev.info); info.Width != 1920 || info.Codec != "av1" {
		t.Errorf("session info %+v", info)
	}
	t.Run("the hello carries fixed quality, the screen, its scale, keep-awake, lock-after, the monitor to mirror, the microphone and the remembered primary and desk choices", func(t *testing.T) {
		hello := wait(t, h.hello)
		if !hello.Fixed || hello.QP != 12 || hello.Screen != dlnet.ScreenOwn || hello.Scale != 1.25 || hello.KeepAwake != 60 || !hello.LockAfter || hello.Monitor != "DP-5" || !hello.Mic {
			t.Errorf("hello fixed %v qp %d screen %q scale %v keep_awake %d lock_after %v monitor %q mic %v, want fixed 12 own 1.25 60 true DP-5 true",
				hello.Fixed, hello.QP, hello.Screen, hello.Scale, hello.KeepAwake, hello.LockAfter, hello.Monitor, hello.Mic)
		}
		if hello.Primary == nil || *hello.Primary || !hello.DeskOff {
			t.Errorf("hello primary %v desk_off %v, want false and true", hello.Primary, hello.DeskOff)
		}
	})
	// The host's first datagram, not the session description, makes the
	// media path ready.
	wait(t, ev.ready)
	if apps := wait(t, ev.apps); len(apps) != 1 || apps[0].ID != "bunk-gui" {
		t.Errorf("apps %+v", apps)
	}
	if f := wait(t, frames); !f.Keyframe || len(f.Data) != 5000 {
		t.Errorf("frame %d bytes, keyframe %v", len(f.Data), f.Keyframe)
	}
	s.SendInput(dlnet.InputEvent{Kind: dlnet.InputKey, Flags: 1, Code: 30})
	if got := wait(t, h.input); len(got) != 1 || got[0].Code != 30 {
		t.Errorf("host input %+v", got)
	}
	if s.Info().Width != 1920 {
		t.Errorf("Info %+v", s.Info())
	}
	t.Run("control requests reach the host", func(t *testing.T) {
		calls := []struct {
			want string
			call func() error
		}{
			{dlnet.MsgLaunch, func() error { return s.Launch(App{ID: "bunk-gui", Exec: "bunk-gui"}) }},
			{dlnet.MsgClipboard, func() error { return s.PushClipboard("hello") }},
			{dlnet.MsgClipboardRequest, s.RequestClipboard},
		}
		for _, c := range calls {
			if err := c.call(); err != nil {
				t.Fatal(err)
			}
			if m := wait(t, h.control); m.Type != c.want {
				t.Errorf("host got %q, want %q", m.Type, c.want)
			}
		}
	})
	t.Run("screen and keep-awake changes reach the host", func(t *testing.T) {
		calls := []struct {
			name, wantType, wantPayload string
			call                        func() error
		}{
			{"scale", dlnet.MsgScale, `{"scale":1.5}`, func() error { return s.SetScale(1.5) }},
			{"keep awake until a client returns", dlnet.MsgKeepAwake, `{"minutes":-1}`, func() error { return s.SetKeepAwake(dlnet.KeepAwakeUntilReturn) }},
			{"keep awake off", dlnet.MsgKeepAwake, `{"minutes":0}`, func() error { return s.SetKeepAwake(dlnet.KeepAwakeOff) }},
			{"sleep after the session", dlnet.MsgKeepAwake, `{"minutes":-2}`, func() error { return s.SetKeepAwake(dlnet.KeepAwakeSuspend) }},
			{"lock the desk afterwards", dlnet.MsgLockAfter, `{"lock":true}`, func() error { return s.SetLockAfter(true) }},
			{"primary", dlnet.MsgPrimary, `{"primary":true}`, func() error { return s.SetPrimary(true) }},
			{"primary back to the desk", dlnet.MsgPrimary, `{"primary":false}`, func() error { return s.SetPrimary(false) }},
			{"desk off", dlnet.MsgDesk, `{"off":true}`, func() error { return s.SetDeskOff(true) }},
			{"desk on", dlnet.MsgDesk, `{"off":false}`, func() error { return s.SetDeskOff(false) }},
			{"lock for the desk", dlnet.MsgUseDesk, `{}`, s.UseDesk},
			{"unlock from here", dlnet.MsgUnlock, `{}`, s.Unlock},
			{"mirror another monitor", dlnet.MsgMirror, `{"connector":"DP-5"}`, func() error { return s.Mirror("DP-5") }},
			{"another preset, codec and screen", dlnet.MsgStream, `{"codec":"hevc","fps":60,"qp":20,"screen":"mirror","monitor":"DP-5"}`, func() error {
				return s.SetStream(dlnet.StreamChange{Codec: "hevc", FPS: 60, QP: 20, Screen: dlnet.ScreenMirror, Monitor: "DP-5"})
			}},
			{"resize the own screen", dlnet.MsgResize, `{"width":1600,"height":2560}`, func() error { return s.Resize(1600, 2560) }},
			{"text to type", dlnet.MsgTypeText, `{"text":"é😀"}`, func() error { return s.TypeText("é😀") }},
			{"microphone on", dlnet.MsgMic, `{"on":true}`, func() error { return s.SetMic(true) }},
			{"microphone off", dlnet.MsgMic, `{"on":false}`, func() error { return s.SetMic(false) }},
		}
		for _, c := range calls {
			t.Run(c.name, func(t *testing.T) {
				if err := c.call(); err != nil {
					t.Fatal(err)
				}
				if m := wait(t, h.control); m.Type != c.wantType || string(m.Payload) != c.wantPayload {
					t.Errorf("host got %q %s, want %q %s", m.Type, m.Payload, c.wantType, c.wantPayload)
				}
			})
		}
	})
	t.Run("microphone frames reach the host numbered in order", func(t *testing.T) {
		captured := time.UnixMicro(1_700_000_000_000_000)
		for _, f := range []string{"one", "two"} {
			s.SendMicrophone([]byte(f), captured)
		}
		first, second := wait(t, h.mic), wait(t, h.mic)
		if string(first.Data) != "one" || string(second.Data) != "two" || second.Counter != first.Counter+1 {
			t.Errorf("host got %+v then %+v, want both frames with consecutive counters", first, second)
		}
		if first.CaptureMicros != uint64(captured.UnixMicro()) {
			t.Errorf("capture time %d, want %d", first.CaptureMicros, captured.UnixMicro())
		}
	})
	t.Run("the session description the host resends after a change is reported", func(t *testing.T) {
		if info := wait(t, ev.info); info.Scale != 1.5 || info.Screen != dlnet.ScreenOwn {
			t.Errorf("resent session info %+v, want the own screen at 1.5", info)
		}
		if got := s.Info().Scale; got != 1.5 {
			t.Errorf("Info().Scale = %v, want 1.5", got)
		}
	})
	t.Run("long text reaches the host in order, in messages it accepts", func(t *testing.T) {
		if err := s.TypeText(strings.Repeat("ä", dlnet.MaxTypeChars) + "end"); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{strings.Repeat("ä", dlnet.MaxTypeChars), "end"} {
			m := wait(t, h.control)
			var text dlnet.TypeText
			if m.Type != dlnet.MsgTypeText || json.Unmarshal(m.Payload, &text) != nil || text.Text != want {
				t.Fatalf("host got %q %.40s, want %q with %d characters", m.Type, m.Payload, dlnet.MsgTypeText, len([]rune(want)))
			}
		}
	})
	t.Run("an oversized clipboard is refused before sending", func(t *testing.T) {
		if err := s.PushClipboard(string(make([]byte, MaxClipboardBytes+1))); !errors.Is(err, ErrClipboardTooLarge) {
			t.Errorf("err %v", err)
		}
	})
	t.Run("stats count received frames", func(t *testing.T) {
		time.Sleep(1200 * time.Millisecond)
		if st := s.Stats(); st.FPS == 0 || st.Mbps == 0 {
			t.Errorf("stats %+v", st)
		}
	})
	s.Close()
	if err := wait(t, ev.closed); err != nil {
		t.Errorf("close error %v", err)
	}
}

func wait[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
	}
	var zero T
	return zero
}

// fecFrame is a frame of n fragments with distinct, uneven data, and its
// parity packets as the host computes them.
func fecFrame(id uint16, n int, key bool) ([]dlnet.VideoFragment, []dlnet.ParityPacket) {
	frags := make([]dlnet.VideoFragment, n)
	for i := range frags {
		data := strings.Repeat(string(rune('a'+i%26)), 10+i*7)
		frags[i] = dlnet.VideoFragment{FrameID: id, Index: uint16(i), Count: uint16(n), Keyframe: key, CaptureMicros: 4242, Data: []byte(data)}
	}
	return frags, dlnet.ParityFor(frags)
}

func joined(frags []dlnet.VideoFragment) string {
	var b strings.Builder
	for _, f := range frags {
		b.Write(f.Data)
	}
	return b.String()
}

// The same cases as the parity tests in FrameAssemblerTest.kt.
func TestFrameAssemblerParity(t *testing.T) {
	t.Run("a lost fragment is rebuilt from its group", func(t *testing.T) {
		a := NewFrameAssembler()
		frags, parity := fecFrame(1, 10, true) // two groups: even and odd indices
		var got []EncodedFrame
		for i, f := range frags {
			if i != 3 {
				got = append(got, a.Add(f)...)
			}
		}
		for _, q := range parity {
			got = append(got, a.AddParity(q)...)
		}
		if len(got) != 1 || string(got[0].Data) != joined(frags) || !got[0].Keyframe || got[0].CaptureMicros != 4242 {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("a burst as long as the stride is rebuilt", func(t *testing.T) {
		a := NewFrameAssembler()
		frags, parity := fecFrame(1, 10, true) // stride 2: fragments 4 and 5 are in different groups
		var got []EncodedFrame
		for _, q := range parity {
			got = append(got, a.AddParity(q)...)
		}
		for i, f := range frags {
			if i != 4 && i != 5 {
				got = append(got, a.Add(f)...)
			}
		}
		if len(got) != 1 || string(got[0].Data) != joined(frags) {
			t.Fatalf("got %d frames", len(got))
		}
	})
	t.Run("a single-fragment frame comes back from parity alone", func(t *testing.T) {
		a := NewFrameAssembler()
		_, parity := fecFrame(1, 1, true)
		got := a.AddParity(parity[0])
		if len(got) != 1 || !got[0].Keyframe || got[0].CaptureMicros != 4242 || string(got[0].Data) != "aaaaaaaaaa" {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("a repeated parity record is kept once", func(t *testing.T) {
		a := NewFrameAssembler()
		frags, parity := fecFrame(1, 10, true) // stride 2
		var got []EncodedFrame
		for range 3 {
			got = append(got, a.AddParity(parity[0])...)
		}
		p := a.partial[1]
		if p == nil {
			t.Fatal("no partial frame")
		}
		held := 0
		for _, r := range p.parity {
			if r != nil {
				held++
			}
		}
		if held != 1 {
			t.Fatalf("partial frame %+v, want one parity record", p)
		}
		for i, f := range frags {
			if i != 4 {
				got = append(got, a.Add(f)...)
			}
		}
		if len(got) != 1 || string(got[0].Data) != joined(frags) {
			t.Fatalf("got %d frames", len(got))
		}
	})
	t.Run("two losses in one group stay lost", func(t *testing.T) {
		a := NewFrameAssembler()
		frags, parity := fecFrame(1, 10, true)
		var got []EncodedFrame
		for i, f := range frags {
			if i != 2 && i != 4 { // both even: the same group
				got = append(got, a.Add(f)...)
			}
		}
		for _, q := range parity {
			got = append(got, a.AddParity(q)...)
		}
		if len(got) != 0 {
			t.Fatalf("got %d frames from an unrecoverable loss", len(got))
		}
	})
	t.Run("parity records with another stride are ignored", func(t *testing.T) {
		a := NewFrameAssembler()
		frags, parity := fecFrame(1, 10, true) // stride 2
		var got []EncodedFrame
		for i, f := range frags {
			if i != 3 {
				got = append(got, a.Add(f)...)
			}
		}
		tooMany, other := parity[1], parity[1]
		tooMany.Stride = 11 // more groups than fragments
		other.Stride = 3
		// If kept, either would take group 1's place and block its real record.
		for _, q := range []dlnet.ParityPacket{tooMany, parity[0], other, parity[1]} {
			got = append(got, a.AddParity(q)...)
		}
		if len(got) != 1 || string(got[0].Data) != joined(frags) {
			t.Fatalf("got %d frames", len(got))
		}
	})
}

// BenchmarkAssemblerKeyframe assembles a 256 KiB keyframe in the order the
// host sends it, fragments then parity, with every fragment and with one lost
// from the group whose parity arrives last.
func BenchmarkAssemblerKeyframe(b *testing.B) {
	frame := make([]byte, 256<<10)
	for i := range frame {
		frame[i] = byte(i * 7)
	}
	frags, err := dlnet.FragmentFrame(0, frame, true, 4242)
	if err != nil {
		b.Fatal(err)
	}
	parity := dlnet.ParityFor(frags)
	for _, c := range []struct {
		name string
		lost int
	}{{"all data", -1}, {"one lost", len(parity) - 1}} {
		b.Run(c.name, func(b *testing.B) {
			a := NewFrameAssembler()
			b.ReportAllocs()
			b.SetBytes(int64(len(frame)))
			var id uint16
			for b.Loop() {
				ready := 0
				for _, f := range frags {
					if int(f.Index) != c.lost {
						f.FrameID = id
						ready += len(a.Add(f))
					}
				}
				for _, q := range parity {
					q.FrameID = id
					ready += len(a.AddParity(q))
				}
				if ready != 1 {
					b.Fatalf("frame %d: %d frames ready, want 1", id, ready)
				}
				id++
			}
		})
	}
}

func TestForgetRemovesThePairingOnTheHost(t *testing.T) {
	h := startFakeHost(t)
	ip, port := h.addr.Addr().String(), int(h.addr.Port())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pin, _, err := h.pairer.Begin()
	if err != nil {
		t.Fatal(err)
	}
	res, err := Pair(ctx, ip, port, pin, h.fp, "laptop")
	if err != nil {
		t.Fatal(err)
	}
	p := Profile{IP: ip, Port: port, PeerID: res.PeerID, PeerKey: res.PeerKey, Fingerprint: res.Fingerprint}
	if err := Forget(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.peers.Get(res.PeerID); ok {
		t.Error("the host still has the pairing")
	}
	// The host answers 401 to a device it no longer knows, but also to a
	// wrong token, so a 401 cannot confirm the removal.
	if err := Forget(ctx, p); !errors.Is(err, ErrForgetUnconfirmed) {
		t.Errorf("forgetting twice: err %v, want ErrForgetUnconfirmed", err)
	}
	if _, err := Connect(ctx, p, Request{Codec: "av1"}, func(EncodedFrame) {}, newRecordedEvents()); err == nil {
		t.Error("connected after being forgotten")
	}
}
