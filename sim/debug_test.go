package sim

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/synctest"
)

// regressions are scenarios that once failed; they run on every make check.
var regressions = []struct {
	seed         uint64
	nodes, steps int
	why          string
}{
	{100886, 4, 400, "equal merged versions with different states (deleted vs file)"},
	{201540, 4, 400, "batched pull: deferred sync of a directory removed later in the same pull"},
	{202518, 4, 400, "batched pull: deferred sync of a directory removed later in the same pull"},
}

func TestRegressionSeeds(t *testing.T) {
	for _, r := range regressions {
		t.Run(fmt.Sprint(r.seed), func(t *testing.T) {
			t.Parallel()
			opts := Options{Nodes: r.nodes, Dir: t.TempDir()}
			synctest.Test(t, func(t *testing.T) {
				c, err := NewCluster(r.seed, opts)
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				if err := c.Run(r.steps); err != nil {
					t.Fatalf("%s: %v", r.why, err)
				}
				if err := c.Check(); err != nil {
					t.Fatalf("%s: %v", r.why, err)
				}
			})
		})
	}
}

// TestDebugSeed replays one seed and follows one name through it:
//
//	SIM_DEBUG_NAME=notes go test ./sim -run TestDebugSeed -v -args -seed=N -nodes=4 -steps=400
func TestDebugSeed(t *testing.T) {
	name := os.Getenv("SIM_DEBUG_NAME")
	if name == "" || *oneSeed == 0 {
		t.Skip("set SIM_DEBUG_NAME and -seed")
	}
	mode := NoVault
	if *vaultArg != "" {
		var err error
		if mode, err = ParseVaultMode(*vaultArg); err != nil {
			t.Fatal(err)
		}
	}
	opts := scenario(t, uint64(*oneSeed), mode, *twinFlag, Draw(uint64(*oneSeed)))
	synctest.Test(t, func(t *testing.T) { debugSeed(t, name, opts) })
}

func debugSeed(t *testing.T, name string, opts Options) {
	c, err := NewCluster(uint64(*oneSeed), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Watch = name
	runErr := c.Run(*steps)
	for _, l := range c.Trace() {
		if strings.Contains(l, "WATCH") || strings.Contains(l, "CRASH") || strings.Contains(l, " "+name) {
			t.Log(l)
		}
	}
	if opts.Vault != NoVault {
		t.Logf("%s", c.vaultDump(name))
	}
	for _, n := range c.trusted() {
		disk := "absent"
		if st, err := n.mfs.Lstat(name); err == nil {
			disk = fmt.Sprintf("%v size=%d mtime=%d", st.Mode(), st.Size(), st.ModTime().UnixNano())
			if b, err := n.mfs.ReadFile(name); err == nil {
				disk += fmt.Sprintf(" %q", b)
			}
		}
		t.Logf("%s (%s) disk: %s", n.name, n.id.Short(), disk)
		if fi, _ := n.db.Local(name); fi != nil {
			t.Logf("   local: %s", entryText(fi))
		}
		rs, _ := n.db.Remotes(name)
		for _, r := range rs {
			t.Logf("   from %s: %s", r.Device.Short(), entryText(r.File))
		}
	}
	t.Logf("run error: %v; check: %v", runErr, c.Check())
}
