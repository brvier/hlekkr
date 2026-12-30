package sim

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

// keyOptions is the kind of group a seed plays with.
func keyOptions(seed uint64) *KeyOptions {
	o := &KeyOptions{
		// Devices that all meet, some of them, or none: keys then travel
		// everywhere, a little, or not at all.
		Apart: int(seed%3) * 50,
		// Two scenarios in three have devices come during it.
		Restore: seed/3%3 != 0,
	}
	switch seed / 9 % 6 {
	case 0:
		o.Before = 1
	case 1:
		o.BeforeNode = true
	}
	return o
}

func runKeys(t *testing.T, seed uint64, verbose bool) (purged int) {
	opts := scenario(t, seed, HonestVault, 0, nil)
	opts.Keys, opts.Traits = keyOptions(seed), nil
	if seed/2%3 != 0 {
		opts.Traits = Traits{MidPull}
	}
	synctest.Test(t, func(t *testing.T) {
		c, err := NewCluster(seed, opts)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		err = c.RunKeys(*steps, opts.Keys)
		purged = c.purged
		if verbose {
			t.Logf("%+v\n%s", *opts.Keys, strings.Join(c.Trace(), "\n"))
		}
		if err != nil {
			trace := c.Trace()
			if len(trace) > 60 {
				trace = trace[len(trace)-60:]
			}
			t.Fatalf("seed %d failed (rerun: go test ./sim -run TestSimulationKeys -v -args -seed=%d):\n%v\n--- trace ---\n%s",
				seed, seed, err, strings.Join(trace, "\n"))
		}
	})
	return purged
}

// TestSimulationKeys runs random scenarios where devices renew the folder key
// around an untrusted node, one at a time or several at once, stop at any
// point, are lost for ever and are restored from the node.
func TestSimulationKeys(t *testing.T) {
	if *oneSeed != 0 {
		runKeys(t, uint64(*oneSeed), true)
		return
	}
	n := *seeds
	if testing.Short() {
		n = min(n, 10)
	}
	var purged atomic.Int64
	t.Cleanup(func() {
		t.Logf("%d scenarios, %d entries forgotten by the node", n, purged.Load())
		if !t.Failed() && n >= 10 && purged.Load() == 0 {
			t.Error("no scenario had the node forget a key")
		}
	})
	for s := *first; s < *first+n; s++ {
		t.Run(fmt.Sprint(s), func(t *testing.T) {
			t.Parallel()
			purged.Add(int64(runKeys(t, uint64(s), false)))
		})
	}
}
