package main

import (
	"flag"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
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
	conf = append(config(nil), valid...)
	conf[0].OnConnect = []string{"PRIVMSG NickServ :identify hunter2", "/msg NickServ identify hunter2"}
	if err := check(conf); err == nil {
		t.Error("config with an onconnect command in client syntax accepted")
	}
}

// checkConfig returns a config for one bot that check accepts,
// with channels
func checkConfig(channels ...string) config {
	return config{{
		Nick:      "nybot",
		Channels:  channels,
		Server:    "irc.example.org:6697",
		Email:     "bot@example.org",
		Prefix:    "!",
		Nominatim: "https://nominatim.example.org",
	}}
}

// A channel listed twice would get every announcement twice
func TestCheckDuplicateChannels(t *testing.T) {
	good := [][]string{
		{"#party", "#party2"},
		{"#party", "&party"}, // another channel
		{"#party:secret", "#party2:secret"},
	}
	bad := [][]string{
		{"#party", "#party"},
		{"#party", "#Party"},
		{"#party:secret", "#party:secret2"},
		{"#party", "#test", "#PARTY:secret"},
	}
	for _, chans := range good {
		if err := check(checkConfig(chans...)); err != nil {
			t.Errorf("%q rejected: %v", chans, err)
		}
	}
	for _, chans := range bad {
		err := check(checkConfig(chans...))
		if err == nil {
			t.Errorf("%q accepted", chans)
			continue
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: the error shows the channel key: %v", chans, err)
		}
	}
	// bots on other networks can have the same channel
	conf := append(checkConfig("#party"), checkConfig("#party")...)
	conf[1].Server = "irc.example.net:6697"
	if err := check(conf); err != nil {
		t.Errorf("two bots with the same channel rejected: %v", err)
	}
}

// Without a SASL password the bot doesn't use SASL,
// a SASL username alone would be ignored without a word
func TestCheckSASL(t *testing.T) {
	for _, tc := range []struct {
		nick, pass string
		ok         bool
	}{
		{"", "", true},
		{"account", "hunter2", true},
		{"", "hunter2", true}, // kittybot logs in as the bot's nick
		{"account", "", false},
	} {
		conf := checkConfig("#party")
		conf[0].SaslNick = tc.nick
		conf[0].SaslPass = tc.pass
		if err := check(conf); (err == nil) != tc.ok {
			t.Errorf("saslnick %q, saslpass %q: got error %v, want ok %v", tc.nick, tc.pass, err, tc.ok)
		}
	}
}

func TestCheckCommand(t *testing.T) {
	good := []string{
		"PRIVMSG NickServ :identify hunter2",
		"PRIVMSG NickServ :login nybot hunter2",
		"NICKSERV LOGIN nybot hunter2", // what /nickserv sends in most clients
		"ns identify hunter2",
		"MODE nybot +B",
		"AWAY",
	}
	bad := []string{
		"",
		" PRIVMSG NickServ :identify hunter2",
		"/msg NickServ identify hunter2",
		"/nickserv login nybot hunter2",
		"PRIVMSG NickServ :identify hunter2\r\nQUIT",
		"PRIVMSG NickServ :identify hunter2\n",
		"PRIVMSG NickServ :identify hunter2\x00",
		"001 nybot hunter2",
		"PRIV_MSG NickServ :identify hunter2",
	}
	for _, cmd := range good {
		if err := checkCommand(cmd); err != nil {
			t.Errorf("%q rejected: %v", cmd, err)
		}
	}
	for _, cmd := range bad {
		err := checkCommand(cmd)
		if err == nil {
			t.Errorf("%q accepted", cmd)
			continue
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q: the error shows the password: %v", cmd, err)
		}
	}
}

// -onconnect can be given more than once, and so can onconnect in yaml
func TestOnConnectSettings(t *testing.T) {
	want := []string{"PRIVMSG NickServ :login nybot hunter2", "MODE nybot +B"}

	var cmds commands
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.Var(&cmds, "onconnect", "")
	err := fs.Parse([]string{"-onconnect", want[0], "-onconnect", want[1]})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cmds, "\n") != strings.Join(want, "\n") {
		t.Errorf("-onconnect twice gave %q, want %q", cmds, want)
	}

	var c config
	err = yaml.Unmarshal([]byte(`
- nick: nybot
  onconnect: ["PRIVMSG NickServ :login nybot hunter2", "MODE nybot +B"]
`), &c)
	if err != nil {
		t.Fatal(err)
	}
	if len(c) != 1 || strings.Join(c[0].OnConnect, "\n") != strings.Join(want, "\n") {
		t.Errorf("onconnect in yaml gave %+v, want %q", c, want)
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

// go.mod promises the code builds with an older Go than 1.20, and before
// Go 1.20 fmt.Errorf wraps only one %w: with two the error wraps neither,
// so errors.Is finds neither of them. Go 1.20 and later hide that
func TestErrorfWrapsOneErrorBeforeGo120(t *testing.T) {
	gomod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^go 1\.(\d+)`).FindSubmatch(gomod)
	if m == nil {
		t.Fatal("no go version in go.mod")
	}
	if minor, _ := strconv.Atoi(string(m[1])); minor >= 20 {
		t.Skipf("go.mod says go 1.%d, fmt.Errorf wraps every %%w", minor)
	}
	fset := token.NewFileSet()
	err = filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// deps is the Makefile's module cache, archlinux holds
			// makepkg's clone, the go command skips the rest too
			name := d.Name()
			if path != "." && (name == "deps" || name == "archlinux" || name == "testdata" ||
				strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Errorf" {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "fmt" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			format, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			if n := strings.Count(strings.ReplaceAll(format, "%%", ""), "%w"); n > 1 {
				t.Errorf("%s: fmt.Errorf with %d %%w, go.mod says go 1.%s", fset.Position(call.Pos()), n, m[1])
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Windows and Plan 9 have no time zone database Go can read, so place
// lookups there need the embedded one: without it every !time and !hny
// for a place answers "couldn't get timezone for that location".
// Everywhere else the bot uses the system's and doesn't carry a copy
func TestEmbedsTZDataOnlyWhereNeeded(t *testing.T) {
	if testing.Short() {
		t.Skip("lists the bot's dependencies with the go command")
	}
	gocmd, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command")
	}
	for goos, want := range map[string]bool{
		"windows": true,
		"plan9":   true,
		"linux":   false,
		"darwin":  false,
		"freebsd": false,
	} {
		cmd := exec.Command(gocmd, "list", "-deps", "-f", "{{.ImportPath}}", ".")
		cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH=amd64")
		out, err := cmd.Output()
		if err != nil {
			var stderr []byte
			if ee, ok := err.(*exec.ExitError); ok {
				stderr = ee.Stderr
			}
			t.Fatalf("%s: go list: %v\n%s", goos, err, stderr)
		}
		embeds := false
		for _, pkg := range strings.Fields(string(out)) {
			if pkg == "time/tzdata" {
				embeds = true
			}
		}
		switch {
		case want && !embeds:
			t.Errorf("the %s build doesn't embed time/tzdata, place lookups fail there", goos)
		case !want && embeds:
			t.Errorf("the %s build embeds time/tzdata, it should use the system's", goos)
		}
	}
}

// pkgbuildArray returns the entries of a PKGBUILD array, like depends
func pkgbuildArray(pkgbuild, name string) []string {
	m := regexp.MustCompile(`(?m)^` + name + `=\(([^)]*)\)`).FindStringSubmatch(pkgbuild)
	if m == nil {
		return nil
	}
	var entries []string
	for _, f := range strings.Fields(m[1]) {
		entries = append(entries, strings.Trim(f, `'"`))
	}
	return entries
}

// The Arch package depends on exactly what the bot needs: the packages
// of the libraries it links, the commands its build runs, and no files
// that are gone (the gtk3 GUI was removed in 2020, its deps stayed)
func TestArchPackage(t *testing.T) {
	data, err := os.ReadFile("archlinux/PKGBUILD")
	if err != nil {
		t.Fatal(err)
	}
	pkgbuild := string(data)

	t.Run("depends", func(t *testing.T) {
		if testing.Short() {
			t.Skip("builds the bot")
		}
		if runtime.GOOS != "linux" {
			t.Skip("reads the libraries with ldd")
		}
		ldd, err := exec.LookPath("ldd")
		if err != nil {
			t.Skip("no ldd")
		}
		gocmd, err := exec.LookPath("go")
		if err != nil {
			t.Skip("no go command")
		}
		cc, err := exec.Command(gocmd, "env", "CC").Output()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := exec.LookPath(strings.TrimSpace(string(cc))); err != nil {
			t.Skip("no C compiler, makepkg's builds have one")
		}
		// makepkg leaves CGO_ENABLED to go's default, on with a C compiler
		bin := filepath.Join(t.TempDir(), "newyearsbot")
		build := exec.Command(gocmd, "build", "-o", bin, ".")
		build.Env = append(os.Environ(), "CGO_ENABLED=1")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build: %v\n%s", err, out)
		}
		out, _ := exec.Command(ldd, bin).CombinedOutput() // fails for a static binary
		need := make(map[string]bool)
		for _, line := range strings.Split(string(out), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 || strings.Contains(line, "not a dynamic executable") ||
				strings.Contains(line, "statically linked") {
				continue
			}
			lib := filepath.Base(fields[0])
			switch {
			case strings.HasPrefix(lib, "linux-vdso.so"):
				// the kernel's
			case strings.HasPrefix(lib, "ld-linux"), strings.HasPrefix(lib, "libc.so"),
				strings.HasPrefix(lib, "libresolv.so"), strings.HasPrefix(lib, "libpthread.so"),
				strings.HasPrefix(lib, "libdl.so"), strings.HasPrefix(lib, "libm.so"),
				strings.HasPrefix(lib, "librt.so"):
				need["glibc"] = true
			default:
				t.Errorf("the bot links %s, add its package to depends and to this test", lib)
			}
		}
		var want []string
		for pkg := range need {
			want = append(want, pkg)
		}
		sort.Strings(want)
		got := pkgbuildArray(pkgbuild, "depends")
		sort.Strings(got)
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("PKGBUILD depends on %q, the bot links libraries of %q", got, want)
		}
	})

	t.Run("makedepends", func(t *testing.T) {
		makefile, err := os.ReadFile("Makefile")
		if err != nil {
			t.Fatal(err)
		}
		// what makepkg runs: the PKGBUILD without its makedepends, and make
		script := regexp.MustCompile(`(?m)^makedepends=.*$`).ReplaceAllString(pkgbuild, "") + string(makefile)
		for _, cmd := range pkgbuildArray(pkgbuild, "makedepends") {
			if !regexp.MustCompile(`(^|[\s(])` + regexp.QuoteMeta(cmd) + `\s`).MatchString(script) {
				t.Errorf("makedepends has %s, but the build never runs it", cmd)
			}
		}
	})

	t.Run("gitignore", func(t *testing.T) {
		data, err := os.ReadFile("archlinux/.gitignore")
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			name := strings.TrimPrefix(strings.TrimSpace(line), "!")
			if name == strings.TrimSpace(line) || name == "" {
				continue // not an exception
			}
			if _, err := os.Stat(filepath.Join("archlinux", name)); err != nil {
				t.Errorf("archlinux/.gitignore keeps %s, which doesn't exist", name)
			}
		}
	})
}
