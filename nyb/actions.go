package nyb

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ugjka/go-tz/v2"
	kitty "github.com/ugjka/kittybot"
)

const helpMsg = "Commands: '%shny <location>', '%stime <location>', '%snext', '%sprevious', '%sremaining', '%shelp', '%ssource'"

func (bot *Settings) addTriggers() {
	irc := bot.irc

	//Log Notices
	irc.AddTrigger(kitty.Trigger{
		Condition: func(b *kitty.Bot, m *kitty.Message) bool {
			return m.Command == "NOTICE"
		},
		Action: func(b *kitty.Bot, m *kitty.Message) {
			b.Info("[NOTICE] " + m.Content)
		},
	})

	// Log what keeps announcements from a channel: the server refusing the
	// bot's JOIN (bad key, banned, invite only...) or its messages, or a
	// kick. kittybot doesn't, and a wrong channel key would only show on
	// New Year's Eve, when nothing gets announced there
	irc.AddTrigger(kitty.Trigger{
		Condition: func(b *kitty.Bot, m *kitty.Message) bool {
			if m.Command == "KICK" {
				return bot.isChannel(m.Param(0)) && strings.EqualFold(m.Param(1), b.Prefix().Name)
			}
			return isErrorNumeric(m.Command) && bot.isChannel(m.Param(1))
		},
		Action: func(b *kitty.Bot, m *kitty.Message) {
			if m.Command == "KICK" {
				b.Warn(fmt.Sprintf("Kicked from %s by %s: %s", m.Param(0), m.From, m.Param(2)))
				return
			}
			b.Warn(fmt.Sprintf("Channel %s: %s (%s)", m.Param(1), m.Content, m.Command))
		},
	})

	// Log the server refusing an on-connect command, like an unknown
	// NICKSERV or NickServ not being there: kittybot logs it only at
	// debug level, and the bot would join without having logged in
	irc.AddTrigger(kitty.Trigger{
		Condition: func(b *kitty.Bot, m *kitty.Message) bool {
			return isErrorNumeric(m.Command) && bot.isOnConnectError(m)
		},
		Action: func(b *kitty.Bot, m *kitty.Message) {
			b.Warn(fmt.Sprintf("Onconnect: %s: %s (%s)", m.Param(1), m.Content, m.Command))
		},
	})

	//Trigger for !source
	irc.AddTrigger(kitty.Trigger{
		Condition: func(b *kitty.Bot, m *kitty.Message) bool {
			return m.Command == "PRIVMSG" &&
				strings.HasPrefix(normalize(m.Content), bot.Prefix+"source")
		},
		Action: func(b *kitty.Bot, m *kitty.Message) {
			b.Reply(m, "https://github.com/ugjka/newyearsbot")
		},
	})

	//Trigger for !help
	irc.AddTrigger(kitty.Trigger{
		Condition: func(b *kitty.Bot, m *kitty.Message) bool {
			return m.Command == "PRIVMSG" &&
				(strings.HasPrefix(normalize(m.Content), bot.Prefix+"help") ||
					normalize(m.Content) == bot.Prefix+"hny")
		},
		Action: func(b *kitty.Bot, m *kitty.Message) {
			b.Info("Querying help...")
			b.Reply(m, fmt.Sprintf(helpMsg, bot.Prefix, bot.Prefix, bot.Prefix, bot.Prefix, bot.Prefix, bot.Prefix, bot.Prefix))
		},
	})

	//Trigger for !next
	irc.AddTrigger(kitty.Trigger{
		Condition: func(b *kitty.Bot, m *kitty.Message) bool {
			return m.Command == "PRIVMSG" &&
				strings.HasPrefix(normalize(m.Content), bot.Prefix+"next")
		},
		Action: func(b *kitty.Bot, m *kitty.Message) {
			b.Info("Querying next...")
			st := bot.snapshot()
			// Don't trust st.next alone: right at a zone's midnight it still
			// points at the zone that just celebrated until the loop moves on.
			// Pick the first zone (east to west) that hasn't reached the target yet.
			t := now().UTC()
			pending := false
			var dur time.Duration
			for _, zone := range st.zones {
				dur = time.Minute * time.Duration(zone.Offset*60)
				if t.Add(dur).Before(st.target) {
					st.next = zone
					pending = true
					break
				}
			}
			if !pending {
				b.Reply(m, fmt.Sprintf("No more next, %d is here AoE", st.target.Year()))
				return
			}
			hdur := humanDur(st.target.Sub(t.Add(dur)))
			hdur = bot.col(hdur)
			var next = bot.col("Next New Year") + " in "
			max := b.ReplyMaxSize(m)
			max -= len(next)
			max -= len(hdur)
			max -= 4
			b.Reply(m, next+hdur+" in "+st.next.Format(max, bot.Colors))
		},
	})

	//Trigger for !previous
	irc.AddTrigger(kitty.Trigger{
		Condition: func(b *kitty.Bot, m *kitty.Message) bool {
			return m.Command == "PRIVMSG" &&
				(strings.HasPrefix(normalize(m.Content), bot.Prefix+"prev") ||
					strings.HasPrefix(normalize(m.Content), bot.Prefix+"last"))
		},
		Action: func(b *kitty.Bot, m *kitty.Message) {
			b.Info("Querying previous...")
			st := bot.snapshot()
			dur := time.Minute * time.Duration(st.previous.Offset*60)
			hdur := humanDur(now().UTC().Add(dur).Sub(st.target))
			if st.previous.Offset == -12 {
				hdur = humanDur(now().UTC().Add(dur).Sub(st.target.AddDate(-1, 0, 0)))
			}
			hdur = bot.col(hdur)
			var prev = bot.col("Previous New Year") + " was "
			max := b.ReplyMaxSize(m)
			max -= len(prev)
			max -= len(hdur)
			max -= 8
			b.Reply(m, prev+hdur+" ago in "+st.previous.Format(max, bot.Colors))
		},
	})

	//Trigger for !remaining
	irc.AddTrigger(kitty.Trigger{
		Condition: func(b *kitty.Bot, m *kitty.Message) bool {
			return m.Command == "PRIVMSG" &&
				strings.HasPrefix(normalize(m.Content), bot.Prefix+"remaining")
		},
		Action: func(b *kitty.Bot, m *kitty.Message) {
			b.Info("Querying remaining...")
			st := bot.snapshot()
			plural := "s"
			if st.remaining == 1 {
				plural = ""
			}
			pct := ((float64(len(st.zones)) - float64(st.remaining)) / float64(len(st.zones)) * 100)
			b.Reply(m, fmt.Sprintf("%d timezone%s remaining. %.2f%% are in the new year", st.remaining, plural, pct))
		},
	})

	//Trigger for time in location
	irc.AddTrigger(kitty.Trigger{
		Condition: func(b *kitty.Bot, m *kitty.Message) bool {

			return m.Command == "PRIVMSG" &&
				strings.HasPrefix(normalize(m.Content), bot.Prefix+"time ")
		},
		Action: func(b *kitty.Bot, m *kitty.Message) {
			b.Info("Querying time...")
			arg := normalize(m.Content)[len(bot.Prefix)+len("time")+1:]
			msg, err := timeInTZ(arg)
			if err == nil {
				b.Reply(m, msg)
				return
			}
			if errors.Is(err, ErrTZParser) {
				b.Warn("Query: " + err.Error())
				b.Reply(m, err.Error())
				return
			}

			bot.placeQuery(b, m, arg, bot.time)
		},
	})

	//Trigger for UTC time
	irc.AddTrigger(kitty.Trigger{
		Condition: func(b *kitty.Bot, m *kitty.Message) bool {
			return m.Command == "PRIVMSG" &&
				normalize(m.Content) == bot.Prefix+"time"
		},
		Action: func(b *kitty.Bot, m *kitty.Message) {
			b.Info("Querying time...")
			result := "Time is " + now().UTC().Format("Mon Jan 2 15:04:05 -0700 MST 2006")
			b.Reply(m, result)
		},
	})

	//Trigger for new year in location
	irc.AddTrigger(kitty.Trigger{
		Condition: func(b *kitty.Bot, m *kitty.Message) bool {
			return m.Command == "PRIVMSG" &&
				strings.HasPrefix(normalize(m.Content), bot.Prefix+"hny ")
		},
		Action: func(b *kitty.Bot, m *kitty.Message) {
			arg := normalize(m.Content)[len(bot.Prefix)+len("hny")+1:]
			msg, err := bot.newYearInTZ(arg)
			if err == nil {
				b.Reply(m, msg)
				return
			}
			if errors.Is(err, ErrTZParser) {
				b.Warn("Query: " + err.Error())
				b.Reply(m, err.Error())
				return
			}
			bot.placeQuery(b, m, arg, bot.newYear)
		},
	})
}

var (
	errNoZone        = errors.New("couldn't get timezone for that location")
	errNoPlace       = errors.New("couldn't find that place")
	errLookupPending = errors.New("one place at a time please, still looking up your last one")
)

// placeQuery answers a query for a place with lookup, which asks Nominatim.
// Every nick gets one lookup at a time, so nobody can fill the queue alone
func (bot *Settings) placeQuery(b *kitty.Bot, m *kitty.Message, arg string, lookup func(string) (string, bool, error)) {
	nick := strings.ToLower(m.From)
	if !bot.startLookup(nick) {
		b.Warn("Query: " + nick + ": " + errLookupPending.Error())
		b.Reply(m, errLookupPending.Error())
		return
	}
	defer bot.endLookup(nick)
	result, fetched, err := lookup(arg)
	reply := b.Reply
	if fetched {
		// The answer to a query that took a Nominatim request skips the
		// reply limit: the user waited their turn for it, and the Nominatim
		// limit keeps these to one every 2 seconds anyway. Otherwise other
		// replies could use up the limit and this one got dropped after
		// the request was made. Cached answers stay limited
		target := replyTarget(m)
		reply = func(_ *kitty.Message, text string) { b.Msg(target, text) }
	}
	switch {
	case err == nil:
		reply(m, result)
	case err == errNoZone || err == errNoPlace || err == errNominatimBusy:
		b.Warn("Query error: " + err.Error())
		reply(m, err.Error())
	default:
		b.Warn("Query error: " + err.Error())
		reply(m, "Some error occurred!")
	}
}

// replyTarget is where b.Reply answers m, like kittybot does it:
// the channel the message was sent to, or else its sender
func replyTarget(m *kitty.Message) string {
	if m.To != "" && strings.IndexByte("#&+!@%~", m.To[0]) >= 0 {
		return m.To
	}
	return m.From
}

// startLookup marks a lookup underway for nick,
// false if there's one already
func (bot *Settings) startLookup(nick string) bool {
	bot.lookupMu.Lock()
	defer bot.lookupMu.Unlock()
	if bot.lookups[nick] {
		return false
	}
	if bot.lookups == nil {
		bot.lookups = make(map[string]bool)
	}
	bot.lookups[nick] = true
	return true
}

func (bot *Settings) endLookup(nick string) {
	bot.lookupMu.Lock()
	defer bot.lookupMu.Unlock()
	delete(bot.lookups, nick)
}

func (bot *Settings) time(location string) (string, bool, error) {
	bot.irc.Info("Querying location: " + location)

	res, fetched, err := nominatimFetch(bot.Email, bot.Nominatim, "", "", location, nominatimMaxWait)
	if err != nil {
		bot.irc.Warn("Nominatim error: " + err.Error())
		return "", fetched, err
	}
	if len(res) == 0 {
		return "", fetched, errNoPlace
	}
	p := tz.Point{
		Lat: res[0].Lat,
		Lon: res[0].Lon,
	}
	tzid, err := tz.GetZone(p)
	if err != nil {
		return "", fetched, errNoZone
	}
	zone, err := time.LoadLocation(tzid[0])
	if err != nil {
		return "", fetched, errNoZone
	}
	address := res[0].DisplayName
	msg := fmt.Sprintf("Time in %s is %s", address, now().In(zone).Format("Mon Jan 2 15:04:05 -0700 MST 2006"))
	return msg, fetched, nil
}

func (bot *Settings) newYear(location string) (string, bool, error) {
	bot.irc.Info("Querying location: " + location)
	res, fetched, err := nominatimFetch(bot.Email, bot.Nominatim, "", "", location, nominatimMaxWait)
	if err != nil {
		bot.irc.Warn("Nominatim error: " + err.Error())
		return "", fetched, err
	}
	if len(res) == 0 {
		return "", fetched, errNoPlace
	}
	p := tz.Point{
		Lat: res[0].Lat,
		Lon: res[0].Lon,
	}
	tzid, err := tz.GetZone(p)
	if err != nil {
		return "", fetched, errNoZone
	}
	zone, err := time.LoadLocation(tzid[0])
	if err != nil {
		return "", fetched, errNoZone
	}
	target := bot.snapshot().target
	offset := zoneOffset(target, zone)
	address := res[0].DisplayName
	if now().UTC().Add(offset).Before(target) {
		hdur := humanDur(target.Sub(now().UTC().Add(offset)))
		const newYearFutureMsg = "New Year in %s will happen in %s"
		return fmt.Sprintf(newYearFutureMsg, address, hdur), fetched, nil
	}
	hdur := humanDur(now().UTC().Add(offset).Sub(target))
	const newYearPastMsg = "New Year in %s happened %s ago"
	return fmt.Sprintf(newYearPastMsg, address, hdur), fetched, nil
}

func (bot *Settings) newYearInTZ(tzAbbr string) (msg string, err error) {
	tzAbbr = strings.ToUpper(tzAbbr)
	var offset int
	var ok bool
	if offset, ok = tzAbbrs[tzAbbr]; !ok {
		offset, err = parseUTC(tzAbbr)
		if err != nil {
			return "", err
		}
	}

	target := bot.snapshot().target
	offsetdur := time.Duration(offset) * time.Second
	t := now()
	if t.UTC().Add(offsetdur).Before(target) {
		hdur := humanDur(target.Sub(t.UTC().Add(offsetdur)))
		const newYearFutureMsg = "New Year in %s will happen in %s"
		return fmt.Sprintf(newYearFutureMsg, tzAbbr, hdur), nil
	}

	hdur := humanDur(t.UTC().Add(offsetdur).Sub(target))
	const newYearPastMsg = "New Year in %s happened %s ago"
	return fmt.Sprintf(newYearPastMsg, tzAbbr, hdur), nil
}

func timeInTZ(tzAbbr string) (msg string, err error) {
	tzAbbr = strings.ToUpper(tzAbbr)
	var offset int
	var ok bool
	if offset, ok = tzAbbrs[tzAbbr]; !ok {
		offset, err = parseUTC(tzAbbr)
		if err != nil {
			return "", err
		}
	}
	t := now()
	msg = fmt.Sprintf("Time in %s is %s", tzAbbr, t.In(time.FixedZone(tzAbbr, offset)).Format("Mon Jan 2 15:04:05 -0700 MST 2006"))
	return msg, nil
}

// isErrorNumeric reports whether command is an error reply, 400 to 599
func isErrorNumeric(command string) bool {
	if len(command) != 3 || (command[0] != '4' && command[0] != '5') {
		return false
	}
	return command[1] >= '0' && command[1] <= '9' && command[2] >= '0' && command[2] <= '9'
}

// isOnConnectError reports whether the error reply m is about one of the
// on-connect commands: it names the command, like 421 NICKSERV, or the
// nick a message went to, like 401 NickServ. Every 440, services down,
// is: the bot sends nothing else that goes to services. Errors about
// the bot's channels are logged as such
func (bot *Settings) isOnConnectError(m *kitty.Message) bool {
	if len(bot.OnConnect) == 0 || bot.isChannel(m.Param(1)) {
		return false
	}
	if m.Command == "440" {
		return true
	}
	for _, cmd := range bot.OnConnect {
		name, rest, _ := strings.Cut(cmd, " ")
		switch strings.ToUpper(name) {
		case "PRIVMSG", "NOTICE", "SQUERY":
			// the target, the bot sends the command itself all the time
			name, _, _ = strings.Cut(rest, " ")
		}
		if name != "" && strings.EqualFold(name, m.Param(1)) {
			return true
		}
	}
	return false
}

// isChannel reports whether name is one of the bot's channels
func (bot *Settings) isChannel(name string) bool {
	for _, ch := range bot.channelNames() {
		if strings.EqualFold(ch, name) {
			return true
		}
	}
	return false
}
