package backup

import (
	"testing"
	"time"

	"pibod/internal/config"
)

func at(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}

func TestPrevScheduled(t *testing.T) {
	created := at("2026-12-01 12:00")
	tests := []struct {
		s    config.Schedule
		now  string
		want string
	}{
		{config.Schedule{Kind: "daily", Time: "03:00"}, "2026-12-14 15:00", "2026-12-14 03:00"},
		{config.Schedule{Kind: "daily", Time: "03:00"}, "2026-12-14 02:59", "2026-12-13 03:00"},
		{config.Schedule{Kind: "daily", Time: "03:00"}, "2026-12-14 03:00", "2026-12-14 03:00"},
		{config.Schedule{Kind: "weekly", Time: "04:00", Weekday: 0}, "2026-12-14 15:00", "2026-12-13 04:00"}, // Mon -> Sun
		{config.Schedule{Kind: "weekly", Time: "04:00", Weekday: 1}, "2026-12-14 03:00", "2026-12-07 04:00"}, // Mon before time -> last Mon
		{config.Schedule{Kind: "hourly", EveryHours: 6}, "2026-12-01 17:59", ""},                             // no run at creation time
		{config.Schedule{Kind: "hourly", EveryHours: 6}, "2026-12-01 18:00", "2026-12-01 18:00"},
		{config.Schedule{Kind: "hourly", EveryHours: 6}, "2026-12-01 13:00", ""},
		{config.Schedule{Kind: "manual"}, "2026-12-14 15:00", ""},
	}
	for _, tt := range tests {
		got := PrevScheduled(tt.s, at(tt.now), created)
		want := time.Time{}
		if tt.want != "" {
			want = at(tt.want)
		}
		if !got.Equal(want) {
			t.Errorf("%+v at %s: got %v, want %v", tt.s, tt.now, got, want)
		}
	}
}

func TestDueAndOverdue(t *testing.T) {
	j := config.BackupJob{ID: "media", Schedule: config.Schedule{Kind: "daily", Time: "03:00"}, Created: at("2026-12-13 12:00")}
	now := at("2026-12-14 03:00")
	if !due(j.Schedule, now, j.Created, nil, j.ID, "backup") {
		t.Error("first scheduled run after creation should be due")
	}
	if due(j.Schedule, at("2026-12-13 13:00"), j.Created, nil, j.ID, "backup") {
		t.Error("the slot before creation must not trigger a run")
	}
	h := []Run{{JobID: "media", Kind: "backup", Start: at("2026-12-14 03:00"), OK: false}}
	if due(j.Schedule, at("2026-12-14 10:00"), j.Created, h, j.ID, "backup") {
		t.Error("a failed run must not be retried every tick")
	}
	if !Overdue(j, h, at("2026-12-14 10:00")) {
		t.Error("failed nightly run should be overdue after the grace period")
	}
	if Overdue(j, h, at("2026-12-14 04:00")) {
		t.Error("within grace period it is not overdue yet")
	}
	h = append(h, Run{JobID: "media", Kind: "backup", Start: at("2026-12-14 09:00"), OK: true})
	if Overdue(j, h, at("2026-12-14 10:00")) {
		t.Error("successful run clears overdue")
	}
	if Overdue(config.BackupJob{ID: "m", Schedule: config.Schedule{Kind: "manual"}}, nil, now) {
		t.Error("manual jobs are never overdue")
	}
}
