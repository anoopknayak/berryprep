package layout

import (
	"os"
	"strings"
	"testing"
)

const cardSize = int64(31914983424) // the 29.7 GiB card from the lsblk fixture

func imageTable(t *testing.T) Table {
	t.Helper()
	sector, err := os.ReadFile("testdata/raspios-2026-12-24.mbr")
	if err != nil {
		t.Fatal(err)
	}
	table, err := ReadTable(sector)
	if err != nil {
		t.Fatal(err)
	}
	return table
}

func TestReadTable(t *testing.T) {
	want := Table{DiskID: 0x22d631a0, Boot: Extent{16384, 1048576}, Root: Extent{1064960, 5029888}}
	if got := imageTable(t); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestReadTableRejectsOtherImages(t *testing.T) {
	noSignature := make([]byte, 512)
	oneEmptyTable := make([]byte, 512)
	oneEmptyTable[510], oneEmptyTable[511] = 0x55, 0xaa
	for name, sector := range map[string][]byte{
		"no MBR signature": noSignature, "no partitions": oneEmptyTable, "short file": {1, 2},
	} {
		if _, err := ReadTable(sector); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSeparateHome(t *testing.T) {
	table := imageTable(t)
	p, err := New(table, cardSize, Choice{SeparateHome: true, Root: 12 * gib})
	if err != nil {
		t.Fatal(err)
	}
	if p.Boot != table.Boot || p.Root.Start != table.Root.Start {
		t.Errorf("boot or root start moved: %+v", p)
	}
	if p.Root.Bytes() != 12*gib {
		t.Errorf("root = %d bytes, want 12 GiB", p.Root.Bytes())
	}
	if p.Home.Start != p.Root.End() {
		t.Errorf("home starts at %d, root ends at %d", p.Home.Start, p.Root.End())
	}
	checkFits(t, p, cardSize)
	if free := cardSize - p.Home.End()*512; free >= 1<<20 {
		t.Errorf("%d bytes left unused at the end of the card", free)
	}
}

func TestWholeCard(t *testing.T) {
	p, err := New(imageTable(t), cardSize, Choice{})
	if err != nil {
		t.Fatal(err)
	}
	if p.HasHome() {
		t.Error("unexpected home partition")
	}
	checkFits(t, p, cardSize)
	if free := cardSize - p.Root.End()*512; free >= 1<<20 {
		t.Errorf("%d bytes left unused", free)
	}
}

func TestFixedHomeSizeLeavesTheRestFree(t *testing.T) {
	p, err := New(imageTable(t), cardSize, Choice{SeparateHome: true, Root: 10 * gib, Home: 5 * gib})
	if err != nil {
		t.Fatal(err)
	}
	if p.Home.Bytes() != 5*gib {
		t.Errorf("home = %d bytes, want 5 GiB", p.Home.Bytes())
	}
	checkFits(t, p, cardSize)
}

// Every size the UI can reach must give a valid table.
func TestAnyAllowedRootFits(t *testing.T) {
	table := imageTable(t)
	low, high, ok := RootRange(table, cardSize)
	if !ok {
		t.Fatal("card reported too small for a home partition")
	}
	for root := low; root <= high; root += 123456789 {
		p, err := New(table, cardSize, Choice{SeparateHome: true, Root: root})
		if err != nil {
			t.Fatalf("root %d: %v", root, err)
		}
		checkFits(t, p, cardSize)
	}
	if _, err := New(table, cardSize, Choice{SeparateHome: true, Root: high}); err != nil {
		t.Errorf("largest root rejected: %v", err)
	}
}

func TestRejectedSizes(t *testing.T) {
	table := imageTable(t)
	tests := map[string]struct {
		disk   int64
		choice Choice
		want   string
	}{
		"root larger than card": {cardSize, Choice{SeparateHome: true, Root: 40 * gib}, "root"},
		"root leaves no home":   {cardSize, Choice{SeparateHome: true, Root: 29 * gib}, "root"},
		"root below minimum":    {cardSize, Choice{SeparateHome: true, Root: 4 * gib}, "8.0 GiB"},
		"home larger than rest": {cardSize, Choice{SeparateHome: true, Root: 12 * gib, Home: 20 * gib}, "home"},
		"tiny home":             {cardSize, Choice{SeparateHome: true, Root: 12 * gib, Home: 1 << 20}, "home"},
		"card below image size": {2 * gib, Choice{}, "too small"},
		"home on a small card":  {8 * gib, Choice{SeparateHome: true, Root: 8 * gib}, "too small"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := New(table, tc.disk, tc.choice)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

// A DOS partition table addresses at most 2^32-1 sectors.
func TestHugeCardStaysInsideTheTableLimit(t *testing.T) {
	const fourTiB = int64(4) << 40
	for _, c := range []Choice{{}, {SeparateHome: true, Root: 12 * gib}} {
		p, err := New(imageTable(t), fourTiB, c)
		if err != nil {
			t.Fatal(err)
		}
		last := p.Root
		if p.HasHome() {
			last = p.Home
		}
		if last.End() > 1<<32-1 {
			t.Errorf("%+v ends at sector %d", c, last.End())
		}
	}
}

func TestDefault(t *testing.T) {
	const gb = int64(1_000_000_000)
	home := func(root int64) Choice { return Choice{SeparateHome: true, Root: root * gib} }
	for name, tc := range map[string]struct {
		rootSectors int64
		want        map[int64]Choice // by card size in GB
	}{
		"Lite":    {5029888, map[int64]Choice{16: {}, 32: home(12), 64: home(12), 128: home(12)}},
		"Desktop": {10305536, map[int64]Choice{16: {}, 32: home(12), 64: home(12), 128: home(12)}},
		// Full does not fit on 16 GB, and leaves too little for a home on 24 GB.
		"Full": {31326208, map[int64]Choice{24: {}, 32: home(19), 64: home(19), 128: home(19)}},
	} {
		table := imageTable(t)
		table.Root.Sectors = tc.rootSectors
		for size, want := range tc.want {
			got := Default(table, size*gb)
			if got != want {
				t.Errorf("%s on %d GB: got %+v, want %+v", name, size, got, want)
			}
			p, err := New(table, size*gb, got)
			if err != nil {
				t.Errorf("%s on %d GB: default rejected: %v", name, size, err)
				continue
			}
			checkFits(t, p, size*gb)
		}
	}
}

func TestScript(t *testing.T) {
	p := Plan{Boot: Extent{16384, 1048576}, Root: Extent{1064960, 25165824}, Home: Extent{26230784, 36102144}}
	want := `label: dos
label-id: 0x0000beef
unit: sectors

start=16384, size=1048576, type=c
start=1064960, size=25165824, type=83
start=26230784, size=36102144, type=83
`
	if got := p.Script(0xbeef); got != want {
		t.Errorf("got:\n%s", got)
	}
	p.Home = Extent{}
	if got := p.Script(0xbeef); strings.Count(got, "start=") != 2 {
		t.Errorf("whole card script:\n%s", got)
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{
		"12GiB": 12 * gib, "12 G": 12 * gib, "1.5GiB": 3 * gib / 2, "512MiB": gib / 2, "512m": gib / 2,
	} {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "12", "12GB", "-3GiB", "NaNGiB", "InfGiB", "lots"} {
		if got, err := ParseSize(in); err == nil {
			t.Errorf("ParseSize(%q) = %d, want an error", in, got)
		}
	}
}

func TestFormatSize(t *testing.T) {
	for in, want := range map[int64]string{cardSize: "29.7 GiB", gib / 2: "512 MiB", 12 * gib: "12.0 GiB"} {
		if got := FormatSize(in); got != want {
			t.Errorf("FormatSize(%d) = %q, want %q", in, got, want)
		}
	}
}

func checkFits(t *testing.T, p Plan, disk int64) {
	t.Helper()
	parts := []Extent{p.Boot, p.Root}
	if p.HasHome() {
		parts = append(parts, p.Home)
	}
	var end int64
	for i, e := range parts {
		if e.Start%2048 != 0 {
			t.Errorf("partition %d starts at %d, not 1 MiB aligned", i+1, e.Start)
		}
		if e.Start < end || e.Sectors <= 0 {
			t.Errorf("partition %d overlaps or is empty: %+v", i+1, e)
		}
		end = e.End()
	}
	if end*512 > disk {
		t.Errorf("layout ends at %d, card at %d", end*512, disk)
	}
}
