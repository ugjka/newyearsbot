package main

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func fakeLookup(location string) (string, error) {
	if location == "nowhere" {
		return "", errors.New("status not OK")
	}
	return "found " + location, nil
}

func TestRun(t *testing.T) {
	var out strings.Builder
	if err := run(strings.NewReader("riga\nnowhere\n"), &out, fakeLookup); err != nil {
		t.Fatal(err)
	}
	if want := "found riga\nnowhere, Error: status not OK\n"; out.String() != want {
		t.Errorf("printed %q, want %q", out.String(), want)
	}
}

// A read error stops run and comes back to main,
// instead of ending the tool as if the input was done
func TestRunReadError(t *testing.T) {
	broken := errors.New("broken pipe")
	cases := []struct {
		name string
		in   io.Reader
		want error
	}{
		{"read error", io.MultiReader(strings.NewReader("riga\n"), iotest.ErrReader(broken)), broken},
		{"line too long", strings.NewReader("riga\n" + strings.Repeat("x", bufio.MaxScanTokenSize) + "\n"), bufio.ErrTooLong},
	}
	for _, c := range cases {
		var out strings.Builder
		err := run(c.in, &out, fakeLookup)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
		if out.String() != "found riga\n" {
			t.Errorf("%s: printed %q, want the line before the error", c.name, out.String())
		}
	}
}
