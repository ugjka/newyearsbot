// New Year's Eve IRC party bot
package main

import (
	"crypto/tls"
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/badoux/checkmail"
	"github.com/fatih/color"
	"github.com/ugjka/newyearsbot/nyb"
	log "gopkg.in/inconshreveable/log15.v2"
	"gopkg.in/yaml.v3"
)

const usage = `
New Year's Eve IRC party bot
Announces new years as they happen in each timezone

CMD Options:
[mandatory]
-channels	comma separated list of channels eg. "#test, #test2"
		channel key can be specifed after ":" e.g #channelname:channelkey
-nick		irc nick
-email		nominatim email

[optional]
-password	irc server password
-saslnick	sasl username
-saslpass	sasl password
-onconnect	raw irc command to send before joining the channels, can be repeated
		e.g. "PRIVMSG NickServ :identify nick password"
-server		irc server (default: irc.libera.chat:6697)
-prefix		command prefix (default: !)
-nossl		disable ssl for irc
-nocheck	disable ssl verification (e.g. self signed ssl)
-nominatim	nominatim server (default: https://nominatim.openstreetmap.org)
-nolimit	disable flood kick protection
-colors		enable irc colors
-bind		bind to host address
-debug		debug irc traffic
-yaml		yaml config file

`
const SET_NOMINATIM_SERVER = "https://nominatim.openstreetmap.org"
const SET_LIBERA_SERVER = "irc.libera.chat:6697"
const SET_PREFIX = "!"

func main() {
	var channels nyb.Channels
	var onConnect commands

	// Mandatory
	flag.Var(&channels, "channels", "comma separated list of channels")
	nick := flag.String("nick", "", "irc nick")
	email := flag.String("email", "", "nominatim email")
	// Optional
	password := flag.String("password", "", "irc server password")
	saslNick := flag.String("saslnick", "", "sasl username")
	saslPass := flag.String("saslpass", "", "sasl password")
	flag.Var(&onConnect, "onconnect", "raw irc command to send before joining the channels")
	server := flag.String("server", SET_LIBERA_SERVER, "irc server")
	prefix := flag.String("prefix", SET_PREFIX, "command prefix")
	nossl := flag.Bool("nossl", false, "disable ssl for irc")
	nocheck := flag.Bool("nocheck", false, "disable ssl verification (e.g. self signed ssl)")
	nominatim := flag.String("nominatim", SET_NOMINATIM_SERVER, "nominatim server")
	nolimit := flag.Bool("nolimit", false, "disable limit bot replies.")
	colors := flag.Bool("colors", false, "enable irc colors")
	debug := flag.Bool("debug", false, "debug irc traffic")
	bind := flag.String("bind", "", "bind to host address")
	configYAML := flag.String("yaml", "", "use yaml settings file")

	green := color.New(color.FgGreen)
	flag.Usage = func() {
		green.Fprint(os.Stderr, usage)
	}
	flag.Parse()

	c := config{
		{
			Nick:      *nick,
			Channels:  channels,
			Server:    *server,
			NoSSL:     *nossl,
			NoCheck:   *nocheck,
			Password:  *password,
			SaslNick:  *saslNick,
			SaslPass:  *saslPass,
			OnConnect: onConnect,
			Prefix:    *prefix,
			Email:     *email,
			Nominatim: *nominatim,
			NoLimit:   *nolimit,
			Colors:    *colors,
			Debug:     *debug,
			Bind:      *bind,
		},
	}

	red := color.New(color.FgHiRed)

	if *configYAML != "" {
		data, err := os.ReadFile(*configYAML)
		if err != nil {
			red.Fprintln(os.Stderr, "yaml file: ", err)
			os.Exit(1)
		}
		c = config{}
		err = yaml.Unmarshal(data, &c)
		if err != nil {
			red.Fprintln(os.Stderr, "yaml file: ", err)
			os.Exit(1)
		}
		for i := range c {
			if c[i].Nominatim == "" {
				c[i].Nominatim = SET_NOMINATIM_SERVER
			}
			if c[i].Server == "" {
				c[i].Server = SET_LIBERA_SERVER
			}
			if c[i].Prefix == "" {
				c[i].Prefix = SET_PREFIX
			}
		}
	}

	err := check(c)
	if err != nil {
		red.Fprintln(os.Stderr, err)
		if *configYAML == "" {
			flag.Usage()
		}
		os.Exit(1)
	}
	var bots []*nyb.Settings
	for _, c := range c {
		customDial, customTLSDial, err := dialers(c.Bind, c.NoCheck, dialTimeout)
		if err != nil {
			fmt.Fprintln(os.Stderr, "BINDHOST:", err)
			os.Exit(1)
		}
		bots = append(bots,
			nyb.New(
				&nyb.Settings{
					Nick:      c.Nick,
					Channels:  c.Channels,
					Server:    c.Server,
					SSL:       !c.NoSSL,
					Password:  c.Password,
					SaslNick:  c.SaslNick,
					SaslPass:  c.SaslPass,
					OnConnect: c.OnConnect,
					Prefix:    c.Prefix,
					Email:     c.Email,
					Nominatim: c.Nominatim,
					Limit:     !c.NoLimit,
					Colors:    c.Colors,
					Dial:      customDial,
					TLSDial:   customTLSDial,
				},
			),
		)
	}

	for i, bot := range bots {
		if c[i].Debug {
			bot.LogLvl(log.LvlDebug)
		} else {
			bot.LogLvl(log.LvlInfo)
		}
		go bot.Start()
	}
	select {}
}

type config []struct {
	Nick      string
	Channels  []string
	Server    string
	NoSSL     bool
	NoCheck   bool
	Password  string
	SaslNick  string
	SaslPass  string
	OnConnect []string
	Prefix    string
	Email     string
	Nominatim string
	NoLimit   bool
	Colors    bool
	Debug     bool
	Bind      string
}

func check(c config) error {
	if len(c) == 0 {
		return fmt.Errorf("empty or misconfigured yaml")
	}

	for _, c := range c {

		// Check mandatory inputs
		if len(c.Channels) == 0 {
			return fmt.Errorf("error: no channels defined")
		}
		channelReg := regexp.MustCompile(`^([#&][^\x07\x2C\s]{0,200})$`)
		for i, ch := range c.Channels {
			if !channelReg.MatchString(ch) {
				return fmt.Errorf("error: invalid channel name: %s", ch)
			}
			// a channel listed twice, in other case or with another
			// key, would get every announcement twice. The error
			// doesn't show the key
			name, _, _ := strings.Cut(ch, ":")
			for _, other := range c.Channels[:i] {
				otherName, _, _ := strings.Cut(other, ":")
				if strings.EqualFold(name, otherName) {
					return fmt.Errorf("error: channel %s is listed more than once", name)
				}
			}
		}
		if c.Nick == "" {
			return fmt.Errorf("error: no nick defined")
		}
		if len(c.Nick) > 16 {
			return fmt.Errorf("error: nick too long")
		}
		if c.Email == "" {
			return fmt.Errorf("error: no email provided")
		}
		if err := checkmail.ValidateFormat(c.Email); err != nil {
			return fmt.Errorf("error: invalid email address")
		}
		// Check optional inputs
		// the bot uses SASL only with a password,
		// it would connect without it and say nothing
		if c.SaslNick != "" && c.SaslPass == "" {
			return fmt.Errorf("error: saslnick given without saslpass")
		}
		if c.Server == "" {
			return fmt.Errorf("error: no irc server defined")
		}
		serverReg := regexp.MustCompile(`^\S+:\d+$`)
		if !serverReg.MatchString(c.Server) {
			return fmt.Errorf("error: invalid irc server address")
		}
		if err := checkPrefix(c.Prefix); err != nil {
			return err
		}
		if err := checkNominatim(c.Nominatim); err != nil {
			return err
		}
		for _, cmd := range c.OnConnect {
			if err := checkCommand(cmd); err != nil {
				return err
			}
		}
	}
	return nil
}

// commands is a flag that can be given more than once,
// each use adds a command
type commands []string

func (c *commands) String() string {
	return fmt.Sprint(*c)
}

// Set satisfies the flag Interface
func (c *commands) Set(value string) error {
	*c = append(*c, value)
	return nil
}

// checkCommand makes sure an on-connect command is one raw IRC line, like
// "PRIVMSG NickServ :identify nick password", and not one in client syntax,
// like "/msg NickServ identify nick password": the server would refuse that
// as an unknown command, and the bot would join without having logged in.
// kittybot would send only the first line of more than one.
// The errors don't show the command, it may have a password in it
func checkCommand(cmd string) error {
	if strings.ContainsAny(cmd, "\r\n\x00") {
		return fmt.Errorf("error: an onconnect command must be one line")
	}
	name, _, _ := strings.Cut(cmd, " ")
	if !regexp.MustCompile(`^[A-Za-z]+$`).MatchString(name) {
		return fmt.Errorf("error: onconnect command %q is not an irc command, "+
			"give raw irc like \"PRIVMSG NickServ :identify nick password\"", name)
	}
	return nil
}

// checkPrefix makes sure the prefix is non-alphanumeric in any script
// and that commands with it can match: messages are lowercased and
// their whitespace squeezed before they are matched against the prefix
func checkPrefix(prefix string) error {
	if prefix == "" {
		return fmt.Errorf("error: no command prefix defined")
	}
	if !utf8.ValidString(prefix) {
		return fmt.Errorf("error: prefix is not valid UTF-8")
	}
	for _, r := range prefix {
		if unicode.IsSpace(r) {
			return fmt.Errorf("error: prefix must not contain spaces")
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			return fmt.Errorf("error: prefix must be non-alphanumeric")
		}
	}
	// some symbols have a lowercase form too, like Ⓐ and Ⅻ
	if strings.ToLower(prefix) != prefix {
		return fmt.Errorf("error: prefix must be non-alphanumeric")
	}
	return nil
}

// checkNominatim makes sure requests can be sent to the Nominatim server:
// the bot adds "/search?" and the query to it, so it must be an http or
// https URL with a host, and without a query or fragment of its own
func checkNominatim(server string) error {
	if server == "" {
		return fmt.Errorf("error: no nominatim server provided")
	}
	u, err := url.Parse(server)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("error: nominatim server must be an http or https URL, like %s", SET_NOMINATIM_SERVER)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return fmt.Errorf("error: nominatim server URL must not have a query or fragment")
	}
	return nil
}

// dialTimeout is how long connecting to the IRC server
// may take, the TLS handshake included
const dialTimeout = 30 * time.Second

// dialers returns the dial functions for a bot. With bind it connects from
// that address, with noCheck it doesn't verify the server's certificate.
// kittybot puts no time limit on dial functions it is given, so these
// time out on every path: a server that never answers the TLS handshake
// would otherwise keep the bot waiting forever, never reconnecting
func dialers(bind string, noCheck bool, timeout time.Duration) (nyb.DialFunc, nyb.TLSDialFunc, error) {
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
	}
	if bind != "" {
		localAddr, err := net.ResolveIPAddr("ip", bind)
		if err != nil {
			return nil, nil, err
		}
		// resolve the server on every dial, try all of its addresses
		// that match the bind address family
		dialer.LocalAddr = &net.TCPAddr{IP: localAddr.IP}
	}
	tlsSettings := &tls.Config{InsecureSkipVerify: noCheck}
	// the timeout covers the connection and the TLS handshake together
	tlsDial := func(network string, addr string, _ *tls.Config) (*tls.Conn, error) {
		return tls.DialWithDialer(dialer, network, addr, tlsSettings)
	}
	return dialer.Dial, tlsDial, nil
}
