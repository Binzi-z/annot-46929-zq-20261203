package catalog

import (
	"errors"
	"fmt"
	"sync"
)

// ChangeOp enumerates the supported merchant batch operations.
const (
	OpSetCompatibility   = "set_compatibility"   // replace one edge's allowed-pair table
	OpDiscontinueOptions = "discontinue_options" // mark options inactive (停售)
	OpActivateOptions    = "activate_options"    // re-mark options active
)

// Change is one atomic batch entry. Which fields are used depends on Op.
type Change struct {
	Op           string    `json:"op"`
	EdgeID       EdgeID    `json:"edge_id,omitempty"`
	AllowedPairs []Pair    `json:"allowed_pairs,omitempty"`
	OptionIDs    []ValueID `json:"option_ids,omitempty"`
}

// BatchRequest is a merchant batch change. BaseVersion, when non-zero, is an
// optimistic-concurrency check against the current version.
type BatchRequest struct {
	BaseVersion int64    `json:"base_version"`
	Changes     []Change `json:"changes"`
}

// BatchIssue describes one rejected batch entry.
type BatchIssue struct {
	Index   int    `json:"index"`
	Op      string `json:"op"`
	Message string `json:"message"`
}

// BatchError means the batch input is structurally/referentially invalid.
// The store guarantees the previous catalog version remains current and
// untouched. A logically unsatisfiable but well-formed table is NOT a batch
// error — solvability is evaluated by the CSP layer at query time.
type BatchError struct {
	Issues []BatchIssue `json:"issues"`
}

func (e *BatchError) Error() string {
	if len(e.Issues) == 0 {
		return "invalid catalog batch"
	}
	return fmt.Sprintf("invalid catalog batch: %s", e.Issues[0].Message)
}

// VersionConflictError is returned when a batch bases itself on a stale
// catalog version.
type VersionConflictError struct {
	Base    int64 `json:"base_version"`
	Current int64 `json:"current_version"`
}

func (e *VersionConflictError) Error() string {
	return fmt.Sprintf("catalog version conflict: base=%d current=%d", e.Base, e.Current)
}

// ErrVersionConflict lets callers use errors.Is.
var ErrVersionConflict = errors.New("catalog version conflict")

func (e *VersionConflictError) Is(target error) bool { return target == ErrVersionConflict }

// Store keeps every published Catalog version immutable and serves current
// and pinned historical reads. ApplyBatch validates the whole request before
// publishing anything, so an invalid batch leaves the old version in force.
type Store struct {
	mu      sync.Mutex
	current *Catalog
	history map[int64]*Catalog
}

// NewStore publishes initial as version 1 (its Version field is normalized).
func NewStore(initial *Catalog) *Store {
	if initial == nil {
		initial = &Catalog{Name: "empty"}
	}
	initial.Version = 1
	s := &Store{history: make(map[int64]*Catalog)}
	s.current = initial
	s.history[1] = initial
	return s
}

// Current returns the active catalog snapshot. The returned pointer is
// immutable and safe to read concurrently with ApplyBatch.
func (s *Store) Current() *Catalog {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current
}

// Version returns the immutable snapshot for a published version.
func (s *Store) Version(v int64) (*Catalog, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.history[v]
	return c, ok
}

// Versions returns the number of retained versions (mainly for diagnostics).
func (s *Store) Versions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.history)
}

// ApplyBatch validates and atomically publishes a new catalog version. On any
// validation or concurrency failure the current version is unchanged.
func (s *Store) ApplyBatch(req BatchRequest) (*Catalog, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	base := s.current
	if req.BaseVersion != 0 && req.BaseVersion != base.Version {
		return nil, &VersionConflictError{Base: req.BaseVersion, Current: base.Version}
	}
	if len(req.Changes) == 0 {
		return nil, &BatchError{Issues: []BatchIssue{{Index: -1, Op: "", Message: "batch must contain at least one change"}}}
	}

	issues := validateBatch(base, req.Changes)
	if len(issues) > 0 {
		return nil, &BatchError{Issues: issues}
	}

	next := base.Clone()
	next.Version = base.Version + 1
	for i, ch := range req.Changes {
		if err := applyChange(next, ch); err != nil {
			// Defensive: validation above should have prevented this.
			return nil, &BatchError{Issues: []BatchIssue{{Index: i, Op: ch.Op, Message: err.Error()}}}
		}
	}
	s.history[next.Version] = next
	s.current = next
	return next, nil
}

func validateBatch(c *Catalog, changes []Change) []BatchIssue {
	var issues []BatchIssue
	oidx := c.OptionIndex()
	eidx := c.EdgeIndex()

	for i, ch := range changes {
		switch ch.Op {
		case OpSetCompatibility:
			e, ok := eidx[ch.EdgeID]
			if !ok {
				issues = append(issues, BatchIssue{Index: i, Op: ch.Op, Message: fmt.Sprintf("unknown edge_id %q", ch.EdgeID)})
				continue
			}
			if len(ch.AllowedPairs) == 0 {
				issues = append(issues, BatchIssue{Index: i, Op: ch.Op, Message: "allowed_pairs must not be empty; use a non-empty table or discontinue the component's options"})
				continue
			}
			for j, p := range ch.AllowedPairs {
				oa, okA := oidx[p.A]
				if !okA {
					issues = append(issues, BatchIssue{Index: i, Op: ch.Op, Message: fmt.Sprintf("pair[%d].a references unknown option %q", j, p.A)})
					continue
				}
				if oa.GroupID != e.A {
					issues = append(issues, BatchIssue{Index: i, Op: ch.Op, Message: fmt.Sprintf("pair[%d].a=%q belongs to group %q but edge %q orientation expects %q", j, p.A, oa.GroupID, e.ID, e.A)})
				}
				ob, okB := oidx[p.B]
				if !okB {
					issues = append(issues, BatchIssue{Index: i, Op: ch.Op, Message: fmt.Sprintf("pair[%d].b references unknown option %q", j, p.B)})
					continue
				}
				if ob.GroupID != e.B {
					issues = append(issues, BatchIssue{Index: i, Op: ch.Op, Message: fmt.Sprintf("pair[%d].b=%q belongs to group %q but edge %q orientation expects %q", j, p.B, ob.GroupID, e.ID, e.B)})
				}
			}
		case OpDiscontinueOptions, OpActivateOptions:
			if len(ch.OptionIDs) == 0 {
				issues = append(issues, BatchIssue{Index: i, Op: ch.Op, Message: "option_ids must not be empty"})
				continue
			}
			for j, id := range ch.OptionIDs {
				if _, ok := oidx[id]; !ok {
					issues = append(issues, BatchIssue{Index: i, Op: ch.Op, Message: fmt.Sprintf("option_ids[%d] references unknown option %q", j, id)})
				}
			}
		default:
			issues = append(issues, BatchIssue{Index: i, Op: ch.Op, Message: fmt.Sprintf("unknown op %q", ch.Op)})
		}
	}
	return issues
}

func applyChange(c *Catalog, ch Change) error {
	switch ch.Op {
	case OpSetCompatibility:
		for i := range c.Edges {
			if c.Edges[i].ID == ch.EdgeID {
				c.Edges[i].AllowedPairs = NormalizePairs(ch.AllowedPairs)
				return nil
			}
		}
		return fmt.Errorf("edge %q not found", ch.EdgeID)
	case OpDiscontinueOptions:
		return setActive(c, ch.OptionIDs, false)
	case OpActivateOptions:
		return setActive(c, ch.OptionIDs, true)
	default:
		return fmt.Errorf("unknown op %q", ch.Op)
	}
}

func setActive(c *Catalog, ids []ValueID, active bool) error {
	want := make(map[ValueID]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	found := make(map[ValueID]bool, len(ids))
	for i := range c.Options {
		if want[c.Options[i].ID] {
			c.Options[i].Active = active
			found[c.Options[i].ID] = true
		}
	}
	for id := range want {
		if !found[id] {
			return fmt.Errorf("option %q not found", id)
		}
	}
	return nil
}
