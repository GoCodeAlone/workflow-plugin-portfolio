package deps

import (
	"sort"
	"strings"
)

// QueryOptions controls which dependency edges participate in reverse-dependency
// and topological cascade queries.
type QueryOptions struct {
	// IncludeExamples opts example/testdata/fixture edges into queries (default false).
	IncludeExamples bool
	// IncludeHistorical opts legacy/deprecated/historical edges into queries (default false).
	IncludeHistorical bool
	// IncludeUnverified opts unverified/dynamic/local-replace edges into queries (default false).
	IncludeUnverified bool
	// Scopes, when non-empty, overrides the default scope set explicitly.
	Scopes []EdgeScope
	// Kinds, when non-empty, restricts queries to the listed EdgeKinds.
	Kinds []EdgeKind
}

func (o QueryOptions) allowsScope(s EdgeScope) bool {
	if len(o.Scopes) > 0 {
		for _, allowed := range o.Scopes {
			if allowed == s {
				return true
			}
		}
		return false
	}
	switch s {
	case ScopeRuntime, ScopeNestedModule, ScopeToolCI:
		return true
	case ScopeExample:
		return o.IncludeExamples
	case ScopeHistorical:
		return o.IncludeHistorical
	case ScopeUnverified:
		return o.IncludeUnverified
	default:
		return false
	}
}

func (o QueryOptions) allowsKind(k EdgeKind) bool {
	if len(o.Kinds) == 0 {
		return true
	}
	for _, allowed := range o.Kinds {
		if allowed == k {
			return true
		}
	}
	return false
}

// ConsumerSummary summarizes how one consumer repository depends on a target.
type ConsumerSummary struct {
	Repo     string      `json:"repo"`
	Versions []string    `json:"versions,omitempty"`
	Kinds    []EdgeKind  `json:"kinds,omitempty"`
	Scopes   []EdgeScope `json:"scopes,omitempty"`
	Paths    []string    `json:"paths,omitempty"`
	Edges    int         `json:"edges"`
}

// ReverseResult holds the direct and transitive downstream consumers of a target.
type ReverseResult struct {
	Target              string            `json:"target"`
	DirectConsumers     []ConsumerSummary `json:"direct_consumers"`
	TransitiveConsumers []string          `json:"transitive_consumers,omitempty"`
	MatchedEdges        []Edge            `json:"matched_edges"`
	FilteredOutEdges    int               `json:"filtered_out_edges"`
}

// CascadeWave is one deterministic topological wave in a release cascade.
type CascadeWave struct {
	Wave  int      `json:"wave"`
	Repos []string `json:"repos"`
}

// CascadeResult holds the deterministic wave-by-wave cascade plan from an
// upstream target through all reachable downstream repositories, plus any
// detected dependency cycles.
type CascadeResult struct {
	Target           string        `json:"target"`
	SeedRepos        []string      `json:"seed_repos,omitempty"`
	Waves            []CascadeWave `json:"waves"`
	Cycles           [][]string    `json:"cycles,omitempty"`
	BlockedByCycles  []string      `json:"blocked_by_cycles,omitempty"`
	TotalDownstream  int           `json:"total_downstream"`
	FilteredOutEdges int           `json:"filtered_out_edges"`
}

// TargetMatchesEdge reports whether target identifies the upstream provider of e.
// Supports canonical owner/repo ("GoCodeAlone/workflow"), repo basename
// ("workflow", "workflow-plugin-digitalocean", "digitalocean"), Go module paths
// ("github.com/GoCodeAlone/modular" matches versioned submodules such as
// "github.com/GoCodeAlone/modular/modules/eventbus/v2"), and exact providers
// ("iac.provider:digitalocean", "golang").
func TargetMatchesEdge(target string, e Edge) bool {
	t := strings.ToLower(strings.TrimSpace(target))
	if t == "" {
		return false
	}
	prov := strings.ToLower(strings.TrimSpace(e.Provider))
	provRepo := strings.ToLower(strings.TrimSpace(e.ProviderRepo))

	if prov == t || (provRepo != "" && provRepo == t) {
		return true
	}
	// Module prefix match (e.g. github.com/GoCodeAlone/modular matches submodules).
	if strings.HasPrefix(prov, t+"/") {
		return true
	}
	// Normalized GitHub repo match (e.g. github.com/GoCodeAlone/workflow -> GoCodeAlone/workflow).
	if normTarget := strings.ToLower(NormalizeGitHubProviderRepo(target)); normTarget != "" && provRepo != "" && normTarget == provRepo {
		return true
	}
	// Basename match for single-segment targets (e.g. "workflow" or "workflow-plugin-digitalocean").
	if !strings.Contains(t, "/") && provRepo != "" {
		if idx := strings.LastIndexByte(provRepo, '/'); idx >= 0 {
			base := provRepo[idx+1:]
			if base == t || strings.TrimPrefix(base, "workflow-plugin-") == t {
				return true
			}
		}
	}
	return false
}

// ReverseDeps finds all direct and transitive downstream consumers of target
// within cat according to opts. Results are sorted deterministically.
func ReverseDeps(cat *Catalog, target string, opts QueryOptions) ReverseResult {
	res := ReverseResult{Target: strings.TrimSpace(target)}
	if cat == nil || res.Target == "" {
		return res
	}

	// Filter eligible edges and collect direct matches.
	var eligible []Edge
	var matched []Edge
	filteredOut := 0
	for _, e := range cat.Edges {
		if !opts.allowsKind(e.Kind) {
			continue
		}
		if !opts.allowsScope(e.Scope) {
			if TargetMatchesEdge(res.Target, e) {
				filteredOut++
			}
			continue
		}
		eligible = append(eligible, e)
		if TargetMatchesEdge(res.Target, e) {
			matched = append(matched, e)
		}
	}
	res.FilteredOutEdges = filteredOut

	sort.Slice(matched, func(i, j int) bool { return edgeLess(matched[i], matched[j]) })
	res.MatchedEdges = matched

	// Summarize direct consumers.
	type agg struct {
		versions map[string]struct{}
		kinds    map[EdgeKind]struct{}
		scopes   map[EdgeScope]struct{}
		paths    map[string]struct{}
		count    int
	}
	directMap := make(map[string]*agg)
	for _, e := range matched {
		if e.ConsumerRepo == "" || strings.EqualFold(e.ConsumerRepo, e.ProviderRepo) {
			continue
		}
		a, ok := directMap[e.ConsumerRepo]
		if !ok {
			a = &agg{
				versions: make(map[string]struct{}),
				kinds:    make(map[EdgeKind]struct{}),
				scopes:   make(map[EdgeScope]struct{}),
				paths:    make(map[string]struct{}),
			}
			directMap[e.ConsumerRepo] = a
		}
		a.count++
		if e.Version != "" {
			a.versions[e.Version] = struct{}{}
		}
		a.kinds[e.Kind] = struct{}{}
		a.scopes[e.Scope] = struct{}{}
		if e.ConsumerPath != "" {
			a.paths[e.ConsumerPath] = struct{}{}
		}
	}

	directRepos := make([]string, 0, len(directMap))
	for repo := range directMap {
		directRepos = append(directRepos, repo)
	}
	sort.Strings(directRepos)

	for _, repo := range directRepos {
		a := directMap[repo]
		cs := ConsumerSummary{
			Repo:  repo,
			Edges: a.count,
		}
		for v := range a.versions {
			cs.Versions = append(cs.Versions, v)
		}
		sort.Strings(cs.Versions)
		for k := range a.kinds {
			cs.Kinds = append(cs.Kinds, k)
		}
		sort.Slice(cs.Kinds, func(i, j int) bool { return cs.Kinds[i] < cs.Kinds[j] })
		for s := range a.scopes {
			cs.Scopes = append(cs.Scopes, s)
		}
		sort.Slice(cs.Scopes, func(i, j int) bool { return cs.Scopes[i] < cs.Scopes[j] })
		for p := range a.paths {
			cs.Paths = append(cs.Paths, p)
		}
		sort.Strings(cs.Paths)
		res.DirectConsumers = append(res.DirectConsumers, cs)
	}

	// Compute transitive consumers via repo->downstream adjacency built from eligible edges.
	adj := buildRepoAdjacency(eligible)
	visited := make(map[string]bool, len(directRepos))
	queue := make([]string, 0, len(directRepos))
	for _, r := range directRepos {
		visited[r] = true
		queue = append(queue, r)
	}
	var transitive []string
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range adj[cur] {
			if visited[next] {
				continue
			}
			visited[next] = true
			transitive = append(transitive, next)
			queue = append(queue, next)
		}
	}
	sort.Strings(transitive)
	res.TransitiveConsumers = transitive
	return res
}

// CascadeOrder computes the deterministic wave-by-wave topological cascade
// order starting from target through all reachable downstream repositories.
// Strongly connected components (cycles) are detected via Tarjan's algorithm
// and reported explicitly rather than silently dropped or auto-merged.
func CascadeOrder(cat *Catalog, target string, opts QueryOptions) CascadeResult {
	res := CascadeResult{Target: strings.TrimSpace(target)}
	if cat == nil || res.Target == "" {
		return res
	}

	var eligible []Edge
	directDownstream := make(map[string]bool)
	seedReposSet := make(map[string]bool)
	filteredOut := 0

	for _, e := range cat.Edges {
		if !opts.allowsKind(e.Kind) {
			continue
		}
		if !opts.allowsScope(e.Scope) {
			if TargetMatchesEdge(res.Target, e) {
				filteredOut++
			}
			continue
		}
		eligible = append(eligible, e)
		if TargetMatchesEdge(res.Target, e) {
			if e.ProviderRepo != "" {
				seedReposSet[e.ProviderRepo] = true
			}
			if e.ConsumerRepo != "" && !strings.EqualFold(e.ConsumerRepo, e.ProviderRepo) {
				directDownstream[e.ConsumerRepo] = true
			}
		}
	}
	res.FilteredOutEdges = filteredOut

	for r := range seedReposSet {
		res.SeedRepos = append(res.SeedRepos, r)
	}
	sort.Strings(res.SeedRepos)

	if len(directDownstream) == 0 {
		return res
	}

	// Build full repo->downstream adjacency across eligible inter-repo edges.
	fullAdj := buildRepoAdjacency(eligible)

	// Reachability BFS starting from directDownstream.
	reachable := make(map[string]bool, len(directDownstream))
	queue := make([]string, 0, len(directDownstream))
	for r := range directDownstream {
		reachable[r] = true
		queue = append(queue, r)
	}
	sort.Strings(queue)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, nxt := range fullAdj[cur] {
			if seedReposSet[nxt] {
				// Cycle back to the seed repo itself! Include the seed in the
				// subgraph so Tarjan SCC reports the cycle faithfully.
				if !reachable[nxt] {
					reachable[nxt] = true
					queue = append(queue, nxt)
				}
				continue
			}
			if !reachable[nxt] {
				reachable[nxt] = true
				queue = append(queue, nxt)
			}
		}
	}

	// Induce the downstream subgraph (nodes in reachable, plus edges strictly within reachable).
	nodes := make([]string, 0, len(reachable))
	for n := range reachable {
		nodes = append(nodes, n)
	}
	sort.Strings(nodes)

	subAdj := make(map[string][]string, len(nodes))
	inDegree := make(map[string]int, len(nodes))
	for _, n := range nodes {
		inDegree[n] = 0
	}
	for _, u := range nodes {
		var outs []string
		for _, v := range fullAdj[u] {
			if reachable[v] && v != u {
				outs = append(outs, v)
				inDegree[v]++
			}
		}
		sort.Strings(outs)
		subAdj[u] = outs
	}

	// Detect cycles via Tarjan's SCC on the induced subgraph.
	res.Cycles = findCyclesTarjan(nodes, subAdj)

	// Wave-based Kahn's topological sort (lexically deterministic).
	var frontier []string
	for _, n := range nodes {
		if inDegree[n] == 0 {
			frontier = append(frontier, n)
		}
	}
	sort.Strings(frontier)

	emitted := make(map[string]bool, len(nodes))
	waveNum := 1
	for len(frontier) > 0 {
		res.Waves = append(res.Waves, CascadeWave{
			Wave:  waveNum,
			Repos: frontier,
		})
		waveNum++

		nextSet := make(map[string]bool)
		for _, u := range frontier {
			emitted[u] = true
			for _, v := range subAdj[u] {
				inDegree[v]--
				if inDegree[v] == 0 {
					nextSet[v] = true
				}
			}
		}
		frontier = nil
		for n := range nextSet {
			frontier = append(frontier, n)
		}
		sort.Strings(frontier)
	}

	// Any reachable node not emitted is in or downstream of a cycle.
	for _, n := range nodes {
		if !emitted[n] {
			res.BlockedByCycles = append(res.BlockedByCycles, n)
		}
	}
	sort.Strings(res.BlockedByCycles)
	res.TotalDownstream = len(nodes)
	return res
}

// buildRepoAdjacency maps upstream ProviderRepo -> sorted unique downstream ConsumerRepos.
func buildRepoAdjacency(edges []Edge) map[string][]string {
	tmp := make(map[string]map[string]struct{})
	for _, e := range edges {
		if e.ProviderRepo == "" || e.ConsumerRepo == "" {
			continue
		}
		if strings.EqualFold(e.ProviderRepo, e.ConsumerRepo) {
			continue
		}
		if tmp[e.ProviderRepo] == nil {
			tmp[e.ProviderRepo] = make(map[string]struct{})
		}
		tmp[e.ProviderRepo][e.ConsumerRepo] = struct{}{}
	}
	adj := make(map[string][]string, len(tmp))
	for up, downs := range tmp {
		list := make([]string, 0, len(downs))
		for d := range downs {
			list = append(list, d)
		}
		sort.Strings(list)
		adj[up] = list
	}
	return adj
}

// findCyclesTarjan returns all strongly connected components with >1 node,
// sorted lexically within each component and across components.
func findCyclesTarjan(nodes []string, adj map[string][]string) [][]string {
	index := 0
	indices := make(map[string]int, len(nodes))
	lowlink := make(map[string]int, len(nodes))
	onStack := make(map[string]bool, len(nodes))
	var stack []string
	var cycles [][]string

	var strongConnect func(v string)
	strongConnect = func(v string) {
		index++
		indices[v] = index
		lowlink[v] = index
		stack = append(stack, v)
		onStack[v] = true

		for _, w := range adj[v] {
			if indices[w] == 0 {
				strongConnect(w)
				if lowlink[w] < lowlink[v] {
					lowlink[v] = lowlink[w]
				}
			} else if onStack[w] {
				if indices[w] < lowlink[v] {
					lowlink[v] = indices[w]
				}
			}
		}

		if lowlink[v] == indices[v] {
			var comp []string
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				comp = append(comp, w)
				if w == v {
					break
				}
			}
			if len(comp) > 1 {
				sort.Strings(comp)
				cycles = append(cycles, comp)
			}
		}
	}

	for _, n := range nodes {
		if indices[n] == 0 {
			strongConnect(n)
		}
	}

	sort.Slice(cycles, func(i, j int) bool {
		return strings.Join(cycles[i], "\x00") < strings.Join(cycles[j], "\x00")
	})
	return cycles
}
