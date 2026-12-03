// Package catalog defines the furniture desk-set catalog domain: groups of
// options, binary compatibility tables (allowed pairs between two groups),
// immutable catalog versions and the merchant batch-update path.
//
// All data in this module is synthetic; the package has no third-party
// dependencies.
package catalog

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
)

// GroupID identifies a choice group, e.g. "top" (桌板) or "set-0007.legs".
type GroupID string

// ValueID identifies one option value inside a group, e.g. "top-oak".
type ValueID string

// EdgeID identifies one compatibility table between two groups.
type EdgeID string

// Group is a choice variable: exactly one of its options is chosen in a
// complete desk set.
type Group struct {
	ID   GroupID `json:"id"`
	Name string  `json:"name"` // human-readable synthetic name
	Seq  int     `json:"seq"`  // canonical presentation/ordering position
}

// Option is one selectable value of a group. Active=false means the option has
// been discontinued (停售) by the merchant.
type Option struct {
	ID      ValueID `json:"id"`
	GroupID GroupID `json:"group_id"`
	Name    string  `json:"name"`
	Active  bool    `json:"active"`
	Seq     int     `json:"seq"`
}

// Pair is one allowed pair of values for an edge. A is a value of Edge.A and
// B is a value of Edge.B (the edge orientation is authoritative).
type Pair struct {
	A ValueID `json:"a"`
	B ValueID `json:"b"`
}

// Edge is a binary compatibility constraint with its explicit allowed-pair
// table. The graph whose vertices are groups and whose edges are Edges
// decomposes the catalog into independent connected components (chains,
// trees and small cycles).
type Edge struct {
	ID           EdgeID  `json:"id"`
	A            GroupID `json:"a"`
	B            GroupID `json:"b"`
	AllowedPairs []Pair  `json:"allowed_pairs"`
}

// Catalog is one immutable catalog version. A catalog is never mutated in
// place: batch updates clone the previous version, patch the clone and publish
// it as a new version.
type Catalog struct {
	Version int64    `json:"version"`
	Name    string   `json:"name"`
	Groups  []Group  `json:"groups"`
	Options []Option `json:"options"`
	Edges   []Edge   `json:"edges"`
}

// GroupIndex returns a lookup map of groups by ID.
func (c *Catalog) GroupIndex() map[GroupID]Group {
	m := make(map[GroupID]Group, len(c.Groups))
	for _, g := range c.Groups {
		m[g.ID] = g
	}
	return m
}

// OptionIndex returns a lookup map of options by ID.
func (c *Catalog) OptionIndex() map[ValueID]Option {
	m := make(map[ValueID]Option, len(c.Options))
	for _, o := range c.Options {
		m[o.ID] = o
	}
	return m
}

// EdgeIndex returns a lookup map of edges by ID.
func (c *Catalog) EdgeIndex() map[EdgeID]Edge {
	m := make(map[EdgeID]Edge, len(c.Edges))
	for _, e := range c.Edges {
		m[e.ID] = e
	}
	return m
}

// OptionsOfGroup returns the group's options in canonical order
// (Seq then ID).
func (c *Catalog) OptionsOfGroup(g GroupID) []Option {
	var out []Option
	for _, o := range c.Options {
		if o.GroupID == g {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Seq != out[j].Seq {
			return out[i].Seq < out[j].Seq
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Clone returns a deep copy of the catalog. Slices and pair tables are copied
// so patching the clone cannot touch a published snapshot.
func (c *Catalog) Clone() *Catalog {
	if c == nil {
		return nil
	}
	nc := &Catalog{Version: c.Version, Name: c.Name}
	nc.Groups = append([]Group(nil), c.Groups...)
	nc.Options = append([]Option(nil), c.Options...)
	nc.Edges = make([]Edge, len(c.Edges))
	for i, e := range c.Edges {
		nc.Edges[i] = e
		nc.Edges[i].AllowedPairs = append([]Pair(nil), e.AllowedPairs...)
	}
	return nc
}

// NormalizePairs deduplicates pairs and returns them in canonical sorted
// order. Pairs are compared in the edge's own orientation.
func NormalizePairs(pairs []Pair) []Pair {
	seen := make(map[Pair]bool, len(pairs))
	out := make([]Pair, 0, len(pairs))
	for _, p := range pairs {
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].A != out[j].A {
			return out[i].A < out[j].A
		}
		return out[i].B < out[j].B
	})
	return out
}

// ComponentLabel derives a short stable human-facing identifier for a
// connected component from its group IDs: the shared dotted prefix when the
// groups are namespaced (e.g. "set-0007.top" -> "set-0007"), otherwise a short
// content hash.
func ComponentLabel(groups []GroupID) string {
	if len(groups) == 0 {
		return "component"
	}
	ids := make([]string, len(groups))
	for i, g := range groups {
		ids[i] = string(g)
	}
	sort.Strings(ids)
	// Common prefix of all ids, then trim at the last '.' or '-' boundary so
	// "set-0007.top" yields "set-0007" rather than "set-0007.".
	prefix := ids[0]
	for _, s := range ids[1:] {
		for !strings.HasPrefix(s, prefix) {
			if prefix == "" {
				break
			}
			prefix = prefix[:len(prefix)-1]
		}
	}
	if cut := strings.LastIndexAny(prefix, ".-_"); cut >= 0 && cut > 0 {
		candidate := prefix[:cut]
		// Only accept the prefix if every group actually starts with it plus a
		// separator; the common-prefix loop already guarantees the prefix is a
		// prefix of every id, and cutting at a separator gives a clean label.
		if candidate != "" {
			return candidate
		}
	}
	sum := sha256.Sum256([]byte(strings.Join(ids, "|")))
	return "comp-" + hex.EncodeToString(sum[:4])
}
