// Tools must do what their descriptions say: an agent has nothing else to
// go on, and a description that over-promises is a bug in the tool.
package mcp

import "testing"

// TestListDailyIncludesToday: "recent daily notes" as of today includes
// today's — it used to page strictly before it, as the journal does, and
// returned nothing on the morning there was only today's.
func TestListDailyIncludesToday(t *testing.T) {
	s, svc := connectWithService(t) // today is 2026-09-01
	if _, err := svc.EnsureDaily("2026-09-01"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.EnsureDaily("2026-08-31"); err != nil {
		t.Fatal(err)
	}
	out := call(t, s, "list_daily", map[string]any{"limit": 5})
	daily, _ := out["daily"].([]any)
	if len(daily) != 2 || daily[0].(map[string]any)["path"] != "daily/2026-09-01.md" {
		t.Errorf("list_daily = %v, want today's note first", daily)
	}
}

func TestSearchLimit(t *testing.T) {
	for requested, want := range map[int]int{0: 20, -3: 20, 7: 7, 100: 100, 500: 100} {
		if got := searchLimit(requested); got != want {
			t.Errorf("searchLimit(%d) = %d, want %d", requested, got, want)
		}
	}
}
