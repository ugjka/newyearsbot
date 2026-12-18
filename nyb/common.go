package nyb

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

var userAgent = fmt.Sprintf("NYE IRC party bot, v%d: https://github.com/ugjka/newyearsbot", now().Year()+1)

// TZ holds time zone data
type TZ struct {
	Countries []Country `json:"countries"`
	Offset    float64   `json:"offset"`
}

type Country struct {
	Name   string   `json:"name"`
	Cities []string `json:"cities"`
}

func (t TZ) String() (x string) {
	for i, country := range t.Countries {
		x += country.Name
		for i, city := range country.Cities {
			if i == 0 {
				x += " ("
			}
			x += city
			if i < len(country.Cities)-1 {
				x += ", "
			}
			if i == len(country.Cities)-1 {
				x += ")"
			}
		}
		if i < len(t.Countries)-1 {
			x += ", "
		}
	}
	return
}

func (t TZ) Format(max int, color bool) (x string) {
	var prev int
	var total int = max
	for i, country := range t.Countries {
		prev = len(x)
		if color {
			x += fmt.Sprintf("\x02%s\x0f", country.Name)
		} else {
			x += country.Name
		}
		//x += country.Name
		for i, city := range country.Cities {
			if i == 0 {
				x += " ("
			}
			x += city
			if i < len(country.Cities)-1 {
				x += ", "
			}
			if i == len(country.Cities)-1 {
				x += ")"
			}
		}
		if i < len(t.Countries)-1 {
			x += ", "
		}
		if len(x) > total && prev > 0 {
			x = x[:prev-1] + "\n" + x[prev:]
			total += max
		}
	}
	return x
}

// TZS is a slice of timezones
type TZS []TZ

func (t TZS) Len() int {
	return len(t)
}

func (t TZS) Swap(i, j int) {
	t[i], t[j] = t[j], t[i]
}

func (t TZS) Less(i, j int) bool {
	return t[i].Offset < t[j].Offset
}

func (t TZS) Exists(offset float64, country, city string) bool {
	for _, tz := range t {
		if tz.Offset == offset {
			for _, c := range tz.Countries {
				if c.Name == country {
					if city == "" {
						return true
					}
					for _, cit := range c.Cities {
						if cit == city {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

func (t TZS) Insert(offset float64, country, city string) TZS {
	for i, tz := range t {
		if tz.Offset == offset {
			for j, c := range tz.Countries {
				if c.Name == country {
					t[i].Countries[j].Cities = append(t[i].Countries[j].Cities, city)
					return t
				}
			}
			if country == city || city == "" {
				t[i].Countries = append(t[i].Countries, Country{
					Name:   country,
					Cities: []string{},
				})
				return t
			}
			t[i].Countries = append(t[i].Countries, Country{
				Name:   country,
				Cities: []string{city},
			})
			return t
		}
	}
	if country == city || city == "" {
		t = append(t, TZ{
			Offset: offset,
			Countries: []Country{
				{
					Name:   country,
					Cities: []string{},
				},
			},
		})
		return t
	}
	t = append(t, TZ{
		Offset: offset,
		Countries: []Country{
			{
				Name:   country,
				Cities: []string{city},
			},
		},
	})
	return t
}

// Channels is a flag that parses a list of IRC channels
type Channels []string

func (i *Channels) String() string {
	return fmt.Sprint(*i)
}

// Set satisfies the flag Interface
func (i *Channels) Set(value string) error {
	if len(*i) > 0 {
		return errors.New("channel flag already set")
	}
	for _, dt := range strings.Split(value, ",") {
		*i = append(*i, strings.TrimSpace(dt))
	}
	return nil
}

// Timer struct
type Timer struct {
	C      chan bool
	Target time.Time
	stop   chan bool
	ticker *time.Ticker
}

// NewTimer returns a ticker based timer.
// We need this to take into account time taken in suspend, hibernation or if system time is changed.
func NewTimer(dur time.Duration) *Timer {
	t := &Timer{}
	t.C = make(chan bool)
	t.stop = make(chan bool)
	t.Target = now().UTC().Add(dur)
	t.ticker = time.NewTicker(time.Millisecond * 100)
	go func(t *Timer) {
		defer t.ticker.Stop()
		for range t.ticker.C {
			select {
			case <-t.stop:
				return
			default:
				if now().UTC().After(t.Target) {
					close(t.C)
					return
				}
			}
		}
	}(t)
	return t
}

// Stop stops the timer
func (t *Timer) Stop() {
	select {
	case <-t.stop:
		return
	default:
		close(t.stop)
	}
}

// NominatimResult ...
type NominatimResult struct {
	Lat         float64
	Lon         float64
	DisplayName string `json:"Display_name"`
}

// NominatimResults ...
type NominatimResults []NominatimResult

// UnmarshalJSON ...
func (n *NominatimResult) UnmarshalJSON(data []byte) (err error) {
	v := struct {
		Lat         string
		Lon         string
		DisplayName string `json:"Display_name"`
	}{}
	err = json.Unmarshal(data, &v)
	if err != nil {
		return
	}
	n.Lat, err = strconv.ParseFloat(v.Lat, 64)
	if err != nil {
		return
	}
	n.Lon, err = strconv.ParseFloat(v.Lon, 64)
	if err != nil {
		return
	}
	n.DisplayName = v.DisplayName
	return
}

// Nominatim usage policy asks for no more than 1 request per second,
// we stay well under it
const nominatimInterval = 3 * time.Second

// nominatimMaxWait is the longest a bot query waits for its turn,
// with more queued up than that the bot says it's busy instead
const nominatimMaxWait = 20 * time.Second

var errNominatimBusy = errors.New("too many lookups right now, try again in a bit")

// When Nominatim refuses or fails a request all lookups pause,
// for nominatimBackoffStart after the first failure in a row,
// twice as long after every next one, at most nominatimMaxBackoff
const (
	nominatimBackoffStart = 10 * time.Second
	nominatimMaxBackoff   = 10 * time.Minute
)

// cache, client and rate limiter for NominatimFetcher
var nominatim = struct {
	cache map[string]NominatimResults
	sync.RWMutex
	http.Client
	limitMu sync.Mutex
	last    time.Time
	// failed requests in a row, the last one counted at failedAt,
	// lookups pause until pausedUntil
	failures    int
	failedAt    time.Time
	pausedUntil time.Time
}{
	cache:  make(map[string]NominatimResults),
	Client: http.Client{Timeout: 10 * time.Second},
}

// nominatimReserve takes the next free request slot, nominatimInterval
// after the one before, and returns how long to wait for it.
// With a deadline it takes none and returns errNominatimBusy
// if the slot is after the deadline
func nominatimReserve(deadline time.Time) (time.Duration, error) {
	nominatim.limitMu.Lock()
	defer nominatim.limitMu.Unlock()
	now := time.Now()
	slot := nominatim.last.Add(nominatimInterval)
	if slot.Before(now) {
		slot = now
	}
	if !deadline.IsZero() && slot.After(deadline) {
		return 0, errNominatimBusy
	}
	nominatim.last = slot
	return slot.Sub(now), nil
}

// nominatimPaused reports whether lookups are paused after a failure
func nominatimPaused() bool {
	nominatim.limitMu.Lock()
	defer nominatim.limitMu.Unlock()
	return time.Now().Before(nominatim.pausedUntil)
}

// staleResult reports whether a request sent at sent was already on its
// way when the last failure was counted, its result says nothing new.
// Call with limitMu held
func staleResult(sent time.Time) bool {
	return sent.Before(nominatim.failedAt)
}

// nominatimFailed pauses lookups after a refused or failed request
// sent at sent, longer with every failure in a row, or as long as the
// server asks with Retry-After, and returns how long the pause is.
// A request that was on its way when the last failure was counted
// failed in the same trouble, it doesn't count as one more
func nominatimFailed(sent time.Time, retryAfter time.Duration) time.Duration {
	nominatim.limitMu.Lock()
	defer nominatim.limitMu.Unlock()
	now := time.Now()
	var pause time.Duration
	if !staleResult(sent) {
		nominatim.failures++
		nominatim.failedAt = now
		pause = nominatimMaxBackoff
		if n := nominatim.failures - 1; n < 16 {
			pause = nominatimBackoffStart << n
		}
	}
	if retryAfter > pause {
		pause = retryAfter
	}
	if pause > nominatimMaxBackoff {
		pause = nominatimMaxBackoff
	}
	if until := now.Add(pause); until.After(nominatim.pausedUntil) {
		nominatim.pausedUntil = until
	}
	// the next slot is nominatimInterval after last
	if last := nominatim.pausedUntil.Add(-nominatimInterval); last.After(nominatim.last) {
		nominatim.last = last
	}
	return nominatim.pausedUntil.Sub(now).Round(time.Second)
}

// nominatimOK ends a run of failures, unless the request
// was on its way when the last failure was counted
func nominatimOK(sent time.Time) {
	nominatim.limitMu.Lock()
	defer nominatim.limitMu.Unlock()
	if !staleResult(sent) {
		nominatim.failures = 0
	}
}

// retryAfter reads a Retry-After header, in seconds or as a date
func retryAfter(h http.Header) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return time.Until(t)
	}
	return 0
}

func nominatimCached(url string) (NominatimResults, bool) {
	nominatim.RLock()
	defer nominatim.RUnlock()
	v, ok := nominatim.cache[url]
	return v, ok
}

func NominatimFetcher(email, server, query string) (res NominatimResults, err error) {
	return NominatimFetcherLong(email, server, "", "", query)
}

// NominatimFetcherLong makes Nominatim API request,
// waiting as long as it takes for its turn
func NominatimFetcherLong(email, server, country, city, query string) (NominatimResults, error) {
	res, _, err := nominatimFetch(email, server, country, city, query, 0)
	return res, err
}

// nominatimFetch makes Nominatim API request, waiting at most
// maxWait for its turn (no limit with 0) or errNominatimBusy.
// fetched is true if it sent a request, the query wasn't cached
func nominatimFetch(email, server, country, city, query string, maxWait time.Duration) (res NominatimResults, fetched bool, err error) {
	maps := url.Values{}
	if country != "" {
		maps.Add("country", country)
	}
	if city != "" {
		maps.Add("city", city)
	}
	if query != "" {
		maps.Add("q", query)
	}
	maps.Add("format", "json")
	maps.Add("accept-language", "en")
	maps.Add("limit", "1")
	maps.Add("email", email)
	url := server + "/search?" + maps.Encode()
	if v, ok := nominatimCached(url); ok {
		return v, false, nil
	}
	var deadline time.Time
	if maxWait > 0 {
		deadline = time.Now().Add(maxWait)
	}
	for {
		wait, err := nominatimReserve(deadline)
		if err != nil {
			return nil, false, err
		}
		time.Sleep(wait)
		// a request failed while we waited and our slot is in
		// the pause that followed, so wait for a new one
		if !nominatimPaused() {
			break
		}
	}
	// someone may have fetched the same query while we waited
	if v, ok := nominatimCached(url); ok {
		return v, false, nil
	}
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return
	}
	req.Header.Set("User-Agent", userAgent)
	fetched = true
	sent := time.Now()
	resp, err := nominatim.Do(req)
	if err != nil {
		pause := nominatimFailed(sent, 0)
		return nil, true, fmt.Errorf("%w, pausing lookups for %s", err, pause)
	}
	defer resp.Body.Close()
	switch code := resp.StatusCode; {
	case code == http.StatusTooManyRequests || code == http.StatusForbidden || code >= 500:
		// rate limited, blocked or the server is in trouble: back off
		pause := nominatimFailed(sent, retryAfter(resp.Header))
		return nil, true, fmt.Errorf("status: %d, pausing lookups for %s", code, pause)
	case code != http.StatusOK:
		return nil, true, fmt.Errorf("status: %d", code)
	}
	nominatimOK(sent)
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return
	}
	err = json.Unmarshal(data, &res)
	if err != nil {
		return
	}
	nominatim.Lock()
	nominatim.cache[url] = res
	nominatim.Unlock()
	return
}
