//go:build windows || plan9

package main

// Place lookups need the IANA time zone database. Windows and Plan 9 have
// none Go can read, so their builds embed Go's copy. Everywhere else the
// bot uses the system's
import _ "time/tzdata"
