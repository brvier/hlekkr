package sim

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
)

// Trait is something out of the ordinary that a scenario may have.
type Trait string

const (
	// The settings of the folder change on the way, on any device.
	Types    Trait = "types"    // it only sends, or only receives
	Patterns Trait = "patterns" // exclusion patterns come and go
	Limits   Trait = "limits"   // nothing larger than a limit is exchanged
	Hold     Trait = "hold"     // nothing at all is, on the current network
	Unshare  Trait = "unshare"  // two devices stop sharing it, then share it again
	Guard    Trait = "guard"    // a few deletions are enough to need a confirmation

	// Something comes back from an earlier day.
	Rejoin       Trait = "rejoin"       // a device that had left the folder, its index forgotten
	Restore      Trait = "restore"      // the index of a device, put back without its files
	Snapshot     Trait = "snapshot"     // a whole device, or old copies of its files
	NodeSnapshot Trait = "nodesnapshot" // the untrusted node

	// The machines are not all alike.
	NoPermissions Trait = "noperm"     // a storage that keeps no permissions
	FoldCase      Trait = "foldcase"   // a disk for which case makes no difference
	NoExchange    Trait = "noexchange" // disks that cannot swap two entries in one step
	Skew          Trait = "skew"       // clocks that disagree
	Faults        Trait = "faults"     // disk operations that fail
	PowerCut      Trait = "powercut"   // a crash loses what no sync wrote to the disk
	Unplug        Trait = "unplug"     // the disk of the folder goes away and comes back

	// The users do more than writing one file at a time and waiting.
	Clash   Trait = "clash"   // files, directories and links take the same names
	InPlace Trait = "inplace" // files are appended to, or rewritten without being replaced
	Undo    Trait = "undo"    // a file gets one of its earlier contents back
	Again   Trait = "again"   // what one of them removed is put back by any other
	Resolve Trait = "resolve" // conflicts are settled as they are found
	MidScan Trait = "midscan" // changes made during a scan
	MidPull Trait = "midpull" // changes made during a pull
	// Names that leave no room for what a conflict copy adds to them.
	LongNames Trait = "longnames"
)

// AllTraits lists the traits, in the order in which they are written.
var AllTraits = Traits{
	Types, Patterns, Limits, Hold, Unshare, Guard,
	Rejoin, Restore, Snapshot, NodeSnapshot,
	NoPermissions, FoldCase, NoExchange, Skew, Faults, PowerCut, Unplug,
	Clash, InPlace, Undo, Again, Resolve, MidScan, MidPull, LongNames,
}

// Traits are what is out of the ordinary in a scenario.
type Traits []Trait

// Has reports whether a trait is one of them.
func (t Traits) Has(trait Trait) bool { return slices.Contains(t, trait) }

func (t Traits) String() string {
	names := make([]string, len(t))
	for i, trait := range t {
		names[i] = string(trait)
	}
	return strings.Join(names, ",")
}

// Without returns the traits that leave does not have.
func (t Traits) Without(leave Traits) Traits {
	return slices.DeleteFunc(slices.Clone(t), leave.Has)
}

// ParseTraits reads names separated by commas.
func ParseTraits(s string) (Traits, error) {
	var out Traits
	for name := range strings.SplitSeq(s, ",") {
		if name == "" {
			continue
		}
		if !AllTraits.Has(Trait(name)) {
			return nil, fmt.Errorf("unknown trait %q, expected some of %s", name, AllTraits)
		}
		out = append(out, Trait(name))
	}
	return out, nil
}

// Draw chooses the traits of a seed: four at most, so that the trace of a
// failure can still be read. They come from a source of their own: leaving one
// out changes nothing in the scenarios that do not have it.
func Draw(seed uint64) Traits {
	rng := rand.New(rand.NewPCG(seed, 0x747261697473))
	drawn := rng.Perm(len(AllTraits))[:rng.IntN(5)]
	slices.Sort(drawn)
	var out Traits
	for _, i := range drawn {
		out = append(out, AllTraits[i])
	}
	return out
}
