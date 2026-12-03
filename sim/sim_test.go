package sim

import (
	"flag"
	"fmt"
	"strings"
	"testing"
)

var (
	seeds    = flag.Int("seeds", 60, "number of scenarios (make sim uses 1000)")
	first    = flag.Int("first-seed", 1, "first seed")
	oneSeed  = flag.Int("seed", 0, "run only this seed, with its full trace on failure")
	steps    = flag.Int("steps", 120, "random steps per scenario")
	nodeFlag = flag.Int("nodes", 3, "devices per scenario")
)

func runSeed(t *testing.T, seed uint64, verbose bool) {
	c, err := NewCluster(seed, Options{Nodes: *nodeFlag, Steps: *steps, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	err = c.Run(*steps)
	if err == nil {
		err = c.Check()
	}
	if verbose {
		t.Logf("%s", c.Summary())
	}
	if err != nil {
		trace := c.Trace()
		if !verbose && len(trace) > 60 {
			trace = trace[len(trace)-60:]
		}
		t.Fatalf("seed %d failed (rerun: go test ./sim -run TestSimulation -args -seed=%d):\n%v\n--- trace ---\n%s",
			seed, seed, err, strings.Join(trace, "\n"))
	}
}

// TestSimulation runs random multi-device scenarios with partitions and
// crashes and checks convergence and the absence of data loss.
func TestSimulation(t *testing.T) {
	if *oneSeed != 0 {
		runSeed(t, uint64(*oneSeed), true)
		return
	}
	n := *seeds
	if testing.Short() {
		n = min(n, 10)
	}
	for s := *first; s < *first+n; s++ {
		t.Run(fmt.Sprint(s), func(t *testing.T) {
			t.Parallel()
			runSeed(t, uint64(s), false)
		})
	}
}
