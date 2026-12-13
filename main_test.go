package main

import (
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCheckPrefix(t *testing.T) {
	good := []string{"!", ".", "~", "!!", "->", "@", "$", "¡", "€", "»", "§", "★", "?!"}
	bad := []string{
		"",                 // empty
		"a", "Z", "1", "_", // ASCII alphanumerics
		"!a", "a!", // mixed
		"É", "é", "λ", "ж", "中", // letters of other scripts
		"١", "٣", // Arabic-Indic digits
		"Ⓐ", "Ⅻ", // symbols that lowercase to something else
		" !", "! ", "! !", "\t", "!\u00a0", "\u3000", // whitespace
		"\xff", // not UTF-8
	}
	for _, p := range good {
		if err := checkPrefix(p); err != nil {
			t.Errorf("%q rejected: %v", p, err)
		}
		// the bot lowercases messages and squeezes their whitespace
		// before it matches them (normalize in nyb/utils.go)
		msg := strings.ToLower(strings.Join(strings.Fields(" "+p+"NEXT "), " "))
		if !strings.HasPrefix(msg, p+"next") {
			t.Errorf("%q accepted but %q doesn't match it", p, msg)
		}
	}
	for _, p := range bad {
		if err := checkPrefix(p); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
}

func TestCheckUsesSubchecks(t *testing.T) {
	valid := config{{
		Nick:      "nybot",
		Channels:  []string{"#test"},
		Server:    "irc.example.org:6697",
		Email:     "bot@example.org",
		Prefix:    "!",
		Nominatim: "https://nominatim.example.org",
	}}
	if err := check(valid); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	conf := append(config(nil), valid...)
	conf[0].Prefix = "É"
	if err := check(conf); err == nil {
		t.Error("config with prefix É accepted")
	}
	conf = append(config(nil), valid...)
	conf[0].Nominatim = "nominatim.example.org"
	if err := check(conf); err == nil {
		t.Error("config with a nominatim server without http(s):// accepted")
	}
}

func TestCheckNominatim(t *testing.T) {
	paths := make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")

	good := []string{
		SET_NOMINATIM_SERVER,
		srv.URL,
		srv.URL + "/",
		srv.URL + "/nominatim", // self-hosted under a path
		"HTTP://" + host,
	}
	bad := []string{
		"",
		"nominatim.openstreetmap.org", // no scheme
		host,                          // host:port, no scheme
		"ftp://" + host,
		"https://",
		"https://:8080",
		"https:///search",
		srv.URL + "/?key=x",
		srv.URL + "/?",
		srv.URL + "/#x",
		"https://bad host",
	}
	for _, server := range good {
		if err := checkNominatim(server); err != nil {
			t.Errorf("%q rejected: %v", server, err)
		}
	}
	for _, server := range bad {
		if err := checkNominatim(server); err == nil {
			t.Errorf("%q accepted", server)
		}
	}
	// the accepted local servers get requests the way the bot sends them
	for _, server := range good[1:] {
		resp, err := http.Get(server + "/search?q=riga")
		if err != nil {
			t.Errorf("%q accepted, but a request to it fails: %v", server, err)
			continue
		}
		resp.Body.Close()
		if path := <-paths; !strings.HasSuffix(path, "/search") {
			t.Errorf("%q accepted, but the server got a request for %q", server, path)
		}
	}
}

// A server that accepts the connection but never answers the TLS
// handshake must not keep the bot waiting forever
func TestTLSDialTimeout(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			defer c.Close() // hold it open, say nothing
		}
	}()
	for _, bind := range []string{"", "127.0.0.1"} {
		_, tlsDial, err := dialers(bind, true, 300*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		done := make(chan error, 1)
		go func() {
			c, err := tlsDial("tcp", l.Addr().String(), nil)
			if err == nil {
				c.Close()
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("bind %q: handshake with a silent server succeeded", bind)
			}
			t.Logf("bind %q: gave up after %s: %v", bind, time.Since(start).Round(time.Millisecond), err)
		case <-time.After(5 * time.Second):
			t.Fatalf("bind %q: still waiting for the handshake after 5s", bind)
		}
	}
}

func TestDialers(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // the rejected handshake
	srv.StartTLS()                                   // self-signed
	defer srv.Close()
	addr := srv.Listener.Addr().String()

	_, tlsDial, err := dialers("", true, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := tlsDial("tcp", addr, nil); err != nil {
		t.Errorf("nocheck: %v", err)
	} else {
		c.Close()
	}

	_, tlsDial, err = dialers("", false, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := tlsDial("tcp", addr, nil); err == nil {
		c.Close()
		t.Error("self-signed certificate accepted without nocheck")
	}

	dial, _, err := dialers("127.0.0.1", false, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c, err := dial("tcp", addr)
	if err != nil {
		t.Fatalf("plain dial with bind: %v", err)
	}
	if ip := c.LocalAddr().(*net.TCPAddr).IP; !ip.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Errorf("connected from %s, want 127.0.0.1", ip)
	}
	c.Close()
}

// The helper tools under utils are modules of their own. Built through
// go.work they get the bot's dependencies, so their go.mod and go.sum go
// stale unnoticed when the bot's change: check they still load alone
func TestHelperModulesLoadAlone(t *testing.T) {
	if testing.Short() {
		t.Skip("loads every helper module with the go command")
	}
	gocmd, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command")
	}
	mods, err := filepath.Glob("utils/*/go.mod")
	if err != nil || len(mods) == 0 {
		t.Fatalf("no helper modules found: %v", err)
	}
	for _, mod := range mods {
		dir := filepath.Dir(mod)
		cmd := exec.Command(gocmd, "list", "-deps", "-test", "./...")
		cmd.Dir = dir
		// read-only, so a stale go.mod fails instead of being rewritten
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=readonly")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s doesn't load without go.work, run go mod tidy there:\n%s", dir, out)
		}
	}
}
