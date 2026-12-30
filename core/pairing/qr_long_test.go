package pairing

import (
	"strings"
	"testing"
)

// TestLongTextStillHasAQRCode: a recovery sheet that filled the largest code
// has one again now that a checksum makes it sixteen characters longer.
func TestLongTextStillHasAQRCode(t *testing.T) {
	const largest = 3391 // what the largest code holds with medium correction
	for _, n := range []int{largest, largest + 16} {
		if q, err := EncodeQR(strings.Repeat("A", n)); err != nil || len(q.Rows) != q.Size {
			t.Errorf("%d characters: %v", n, err)
		}
	}
	if _, err := EncodeQR(strings.Repeat("A", 5000)); err == nil {
		t.Error("5000 characters fit in a QR code")
	}
}
