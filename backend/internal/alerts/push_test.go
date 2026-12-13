package alerts

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lars/talos-controller/internal/cluster"
)

// browser is the receiving side of a push subscription.
type browser struct {
	priv *ecdh.PrivateKey
	auth []byte
}

func newBrowser(t *testing.T) browser {
	t.Helper()

	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	auth := make([]byte, 16)
	_, _ = rand.Read(auth)

	return browser{priv: priv, auth: auth}
}

func (b browser) subscription(endpoint string) PushSubscription {
	var s PushSubscription

	s.Endpoint = endpoint
	s.Keys.P256dh = base64.RawURLEncoding.EncodeToString(b.priv.PublicKey().Bytes())
	s.Keys.Auth = base64.RawURLEncoding.EncodeToString(b.auth)
	s.Name = "Test phone"

	return s
}

// decrypt undoes RFC 8291 (aes128gcm), as the browser would.
func (b browser) decrypt(t *testing.T, body []byte) []byte {
	t.Helper()

	salt, rs, idLen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	serverPub, ct := body[21:21+idLen], body[21+idLen:]

	if rs < 18 || len(ct) > int(rs) {
		t.Fatalf("unexpected record size %d for %d bytes", rs, len(ct))
	}

	pub, err := ecdh.P256().NewPublicKey(serverPub)
	if err != nil {
		t.Fatal(err)
	}

	shared, err := b.priv.ECDH(pub)
	if err != nil {
		t.Fatal(err)
	}

	info := append(append([]byte("WebPush: info\x00"), b.priv.PublicKey().Bytes()...), serverPub...)

	ikm, err := hkdf.Key(sha256.New, shared, b.auth, string(info), 32)
	if err != nil {
		t.Fatal(err)
	}

	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)

	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)

	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}

	// The last record ends with the 0x02 delimiter followed by zero padding.
	i := bytes.LastIndexByte(plain, 2)
	if i < 0 {
		t.Fatal("no padding delimiter")
	}

	return plain[:i]
}

type pushServer struct {
	*httptest.Server

	mu     sync.Mutex
	status int
	reqs   []*http.Request
	bodies [][]byte
}

func newPushServer(t *testing.T) *pushServer {
	t.Helper()

	ps := &pushServer{status: http.StatusCreated}
	ps.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)

		ps.mu.Lock()
		ps.reqs = append(ps.reqs, r)
		ps.bodies = append(ps.bodies, b)
		code := ps.status
		ps.mu.Unlock()

		w.WriteHeader(code)
	}))
	t.Cleanup(ps.Close)

	return ps
}

func TestPushKeysAndDevicesPersist(t *testing.T) {
	dir := t.TempDir()
	m := New(dir, nil, nil)

	info := m.PushInfo()
	if pub, err := decodeKey(info.PublicKey); err != nil || len(pub) != 65 {
		t.Fatalf("public key %q: %v", info.PublicKey, err)
	}

	sub := newBrowser(t).subscription("https://push.example/abc")

	d, err := m.Subscribe(sub)
	if err != nil {
		t.Fatal(err)
	}

	// Subscribing again from the same browser updates the device.
	sub.Name = "Renamed"
	if d2, err := m.Subscribe(sub); err != nil || d2.ID != d.ID {
		t.Fatalf("resubscribe: %+v %v", d2, err)
	}

	st, err := os.Stat(m.pushPath)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("push file: %v %v", st, err)
	}

	m2 := New(dir, nil, nil)
	if got := m2.PushInfo(); got.PublicKey != info.PublicKey || len(got.Devices) != 1 || got.Devices[0].Name != "Renamed" {
		t.Fatalf("after restart: %+v", got)
	}

	if !m2.RemoveDevice(d.ID) || len(m2.PushInfo().Devices) != 0 {
		t.Fatal("remove failed")
	}
}

func TestPushSubscribeValidation(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	good := newBrowser(t).subscription("https://push.example/abc")

	for name, mod := range map[string]func(*PushSubscription){
		"http endpoint": func(s *PushSubscription) { s.Endpoint = "http://push.example/abc" },
		"short key":     func(s *PushSubscription) { s.Keys.P256dh = "AAAA" },
		"no auth":       func(s *PushSubscription) { s.Keys.Auth = "" },
	} {
		s := good
		mod(&s)

		if _, err := m.Subscribe(s); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSendPushEncryptsForTheDevice(t *testing.T) {
	ps := newPushServer(t)
	b := newBrowser(t)
	m := New(t.TempDir(), nil, nil)
	sub := b.subscription(ps.URL + "/send/abc")

	dev := PushDevice{ID: "d1", Name: "phone", Endpoint: sub.Endpoint, P256dh: sub.Keys.P256dh, Auth: sub.Keys.Auth}
	msg := Message{Title: "[home] Node w1 is unreachable", Body: "10.0.0.1: timeout", Severity: SeverityFail, Key: "node-down:w1"}

	if err := sendPush(t.Context(), m.push, pushSubscriber("https://talos.example.com"), dev, msg); err != nil {
		t.Fatal(err)
	}

	r := ps.reqs[0]
	if r.URL.Path != "/send/abc" || r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("Urgency") != "high" || r.Header.Get("TTL") != "3600" {
		t.Fatalf("request %s %v", r.URL, r.Header)
	}

	if !strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") || !strings.Contains(r.Header.Get("Authorization"), "k="+m.push.PublicKey) {
		t.Fatalf("authorization %q", r.Header.Get("Authorization"))
	}

	var p pushPayload
	if err := json.Unmarshal(b.decrypt(t, ps.bodies[0]), &p); err != nil {
		t.Fatal(err)
	}

	if p.Title != msg.Title || p.Body != msg.Body || p.Tag != "node-down:w1" || p.URL != "/alerts/" {
		t.Fatalf("payload %+v", p)
	}
}

func TestManagerPushDeliveryAndGoneDevice(t *testing.T) {
	ps := newPushServer(t)
	b := newBrowser(t)

	ov := healthyOverview()
	ov.Nodes[1] = node("w1", false, false)
	m := New(t.TempDir(), func(context.Context) (*cluster.Overview, error) { return ov, nil }, nil)

	// Subscribe only accepts https endpoints, so add the device directly.
	sub := b.subscription(ps.URL + "/send/abc")
	m.push.Devices = []PushDevice{{ID: "d1", Name: "phone", Endpoint: sub.Endpoint, P256dh: sub.Keys.P256dh, Auth: sub.Keys.Auth}}

	if got := m.Status().Channels; strings.Join(got, ",") != "push" {
		t.Fatalf("channels %v", got)
	}

	t0 := time.Now()
	m.Tick(t.Context(), t0)
	m.Tick(t.Context(), t0.Add(2*time.Minute))

	if len(ps.bodies) != 1 {
		t.Fatalf("%d push requests", len(ps.bodies))
	}

	// The push service forgets the device: it is removed, not retried.
	ps.mu.Lock()
	ps.status = http.StatusGone
	ps.mu.Unlock()

	ov = healthyOverview()
	m.Tick(t.Context(), t0.Add(3*time.Minute))

	if st := m.Status(); len(m.PushInfo().Devices) != 0 || st.Undelivered != 0 || st.NotifyError != "" {
		t.Fatalf("devices %v, status %+v", m.PushInfo().Devices, st)
	}
}

func TestPushTestLabelsDevices(t *testing.T) {
	m := New(t.TempDir(), nil, nil)
	s := &sent{}
	m.send = s.send

	if _, err := m.Subscribe(newBrowser(t).subscription("https://push.example/abc")); err != nil {
		t.Fatal(err)
	}

	res := m.Test(t.Context())
	if _, ok := res["push to Test phone"]; !ok || len(res) != 1 {
		t.Fatalf("result %v", res)
	}
}
