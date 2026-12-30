package model

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"hlekkr/core/engine"
	"hlekkr/core/fsys"
	"hlekkr/core/identity"
	"hlekkr/core/index"
	"hlekkr/core/protocol/pb"
)

// memConn delivers messages into a queue drained by the test.
type memConn struct {
	from, to *side
}

func (c *memConn) DeviceID() identity.DeviceID { return c.to.id }
func (c *memConn) RemoteAddr() string          { return "mem" }
func (c *memConn) Close(string)                {}
func (c *memConn) Send(m *pb.Message) error {
	c.to.inbox = append(c.to.inbox, envelope{conn: c.to.conn, msg: m})
	return nil
}
func (c *memConn) RequestBlock(_ context.Context, req *pb.BlockRequest) (*pb.BlockResponse, error) {
	return c.to.m.HandleBlockRequest(c.from.id, req), nil
}

type envelope struct {
	conn *memConn
	msg  *pb.Message
}

type side struct {
	t     *testing.T
	id    identity.DeviceID
	m     *Model
	fs    *fsys.MemFS
	eng   *engine.Folder
	conn  *memConn // this side's connection to the other
	inbox []envelope
	now   time.Time
	// dbPath is the file of its index.
	dbPath string
}

func newSide(t *testing.T, name string) *side {
	s := &side{t: t, id: identity.ComputeID([]byte(name), nil), now: time.Unix(1700000000, 0)}
	s.m = New(s.id, name, func() time.Time { return s.now }, Hooks{Async: func(fn func()) { fn() }}, nil)
	s.fs = fsys.NewMemFS(name, func() time.Time { return s.now })
	return s
}

func (s *side) addFolder(peer identity.DeviceID) {
	now := func() time.Time { return s.now }
	s.dbPath = filepath.Join(s.t.TempDir(), "f.db")
	db, err := index.Open(s.dbPath, index.Options{Synchronous: "OFF", Now: now})
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { db.Close() })
	cfg := engine.Config{ID: "f", MaxBlockParallelism: 1}.WithDefaults()
	s.eng = engine.New(cfg, s.fs, db, s.id, now, s.m.EngineEvent)
	if err := s.eng.Init(); err != nil {
		s.t.Fatal(err)
	}
	s.m.AddFolder(FolderSpec{Engine: cfg, Devices: []identity.DeviceID{peer}}, s.eng)
}

func connect(a, b *side) {
	a.m.SetDevice(Device{ID: b.id})
	b.m.SetDevice(Device{ID: a.id})
	a.conn = &memConn{from: a, to: b}
	b.conn = &memConn{from: b, to: a}
	a.m.OnConnected(a.conn)
	b.m.OnConnected(b.conn)
}

// pump delivers queued messages until both inboxes are empty.
func pump(t *testing.T, sides ...*side) {
	for moved := true; moved; {
		moved = false
		for _, s := range sides {
			for len(s.inbox) > 0 {
				e := s.inbox[0]
				s.inbox = s.inbox[1:]
				// Messages are handled on the receiving side's connection.
				if err := s.m.OnMessage(s.conn, e.msg); err != nil {
					t.Fatal(err)
				}
				moved = true
			}
		}
	}
}

func syncFolder(t *testing.T, sides ...*side) {
	for range 3 {
		for _, s := range sides {
			if _, err := s.eng.Scan(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		pump(t, sides...)
		for _, s := range sides {
			if _, err := s.eng.Pull(context.Background(), s.m); err != nil {
				t.Fatal(err)
			}
		}
		pump(t, sides...)
	}
}

// TestFolderAddedAfterConnection: the folder is added on one side after the
// session started and after that side already received the peer's cluster
// configuration. Both directions must still exchange their index.
func TestFolderAddedAfterConnection(t *testing.T) {
	for _, late := range []string{"a", "b"} {
		t.Run("late "+late, func(t *testing.T) {
			a, b := newSide(t, "a"), newSide(t, "b")
			connect(a, b)
			first, second := a, b
			if late == "a" {
				first, second = b, a
			}
			first.addFolder(second.id)
			pump(t, a, b) // second learns about the folder before having it
			second.addFolder(first.id)
			pump(t, a, b)

			a.fs.WriteFile("from-a", []byte("A"), a.now)
			b.fs.WriteFile("from-b", []byte("B"), b.now)
			syncFolder(t, a, b)
			for _, s := range []*side{a, b} {
				for name, want := range map[string]string{"from-a": "A", "from-b": "B"} {
					got, err := s.fs.ReadFile(name)
					if err != nil || string(got) != want {
						t.Fatalf("%s: %s = %q, %v", s.m.Name(), name, got, err)
					}
				}
			}
		})
	}
}
