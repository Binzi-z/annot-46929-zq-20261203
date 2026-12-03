package csp

import (
	"fmt"
	"sort"

	"example.com/service-pilot/s10/internal/catalog"
)

// OracleAvailability is an independent brute-force implementation: it
// enumerates the full Cartesian product of active domains (with fixes
// applied) and validates every edge at each leaf. It deliberately shares no
// search/pruning code with the backtracking solver, so tests can use it as
// the acceptance oracle — including cyclic catalogs with no global solution.
func OracleAvailability(cat *catalog.Catalog, comp *Component, fixes Assignment) *Availability {
	domains := make(map[catalog.GroupID][]catalog.ValueID, len(comp.Groups))
	for _, g := range comp.Groups {
		opts := cat.OptionsOfGroup(g) // canonical order
		vs := make([]catalog.ValueID, 0, len(opts))
		for _, o := range opts {
			if o.Active {
				vs = append(vs, o.ID)
			}
		}
		domains[g] = vs
	}

	avail := make(map[catalog.GroupID]map[catalog.ValueID]bool, len(comp.Groups))
	for g, vs := range domains {
		m := make(map[catalog.ValueID]bool, len(vs))
		for _, v := range vs {
			m[v] = false
		}
		avail[g] = m
	}

	for g, f := range fixes {
		if !comp.HasGroup(g) {
			continue
		}
		if !containsValue(domains[g], f) {
			return &Availability{Feasible: false, Available: avail}
		}
		domains[g] = []catalog.ValueID{f}
	}

	rel := make(map[catalog.EdgeID]map[string]bool, len(comp.Edges))
	for _, e := range comp.Edges {
		m := make(map[string]bool, len(e.AllowedPairs))
		for _, p := range e.AllowedPairs {
			m[pairKey(p.A, p.B)] = true
		}
		rel[e.ID] = m
	}

	res := &Availability{Available: avail}
	var leaves, edgeChecks int64
	var witness Assignment

	var enumerate func(idx int, a Assignment)
	enumerate = func(idx int, a Assignment) {
		if idx == len(comp.Groups) {
			leaves++
			valid := true
			for _, e := range comp.Edges {
				edgeChecks++
				va, okA := a[e.A]
				vb, okB := a[e.B]
				if !okA || !okB || !rel[e.ID][pairKey(va, vb)] {
					valid = false
					break
				}
			}
			if !valid {
				return
			}
			if witness == nil {
				witness = make(Assignment, len(a))
				for g, v := range a {
					witness[g] = v
				}
			}
			for g, v := range a {
				avail[g][v] = true
			}
			return
		}
		g := comp.Groups[idx]
		for _, v := range domains[g] {
			a[g] = v
			enumerate(idx+1, a)
		}
		delete(a, g)
	}
	enumerate(0, Assignment{})

	res.Feasible = witness != nil
	res.Witness = witness
	res.Stats = SolveStats{NodesVisited: leaves, EdgeEvaluations: edgeChecks}
	return res
}

// ValidateAssignment checks that a complete assignment uses active,
// correctly-grouped options and satisfies every catalog edge. It is used by
// tests and the report to audit the deterministic witness of a whole query
// (which spans every evaluated component).
func ValidateAssignment(cat *catalog.Catalog, a Assignment) []string {
	all := &Component{
		Groups: make([]catalog.GroupID, 0, len(cat.Groups)),
		Edges:  append([]*catalog.Edge(nil), componentEdgePtrs(cat)...),
	}
	for _, g := range cat.Groups {
		all.Groups = append(all.Groups, g.ID)
	}
	return ValidateComponentAssignment(cat, all, a)
}

func componentEdgePtrs(cat *catalog.Catalog) []*catalog.Edge {
	out := make([]*catalog.Edge, len(cat.Edges))
	for i := range cat.Edges {
		out[i] = &cat.Edges[i]
	}
	return out
}

// ValidateComponentAssignment validates an assignment covering exactly one
// component's groups and edges (the shape returned by ComputeAvailability).
func ValidateComponentAssignment(cat *catalog.Catalog, comp *Component, a Assignment) []string {
	var problems []string
	oidx := cat.OptionIndex()

	for _, g := range comp.Groups {
		v, ok := a[g]
		if !ok {
			problems = append(problems, fmt.Sprintf("group %q has no assignment", g))
			continue
		}
		o, ok := oidx[v]
		if !ok {
			problems = append(problems, fmt.Sprintf("group %q assigned unknown option %q", g, v))
			continue
		}
		if o.GroupID != g {
			problems = append(problems, fmt.Sprintf("option %q belongs to %q but assigned to %q", v, o.GroupID, g))
		}
		if !o.Active {
			problems = append(problems, fmt.Sprintf("option %q is discontinued", v))
		}
	}
	for _, e := range comp.Edges {
		va, okA := a[e.A]
		vb, okB := a[e.B]
		if !okA || !okB {
			problems = append(problems, fmt.Sprintf("edge %s (%s-%s) endpoint missing", e.ID, e.A, e.B))
			continue
		}
		allowed := false
		for _, p := range e.AllowedPairs {
			if p.A == va && p.B == vb {
				allowed = true
				break
			}
		}
		if !allowed {
			problems = append(problems, fmt.Sprintf("edge %s rejects pair (%s=%s, %s=%s)", e.ID, e.A, va, e.B, vb))
		}
	}
	return problems
}

// CanonicalWitnessFor is a test/report helper returning the lexicographically
// smallest assignment of an oracle result (the oracle already enumerates in
// canonical order), exposed for comparisons.
func CanonicalWitnessFor(a *Availability) Assignment {
	if a == nil {
		return nil
	}
	return a.Witness
}

// SortedGroupIDs returns group IDs sorted lexicographically (helper).
func SortedGroupIDs(gs []catalog.GroupID) []catalog.GroupID {
	out := append([]catalog.GroupID(nil), gs...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
