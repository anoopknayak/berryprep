// Package layout turns a card size and the user's choice into a partition table.
package layout

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

const (
	SectorSize = 512

	align      = 2048      // sectors, 1 MiB
	maxSectors = 1<<32 - 1 // DOS table limit

	mib = int64(1) << 20
	gib = int64(1) << 30

	MinRoot     = 8 * gib
	MinHome     = 1 * gib
	defaultRoot = 12 * gib
	// Room for updates and packages on top of a large image.
	rootRoom = 4 * gib
	// Below this a separate home is not worth suggesting.
	usefulHome = 4 * gib
)

// Extent is a partition's position in sectors.
type Extent struct{ Start, Sectors int64 }

func (e Extent) End() int64   { return e.Start + e.Sectors }
func (e Extent) Bytes() int64 { return e.Sectors * SectorSize }

// Table is the partition table an OS image ships with.
type Table struct {
	DiskID     uint32
	Boot, Root Extent
}

// ReadTable parses the image's first sector.
func ReadTable(sector []byte) (Table, error) {
	if len(sector) < SectorSize || sector[510] != 0x55 || sector[511] != 0xaa {
		return Table{}, errors.New("not a disk image: no partition table")
	}
	entry := func(i int) (kind byte, e Extent) {
		raw := sector[446+16*i:]
		return raw[4], Extent{
			Start:   int64(binary.LittleEndian.Uint32(raw[8:])),
			Sectors: int64(binary.LittleEndian.Uint32(raw[12:])),
		}
	}
	bootKind, boot := entry(0)
	rootKind, root := entry(1)
	third, _ := entry(2)
	if bootKind != 0x0c || rootKind != 0x83 || third != 0 || boot.Sectors == 0 || root.Start < boot.End() {
		return Table{}, errors.New("not a Raspberry Pi OS image: expected a FAT32 boot and a Linux root partition")
	}
	return Table{DiskID: binary.LittleEndian.Uint32(sector[440:]), Boot: boot, Root: root}, nil
}

// Choice is what the user asked for, in bytes. Home 0 means all remaining space.
type Choice struct {
	SeparateHome bool
	Root, Home   int64
}

type Plan struct{ Boot, Root, Home Extent }

func (p Plan) HasHome() bool { return p.Home.Sectors > 0 }

// usable is the number of aligned sectors from the start of root.
func usable(t Table, disk int64) int64 {
	return alignDown(min(disk/SectorSize, maxSectors) - t.Root.Start)
}

func alignDown(sectors int64) int64 { return sectors - sectors%align }

// RootRange gives the root sizes that leave room for a home partition.
func RootRange(t Table, disk int64) (low, high int64, ok bool) {
	low = max(MinRoot, t.Root.Bytes())
	high = usable(t, disk)*SectorSize - MinHome
	return low, high, high >= low
}

func Default(t Table, disk int64) Choice {
	imageRoot := (t.Root.Bytes() + gib - 1) / gib * gib
	root := max(defaultRoot, imageRoot+rootRoom)
	if usable(t, disk)*SectorSize < root+usefulHome {
		return Choice{}
	}
	return Choice{SeparateHome: true, Root: root}
}

func New(t Table, disk int64, c Choice) (Plan, error) {
	space := usable(t, disk)
	if space < t.Root.Sectors {
		return Plan{}, fmt.Errorf("the card is too small for this image (%s)", FormatSize(disk))
	}
	p := Plan{Boot: t.Boot, Root: Extent{t.Root.Start, space}}
	if !c.SeparateHome {
		return p, nil
	}

	low, high, ok := RootRange(t, disk)
	if !ok {
		return Plan{}, fmt.Errorf("the card is too small for a separate home partition (%s)", FormatSize(disk))
	}
	if c.Root < low || c.Root > high {
		return Plan{}, fmt.Errorf("root must be between %s and %s", FormatSize(low), FormatSize(high))
	}
	p.Root.Sectors = alignDown(c.Root / SectorSize)
	rest := space - p.Root.Sectors
	p.Home = Extent{p.Root.End(), rest}
	if c.Home != 0 {
		if c.Home < MinHome || c.Home > rest*SectorSize {
			return Plan{}, fmt.Errorf("home must be between %s and %s", FormatSize(MinHome), FormatSize(rest*SectorSize))
		}
		p.Home.Sectors = alignDown(c.Home / SectorSize)
	}
	return p, nil
}

// Script is the input for sfdisk.
func (p Plan) Script(diskID uint32) string {
	var b strings.Builder
	fmt.Fprintf(&b, "label: dos\nlabel-id: 0x%08x\nunit: sectors\n\n", diskID)
	fmt.Fprintf(&b, "start=%d, size=%d, type=c\n", p.Boot.Start, p.Boot.Sectors)
	fmt.Fprintf(&b, "start=%d, size=%d, type=83\n", p.Root.Start, p.Root.Sectors)
	if p.HasHome() {
		fmt.Fprintf(&b, "start=%d, size=%d, type=83\n", p.Home.Start, p.Home.Sectors)
	}
	return b.String()
}

// ParseSize reads sizes such as "12GiB", "1.5G" or "512MiB".
func ParseSize(s string) (int64, error) {
	bad := fmt.Errorf("invalid size %q: use GiB or MiB, for example 12GiB", s)
	split := strings.IndexFunc(s, unicode.IsLetter)
	if split < 0 {
		return 0, bad
	}
	var unit int64
	switch strings.ToLower(s[split:]) {
	case "g", "gib":
		unit = gib
	case "m", "mib":
		unit = mib
	default:
		return 0, bad
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(s[:split]), 64)
	if err != nil || !(n > 0) || n > math.MaxInt64/float64(2*unit) {
		return 0, bad
	}
	return int64(n * float64(unit)), nil
}

func FormatSize(bytes int64) string {
	if bytes < gib {
		return fmt.Sprintf("%d MiB", bytes/mib)
	}
	return fmt.Sprintf("%.1f GiB", float64(bytes)/float64(gib))
}
