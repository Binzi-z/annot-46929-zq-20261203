// Package csp decomposes a catalog into independent connected components and
// solves the binary constraint problem "one value per group, every edge's
// allowed pair respected, plus fixed selections".
//
// The solver is a complete deterministic backtracking search with forward
// checking; the package also ships an independent brute-force oracle used by
// acceptance tests to cross-check availability results, including cyclic
// catalogs where every edge is locally satisfiable but the cycle has no
// global solution.
package csp

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"example.com/service-pilot/s10/internal/catalog"
)

// Assignment maps each group in scope to its chosen value.
type Assignment map[catalog.GroupID]catalog.ValueID

// Component is one connected piece of the group/edge graph. Groups with no
// edges are singleton components.
type Component struct {
	// Key is the order-independent identity of the group set.
	Key string
	// ID is a short stable display label (shared namespace prefix or hash).
	ID string
	// Groups are the component's groups in canonical catalog order.
	Groups []catalog.GroupID
	// Edges are the component's constraints in canonical catalog order.
	Edges []*catalog.Edge
}

// HasGroup reports whether g belongs to the component.
func (c *Component) HasGroup(g catalog.GroupID) bool {
	for _, x := range c.Groups {
		if x == g {
			return true
		}
	}
	return false
}

// Decompose splits the catalog graph into connected components. Component
// order follows the catalog's group order (first encounter), which is
// deterministic for an immutable catalog version.
func Decompose(cat *catalog.Catalog) []*Component {
	adj := make(map[catalog.GroupID]map[catalog.GroupID][]*catalog.Edge)
	for i := range cat.Edges {
		e := &cat.Edges[i]
		if adj[e.A] == nil {
			adj[e.A] = map[catalog.GroupID][]*catalog.Edge{}
		}
		if adj[e.B] == nil {
			adj[e.B] = map[catalog.GroupID][]*catalog.Edge{}
		}
		adj[e.A][e.B] = append(adj[e.A][e.B], e)
		adj[e.B][e.A] = append(adj[e.B][e.A], e)
	}

	visited := make(map[catalog.GroupID]bool)
	var comps []*Component
	for _, g := range cat.Groups {
		if visited[g.ID] {
			continue
		}
		// BFS over the undirected graph.
		var members []catalog.GroupID
		queue := []catalog.GroupID{g.ID}
		visited[g.ID] = true
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			members = append(members, cur)
			for nb := range adj[cur] {
				if !visited[nb] {
					visited[nb] = true
					queue = append(queue, nb)
				}
			}
		}

		memberSet := make(map[catalog.GroupID]bool, len(members))
		for _, m := range members {
			memberSet[m] = true
		}
		// Preserve canonical catalog group order inside the component.
		var orderedGroups []catalog.GroupID
		for _, gg := range cat.Groups {
			if memberSet[gg.ID] {
				orderedGroups = append(orderedGroups, gg.ID)
			}
		}
		var edges []*catalog.Edge
		seenEdge := make(map[catalog.EdgeID]bool)
		for _, gid := range orderedGroups {
			for _, neighborEdges := range adj[gid] {
				for _, e := range neighborEdges {
					if seenEdge[e.ID] {
						continue
					}
					if memberSet[e.A] && memberSet[e.B] {
						seenEdge[e.ID] = true
						edges = append(edges, e)
					}
				}
			}
		}
		// Edges were discovered while walking groups in catalog order; sort by
		// ID for a stable representation.
		sort.Slice(edges, func(i, j int) bool { return edges[i].ID < edges[j].ID })

		keyParts := make([]string, len(orderedGroups))
		for i, g := range orderedGroups {
			keyParts[i] = string(g)
		}
		sort.Strings(keyParts)
		comps = append(comps, &Component{
			Key:    strings.Join(keyParts, "|"),
			ID:     catalog.ComponentLabel(orderedGroups),
			Groups: orderedGroups,
			Edges:  edges,
		})
	}
	return comps
}

// ComponentFingerprint hashes every piece of catalog content that can affect
// solving this component: group identities, option identities/active flags
// and the exact compatibility tables. It is the content-addressed cache key
// basis; a change to one component changes only that component's fingerprint.
func ComponentFingerprint(cat *catalog.Catalog, comp *Component) string {
	var b strings.Builder
	b.WriteString("groups=")
	gs := append([]catalog.GroupID(nil), comp.Groups...)
	sort.Slice(gs, func(i, j int) bool { return gs[i] < gs[j] })
	for i, g := range gs {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(string(g))
	}
	b.WriteString("\noptions=\n")
	opts := make([]catalog.Option, 0)
	gset := make(map[catalog.GroupID]bool, len(comp.Groups))
	for _, g := range comp.Groups {
		gset[g] = true
	}
	for _, o := range cat.Options {
		if gset[o.GroupID] {
			opts = append(opts, o)
		}
	}
	sort.Slice(opts, func(i, j int) bool { return opts[i].ID < opts[j].ID })
	for _, o := range opts {
		fmt.Fprintf(&b, "%s|%s|active=%t|seq=%d\n", o.ID, o.GroupID, o.Active, o.Seq)
	}
	b.WriteString("edges=\n")
	es := append([]*catalog.Edge(nil), comp.Edges...)
	sort.Slice(es, func(i, j int) bool { return es[i].ID < es[j].ID })
	for _, e := range es {
		fmt.Fprintf(&b, "%s|%s|%s|", e.ID, e.A, e.B)
		pairs := append([]catalog.Pair(nil), e.AllowedPairs...)
		sort.Slice(pairs, func(i, j int) bool {
			if pairs[i].A != pairs[j].A {
				return pairs[i].A < pairs[j].A
			}
			return pairs[i].B < pairs[j].B
		})
		for _, p := range pairs {
			fmt.Fprintf(&b, "%s:%s;", p.A, p.B)
		}
		b.WriteByte('\n')
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// FixSignature canonicalizes a local selection (group->value) for cache keys.
func FixSignature(fixes Assignment) string {
	if len(fixes) == 0 {
		return "none"
	}
	gs := make([]catalog.GroupID, 0, len(fixes))
	for g := range fixes {
		gs = append(gs, g)
	}
	sort.Slice(gs, func(i, j int) bool { return gs[i] < gs[j] })
	var b strings.Builder
	for _, g := range gs {
		fmt.Fprintf(&b, "%s=%s;", g, fixes[g])
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}
