package nyb

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestIrcChans(t *testing.T) {
	var ch Channels
	cases := "#test1 #test2 #test3"
	if err := ch.Set(cases); err != nil {
		t.Error(err)
	}
	if !(ch.String() == fmt.Sprintf("%v", ch)) {
		t.Error("channels string doesn't match")
	}
	if err := ch.Set("already set"); err == nil {
		t.Error("did not catch already set")
	}
}

func TestNominatimUnmarshal(t *testing.T) {
	type Re struct {
		Lat         string
		Lon         string
		DisplayName string `json:"Display_name"`
	}
	type Res []Re
	v := make(Res, 0)
	v = append(v, Re{
		Lat:         "fail",
		Lon:         "1.00",
		DisplayName: "test",
	})
	//Lat fail
	data, err := json.Marshal(v)
	if err != nil {
		t.Error("could not marshal the test case")
	}
	test := make(NominatimResults, 0)
	err = json.Unmarshal(data, &test)
	if err == nil {
		t.Error("lat did not fail")
	}
	//Lon fail
	v[0].Lat = "1.00"
	v[0].Lon = "fail"
	data, err = json.Marshal(v)
	if err != nil {
		t.Error("could not marshal the test case")
	}
	test = make(NominatimResults, 0)
	err = json.Unmarshal(data, &test)
	if err == nil {
		t.Error("lon did not fail")
	}
}

// resetNominatimLimiter clears the Nominatim rate limiter and backoff
// before a test and again after it, so tests don't see each other's pauses
func resetNominatimLimiter(t *testing.T) {
	reset := func() {
		nominatim.limitMu.Lock()
		defer nominatim.limitMu.Unlock()
		nominatim.last = time.Time{}
		nominatim.failures = 0
		nominatim.failedAt = time.Time{}
		nominatim.pausedUntil = time.Time{}
	}
	reset()
	t.Cleanup(reset)
}

func nominatimBackoffState() (failures int, left time.Duration) {
	nominatim.limitMu.Lock()
	defer nominatim.limitMu.Unlock()
	return nominatim.failures, time.Until(nominatim.pausedUntil)
}

// Results of requests that were on their way when the last failure was
// counted neither count as another failure nor end the run of failures
func TestNominatimStaleResults(t *testing.T) {
	resetNominatimLimiter(t)
	old := time.Now().Add(-time.Minute) // sent before any failure below
	// sent after the last failure counted
	fresh := func() time.Time { return nominatim.failedAt.Add(time.Millisecond) }
	check := func(step string, pause, wantPause time.Duration, wantFailures int) {
		t.Helper()
		failures, _ := nominatimBackoffState()
		if pause != wantPause || failures != wantFailures {
			t.Fatalf("%s: pause %s, %d failures in a row, want %s and %d",
				step, pause, failures, wantPause, wantFailures)
		}
	}

	check("first failure", nominatimFailed(time.Now(), 0), nominatimBackoffStart, 1)
	if !nominatimPaused() {
		t.Fatal("lookups not paused after a failure")
	}
	check("stale failure", nominatimFailed(old, 0), nominatimBackoffStart, 1)
	nominatimOK(old)
	if failures, _ := nominatimBackoffState(); failures != 1 {
		t.Fatalf("stale success left %d failures in a row, want 1", failures)
	}
	check("second failure", nominatimFailed(fresh(), 0), 2*nominatimBackoffStart, 2)

	// the server's Retry-After still counts from a stale failure, capped
	check("stale Retry-After", nominatimFailed(old, 90*time.Second), 90*time.Second, 2)
	nominatim.limitMu.Lock()
	gap := nominatim.pausedUntil.Sub(nominatim.last)
	nominatim.limitMu.Unlock()
	if gap != nominatimInterval {
		t.Errorf("next request slot is %s before the end of the pause, want %s", gap, nominatimInterval)
	}
	check("stale long Retry-After", nominatimFailed(old, time.Hour), nominatimMaxBackoff, 2)

	nominatimOK(fresh())
	if failures, _ := nominatimBackoffState(); failures != 0 {
		t.Errorf("success after the failures left %d failures in a row", failures)
	}
}

// Requests on their way together that fail together are one failure,
// not one more each that doubles the pause every time
func TestNominatimInFlightFailures(t *testing.T) {
	resetNominatimLimiter(t)
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-release
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()

	errs := make(chan error, 2)
	for _, q := range []string{"in flight a", "in flight b"} {
		go func(q string) {
			_, _, err := nominatimFetch("", srv.URL, "", "", q, time.Minute)
			errs <- err
		}(q)
	}
	// the second request goes out nominatimInterval after the first
	for i := 0; i < 2; i++ {
		select {
		case <-arrived:
		case <-time.After(nominatimInterval + 5*time.Second):
			t.Fatalf("%d of 2 requests reached the server", i)
		}
	}
	close(release)
	released = true
	for i := 0; i < 2; i++ {
		if err := <-errs; err == nil {
			t.Fatal("no error for a 503")
		}
	}
	failures, left := nominatimBackoffState()
	if failures != 1 {
		t.Errorf("%d failures in a row, want 1", failures)
	}
	if left <= 0 || left > nominatimBackoffStart {
		t.Errorf("%s of pause left, want at most %s", left, nominatimBackoffStart)
	}
}
