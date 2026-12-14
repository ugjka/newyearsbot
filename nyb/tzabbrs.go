package nyb

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"strconv"
	"strings"
	"time"
)

// source: https://timezonedb.com/download
//
//go:embed time_zone.csv
var tzCSV []byte

var tzAbbrs = parseZoneInfo(tzCSV, target)

func parseZoneInfo(data []byte, target time.Time) (abbrs map[string]int) {
	type zoneInfo struct {
		abbr   string
		offset int
	}
	type zoneMap map[string]zoneInfo
	zones := make(zoneMap)

	entries := bytes.Split(data, []byte{'\n'})
	var zoneName string
	var country2iso string
	var abbr string
	var unixTime int64
	var offsetSec int
	var dst bool
	for _, entry := range entries {
		entry = bytes.TrimSpace(entry)
		if len(entry) == 0 {
			continue
		}
		entry = bytes.ReplaceAll(entry, []byte{','}, []byte{' '})

		_, err := fmt.Sscanf(
			string(entry),
			"%s %s %s %d %d %t",
			&zoneName,
			&country2iso,
			&abbr,
			&unixTime,
			&offsetSec,
			&dst,
		)
		if errors.Is(err, io.EOF) {
			continue
		}
		if err != nil {
			log.Fatal("zone abbr parse", err)
		}

		abbr = strings.ToUpper(abbr)
		if unixTime <= target.Unix() {
			zones[zoneName] = zoneInfo{
				abbr:   abbr,
				offset: offsetSec,
			}
		}
	}

	counter := make(map[string]map[int]int)
	for _, zone := range zones {
		if counter[zone.abbr] == nil {
			counter[zone.abbr] = make(map[int]int)
		}
		counter[zone.abbr][zone.offset]++
	}

	abbrs = make(map[string]int)
	var max int
	for abbr, offsets := range counter {
		max = 0
		for offset, count := range offsets {
			// on a tie pick the smaller offset, so the result
			// doesn't depend on map iteration order
			if count > max || (count == max && offset < abbrs[abbr]) {
				max = count
				abbrs[abbr] = offset
			}
		}
	}
	abbrs["UTC"] = 0
	abbrs["Z"] = 0
	// military zones: Alpha (A) = UTC+1 ... Mike (M) = UTC+12 (J is skipped),
	// November (N) = UTC-1 ... Yankee (Y) = UTC-12
	milpos := []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "K", "L", "M"}
	milneg := []string{"N", "O", "P", "Q", "R", "S", "T", "U", "V", "W", "X", "Y"}
	for i := 1; i <= 12; i++ {
		abbrs[milpos[i-1]] = i * 3600
		abbrs[milneg[i-1]] = -i * 3600
	}
	tzCSV = nil
	return abbrs
}

var ErrTZParser = errors.New("parser error")

// ErrTZOutOfRange is a parser error too, it wraps ErrTZParser: go.mod
// says go 1.18, and before Go 1.20 fmt.Errorf wraps only one %w
var ErrTZOutOfRange = fmt.Errorf("%w: value out of range", ErrTZParser)

func parseUTC(in string) (int, error) {
	var offset int64
	formats := []string{
		"UTC+%d:%d",
		"UTC-%d:%d",
		"GMT+%d:%d",
		"GMT-%d:%d",
	}
	for i := range formats {
		var hours int64
		var minutes int64
		rest := strings.NewReader(in)
		_, err := fmt.Fscanf(rest, formats[i], &hours, &minutes)
		if err == nil && rest.Len() > 0 {
			// text after the offset, the bot would repeat it
			return 0, fmt.Errorf("%w: invalid format", ErrTZParser)
		}
		if err == nil {
			if hours < 0 || minutes < 0 || minutes > 59 {
				return 0, fmt.Errorf("%w: invalid format", ErrTZParser)
			}
			if hours >= math.MaxInt64/int64(time.Second)/3600 {
				return 0, ErrTZOutOfRange
			}
			if i%2 == 0 {
				offset += hours * 3600
				offset += minutes * 60
				if offset < 0 {
					return 0, fmt.Errorf("%w: overflow", ErrTZParser)
				}
			} else {
				offset -= hours * 3600
				offset -= minutes * 60
				if offset > 0 {
					return 0, fmt.Errorf("%w: underflow", ErrTZParser)
				}
			}
			if i > 1 {
				offset = -offset
			}
			return int(offset), nil
		}
		if errors.Is(err, strconv.ErrRange) {
			return 0, ErrTZOutOfRange
		}
	}
	formatsShort := []string{
		"UTC+%d",
		"UTC-%d",
		"GMT+%d",
		"GMT-%d",
	}
	for i := range formatsShort {
		var hours int64
		rest := strings.NewReader(in)
		_, err := fmt.Fscanf(rest, formatsShort[i], &hours)
		if err == nil && rest.Len() > 0 {
			// text after the offset, the bot would repeat it
			return 0, fmt.Errorf("%w: invalid format", ErrTZParser)
		}
		if err == nil {
			if hours < 0 {
				return 0, fmt.Errorf("%w: invalid format", ErrTZParser)
			}
			if hours >= math.MaxInt64/int64(time.Second)/3600 {
				return 0, ErrTZOutOfRange
			}
			if i%2 == 0 {
				offset += hours * 3600
				if offset < 0 {
					return 0, fmt.Errorf("%w: overflow", ErrTZParser)
				}
			} else {
				offset -= hours * 3600
				if offset > 0 {
					return 0, fmt.Errorf("%w: underflow", ErrTZParser)
				}
			}
			if i > 1 {
				offset = -offset
			}
			return int(offset), nil
		}
		if errors.Is(err, strconv.ErrRange) {
			return 0, ErrTZOutOfRange
		}
	}
	return 0, fmt.Errorf("zone not found")
}
