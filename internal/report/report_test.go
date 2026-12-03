package report_test

import (
	"bytes"
	"strings"
	"testing"

	"example.com/service-pilot/s10/internal/report"
)

// TestLargeFixtureReport runs the full local-modification scenario on a
// modest large fixture and asserts every accounting/correctness invariant the
// task asks the report to demonstrate.
func TestLargeFixtureReport(t *testing.T) {
	var buf bytes.Buffer
	rep, err := report.Run(&buf, 96, 4242)
	if err != nil {
		t.Fatalf("report.Run failed: %v\nreport:\n%s", err, buf.String())
	}
	if len(rep.Failures) != 0 {
		t.Fatalf("report failures: %v\nreport:\n%s", rep.Failures, buf.String())
	}

	if rep.Components != 96 {
		t.Errorf("components=%d want 96", rep.Components)
	}
	if rep.TargetID != "set-0042" {
		t.Errorf("target=%s want set-0042 (deterministic target index 42)", rep.TargetID)
	}
	if rep.VersionBefore != 1 || rep.VersionAfter != 2 {
		t.Errorf("versions %d -> %d want 1 -> 2", rep.VersionBefore, rep.VersionAfter)
	}
	if rep.WarmCacheMisses != 96 {
		t.Errorf("warm misses=%d want 96", rep.WarmCacheMisses)
	}
	if rep.PostCacheMisses != 1 {
		t.Errorf("post misses=%d want exactly 1 recomputed component", rep.PostCacheMisses)
	}
	if rep.PostCacheHits != 95 {
		t.Errorf("post hits=%d want 95 other components", rep.PostCacheHits)
	}
	if len(rep.Recomputed) != 1 || rep.Recomputed[0] != "set-0042" {
		t.Errorf("recomputed=%v want [set-0042]", rep.Recomputed)
	}
	if rep.RecomputedEdges != 3 {
		t.Errorf("target edges=%d want 3 (cycle3 target)", rep.RecomputedEdges)
	}
	if rep.FreshEdgeEvaluations <= 0 {
		t.Error("fresh edge evaluations should be counted for the recomputed component")
	}
	if rep.CachedEdgeEvaluations <= rep.FreshEdgeEvaluations {
		t.Errorf("cached edge work (%d) should dwarf fresh work (%d)", rep.CachedEdgeEvaluations, rep.FreshEdgeEvaluations)
	}
	if !rep.OtherComponentsCacheValid {
		t.Error("other components' cached availability must remain valid")
	}
	if !rep.IncrementalEqualsCold {
		t.Error("incremental result must equal cache-cleared full solve")
	}
	if !rep.OracleMatchesAll {
		t.Error("independent exhaustive oracle must agree for every component")
	}
	if rep.OracleLeaves <= 0 {
		t.Error("oracle should enumerate assignments")
	}
	if !rep.WitnessValid {
		t.Error("returned witness must pass full edge validation")
	}
	if rep.TargetLine == nil || rep.TargetLine.CacheHit {
		t.Errorf("target line should be a cache miss: %+v", rep.TargetLine)
	}
	if len(rep.HitExamples) == 0 {
		t.Error("expected cache-hit example rows")
	}

	text := buf.String()
	for _, want := range []string{
		"局部目录修改缓存重算报告",
		"set-0042",
		"缓存命中: 95",
		"缓存未命中(实际重算): 1",
		"PASS",
		"独立穷举预言机",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("report text missing %q\n--- report ---\n%s", want, text)
		}
	}
	t.Logf("report output:\n%s", text)
}

// TestReportSingleComponentEdge ensures the scenario also works at the
// smallest fixture size (target selection falls back to the only component).
func TestReportSingleComponentEdge(t *testing.T) {
	var buf bytes.Buffer
	rep, err := report.Run(&buf, 1, 1)
	if err != nil {
		t.Fatalf("single-component report failed: %v\n%s", err, buf.String())
	}
	if rep.PostCacheMisses != 1 || rep.PostCacheHits != 0 {
		t.Errorf("single comp accounting hits=%d misses=%d", rep.PostCacheHits, rep.PostCacheMisses)
	}
	if !rep.IncrementalEqualsCold || !rep.OracleMatchesAll || !rep.WitnessValid {
		t.Errorf("single-component invariants failed: %+v", rep)
	}
}
