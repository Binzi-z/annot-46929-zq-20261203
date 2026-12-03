package catalog

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
)

// SampleSpec is the synthetic fixture shape used by task/sample.json: a
// three-group cycle whose edges all apply one binary rule over the same
// value set.
type SampleSpec struct {
	Rule      string `json:"rule"`
	Values    []int  `json:"values"`
	Relations []struct {
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"relations"`
	Groups []string `json:"groups"`
}

// LoadSampleSpec reads a task/sample.json-style file.
func LoadSampleSpec(path string) (*SampleSpec, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var sp SampleSpec
	if err := json.Unmarshal(b, &sp); err != nil {
		return nil, err
	}
	return &sp, nil
}

var roleCN = map[string]string{
	"top":     "桌板",
	"legs":    "桌腿",
	"drawer":  "抽屉",
	"handle":  "拉手",
	"shelf":   "搁板",
	"lamp":    "台灯",
	"classic": "经典书桌套装",
	"bistro":  "轻食书桌套装",
	"loopok":  "闭环书桌套装",
}

func roleName(id string) string {
	if n, ok := roleCN[id]; ok {
		return n
	}
	return id
}

// CatalogFromSample builds a catalog from a SampleSpec. The only rules
// understood are "different values on each edge" (the task sample) and
// "equal values on each edge" (a satisfiable cycle variant).
func CatalogFromSample(sp *SampleSpec) (*Catalog, error) {
	if sp == nil {
		return nil, fmt.Errorf("nil sample spec")
	}
	c := &Catalog{Name: "synthetic-sample-cycle"}
	for i, g := range sp.Groups {
		c.Groups = append(c.Groups, Group{ID: GroupID(g), Name: roleName(g), Seq: i})
	}
	for gi, g := range sp.Groups {
		for vi, v := range sp.Values {
			c.Options = append(c.Options, Option{
				ID:      ValueID(fmt.Sprintf("%s-v%d", g, v)),
				GroupID: GroupID(g),
				Name:    fmt.Sprintf("%s值%d", roleName(g), v),
				Active:  true,
				Seq:     gi*10 + vi,
			})
		}
	}
	for _, rel := range sp.Relations {
		e := Edge{ID: EdgeID(fmt.Sprintf("edge-%s-%s", rel.From, rel.To)), A: GroupID(rel.From), B: GroupID(rel.To)}
		for _, a := range sp.Values {
			for _, b := range sp.Values {
				ok := false
				switch sp.Rule {
				case "different values on each edge":
					ok = a != b
				case "equal values on each edge":
					ok = a == b
				default:
					return nil, fmt.Errorf("unsupported sample rule %q", sp.Rule)
				}
				if ok {
					e.AllowedPairs = append(e.AllowedPairs, Pair{
						A: ValueID(fmt.Sprintf("%s-v%d", rel.From, a)),
						B: ValueID(fmt.Sprintf("%s-v%d", rel.To, b)),
					})
				}
			}
		}
		e.AllowedPairs = NormalizePairs(e.AllowedPairs)
		c.Edges = append(c.Edges, e)
	}
	return c, nil
}

// NewSampleTriangleCatalog reproduces task/sample.json in code: groups
// top/legs/drawer with values v0/v1 and "different on every edge". A triangle
// with a binary inequality relation has no global assignment, although each
// edge table alone is non-empty.
func NewSampleTriangleCatalog() *Catalog {
	sp := &SampleSpec{
		Rule:   "different values on each edge",
		Values: []int{0, 1},
		Groups: []string{"top", "legs", "drawer"},
	}
	for _, r := range []struct{ From, To string }{
		{"top", "legs"},
		{"legs", "drawer"},
		{"drawer", "top"},
	} {
		sp.Relations = append(sp.Relations, struct {
			From string `json:"from"`
			To   string `json:"to"`
		}{From: r.From, To: r.To})
	}
	c, err := CatalogFromSample(sp)
	if err != nil {
		panic(err) // synthetic constant cannot fail
	}
	return c
}

// MergeCatalogs concatenates catalogs into one. IDs across the inputs must be
// disjoint (the fixtures are built that way).
func MergeCatalogs(name string, cats ...*Catalog) *Catalog {
	out := &Catalog{Name: name}
	for _, c := range cats {
		out.Groups = append(out.Groups, c.Groups...)
		out.Options = append(out.Options, c.Options...)
		out.Edges = append(out.Edges, c.Edges...)
	}
	return out
}

// NewDemoCatalog is a small healthy catalog used by the HTTP server and the
// discontinued-option acceptance scenario. It contains a chain, a tree, a
// satisfiable three-cycle and an isolated group — four independent
// components — with hand-auditable tables and a known canonical selection.
func NewDemoCatalog() *Catalog {
	c := &Catalog{Name: "synthetic-demo-desk-store"}
	addGroup := func(id, name string, seq int) GroupID {
		gid := GroupID(id)
		c.Groups = append(c.Groups, Group{ID: gid, Name: name, Seq: seq})
		return gid
	}
	addOpt := func(g GroupID, id, name string, seq int) ValueID {
		vid := ValueID(id)
		c.Options = append(c.Options, Option{ID: vid, GroupID: g, Name: name, Active: true, Seq: seq})
		return vid
	}
	addEdge := func(id string, a, b GroupID, pairs ...Pair) EdgeID {
		eid := EdgeID(id)
		c.Edges = append(c.Edges, Edge{ID: eid, A: a, B: b, AllowedPairs: NormalizePairs(pairs)})
		return eid
	}

	// Component 1: classic chain top -> legs -> drawer.
	top := addGroup("top", "经典桌板", 0)
	legs := addGroup("legs", "经典桌腿", 1)
	drawer := addGroup("drawer", "经典抽屉", 2)
	topOak := addOpt(top, "top-oak", "橡木桌板", 0)
	topWalnut := addOpt(top, "top-walnut", "胡桃木桌板", 1)
	legsWood := addOpt(legs, "legs-wood", "实木桌腿", 0)
	legsMetal := addOpt(legs, "legs-metal", "金属桌腿", 1)
	drawer2 := addOpt(drawer, "drawer-2", "双抽抽屉", 0)
	drawer3 := addOpt(drawer, "drawer-3", "三抽抽屉", 1)
	addEdge("edge-top-legs", top, legs,
		Pair{A: topOak, B: legsWood},
		Pair{A: topOak, B: legsMetal},
		Pair{A: topWalnut, B: legsMetal},
	)
	addEdge("edge-legs-drawer", legs, drawer,
		Pair{A: legsWood, B: drawer2},
		Pair{A: legsWood, B: drawer3},
		Pair{A: legsMetal, B: drawer3},
	)

	// Component 2: bistro tree, top is the hub connected to legs and drawer.
	tt := addGroup("tree-top", "轻食桌板", 10)
	tl := addGroup("tree-legs", "轻食桌腿", 11)
	td := addGroup("tree-drawer", "轻食抽屉", 12)
	ttOak := addOpt(tt, "tt-oak", "浅橡桌板", 0)
	ttWhite := addOpt(tt, "tt-white", "白色桌板", 1)
	tlWood := addOpt(tl, "tl-wood", "木色桌腿", 0)
	tlSteel := addOpt(tl, "tl-steel", "钢色桌腿", 1)
	tdSmall := addOpt(td, "td-small", "小抽屉", 0)
	tdLarge := addOpt(td, "td-large", "大抽屉", 1)
	addEdge("edge-tree-top-legs", tt, tl,
		Pair{A: ttOak, B: tlWood},
		Pair{A: ttWhite, B: tlSteel},
	)
	addEdge("edge-tree-top-drawer", tt, td,
		Pair{A: ttOak, B: tdSmall},
		Pair{A: ttWhite, B: tdLarge},
	)

	// Component 3: satisfiable three-cycle with equality-style tables.
	lpTop := addGroup("lp-top", "闭环桌板", 20)
	lpLegs := addGroup("lp-legs", "闭环桌腿", 21)
	lpDrawer := addGroup("lp-drawer", "闭环抽屉", 22)
	lpTA := addOpt(lpTop, "lp-top-a", "闭环桌板A", 0)
	lpTB := addOpt(lpTop, "lp-top-b", "闭环桌板B", 1)
	lpLA := addOpt(lpLegs, "lp-legs-a", "闭环桌腿A", 0)
	lpLB := addOpt(lpLegs, "lp-legs-b", "闭环桌腿B", 1)
	lpDA := addOpt(lpDrawer, "lp-drawer-a", "闭环抽屉A", 0)
	lpDB := addOpt(lpDrawer, "lp-drawer-b", "闭环抽屉B", 1)
	addEdge("edge-lp-top-legs", lpTop, lpLegs,
		Pair{A: lpTA, B: lpLA}, Pair{A: lpTB, B: lpLB})
	addEdge("edge-lp-legs-drawer", lpLegs, lpDrawer,
		Pair{A: lpLA, B: lpDA}, Pair{A: lpLB, B: lpDB})
	addEdge("edge-lp-drawer-top", lpDrawer, lpTop,
		Pair{A: lpDA, B: lpTA}, Pair{A: lpDB, B: lpTB})

	// Component 4: an isolated group with no constraints.
	lamp := addGroup("extra-lamp", "配套台灯", 30)
	addOpt(lamp, "lamp-led", "LED 台灯", 0)
	addOpt(lamp, "lamp-warm", "暖光台灯", 1)

	return c
}

// FixtureComponent is metadata for one independent store-set component in the
// large synthetic fixture.
type FixtureComponent struct {
	Index     int
	ID        string
	Prefix    string
	Kind      string
	GroupIDs  []GroupID
	EdgeIDs   []EdgeID
	Canonical map[GroupID]ValueID // one guaranteed-complete legal assignment
}

// LargeFixture is many mutually unrelated synthetic desk-set components.
type LargeFixture struct {
	Catalog     *Catalog
	Components  []FixtureComponent
	Target      *FixtureComponent
	TargetEdge  EdgeID
	TargetIndex int
}

// NewLargeFixture builds n independent store-set components. Each component
// is a chain, tree, satisfiable cycle or 4-group chain depending on i%4.
// Every generated compatibility table contains the component's canonical
// assignment, so the whole catalog always has at least one solution per
// component; random extra pairs create real per-option availability spread.
func NewLargeFixture(n int) *LargeFixture {
	if n <= 0 {
		n = 1
	}
	c := &Catalog{Name: fmt.Sprintf("synthetic-large-%d", n)}
	fx := &LargeFixture{Catalog: c}
	rng := rand.New(rand.NewSource(20261204))
	groupSeq := 0

	for i := 0; i < n; i++ {
		prefix := fmt.Sprintf("set-%04d", i)
		kind := []string{"chain3", "tree3", "cycle3", "chain4"}[i%4]
		roles := []string{"top", "legs", "drawer"}
		if kind == "chain4" {
			roles = []string{"top", "legs", "drawer", "handle"}
		}
		fc := FixtureComponent{
			Index:     i,
			Prefix:    prefix,
			Kind:      kind,
			Canonical: map[GroupID]ValueID{},
		}
		optIDs := map[string][]ValueID{} // role -> option ids in seq order
		canonIdx := map[string]int{}

		for _, role := range roles {
			gid := GroupID(prefix + "." + role)
			fc.GroupIDs = append(fc.GroupIDs, gid)
			c.Groups = append(c.Groups, Group{ID: gid, Name: fmt.Sprintf("合成%s·%s", roleName(role), prefix), Seq: groupSeq})
			groupSeq++

			k := 3 + rng.Intn(3) // 3..5 options
			ids := make([]ValueID, 0, k)
			for j := 0; j < k; j++ {
				vid := ValueID(fmt.Sprintf("%s.%s.o%d", prefix, role, j))
				ids = append(ids, vid)
				c.Options = append(c.Options, Option{
					ID:      vid,
					GroupID: gid,
					Name:    fmt.Sprintf("合成%s %s-%d", roleName(role), prefix, j+1),
					Active:  true,
					Seq:     j,
				})
			}
			optIDs[role] = ids
			ci := rng.Intn(k)
			canonIdx[role] = ci
			fc.Canonical[gid] = ids[ci]
		}

		type rolePair struct{ A, B string }
		var edgeRoles []rolePair
		switch kind {
		case "chain3":
			edgeRoles = []rolePair{{"top", "legs"}, {"legs", "drawer"}}
		case "tree3":
			edgeRoles = []rolePair{{"top", "legs"}, {"top", "drawer"}}
		case "cycle3":
			edgeRoles = []rolePair{{"top", "legs"}, {"legs", "drawer"}, {"drawer", "top"}}
		case "chain4":
			edgeRoles = []rolePair{{"top", "legs"}, {"legs", "drawer"}, {"drawer", "handle"}}
		}

		for _, er := range edgeRoles {
			gA := GroupID(prefix + "." + er.A)
			gB := GroupID(prefix + "." + er.B)
			eid := EdgeID(fmt.Sprintf("edge-%s-%s-%s", prefix, er.A, er.B))
			fc.EdgeIDs = append(fc.EdgeIDs, eid)
			e := Edge{ID: eid, A: gA, B: gB}
			canonA := fc.Canonical[gA]
			canonB := fc.Canonical[gB]
			e.AllowedPairs = append(e.AllowedPairs, Pair{A: canonA, B: canonB})
			for _, oa := range optIDs[er.A] {
				for _, ob := range optIDs[er.B] {
					if oa == canonA && ob == canonB {
						continue
					}
					if rng.Float64() < 0.42 {
						e.AllowedPairs = append(e.AllowedPairs, Pair{A: oa, B: ob})
					}
				}
			}
			e.AllowedPairs = NormalizePairs(e.AllowedPairs)
			c.Edges = append(c.Edges, e)
		}

		fc.ID = ComponentLabel(fc.GroupIDs)
		fx.Components = append(fx.Components, fc)
	}

	targetIdx := 42
	if targetIdx >= n {
		targetIdx = n - 1
	}
	fx.TargetIndex = targetIdx
	fx.Target = &fx.Components[targetIdx]
	fx.TargetEdge = fx.Target.EdgeIDs[0]
	return fx
}

// MutationBatch builds a valid batch replacing the target edge's table with a
// deterministic freshly generated table that still contains the target
// component's canonical pair, i.e. the component stays solvable while its
// fingerprint and availability may change.
func (fx *LargeFixture) MutationBatch(seed int64, baseVersion int64) BatchRequest {
	var e Edge
	for _, edge := range fx.Catalog.Edges {
		if edge.ID == fx.TargetEdge {
			e = edge
			break
		}
	}
	if e.ID == "" {
		panic("target edge missing from fixture catalog")
	}
	rng := rand.New(rand.NewSource(seed))
	optsA := fx.Catalog.OptionsOfGroup(e.A)
	optsB := fx.Catalog.OptionsOfGroup(e.B)
	canonA := fx.Target.Canonical[e.A]
	canonB := fx.Target.Canonical[e.B]
	pairs := []Pair{{A: canonA, B: canonB}}
	for _, oa := range optsA {
		for _, ob := range optsB {
			if oa.ID == canonA && ob.ID == canonB {
				continue
			}
			if rng.Float64() < 0.5 {
				pairs = append(pairs, Pair{A: oa.ID, B: ob.ID})
			}
		}
	}
	return BatchRequest{
		BaseVersion: baseVersion,
		Changes: []Change{{
			Op:           OpSetCompatibility,
			EdgeID:       e.ID,
			AllowedPairs: NormalizePairs(pairs),
		}},
	}
}
