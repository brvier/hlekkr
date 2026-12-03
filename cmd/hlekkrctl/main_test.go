package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// TestSheetLayout: the printed layout of a recovery sheet decodes back.
func TestSheetLayout(t *testing.T) {
	secret := bytes.Repeat([]byte{9}, 32)
	s := vault.NewSheet(secret, []*pb.SheetFolder{{Id: "docs", Label: "Documents",
		Keys: []*pb.FolderKey{{Generation: 1, Key: bytes.Repeat([]byte{1}, 32)}}}}, nil, time.Unix(1800000000, 0))
	text, err := vault.EncodeSheet(s)
	if err != nil {
		t.Fatal(err)
	}
	printed := sheetText(text)
	for _, line := range strings.Split(strings.TrimSpace(printed), "\n")[1:] {
		if len(line) > 6*8+7 {
			t.Fatalf("line too long: %q", line)
		}
	}
	got, err := vault.DecodeSheet(printed)
	if err != nil || !bytes.Equal(got.Secret, secret) || got.Folders[0].Id != "docs" {
		t.Fatalf("printed sheet does not decode: %v\n%s", err, printed)
	}
}
