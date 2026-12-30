package sim

import (
	"flag"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

var (
	seeds    = flag.Int("seeds", 60, "number of scenarios (make sim uses 1000)")
	first    = flag.Int("first-seed", 1, "first seed")
	oneSeed  = flag.Int("seed", 0, "run only this seed, with its full trace on failure")
	steps    = flag.Int("steps", 120, "random steps per scenario")
	nodeFlag = flag.Int("nodes", 0, "devices per scenario (0: drawn by the seed)")
	twinFlag = flag.Int("twins", 0, "with -seed: identical files every device starts with")
	vaultArg = flag.String("vault", "", "with -seed: add an untrusted node (honest, relay or malicious)")
	only     = flag.String("only", "", "give every scenario exactly these traits, separated by commas (\"none\": no trait)")
	without  = flag.String("without", "", "leave these traits out")
)

// closed are the traits left out of the scenarios because the engine is known
// to fail with them: everywhere, or only next to an untrusted node, or only
// where every device starts with the same files. Each comes with what fails and
// the shortest scenario that shows it. Removing its lines opens a trait.
var closed = []struct {
	trait       Trait
	node, twins bool
	why, rerun  string
}{}

// open returns those of the traits that are not closed.
func open(traits Traits, mode VaultMode, twins int) Traits {
	for _, c := range closed {
		if (!c.node || mode != NoVault) && (!c.twins || twins > 0) {
			traits = traits.Without(Traits{c.trait})
		}
	}
	return traits
}

// scenario returns the options of a seed with these traits, under the flags.
func scenario(t *testing.T, seed uint64, mode VaultMode, twins int, traits Traits) Options {
	t.Helper()
	opts := Options{Nodes: *nodeFlag, Dir: t.TempDir(), Vault: mode, Twins: twins, Traits: open(traits, mode, twins)}
	if opts.Nodes == 0 {
		// Three devices half of the time, two or four otherwise.
		opts.Nodes = []int{3, 2, 3, 4}[rand.New(rand.NewPCG(seed, 0x6e6f646573)).IntN(4)]
	}
	var err error
	if *only != "" {
		if opts.Traits, err = ParseTraits(strings.TrimPrefix(*only, "none")); err != nil {
			t.Fatal(err)
		}
	}
	leave, err := ParseTraits(*without)
	if err != nil {
		t.Fatal(err)
	}
	opts.Traits = opts.Traits.Without(leave)
	if mode == NoVault || mode == MaliciousVault {
		opts.Traits = opts.Traits.Without(Traits{NodeSnapshot})
	}
	return opts
}

// runSeed runs one scenario and returns the attacks injected and detected
// (malicious node only).
func runSeed(t *testing.T, seed uint64, mode VaultMode, twins int, traits Traits) (injected, detected int) {
	opts := scenario(t, seed, mode, twins, traits)
	synctest.Test(t, func(t *testing.T) {
		c, err := NewCluster(seed, opts)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err = c.Run(*steps); err == nil {
			err = c.Check()
		}
		injected, detected = c.Attacks()
		if *oneSeed != 0 {
			t.Logf("%s", c.Summary())
		}
		if err != nil {
			trace := c.Trace()
			if *oneSeed == 0 && len(trace) > 60 {
				trace = trace[len(trace)-60:]
			}
			traits := opts.Traits.String()
			if traits == "" {
				traits = "none"
			}
			t.Fatalf("seed %d failed (rerun: go test ./sim -run 'TestSimulation$' -args -seed=%d -nodes=%d -steps=%d -vault=%s -twins=%d -only=%s):\n%v\n--- trace ---\n%s",
				seed, seed, opts.Nodes, *steps, mode, twins, traits, err, strings.Join(trace, "\n"))
		}
	})
	return injected, detected
}

// each runs a test for each seed, all in parallel.
func each(t *testing.T, name string, n int, run func(t *testing.T, seed uint64)) {
	if testing.Short() {
		n = min(n, 10)
	}
	for s := *first; s < *first+n; s++ {
		t.Run(fmt.Sprintf("%s%d", name, s), func(t *testing.T) {
			t.Parallel()
			run(t, uint64(s))
		})
	}
}

// TestSimulation runs random scenarios with several devices, with what each
// seed draws out of the ordinary, and checks that the devices converge and
// that nothing is lost.
func TestSimulation(t *testing.T) {
	if *oneSeed == 0 {
		each(t, "", *seeds, func(t *testing.T, seed uint64) { runSeed(t, seed, NoVault, *twinFlag, Draw(seed)) })
		return
	}
	mode := NoVault
	if *vaultArg != "" {
		var err error
		if mode, err = ParseVaultMode(*vaultArg); err != nil {
			t.Fatal(err)
		}
	}
	runSeed(t, uint64(*oneSeed), mode, *twinFlag, Draw(uint64(*oneSeed)))
}

// TestSimulationSingleNode checks that a scenario without network links does
// not try to deliver or partition a message.
func TestSimulationSingleNode(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		c, err := NewCluster(1, Options{Nodes: 1, Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err := c.Run(120); err != nil {
			t.Fatal(err)
		}
		if err := c.Check(); err != nil {
			t.Fatal(err)
		}
	})
}

// TestSimulationOneTrait gives a few scenarios one trait each: a short run
// leaves none of them to chance, and a failure names what brings it.
func TestSimulationOneTrait(t *testing.T) {
	if *oneSeed != 0 || *only != "" {
		t.Skip("the traits are given")
	}
	for _, trait := range AllTraits {
		mode := NoVault
		if trait == NodeSnapshot {
			mode = HonestVault
		}
		if len(open(Traits{trait}, mode, 0)) == 0 {
			continue
		}
		each(t, string(trait)+"/", max(*seeds/20, 1), func(t *testing.T, seed uint64) {
			runSeed(t, seed, mode, 0, Traits{trait})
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
	each(t, "", *seeds, func(t *testing.T, seed uint64) {
		mode := NoVault
		if seed%3 == 0 {
			mode = RelayVault
		}
		runSeed(t, seed, mode, simTwins, Draw(seed))
	})
}

// TestSimulationVault runs the same scenarios with an untrusted node:
// honest, as the only link between trusted devices, and malicious (SPEC.md
// §14). Each mode gets a third of the seeds.
func TestSimulationVault(t *testing.T) {
	if *oneSeed != 0 {
		t.Skip("use TestSimulation with -seed and -vault")
	}
	n := max(*seeds/3, 1)
	var injected, detected atomic.Int64
	t.Cleanup(func() {
		t.Logf("%d scenarios per mode; malicious node: %d tamperings injected, %d detected",
			n, injected.Load(), detected.Load())
	})
	for _, mode := range []VaultMode{HonestVault, RelayVault, MaliciousVault} {
		each(t, mode.String()+"/", n, func(t *testing.T, seed uint64) {
			i, d := runSeed(t, seed, mode, 0, Draw(seed))
			injected.Add(int64(i))
			detected.Add(int64(d))
		})
	}
}

// TestReplay verifies that a scenario depends on its seed alone: run again,
// it takes the same way, whatever runs beside it.
func TestReplay(t *testing.T) {
	each(t, "", 12, func(t *testing.T, seed uint64) {
		var trace []string
		for i := range 2 {
			opts := scenario(t, seed, []VaultMode{NoVault, HonestVault}[seed%2], 0, Draw(seed))
			synctest.Test(t, func(t *testing.T) {
				c, err := NewCluster(seed, opts)
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				c.Run(*steps) // the other tests tell whether it ends well
				if i > 0 && !slices.Equal(c.Trace(), trace) {
					for k, line := range c.Trace() {
						if k >= len(trace) || line != trace[k] {
							t.Fatalf("two ways from line %d on: %s", k, line)
						}
					}
				}
				trace = c.Trace()
			})
		}
	})
}

// TestTraits verifies what the options and the table of closed traits rest
// on: a trait is drawn by some seed, and drawn again by the same one.
func TestTraits(t *testing.T) {
	drawn := map[Trait]bool{}
	for seed := range uint64(200) {
		traits := Draw(seed)
		if again := Draw(seed); !slices.Equal(traits, again) || len(traits) > 4 {
			t.Fatalf("seed %d draws %s, then %s", seed, traits, again)
		}
		if parsed, err := ParseTraits(traits.String()); err != nil || !slices.Equal(parsed, traits) {
			t.Fatalf("%s read as %s (%v)", traits, parsed, err)
		}
		for _, trait := range traits {
			drawn[trait] = true
		}
	}
	for _, trait := range AllTraits {
		if !drawn[trait] {
			t.Errorf("no seed draws %s", trait)
		}
	}
	for _, c := range closed {
		if !AllTraits.Has(c.trait) {
			t.Errorf("closed trait %s does not exist", c.trait)
		}
	}
}
