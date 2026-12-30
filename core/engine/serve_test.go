package engine

import (
	"testing"
	"time"

	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

func TestValidateRemoteVersionVector(t *testing.T) {
	entry := func(version *pb.Vector) *pb.FileInfo {
		return &pb.FileInfo{Name: "f", Type: pb.FileType_FILE, Version: version}
	}
	valid := &pb.Vector{Counters: []*pb.Counter{{Id: 1, Value: 1}, {Id: 2, Value: 2}}}
	if err := ValidateRemote(entry(valid)); err != nil {
		t.Fatalf("valid vector rejected: %v", err)
	}

	cases := []struct {
		name    string
		version *pb.Vector
	}{
		{"duplicate", &pb.Vector{Counters: []*pb.Counter{{Id: 1, Value: 1}, {Id: 1, Value: 1}}}},
		{"unsorted", &pb.Vector{Counters: []*pb.Counter{{Id: 2, Value: 1}, {Id: 1, Value: 1}}}},
		{"zero", &pb.Vector{Counters: []*pb.Counter{{Id: 1, Value: 0}}}},
		{"nil counter", &pb.Vector{Counters: []*pb.Counter{nil}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateRemote(entry(tc.version)); err == nil {
				t.Fatal("malformed remote version accepted")
			}
		})
	}

	// Invalid local entries in receive-only folders may not have a version;
	// remote validation must not change that existing exception.
	if err := ValidateRemote(&pb.FileInfo{Name: "f", Type: pb.FileType_FILE, Invalid: true}); err != nil {
		t.Fatalf("invalid local entry without version rejected: %v", err)
	}
	if err := ValidateRemote(nil); err == nil {
		t.Fatal("nil remote entry accepted")
	}
}

func TestApplyRemoteMalformedVersionIsNotPulled(t *testing.T) {
	clock := &testClock{t: time.Unix(1700000000, 0)}
	local := newNode(t, "local", clock, Config{})
	remote := newNode(t, "remote", clock, Config{})
	local.write("f", "old")
	local.scan()
	remote.write("f", "new")
	remote.scan()

	localEntry, err := local.db.Local("f")
	if err != nil || localEntry == nil || len(localEntry.Version.GetCounters()) == 0 {
		t.Fatalf("local entry: %+v, %v", localEntry, err)
	}
	files, err := remote.db.LocalSince(0, 1<<30)
	if err != nil || len(files) != 1 {
		t.Fatalf("remote entries: %d, %v", len(files), err)
	}
	// Repeat every counter of the local version. The old merge-join
	// comparison treated this as strictly newer than the local vector.
	files[0].Version = &pb.Vector{}
	for _, c := range localEntry.Version.Counters {
		files[0].Version.Counters = append(files[0].Version.Counters,
			&pb.Counter{Id: c.Id, Value: c.Value},
			&pb.Counter{Id: c.Id, Value: c.Value},
		)
	}
	if _, err := local.f.ApplyRemote(remote.id, index.NewBatch(remote.db.IndexID(), nil, files)); err != nil {
		t.Fatal(err)
	}
	stored, err := local.db.Remote(remote.id, "f")
	if err != nil || stored == nil || !stored.Invalid {
		t.Fatalf("malformed remote entry was not marked invalid: %+v, %v", stored, err)
	}
	local.pull(newSource(remote))
	if got := local.read("f"); got != "old" {
		t.Fatalf("malformed remote entry changed the local file to %q", got)
	}
}
