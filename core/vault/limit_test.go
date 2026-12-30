package vault

import (
	"bytes"
	"context"
	"testing"

	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// The size limit of a device is about its files. A file of exactly that size
// is sent, though its encrypted blocks are a little larger.
func TestFileAtTheSizeLimitIsKept(t *testing.T) {
	k, dev := testKey(t, "f", 1, 1), identity.ComputeID([]byte("phone"), nil)
	data := bytes.Repeat([]byte("photo "), index.BlockSize/2)
	for limit, held := range map[int64]int{int64(len(data)): 0, int64(len(data)) - 1: 1} {
		f := NewFolder(newStore(t).Store, testClock, nil)
		f.SetSourceFilter(func(d identity.DeviceID, size int64) bool { return size <= limit })
		_, sf := sealedFile(t, k, "photo.jpg", data, 1)
		if _, err := f.ApplyRemote(dev, []byte("A"), nil, []*pb.SealedFile{sf}); err != nil {
			t.Fatal(err)
		}
		if st, err := f.Pull(context.Background(), blocksOf(t, k, data)); err != nil || st.Held != held || st.Applied != 1-held {
			t.Errorf("file of %d bytes, limit %d: %+v, %v", len(data), limit, st, err)
		}
	}
}
