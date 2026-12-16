// Birthdays on Today: counted in the owner's own days, whatever the hour
// and whatever their distance from UTC.
package service

import (
	"testing"
	"time"
)

func TestUpcomingBirthdaysUseLocalDays(t *testing.T) {
	edmonton, err := time.LoadLocation("America/Edmonton")
	if err != nil {
		t.Skip("no tz database:", err)
	}
	svc := newTestService(t)
	writeVault(t, svc, map[string]string{
		"people/today.md":    "---\nbirthday: 1980-09-01\n---\n# Born Today\n",
		"people/tomorrow.md": "---\nbirthday: 09-02\n---\n# Born Tomorrow\n",
		"people/past.md":     "---\nbirthday: 08-31\n---\n# Born Yesterday\n",
	})
	// 8pm in Edmonton is already the next day in UTC: Truncate(24h) used
	// to say so too, and today's birthday was pushed to next year.
	svc.Now = func() time.Time { return time.Date(2026, 9, 1, 20, 0, 0, 0, edmonton) }

	got, err := svc.upcomingBirthdays(7)
	if err != nil {
		t.Fatal(err)
	}
	byTitle := map[string]Birthday{}
	for _, b := range got {
		byTitle[b.Title] = b
	}
	if b, ok := byTitle["Born Today"]; !ok || b.DaysUntil != 0 || b.Date != "2026-09-01" || b.Age == nil || *b.Age != 46 {
		t.Errorf("today's birthday = %+v (present %v)", b, ok)
	}
	if b, ok := byTitle["Born Tomorrow"]; !ok || b.DaysUntil != 1 {
		t.Errorf("tomorrow's birthday = %+v (present %v)", b, ok)
	}
	if _, ok := byTitle["Born Yesterday"]; ok {
		t.Error("yesterday's birthday is a year away, not within the week")
	}
}
