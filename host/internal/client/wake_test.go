package client

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"desklink/internal/crypto"
)

func TestMagicPacket(t *testing.T) {
	pkt, err := MagicPacket("aa:bb:cc:dd:ee:ff")
	if err != nil {
		t.Fatal(err)
	}
	if len(pkt) != 102 || !bytes.Equal(pkt[:6], bytes.Repeat([]byte{0xFF}, 6)) {
		t.Fatalf("header or length wrong: %d bytes", len(pkt))
	}
	mac := []byte{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
	if !bytes.Equal(pkt[6:], bytes.Repeat(mac, 16)) {
		t.Error("the MAC is not repeated sixteen times")
	}
	for _, bad := range []string{"", "aa:bb", "not a mac", "aa:bb:cc:dd:ee:ff:00:11"} {
		if _, err := MagicPacket(bad); err == nil {
			t.Errorf("MagicPacket(%q) accepted a bad MAC", bad)
		}
	}
}

func TestWakeTargets(t *testing.T) {
	got := wakeTargets("192.168.178.11")
	want := []string{"255.255.255.255", "192.168.178.255", "192.168.178.11"}
	if !slices.Equal(got, want) {
		t.Errorf("wakeTargets = %v, want %v", got, want)
	}
}

func TestWakeAndWaitWithoutMACLeavesTheErrorToConnect(t *testing.T) {
	// Nothing listens on port 1 of loopback, so the host is down; with no MAC
	// there is nothing to send and the caller's connect reports the failure.
	p := Profile{Name: "down", IP: "127.0.0.1", Port: 1, Fingerprint: strings.Repeat("ab", 32)}
	if _, err := WakeAndWait(context.Background(), p, func(string) { t.Error("reported waking without a MAC") }); err != nil {
		t.Fatalf("WakeAndWait = %v, want nil", err)
	}
}

func TestCandidatesAndWithAddresses(t *testing.T) {
	p := Profile{IP: "192.168.178.32", Addresses: []string{"192.168.1.139", "192.168.178.32", ""}}
	if got := p.Candidates(); !slices.Equal(got, []string{"192.168.178.32", "192.168.1.139"}) {
		t.Errorf("Candidates = %v", got)
	}
	q := p.WithAddresses("192.168.1.139", []string{"192.168.1.7", "192.168.1.139"})
	if q.IP != "192.168.1.139" || !slices.Equal(q.Addresses, []string{"192.168.1.7", "192.168.178.32"}) {
		t.Errorf("WithAddresses = %s %v, want the reached address, then the reported one, then the old one", q.IP, q.Addresses)
	}
}

// tlsHealth serves body as /health over TLS and returns its address and
// certificate fingerprint.
func tlsHealth(t *testing.T, body string) (string, int, string) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write([]byte(body)); err != nil {
			t.Logf("write health answer: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	host, portText, _ := strings.Cut(strings.TrimPrefix(srv.URL, "https://"), ":")
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	return host, port, crypto.Fingerprint(srv.Certificate().Raw)
}

func TestReachUsesAnyAnsweringAddress(t *testing.T) {
	host, port, fp := tlsHealth(t, `{"name":"desklinkd","hostname":"h","addresses":["10.9.9.9","0.0.0.0","224.0.0.251"]}`)
	// The first address is a closed loopback port; the server answers on host.
	p := Profile{IP: "127.0.0.2", Addresses: []string{host}, Port: port, Fingerprint: fp}
	reached, h, err := Reach(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if reached.IP != host || h.Hostname != "h" || !slices.Equal(reached.Addresses, []string{"10.9.9.9", "127.0.0.2"}) {
		t.Errorf("Reach = %s %v %+v, want the answering address, the usable reported one and the old one", reached.IP, reached.Addresses, h)
	}
}

func TestReachTrustsOnlyThePinnedCertificate(t *testing.T) {
	host, port, _ := tlsHealth(t, `{"name":"desklinkd","addresses":["10.9.9.9"]}`)
	cases := []struct {
		name        string
		fingerprint string
		want        error
	}{
		{"an unpaired host is not asked at all", "", ErrNoFingerprint},
		{"another certificate is refused", strings.Repeat("ab", 32), ErrFingerprintMismatch},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := Profile{IP: host, Port: port, Fingerprint: c.fingerprint}
			reached, _, err := Reach(context.Background(), p)
			if !errors.Is(err, c.want) {
				t.Errorf("err %v, want %v", err, c.want)
			}
			if len(reached.Addresses) != 0 {
				t.Errorf("learned %v from an untrusted answer", reached.Addresses)
			}
		})
	}
}

func TestAbsorbMergesTheSameMachine(t *testing.T) {
	st, err := OpenStore(t.TempDir() + "/hosts.json")
	if err != nil {
		t.Fatal(err)
	}
	home, err := st.Add("Laptop", "192.168.178.32", 9443)
	if err != nil {
		t.Fatal(err)
	}
	home.Fingerprint, home.PeerID, home.PeerKey, home.MAC = "fp", "a", []byte{1}, "aa:bb:cc:dd:ee:ff"
	home.Levels = map[string]Level{"wifi": {Width: 1920, Height: 1200, FPS: 60}}
	if err := st.Update(home); err != nil {
		t.Fatal(err)
	}
	other, err := st.Add("Desktop", "192.168.178.11", 9443)
	if err != nil {
		t.Fatal(err)
	}
	other.Fingerprint = "other"
	if err := st.Update(other); err != nil {
		t.Fatal(err)
	}
	office, err := st.Add("192.168.1.139", "192.168.1.139", 9443)
	if err != nil {
		t.Fatal(err)
	}
	office.Fingerprint, office.PeerID, office.PeerKey = "FP", "b", []byte{2}
	got, err := st.Absorb(office)
	if err != nil {
		t.Fatal(err)
	}
	// The older entry survives with its name, levels and MAC, and takes the
	// new pairing and the address that just answered.
	if got.ID != home.ID || got.Name != "Laptop" || got.MAC != home.MAC || got.Levels["wifi"].FPS != 60 {
		t.Errorf("Absorb = %+v, want the home entry kept", got)
	}
	if got.PeerID != "b" || got.IP != "192.168.1.139" || !slices.Contains(got.Addresses, "192.168.178.32") {
		t.Errorf("Absorb = %+v, want the office pairing and both addresses", got)
	}
	var ids []string
	for _, h := range st.Hosts() {
		if h.Name != "Desktop" || h.ID == other.ID { // not the seeded default host
			ids = append(ids, h.ID)
		}
	}
	if !slices.Equal(ids, []string{home.ID, other.ID}) {
		t.Errorf("hosts after Absorb %v, want the laptop once and the desktop", ids)
	}
	if found, ok := st.FindByFingerprint("fp"); !ok || found.ID != home.ID {
		t.Errorf("FindByFingerprint = %+v %v", found, ok)
	}
}

func TestAbsorbAddsAHostPairedForTheFirstTime(t *testing.T) {
	st, err := OpenStore(t.TempDir() + "/hosts.json")
	if err != nil {
		t.Fatal(err)
	}
	p := Profile{ID: "new", Name: "desk", IP: "192.168.178.11", Port: 9443, PeerID: "a", PeerKey: []byte{1}, Fingerprint: "fp"}
	got, err := st.Absorb(p)
	if err != nil {
		t.Fatal(err)
	}
	if saved, ok := st.Host("new"); !ok || got.ID != "new" || !saved.Paired() {
		t.Errorf("Absorb = %+v, saved %+v %v", got, saved, ok)
	}
	if _, err := st.Absorb(Profile{ID: "unpinned", IP: "192.168.178.12", Port: 9443}); !errors.Is(err, ErrNoFingerprint) {
		t.Errorf("Absorb without a fingerprint: err %v", err)
	}
	if _, ok := st.Host("unpinned"); ok {
		t.Error("saved a host without a certificate")
	}
}

func TestLearnKeepsChangesMadeMeanwhile(t *testing.T) {
	st, err := OpenStore(t.TempDir() + "/hosts.json")
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.Add("Laptop", "192.168.178.32", 9443)
	if err != nil {
		t.Fatal(err)
	}
	p.PeerID, p.PeerKey, p.Fingerprint = "a", []byte{1}, "fp"
	if err := st.Update(p); err != nil {
		t.Fatal(err)
	}
	// A level is saved while a health check of the old copy p is running.
	if err := st.SetLevel(p.ID, "wifi", Level{Width: 1280, Height: 800, FPS: 60}); err != nil {
		t.Fatal(err)
	}
	got, err := st.Learn(p.WithAddresses("192.168.1.139", []string{"10.0.0.2"}))
	if err != nil {
		t.Fatal(err)
	}
	if got.IP != "192.168.1.139" || !slices.Equal(got.Addresses, []string{"10.0.0.2", "192.168.178.32"}) {
		t.Errorf("Learn = %s %v", got.IP, got.Addresses)
	}
	if saved, _ := st.Host(p.ID); saved.Levels["wifi"].Width != 1280 {
		t.Errorf("Learn dropped the level saved meanwhile: %+v", saved.Levels)
	}
}

func TestLearnNeedsTheSavedPairing(t *testing.T) {
	st, err := OpenStore(t.TempDir() + "/hosts.json")
	if err != nil {
		t.Fatal(err)
	}
	unpaired, err := st.Add("Unpaired", "192.168.178.40", 9443)
	if err != nil {
		t.Fatal(err)
	}
	unpaired.Fingerprint = "announced"
	if err := st.Update(unpaired); err != nil {
		t.Fatal(err)
	}
	repaired, err := st.Add("Re-paired", "192.168.178.41", 9443)
	if err != nil {
		t.Fatal(err)
	}
	repaired.PeerID, repaired.PeerKey, repaired.Fingerprint = "b", []byte{2}, "new"
	if err := st.Update(repaired); err != nil {
		t.Fatal(err)
	}
	stale := repaired
	stale.Fingerprint = "old"
	cases := []struct {
		name    string
		reached Profile
	}{
		{"a host that is not paired", unpaired},
		{"an answer from the certificate the host had before", stale},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before, _ := st.Host(c.reached.ID)
			if _, err := st.Learn(c.reached.WithAddresses("10.66.66.66", []string{"10.77.77.77"})); err == nil {
				t.Error("Learn saved addresses without the saved pairing")
			}
			if after, _ := st.Host(c.reached.ID); after.IP != before.IP || !slices.Equal(after.Addresses, before.Addresses) {
				t.Errorf("addresses changed to %s %v", after.IP, after.Addresses)
			}
		})
	}
}

// TestReachPutsOffAnAddressWhereUDPFailed: a LAN address can answer HTTPS
// first while a firewall drops its UDP, and a slower VPN address carries
// both. After a session's UDP failed at the fast one, the next Reach must
// try the other, and fall back to the fast one only when nothing else
// answers.
func TestReachPutsOffAnAddressWhereUDPFailed(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 127.0.0.2 answers later, so a race without memory picks 127.0.0.1.
		if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && strings.HasPrefix(local.String(), "127.0.0.2:") {
			time.Sleep(200 * time.Millisecond)
		}
		if _, err := w.Write([]byte(`{"name":"desklinkd","hostname":"h"}`)); err != nil {
			t.Logf("write health answer: %v", err)
		}
	}))
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.Listener = ln
	srv.StartTLS()
	t.Cleanup(srv.Close)
	port := ln.Addr().(*net.TCPAddr).Port
	p := Profile{IP: "127.0.0.1", Addresses: []string{"127.0.0.2"}, Port: port, Fingerprint: crypto.Fingerprint(srv.Certificate().Raw)}
	t.Cleanup(func() {
		noteMediaWorked("127.0.0.1", port)
		noteMediaWorked("127.0.0.2", port)
	})

	reach := func() string {
		t.Helper()
		reached, _, err := Reach(context.Background(), p)
		if err != nil {
			t.Fatal(err)
		}
		return reached.IP
	}
	if got := reach(); got != "127.0.0.1" {
		t.Fatalf("Reach = %s, want the faster address while UDP worked everywhere", got)
	}
	noteMediaFailure("127.0.0.1", port, time.Now())
	if got := reach(); got != "127.0.0.2" {
		t.Errorf("Reach = %s after UDP failed there, want the other address", got)
	}
	noteMediaFailure("127.0.0.2", port, time.Now())
	if got := reach(); got != "127.0.0.1" {
		t.Errorf("Reach = %s with UDP failed at both, want the faster one rather than no answer", got)
	}
	// UDP working at an address, or mediaFailureMemory passing, forgets it.
	noteMediaWorked("127.0.0.1", port)
	if mediaFailedRecently("127.0.0.1", port, time.Now()) {
		t.Error("a failure is still remembered after UDP worked there")
	}
	if mediaFailedRecently("127.0.0.2", port, time.Now().Add(mediaFailureMemory)) {
		t.Error("a failure is still remembered after mediaFailureMemory")
	}
}
