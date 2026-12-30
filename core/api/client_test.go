package api

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLateDaemonIsNotAbsent: a daemon that takes too long to answer is there.
// Told that it cannot be reached, one would look for it in the wrong place.
func TestLateDaemonIsNotAbsent(t *testing.T) {
	late := onSocket(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	err := late.Do(ctx, "GET", "/status", nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "did not answer in time") || strings.Contains(err.Error(), "reachable") {
		t.Errorf("late: %v", err)
	}
	absent := NewClient(filepath.Join(t.TempDir(), "none"))
	if err := absent.Do(t.Context(), "GET", "/status", nil, nil); err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Errorf("absent: %v", err)
	}
}
