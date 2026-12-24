package ui

import (
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"charm.land/bubbles/v2/progress"
	"charm.land/lipgloss/v2"

	tea "charm.land/bubbletea/v2"

	"github.com/anoopknayak/rpi-provision/internal/pipeline"
)

// Finished tells the progress screen that all work, including cleanup, ended.
type Finished struct{ Err error }

// Progress shows pipeline events, sent to it as messages.
type Progress struct {
	cancel   func()
	event    pipeline.Event
	rate     rate
	bar      progress.Model
	stopping bool
}

func NewProgress(cancel func()) Progress {
	return Progress{cancel: cancel, bar: progress.New(progress.WithWidth(50), progress.WithoutPercentage())}
}

func (p Progress) Init() tea.Cmd { return nil }

func (p Progress) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		p.bar.SetWidth(min(max(msg.Width-12, 10), 60))
	case pipeline.Event:
		if msg.Step != p.event.Step {
			p.rate = rate{}
		}
		p.event = msg
		if msg.Total > 0 {
			p.rate.add(time.Now(), msg.Done)
		}
	case Finished:
		return p, tea.Quit
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" && !p.stopping {
			p.stopping = true
			p.cancel()
		}
	}
	return p, nil
}

func (p Progress) View() tea.View {
	e := p.event
	lines := []string{headStyle.Render(fmt.Sprintf("Step %d of %d: %s", e.Step, e.Steps, e.Title)), ""}
	if e.Total > 0 {
		part := float64(e.Done) / float64(e.Total)
		status := amount(e)
		if speed, ok := p.rate.perSecond(); ok && speed > 0 {
			left := time.Duration(float64(e.Total-e.Done) / speed * float64(time.Second))
			status += fmt.Sprintf(" · %.1f MiB/s · %s", speed/(1<<20), timeLeft(left))
		}
		lines = append(lines, status, fmt.Sprintf("%s %3d%%", p.bar.ViewAs(part), percent(e)))
	} else {
		lines = append(lines, "Working…")
	}
	lines = append(lines, "")
	if p.stopping {
		lines = append(lines, errStyle.Render("Stopping safely, please leave the card in…"))
	} else {
		lines = append(lines, dimStyle.Render("ctrl+c stop"))
	}
	v := tea.NewView(lipgloss.NewStyle().Padding(1, 2).Render(strings.Join(lines, "\n")))
	v.AltScreen = true
	return v
}

func amount(e pipeline.Event) string {
	return fmt.Sprintf("%d of %d MiB", e.Done>>20, e.Total>>20)
}

func percent(e pipeline.Event) int {
	if e.Done >= e.Total {
		return 100
	}
	return min(99, int(math.Round(100*float64(e.Done)/float64(e.Total))))
}

// Plain reports progress as lines, for logs and pipes.
func Plain(out io.Writer) func(pipeline.Event) {
	step, shown := 0, 0
	return func(e pipeline.Event) {
		if e.Step != step {
			step, shown = e.Step, 0
			fmt.Fprintf(out, "[%d/%d] %s\n", e.Step, e.Steps, e.Title)
		}
		if e.Total == 0 {
			return
		}
		if tens := int(10 * e.Done / e.Total); tens > shown {
			shown = tens
			fmt.Fprintf(out, "      %3d%%  %s\n", 10*tens, amount(e))
		}
	}
}

// rate measures speed over the last few seconds, because cards slow down once
// their cache is full.
type rate struct{ samples []sample }

type sample struct {
	at   time.Time
	done int64
}

const rateWindow = 10 * time.Second

func (r *rate) add(at time.Time, done int64) {
	r.samples = append(r.samples, sample{at, done})
	for len(r.samples) > 2 && at.Sub(r.samples[0].at) > rateWindow {
		r.samples = r.samples[1:]
	}
}

func (r *rate) perSecond() (float64, bool) {
	if len(r.samples) < 2 {
		return 0, false
	}
	first, last := r.samples[0], r.samples[len(r.samples)-1]
	seconds := last.at.Sub(first.at).Seconds()
	if seconds < 1 {
		return 0, false
	}
	return float64(last.done-first.done) / seconds, true
}

// timeLeft rounds up, so that the estimate does not promise too much.
func timeLeft(d time.Duration) string {
	seconds := int(math.Ceil(d.Seconds()))
	switch {
	case seconds < 10:
		return "less than 10 s left"
	case seconds < 60:
		return fmt.Sprintf("about %d s left", (seconds+9)/10*10)
	}
	minutes := (seconds + 59) / 60
	if minutes < 60 {
		return fmt.Sprintf("about %d min left", minutes)
	}
	return fmt.Sprintf("about %d h %d min left", minutes/60, minutes%60)
}
