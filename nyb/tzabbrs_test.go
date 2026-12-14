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

// Text after an offset makes it a malformed one: the bot would repeat
// the text in its answer. Offsets alone parse as before
func TestParseUTCTextAfterOffset(t *testing.T) {
	for _, in := range []string{
		"UTC+5 ALL YOUR BASE",
		"GMT+0 VISIT EXAMPLE.COM",
		"UTC+5FOO",
		"UTC-5:30 X",
		"UTC+5:30:00",
		"UTC+5:",
	} {
		got, err := parseUTC(in)
		if !errors.Is(err, ErrTZParser) || err.Error() != "parser error: invalid format" {
			t.Errorf("parseUTC(%q) = %d, %v, want parser error: invalid format", in, got, err)
		}
	}
	for in, want := range map[string]int{
		"UTC+5":    5 * 3600,
		"UTC-3:30": -(3*3600 + 30*60),
		"GMT+2":    -2 * 3600, // GMT's signs are reversed on purpose
		"GMT-5:30": 5*3600 + 30*60,
	} {
		if got, err := parseUTC(in); err != nil || got != want {
			t.Errorf("parseUTC(%q) = %d, %v, want %d", in, got, err, want)
		}
	}
}
