package api

import (
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"hlekkr/core/node"
)

// TestPageNamesEveryField: a client is written from docs/API.md. Its part on a
// request or an answer names each field of it.
func TestPageNamesEveryField(t *testing.T) {
	b, err := os.ReadFile("../../docs/API.md")
	if err != nil {
		t.Fatal(err)
	}
	page := string(b)
	code, word := regexp.MustCompile("`[^`]+`"), regexp.MustCompile(`\w+`)
	for _, part := range []struct {
		from, to string
		about    []any
	}{
		{"| `GET /status` |", "\n", []any{node.Status{}}},
		{"\n`hub`: ", "\n\n", []any{node.HubStatus{}}},
		{"| `GET /devices` |", "\n", []any{node.DeviceStatus{}}},
		{"\nA folder contains ", "\n### ", []any{node.FolderStatus{}}},
		{"\n### Problems", "\n## ", []any{node.Problem{}}},
		{"| `POST /folders` |", "\n", []any{FolderRequest{}}},
		{"| `POST /folders/{id}/confirm-deletions` |", "\n", []any{ConfirmRequest{}}},
		{"| `POST /folders/{id}/devices` |", "\n", []any{ShareRequest{}}},
		{"| `GET /folders/{id}/conflicts` |", "\n", []any{node.Conflict{}}},
		{"| `GET /folders/{id}/files?after=NEXT&limit=N&sort=recent&only=nowhere` |", "\n", []any{node.FilesPage{}}},
		{"| `GET /folders/{id}/backup` |", "\n", []any{node.BackupSummary{}}},
		{"| `POST /recovery-sheet` |", "\n", []any{node.RecoverySheet{}}},
		{"| `POST /restore` |", "\n", []any{RestoreRequest{}, node.RestoreResult{}}},
		{"| `POST /conflicts/resolve` |", "\n", []any{ResolveRequest{}}},
		{"| `POST /problems/dismiss` |", "\n", []any{DismissRequest{}}},
		{"| `POST /devices` |", "\n", []any{DeviceRequest{}}},
		{"| `POST /pairing` |", "\n", []any{PairingRequest{}, node.PairingOffer{}}},
		{"| `POST /pairing/use` |", "\n", []any{PairingUseRequest{}, node.PairResult{}}},
		{"| `POST /network` |", "\n", []any{NetworkRequest{}}},
		{"| `POST /discovered` |", "\n", []any{FoundRequest{}}},
		{"| `POST /mobile-data` |", "\n", []any{MobileDataRequest{}}},
		{"| `GET /exchanged` |", "\n", []any{node.Exchange{}}},
		{"\n## Events", "\n## ", []any{node.Event{}}},
	} {
		_, text, _ := strings.Cut(page, part.from)
		text, _, _ = strings.Cut(text, part.to)
		named := word.FindAllString(strings.Join(code.FindAllString(text, -1), " "), -1)
		for _, v := range part.about {
			for _, f := range fields(reflect.TypeOf(v)) {
				if !slices.Contains(named, f) {
					t.Errorf("%T: %s is not named after %q", v, f, strings.TrimSpace(part.from))
				}
			}
		}
	}
}

// fields lists the names that a structure has in JSON, and those of what it
// holds, but for what the page describes apart.
func fields(s reflect.Type) (names []string) {
	for _, f := range reflect.VisibleFields(s) {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		names = append(names, name)
		held := f.Type
		for held.Kind() == reflect.Pointer || held.Kind() == reflect.Slice {
			held = held.Elem()
		}
		apart := held == reflect.TypeFor[node.Problem]() || held == reflect.TypeFor[node.HubStatus]()
		if held.Kind() == reflect.Struct && !apart {
			names = append(names, fields(held)...)
		}
	}
	return names
}
