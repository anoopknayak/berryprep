package ui

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/anoopknayak/rpi-provision/internal/pipeline"
)

const mib = int64(1) << 20

func TestRateAndTimeLeft(t *testing.T) {
	var r rate
	now := time.Unix(0, 0)
	r.add(now, 0)
	if _, ok := r.perSecond(); ok {
		t.Error("a rate from a single sample")
	}
	for i := range 10 {
		now = now.Add(time.Second)
		r.add(now, int64(i+1)*20*mib)
	}
	if got, ok := r.perSecond(); !ok || got != float64(20*mib) {
		t.Errorf("rate = %v, %v", got, ok)
	}
	// Slowing down must show, not vanish in an average since the start.
	for i := range 20 {
		now = now.Add(time.Second)
		r.add(now, 200*mib+int64(i+1)*5*mib)
	}
	if got, _ := r.perSecond(); got != float64(5*mib) {
		t.Errorf("rate after slowing down = %v, want 5 MiB/s", got)
	}
}

func TestTimeLeftText(t *testing.T) {
	for in, want := range map[time.Duration]string{
		8 * time.Second:    "less than 10 s left",
		42 * time.Second:   "about 50 s left",
		90 * time.Second:   "about 2 min left",
		600 * time.Second:  "about 10 min left",
		4000 * time.Second: "about 1 h 7 min left",
	} {
		if got := timeLeft(in); got != want {
			t.Errorf("timeLeft(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestProgressScreen(t *testing.T) {
	d := &driver{t: t, m: NewProgress(func() {})}
	d.send(pipeline.Event{Title: "Erasing card", Step: 2, Steps: 6})
	d.sees("Step 2 of 6", "Erasing card")
	if view := d.m.View().Content; strings.Contains(view, "%") {
		t.Errorf("percentage shown for a step without one:\n%s", view)
	}
	d.send(pipeline.Event{Title: "Writing image", Step: 3, Steps: 6, Done: 1845 * mib, Total: 2976 * mib})
	d.sees("Step 3 of 6", "Writing image", "1845 of 2976 MiB", "62%")
	d.send(Finished{})
	if !d.quit {
		t.Error("still running after the work finished")
	}
}

func TestCtrlCStopsOnceAndWaitsForCleanup(t *testing.T) {
	cancelled := 0
	d := &driver{t: t, m: NewProgress(func() { cancelled++ })}
	d.send(pipeline.Event{Title: "Writing image", Step: 3, Steps: 6, Done: 1, Total: 2})
	d.keys("<ctrl+c>", "<ctrl+c>")
	if cancelled != 1 || d.quit {
		t.Errorf("cancelled %d times, quit = %v", cancelled, d.quit)
	}
	d.sees("Stopping")
	d.send(Finished{Err: errors.New("stopped")})
	if !d.quit {
		t.Error("did not close after the cleanup")
	}
}

func TestPlainOutput(t *testing.T) {
	var out bytes.Buffer
	report := Plain(&out)
	report(pipeline.Event{Title: "Checking image", Step: 1, Steps: 6})
	for i := range int64(1001) {
		report(pipeline.Event{Title: "Writing image", Step: 2, Steps: 6, Done: i * mib, Total: 1000 * mib})
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if lines[0] != "[1/6] Checking image" || lines[1] != "[2/6] Writing image" {
		t.Errorf("headings:\n%s", out.String())
	}
	if len(lines) != 12 || !strings.Contains(lines[11], "100%") {
		t.Errorf("want a line for every 10%%, got:\n%s", out.String())
	}
}
