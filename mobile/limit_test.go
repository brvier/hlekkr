package mobile

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hlekkr/core/identity"
	"hlekkr/core/protocol/pb"
	"hlekkr/core/vault"
)

// TestRestoredFolderHoldsLargeFilesBack: the folders of a restoration have the
// limit on mobile data that the app proposes for a new one.
func TestRestoredFolderHoldsLargeFilesBack(t *testing.T) {
	secret, err := vault.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	rand.Read(key)
	node := identity.ComputeID([]byte("node"), nil)
	text, err := vault.EncodeSheet(vault.NewSheet(secret,
		[]*pb.SheetFolder{{Id: "photos", Label: "Photos", Keys: []*pb.FolderKey{{Generation: 1, Key: key}}}},
		[]*pb.SheetNode{{DeviceId: node[:], Addresses: []string{"127.0.0.1:1"}}}, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	c, dir := start(t, "phone", "127.0.0.1:0", nil)
	call(t, c, "POST", "/restore", map[string]any{"sheet": text, "dir": filepath.Join(dir, "restored")}, nil)
	var folders []struct {
		ID, Network       string
		MobileMaxFileSize int64
	}
	call(t, c, "GET", "/folders", nil, &folders)
	if len(folders) != 1 || folders[0].Network != "any" {
		t.Fatalf("%+v", folders)
	}
	const mb = 1_000_000 // as in the app
	kt, err := os.ReadFile("../android/app/src/main/java/fr/rvier/hlekkr/ui/Common.kt")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"const val MB = 1_000_000L\n", fmt.Sprintf("const val DEFAULT_MOBILE_MAX = %d * MB\n", folders[0].MobileMaxFileSize/mb)} {
		if !strings.Contains(string(kt), line) {
			t.Errorf("Common.kt: no %q", line)
		}
	}
}
