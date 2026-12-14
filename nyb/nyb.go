package nyb

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	kitty "github.com/ugjka/kittybot"
	log "gopkg.in/inconshreveable/log15.v2"
)

type TLSDialFunc func(network string, addr string, tlsConf *tls.Config) (*tls.Conn, error)
type DialFunc func(network string, addr string) (net.Conn, error)

// Settings for the bot
type Settings struct {
	Nick      string
	Channels  []string
	Server    string
	SSL       bool
	Password  string
	SaslNick  string
	SaslPass  string
	OnConnect []string // raw IRC lines, sent before joining Channels
	Prefix    string
	Email     string
	Nominatim string
	Limit     bool
	Colors    bool
	irc       *kitty.Bot
	Dial      DialFunc
	TLSDial   TLSDialFunc
	extra
}

type extra struct {
	// mu guards state, which the countdown loop writes
	// and the command handlers read from their own goroutines
	mu sync.RWMutex
	state
	first bool
	// nicks with a place lookup underway, guarded by lookupMu
	lookupMu sync.Mutex
	lookups  map[string]bool
}

type state struct {
	zones     TZS
	previous  TZ
	next      TZ
	remaining int
	target    time.Time
}

// snapshot returns a consistent copy of the countdown state
func (bot *Settings) snapshot() state {
	bot.mu.RLock()
	defer bot.mu.RUnlock()
	return bot.state
}

// New creates a new bot
func New(s *Settings) *Settings {
	s.irc = kitty.NewBot(s.Server, s.Nick,
		func(irc *kitty.Bot) {
			irc.Channels = s.Channels
			irc.Password = s.Password
			irc.ConnectCommands = s.OnConnect
			if s.SaslPass != "" {
				irc.SASL = true
				irc.SASLNick = s.SaslNick
				irc.SASLPassword = s.SaslPass
			}
			irc.SSL = s.SSL
			irc.LimitReplies = s.Limit
			if s.SSL {
				irc.DialTLS = s.TLSDial
			} else {
				irc.Dial = s.Dial
			}
		})
	return s
}

// LogLvl sets the log level
func (bot *Settings) LogLvl(Lvl log.Lvl) {
	bot.logTo(Lvl, log.StderrHandler)
}

// logTo sends the bot's log records from lvl up to h, control characters
// escaped: the records carry text from IRC, in our messages and in
// kittybot's values, and log15 writes the likes of ESC as they are, so
// anyone on IRC could send escape sequences to the bot's terminal
func (bot *Settings) logTo(lvl log.Lvl, h log.Handler) {
	h = escapeHandler(h)
	h = hideHandler(bot.OnConnect, h)
	bot.irc.Logger.SetHandler(log.LvlFilterHandler(lvl, h))
}

// hideHandler shows the on-connect commands kittybot logs at debug level
// as it sends them as just their name and "<redacted>", the way kittybot
// shows PASS: they are there to log in, like "PRIVMSG NickServ :identify
// nick password", and kittybot doesn't know that
func hideHandler(cmds []string, h log.Handler) log.Handler {
	if len(cmds) == 0 {
		return h
	}
	hide := make(map[string]bool)
	for _, cmd := range cmds {
		hide[cmd] = true
	}
	return log.FuncHandler(func(r *log.Record) error {
		ctx := make([]interface{}, len(r.Ctx))
		copy(ctx, r.Ctx)
		for i := 1; i < len(ctx); i += 2 {
			if s, ok := ctx[i].(string); ok && hide[s] {
				name, _, _ := strings.Cut(s, " ")
				ctx[i] = name + " <redacted>"
			}
		}
		r.Ctx = ctx
		return h.Log(r)
	})
}

// escapeHandler escapes control characters in a record's message and in
// its string keys and values before h writes it. In values it leaves
// \n, \r and \t to log15, which escapes those itself
func escapeHandler(h log.Handler) log.Handler {
	return log.FuncHandler(func(r *log.Record) error {
		r.Msg = escapeControl(r.Msg, false)
		ctx := make([]interface{}, len(r.Ctx))
		for i, v := range r.Ctx {
			if s, ok := v.(string); ok {
				// log15 writes keys as they are
				isKey := i%2 == 0
				v = escapeControl(s, !isKey)
			}
			ctx[i] = v
		}
		r.Ctx = ctx
		return h.Log(r)
	})
}

// escapeControl writes control characters as \x1b and the like, and
// invalid UTF-8 as U+FFFD. With keepSpace it leaves \n, \r and \t
func escapeControl(s string, keepSpace bool) string {
	clean := utf8.ValidString(s)
	for _, r := range s {
		if unicode.IsControl(r) {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case keepSpace && (r == '\n' || r == '\r' || r == '\t'):
			b.WriteRune(r)
		case unicode.IsControl(r):
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Start starts the bot
func (bot *Settings) Start() {
	bot.mu.Lock()
	bot.target = target
	bot.mu.Unlock()
	irc := bot.irc
	irc.Info("Starting the bot...")

	// Load the zones and set the countdown state before connecting,
	// so that commands are answered correctly from the start
	if err := bot.decodeZones(Zones); err != nil {
		irc.Crit("Decode zones error: " + err.Error())
		return
	}
	bot.setPending()

	bot.addTriggers()
	go bot.ircControl()

	// JoinedChan, not the Joined field: Run replaces
	// the field at the end of every session
	<-irc.JoinedChan()
	// Neet to wait a bit for prefix
	time.Sleep(time.Second * 5)
	irc.Info("Got start...")

	for {
		bot.loopTimeZones()
		var zonesFinishedMsg = bot.col("That's it") + ", Year " +
			bot.col("%d") + " is here " +
			bot.col("Anywhere on Earth")
		bot.warnIfOffline("all zones finished")
		for _, ch := range bot.channelNames() {
			irc.Msg(ch, fmt.Sprintf(zonesFinishedMsg, bot.target.Year()))
		}
		irc.Info("All zones finished...")
		bot.mu.Lock()
		bot.target = bot.target.AddDate(1, 0, 0)
		bot.mu.Unlock()
		irc.Info(fmt.Sprintf("Wrapping the target date around to %d", bot.target.Year()))
	}
}

func (bot *Settings) decodeZones(z []byte) error {
	var zones TZS
	if err := json.Unmarshal(z, &zones); err != nil {
		return err
	}
	sort.Sort(sort.Reverse(zones))
	bot.mu.Lock()
	bot.zones = zones
	bot.mu.Unlock()
	return nil
}

// setZone sets the countdown state for when zones[i] is the next zone
func (bot *Settings) setZone(i int) {
	bot.mu.Lock()
	defer bot.mu.Unlock()
	zones := bot.zones
	bot.next = zones[i]
	if i == 0 {
		bot.previous = zones[len(zones)-1]
	} else {
		bot.previous = zones[i-1]
	}
	bot.remaining = len(zones) - i
}

// setPending sets the countdown state to the first zone
// that hasn't reached the new year yet
func (bot *Settings) setPending() {
	zones := bot.zones
	i := 0
	for ; i < len(zones)-1; i++ {
		dur := time.Minute * time.Duration(zones[i].Offset*60)
		if now().UTC().Add(dur).Before(bot.target) {
			break
		}
	}
	bot.setZone(i)
}

const reconnectInterval = time.Second * 30

func (bot *Settings) ircControl() {
	irc := bot.irc
	for {
		irc.Run()
		irc.Info("Reconnecting...")
		time.Sleep(reconnectInterval)
	}
}

func (bot *Settings) loopTimeZones() {
	zones := bot.zones
	irc := bot.irc
	for i := 0; i < len(zones); i++ {
		dur := time.Minute * time.Duration(zones[i].Offset*60)
		bot.setZone(i)
		if now().UTC().Add(dur).Before(bot.target) {
			time.Sleep(time.Second * 2)
			irc.Info(fmt.Sprintf("Zone pending: %.2f", zones[i].Offset))
			hdur := humanDur(bot.target.Sub(now().UTC().Add(dur)))
			hdur = bot.col(hdur)
			next := bot.col("Next New Year") + " in "
			if utc := now().UTC(); i == 0 && !(utc.Month() == time.January && utc.Day() < 2) {
				next = bot.col("First New Year") + " in "
			}
			if i == len(zones)-1 {
				next = bot.col("Final New Year") + " in "
			}
			help := fmt.Sprintf(helpMsg, bot.Prefix, bot.Prefix, bot.Prefix, bot.Prefix, bot.Prefix, bot.Prefix, bot.Prefix)
			bot.warnIfOffline(fmt.Sprintf("zone pending: %.2f", zones[i].Offset))
			for _, ch := range bot.channelNames() {
				max := irc.MsgMaxSize(ch)
				max -= len(next)
				max -= len(hdur)
				max -= 4
				if !bot.first {
					irc.Msg(ch, next+hdur+" in "+zones[i].Format(max, bot.Colors))
					irc.Msg(ch, help)
				} else {
					irc.Msg(ch, next+hdur+". "+
						fmt.Sprintf("See %snext or %shelp.", bot.Prefix, bot.Prefix))
				}
			}
			bot.first = true
			//Wait till Target in Timezone
			timer := NewTimer(bot.target.Sub(now().UTC().Add(dur)))
			<-timer.C
			timer.Stop()
			var happy = bot.col("Happy New Year") + " in "
			bot.warnIfOffline(fmt.Sprintf("announcing zone: %.2f", zones[i].Offset))
			for _, ch := range bot.channelNames() {
				max := irc.MsgMaxSize(ch)
				max -= len(happy)
				irc.Msg(ch, happy+zones[i].Format(max, bot.Colors))
			}
			irc.Info(fmt.Sprintf("Announcing zone: %.2f", zones[i].Offset))
		}
	}
}

// warnIfOffline logs a warning if the bot isn't connected and in its
// channels right now: kittybot drops messages sent then, and only logs
// that at debug level, so the announcement is lost
func (bot *Settings) warnIfOffline(what string) {
	select {
	case <-bot.irc.JoinedChan():
	default:
		bot.irc.Warn("Not connected, announcement lost (" + what + ")")
	}
}

// https://modern.ircdocs.horse/formatting.html
func (bot *Settings) col(s string) string {
	if bot.Colors {
		s = "\x02\x0302" + s + "\x0f"
	}
	return s
}

// channelNames returns the configured channels without their keys
// ("#chan:key" -> "#chan"), for use as message targets
func (bot *Settings) channelNames() []string {
	names := make([]string, len(bot.Channels))
	for i, ch := range bot.Channels {
		names[i], _, _ = strings.Cut(ch, ":")
	}
	return names
}
