package backup

import (
	"context"
	"time"

	"pibod/internal/config"
)

// PrevScheduled returns the most recent scheduled time at or before now (zero for manual jobs).
func PrevScheduled(s config.Schedule, now, created time.Time) time.Time {
	at := func(day time.Time) time.Time {
		t, _ := time.ParseInLocation("15:04", s.Time, now.Location())
		return time.Date(day.Year(), day.Month(), day.Day(), t.Hour(), t.Minute(), 0, 0, now.Location())
	}
	switch s.Kind {
	case "daily":
		p := at(now)
		if p.After(now) {
			p = at(now.AddDate(0, 0, -1))
		}
		return p
	case "weekly":
		p := at(now)
		for p.After(now) || int(p.Weekday()) != s.Weekday {
			p = at(p.AddDate(0, 0, -1))
		}
		return p
	case "hourly":
		if s.EveryHours < 1 || now.Before(created) {
			return time.Time{}
		}
		every := time.Duration(s.EveryHours) * time.Hour
		n := now.Sub(created) / every
		if n < 1 {
			return time.Time{}
		}
		return created.Add(n * every)
	}
	return time.Time{}
}

// lastRun returns the newest run of a job/kind, optionally only successful ones.
func lastRun(h []Run, jobID, kind string, okOnly bool) (Run, bool) {
	for i := len(h) - 1; i >= 0; i-- {
		if h[i].JobID == jobID && h[i].Kind == kind && (!okOnly || h[i].OK) {
			return h[i], true
		}
	}
	return Run{}, false
}

// due reports whether a scheduled run since `created` hasn't happened yet.
func due(s config.Schedule, now, created time.Time, h []Run, jobID, kind string) bool {
	p := PrevScheduled(s, now, created)
	if p.IsZero() || p.Before(created) {
		return false
	}
	last, ok := lastRun(h, jobID, kind, false)
	return !ok || last.Start.Before(p)
}

// Overdue is true when the last scheduled run (with a few hours' grace) didn't succeed.
func Overdue(j config.BackupJob, h []Run, now time.Time) bool {
	p := PrevScheduled(j.Schedule, now.Add(-3*time.Hour), j.Created)
	if p.IsZero() || p.Before(j.Created) {
		return false
	}
	last, ok := lastRun(h, j.ID, "backup", true)
	return !ok || last.Start.Before(p)
}

var (
	nightly     = config.Schedule{Kind: "daily", Time: "03:00"}
	weeklyCheck = config.Schedule{Kind: "weekly", Time: "04:00", Weekday: 0}
)

// Schedule checks every 30 s for due jobs, the nightly system backup and the weekly repo check.
func (r *Runner) Schedule(ctx context.Context, jobs func() []config.BackupJob, systemBackup func(ctx context.Context, reason string) (string, error)) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		now := time.Now()
		h := r.History()
		if due(nightly, now, time.Time{}, h, "system", "system") {
			r.Enqueue("system", "system", func(ctx context.Context, run *Run) error {
				name, err := systemBackup(ctx, "nightly")
				r.log("System backup " + name)
				return err
			})
		}
		for _, j := range jobs() {
			if due(j.Schedule, now, j.Created, h, j.ID, "backup") {
				r.Enqueue(j.ID, "backup", func(ctx context.Context, run *Run) error { return r.Backup(ctx, j, run) })
			}
			if due(weeklyCheck, now, j.Created, h, j.ID, "check") {
				if _, ok := lastRun(h, j.ID, "backup", true); ok { // nothing to check before the first backup
					r.Enqueue(j.ID, "check", func(ctx context.Context, run *Run) error { return r.Check(ctx, j) })
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
