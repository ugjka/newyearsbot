// Interactive utility for querying location info
// Reads lines from stdin prints to stdout
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/ugjka/go-tz/v2"
	"github.com/ugjka/newyearsbot/nyb"
)

var email *string
var nominatim *string
var ext *string

// Set target year
var target = func() time.Time {
	tmp := time.Now().UTC()
	if tmp.Month() == time.January && tmp.Day() < 2 {
		return time.Date(tmp.Year(), time.January, 1, 0, 0, 0, 0, time.UTC)
	}
	return time.Date(tmp.Year()+1, time.January, 1, 0, 0, 0, 0, time.UTC)
}()

func main() {
	ext = flag.String("ext", "", "external geojson")
	email = flag.String("email", "", "nominatim email")
	nominatim = flag.String("nominatim", "https://nominatim.openstreetmap.org", "nominatim server")
	flag.Parse()
	if *email == "" {
		fmt.Fprintf(os.Stderr, "%s", "provide email with -email flag\n")
		return
	}
	if *ext != "" {
		f, err := os.OpenFile(*ext, os.O_RDONLY, 0655)
		if err != nil {
			panic(err)
		}
		tz.LoadGeoJSON(f)
	}
	if err := run(os.Stdin, os.Stdout, locationInfo); err != nil {
		fmt.Fprintln(os.Stderr, "reading stdin:", err)
		os.Exit(1)
	}
}

// run looks up every line from in and prints the results to out.
// It returns the error that stopped it reading in, if any
func run(in io.Reader, out io.Writer, lookup func(string) (string, error)) error {
	scanner := bufio.NewScanner(in)
	for scanner.Scan() {
		result, err := lookup(scanner.Text())
		if err == nil {
			fmt.Fprintf(out, "%s\n", result)
		} else {
			fmt.Fprintf(out, "%s, Error: %s\n", scanner.Text(), err)
		}
	}
	return scanner.Err()
}

func locationInfo(location string) (string, error) {
	mapj, err := nyb.NominatimFetcher(*email, *nominatim, location)
	if err != nil {
		return "", err
	}

	if len(mapj) == 0 {
		return "", errors.New("status not OK")
	}
	point := tz.Point{
		Lat: mapj[0].Lat,
		Lon: mapj[0].Lon,
	}
	now := time.Now()
	tzid, err := tz.GetZone(point)
	lookup := time.Since(now)
	if err != nil {
		return "", err
	}
	zone, err := time.LoadLocation(tzid[0])
	if err != nil {
		return "", err
	}
	offset := zoneOffset(target, zone)
	return fmt.Sprintf("%s, Offset %v, zone: %s, time now: %s, tz dur %s", mapj[0].DisplayName, float64(offset)/60/60, zone, time.Now().In(zone), lookup), nil
}

func zoneOffset(target time.Time, zone *time.Location) int {
	_, offset := time.Date(target.Year(), target.Month(), target.Day(),
		target.Hour(), target.Minute(), target.Second(),
		target.Nanosecond(), zone).Zone()
	return offset
}
