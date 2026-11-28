// Package metadata reconciles the conflicting descriptions of a preservation
// set: channel layouts, per-copy format claims and the picture-linked colour
// labels carried in iXML chunks.
//
// Two rules shape this package.  First, a channel layout is only usable when
// it names every channel exactly once and maps onto the target layout; when it
// is unknown or incomplete Reconcile refuses rather than silently reordering
// audio.  Second, colour labels are a separate namespace: they are recorded,
// conflicts are kept verbatim and resolved by an explicit policy, and they are
// never consulted when building the channel map.
package metadata

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"sort"
	"strings"

	"github.com/clearliu/archivectl/internal/catalog"
	"github.com/clearliu/archivectl/internal/fault"
)

// MaxIXMLBytes bounds the iXML document a single copy may contribute.
const MaxIXMLBytes = 1 << 20 // 1 MiB

// Policy selects which claim wins when copies disagree.
type Policy string

const (
	// PolicyManifest prefers the top-level manifest claim.
	PolicyManifest Policy = "manifest"
	// PolicyPrimary prefers the primary copy's own claim.
	PolicyPrimary Policy = "primary"
)

// Valid reports whether p is a recognised policy.
func (p Policy) Valid() bool { return p == PolicyManifest || p == PolicyPrimary }

// Facts are the format properties observed in a copy's container.
type Facts struct {
	Channels   int
	SampleRate uint32
	Bits       int
}

// Input is everything Reconcile needs.
type Input struct {
	Manifest *catalog.Manifest
	Policy   Policy
	// IXML holds each copy's raw iXML chunk, keyed by copy ID.
	IXML map[string][]byte
	// Observed holds the container facts actually read from each copy.
	Observed map[string]Facts
}

// Attributed is one claimed value and the copy that claimed it.
type Attributed struct {
	Copy  string
	Value string
}

// Conflict records a disagreement that was resolved by policy.  Originals
// keeps every claimed value so the manifest can show what was overridden.
type Conflict struct {
	Field     string
	Originals []Attributed
	Kept      Attributed
	Policy    Policy
}

// ColourTag is a resolved picture link for one channel.
type ColourTag struct {
	Channel   int
	Label     string
	Copy      string
	Conflict  bool
	Originals []Attributed
}

// Resolution is the reconciled metadata handed to later stages.
type Resolution struct {
	LayoutName     string
	SourceChannels int
	TargetChannels int
	// ChannelMap maps source channel index -> target channel index.  It is
	// derived solely from layout claims, never from colour labels.
	ChannelMap []int
	Colours    []ColourTag
	Conflicts  []Conflict
	// Notes retains human-readable observations that did not fail the run.
	Notes []string
}

// targetLayouts is the closed vocabulary of delivery layouts.
var targetLayouts = map[string][]string{
	"mono":   {"M"},
	"stereo": {"L", "R"},
	"quad":   {"L", "R", "Ls", "Rs"},
	"5.1":    {"L", "R", "C", "LFE", "Ls", "Rs"},
}

// roleAliases normalises the role spellings found in historic manifests.
var roleAliases = map[string]string{
	"l": "L", "left": "L",
	"r": "R", "right": "R",
	"c": "C", "center": "C", "centre": "C",
	"lfe": "LFE", "sub": "LFE", "subwoofer": "LFE",
	"ls": "Ls", "left_surround": "Ls", "leftsurround": "Ls", "surround_left": "Ls",
	"rs": "Rs", "right_surround": "Rs", "rightsurround": "Rs", "surround_right": "Rs",
	"m": "M", "mono": "M",
}

// Reconcile resolves layout, colour and format claims.  A layout that cannot
// be mapped returns a conflict fault; colour disagreements never do.
func Reconcile(in Input) (*Resolution, error) {
	if in.Manifest == nil {
		return nil, fault.Formatf("metadata", "nil manifest")
	}
	pol := in.Policy
	if pol == "" {
		pol = PolicyManifest
	}
	if !pol.Valid() {
		return nil, fault.Formatf("metadata", "unknown policy %q (want manifest or primary)", pol)
	}
	tgt := in.Manifest.Target
	roles, ok := targetLayouts[strings.ToLower(tgt.Layout)]
	if !ok {
		return nil, fault.Formatf("metadata", "target layout %q is not a known delivery layout", tgt.Layout)
	}
	if len(roles) != tgt.Channels {
		return nil, fault.Formatf("metadata", "target layout %q has %d roles but %d channels", tgt.Layout, len(roles), tgt.Channels)
	}

	res := &Resolution{LayoutName: tgt.Layout, TargetChannels: tgt.Channels}
	primary := ""
	for _, c := range in.Manifest.Copies {
		if c.Role == "primary" {
			primary = c.ID
		}
	}

	// --- format claims: record, and note disagreements without renaming audio.
	factsFor := map[string]Facts{}
	for _, c := range in.Manifest.Copies {
		f, has := in.Observed[c.ID]
		if !has {
			continue
		}
		factsFor[c.ID] = f
		if c.Channels != nil && *c.Channels != f.Channels {
			res.Notes = append(res.Notes, fmt.Sprintf("copy %s claims %d channels, container has %d", c.ID, *c.Channels, f.Channels))
		}
		if c.SampleRate != nil && *c.SampleRate != f.SampleRate {
			res.Notes = append(res.Notes, fmt.Sprintf("copy %s claims %d Hz, container has %d Hz", c.ID, *c.SampleRate, f.SampleRate))
		}
	}
	primaryFacts, hasPrimary := factsFor[primary]
	if !hasPrimary {
		if len(factsFor) == 0 {
			return nil, fault.Formatf("metadata", "no copy format could be observed")
		}
		res.Notes = append(res.Notes, "primary copy format unavailable, using first observed copy")
		// deterministically choose the first copy with facts
		ids := make([]string, 0, len(factsFor))
		for id := range factsFor {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		primaryFacts = factsFor[ids[0]]
	}

	// --- layout reconciliation.
	claim, conflict, err := pickLayout(in, pol, primary)
	if err != nil {
		return nil, err
	}
	if conflict != nil {
		res.Conflicts = append(res.Conflicts, *conflict)
	}
	res.SourceChannels = claim.Channels
	if claim.Channels != primaryFacts.Channels {
		return nil, &fault.Error{
			Kind:  fault.KindConflict,
			Stage: "metadata",
			Message: fmt.Sprintf("layout %q declares %d channels but canonical copy %s has %d; refusing to reorder audio",
				claim.Name, claim.Channels, primary, primaryFacts.Channels),
		}
	}
	if claim.Channels != tgt.Channels {
		return nil, &fault.Error{
			Kind:  fault.KindConflict,
			Stage: "metadata",
			Message: fmt.Sprintf("source layout %q has %d channels but target %q has %d; refusing to drop or invent channels",
				claim.Name, claim.Channels, tgt.Layout, tgt.Channels),
		}
	}
	cmap, err := buildChannelMap(claim, roles)
	if err != nil {
		return nil, err
	}
	res.ChannelMap = cmap

	// --- colour labels, resolved independently of the channel map.
	colours, conflicts, err := resolveColours(in, pol, primary)
	if err != nil {
		return nil, err
	}
	res.Colours = colours
	res.Conflicts = append(res.Conflicts, conflicts...)
	return res, nil
}

// layoutCandidate is a layout claim plus the copy that made it.
type layoutCandidate struct {
	catalog.LayoutClaim
	Copy string
}

func pickLayout(in Input, pol Policy, primary string) (catalog.LayoutClaim, *Conflict, error) {
	hasManifestClaim := in.Manifest.Layout.Channels > 0
	var chosen layoutCandidate
	switch pol {
	case PolicyPrimary:
		// Prefer the primary copy's own claim; if it declares none, the
		// manifest claim is the primary's effective claim by definition.
		found := false
		for _, c := range in.Manifest.Copies {
			if c.ID == primary && c.Layout != nil {
				chosen = layoutCandidate{LayoutClaim: *c.Layout, Copy: c.ID}
				found = true
				break
			}
		}
		if !found && hasManifestClaim {
			chosen = layoutCandidate{LayoutClaim: in.Manifest.Layout, Copy: ""}
			found = true
		}
		if !found {
			return catalog.LayoutClaim{}, nil, fault.New(fault.KindConflict, "metadata",
				"policy=primary requested but neither the primary copy nor the manifest declares a layout")
		}
	default:
		if !hasManifestClaim {
			return catalog.LayoutClaim{}, nil, fault.New(fault.KindConflict, "metadata",
				"policy=manifest requested but no manifest-level layout is declared")
		}
		chosen = layoutCandidate{LayoutClaim: in.Manifest.Layout, Copy: ""}
	}
	var cands []layoutCandidate
	if hasManifestClaim {
		cands = append(cands, layoutCandidate{LayoutClaim: in.Manifest.Layout, Copy: ""})
	}
	for _, c := range in.Manifest.Copies {
		if c.Layout != nil {
			cands = append(cands, layoutCandidate{LayoutClaim: *c.Layout, Copy: c.ID})
		}
	}
	// Detect disagreement on the concrete map so we can surface it.
	var conflict *Conflict
	distinct := map[string]bool{}
	for _, c := range cands {
		distinct[layoutFingerprint(c.LayoutClaim)] = true
	}
	if len(distinct) > 1 {
		originals := make([]Attributed, 0, len(cands))
		for _, c := range cands {
			id := c.Copy
			if id == "" {
				id = "manifest"
			}
			originals = append(originals, Attributed{Copy: id, Value: describeLayout(c.LayoutClaim)})
		}
		keptID := chosen.Copy
		if keptID == "" {
			keptID = "manifest"
		}
		conflict = &Conflict{Field: "layout", Originals: originals, Kept: Attributed{Copy: keptID, Value: describeLayout(chosen.LayoutClaim)}, Policy: pol}
	}
	return chosen.LayoutClaim, conflict, nil
}

func describeLayout(l catalog.LayoutClaim) string {
	keys := make([]string, 0, len(l.Map))
	for k := range l.Map {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, k+":"+l.Map[k])
	}
	return fmt.Sprintf("%s[%d]{%s}", l.Name, l.Channels, strings.Join(parts, ","))
}

func layoutFingerprint(l catalog.LayoutClaim) string {
	return describeLayout(l) + fmt.Sprintf("/ch=%d", l.Channels)
}

// buildChannelMap validates a layout claim against the delivery role order and
// returns source -> target indexes.
func buildChannelMap(claim catalog.LayoutClaim, roles []string) ([]int, error) {
	if claim.Channels < 1 || claim.Channels > 8 {
		return nil, fault.New(fault.KindConflict, "metadata",
			fmt.Sprintf("layout channel count %d is outside 1..8", claim.Channels))
	}
	if len(claim.Map) != claim.Channels {
		return nil, fault.New(fault.KindConflict, "metadata",
			fmt.Sprintf("layout %q names %d channels but declares %d; refusing silent reorder", claim.Name, len(claim.Map), claim.Channels))
	}
	targetIndex := map[string]int{}
	for i, r := range roles {
		targetIndex[r] = i
	}
	cmap := make([]int, claim.Channels)
	seenTarget := make([]bool, len(roles))
	for src := 0; src < claim.Channels; src++ {
		raw, ok := claim.Map[fmt.Sprintf("%d", src)]
		if !ok {
			return nil, fault.New(fault.KindConflict, "metadata",
				fmt.Sprintf("layout %q has no role for source channel %d; refusing silent reorder", claim.Name, src))
		}
		role, ok := roleAliases[strings.ToLower(strings.TrimSpace(raw))]
		if !ok {
			return nil, fault.New(fault.KindConflict, "metadata",
				fmt.Sprintf("layout %q assigns unknown role %q to channel %d", claim.Name, raw, src))
		}
		ti, ok := targetIndex[role]
		if !ok {
			return nil, fault.New(fault.KindConflict, "metadata",
				fmt.Sprintf("layout %q role %q has no place in target layout", claim.Name, role))
		}
		if seenTarget[ti] {
			return nil, fault.New(fault.KindConflict, "metadata",
				fmt.Sprintf("layout %q assigns role %q more than once; mapping is ambiguous", claim.Name, role))
		}
		seenTarget[ti] = true
		cmap[src] = ti
	}
	for ti, seen := range seenTarget {
		if !seen {
			return nil, fault.New(fault.KindConflict, "metadata",
				fmt.Sprintf("layout %q leaves target role %q unassigned", claim.Name, roles[ti]))
		}
	}
	return cmap, nil
}

// ixmlColour is one colour label parsed from an iXML chunk.
type ixmlColour struct {
	Channel int
	Label   string
}

// parseIXMLColours extracts <COLOR channel="n">label</COLOR> elements from an
// iXML document.  Matching is case-insensitive on element and attribute names
// because historic recorders disagree.  Malformed XML is a format fault.
func parseIXMLColours(raw []byte) ([]ixmlColour, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > MaxIXMLBytes {
		return nil, fault.Formatf("metadata", "iXML document is %d bytes, limit %d", len(raw), MaxIXMLBytes)
	}
	dec := xml.NewDecoder(bytes.NewReader(raw))
	dec.Strict = true
	var out []ixmlColour
	for {
		tok, err := dec.Token()
		if err != nil {
			if err.Error() == "EOF" {
				break
			}
			return nil, fault.New(fault.KindFormat, "metadata", fmt.Sprintf("parse iXML: %v", err))
		}
		start, ok := tok.(xml.StartElement)
		if !ok || !strings.EqualFold(start.Name.Local, "color") && !strings.EqualFold(start.Name.Local, "colour") {
			continue
		}
		var chStr, label string
		for _, a := range start.Attr {
			if strings.EqualFold(a.Name.Local, "channel") {
				chStr = strings.TrimSpace(a.Value)
			}
		}
		var text string
		if err := dec.DecodeElement(&text, &start); err != nil {
			return nil, fault.New(fault.KindFormat, "metadata", fmt.Sprintf("parse iXML colour: %v", err))
		}
		label = strings.TrimSpace(text)
		if label == "" {
			return nil, fault.New(fault.KindFormat, "metadata", "iXML colour element has an empty label")
		}
		if chStr == "" {
			return nil, fault.New(fault.KindFormat, "metadata", "iXML colour element has no channel attribute")
		}
		var ch int
		if _, err := fmt.Sscanf(chStr, "%d", &ch); err != nil {
			return nil, fault.New(fault.KindFormat, "metadata", fmt.Sprintf("iXML colour channel %q is not an integer", chStr))
		}
		if ch < 0 || ch > 7 {
			return nil, fault.New(fault.KindFormat, "metadata", fmt.Sprintf("iXML colour channel %d outside 0..7", ch))
		}
		out = append(out, ixmlColour{Channel: ch, Label: label})
	}
	return out, nil
}

func resolveColours(in Input, pol Policy, primary string) ([]ColourTag, []Conflict, error) {
	type claim struct {
		copy  string
		label string
	}
	perChannel := map[int][]claim{}
	add := func(copyID string, ch int, label string) {
		perChannel[ch] = append(perChannel[ch], claim{copy: copyID, label: label})
	}
	for _, c := range in.Manifest.Copies {
		raw := in.IXML[c.ID]
		if len(raw) == 0 {
			continue
		}
		cols, err := parseIXMLColours(raw)
		if err != nil {
			return nil, nil, err
		}
		for _, col := range cols {
			add(c.ID, col.Channel, col.Label)
		}
	}
	for _, t := range in.Manifest.ColorTags {
		add(t.Copy, t.Channel, t.Label)
	}

	channels := make([]int, 0, len(perChannel))
	for ch := range perChannel {
		channels = append(channels, ch)
	}
	sort.Ints(channels)

	var tags []ColourTag
	var conflicts []Conflict
	for _, ch := range channels {
		claims := perChannel[ch]
		sort.SliceStable(claims, func(i, j int) bool {
			if (claims[i].copy == primary) != (claims[j].copy == primary) {
				return claims[i].copy == primary
			}
			return claims[i].copy < claims[j].copy
		})
		distinct := map[string]bool{}
		originals := make([]Attributed, 0, len(claims))
		for _, c := range claims {
			distinct[c.label] = true
			originals = append(originals, Attributed{Copy: c.copy, Value: c.label})
		}
		// Selection rule: under policy=manifest an explicit colour claim in
		// the manifest outranks any claim carried inside a copy's iXML; under
		// policy=primary the primary copy's claim wins.  Ties fall back to the
		// primary copy and then to copy ID order, so selection is deterministic.
		selected := claims[0]
		switch pol {
		case PolicyManifest:
			for _, c := range claims {
				if manifestClaimsColour(in.Manifest, c.copy, ch) {
					selected = c
					break
				}
			}
		case PolicyPrimary:
			for _, c := range claims {
				if c.copy == primary {
					selected = c
					break
				}
			}
		}
		tag := ColourTag{Channel: ch, Label: selected.label, Copy: selected.copy}
		if len(distinct) > 1 {
			tag.Conflict = true
			tag.Originals = originals
			conflicts = append(conflicts, Conflict{
				Field:     fmt.Sprintf("color[%d]", ch),
				Originals: originals,
				Kept:      Attributed{Copy: selected.copy, Value: selected.label},
				Policy:    pol,
			})
		}
		tags = append(tags, tag)
	}
	return tags, conflicts, nil
}

func manifestClaimsColour(m *catalog.Manifest, copyID string, ch int) bool {
	for _, t := range m.ColorTags {
		if t.Copy == copyID && t.Channel == ch {
			return true
		}
	}
	return false
}
