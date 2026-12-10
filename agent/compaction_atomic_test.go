package agent

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/llm"
)

// failNthProvider succeeds until the Nth Complete call, then returns err.
type failNthProvider struct {
	n, calls int
	err      error
}

func (p *failNthProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (p *failNthProvider) Complete(_ context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.calls++
	if p.calls >= p.n {
		return llm.Message{}, "", llm.Usage{}, p.err
	}
	return llm.Message{
		Role:    llm.RoleAssistant,
		Content: []llm.ContentBlock{llm.TextBlock(fmt.Sprintf("digest body #%d", p.calls))},
	}, "end_turn", llm.Usage{}, nil
}

// Regression: major must not supersede old digests when a later block's LLM
// call fails (e.g. provider 429). Compute-all-then-swap keeps the prior active
// set intact — no collapsed 16→1 coverage gap.
func TestCompactorMajorAbortsSwapOnBlockFailure(t *testing.T) {
	d := testDB(t)
	t.Cleanup(func() { _ = d.Close() })
	task, err := d.CreateTaskWithOptions("compaction atomicity", "prove major swap is all-or-nothing", db.TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	ts := d.Exploration(task.ExplorationID)

	addColdPair := func(summary string) (intentID, factID int64) {
		t.Helper()
		i, err := ts.AddIntent(map[string]any{"summary": summary + " intent"}, 1, nil, "planner")
		if err != nil {
			t.Fatal(err)
		}
		if err := ts.SetNodeState(i, "done"); err != nil {
			t.Fatal(err)
		}
		f, err := ts.AddNode(db.KindFact, map[string]any{"summary": summary + " fact", "confidence": "observed"}, 0, "confirmed", "worker", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := ts.Link(i, db.RelYields, f); err != nil {
			t.Fatal(err)
		}
		return i, f
	}
	i1, f1 := addColdPair("block-a")
	i2, f2 := addColdPair("block-b")

	// Make both pairs eligible-cold: stamp early, advance round past R.
	ops := []db.StampOp{
		{ID: i1, Set: true, Round: 1},
		{ID: f1, Set: true, Round: 1},
		{ID: i2, Set: true, Round: 1},
		{ID: f2, Set: true, Round: 1},
	}
	if err := ts.ApplyStampOps(ops); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE explorations SET round_no = 100 WHERE id = $1`, task.ExplorationID); err != nil {
		t.Fatal(err)
	}

	oldA, err := ts.AddDigest(map[string]any{
		"body": "stale digest A", "signature": "stale-a", "generation": 1,
		"member_ids": map[string]any{"intents": []int64{i1}, "facts": []int64{f1}},
	}, []int64{i1, f1})
	if err != nil {
		t.Fatal(err)
	}
	oldB, err := ts.AddDigest(map[string]any{
		"body": "stale digest B", "signature": "stale-b", "generation": 1,
		"member_ids": map[string]any{"intents": []int64{i2}, "facts": []int64{f2}},
	}, []int64{i2, f2})
	if err != nil {
		t.Fatal(err)
	}
	before, err := ts.ActiveDigests()
	if err != nil || len(before) != 2 {
		t.Fatalf("setup active digests = %d (%v), want 2", len(before), err)
	}

	prov := &failNthProvider{n: 2, err: errors.New("429 rate limit: plan credits")}
	c := NewCompactor(prov, "test-model")
	c.params.R = 1 // stamps at round 1, round_no=100 → eligible
	c.major(context.Background(), ts)

	after, err := ts.ActiveDigests()
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 2 {
		t.Fatalf("active digests after failed major = %d, want both old digests still active", len(after))
	}
	got := map[int64]bool{}
	for _, dgst := range after {
		got[dgst.ID] = true
	}
	if !got[oldA] || !got[oldB] {
		t.Fatalf("active digests %v missing originals %d/%d — swap must abort on block-2 failure", got, oldA, oldB)
	}
	if prov.calls < 2 {
		t.Fatalf("provider calls = %d, want ≥2 (block 1 ok, block 2 fail)", prov.calls)
	}
}
