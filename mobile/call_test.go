package mobile

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestCallRefusesWhatIsNotARequest: a path the app built from the name or the
// identifier of something it received is an error, never the end of the app.
func TestCallRefusesWhatIsNotARequest(t *testing.T) {
	phone, _ := start(t, "phone", "127.0.0.1:0", nil)
	for _, r := range []struct{ method, path string }{
		{"GET", ""},
		{"GET", "status"},
		{"GET", "/folders/%zz"},
		{"GET", "/folders/a\nb"},
		{"GET", "/folders/a b"},
		{"GET", "/folders//docs"},
		{"POST", "/offered/a b/ignore"},
		{"POST", "/folders/a?b#c/rescan"},
		{"NOT A METHOD", "/status"},
	} {
		if resp, err := phone.Call(r.method, r.path, ""); err == nil {
			t.Errorf("%s %q: %s", r.method, r.path, resp)
		}
	}
	// Encoded, the identifier reaches the core.
	if _, err := phone.Call("GET", "/folders/"+url.PathEscape("a b/c"), ""); err == nil || !strings.Contains(err.Error(), "a b/c") {
		t.Errorf("an encoded identifier: %v", err)
	}
	call(t, phone, "GET", "/status", nil, nil)
}

// TestCallSurvivesAPanic: a request that panics fails alone.
func TestCallSurvivesAPanic(t *testing.T) {
	phone, _ := start(t, "phone", "127.0.0.1:0", nil)
	phone.h = http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("a defect") })
	if _, err := phone.Call("GET", "/status", ""); err == nil || !strings.Contains(err.Error(), "a defect") {
		t.Errorf("error %v", err)
	}
}
