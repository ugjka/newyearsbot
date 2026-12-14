# NewYearsBot

## Intro

New Year's Eve IRC party bot

Posts New Years for each timezone when they happen

![screenshot](botoutput.png)

## Bot's commands

- `!next` upcoming new year
- `!previous` previous new year
- `!remaining` number of remaining timezones
- `!hny <location>` get new year status for location
- `!time <location>` get the current time in a location
- `!time` UTC
- `!help` show help
- `!source` link to the bot's source code

The command prefix `!` can be changed using the -prefix flag

## Pro-tip

- make sure your system's time is synchronized with NTP

## Installation

### Releases

Arch linux PKGBUILD in archlinux folder

Prebuilt Linux binaries are available on the releases [page](https://github.com/ugjka/newyearsbot/releases)

### Using make

You need to have make, go, go-tools

Build with `make`

Install with `make install`

Uninstall with `make uninstall`

Clean up with `make clean`

## Usage

```
[ugjka@ugjka-pc newyearsbot]$ ./newyearsbot -h

New Year's Eve IRC party bot
Announces new years as they happen in each timezone

CMD Options:
[mandatory]
-channels       comma separated list of channels eg. "#test, #test2"
                channel key can be specifed after ":" e.g #channelname:channelkey
-nick           irc nick
-email          nominatim email

[optional]
-password       irc server password
-saslnick       sasl username
-saslpass       sasl password
-onconnect      raw irc command to send before joining the channels, can be repeated
                e.g. "PRIVMSG NickServ :identify nick password"
-server         irc server (default: irc.libera.chat:6697)
-prefix         command prefix (default: !)
-nossl          disable ssl for irc
-nocheck        disable ssl verification (e.g. self signed ssl)
-nominatim      nominatim server (default: https://nominatim.openstreetmap.org)
-nolimit        disable flood kick protection
-colors         enable irc colors
-bind           bind to host address
-debug          debug irc traffic
-yaml           yaml config file
```

### Specifying channel key

-channels "#channelname:channelkey, #channelname2:channelkey2"

### Logging in without SASL

On a network without SASL the bot can log in with NickServ when it connects, before it joins its channels:

-onconnect "PRIVMSG NickServ :identify nick password"

The commands are raw IRC, not client commands: `/nickserv login nick password` is `PRIVMSG NickServ :login nick password`, or `NICKSERV login nick password` on most servers. Name the nick in the login: after a reconnect the bot can come back as `nick_` while its old connection still holds its nick, and `identify password` alone would log in `nick_`. Give -onconnect more than once to send more commands, they go out in order. The bot waits a second after each one, so NickServ has time to log it in before it joins. If the server refuses one, say it doesn't know NICKSERV or NickServ isn't there, the bot logs a warning. With -debug they're logged as `PRIVMSG <redacted>`

### Yaml config file

See example config: [settings.yaml](settings.yaml)

Useful if you wanna run multiple bot instances across different IRC hosts
