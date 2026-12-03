// Package report runs the large-fixture scenario: many independent synthetic
// store-set components are loaded, a full query warms the component cache,
// one component's compatibility table is changed in a valid atomic batch,
// and the post-change query is audited for:
//
//   - exactly the modified component is recomputed (cache miss);
//   - every other component is served from cache (hit);
//   - the incremental result equals a cold-cache full solve on the new
//     version and an independent exhaustive oracle over every component;
//   - the deterministic witness is a legal assignment.
//
// It renders a human-readable Chinese/English report and returns structured
// results so tests can assert the invariants.
package report

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"time"

	"example.com/service-pilot/s10/internal/catalog"
	"example.com/service-pilot/s10/internal/csp"
	"example.com/service-pilot/s10/internal/service"
)

// ChangeRow records an availability flip in the modified component.
type ChangeRow struct {
	Group  string `json:"group"`
	Value  string `json:"value"`
	Before bool   `json:"before"`
	After  bool   `json:"after"`
}

// ComponentLine is one row of the per-component accounting.
type ComponentLine struct {
	ID              string `json:"id"`
	Groups          int    `json:"groups"`
	Edges           int    `json:"edges"`
	CacheHit        bool   `json:"cache_hit"`
	EdgeEvaluations int64  `json:"edge_evaluations"`
	SolveCalls      int    `json:"solve_calls"`
}

// Report is the structured outcome of the scenario.
type Report struct {
	Components int `json:"components"`
	Groups     int `json:"groups"`
	Edges      int `json:"edges"`

	TargetID     string   `json:"target_component"`
	TargetKind   string   `json:"target_kind"`
	TargetEdge   string   `json:"target_edge"`
	TargetGroups []string `json:"target_groups"`
	ChangeSeed   int64    `json:"change_seed"`

	VersionBefore int64 `json:"version_before"`
	VersionAfter  int64 `json:"version_after"`

	WarmDurationMS     int64 `json:"warm_duration_ms"`
	PostDurationMS     int64 `json:"post_duration_ms"`
	ColdFullDurationMS int64 `json:"cold_full_duration_ms"`

	WarmCacheMisses int `json:"warm_cache_misses"`

	PostCacheHits   int      `json:"post_cache_hits"`
	PostCacheMisses int      `json:"post_cache_misses"`
	Recomputed      []string `json:"recomputed"`
	RecomputedEdges int      `json:"recomputed_edges"`

	FreshEdgeEvaluations  int64 `json:"fresh_edge_evaluations"`
	CachedEdgeEvaluations int64 `json:"cached_edge_evaluations"`

	OtherComponentsCacheValid bool  `json:"other_components_cache_valid"`
	IncrementalEqualsCold     bool  `json:"incremental_equals_cold_full_solve"`
	OracleMatchesAll          bool  `json:"oracle_matches_all_components"`
	OracleLeaves              int64 `json:"oracle_enumerated_assignments"`
	WitnessValid              bool  `json:"witness_valid"`

	AvailabilityChanges []ChangeRow     `json:"availability_changes"`
	TargetLine          *ComponentLine  `json:"target_line"`
	HitExamples         []ComponentLine `json:"hit_examples"`

	Failures []string `json:"failures,omitempty"`
}

// Run executes the scenario and writes the report text to w. It returns the
// structured report and a non-nil error if any verification invariant fails.
func Run(w io.Writer, n int, seed int64) (*Report, error) {
	if n < 1 {
		n = 1
	}
	ctx := context.Background()
	fx := catalog.NewLargeFixture(n)
	cat1 := fx.Catalog
	store := catalog.NewStore(cat1)
	svc := service.New(store)

	rep := &Report{
		Components:    len(fx.Components),
		TargetID:      fx.Target.ID,
		TargetKind:    fx.Target.Kind,
		TargetEdge:    string(fx.TargetEdge),
		ChangeSeed:    seed,
		VersionBefore: 1,
		Recomputed:    []string{},
	}
	rep.Groups = len(cat1.Groups)
	rep.Edges = len(cat1.Edges)

	targetGroupSet := map[string]bool{}
	for _, g := range fx.Target.GroupIDs {
		gid := string(g)
		targetGroupSet[gid] = true
		rep.TargetGroups = append(rep.TargetGroups, gid)
	}

	// 1) Warm query on version 1: every component is a cache miss and is
	//    solved (with per-value availability) by the deterministic solver.
	start := time.Now()
	q0, err := svc.Query(ctx, service.QueryRequest{IncludeStats: true})
	rep.WarmDurationMS = time.Since(start).Milliseconds()
	if err != nil {
		return rep, fmt.Errorf("warm query failed: %w", err)
	}
	if q0.Status != service.StatusOK {
		rep.Failures = append(rep.Failures, fmt.Sprintf("warm query status=%s reasons=%+v", q0.Status, q0.Reasons))
	}
	if problems := csp.ValidateAssignment(cat1, q0.Witness); len(problems) > 0 {
		rep.Failures = append(rep.Failures, "warm witness invalid: "+strings.Join(problems, "; "))
	}
	rep.WarmCacheMisses = q0.Stats.CacheMisses

	beforeSnap := service.Snapshot(q0)

	// 2) Merchant batch: replace the target component's first edge table.
	batch := fx.MutationBatch(seed, rep.VersionBefore)
	next, err := store.ApplyBatch(batch)
	if err != nil {
		return rep, fmt.Errorf("mutation batch rejected: %w", err)
	}
	rep.VersionAfter = next.Version
	cat2 := store.Current()

	// 3) Post-change query against the current version with the warm cache.
	start = time.Now()
	q1, err := svc.Query(ctx, service.QueryRequest{IncludeStats: true})
	rep.PostDurationMS = time.Since(start).Milliseconds()
	if err != nil {
		return rep, fmt.Errorf("post query failed: %w", err)
	}
	afterSnap := service.Snapshot(q1)

	rep.PostCacheHits = q1.Stats.CacheHits
	rep.PostCacheMisses = q1.Stats.CacheMisses
	rep.Recomputed = append(rep.Recomputed, q1.Stats.RecomputedComponents...)
	rep.FreshEdgeEvaluations = q1.Stats.FreshEdgeEvaluations
	rep.CachedEdgeEvaluations = q1.Stats.CachedEdgeEvaluations

	for _, pc := range q1.Stats.PerComponent {
		if pc.ID == fx.Target.ID {
			rep.RecomputedEdges = pc.Edges
			rep.TargetLine = &ComponentLine{
				ID: pc.ID, Groups: len(pc.Groups), Edges: pc.Edges,
				CacheHit: pc.CacheHit, EdgeEvaluations: pc.EdgeEvaluations, SolveCalls: pc.SolveCalls,
			}
		} else if len(rep.HitExamples) < 5 && pc.CacheHit {
			rep.HitExamples = append(rep.HitExamples, ComponentLine{
				ID: pc.ID, Groups: len(pc.Groups), Edges: pc.Edges,
				CacheHit: true, EdgeEvaluations: pc.EdgeEvaluations, SolveCalls: pc.SolveCalls,
			})
		}
	}

	// Availability flips inside the modified component.
	for _, g := range q1.Groups {
		if !targetGroupSet[string(g.ID)] {
			continue
		}
		for _, o := range g.Options {
			before := beforeSnap[string(g.ID)][string(o.ID)]
			after := o.Available
			if before != after {
				rep.AvailabilityChanges = append(rep.AvailabilityChanges, ChangeRow{
					Group: string(g.ID), Value: string(o.ID), Before: before, After: after,
				})
			}
		}
	}
	sort.Slice(rep.AvailabilityChanges, func(i, j int) bool {
		if rep.AvailabilityChanges[i].Group != rep.AvailabilityChanges[j].Group {
			return rep.AvailabilityChanges[i].Group < rep.AvailabilityChanges[j].Group
		}
		return rep.AvailabilityChanges[i].Value < rep.AvailabilityChanges[j].Value
	})

	// 4) Other components' cached availability must be byte-for-byte the same
	//    as before the local change (their content fingerprints are unchanged
	//    and their cache entries were hits).
	otherValid := true
	for gid, flags := range beforeSnap {
		if targetGroupSet[gid] {
			continue
		}
		if !reflect.DeepEqual(flags, afterSnap[gid]) {
			otherValid = false
			rep.Failures = append(rep.Failures, "non-target component "+gid+" availability changed after unrelated local modification")
		}
	}
	rep.OtherComponentsCacheValid = otherValid

	// 5) Equivalence with a cache-cleared full solve on the new version:
	//    a brand-new service/cache over the same published catalog.
	coldSvc := service.New(store)
	start = time.Now()
	q2, err := coldSvc.Query(ctx, service.QueryRequest{IncludeStats: true})
	rep.ColdFullDurationMS = time.Since(start).Milliseconds()
	if err != nil {
		return rep, fmt.Errorf("cold full query failed: %w", err)
	}
	coldSnap := service.Snapshot(q2)
	rep.IncrementalEqualsCold = reflect.DeepEqual(afterSnap, coldSnap) && reflect.DeepEqual(q1.Witness, q2.Witness) && q1.Status == q2.Status
	if !rep.IncrementalEqualsCold {
		rep.Failures = append(rep.Failures, "incremental cached result differs from cache-cleared full solve")
	}

	// 6) Independent exhaustive oracle over EVERY component of version 2.
	oracleOK := true
	var oracleLeaves int64
	for _, comp := range csp.Decompose(cat2) {
		ora := csp.OracleAvailability(cat2, comp, nil)
		oracleLeaves += ora.Stats.NodesVisited
		for _, g := range comp.Groups {
			for _, o := range cat2.OptionsOfGroup(g) {
				got := afterSnap[string(g)][string(o.ID)]
				want := o.Active && ora.Available[g][o.ID]
				if got != want {
					oracleOK = false
					rep.Failures = append(rep.Failures, fmt.Sprintf("oracle mismatch component=%s group=%s value=%s service=%v oracle=%v", comp.ID, g, o.ID, got, want))
				}
			}
		}
		if ora.Feasible != (q1.Status == service.StatusOK) && comp.ID == fx.Target.ID {
			oracleOK = false
			rep.Failures = append(rep.Failures, fmt.Sprintf("target feasibility service=%s oracle=%v", q1.Status, ora.Feasible))
		}
	}
	rep.OracleMatchesAll = oracleOK
	rep.OracleLeaves = oracleLeaves

	// 7) The returned deterministic witness must be a legal full assignment.
	witnessProblems := csp.ValidateAssignment(cat2, q1.Witness)
	rep.WitnessValid = len(witnessProblems) == 0
	if !rep.WitnessValid {
		rep.Failures = append(rep.Failures, "post-change witness invalid: "+strings.Join(witnessProblems, "; "))
	}

	// 8) Cache accounting invariants for the single local modification.
	if rep.PostCacheMisses != 1 {
		rep.Failures = append(rep.Failures, fmt.Sprintf("expected exactly 1 cache miss after local change, got %d", rep.PostCacheMisses))
	}
	if rep.PostCacheHits != n-1 {
		rep.Failures = append(rep.Failures, fmt.Sprintf("expected %d cache hits (other components), got %d", n-1, rep.PostCacheHits))
	}
	if len(rep.Recomputed) != 1 || rep.Recomputed[0] != fx.Target.ID {
		rep.Failures = append(rep.Failures, fmt.Sprintf("expected recomputed=[%s], got %v", fx.Target.ID, rep.Recomputed))
	}
	if rep.WarmCacheMisses != n {
		rep.Failures = append(rep.Failures, fmt.Sprintf("expected %d warm misses, got %d", n, rep.WarmCacheMisses))
	}

	render(w, rep, q0, q1)
	if len(rep.Failures) > 0 {
		return rep, fmt.Errorf("report verification failed: %s", strings.Join(rep.Failures, "; "))
	}
	return rep, nil
}

func render(w io.Writer, r *Report, q0, q1 *service.QueryResult) {
	var b bytes.Buffer
	fmt.Fprintf(&b, "================ 书桌选配 · 局部目录修改缓存重算报告 ================\n")
	fmt.Fprintf(&b, "合成大夹具: %d 个互无关联的门店套装组件 | %d 个组 | %d 条兼容约束边\n", r.Components, r.Groups, r.Edges)
	fmt.Fprintf(&b, "被修改组件: %s (kind=%s)  改动边: %s  变异种子: %d\n", r.TargetID, r.TargetKind, r.TargetEdge, r.ChangeSeed)
	fmt.Fprintf(&b, "目录版本: v%d -> v%d（批量修改经整批校验后原子发布）\n", r.VersionBefore, r.VersionAfter)
	fmt.Fprintf(&b, "\n-- 耗时(毫秒, 本机) --\n")
	fmt.Fprintf(&b, "  首次全量查询(冷缓存, 全量求解+逐值可用性): %d ms\n", r.WarmDurationMS)
	fmt.Fprintf(&b, "  局部修改后查询(增量, 仅重算 1 个组件):       %d ms\n", r.PostDurationMS)
	fmt.Fprintf(&b, "  清缓存全量求解(新版本, 对照基线):           %d ms\n", r.ColdFullDurationMS)

	fmt.Fprintf(&b, "\n-- 一次局部修改实际检查的组件 / 约束边 / 缓存命中 --\n")
	fmt.Fprintf(&b, "  查询覆盖组件数: %d；缓存命中: %d；缓存未命中(实际重算): %d\n", r.Components, r.PostCacheHits, r.PostCacheMisses)
	fmt.Fprintf(&b, "  实际重算组件: %v\n", r.Recomputed)
	if r.TargetLine != nil {
		t := r.TargetLine
		fmt.Fprintf(&b, "  重算组件明细: id=%s 组=%d 兼容边=%d 求解调用=%d 约束边判定=%d 次\n",
			t.ID, t.Groups, t.Edges, t.SolveCalls, t.EdgeEvaluations)
	}
	fmt.Fprintf(&b, "  本次重算实际执行的约束边判定总数: %d\n", r.FreshEdgeEvaluations)
	fmt.Fprintf(&b, "  命中缓存复用的约束边判定(未重复求解): %d\n", r.CachedEdgeEvaluations)
	fmt.Fprintf(&b, "  其他组件缓存抽样命中:\n")
	for _, h := range r.HitExamples {
		fmt.Fprintf(&b, "    - %-12s 组=%d 边=%d 缓存命中, 缓存结果内约束边判定=%d\n", h.ID, h.Groups, h.Edges, h.EdgeEvaluations)
	}

	fmt.Fprintf(&b, "\n-- 目标组件可用性翻转(修改前 -> 修改后) --\n")
	if len(r.AvailabilityChanges) == 0 {
		fmt.Fprintf(&b, "  （无选项可用性翻转；表内容变化但可行集合保持一致）\n")
	} else {
		for _, c := range r.AvailabilityChanges {
			fmt.Fprintf(&b, "  %s / %s: %v -> %v\n", c.Group, c.Value, c.Before, c.After)
		}
	}

	fmt.Fprintf(&b, "\n-- 正确性核对 --\n")
	fmt.Fprintf(&b, "  其他 %d 个组件可选值缓存与修改前完全一致: %v\n", r.Components-1, r.OtherComponentsCacheValid)
	fmt.Fprintf(&b, "  增量结果 == 清缓存全量求解(可用性+确定性搭配+状态): %v\n", r.IncrementalEqualsCold)
	fmt.Fprintf(&b, "  独立穷举预言机核对全部 %d 个组件(枚举完整搭配 %d 套): %v\n", r.Components, r.OracleLeaves, r.OracleMatchesAll)
	fmt.Fprintf(&b, "  返回的确定性合法搭配通过全边校验: %v\n", r.WitnessValid)
	targetWitness := csp.Assignment{}
	for _, gid := range r.TargetGroups {
		if v, ok := q1.Witness[catalog.GroupID(gid)]; ok {
			targetWitness[catalog.GroupID(gid)] = v
		}
	}
	fmt.Fprintf(&b, "  修改后查询状态: %s；目标组件确定性复核搭配(字典序最小): %s\n", q1.Status, formatWitness(targetWitness))
	if q0 != nil && q0.Stats != nil {
		fmt.Fprintf(&b, "  首次暖查询缓存未命中数: %d (应等于组件数 %d)\n", q0.Stats.CacheMisses, r.Components)
	}

	fmt.Fprintf(&b, "\n-- 结论 --\n")
	if len(r.Failures) == 0 {
		fmt.Fprintf(&b, "  PASS: 局部修改只重算目标组件，其余组件缓存有效；增量结果与全量/穷举一致。\n")
	} else {
		fmt.Fprintf(&b, "  FAIL:\n")
		for _, f := range r.Failures {
			fmt.Fprintf(&b, "    - %s\n", f)
		}
	}
	fmt.Fprintf(&b, "====================================================================\n")
	_, _ = w.Write(b.Bytes())
}

func formatWitness(w csp.Assignment) string {
	gs := make([]string, 0, len(w))
	for g := range w {
		gs = append(gs, string(g))
	}
	sort.Strings(gs)
	parts := make([]string, 0, len(gs))
	for _, g := range gs {
		parts = append(parts, g+"="+string(w[catalog.GroupID(g)]))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}
