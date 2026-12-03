package catalog_test

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"example.com/service-pilot/s10/internal/catalog"
)

func TestBatchValidAndHistorySnapshots(t *testing.T) {
	st := catalog.NewStore(catalog.NewDemoCatalog())
	if got := st.Current().Version; got != 1 {
		t.Fatalf("initial version=%d want 1", got)
	}

	// A valid batch discontinues one isolated option.
	next, err := st.ApplyBatch(catalog.BatchRequest{
		BaseVersion: 1,
		Changes: []catalog.Change{{
			Op:        catalog.OpDiscontinueOptions,
			OptionIDs: []catalog.ValueID{"lamp-led"},
		}},
	})
	if err != nil {
		t.Fatalf("valid batch failed: %v", err)
	}
	if next.Version != 2 {
		t.Fatalf("new version=%d want 2", next.Version)
	}
	cur := st.Current()
	if cur.OptionIndex()["lamp-led"].Active {
		t.Error("lamp-led should be inactive in v2")
	}
	// The v1 snapshot remains immutable and still sells lamp-led.
	v1, ok := st.Version(1)
	if !ok {
		t.Fatal("version 1 history missing")
	}
	if !v1.OptionIndex()["lamp-led"].Active {
		t.Error("v1 snapshot must remain unchanged (lamp-led active)")
	}
	if st.Current().Version != 2 {
		t.Fatal("current should be v2")
	}
}

func TestInvalidBatchKeepsOldVersion(t *testing.T) {
	st := catalog.NewStore(catalog.NewDemoCatalog())
	edgeBefore := st.Current().EdgeIndex()["edge-top-legs"]
	pairsBefore := len(edgeBefore.AllowedPairs)

	cases := []struct {
		name string
		req  catalog.BatchRequest
	}{
		{"empty changes", catalog.BatchRequest{BaseVersion: 1, Changes: nil}},
		{"unknown edge", catalog.BatchRequest{BaseVersion: 1, Changes: []catalog.Change{{
			Op: catalog.OpSetCompatibility, EdgeID: "edge-does-not-exist",
			AllowedPairs: []catalog.Pair{{A: "top-oak", B: "legs-wood"}},
		}}}},
		{"pair wrong endpoint group", catalog.BatchRequest{BaseVersion: 1, Changes: []catalog.Change{{
			Op: catalog.OpSetCompatibility, EdgeID: "edge-top-legs",
			AllowedPairs: []catalog.Pair{{A: "lamp-led", B: "legs-wood"}},
		}}}},
		{"pair unknown option", catalog.BatchRequest{BaseVersion: 1, Changes: []catalog.Change{{
			Op: catalog.OpSetCompatibility, EdgeID: "edge-top-legs",
			AllowedPairs: []catalog.Pair{{A: "top-oak", B: "legs-nope"}},
		}}}},
		{"empty pair table", catalog.BatchRequest{BaseVersion: 1, Changes: []catalog.Change{{
			Op: catalog.OpSetCompatibility, EdgeID: "edge-top-legs",
		}}}},
		{"unknown option id", catalog.BatchRequest{BaseVersion: 1, Changes: []catalog.Change{{
			Op:        catalog.OpDiscontinueOptions,
			OptionIDs: []catalog.ValueID{"ghost-option"},
		}}}},
		{"unknown op", catalog.BatchRequest{BaseVersion: 1, Changes: []catalog.Change{{Op: "delete_catalog"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := st.ApplyBatch(tc.req)
			var be *catalog.BatchError
			if !errors.As(err, &be) {
				t.Fatalf("want *BatchError, got %T: %v", err, err)
			}
			if len(be.Issues) == 0 {
				t.Error("BatchError should carry issues")
			}
			if v := st.Current().Version; v != 1 {
				t.Fatalf("invalid batch advanced version to %d, want 1", v)
			}
			edgeAfter := st.Current().EdgeIndex()["edge-top-legs"]
			if len(edgeAfter.AllowedPairs) != pairsBefore {
				t.Fatalf("edge table mutated by rejected batch: %d pairs vs %d", len(edgeAfter.AllowedPairs), pairsBefore)
			}
		})
	}

	// A valid batch advances to v2; afterwards a stale-base batch is a
	// version conflict, not a validation error, and still does not publish.
	if _, err := st.ApplyBatch(catalog.BatchRequest{BaseVersion: 1, Changes: []catalog.Change{{
		Op:        catalog.OpDiscontinueOptions,
		OptionIDs: []catalog.ValueID{"lamp-warm"},
	}}}); err != nil {
		t.Fatalf("setup batch failed: %v", err)
	}
	_, err := st.ApplyBatch(catalog.BatchRequest{BaseVersion: 1, Changes: []catalog.Change{{
		Op:        catalog.OpDiscontinueOptions,
		OptionIDs: []catalog.ValueID{"lamp-led"},
	}}})
	var vc *catalog.VersionConflictError
	if !errors.As(err, &vc) || !errors.Is(err, catalog.ErrVersionConflict) {
		t.Fatalf("want VersionConflictError, got %v", err)
	}
	if vc.Current != 2 || vc.Base != 1 {
		t.Errorf("conflict fields base=%d current=%d", vc.Base, vc.Current)
	}
	if st.Current().Version != 2 {
		t.Fatalf("stale batch changed version to %d", st.Current().Version)
	}
}

func TestSampleJSONMatchesTriangleSeed(t *testing.T) {
	p := filepath.Join("..", "..", "task", "sample.json")
	spec, err := catalog.LoadSampleSpec(p)
	if err != nil {
		t.Skipf("task/sample.json unavailable: %v", err)
	}
	fromFile, err := catalog.CatalogFromSample(spec)
	if err != nil {
		t.Fatal(err)
	}
	seed := catalog.NewSampleTriangleCatalog()
	if len(fromFile.Groups) != len(seed.Groups) || len(fromFile.Edges) != len(seed.Edges) {
		t.Fatalf("sample catalog shape differs: file groups=%d edges=%d seed groups=%d edges=%d",
			len(fromFile.Groups), len(fromFile.Edges), len(seed.Groups), len(seed.Edges))
	}
	for i := range seed.Edges {
		f := fromFile.EdgeIndex()[seed.Edges[i].ID]
		if len(f.AllowedPairs) != len(seed.Edges[i].AllowedPairs) {
			t.Fatalf("edge %s pair count file=%d seed=%d", seed.Edges[i].ID, len(f.AllowedPairs), len(seed.Edges[i].AllowedPairs))
		}
	}
}

func TestStoreConcurrentReadsAndBatches(t *testing.T) {
	st := catalog.NewStore(catalog.NewDemoCatalog())
	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Readers pin v1 and read the current pointer concurrently.
	for r := 0; r < 12; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				c1, ok := st.Version(1)
				if !ok || c1.Version != 1 {
					t.Errorf("v1 snapshot corrupted")
					return
				}
				_ = st.Current()
			}
		}()
	}

	// Writer alternates discontinue/activate on one option, 60 batches.
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(stop)
		for i := 0; i < 60; i++ {
			op := catalog.OpDiscontinueOptions
			id := catalog.ValueID("lamp-led")
			if i%2 == 1 {
				op = catalog.OpActivateOptions
			}
			if _, err := st.ApplyBatch(catalog.BatchRequest{Changes: []catalog.Change{{Op: op, OptionIDs: []catalog.ValueID{id}}}}); err != nil {
				t.Errorf("concurrent batch %d failed: %v", i, err)
				return
			}
		}
	}()

	wg.Wait()
	if got := st.Current().Version; got != 61 {
		t.Fatalf("after 60 batches version=%d want 61", got)
	}
}
