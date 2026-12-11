package sim

import (
	"flag"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
)

var (
	seeds    = flag.Int("seeds", 60, "number of scenarios (make sim uses 1000)")
	twinFlag = flag.Int("twins", 0, "with -seed: identical files every device starts with")
	first    = flag.Int("first-seed", 1, "first seed")
	oneSeed  = flag.Int("seed", 0, "run only this seed, with its full trace on failure")
	steps    = flag.Int("steps", 120, "random steps per scenario")
	nodeFlag = flag.Int("nodes", 3, "devices per scenario")
	vaultArg = flag.String("vault", "", "with -seed: add an untrusted node (honest, relay or malicious)")
)

// runSeed runs one scenario and returns the attacks injected and detected
// (malicious node only).
func runSeed(t *testing.T, seed uint64, verbose bool, mode VaultMode) (injected, detected int) {
	return runScenario(t, seed, verbose, mode, *twinFlag)
}

func runScenario(t *testing.T, seed uint64, verbose bool, mode VaultMode, twins int) (injected, detected int) {
	c, err := NewCluster(seed, Options{Nodes: *nodeFlag, Steps: *steps, Dir: t.TempDir(), Vault: mode, Twins: twins})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	err = c.Run(*steps)
	if err == nil {
		err = c.Check()
	}
	injected, detected = c.Attacks()
	if verbose {
		t.Logf("%s", c.Summary())
	}
	if err != nil {
		trace := c.Trace()
		if !verbose && len(trace) > 60 {
			trace = trace[len(trace)-60:]
		}
		t.Fatalf("seed %d failed (rerun: go test ./sim -run TestSimulation -args -seed=%d -vault=%s -twins=%d):\n%v\n--- trace ---\n%s",
			seed, seed, mode, twins, err, strings.Join(trace, "\n"))
	}
	return injected, detected
}

// TestSimulation runs random multi-device scenarios with partitions and
// crashes and checks convergence and the absence of data loss.
func TestSimulation(t *testing.T) {
	if *oneSeed != 0 {
		mode := NoVault
		if *vaultArg != "" {
			var err error
			if mode, err = ParseVaultMode(*vaultArg); err != nil {
				t.Fatal(err)
			}
		}
		runSeed(t, uint64(*oneSeed), true, mode)
		return
	}
	n := *seeds
	if testing.Short() {
		n = min(n, 10)
	}
	for s := *first; s < *first+n; s++ {
		t.Run(fmt.Sprint(s), func(t *testing.T) {
			t.Parallel()
			runSeed(t, uint64(s), false, NoVault)
		})
	}
}

// simTwins is how many identical files the devices of TestSimulationTwins
// start with: most of the names the scenarios use.
const simTwins = 12

// TestSimulationTwins runs the same scenarios from a folder that every
// device already holds, copied by another tool: what one device changes
// before the others have heard of its copy must not come out as a conflict
// (docs/DECISIONS.md D62). A third of the seeds have an untrusted node as
// the only link between the devices.
func TestSimulationTwins(t *testing.T) {
	if *oneSeed != 0 {
		t.Skip("use TestSimulation with -seed and -twins")
	}
	n := *seeds
	if testing.Short() {
		n = min(n, 10)
	}
	for s := *first; s < *first+n; s++ {
		mode := NoVault
		if s%3 == 0 {
			mode = RelayVault
		}
		t.Run(fmt.Sprintf("%s/%d", mode, s), func(t *testing.T) {
			t.Parallel()
			runScenario(t, uint64(s), false, mode, simTwins)
		})
	}
}

// TestSimulationVault runs the same scenarios with an untrusted node:
// honest, as the only link between trusted devices, and malicious (SPEC.md
// §14). Each mode gets a third of the seeds.
func TestSimulationVault(t *testing.T) {
	if *oneSeed != 0 {
		t.Skip("use TestSimulation with -seed and -vault")
	}
	n := max(*seeds/3, 1)
	if testing.Short() {
		n = min(n, 5)
	}
	var injected, detected atomic.Int64
	t.Cleanup(func() {
		t.Logf("%d scenarios per mode; malicious node: %d tamperings injected, %d detected",
			n, injected.Load(), detected.Load())
	})
	for _, mode := range []VaultMode{HonestVault, RelayVault, MaliciousVault} {
		for s := *first; s < *first+n; s++ {
			t.Run(fmt.Sprintf("%s/%d", mode, s), func(t *testing.T) {
				t.Parallel()
				i, d := runSeed(t, uint64(s), false, mode)
				injected.Add(int64(i))
				detected.Add(int64(d))
			})
		}
	}
}
