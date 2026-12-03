package service_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"example.com/service-pilot/s10/internal/catalog"
	"example.com/service-pilot/s10/internal/service"
)

// call drives the handler in-process (no real socket bind), which is all the
// HTTP contract tests need.
func call(t *testing.T, h http.Handler, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(b)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func callRaw(t *testing.T, h http.Handler, method, path string, raw string) int {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader([]byte(raw)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func newHTTPHarness(t *testing.T, cat *catalog.Catalog) (http.Handler, *service.Service, *catalog.Store) {
	t.Helper()
	st := catalog.NewStore(cat)
	svc := service.New(st)
	return service.NewHandler(svc), svc, st
}

func TestHTTP_FullFlowAndVersionDistinctions(t *testing.T) {
	h, _, st := newHTTPHarness(t, catalog.NewDemoCatalog())

	if code, body := call(t, h, "GET", "/healthz", nil); code != 200 || body["status"] != "ok" {
		t.Fatalf("healthz code=%d body=%v", code, body)
	}

	code, catBody := call(t, h, "GET", "/api/v1/catalog", nil)
	if code != 200 {
		t.Fatalf("catalog GET code=%d", code)
	}
	if catBody["version"].(float64) != 1 || len(catBody["groups"].([]any)) != 10 {
		t.Fatalf("unexpected catalog: version=%v groups=%d", catBody["version"], len(catBody["groups"].([]any)))
	}

	// Valid merchant batch -> v2.
	code, body := call(t, h, "POST", "/api/v1/catalog/batch", map[string]any{
		"base_version": 1,
		"changes": []any{
			map[string]any{"op": "discontinue_options", "option_ids": []string{"lamp-led"}},
		},
	})
	if code != 200 || body["version"].(float64) != 2 {
		t.Fatalf("valid batch code=%d body=%v", code, body)
	}

	// Invalid batch -> 400 invalid_batch, version stays 2.
	code, body = call(t, h, "POST", "/api/v1/catalog/batch", map[string]any{
		"base_version": 2,
		"changes": []any{
			map[string]any{"op": "set_compatibility", "edge_id": "edge-nope",
				"allowed_pairs": []any{map[string]any{"a": "top-oak", "b": "legs-wood"}}},
		},
	})
	if code != http.StatusBadRequest || body["code"] != "invalid_batch" {
		t.Fatalf("invalid batch code=%d body=%v", code, body)
	}
	if st.Current().Version != 2 {
		t.Fatalf("version advanced to %d after invalid HTTP batch", st.Current().Version)
	}

	// Stale base -> 409 version_conflict with current version.
	code, body = call(t, h, "POST", "/api/v1/catalog/batch", map[string]any{
		"base_version": 1,
		"changes": []any{
			map[string]any{"op": "discontinue_options", "option_ids": []string{"lamp-warm"}},
		},
	})
	if code != http.StatusConflict || body["code"] != "version_conflict" || body["current_version"].(float64) != 2 {
		t.Fatalf("stale batch code=%d body=%v", code, body)
	}

	// Save a customer selection.
	code, body = call(t, h, "PUT", "/api/v1/sessions/cust-http/selection", map[string]any{
		"selection": map[string]string{"top": "top-oak", "legs": "legs-wood", "drawer": "drawer-2"},
	})
	if code != 200 || body["id"] != "cust-http" {
		t.Fatalf("save selection code=%d body=%v", code, body)
	}

	// Query by session -> ok with a witness.
	code, q := call(t, h, "POST", "/api/v1/query", map[string]any{"session_id": "cust-http"})
	if code != 200 || q["status"] != "ok" {
		t.Fatalf("session query code=%d body=%v", code, q)
	}
	witness, ok := q["witness"].(map[string]any)
	if !ok || witness["top"] != "top-oak" {
		t.Fatalf("unexpected witness: %v", q["witness"])
	}
	if _, ok := q["stats"].(map[string]any); !ok {
		t.Error("HTTP query should include stats")
	}

	// Client still on v1 after the batch -> 409 version_changed.
	code, q = call(t, h, "POST", "/api/v1/query", map[string]any{"known_version": 1})
	if code != http.StatusConflict || q["status"] != "version_changed" || q["current_version"].(float64) != 2 {
		t.Fatalf("known-version query code=%d body=%v", code, q)
	}

	// Pinned historical v1 read still succeeds with old data.
	code, q = call(t, h, "POST", "/api/v1/query", map[string]any{"catalog_version": 1})
	if code != 200 || q["status"] != "ok" || q["catalog_version"].(float64) != 1 {
		t.Fatalf("pinned v1 query code=%d body=%v", code, q)
	}

	// GET availability convenience endpoint.
	code, q = call(t, h, "GET", "/api/v1/availability?session_id=cust-http", nil)
	if code != 200 || q["status"] != "ok" {
		t.Fatalf("GET availability code=%d body=%v", code, q)
	}

	// Cache stats endpoint.
	code, cs := call(t, h, "GET", "/api/v1/cache/stats", nil)
	if code != 200 {
		t.Fatalf("cache stats code=%d", code)
	}
	if _, ok := cs["hits"]; !ok {
		t.Errorf("cache stats body=%v", cs)
	}

	// Malformed selection -> 400.
	code, body = call(t, h, "PUT", "/api/v1/sessions/bad/selection", map[string]any{
		"selection": map[string]string{"top": "not-an-option"},
	})
	if code != http.StatusBadRequest || body["code"] != "invalid_selection" {
		t.Fatalf("bad selection code=%d body=%v", code, body)
	}

	// Unknown pinned version -> 404.
	code, _ = call(t, h, "POST", "/api/v1/query", map[string]any{"catalog_version": 999})
	if code != http.StatusNotFound {
		t.Fatalf("unknown version code=%d want 404", code)
	}

	// Unknown session GET -> 404.
	code, _ = call(t, h, "GET", "/api/v1/sessions/does-not-exist", nil)
	if code != http.StatusNotFound {
		t.Fatalf("session GET code=%d want 404", code)
	}

	// Unknown route -> 404.
	code, _ = call(t, h, "GET", "/api/v1/nope", nil)
	if code != http.StatusNotFound {
		t.Fatalf("unknown route code=%d want 404", code)
	}
}

func TestHTTP_ContradictoryCycleReturnsInfeasible200(t *testing.T) {
	h, _, _ := newHTTPHarness(t, catalog.NewSampleTriangleCatalog())
	code, q := call(t, h, "POST", "/api/v1/query", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("cycle query HTTP code=%d (business infeasibility is a 200 result)", code)
	}
	if q["status"] != "selection_infeasible" {
		t.Fatalf("status=%v want selection_infeasible", q["status"])
	}
	groups := q["groups"].([]any)
	if len(groups) != 3 {
		t.Fatalf("groups=%d want 3", len(groups))
	}
	for _, gg := range groups {
		gm := gg.(map[string]any)
		for _, oo := range gm["options"].([]any) {
			o := oo.(map[string]any)
			if o["available"] != false {
				t.Errorf("cycle option %v available=true", o["id"])
			}
		}
	}
	reasons := q["reasons"].([]any)
	if len(reasons) == 0 {
		t.Error("expected reasons for infeasible cycle")
	}
}

func TestHTTP_InvalidJSON(t *testing.T) {
	h, _, _ := newHTTPHarness(t, catalog.NewDemoCatalog())
	if code := callRaw(t, h, "POST", "/api/v1/query", "{not json"); code != http.StatusBadRequest {
		t.Fatalf("invalid JSON status=%d want 400", code)
	}
	if code := callRaw(t, h, "POST", "/api/v1/catalog/batch", "{not json"); code != http.StatusBadRequest {
		t.Fatalf("batch invalid JSON status=%d want 400", code)
	}
}
