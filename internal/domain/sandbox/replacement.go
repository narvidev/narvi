package sandbox

// Replacement is what replaced a superseded gen, as sandbox_history records
// it (technical plan §3.2, §51.5). The claim that creates the new gen
// decides it.
type Replacement string

// Every Replacement.
const (
	// ReplacedBySpawn: a dead gen, spawned fresh with nothing lost: no turn
	// had been dispatched to it or to one before it.
	ReplacedBySpawn Replacement = "spawn"
	// ReplacedByFreshLineage: a dead gen, spawned fresh with the agent's
	// context and any work not pushed lost (§35.5, DecideFreshLineage).
	ReplacedByFreshLineage Replacement = "fresh_lineage"
	// ReplacedByForceRespawn: a gen still spawning, connecting, booting or
	// ready, given up on as stuck. The new gen is spawned fresh, so what the
	// agent knew is lost here too.
	ReplacedByForceRespawn Replacement = "force_respawn"
	// ReplacedByRestore: a dead gen, restored from its snapshot.
	ReplacedByRestore Replacement = "restore"
	// ReplacedByResume: a dead gen whose provider object was resumed.
	ReplacedByResume Replacement = "resume"
	// ReplacedByRotation: a gen rotated before its lifetime ran out (§35.3),
	// whether its snapshot was then restored or it was spawned fresh.
	ReplacedByRotation Replacement = "rotation"
)

// Replacements is every Replacement.
func Replacements() []Replacement {
	return []Replacement{
		ReplacedBySpawn, ReplacedByFreshLineage, ReplacedByForceRespawn,
		ReplacedByRestore, ReplacedByResume, ReplacedByRotation,
	}
}

// ReplacementFor is what a claim that applies trigger records for the gen it
// replaces, rotating being whether that gen was rotating: a rotation is why
// the gen went, whatever the claim then does. A plain spawn that turns out
// to start a fresh lineage is recorded as one afterwards, once
// DecideFreshLineage has said so.
func ReplacementFor(trigger TriggerKind, rotating bool) Replacement {
	if rotating {
		return ReplacedByRotation
	}
	return Replacement(trigger.String())
}
