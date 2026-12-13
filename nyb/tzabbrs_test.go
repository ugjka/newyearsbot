package nyb

import (
	"errors"
	"testing"
)

// An offset too big for a time.Duration is a parser error: the bot answers
// it with the error text instead of looking it up as a place
func TestParseUTCOutOfRange(t *testing.T) {
	const want = "parser error: value out of range"
	for _, in := range []string{
		"UTC+3000000",                 // too many hours
		"GMT-3000000",                 // too many hours
		"UTC+3000000:00",              // too many hours, with minutes
		"UTC+99999999999999999999",    // too big for an int64
		"UTC-99999999999999999999:00", // too big for an int64, with minutes
	} {
		_, err := parseUTC(in)
		if !errors.Is(err, ErrTZParser) || !errors.Is(err, ErrTZOutOfRange) {
			t.Errorf("parseUTC(%q): %v, want ErrTZOutOfRange and ErrTZParser", in, err)
			continue
		}
		if err.Error() != want {
			t.Errorf("parseUTC(%q): %q, want %q", in, err, want)
		}
	}
	// what the !time and !hny triggers check
	if _, err := timeInTZ("utc+3000000"); !errors.Is(err, ErrTZParser) {
		t.Errorf("timeInTZ: %v, want ErrTZParser", err)
	}
	bot := &Settings{}
	if _, err := bot.newYearInTZ("utc+3000000"); !errors.Is(err, ErrTZParser) {
		t.Errorf("newYearInTZ: %v, want ErrTZParser", err)
	}
}
