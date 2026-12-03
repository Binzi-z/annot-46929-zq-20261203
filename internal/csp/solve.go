package csp

import (
	"sort"

	"example.com/service-pilot/s10/internal/catalog"
)

// SolveStats counts search work for one Availability computation (which runs
// one witness search plus one forced search per active option).
type SolveStats struct {
	SolveCalls      int   `json:"solve_calls"`
	NodesVisited    int64 `json:"nodes_visited"`
	EdgeEvaluations int64 `json:"edge_evaluations"`
}

// Availability is the result of answering "which values can still belong to
// at least one complete legal desk set".
type Availability struct {
	Feasible  bool                                         `json:"feasible"`
	Witness   Assignment                                   `json:"witness,omitempty"`
	Available map[catalog.GroupID]map[catalog.ValueID]bool `json:"-"`
	Stats     SolveStats                                   `json:"stats"`
}

func pairKey(a, b catalog.ValueID) string {
	return string(a) + "\x00" + string(b)
}

func containsValue(vs []catalog.ValueID, v catalog.ValueID) bool {
	for _, x := range vs {
		if x == v {
			return true
		}
	}
	return false
}

// solver is a complete backtracking search over one component. Variables are
// assigned in the component's canonical catalog order and values are tried in
// canonical (Seq, ID) order; the first complete assignment found is therefore
// the deterministic lexicographically-smallest legal combination.
type solver struct {
	comp   *Component
	order  []catalog.GroupID
	values map[catalog.GroupID][]catalog.ValueID // canonical active domains
	rel    map[catalog.EdgeID]map[string]bool    // oriented pair keys per edge
	adj    map[catalog.GroupID][]*catalog.Edge   // incident edges
	stats  SolveStats
}

func newSolver(cat *catalog.Catalog, comp *Component) *solver {
	s := &solver{
		comp:   comp,
		order:  append([]catalog.GroupID(nil), comp.Groups...),
		values: make(map[catalog.GroupID][]catalog.ValueID, len(comp.Groups)),
		rel:    make(map[catalog.EdgeID]map[string]bool, len(comp.Edges)),
		adj:    make(map[catalog.GroupID][]*catalog.Edge),
	}
	for _, g := range comp.Groups {
		opts := cat.OptionsOfGroup(g) // canonical (Seq, ID) order
		vs := make([]catalog.ValueID, 0, len(opts))
		for _, o := range opts {
			if o.Active {
				vs = append(vs, o.ID)
			}
		}
		s.values[g] = vs
	}
	for _, e := range comp.Edges {
		m := make(map[string]bool, len(e.AllowedPairs))
		for _, p := range e.AllowedPairs {
			m[pairKey(p.A, p.B)] = true
		}
		s.rel[e.ID] = m
		s.adj[e.A] = append(s.adj[e.A], e)
		s.adj[e.B] = append(s.adj[e.B], e)
	}
	return s
}

// allows checks whether (v1 for g1, v2 for g2) is an allowed pair on e,
// orienting the lookup according to the edge's stored A/B direction.
func (s *solver) allows(e *catalog.Edge, g1 catalog.GroupID, v1 catalog.ValueID, g2 catalog.GroupID, v2 catalog.ValueID) bool {
	var key string
	switch {
	case g1 == e.A && g2 == e.B:
		key = pairKey(v1, v2)
	case g1 == e.B && g2 == e.A:
		key = pairKey(v2, v1)
	default:
		return false
	}
	return s.rel[e.ID][key]
}

// solve finds the canonical witness consistent with fixes (current selection)
// and an optional force assignment (e.g. "candidate value for this group").
// It returns false when no complete assignment exists.
func (s *solver) solve(fixes, force Assignment) (Assignment, bool) {
	s.stats.SolveCalls++
	dom := make(map[catalog.GroupID][]catalog.ValueID, len(s.order))
	for _, g := range s.order {
		vs := append([]catalog.ValueID(nil), s.values[g]...)
		if f, ok := fixes[g]; ok {
			if !containsValue(vs, f) {
				return nil, false // fixed value discontinued or otherwise outside the active domain
			}
			vs = []catalog.ValueID{f}
		}
		if f, ok := force[g]; ok {
			if !containsValue(vs, f) {
				return nil, false
			}
			vs = []catalog.ValueID{f}
		}
		dom[g] = vs
	}
	assign := Assignment{}
	return s.dfs(0, assign, dom)
}

func (s *solver) dfs(idx int, assign Assignment, dom map[catalog.GroupID][]catalog.ValueID) (Assignment, bool) {
	s.stats.NodesVisited++
	if idx == len(s.order) {
		out := make(Assignment, len(assign))
		for g, v := range assign {
			out[g] = v
		}
		return out, true
	}

	g := s.order[idx]
	for _, v := range dom[g] {
		assign[g] = v

		// Forward checking: narrow every still-unassigned neighbor domain using
		// the newly assigned value; re-check already assigned neighbors.
		ndom := make(map[catalog.GroupID][]catalog.ValueID, len(dom))
		for h, vs := range dom {
			if h != g {
				ndom[h] = vs // share backing arrays; replaced only when filtered
			}
		}
		branchOK := true
		for _, e := range s.adj[g] {
			h := e.B
			if h == g {
				h = e.A // self-loop cannot occur in this domain model
			}
			if hv, assigned := assign[h]; assigned {
				s.stats.EdgeEvaluations++
				if !s.allows(e, g, v, h, hv) {
					branchOK = false
					break
				}
				continue
			}
			current := ndom[h]
			filtered := make([]catalog.ValueID, 0, len(current))
			for _, w := range current {
				s.stats.EdgeEvaluations++
				if s.allows(e, h, w, g, v) {
					filtered = append(filtered, w)
				}
			}
			ndom[h] = filtered
			if len(filtered) == 0 {
				branchOK = false
				break
			}
		}

		if branchOK {
			if sol, found := s.dfs(idx+1, assign, ndom); found {
				return sol, true
			}
		}
		delete(assign, g)
	}
	return nil, false
}

// ComputeAvailability solves the component once for the current fixes to get
// feasibility and the deterministic witness, then forces each active value
// in turn to decide its availability. A value is available exactly when at
// least one complete assignment satisfies every edge, every fix and that
// value.
func ComputeAvailability(cat *catalog.Catalog, comp *Component, fixes Assignment) *Availability {
	s := newSolver(cat, comp)
	res := &Availability{Available: make(map[catalog.GroupID]map[catalog.ValueID]bool, len(comp.Groups))}
	for _, g := range s.order {
		m := make(map[catalog.ValueID]bool, len(s.values[g]))
		for _, v := range s.values[g] {
			m[v] = false
		}
		res.Available[g] = m
	}

	witness, feasible := s.solve(fixes, nil)
	res.Feasible = feasible
	res.Witness = witness
	if !feasible {
		// Every forced search below would fail too; all active values are
		// unavailable under the current fixes.
		res.Stats = s.stats
		return res
	}

	for _, g := range s.order {
		for _, v := range s.values[g] {
			_, ok := s.solve(fixes, Assignment{g: v})
			res.Available[g][v] = ok
		}
	}
	res.Stats = s.stats
	return res
}

// SortedAvailableValues returns the available values of a group in canonical
// order (helper for tests and reporting).
func SortedAvailableValues(a *Availability, g catalog.GroupID) []catalog.ValueID {
	m := a.Available[g]
	var out []catalog.ValueID
	for v, ok := range m {
		if ok {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
