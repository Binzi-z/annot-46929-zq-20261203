package service_test

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"example.com/service-pilot/s10/internal/catalog"
	"example.com/service-pilot/s10/internal/csp"
	"example.com/service-pilot/s10/internal/service"
)

func newService(t *testing.T, cat *catalog.Catalog) (*service.Service, *catalog.Store) {
	t.Helper()
	st := catalog.NewStore(cat)
	return service.New(st), st
}

// oracleSnapshot computes the expected group->option->available map with the
// independent exhaustive oracle for every component under the given fixes.
func oracleSnapshot(t *testing.T, cat *catalog.Catalog, fixes service.Selection) service.AvailabilitySnapshot {
	t.Helper()
	snap := service.AvailabilitySnapshot{}
	for _, comp := range csp.Decompose(cat) {
		local := csp.Assignment{}
		for g, v := range fixes {
			if comp.HasGroup(g) {
				local[g] = v
			}
		}
		ora := csp.OracleAvailability(cat, comp, local)
		for _, g := range comp.Groups {
			m := map[string]bool{}
			for _, o := range cat.OptionsOfGroup(g) {
				m[string(o.ID)] = o.Active && ora.Available[g][o.ID]
			}
			snap[string(g)] = m
		}
	}
	return snap
}

func assertSnapshotMatchesOracle(t *testing.T, cat *catalog.Catalog, qr *service.QueryResult, fixes service.Selection) {
	t.Helper()
	want := oracleSnapshot(t, cat, fixes)
	got := service.Snapshot(qr)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("availability snapshot differs from exhaustive oracle\n got=%v\nwant=%v", got, want)
	}
}

func findGroup(t *testing.T, qr *service.QueryResult, id string) service.GroupView {
	t.Helper()
	for _, g := range qr.Groups {
		if string(g.ID) == id {
			return g
		}
	}
	t.Fatalf("group %q not present in result (groups=%d)", id, len(qr.Groups))
	return service.GroupView{}
}

func findOption(g service.GroupView, id string) service.OptionView {
	for _, o := range g.Options {
		if string(o.ID) == id {
			return o
		}
	}
	return service.OptionView{}
}

// TestAcceptance1_ThreeGroupCycleNoGlobalSolution covers the mandated
// "三组闭环无全局解" scenario using the shipped task/sample.json, combined
// with three healthy unrelated components. Every edge table alone is
// non-empty; the triangle inequality cycle has no global assignment. The
// service must report selection_infeasible, mark every cycle value
// unavailable, emit a catalog_component_unsatisfiable reason, and agree with
// the independent exhaustive oracle.
func TestAcceptance1_ThreeGroupCycleNoGlobalSolution(t *testing.T) {
	spec, err := catalog.LoadSampleSpec(filepath.Join("..", "..", "task", "sample.json"))
	if err != nil {
		t.Skipf("task/sample.json unavailable: %v", err)
	}
	tri, err := catalog.CatalogFromSample(spec)
	if err != nil {
		t.Fatal(err)
	}
	fx := catalog.NewLargeFixture(3)
	cat := catalog.MergeCatalogs("acceptance-cycle", tri, fx.Catalog)

	svc, _ := newService(t, cat)
	qr, err := svc.Query(context.Background(), service.QueryRequest{IncludeStats: true})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if qr.Status != service.StatusSelectionInfeasible {
		t.Fatalf("status=%s want %s (reasons=%+v)", qr.Status, service.StatusSelectionInfeasible, qr.Reasons)
	}

	// The three cycle groups: all active values unavailable.
	for _, gid := range []string{"top", "legs", "drawer"} {
		g := findGroup(t, qr, gid)
		if len(g.Options) != 2 {
			t.Errorf("cycle group %s has %d options, want 2", gid, len(g.Options))
		}
		for _, o := range g.Options {
			if o.Available {
				t.Errorf("cycle group %s option %s marked available despite no global solution", gid, o.ID)
			}
		}
	}

	foundReason := false
	for _, r := range qr.Reasons {
		if r.Code == "catalog_component_unsatisfiable" {
			foundReason = true
		}
	}
	if !foundReason {
		t.Errorf("expected catalog_component_unsatisfiable reason, got %+v", qr.Reasons)
	}
	if qr.Witness != nil {
		t.Errorf("witness must be absent for infeasible result, got %v", qr.Witness)
	}
	if qr.Stats == nil || qr.Stats.ComponentsTotal != 4 || qr.Stats.CacheMisses != 4 {
		t.Errorf("cold stats wrong: %+v", qr.Stats)
	}

	// Edge-local evidence: each compatibility table by itself has allowed pairs.
	for _, e := range tri.Edges {
		if len(e.AllowedPairs) == 0 {
			t.Errorf("edge %s table empty; the trap requires non-empty per-edge tables", e.ID)
		}
	}

	// Whole-catalog flags must equal the independent exhaustive oracle.
	assertSnapshotMatchesOracle(t, cat, qr, nil)
}

// TestAcceptance2_SelectedOptionDiscontinued covers "已有选项停售": the
// customer saves a legal classic-chain selection, the merchant batch
// discontinues the chosen tabletop, and the next query must distinguish the
// dead selection from still-available alternatives while an invalid batch
// leaves v2 in force.
func TestAcceptance2_SelectedOptionDiscontinued(t *testing.T) {
	cat := catalog.NewDemoCatalog()
	svc, st := newService(t, cat)
	ctx := context.Background()
	sel := service.Selection{
		"top":    "top-oak",
		"legs":   "legs-wood",
		"drawer": "drawer-2",
	}
	svc.Sessions.Save("cust-1", "", sel)

	// Before the change: the saved selection is deliverable and the witness
	// reproduces the customer's picks.
	q0, err := svc.Query(ctx, service.QueryRequest{SessionID: "cust-1", IncludeStats: true})
	if err != nil {
		t.Fatal(err)
	}
	if q0.Status != service.StatusOK {
		t.Fatalf("pre-change status=%s reasons=%+v", q0.Status, q0.Reasons)
	}
	if q0.Witness["top"] != "top-oak" || q0.Witness["legs"] != "legs-wood" || q0.Witness["drawer"] != "drawer-2" {
		t.Fatalf("witness does not match saved selection: %v", q0.Witness)
	}
	if problems := csp.ValidateAssignment(cat, q0.Witness); len(problems) > 0 {
		t.Fatalf("pre-change witness invalid: %v", problems)
	}
	assertSnapshotMatchesOracle(t, cat, q0, sel)

	// Merchant batch: discontinue the selected tabletop (valid, v1 -> v2).
	next, err := st.ApplyBatch(catalog.BatchRequest{
		BaseVersion: 1,
		Changes: []catalog.Change{{
			Op:        catalog.OpDiscontinueOptions,
			OptionIDs: []catalog.ValueID{"top-oak"},
		}},
	})
	if err != nil {
		t.Fatalf("discontinue batch: %v", err)
	}
	if next.Version != 2 {
		t.Fatalf("version=%d want 2", next.Version)
	}
	cat2 := st.Current()
	if cat2.OptionIndex()["top-oak"].Active {
		t.Fatal("top-oak should be inactive in v2")
	}

	// The same session query now reports the current selection as dead, with
	// a precise discontinued-option reason and the option flagged unavailable.
	q1, err := svc.Query(ctx, service.QueryRequest{SessionID: "cust-1"})
	if err != nil {
		t.Fatal(err)
	}
	if q1.Status != service.StatusSelectionInfeasible {
		t.Fatalf("post-discontinue status=%s want selection_infeasible reasons=%+v", q1.Status, q1.Reasons)
	}
	foundDisc := false
	for _, r := range q1.Reasons {
		if r.Code == "selected_option_discontinued" && r.Group == "top" && r.Value == "top-oak" {
			foundDisc = true
		}
	}
	if !foundDisc {
		t.Errorf("expected selected_option_discontinued(top/top-oak), got %+v", q1.Reasons)
	}
	topView := findGroup(t, q1, "top")
	topOak := findOption(topView, "top-oak")
	if topOak.Active || topOak.Available {
		t.Errorf("discontinued top-oak view=%+v should be inactive+unavailable", topOak)
	}
	assertSnapshotMatchesOracle(t, cat2, q1, sel)

	// A fresh query without the dead selection still finds deliverable sets;
	// the canonical witness is walnut + metal legs + 3-drawer (forced chain).
	q2, err := svc.Query(ctx, service.QueryRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if q2.Status != service.StatusOK {
		t.Fatalf("fresh query after discontinuation status=%s reasons=%+v", q2.Status, q2.Reasons)
	}
	if q2.Witness["top"] != "top-walnut" || q2.Witness["legs"] != "legs-metal" || q2.Witness["drawer"] != "drawer-3" {
		t.Errorf("unexpected canonical witness after change: %v", q2.Witness)
	}
	if problems := csp.ValidateAssignment(cat2, q2.Witness); len(problems) > 0 {
		t.Fatalf("post-change witness invalid: %v", problems)
	}
	assertSnapshotMatchesOracle(t, cat2, q2, nil)

	// Invalid batches must be rejected wholesale and leave v2 current.
	if _, err := st.ApplyBatch(catalog.BatchRequest{BaseVersion: 2, Changes: []catalog.Change{{
		Op:        catalog.OpDiscontinueOptions,
		OptionIDs: []catalog.ValueID{"ghost"},
	}}}); err == nil {
		t.Error("expected error for unknown option batch")
	}
	if _, err := st.ApplyBatch(catalog.BatchRequest{BaseVersion: 2, Changes: []catalog.Change{{
		Op:           catalog.OpSetCompatibility,
		EdgeID:       "edge-missing",
		AllowedPairs: []catalog.Pair{{A: "top-oak", B: "legs-wood"}},
	}}}); err == nil {
		t.Error("expected error for unknown edge batch")
	}
	// A stale-base batch is a version conflict, also without publishing.
	if _, err := st.ApplyBatch(catalog.BatchRequest{BaseVersion: 1, Changes: []catalog.Change{{
		Op:        catalog.OpDiscontinueOptions,
		OptionIDs: []catalog.ValueID{"lamp-led"},
	}}}); err == nil {
		t.Error("expected version conflict for stale base")
	}
	if st.Current().Version != 2 {
		t.Errorf("current version=%d want 2 after rejected batches", st.Current().Version)
	}
	if st.Current().OptionIndex()["top-oak"].Active {
		t.Error("rejected batches must not have reactivated top-oak")
	}
}

// TestAcceptance3_OldVersionQueriesDuringUpdate covers concurrent
// old-version reads arriving while the merchant applies a stream of batch
// updates. Pinned v1 queries must always return the immutable v1 oracle
// answer; known-version=1 callers must observe either a consistent v1 answer
// (before the swap) or the explicit version_changed outcome (after).
func TestAcceptance3_OldVersionQueriesDuringUpdate(t *testing.T) {
	fx := catalog.NewLargeFixture(24)
	catV1 := fx.Catalog
	svc, st := newService(t, catV1)
	ctx := context.Background()

	wantV1 := oracleSnapshot(t, catV1, nil)

	var (
		mu       sync.Mutex
		failures []string
	)
	record := func(format string, args ...any) {
		mu.Lock()
		failures = append(failures, fmt.Sprintf(format, args...))
		mu.Unlock()
	}

	const readers = 8
	const perReader = 60
	start := make(chan struct{})
	var wg sync.WaitGroup

	for r := 0; r < readers; r++ {
		pinned := r%2 == 0
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < perReader; i++ {
				if pinned {
					qr, err := svc.Query(ctx, service.QueryRequest{CatalogVersion: 1})
					if err != nil {
						record("pinned query error: %v", err)
						return
					}
					if qr.CatalogVersion != 1 || qr.Status != service.StatusOK {
						record("pinned bad result version=%d status=%s", qr.CatalogVersion, qr.Status)
						return
					}
					if problems := csp.ValidateAssignment(catV1, qr.Witness); len(problems) > 0 {
						record("pinned v1 witness invalid: %v", problems)
						return
					}
					if !reflect.DeepEqual(service.Snapshot(qr), wantV1) {
						record("pinned v1 snapshot diverged from exhaustive oracle at iteration %d", i)
						return
					}
				} else {
					qr, err := svc.Query(ctx, service.QueryRequest{KnownVersion: 1})
					if err != nil {
						record("known-version query error: %v", err)
						return
					}
					switch qr.Status {
					case service.StatusVersionChanged:
						if qr.CurrentVersion < 2 {
							record("version_changed with implausible current=%d", qr.CurrentVersion)
						}
					case service.StatusOK:
						snapCat, ok := st.Version(qr.CatalogVersion)
						if !ok {
							record("evaluated version %d not retained", qr.CatalogVersion)
							return
						}
						if problems := csp.ValidateAssignment(snapCat, qr.Witness); len(problems) > 0 {
							record("current witness invalid at v%d: %v", qr.CatalogVersion, problems)
							return
						}
					default:
						record("unexpected status %q", qr.Status)
					}
				}
			}
		}()
	}

	// Merchant applies 12 batches to the same (target) component while readers
	// are in flight.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for k := 0; k < 12; k++ {
			batch := fx.MutationBatch(int64(1000+k), 0)
			if _, err := st.ApplyBatch(batch); err != nil {
				record("concurrent batch %d rejected: %v", k, err)
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()

	close(start)
	wg.Wait()

	if len(failures) > 0 {
		t.Fatalf("concurrent old-version scenario failures:\n  %s", strings.Join(failures, "\n  "))
	}
	if got := st.Current().Version; got != 13 {
		t.Fatalf("final catalog version=%d want 13", got)
	}

	// After the storm: pinned v1 is still served from the immutable snapshot
	// and still matches the v1 exhaustive oracle.
	qr1, err := svc.Query(ctx, service.QueryRequest{CatalogVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(service.Snapshot(qr1), wantV1) {
		t.Fatal("post-storm pinned v1 snapshot != v1 oracle")
	}
	// A client still on v1 now gets the explicit version-changed outcome.
	chg, err := svc.Query(ctx, service.QueryRequest{KnownVersion: 1})
	if err != nil {
		t.Fatal(err)
	}
	if chg.Status != service.StatusVersionChanged || chg.CurrentVersion != 13 {
		t.Fatalf("expected version_changed current=13, got status=%s current=%d", chg.Status, chg.CurrentVersion)
	}
	// Pinned newest v13 matches a fresh exhaustive oracle.
	qr13, err := svc.Query(ctx, service.QueryRequest{CatalogVersion: 13})
	if err != nil {
		t.Fatal(err)
	}
	want13 := oracleSnapshot(t, st.Current(), nil)
	if !reflect.DeepEqual(service.Snapshot(qr13), want13) {
		t.Fatal("pinned v13 snapshot != exhaustive oracle")
	}
}

// TestCacheIncrementalEqualsColdFullSolve proves the component cache
// invalidation story: after a local table replacement and after a
// domain-wiping discontinuation in one component, the warm incremental
// result is identical (availability flags, canonical witness and status) to
// a brand-new cache doing a full solve on the same published version; only
// the modified component is a cache miss.
func TestCacheIncrementalEqualsColdFullSolve(t *testing.T) {
	fx := catalog.NewLargeFixture(40)
	st := catalog.NewStore(fx.Catalog)
	svc := service.New(st)
	ctx := context.Background()

	q0, err := svc.Query(ctx, service.QueryRequest{IncludeStats: true})
	if err != nil || q0.Status != service.StatusOK {
		t.Fatalf("warm query err=%v status=%s", err, q0.Status)
	}
	if q0.Stats.CacheMisses != 40 {
		t.Fatalf("warm misses=%d want 40", q0.Stats.CacheMisses)
	}

	// Mutation 1: replace the target component's first edge table (solvable).
	if _, err := st.ApplyBatch(fx.MutationBatch(777, 1)); err != nil {
		t.Fatal(err)
	}
	q1, err := svc.Query(ctx, service.QueryRequest{IncludeStats: true})
	if err != nil {
		t.Fatal(err)
	}
	if q1.Stats.CacheMisses != 1 || q1.Stats.CacheHits != 39 {
		t.Fatalf("after mutation1 hits=%d misses=%d want 39/1", q1.Stats.CacheHits, q1.Stats.CacheMisses)
	}
	cold1 := service.New(st)
	qc1, err := cold1.Query(ctx, service.QueryRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(service.Snapshot(q1), service.Snapshot(qc1)) {
		t.Fatal("incremental snapshot != cold full solve after table mutation")
	}
	if !reflect.DeepEqual(q1.Witness, qc1.Witness) || q1.Status != qc1.Status {
		t.Fatalf("witness/status mismatch: %s/%v vs %s/%v", q1.Status, q1.Witness, qc1.Status, qc1.Witness)
	}

	// Mutation 2: discontinue every option of one target group, emptying its
	// domain -> the target component becomes globally unsolvable.
	target := fx.Target
	var killGroup catalog.GroupID
	for _, g := range target.GroupIDs {
		if strings.HasSuffix(string(g), ".handle") {
			killGroup = g
		}
	}
	if killGroup == "" {
		killGroup = target.GroupIDs[len(target.GroupIDs)-1]
	}
	var killed []catalog.ValueID
	for _, o := range st.Current().Options {
		if o.GroupID == killGroup {
			killed = append(killed, o.ID)
		}
	}
	if _, err := st.ApplyBatch(catalog.BatchRequest{BaseVersion: 2, Changes: []catalog.Change{{
		Op:        catalog.OpDiscontinueOptions,
		OptionIDs: killed,
	}}}); err != nil {
		t.Fatal(err)
	}
	q2, err := svc.Query(ctx, service.QueryRequest{IncludeStats: true})
	if err != nil {
		t.Fatal(err)
	}
	if q2.Status != service.StatusSelectionInfeasible {
		t.Fatalf("after domain wipe status=%s want selection_infeasible", q2.Status)
	}
	if q2.Stats.CacheMisses != 1 || q2.Stats.CacheHits != 39 {
		t.Fatalf("after mutation2 hits=%d misses=%d want 39/1", q2.Stats.CacheHits, q2.Stats.CacheMisses)
	}
	cold2 := service.New(st)
	qc2, err := cold2.Query(ctx, service.QueryRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(service.Snapshot(q2), service.Snapshot(qc2)) {
		t.Fatal("incremental infeasible snapshot != cold full solve")
	}
	if q2.Witness != nil || qc2.Witness != nil {
		t.Fatalf("expected nil witnesses, got %v / %v", q2.Witness, qc2.Witness)
	}
	for _, comp := range csp.Decompose(st.Current()) {
		if comp.ID == target.ID {
			if ora := csp.OracleAvailability(st.Current(), comp, nil); ora.Feasible {
				t.Fatal("oracle unexpectedly finds the wiped target component solvable")
			}
		}
	}
}
