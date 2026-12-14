package nyb

import (
	"bufio"
	"bytes"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	log "gopkg.in/inconshreveable/log15.v2"
)

const testChannel = "#test"

// fakeIRC is a minimal IRC server for one test bot: it welcomes the bot,
// confirms its JOINs and passes on what the bot says in testChannel
type fakeIRC struct {
	l      net.Listener
	joined chan net.Conn // a connection, once the bot has joined
	msgs   chan string   // what the bot said in testChannel
	lines  chan string   // every line the bot sent, the first 1000
}

func newFakeIRC(t *testing.T) *fakeIRC {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeIRC{
		l:      l,
		joined: make(chan net.Conn, 4),
		msgs:   make(chan string, 1000),
		lines:  make(chan string, 1000),
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	t.Cleanup(func() { l.Close() })
	return s
}

func (s *fakeIRC) serve(c net.Conn) {
	defer c.Close()
	var nick string
	sc := bufio.NewScanner(c)
	for sc.Scan() {
		select {
		case s.lines <- sc.Text():
		default: // nobody reads them
		}
		f := strings.SplitN(sc.Text(), " ", 3)
		switch {
		case f[0] == "NICK" && len(f) > 1:
			nick = strings.TrimPrefix(f[1], ":")
			fmt.Fprintf(c, ":irc.test 001 %s :Welcome\r\n", nick)
		case f[0] == "JOIN" && len(f) > 1:
			fmt.Fprintf(c, ":%s!~bot@test JOIN %s\r\n", nick, f[1])
			s.joined <- c
		case f[0] == "PING" && len(f) > 1:
			fmt.Fprintf(c, "PONG %s\r\n", f[1])
		case f[0] == "PRIVMSG" && len(f) > 2 && f[1] == testChannel:
			s.msgs <- strings.TrimPrefix(f[2], ":")
		}
	}
	// The loop ends when either side closes the connection, which the
	// tests do on purpose, so a read error here is expected
	_ = sc.Err()
}

// waitJoined returns the bot's connection once it has joined
func (s *fakeIRC) waitJoined(t *testing.T) net.Conn {
	t.Helper()
	select {
	case c := <-s.joined:
		return c
	case <-time.After(10 * time.Second):
		t.Fatal("the bot didn't join")
		return nil
	}
}

// say sends text to testChannel as nick
func say(c net.Conn, nick, text string) {
	fmt.Fprintf(c, ":%s!~user@test PRIVMSG %s :%s\r\n", nick, testChannel, text)
}

// waitFor waits up to d for the bot to say something that contains
// want in testChannel, and returns what it said until then
func (s *fakeIRC) waitFor(t *testing.T, want string, d time.Duration) (said []string, ok bool) {
	t.Helper()
	timeout := time.After(d)
	for {
		select {
		case m := <-s.msgs:
			said = append(said, m)
			if strings.Contains(m, want) {
				return said, true
			}
		case <-timeout:
			return said, false
		}
	}
}

// testDial connects like net.Dial, but the conn isn't a *net.TCPConn,
// so kittybot doesn't open its session handover socket for test bots
func testDial(network, addr string) (net.Conn, error) {
	c, err := net.Dial(network, addr)
	if err != nil {
		return nil, err
	}
	return struct{ net.Conn }{c}, nil
}

// testSettings returns the settings of a bot for srv
func testSettings(srv *fakeIRC, nominatimURL string, limit bool) *Settings {
	return &Settings{
		Nick:      "nybtest",
		Channels:  []string{testChannel},
		Server:    srv.l.Addr().String(),
		Prefix:    "!",
		Email:     "bot@example.org",
		Nominatim: nominatimURL,
		Limit:     limit,
		Dial:      testDial,
	}
}

// newTestBot makes a bot for srv that logs nothing
func newTestBot(srv *fakeIRC, nominatimURL string, limit bool) *Settings {
	return quiet(New(testSettings(srv, nominatimURL, limit)))
}

// quiet makes bot log nothing
func quiet(bot *Settings) *Settings {
	bot.irc.Logger.SetHandler(log.DiscardHandler())
	return bot
}

// linesUntil returns the lines the bot sent srv up to and including want
func (s *fakeIRC) linesUntil(t *testing.T, want string) []string {
	t.Helper()
	var got []string
	timeout := time.After(5 * time.Second)
	for {
		select {
		case l := <-s.lines:
			got = append(got, l)
			if l == want {
				return got
			}
		case <-timeout:
			t.Fatalf("the bot never sent %q, it sent %q", want, got)
		}
	}
}

// runBot connects bot with its command triggers, but without Start's
// countdown loop, and waits until it has joined. The bot disconnects
// when the test ends
func runBot(t *testing.T, bot *Settings, srv *fakeIRC) net.Conn {
	t.Helper()
	bot.mu.Lock()
	bot.target = time.Date(now().Year()+1, time.January, 1, 0, 0, 0, 0, time.UTC)
	bot.mu.Unlock()
	if err := bot.decodeZones(Zones); err != nil {
		t.Fatal(err)
	}
	bot.setPending()
	bot.addTriggers()
	done := make(chan struct{})
	go func() {
		bot.irc.Run()
		close(done)
	}()
	t.Cleanup(func() {
		bot.irc.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("the bot didn't disconnect")
		}
	})
	return srv.waitJoined(t)
}

// fakeNominatim finds no place for any query, so the bot answers
// errNoPlace without a slow first timezone lookup (18s with -race).
// A query for hold waits until release is called
func fakeNominatim(t *testing.T, hold string) (url string, arrived chan string, release func()) {
	arrived = make(chan string, 100)
	held := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(held) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		arrived <- q
		if q == hold {
			<-held
		}
		fmt.Fprint(w, "[]")
	}))
	t.Cleanup(func() {
		release()
		srv.Close()
	})
	return srv.URL, arrived, release
}

// Start waits for the bot to join through JoinedChan. The Joined field it
// used to read is replaced at the end of every session, a data race when
// the session drops: run with -race to catch it
func TestStartWhileSessionDrops(t *testing.T) {
	srv := newFakeIRC(t)
	bot := newTestBot(srv, "", false)
	// Wait for kittybot's log line, not with JoinedChan: its reads of the
	// field would push Start's read out of the race detector's memory
	disconnected := make(chan struct{}, 1)
	bot.irc.Logger.SetHandler(log.FuncHandler(func(r *log.Record) error {
		if r.Msg == "disconnected" {
			select {
			case disconnected <- struct{}{}:
			default:
			}
		}
		return nil
	}))
	go bot.Start() // keeps running after the test, nothing else can stop it
	c := srv.waitJoined(t)
	c.Close() // the server drops the bot, Run replaces Joined
	select {
	case <-disconnected:
	case <-time.After(5 * time.Second):
		t.Fatal("the bot didn't notice the server dropped it")
	}
}

// waitInChannels waits until the bot is in its channels, or out of them
func waitInChannels(t *testing.T, bot *Settings, in bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case <-bot.irc.JoinedChan():
			if in {
				return
			}
		default:
			if !in {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the bot isn't joined=%v after 5s", in)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Announcements sent while the bot is disconnected are dropped by
// kittybot, warnIfOffline makes that show in the log
func TestWarnIfOffline(t *testing.T) {
	srv := newFakeIRC(t)
	bot := newTestBot(srv, "", false)
	var mu sync.Mutex
	var warnings []string
	bot.irc.Logger.SetHandler(log.FuncHandler(func(r *log.Record) error {
		if r.Lvl == log.LvlWarn {
			mu.Lock()
			warnings = append(warnings, r.Msg)
			mu.Unlock()
		}
		return nil
	}))
	check := func(when, what, want string) {
		t.Helper()
		mu.Lock()
		warnings = nil
		mu.Unlock()
		bot.warnIfOffline(what)
		mu.Lock()
		defer mu.Unlock()
		got := strings.Join(warnings, "; ")
		if got != want {
			t.Errorf("%s: warnings %q, want %q", when, got, want)
		}
	}

	check("before connecting", "zone pending: 14.00",
		"Not connected, announcement lost (zone pending: 14.00)")
	c := runBot(t, bot, srv)
	waitInChannels(t, bot, true)
	check("joined", "announcing zone: 14.00", "")
	c.Close()
	waitInChannels(t, bot, false)
	check("after the server dropped the bot", "all zones finished",
		"Not connected, announcement lost (all zones finished)")
}

// One place lookup at a time per nick, so nobody can fill the
// Nominatim queue alone, but other nicks still get theirs
func TestOneLookupPerNick(t *testing.T) {
	resetNominatim(t)
	url, arrived, release := fakeNominatim(t, "slow place")
	srv := newFakeIRC(t)
	bot := newTestBot(srv, url, false)
	c := runBot(t, bot, srv)

	say(c, "alice", "!hny slow place")
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("alice's lookup didn't reach Nominatim")
	}
	say(c, "Alice", "!time other place") // the same nick in other case
	if said, ok := srv.waitFor(t, errLookupPending.Error(), 3*time.Second); !ok {
		t.Fatalf("alice's second place wasn't refused, the bot said %q", said)
	}
	// alice's lookup is still held, so this answer is bob's
	say(c, "bob", "!hny bob place")
	if said, ok := srv.waitFor(t, errNoPlace.Error(), nominatimInterval+5*time.Second); !ok {
		t.Fatalf("bob didn't get an answer while alice waited, the bot said %q", said)
	}
	release()
	if said, ok := srv.waitFor(t, errNoPlace.Error(), 5*time.Second); !ok {
		t.Fatalf("alice didn't get her answer, the bot said %q", said)
	}
	// alice's lookup is done, she can ask again (bob's place is cached)
	say(c, "alice", "!hny bob place")
	if said, ok := srv.waitFor(t, errNoPlace.Error(), 3*time.Second); !ok {
		t.Fatalf("alice can't ask after her lookup ended, the bot said %q", said)
	}
	select {
	case q := <-arrived:
		if q != "bob place" {
			t.Errorf("Nominatim got %q, alice's second place should never be looked up", q)
		}
	default:
	}
	select {
	case q := <-arrived:
		t.Errorf("Nominatim got %q too", q)
	default:
	}
}

// An answer that took a Nominatim request gets through even when other
// replies have used up kittybot's reply limit
func TestFetchedAnswerSkipsReplyLimit(t *testing.T) {
	resetNominatim(t)
	url, _, _ := fakeNominatim(t, "")
	srv := newFakeIRC(t)
	bot := newTestBot(srv, url, true)
	c := runBot(t, bot, srv)

	// carol keeps the reply limit used up
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				say(c, "carol", "!next")
			}
		}
	}()
	defer func() {
		close(stop)
		wg.Wait()
	}()
	time.Sleep(500 * time.Millisecond)
	say(c, "bob", "!hny bob city")
	if said, ok := srv.waitFor(t, errNoPlace.Error(), 5*time.Second); !ok {
		t.Fatalf("bob's answer was dropped, the bot said %d other things", len(said))
	}
}

// Text after a UTC±N offset isn't repeated back: the bot says the offset
// is malformed, and doesn't look it up as a place either
func TestOffsetWithTextAfterIt(t *testing.T) {
	resetNominatim(t)
	url, arrived, _ := fakeNominatim(t, "")
	srv := newFakeIRC(t)
	bot := newTestBot(srv, url, false)
	c := runBot(t, bot, srv)

	for _, query := range []string{"!time gmt+0 ALL YOUR BASE", "!hny utc+0 visit example.com"} {
		say(c, "mallory", query)
		said, ok := srv.waitFor(t, "parser error: invalid format", 3*time.Second)
		for _, m := range said {
			if strings.Contains(m, "ALL YOUR BASE") || strings.Contains(m, "VISIT EXAMPLE.COM") {
				t.Errorf("%q: the bot repeated the text: %q", query, m)
			}
		}
		if !ok {
			t.Errorf("%q: no parser error, the bot said %q", query, said)
		}
	}
	select {
	case q := <-arrived:
		t.Errorf("Nominatim was asked for %q", q)
	default:
	}
}

// syncBuffer is a bytes.Buffer the bot's logger and the test can share
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// IRC text reaches the log in our messages ("[NOTICE] ...") and in
// kittybot's values (every incoming line at debug level). Escape sequences
// in it must not reach the terminal the bot logs to
func TestLogEscapesIRCText(t *testing.T) {
	srv := newFakeIRC(t)
	bot := newTestBot(srv, "", false)
	out := &syncBuffer{}
	bot.logTo(log.LvlDebug, log.StreamHandler(out, log.TerminalFormat()))
	c := runBot(t, bot, srv)

	// sets the window title, rings the bell, clears the screen
	const evil = "\x1b]0;pwned\x07\x1b[2J"
	fmt.Fprintf(c, ":mallory!~m@x NOTICE nybtest :hi %s\r\n", evil)
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), "[NOTICE]") {
		if time.Now().After(deadline) {
			t.Fatalf("the NOTICE wasn't logged:\n%s", out)
		}
		time.Sleep(10 * time.Millisecond)
	}
	logged := out.String()
	for _, seq := range []string{"\x1b]", "\x07", "\x1b[2J"} {
		if strings.Contains(logged, seq) {
			t.Errorf("the log has %q from IRC in it:\n%q", seq, logged)
		}
	}
	// still readable, escaped
	if want := `[NOTICE] hi \x1b]0;pwned\x07\x1b[2J`; !strings.Contains(logged, want) {
		t.Errorf("the log doesn't show the NOTICE as %s:\n%q", want, logged)
	}
}

func TestEscapeControl(t *testing.T) {
	for _, tc := range []struct {
		in        string
		keepSpace bool
		want      string
	}{
		{"plain text, ünïcode ★", false, "plain text, ünïcode ★"},
		{"\x1b[31mred\x07", false, `\x1b[31mred\x07`},
		{"del\x7f", false, `del\x7f`},
		{"c1 csi \u009b2J", false, `c1 csi \x9b2J`}, // a control in some terminals
		{"bad \x9b byte", false, "bad � byte"},      // not UTF-8
		{"line1\n\tline2\r", false, `line1\x0a\x09line2\x0d`},
		{"line1\n\tline2\r", true, "line1\n\tline2\r"}, // log15 escapes these in values
		{"esc \x1b in a value", true, `esc \x1b in a value`},
	} {
		if got := escapeControl(tc.in, tc.keepSpace); got != tc.want {
			t.Errorf("escapeControl(%q, %v) = %q, want %q", tc.in, tc.keepSpace, got, tc.want)
		}
	}
}

// warnLog keeps the warnings a bot logs
type warnLog struct {
	mu   sync.Mutex
	msgs []string
}

// recordWarnings makes bot keep the warnings it logs in a warnLog
func recordWarnings(bot *Settings) *warnLog {
	w := &warnLog{}
	bot.irc.Logger.SetHandler(log.FuncHandler(func(r *log.Record) error {
		if r.Lvl == log.LvlWarn {
			w.mu.Lock()
			w.msgs = append(w.msgs, r.Msg)
			w.mu.Unlock()
		}
		return nil
	}))
	return w
}

// expect waits for as many warnings as want has, and a moment more for
// any extra ones, then compares them with want in sorted order: the
// handlers of the lines that cause them run concurrently
func (w *warnLog) expect(t *testing.T, want []string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		w.mu.Lock()
		n := len(w.msgs)
		w.mu.Unlock()
		if n >= len(want) || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond) // time for any extra ones
	w.mu.Lock()
	got := append([]string(nil), w.msgs...)
	w.mu.Unlock()
	sort.Strings(got)
	want = append([]string(nil), want...)
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("warnings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A refused JOIN, a refused message or a kick keeps announcements from
// a channel without the bot noticing: they get logged as warnings. Errors
// about other channels or nicks, and other people's kicks, don't
func TestWarnsChannelTrouble(t *testing.T) {
	srv := newFakeIRC(t)
	bot := newTestBot(srv, "", false)
	warnings := recordWarnings(bot)
	c := runBot(t, bot, srv)

	for _, line := range []string{
		// none of these is about the bot in its channels
		":irc.test 475 nybtest #other :Cannot join channel (+k) - bad key",
		":irc.test 404 nybtest alice :Cannot send to nick",
		":irc.test 401 nybtest bob :No such nick/channel",
		":op!~o@x KICK #test alice :not you",
		// nor about on-connect commands, the bot has none
		":irc.test 421 nybtest NICKSERV :Unknown command",
		":irc.test 440 nybtest NickServ :Services are currently down",
		// these are
		":irc.test 475 nybtest #test :Cannot join channel (+k) - bad key",
		":irc.test 404 nybtest #TEST :Cannot send to channel",
		":op!~o@x KICK #test nybtest :bye bot",
	} {
		fmt.Fprintf(c, "%s\r\n", line)
	}
	warnings.expect(t, []string{
		"Channel #TEST: Cannot send to channel (404)",
		"Channel #test: Cannot join channel (+k) - bad key (475)",
		"Kicked from #test by op: bye bot",
	})
}

const testLogin = "PRIVMSG NickServ :identify nybtest hunter2"

// The on-connect commands go out in order, before the bot joins its
// channels: a channel for registered users only would refuse it before
// it has logged in
func TestOnConnectBeforeJoin(t *testing.T) {
	srv := newFakeIRC(t)
	s := testSettings(srv, "", false)
	s.OnConnect = []string{testLogin, "MODE nybtest +B"}
	bot := quiet(New(s))
	runBot(t, bot, srv)

	var got []string
	for _, l := range srv.linesUntil(t, "JOIN "+testChannel) {
		if l == testLogin || strings.HasPrefix(l, "MODE ") || strings.HasPrefix(l, "JOIN ") {
			got = append(got, l)
		}
	}
	want := []string{testLogin, "MODE nybtest +B", "JOIN " + testChannel}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the bot sent %q, want %q", got, want)
	}
}

// kittybot logs what it sends at debug level and hides only the commands
// it knows carry a password, like PASS. The on-connect commands are
// there to log in, their passwords mustn't reach the log either
func TestOnConnectHiddenInLog(t *testing.T) {
	srv := newFakeIRC(t)
	s := testSettings(srv, "", false)
	s.OnConnect = []string{testLogin}
	bot := New(s)
	out := &syncBuffer{}
	bot.logTo(log.LvlDebug, log.StreamHandler(out, log.TerminalFormat()))
	runBot(t, bot, srv)
	// kittybot logs a line before it sends it
	srv.linesUntil(t, testLogin)

	logged := out.String()
	if strings.Contains(logged, "hunter2") {
		t.Errorf("the password is in the log:\n%s", logged)
	}
	if !strings.Contains(logged, "PRIVMSG <redacted>") {
		t.Errorf("the log doesn't show the command as PRIVMSG <redacted>:\n%s", logged)
	}
}

// A server that refuses an on-connect command says so with an error reply
// that names the command, or the nick a message went to. kittybot logs
// those only at debug level, the bot would join without having logged in
// and nothing would say why: they get logged as warnings
func TestWarnsOnConnectRefused(t *testing.T) {
	srv := newFakeIRC(t)
	s := testSettings(srv, "", false)
	s.OnConnect = []string{
		"NS login nybtest hunter2", // an alias for NickServ
		"PRIVMSG AuthServ :auth nybtest hunter2",
		"PRIVMSG #test :hi",
	}
	bot := New(s)
	warnings := recordWarnings(bot)
	c := runBot(t, bot, srv)

	for _, line := range []string{
		// none of these is about an on-connect command
		":irc.test 401 nybtest bob :No such nick/channel",
		":irc.test 421 nybtest NICKSERV :Unknown command",
		":irc.test 461 nybtest login :Not enough parameters", // a parameter
		":irc.test 461 nybtest PRIVMSG :Not enough parameters",
		":irc.test 301 nybtest AuthServ :Away", // no error
		// these are
		":irc.test 421 nybtest ns :Unknown command",
		":irc.test 440 nybtest NickServ :Services are currently down",
		":irc.test 401 nybtest authserv :No such nick/channel",
		// about a channel, it's warned about once
		":irc.test 404 nybtest #test :Cannot send to channel",
	} {
		fmt.Fprintf(c, "%s\r\n", line)
	}
	warnings.expect(t, []string{
		"Onconnect: ns: Unknown command (421)",
		"Onconnect: NickServ: Services are currently down (440)",
		"Onconnect: authserv: No such nick/channel (401)",
		"Channel #test: Cannot send to channel (404)",
	})
}
