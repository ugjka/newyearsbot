package main

import (
	"strings"
	"testing"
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

func TestCheckUsesCheckPrefix(t *testing.T) {
	conf := config{{
		Nick:      "nybot",
		Channels:  []string{"#test"},
		Server:    "irc.example.org:6697",
		Email:     "bot@example.org",
		Prefix:    "!",
		Nominatim: "https://nominatim.example.org",
	}}
	if err := check(conf); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	conf[0].Prefix = "É"
	if err := check(conf); err == nil {
		t.Fatal("config with prefix É accepted")
	}
}
