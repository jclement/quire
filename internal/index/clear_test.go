package index

import "testing"

// TestClearEmptiesEveryDerivedTable is the reindex guarantee: after Clear
// and a fresh scan the index holds exactly what one scan produces. Before
// Clear existed, `quire reindex` cleared a hand-written list that missed
// decisions and decision_links, so each reindex doubled the decision log.
func TestClearEmptiesEveryDerivedTable(t *testing.T) {
	ix := newDecisionIndex(t)
	before, err := ix.Decisions(DecisionFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(before) == 0 {
		t.Fatal("fixture has no decisions; the test would prove nothing")
	}

	if err := ix.Clear(); err != nil {
		t.Fatal(err)
	}
	tables := derivedTables()
	for _, want := range []string{"documents", "docnames", "links", "tags", "tasks", "task_links", "fts", "decisions", "decision_links"} {
		if !containsString(tables, want) {
			t.Errorf("derivedTables() = %v, missing %s", tables, want)
		}
	}
	for _, table := range tables {
		var n int
		if err := ix.DB.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s has %d rows after Clear", table, n)
		}
	}

	if err := ix.FullScan(); err != nil {
		t.Fatal(err)
	}
	after, err := ix.Decisions(DecisionFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Errorf("decisions after clear + rescan = %d, want %d", len(after), len(before))
	}
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
