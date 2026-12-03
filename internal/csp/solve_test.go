package csp_test

import (
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"example.com/service-pilot/s10/internal/catalog"
	"example.com/service-pilot/s10/internal/csp"
)

// taskSamplePath resolves task/sample.json from the package test working dir
// (internal/csp -> ../../task/sample.json).
func taskSamplePath(t *testing.T) string {
	t.Helper()
	p := filepath.Join("..", "..", "task", "sample.json")
	if _, err := os.Stat(p); err != nil {
		t.Skipf("task/sample.json not found at %s: %v", p, err)
	}
	return p
}

// TestTaskSampleTriangleNoGlobalSolution drives the exact shipped
// task/sample.json fixture: three groups, binary values, "different on every
// edge" triangle. Each edge table is non-empty (edge-local solutions exist)
// but the cycle has no global assignment — the core trap the acceptance
// calls out. The deterministic solver and the independent exhaustive oracle
// must agree: infeasible, every active value unavailable.
func TestTaskSampleTriangleNoGlobalSolution(t *testing.T) {
	spec, err := catalog.LoadSampleSpec(taskSamplePath(t))
	if err != nil {
		t.Fatalf("load sample: %v", err)
	}
	cat, err := catalog.CatalogFromSample(spec)
	if err != nil {
		t.Fatalf("build catalog: %v", err)
	}
	if len(cat.Groups) != 3 || len(cat.Edges) != 3 {
		t.Fatalf("expected 3 groups/3 edges, got %d groups %d edges", len(cat.Groups), len(cat.Edges))
	}

	// Every edge alone has allowed pairs (each edge is locally solvable).
	for _, e := range cat.Edges {
		if len(e.AllowedPairs) == 0 {
			t.Errorf("edge %s has empty compatibility table", e.ID)
		}
	}

	comps := csp.Decompose(cat)
	if len(comps) != 1 {
		t.Fatalf("triangle must be one component, got %d", len(comps))
	}
	comp := comps[0]

	solverRes := csp.ComputeAvailability(cat, comp, nil)
	oracleRes := csp.OracleAvailability(cat, comp, nil)

	if solverRes.Feasible {
		t.Errorf("solver: contradictory triangle reported feasible, witness=%v", solverRes.Witness)
	}
	if oracleRes.Feasible {
		t.Errorf("oracle: contradictory triangle reported feasible, witness=%v", oracleRes.Witness)
	}
	// 2^3 = 8 cartesian assignments; none satisfies all three != edges.
	if oracleRes.Stats.NodesVisited != 8 {
		t.Errorf("oracle enumerated %d leaves, want 8", oracleRes.Stats.NodesVisited)
	}
	for g := range solverRes.Available {
		for v, avail := range solverRes.Available[g] {
			if avail {
				t.Errorf("solver marks %s=%s available in globally-unsolvable triangle", g, v)
			}
			if oracleRes.Available[g][v] {
				t.Errorf("oracle marks %s=%s available", g, v)
			}
		}
	}
	if problems := csp.ValidateComponentAssignment(cat, comp, solverRes.Witness); solverRes.Witness != nil && len(problems) != 0 {
		t.Errorf("unexpected witness for infeasible result; problems=%v", problems)
	}
}

// TestSatisfiableCycleCanonicalWitness checks the consistent equality
// triangle: both all-0 and all-1 assignments exist, every value is available,
// and both engines return the same deterministic lexicographically-smallest
// witness.
func TestSatisfiableCycleCanonicalWitness(t *testing.T) {
	spec := &catalog.SampleSpec{
		Rule:   "equal values on each edge",
		Values: []int{0, 1},
		Groups: []string{"top", "legs", "drawer"},
	}
	for _, r := range [][2]string{{"top", "legs"}, {"legs", "drawer"}, {"drawer", "top"}} {
		spec.Relations = append(spec.Relations, relation(r[0], r[1]))
	}
	cat, err := catalog.CatalogFromSample(spec)
	if err != nil {
		t.Fatal(err)
	}
	comp := csp.Decompose(cat)[0]

	solverRes := csp.ComputeAvailability(cat, comp, nil)
	oracleRes := csp.OracleAvailability(cat, comp, nil)
	if !solverRes.Feasible || !oracleRes.Feasible {
		t.Fatal("equality triangle should be feasible")
	}
	wantWitness := csp.Assignment{
		"top":    "top-v0",
		"legs":   "legs-v0",
		"drawer": "drawer-v0",
	}
	if !reflect.DeepEqual(solverRes.Witness, wantWitness) {
		t.Errorf("solver witness=%v want %v", solverRes.Witness, wantWitness)
	}
	if !reflect.DeepEqual(oracleRes.Witness, wantWitness) {
		t.Errorf("oracle witness=%v want %v", oracleRes.Witness, wantWitness)
	}
	for g, m := range solverRes.Available {
		for v, ok := range m {
			if !ok || !oracleRes.Available[g][v] {
				t.Errorf("value %s=%s should be available in equality cycle (solver=%v oracle=%v)", g, v, ok, oracleRes.Available[g][v])
			}
		}
	}
	if problems := csp.ValidateComponentAssignment(cat, comp, solverRes.Witness); len(problems) > 0 {
		t.Errorf("canonical witness invalid: %v", problems)
	}
	// Determinism: a second solver run yields the identical witness.
	again := csp.ComputeAvailability(cat, comp, nil)
	if !reflect.DeepEqual(again.Witness, solverRes.Witness) {
		t.Errorf("witness not deterministic: %v vs %v", again.Witness, solverRes.Witness)
	}
}

// TestDemoCatalogSolverMatchesOracle cross-checks the hand-auditable demo
// catalog (chain + tree + satisfiable cycle + isolated group) under several
// current selections.
func TestDemoCatalogSolverMatchesOracle(t *testing.T) {
	cat := catalog.NewDemoCatalog()
	comps := csp.Decompose(cat)
	fixSets := []csp.Assignment{
		nil,
		{"top": "top-oak"},
		{"top": "top-oak", "legs": "legs-wood", "drawer": "drawer-2"},
		{"top": "top-walnut", "legs": "legs-metal", "drawer": "drawer-3"},
		{"tree-top": "tt-white", "tree-legs": "tl-steel", "tree-drawer": "td-large"},
		{"lp-top": "lp-top-b", "lp-legs": "lp-legs-b", "lp-drawer": "lp-drawer-b"},
		{"extra-lamp": "lamp-warm"},
	}
	for ci, comp := range comps {
		for fi, fixes := range fixSets {
			local := csp.Assignment{}
			for g, v := range fixes {
				if comp.HasGroup(g) {
					local[g] = v
				}
			}
			sr := csp.ComputeAvailability(cat, comp, local)
			orr := csp.OracleAvailability(cat, comp, local)
			if sr.Feasible != orr.Feasible {
				t.Fatalf("comp %d (%s) fixes %d: feasible solver=%v oracle=%v", ci, comp.ID, fi, sr.Feasible, orr.Feasible)
			}
			if !reflect.DeepEqual(sr.Available, orr.Available) {
				t.Fatalf("comp %d (%s) fixes %d: availability mismatch\nsolver=%v\noracle=%v", ci, comp.ID, fi, sr.Available, orr.Available)
			}
			if sr.Feasible && !reflect.DeepEqual(sr.Witness, orr.Witness) {
				t.Fatalf("comp %d (%s) fixes %d: witness mismatch solver=%v oracle=%v", ci, comp.ID, fi, sr.Witness, orr.Witness)
			}
			if problems := csp.ValidateComponentAssignment(cat, comp, sr.Witness); sr.Feasible && len(problems) > 0 {
				t.Fatalf("comp %d fixes %d: solver witness invalid: %v", ci, fi, problems)
			}
		}
	}
}

// TestRandomCatalogsAgainstOracle is the broad correctness net: hundreds of
// deterministic random small catalogs (chains, trees and cycles, sparse and
// dense tables, occasional inactive options) compared against the exhaustive
// oracle for nil and random partial selections.
func TestRandomCatalogsAgainstOracle(t *testing.T) {
	rng := rand.New(rand.NewSource(20261204))
	for caseIdx := 0; caseIdx < 250; caseIdx++ {
		cat := buildRandomCatalog(rng)
		comps := csp.Decompose(cat)
		for _, comp := range comps {
			// nil fixes
			compareWithOracle(t, cat, comp, nil)
			// random partial fixes over active values
			fixes := csp.Assignment{}
			for _, g := range comp.Groups {
				if rng.Float64() < 0.45 {
					active := activeValues(cat, g)
					if len(active) > 0 {
						fixes[g] = active[rng.Intn(len(active))]
					}
				}
			}
			compareWithOracle(t, cat, comp, fixes)
		}
	}
}

func compareWithOracle(t *testing.T, cat *catalog.Catalog, comp *csp.Component, fixes csp.Assignment) {
	t.Helper()
	sr := csp.ComputeAvailability(cat, comp, fixes)
	orr := csp.OracleAvailability(cat, comp, fixes)
	if sr.Feasible != orr.Feasible {
		t.Fatalf("catalog=%s comp=%s fixes=%v: feasible solver=%v oracle=%v", cat.Name, comp.Key, fixes, sr.Feasible, orr.Feasible)
	}
	if !reflect.DeepEqual(sr.Available, orr.Available) {
		t.Fatalf("comp=%s fixes=%v availability mismatch\nsolver=%v\noracle=%v", comp.Key, fixes, sr.Available, orr.Available)
	}
	if sr.Feasible {
		if !reflect.DeepEqual(sr.Witness, orr.Witness) {
			t.Fatalf("comp=%s fixes=%v witness mismatch\nsolver=%v oracle=%v", comp.Key, fixes, sr.Witness, orr.Witness)
		}
		if problems := csp.ValidateComponentAssignment(cat, comp, sr.Witness); len(problems) > 0 {
			t.Fatalf("comp=%s fixes=%v: witness invalid: %v", comp.Key, fixes, problems)
		}
	}
}

func activeValues(cat *catalog.Catalog, g catalog.GroupID) []catalog.ValueID {
	var out []catalog.ValueID
	for _, o := range cat.OptionsOfGroup(g) {
		if o.Active {
			out = append(out, o.ID)
		}
	}
	return out
}

// buildRandomCatalog constructs a small random catalog with globally unique
// IDs and arbitrary edge set over all group pairs (cycles included).
func buildRandomCatalog(rng *rand.Rand) *catalog.Catalog {
	cat := &catalog.Catalog{Name: "random"}
	ng := 2 + rng.Intn(3) // 2..4 groups
	for gi := 0; gi < ng; gi++ {
		gid := catalog.GroupID(string(rune('g'+gi)) + "_group")
		cat.Groups = append(cat.Groups, catalog.Group{ID: gid, Name: string(gid), Seq: gi})
		nv := 2 + rng.Intn(3) // 2..4 values
		for vi := 0; vi < nv; vi++ {
			active := rng.Float64() > 0.12 // occasionally discontinued
			cat.Options = append(cat.Options, catalog.Option{
				ID:      catalog.ValueID(string(rune('a'+gi)) + "v" + string(rune('0'+vi))),
				GroupID: gid,
				Name:    "opt",
				Active:  active,
				Seq:     vi,
			})
		}
	}
	// Edges over every unordered pair with some probability.
	for i := 0; i < ng; i++ {
		for j := i + 1; j < ng; j++ {
			if rng.Float64() > 0.6 {
				continue
			}
			ga := cat.Groups[i].ID
			gb := cat.Groups[j].ID
			edge := catalog.Edge{
				ID: catalog.EdgeID("e_" + string(ga) + "_" + string(gb)),
				A:  ga,
				B:  gb,
			}
			oa := cat.OptionsOfGroup(ga)
			ob := cat.OptionsOfGroup(gb)
			for _, x := range oa {
				for _, y := range ob {
					if rng.Float64() < 0.5 {
						edge.AllowedPairs = append(edge.AllowedPairs, catalog.Pair{A: x.ID, B: y.ID})
					}
				}
			}
			if len(edge.AllowedPairs) > 0 {
				edge.AllowedPairs = catalog.NormalizePairs(edge.AllowedPairs)
				cat.Edges = append(cat.Edges, edge)
			}
		}
	}
	return cat
}

func relation(from, to string) struct {
	From string `json:"from"`
	To   string `json:"to"`
} {
	return struct {
		From string `json:"from"`
		To   string `json:"to"`
	}{From: from, To: to}
}
