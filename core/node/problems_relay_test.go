package node

import (
	"bytes"
	"fmt"
	"net"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hlekkr/core/protocol"
	"hlekkr/core/protocol/pb"
)

// listOf is a list of problems made by a device.
func listOf(author *tnode, at time.Time, messages ...string) *pb.ProblemReport {
	r := &pb.ProblemReport{Device: idBytes(author), Generated: at.UnixNano()}
	for _, m := range messages {
		r.Problems = append(r.Problems, &pb.Problem{Level: StateWarning, Kind: "stalled", Folder: "f", Message: m})
	}
	return r
}

// shown is the message of the problem of a kind that n shows for a device.
func shown(n, source *tnode, kind string) string {
	if p := remoteProblem(n, source, kind); p != nil {
		return p.Message
	}
	return ""
}

// both makes two devices know each other as trusted ones. A single one dials:
// a second session would bring every list again.
func both(t *testing.T, a, b *tnode) {
	t.Helper()
	knows(t, b, a, "", false)
	knows(t, a, b, "", true)
}

// TestFloodOfLists: an untrusted node sends lists in a loop. The last one is
// kept, and the others cost nothing: neither a write of the state, nor an
// event, nor a message to the other devices.
func TestFloodOfLists(t *testing.T) {
	a := newTestNodeWith(t, "alpha", func(o *Options) { o.ReportInterval = 2 * time.Second })
	phone, node := newTestNodeWith(t, "phone", fastReports), newTestNode(t, "node")
	both(t, a, phone)
	knows(t, a, node, "untrusted", false)
	knows(t, phone, node, "untrusted", false)
	awaitLink(t, a, phone)
	since, sincePhone := lastEvent(a), lastEvent(phone)
	start := time.Now()
	const sent = 1000
	for i := range sent {
		a.receiveReport(node.ID(), listOf(node, start.Add(time.Duration(i)*time.Nanosecond), fmt.Sprint("list ", i)))
	}
	if got := shown(a, node, "stalled"); got != fmt.Sprint("list ", sent-1) {
		t.Fatalf("alpha shows %q", got)
	}
	waitFor(t, "the last list on the phone", 20*time.Second, func() bool { return shown(phone, node, "stalled") == fmt.Sprint("list ", sent-1) })
	for _, n := range []struct {
		*tnode
		since int64
	}{{a, since}, {phone, sincePhone}} {
		events := func() (count int) {
			for _, e := range eventsSince(n.tnode, n.since, "remote-problems") {
				if e.Device == node.ID().String() {
					count++
				}
			}
			return count
		}
		waitFor(t, "an event on "+n.Name(), 20*time.Second, func() bool { return events() > 0 })
		if most := 2 + int(time.Since(start)/(2*time.Second)); events() > most {
			t.Errorf("%s: %d events for %d lists, %d expected at most", n.Name(), events(), sent, most)
		}
	}
}

// TestSizeOfANodesList: a list as large as a node can make it is cut down, and
// says so.
func TestSizeOfANodesList(t *testing.T) {
	a, b, node := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "node")
	knows(t, a, b, "", false)
	knows(t, a, node, "untrusted", false)
	large := func(author *tnode) *pb.ProblemReport {
		r := &pb.ProblemReport{Device: idBytes(author), Generated: time.Now().UnixNano()}
		for range 500 {
			r.Problems = append(r.Problems, &pb.Problem{Level: StateError, Kind: "vault-block-corrupt",
				Name: strings.Repeat("n", 5000), Message: strings.Repeat("m", 5000)})
		}
		return r
	}
	for _, c := range []struct {
		author         *tnode
		problems, text int
		leftOut        string
	}{
		{node, 50, 256 + 256, "451 more"},
		{b, 200, 4096 + 1024, "301 more"},
	} {
		a.receiveReport(c.author.ID(), large(c.author))
		a.mu.Lock()
		got := a.remote[c.author.ID()].Problems
		a.mu.Unlock()
		text, last := len(got[0].Name)+len(got[0].Message), got[len(got)-1]
		if len(got) != c.problems || text != c.text || last.Kind != "problems-truncated" || !strings.HasPrefix(last.Message, c.leftOut) {
			t.Errorf("%s: %d problems, %d bytes of text in the first, the last is %s: %s", c.author.Name(), len(got), text, last.Kind, last.Message)
		}
	}
}

// deafConn is a connection to a device that reads nothing until hears is
// closed.
type deafConn struct {
	net.Conn
	hears chan struct{}
	mu    sync.Mutex
	sent  bytes.Buffer
}

func (c *deafConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	c.sent.Write(b)
	c.mu.Unlock()
	<-c.hears
	return len(b), nil
}

func (c *deafConn) SetWriteDeadline(time.Time) error { return nil }
func (c *deafConn) SetReadDeadline(time.Time) error  { return nil }
func (c *deafConn) Close() error                     { return nil }

// messages are those sent after the configuration that opens the session.
func (c *deafConn) messages() (out []*pb.Message) {
	c.mu.Lock()
	sent := bytes.NewReader(bytes.Clone(c.sent.Bytes()))
	c.mu.Unlock()
	for {
		m, err := protocol.ReadMessage(sent, protocol.MaxMessageSize)
		if err != nil {
			return out
		}
		if m.GetClusterConfig() == nil {
			out = append(out, m)
		}
	}
}

// connect gives n a session with a device over conn, instead of the previous
// one.
func connect(n, with *tnode, conn protocol.Stream) {
	s := protocol.NewSession(conn, with.ID(), protocol.SessionOptions{})
	// Everything else waits for it.
	go s.Send(&pb.Message{Body: &pb.Message_ClusterConfig{ClusterConfig: &pb.ClusterConfig{}}})
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sessions[with.ID()] = &sessionEntry{s: s, since: time.Now()}
}

// TestDeviceThatNoLongerReads: what there is to tell a device that does not
// read any more does not pile up, neither in memory nor in goroutines. When it
// reads again, it gets the latest list.
func TestDeviceThatNoLongerReads(t *testing.T) {
	a, b, c := newTestNode(t, "alpha"), newTestNode(t, "beta"), newTestNode(t, "gamma")
	knows(t, a, b, "", false)
	knows(t, a, c, "", false)
	conn := &deafConn{hears: make(chan struct{})}
	hears := sync.OnceFunc(func() { close(conn.hears) })
	defer hears()
	connect(a, b, conn)
	before := runtime.NumGoroutine()
	const rounds = 300
	last := fmt.Sprint("notice ", rounds-1)
	for i := range rounds {
		a.addNotice(Problem{Level: StateWarning, Kind: "vault-refused", Message: fmt.Sprint("notice ", i), Action: "dismiss"})
		a.refreshReport()
		if _, err := a.DismissAt(c.ID().String(), "vault-refused", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if n := runtime.NumGoroutine() - before; n > rounds/10 {
		t.Errorf("%d goroutines wait to send", n)
	}
	hears()
	lists := func() (out []string) {
		for _, m := range conn.messages() {
			if r := m.GetProblemReport(); r != nil && len(r.Problems) > 0 {
				out = append(out, r.Problems[len(r.Problems)-1].Message)
			}
		}
		return out
	}
	waitFor(t, "the latest list", 20*time.Second, func() bool { return slices.Contains(lists(), last) })
	if l := lists(); len(l) > 2 {
		t.Errorf("%d lists sent: %q", len(l), l)
	}
	if n := len(conn.messages()); n > 2+maxDismissals+2 {
		t.Errorf("%d messages sent", n)
	}
}
