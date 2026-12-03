// Package service wires the catalog store, the per-component cache and the
// CSP solver into the configurator application API: save sessions, query
// group option availability, and expose the three distinguished outcomes
// (ok / current selection infeasible / catalog version changed).
package service

import (
	"context"
	"errors"
	"fmt"

	"example.com/service-pilot/s10/internal/cache"
	"example.com/service-pilot/s10/internal/catalog"
	"example.com/service-pilot/s10/internal/csp"
)

// Outcome statuses returned by Query.
const (
	// StatusOK means at least one complete legal combination exists for the
	// current selection; individual options may still be unavailable.
	StatusOK = "ok"
	// StatusSelectionInfeasible means the saved/inline selection itself cannot
	// be completed (e.g. a selected option was discontinued or the constraints
	// contradict the picks / a cyclic table has no global solution).
	StatusSelectionInfeasible = "selection_infeasible"
	// StatusVersionChanged means the client's known catalog version is not the
	// current one; the client must reload the catalog and retry.
	StatusVersionChanged = "version_changed"
)

// Sentinel errors mapped to HTTP statuses by the transport layer.
var (
	ErrUnknownCatalogVersion = errors.New("unknown catalog version")
	ErrUnknownComponent      = errors.New("unknown component")
	ErrInvalidSelection      = errors.New("invalid selection")
)

// QueryRequest is the availability query input.
type QueryRequest struct {
	// SessionID loads a saved selection; inline Selection is merged on top.
	SessionID string `json:"session_id,omitempty"`
	// Selection is the inline/current choice (group -> value).
	Selection Selection `json:"selection,omitempty"`
	// ComponentID optionally scopes the query to one connected component
	// (a single store-set family). Empty means the whole catalog.
	ComponentID string `json:"component_id,omitempty"`
	// CatalogVersion pins the query to an immutable historical version
	// (old-version queries arriving during a batch update). Zero = current.
	CatalogVersion int64 `json:"catalog_version,omitempty"`
	// KnownVersion is the catalog version the client UI was built from;
	// mismatch with current yields StatusVersionChanged.
	KnownVersion int64 `json:"known_version,omitempty"`
	// IncludeStats attaches per-component cache/solve diagnostics.
	IncludeStats bool `json:"include_stats,omitempty"`
}

// OptionView is one option with its availability verdict.
type OptionView struct {
	ID        catalog.ValueID `json:"id"`
	Name      string          `json:"name"`
	Active    bool            `json:"active"`
	Available bool            `json:"available"`
}

// GroupView is one group and its ordered options.
type GroupView struct {
	ID       catalog.GroupID `json:"id"`
	Name     string          `json:"name"`
	Selected catalog.ValueID `json:"selected,omitempty"`
	Options  []OptionView    `json:"options"`
}

// Reason explains an infeasible outcome in a machine-readable way.
type Reason struct {
	Code      string `json:"code"`
	Component string `json:"component,omitempty"`
	Group     string `json:"group,omitempty"`
	Value     string `json:"value,omitempty"`
	Message   string `json:"message"`
}

// ComponentStat reports cache/solve activity for one component in a query.
type ComponentStat struct {
	ID              string   `json:"id"`
	Key             string   `json:"key"`
	Groups          []string `json:"groups"`
	Edges           int      `json:"edges"`
	CacheHit        bool     `json:"cache_hit"`
	Recomputed      bool     `json:"recomputed"`
	SolveCalls      int      `json:"solve_calls"`
	NodesVisited    int64    `json:"nodes_visited"`
	EdgeEvaluations int64    `json:"edge_evaluations"`
}

// ComputeStats is the reportable cache/solve accounting for one query.
type ComputeStats struct {
	ComponentsTotal       int             `json:"components_total"`
	ComponentsEvaluated   int             `json:"components_evaluated"`
	CacheHits             int             `json:"cache_hits"`
	CacheMisses           int             `json:"cache_misses"`
	RecomputedComponents  []string        `json:"recomputed_components"`
	FreshEdgeEvaluations  int64           `json:"fresh_edge_evaluations"`
	CachedEdgeEvaluations int64           `json:"cached_edge_evaluations"`
	PerComponent          []ComponentStat `json:"per_component"`
}

// QueryResult is the availability report.
type QueryResult struct {
	Status         string        `json:"status"`
	CatalogVersion int64         `json:"catalog_version"`
	CurrentVersion int64         `json:"current_version"`
	ComponentID    string        `json:"component_id,omitempty"`
	Groups         []GroupView   `json:"groups"`
	Witness        Selection     `json:"witness,omitempty"`
	Reasons        []Reason      `json:"reasons,omitempty"`
	Stats          *ComputeStats `json:"stats,omitempty"`
}

// Service is the application service.
type Service struct {
	Store    *catalog.Store
	Sessions *SessionStore
	Cache    *cache.Cache
}

// New constructs a Service over a catalog store with fresh session/cache state.
func New(st *catalog.Store) *Service {
	return &Service{
		Store:    st,
		Sessions: NewSessionStore(),
		Cache:    cache.New(),
	}
}

// ValidateSelection checks that every group and value exists in cat and the
// value belongs to the group. It deliberately does NOT check Active: a saved
// selection may reference an option that a later batch discontinues, and the
// query must report that as an infeasible selection rather than reject the
// stored choice.
func ValidateSelection(cat *catalog.Catalog, sel Selection) error {
	gidx := cat.GroupIndex()
	oidx := cat.OptionIndex()
	for g, v := range sel {
		if _, ok := gidx[g]; !ok {
			return fmt.Errorf("%w: unknown group %q", ErrInvalidSelection, g)
		}
		o, ok := oidx[v]
		if !ok {
			return fmt.Errorf("%w: unknown option %q", ErrInvalidSelection, v)
		}
		if o.GroupID != g {
			return fmt.Errorf("%w: option %q belongs to group %q, not %q", ErrInvalidSelection, v, o.GroupID, g)
		}
	}
	return nil
}

type componentOut struct {
	comp  *csp.Component
	avail *csp.Availability
	fixes Selection
}

// Query evaluates availability for the request.
func (s *Service) Query(ctx context.Context, req QueryRequest) (*QueryResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	current := s.Store.Current()

	var cat *catalog.Catalog
	if req.CatalogVersion != 0 {
		c, ok := s.Store.Version(req.CatalogVersion)
		if !ok {
			return nil, fmt.Errorf("%w: version %d", ErrUnknownCatalogVersion, req.CatalogVersion)
		}
		cat = c
	} else {
		cat = current
		// The client rendered an older catalog: signal the version change
		// before computing anything against the new data.
		if req.KnownVersion != 0 && req.KnownVersion != current.Version {
			return &QueryResult{
				Status:         StatusVersionChanged,
				CatalogVersion: req.KnownVersion,
				CurrentVersion: current.Version,
			}, nil
		}
	}

	sel := Selection{}
	if req.SessionID != "" {
		if sess, ok := s.Sessions.Get(req.SessionID); ok {
			for g, v := range sess.Selection {
				sel[g] = v
			}
			if req.ComponentID == "" && sess.ComponentID != "" {
				req.ComponentID = sess.ComponentID
			}
		}
	}
	for g, v := range req.Selection {
		sel[g] = v
	}
	if err := ValidateSelection(cat, sel); err != nil {
		return nil, err
	}

	allComps := csp.Decompose(cat)
	comps := allComps
	if req.ComponentID != "" {
		filtered := make([]*csp.Component, 0, len(allComps))
		for _, c := range allComps {
			if c.ID == req.ComponentID || c.Key == req.ComponentID {
				filtered = append(filtered, c)
			}
		}
		if len(filtered) == 0 {
			return nil, fmt.Errorf("%w: %q", ErrUnknownComponent, req.ComponentID)
		}
		comps = filtered
	}

	result := &QueryResult{
		CatalogVersion: cat.Version,
		CurrentVersion: current.Version,
		ComponentID:    req.ComponentID,
	}
	stats := &ComputeStats{
		ComponentsTotal:      len(allComps),
		ComponentsEvaluated:  len(comps),
		RecomputedComponents: []string{},
		PerComponent:         []ComponentStat{},
	}

	outs := make([]componentOut, 0, len(comps))
	groupAvail := make(map[catalog.GroupID]*csp.Availability, len(cat.Groups))
	globalFeasible := true
	witness := Selection{}
	oidx := cat.OptionIndex()

	for _, comp := range comps {
		localFixes := Selection{}
		for g, v := range sel {
			if comp.HasGroup(g) {
				localFixes[g] = v
			}
		}
		fingerprint := csp.ComponentFingerprint(cat, comp)
		key := fingerprint + "|" + csp.FixSignature(localFixes)

		avail, hit := s.Cache.Get(key, func() *csp.Availability {
			return csp.ComputeAvailability(cat, comp, localFixes)
		})

		for _, g := range comp.Groups {
			groupAvail[g] = avail
		}
		outs = append(outs, componentOut{comp: comp, avail: avail, fixes: localFixes})

		cs := ComponentStat{
			ID:              comp.ID,
			Key:             comp.Key,
			Groups:          make([]string, 0, len(comp.Groups)),
			Edges:           len(comp.Edges),
			CacheHit:        hit,
			Recomputed:      !hit,
			SolveCalls:      avail.Stats.SolveCalls,
			NodesVisited:    avail.Stats.NodesVisited,
			EdgeEvaluations: avail.Stats.EdgeEvaluations,
		}
		for _, g := range comp.Groups {
			cs.Groups = append(cs.Groups, string(g))
		}
		stats.PerComponent = append(stats.PerComponent, cs)

		if hit {
			stats.CacheHits++
			stats.CachedEdgeEvaluations += avail.Stats.EdgeEvaluations
		} else {
			stats.CacheMisses++
			stats.FreshEdgeEvaluations += avail.Stats.EdgeEvaluations
			stats.RecomputedComponents = append(stats.RecomputedComponents, comp.ID)
		}

		if !avail.Feasible {
			globalFeasible = false
			continue
		}
		for g, v := range avail.Witness {
			witness[g] = v
		}
	}

	// Assemble group views in canonical catalog order, restricted to the
	// evaluated scope.
	for _, g := range cat.Groups {
		avail, inScope := groupAvail[g.ID]
		if !inScope {
			continue
		}
		gv := GroupView{ID: g.ID, Name: g.Name, Selected: sel[g.ID]}
		for _, o := range cat.OptionsOfGroup(g.ID) {
			available := o.Active && avail.Available[g.ID][o.ID]
			gv.Options = append(gv.Options, OptionView{
				ID:        o.ID,
				Name:      o.Name,
				Active:    o.Active,
				Available: available,
			})
		}
		result.Groups = append(result.Groups, gv)
	}

	// Reasons: discontinued selected options first (catalog order).
	for _, g := range cat.Groups {
		v, ok := sel[g.ID]
		if !ok {
			continue
		}
		if o, exists := oidx[v]; exists && !o.Active {
			result.Reasons = append(result.Reasons, Reason{
				Code:    "selected_option_discontinued",
				Group:   string(g.ID),
				Value:   string(v),
				Message: fmt.Sprintf("已选选项 %s（%s）已停售，无法组成可交付套装", v, o.Name),
			})
		}
	}
	// Then per-component infeasibility classification (component order).
	for _, out := range outs {
		if out.avail.Feasible {
			continue
		}
		discontinued := false
		for g, v := range out.fixes {
			if o, ok := oidx[v]; ok && !o.Active {
				discontinued = true
				_ = g
			}
		}
		switch {
		case discontinued:
			// The discontinued-option reason above already names the value.
			result.Reasons = append(result.Reasons, Reason{
				Code:      "selection_blocked_by_discontinued_option",
				Component: out.comp.ID,
				Message:   fmt.Sprintf("组件 %s 因已选选项停售而无完整搭配", out.comp.ID),
			})
		case len(out.fixes) > 0:
			result.Reasons = append(result.Reasons, Reason{
				Code:      "selection_constraint_conflict",
				Component: out.comp.ID,
				Message:   fmt.Sprintf("组件 %s 的兼容约束下，当前已选值不存在完整搭配（可能是闭环矛盾）", out.comp.ID),
			})
		default:
			result.Reasons = append(result.Reasons, Reason{
				Code:      "catalog_component_unsatisfiable",
				Component: out.comp.ID,
				Message:   fmt.Sprintf("组件 %s 的兼容表本身不存在全局解（例如三组闭环奇偶矛盾），每条边单独可能有解", out.comp.ID),
			})
		}
	}

	if globalFeasible {
		result.Status = StatusOK
		result.Witness = witness
	} else {
		result.Status = StatusSelectionInfeasible
	}
	if req.IncludeStats {
		result.Stats = stats
	}
	return result, nil
}

// AvailabilitySnapshot is a compact comparable view of a result's
// per-group option flags, used by the report and equivalence tests.
type AvailabilitySnapshot map[string]map[string]bool

// Snapshot extracts group -> option -> available from a QueryResult.
func Snapshot(r *QueryResult) AvailabilitySnapshot {
	out := AvailabilitySnapshot{}
	for _, g := range r.Groups {
		m := make(map[string]bool, len(g.Options))
		for _, o := range g.Options {
			m[string(o.ID)] = o.Available
		}
		out[string(g.ID)] = m
	}
	return out
}
