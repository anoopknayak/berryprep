package ui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/anoopknayak/rpi-provision/internal/layout"
)

const oneGiB = int64(1) << 30

// partitions is the screen for choosing sizes.
type partitions struct {
	title  string
	table  layout.Table
	disk   int64
	choice layout.Choice
	split  layout.Choice // what "w" returns to
}

func newPartitions(title string, table layout.Table, disk int64, choice layout.Choice) partitions {
	p := partitions{title: title, table: table, disk: disk, choice: choice, split: choice}
	if !choice.SeparateHome {
		if low, _, ok := layout.RootRange(table, disk); ok {
			p.split = layout.Choice{SeparateHome: true, Root: low}
		}
	}
	return p
}

func (p *partitions) err() error {
	_, err := layout.New(p.table, p.disk, p.choice)
	return err
}

// key reacts to one key press. Sizes move in whole GiB.
func (p *partitions) key(name string) {
	low, high, ok := layout.RootRange(p.table, p.disk)
	if !ok {
		return
	}
	if name == "w" {
		if p.choice.SeparateHome {
			p.split, p.choice = p.choice, layout.Choice{}
		} else {
			p.choice = p.split
		}
		return
	}
	if !p.choice.SeparateHome {
		return
	}

	c := &p.choice
	rest := func() int64 { return high + layout.MinHome - c.Root }
	home := c.Home
	if home == 0 {
		home = rest()
	}
	switch name {
	case "right":
		c.Root = min(up(c.Root), high)
	case "left":
		c.Root = max(down(c.Root), low)
	case "[":
		c.Home = max(down(home), layout.MinHome)
	case "]":
		c.Home = up(home)
	}
	if c.Home >= rest() {
		c.Home = 0 // all remaining space
	}
}

func up(size int64) int64   { return (size/oneGiB + 1) * oneGiB }
func down(size int64) int64 { return (size - 1) / oneGiB * oneGiB }

var (
	bootStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	rootStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("4"))
	homeStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	dimStyle  = lipgloss.NewStyle().Faint(true)
	errStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	headStyle = lipgloss.NewStyle().Bold(true)
)

func (p *partitions) view(width int) string {
	head := headStyle.Render("Partition layout") + "\n" + p.title + " · " + layout.FormatSize(p.disk) + "\n\n"
	plan, err := layout.New(p.table, p.disk, p.choice)
	if err != nil {
		return head + errStyle.Render(err.Error())
	}

	type segment struct {
		name  string
		bytes int64
		style lipgloss.Style
	}
	segments := []segment{{"boot", plan.Boot.Bytes(), bootStyle}, {"root", plan.Root.Bytes(), rootStyle}}
	end := plan.Root.End()
	if plan.HasHome() {
		segments = append(segments, segment{"home", plan.Home.Bytes(), homeStyle})
		end = plan.Home.End()
	}
	if free := p.disk - end*layout.SectorSize; free > oneGiB/10 {
		segments = append(segments, segment{"free", free, dimStyle})
	}

	cells := min(max(width, 30), 70) - len(segments) - 1
	var bar, legend []string
	for _, s := range segments {
		n := max(1, int(s.bytes*int64(cells)/p.disk))
		bar = append(bar, s.style.Render(label(s.name, n)))
		legend = append(legend, s.style.Render("■")+" "+s.name+" "+layout.FormatSize(s.bytes))
	}

	help := "←/→ resize root · [/] resize home · w whole card · enter next · esc back"
	if !p.choice.SeparateHome {
		help = "w separate home · enter next · esc back"
		if _, _, ok := layout.RootRange(p.table, p.disk); !ok {
			help = "this card is too small for a separate home · enter next · esc back"
		}
	}
	return head + "[" + strings.Join(bar, "|") + "]\n\n" + strings.Join(legend, "   ") + "\n\n" + dimStyle.Render(help)
}

// label centres a name in a run of blocks, or leaves it out if it does not fit.
func label(name string, cells int) string {
	if cells < len(name)+4 {
		return strings.Repeat("█", cells)
	}
	side := cells - len(name) - 2
	return fmt.Sprintf("%s %s %s", strings.Repeat("█", side/2), name, strings.Repeat("█", side-side/2))
}
