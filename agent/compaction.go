package agent

// cold-digest §4/§5/§7: the Compactor ties the pure algorithms (coldgraph.go)
// to the store (db/digest.go) and the LLM. It runs in two modes:
//
//	maintain — cheap, synchronous, once per planner round: bump round_no,
//	           recompute hot/cold, stamp/clear cold_since_round (§2.3). This is
//	           the bookkeeping the planner does anyway; it never calls the LLM.
//	minor/major — background, off the planner hot path (§7): group cold nodes
//	           and compress each ≥2 block into a digest via the LLM. minor folds
//	           only the not-yet-covered cold set (tiered append); major re-derives
//	           the whole grouping from source and merges fragments (§5.1/§5.2),
//	           reusing bodies whose signature is unchanged (§5.3).
//
// Concurrency: one compaction per task at a time (mutex), ≥cooldown between runs,
// and a commit-time liveness recheck drops any member that revived while the body
// was being generated so a digest never covers a hot node.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
)

// Compactor performs background cold-node compaction for many explorations.
type Compactor struct {
	prov            llm.Provider
	model           string
	params          coldParams
	n, m            int           // minor / major count thresholds (§7 N=20, M=8 upstream; tuned below)
	observerTokens  int           // minor token trigger: uncovered cold payload estimate (Mastra OM default 30k)
	reflectorTokens int           // major token trigger: active digest body estimate (Mastra OM default 40k)
	cooldown        time.Duration // min gap between compactions per task (§7 60s upstream; tuned below)
	maxDur          time.Duration // hard cap on one background compaction

	mu      sync.Mutex
	running map[int64]bool
	lastRun map[int64]time.Time
}

// NewCompactor builds a compactor. prov/model are used for the §4 body LLM call
// (same model the agent runs on, per §4). A nil Compactor is a safe no-op.
func NewCompactor(prov llm.Provider, model string) *Compactor {
	params := defaultColdParams()
	params.R = envIntOr("ARTEX_COLD_ROUNDS", 3) // upstream §7 R=6; 3 folds earlier on long tasks
	return &Compactor{
		prov:            prov,
		model:           model,
		params:          params,
		n:               8, // upstream 20: first digest lands while the graph is still small
		m:               4, // upstream 8: reflector merges fragments sooner
		observerTokens:  envIntOr("ARTEX_OBSERVER_TOKENS", 30_000),
		reflectorTokens: envIntOr("ARTEX_REFLECTOR_TOKENS", 40_000),
		cooldown:        30 * time.Second,
		maxDur:          5 * time.Minute,
		running:         map[int64]bool{},
		lastRun:         map[int64]time.Time{},
	}
}

// envIntOr reads a positive integer env override, falling back to def.
func envIntOr(key string, def int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}

// OnPlannerRound is the single entry the planner calls each wake-up. It bumps the
// round, maintains the cold stamps synchronously, then (if a threshold is hit and
// no compaction is running / cooling down) launches a background compaction that
// outlives this planner round.
func (c *Compactor) OnPlannerRound(ctx context.Context, ts *db.ExplorationStore) {
	if c == nil || c.prov == nil || ts == nil {
		return
	}
	round, uncompressed, coldTokens, activeDigests, digestTokens, err := c.maintain(ts)
	if err != nil {
		slog.Warn("[compaction] maintain failed", "exp", ts.ID(), "err", err)
		return
	}
	// Observer trigger: uncovered cold count OR estimated cold payload tokens
	// (Mastra OM defaults: observe at 30k unobserved tokens).
	needMinor := uncompressed >= c.n || (c.observerTokens > 0 && coldTokens >= c.observerTokens)
	// Reflector trigger: digest count OR estimated digest body tokens (40k).
	needMajor := activeDigests >= c.m || (c.reflectorTokens > 0 && digestTokens >= c.reflectorTokens)
	if !needMinor && !needMajor {
		return
	}
	slog.Info("[compaction] trigger", "exp", ts.ID(), "major", needMajor, "uncompressed", uncompressed, "cold_tokens", coldTokens, "digests", activeDigests, "digest_tokens", digestTokens)
	if !c.tryStart(ts.ID()) {
		return // already running, or within cooldown — the derived state is eventually consistent; compress next round
	}
	go func() {
		defer c.finish(ts.ID())
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.maxDur)
		defer cancel()
		// Compression is a bare provider call (compress calls prov.Complete directly) and
		// does not go through agentcore's session loop, so the ctx carries no session id;
		// gateways that do prompt caching / sticky routing by session-id header
		// (opencode zen returns 400 when x-opencode-session is missing) would not get it.
		// Here we attach an id that is stable per exploration: all compression requests
		// of one exploration share it, so the header is present, and llmrec can attribute
		// this call's tokens back to that exploration (previously unrecordable).
		bg = transcript.WithSessionID(bg, fmt.Sprintf("exp%d-compactor", ts.ID()))
		if needMajor {
			c.major(bg, ts)
		} else {
			c.minor(bg, ts)
		}
	}()
	_ = round
}

// maintain bumps round_no, recomputes hot/cold over the whole graph, and applies
// the cold_since_round stamp/clear ops (§2.3). Returns the new round plus the
// trigger inputs: how many eligible-cold nodes are not yet covered and their
// estimated payload tokens (minor), and how many active digests exist with
// their estimated body tokens (major). Token estimates are payload bytes/4 —
// trigger-grade, not exact counts.
func (c *Compactor) maintain(ts *db.ExplorationStore) (round int64, uncompressed, coldTokens, activeDigests, digestTokens int, err error) {
	round, err = ts.BumpRound()
	if err != nil {
		return
	}
	g, nodeByID, err := loadColdGraph(ts)
	if err != nil {
		return
	}
	stamps, err := ts.ColdStamps()
	if err != nil {
		return
	}
	hot := g.hotSet()
	structCold := g.structuralCold(hot)
	ops := computeStampOps(structCold, stamps, round)
	if err = ts.ApplyStampOps(toDBStampOps(ops)); err != nil {
		return
	}
	applyStampsInPlace(stamps, ops)
	elig := g.eligibleCold(structCold, stamps, round, c.params)
	covered, err := ts.CoveredMembers()
	if err != nil {
		return
	}
	for id := range elig {
		if _, ok := covered[id]; !ok {
			uncompressed++
			if n := nodeByID[id]; n != nil {
				coldTokens += len(n.Payload) / 4
			}
		}
	}
	ad, err := ts.ActiveDigests()
	if err != nil {
		return
	}
	activeDigests = len(ad)
	for _, d := range ad {
		digestTokens += len(digestBody(d)) / 4
	}
	return
}

// minor folds the not-yet-covered eligible-cold set into new digest segments
// (tiered append, §5). Existing digests are untouched.
func (c *Compactor) minor(ctx context.Context, ts *db.ExplorationStore) {
	round, err := ts.RoundNo()
	if err != nil {
		return
	}
	g, nodeByID, err := loadColdGraph(ts)
	if err != nil {
		return
	}
	stamps, err := ts.ColdStamps()
	if err != nil {
		return
	}
	cvers, err := ts.ContentVersions()
	if err != nil {
		return
	}
	covered, err := ts.CoveredMembers()
	if err != nil {
		return
	}
	hot := g.hotSet()
	elig := g.eligibleCold(g.structuralCold(hot), stamps, round, c.params)
	uncompressed := map[int64]bool{}
	for id := range elig {
		if _, ok := covered[id]; !ok {
			uncompressed[id] = true
		}
	}
	blocks := g.group(uncompressed, c.params)
	if len(blocks) == 0 {
		return // this batch has no ≥2 connected/shared-parent block — nothing to fold (§7)
	}
	prepared, err := c.prepareBlocks(ctx, ts, g, blocks, nodeByID, cvers, nil)
	if err != nil {
		slog.Warn("[compaction] compress failed; aborting minor inserts", "exp", ts.ID(), "err", err)
		return
	}
	c.commitPrepared(ts, prepared)
	// A minor may have pushed the segment count over M → merge in the same run.
	if ad, e := ts.ActiveDigests(); e == nil && len(ad) >= c.m {
		c.major(ctx, ts)
	}
}

// major re-derives the whole grouping from source over ALL eligible-cold nodes
// (§5.1 re-compress from source), then reconciles against the active digests by signature:
// unchanged blocks keep their digest (no LLM), stale digests are superseded, and
// new/changed blocks are compressed afresh. This is where tiered fragments of one
// direction merge and where "later became connected" blocks unify (§5.2).
//
// Atomicity: ALL replacement bodies are computed before any write. If any block
// fails mid-run (e.g. provider 429), the swap aborts — old digests stay active and
// no partial inserts become the sole active set.
func (c *Compactor) major(ctx context.Context, ts *db.ExplorationStore) {
	round, err := ts.RoundNo()
	if err != nil {
		return
	}
	g, nodeByID, err := loadColdGraph(ts)
	if err != nil {
		return
	}
	stamps, err := ts.ColdStamps()
	if err != nil {
		return
	}
	cvers, err := ts.ContentVersions()
	if err != nil {
		return
	}
	active, err := ts.ActiveDigests()
	if err != nil {
		return
	}
	hot := g.hotSet()
	elig := g.eligibleCold(g.structuralCold(hot), stamps, round, c.params)
	blocks := g.group(elig, c.params)

	bySig := map[string]*db.Node{}
	for _, d := range active {
		sig, _ := digestSigGen(d)
		bySig[sig] = d
	}
	desired := map[string]bool{}
	var toCreate []block
	for _, b := range blocks {
		sig := blockSignature(b, cvers)
		desired[sig] = true
		if _, ok := bySig[sig]; ok {
			continue // unchanged → reuse the existing digest, skip LLM (§5.3)
		}
		toCreate = append(toCreate, b)
	}
	var stale []int64
	for _, d := range active {
		sig, _ := digestSigGen(d)
		if !desired[sig] {
			stale = append(stale, d.ID)
		}
	}
	prepared, err := c.prepareBlocks(ctx, ts, g, toCreate, nodeByID, cvers, active)
	if err != nil {
		slog.Warn("[compaction] compress failed; aborting major swap", "exp", ts.ID(), "err", err)
		return // old digests stay active; no partial inserts
	}
	// Insert replacements first, then supersede stale — never leave a gap where
	// old coverage is dropped before new digests exist.
	if !c.commitPrepared(ts, prepared) {
		return // partial inserts may exist, but old digests remain active
	}
	if err := ts.SupersedeDigests(stale); err != nil {
		slog.Warn("[compaction] supersede failed", "exp", ts.ID(), "err", err)
	}
}

// maxBlockMembers caps the LLM input size per compress call. Large connected
// components (e.g. 85 nodes on a mature task graph) overflow GLM's visible
// response window and return empty string. Split into sub-chunks so at least
// partial coverage lands each major round.
const maxBlockMembers = 20

// preparedDigest is one compress+liveness result ready to insert.
type preparedDigest struct {
	payload map[string]any
	members []int64
}

// chunkBlock splits an oversized block into ≤maxBlockMembers pieces.
func chunkBlock(b block) []block {
	if len(b.Members) <= maxBlockMembers {
		return []block{b}
	}
	out := make([]block, 0, (len(b.Members)+maxBlockMembers-1)/maxBlockMembers)
	for i := 0; i < len(b.Members); i += maxBlockMembers {
		end := i + maxBlockMembers
		if end > len(b.Members) {
			end = len(b.Members)
		}
		out = append(out, block{Members: b.Members[i:end], Anchors: b.Anchors})
	}
	return out
}

// prepareBlocks compresses every block (and chunk) first. Any compress error
// aborts with no digests inserted. Dissolved blocks (<K after liveness recheck)
// are skipped silently.
func (c *Compactor) prepareBlocks(ctx context.Context, ts *db.ExplorationStore, g *coldGraph, blocks []block, nodeByID map[int64]*db.Node, cvers map[int64]int, active []*db.Node) ([]preparedDigest, error) {
	var prepared []preparedDigest
	for _, b := range blocks {
		gen := c.generationFor(b, active)
		for _, chunk := range chunkBlock(b) {
			p, ok, err := c.prepareBlock(ctx, ts, g, chunk, nodeByID, cvers, gen)
			if err != nil {
				return nil, err
			}
			if ok {
				prepared = append(prepared, p)
			}
		}
	}
	return prepared, nil
}

// prepareBlock compresses one chunk and builds its digest payload — with a
// commit-time liveness recheck (§ concurrency): between grouping and write the
// graph may have changed, so any member that has since gone hot (revived) is
// dropped from the covers set. If the block dissolves below K it is skipped
// (ok=false). Does not write to the store.
func (c *Compactor) prepareBlock(ctx context.Context, ts *db.ExplorationStore, g *coldGraph, b block, nodeByID map[int64]*db.Node, cvers map[int64]int, generation int) (preparedDigest, bool, error) {
	body, err := c.compress(ctx, g, b, nodeByID)
	if err != nil {
		return preparedDigest{}, false, err
	}
	// Re-read fresh state and drop any member that revived while we compressed.
	fresh, _, err := loadColdGraph(ts)
	if err != nil {
		return preparedDigest{}, false, err
	}
	freshHot := fresh.hotSet()
	members := make([]int64, 0, len(b.Members))
	for _, mID := range b.Members {
		if !freshHot[mID] {
			members = append(members, mID)
		}
	}
	if len(members) < c.params.K {
		return preparedDigest{}, false, nil // block revived out from under us — leave those nodes hot, don't fold
	}
	final := block{Members: members, Anchors: b.Anchors}
	payload := digestPayload(body, final, nodeByID, generation, blockSignature(final, cvers))
	return preparedDigest{payload: payload, members: members}, true, nil
}

// commitPrepared inserts every prepared digest. Returns false if any insert
// failed (caller must not supersede old digests in that case).
func (c *Compactor) commitPrepared(ts *db.ExplorationStore, prepared []preparedDigest) bool {
	for _, p := range prepared {
		if _, err := ts.AddDigest(p.payload, p.members); err != nil {
			slog.Warn("[compaction] add digest failed", "exp", ts.ID(), "err", err)
			return false
		}
	}
	return true
}

// generationFor computes a digest's re-digestion generation (§1): 1 for a fresh fold; for a major
// merge, max(generation) over the active digests that overlap this block's
// members, +1.
func (c *Compactor) generationFor(b block, active []*db.Node) int {
	if len(active) == 0 {
		return 1
	}
	memberSet := make(map[int64]bool, len(b.Members))
	for _, m := range b.Members {
		memberSet[m] = true
	}
	best := 0
	for _, d := range active {
		_, gen := digestSigGen(d)
		for _, m := range digestMemberIDs(d) {
			if memberSet[m] {
				if gen > best {
					best = gen
				}
				break
			}
		}
	}
	return best + 1
}

// tryStart acquires the per-task compaction lock, honoring the cooldown.
func (c *Compactor) tryStart(expID int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running[expID] {
		return false
	}
	if t, ok := c.lastRun[expID]; ok && time.Since(t) < c.cooldown {
		return false
	}
	c.running[expID] = true
	return true
}

func (c *Compactor) finish(expID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running[expID] = false
	c.lastRun[expID] = time.Now()
}

// --- helpers: db ↔ coldgraph ---

// loadColdGraph reads the exploration's nodes + edges and builds the cold-graph
// view plus an id→node index (for summaries/payload during compression).
func loadColdGraph(ts *db.ExplorationStore) (*coldGraph, map[int64]*db.Node, error) {
	// Compaction must see the WHOLE graph, not the default row caps — pass a very
	// high limit so the LIMIT clause is effectively unbounded for real task sizes.
	const allRows = 1 << 30
	nodes, err := ts.Nodes(allRows)
	if err != nil {
		return nil, nil, err
	}
	edges, err := ts.Edges(allRows)
	if err != nil {
		return nil, nil, err
	}
	cgNodes := make([]cgNode, 0, len(nodes))
	byID := make(map[int64]*db.Node, len(nodes))
	for _, n := range nodes {
		cgNodes = append(cgNodes, cgNode{ID: n.ID, Kind: n.Kind, State: n.State})
		byID[n.ID] = n
	}
	cgEdges := make([]cgEdge, 0, len(edges))
	for _, e := range edges {
		cgEdges = append(cgEdges, cgEdge{From: e.From, Rel: e.Rel, To: e.To})
	}
	return newColdGraph(cgNodes, cgEdges), byID, nil
}

func toDBStampOps(ops []stampOp) []db.StampOp {
	out := make([]db.StampOp, len(ops))
	for i, o := range ops {
		out[i] = db.StampOp{ID: o.ID, Set: o.Set, Round: o.Round}
	}
	return out
}

// applyStampsInPlace folds the just-applied ops into the in-memory stamp map so
// eligibility can be computed immediately without a re-read.
func applyStampsInPlace(stamps map[int64]*int64, ops []stampOp) {
	for _, o := range ops {
		if o.Set {
			r := o.Round
			stamps[o.ID] = &r
		} else {
			stamps[o.ID] = nil
		}
	}
}

// --- helpers: digest payload ---

// digestPayload builds the digest node payload (cold-digest §1): the body, the
// member ids split by kind (restore cache; source of truth is the covers edges),
// the anchor ids, the generation, and the change-detection signature.
func digestPayload(body string, b block, nodeByID map[int64]*db.Node, generation int, signature string) map[string]any {
	var facts, intents []int64
	for _, m := range b.Members {
		if n := nodeByID[m]; n != nil && n.Kind == db.KindIntent {
			intents = append(intents, m)
		} else {
			facts = append(facts, m)
		}
	}
	return map[string]any{
		"body":       body,
		"member_ids": map[string]any{"facts": facts, "intents": intents},
		"anchor_ids": b.Anchors,
		"generation": generation,
		"signature":  signature,
	}
}

func digestSigGen(n *db.Node) (string, int) {
	var p struct {
		Signature  string `json:"signature"`
		Generation int    `json:"generation"`
	}
	_ = json.Unmarshal(n.Payload, &p)
	return p.Signature, p.Generation
}

// digestBody extracts a digest node's body text ("" when absent/malformed).
func digestBody(n *db.Node) string {
	if n == nil {
		return ""
	}
	var p struct {
		Body string `json:"body"`
	}
	_ = json.Unmarshal(n.Payload, &p)
	return p.Body
}

func digestMemberIDs(n *db.Node) []int64 {
	var p struct {
		MemberIDs struct {
			Facts   []int64 `json:"facts"`
			Intents []int64 `json:"intents"`
		} `json:"member_ids"`
	}
	_ = json.Unmarshal(n.Payload, &p)
	return append(append([]int64{}, p.MemberIDs.Facts...), p.MemberIDs.Intents...)
}

// --- helpers: compression input + LLM (§4) ---

func nodeSummary(n *db.Node) string {
	if n == nil {
		return ""
	}
	var p map[string]any
	if json.Unmarshal(n.Payload, &p) == nil {
		if s, ok := p["summary"].(string); ok {
			return s
		}
		if t, ok := p["text"].(string); ok {
			return t
		}
	}
	return ""
}

func nodeConfidence(n *db.Node) string {
	if n == nil {
		return ""
	}
	var p map[string]any
	if json.Unmarshal(n.Payload, &p) == nil {
		if c, ok := p["confidence"].(string); ok {
			return c
		}
	}
	return ""
}

// nodeSource returns a fact's declared source ("" when it has none).
func nodeSource(n *db.Node) string {
	if n == nil {
		return ""
	}
	var p map[string]any
	if json.Unmarshal(n.Payload, &p) == nil {
		if s, ok := p["source"].(string); ok {
			return s
		}
	}
	return ""
}

// buildCompressionInput renders the connected sub-graph for the §4 prompt:
// member nodes (summary + id + kind + state + confidence + source + origin), the internal blood
// edges among members, and — for a §3.1 shared-parent group — the anchor parents
// as context ("common parent #p"), which are NOT members.
func buildCompressionInput(g *coldGraph, b block, nodeByID map[int64]*db.Node) string {
	memberSet := make(map[int64]bool, len(b.Members))
	for _, m := range b.Members {
		memberSet[m] = true
	}
	var sb strings.Builder
	sb.WriteString("[Member nodes (to be compressed)]:\n")
	for _, m := range b.Members {
		n := nodeByID[m]
		kind := "fact"
		if n != nil && n.Kind == db.KindIntent {
			kind = "intent"
		}
		state := ""
		if n != nil {
			state = n.State
		}
		line := fmt.Sprintf("- #%d [%s/%s] %s", m, kind, state, nodeSummary(n))
		// provenance (#124, F4): source is the fact's declared source, origin the
		// writer recorded by the server.
		var attrs []string
		if conf := nodeConfidence(n); conf != "" {
			attrs = append(attrs, "confidence="+conf)
		}
		if src := nodeSource(n); src != "" {
			attrs = append(attrs, "source="+src)
		}
		if n != nil && n.Origin != "" {
			attrs = append(attrs, "origin="+n.Origin)
		}
		if len(attrs) > 0 {
			line += " (" + strings.Join(attrs, ", ") + ")"
		}
		sb.WriteString(line)
		sb.WriteByte('\n')
	}
	// internal edges among members
	var edgeLines []string
	for _, m := range b.Members {
		for _, to := range g.children[m] {
			if memberSet[to] {
				edgeLines = append(edgeLines, fmt.Sprintf("- #%d yields/derives→ #%d", m, to))
			}
		}
	}
	if len(edgeLines) > 0 {
		sb.WriteString("\n[Lineage edges between members (parent→child)]:\n")
		sort.Strings(edgeLines)
		sb.WriteString(strings.Join(edgeLines, "\n"))
		sb.WriteByte('\n')
	}
	if len(b.Anchors) > 0 {
		sb.WriteString("\n[Common parents / context anchors (not members; only used to understand which intent these results were explored from)]:\n")
		for _, a := range b.Anchors {
			n := nodeByID[a]
			state := ""
			if n != nil {
				state = n.State
			}
			fmt.Fprintf(&sb, "- #%d [%s] %s\n", a, state, nodeSummary(n))
		}
	}
	return sb.String()
}

// isThinkingBetweenToolsError reports an Anthropic 400 telling the caller that
// the model rejects thinking.type="disabled" and requires "between_tools" instead
// (e.g. Claude Sonnet 5.5, #550).
func isThinkingBetweenToolsError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "between_tools") && strings.Contains(msg, "thinking")
}

// compress runs the §4 body LLM call on one block. Uses the same model the agent
// runs on without forcing thinking.type="disabled" (models such as Claude Sonnet
// 5.5 reject {"type":"disabled"} with HTTP 400; inheriting the profile's working
// thinking setting avoids sending an unsupported parameter, #550).
func (c *Compactor) compress(ctx context.Context, g *coldGraph, b block, nodeByID map[int64]*db.Node) (string, error) {
	req := llm.CompletionRequest{
		System:   []string{compressionSystem},
		Messages: []llm.Message{llm.UserText(buildCompressionInput(g, b, nodeByID))},
		// Reasoning models (GLM-class) can spend a 1500 cap entirely on thinking
		// and return empty visible text; 4096 leaves room for thinking + digest.
		MaxTokens: 4096,
	}
	for try := range 2 {
		msg, _, _, err := c.prov.Complete(ctx, req)
		if err != nil && isThinkingBetweenToolsError(err) {
			req.Thinking = "between_tools"
			msg, _, _, err = c.prov.Complete(ctx, req)
		}
		if err != nil {
			return "", err
		}
		if body := strings.TrimSpace(msg.Text()); body != "" {
			return body, nil
		}
		if try == 0 {
			// Reasoning models (GLM-class) can spend the whole output cap on
			// thinking and return empty visible text. Retry once with thinking
			// disabled and a larger cap instead of repeating the identical
			// request (some endpoints ignore the thinking flag, so the cap
			// must also leave room for thinking + digest).
			req.Thinking = "disabled"
			req.MaxTokens = 16384
		}
	}
	return "", fmt.Errorf("empty body from model")
}

// compressionSystem is the compactor's full system prompt: the §4 body prompt plus
// the code-owned untrusted-data tail shared with the planner (#124).
const compressionSystem = compressionSystemPrompt + untrustedDataRules + compactorDataRule

// compressionSystemPrompt is the §4 body prompt.
const compressionSystemPrompt = `You are compressing a group of [interconnected] exploration nodes into one consolidated conclusion (body), so the planner can quickly grasp "what this area has already established".

The input is a connected sub-graph:
- Nodes: each line is the summary (one sentence) of an intent or a fact, with id, kind (intent/fact), state, and confidence (if any).
- Relations: lineage edges between nodes (A derived from B / A yields B), explaining how they chain together.
- If nodes share no direct lineage edge but belong to the same upstream intent (given separately as "common parent #p"), consolidate them as "what this intent (#p) explored" — common parents are only context anchors, not members to compress.

Write the body accordingly:
1. Synthesize, don't enumerate: follow the relations to chain the causality (which fact spawned which intent, which intent produced which conclusion), telling "what this area of exploration concluded" — do not copy each summary verbatim.
2. Preserve distinctions: state differing conclusions separately; don't blend them into one vague sentence.
3. Preserve evidence strength: mark conclusions carrying confidence as observed / inferred; for inferred negative/doubtful conclusions, point out they are only inferences and can be rechecked — don't write them as settled facts.
4. Include ids: annotate each conclusion with its source node ids (e.g. "…(#12,#28)"), so the planner can restore the original nodes by id.
5. State positively, write only what the input contains: no speculation, no judgments absent from the input.
6. Length adapts to content: short when there are few conclusions, long enough when there are many distinct ones — but overall significantly shorter than the sum of all input summaries.

Output only the body text itself.`
