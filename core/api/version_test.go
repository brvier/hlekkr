package api

import (
	"net/http"
	"strings"
	"testing"
)

// TestStatusTellsTheAPI: the clients look at this number before a request that
// an older daemon would take for something else. That one does not give it.
func TestStatusTellsTheAPI(t *testing.T) {
	if code, body := ask(t, Handler(newNode(t)), "GET", "/status", ""); code != http.StatusOK || !strings.Contains(body, `"api":1`) {
		t.Errorf("%d: %s", code, body)
	}
}
