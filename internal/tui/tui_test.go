package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	ais "github.com/BertoldVdb/go-ais"
	"github.com/gdamore/tcell/v2"

	"github.com/mik3y/readais/internal/decode"
	"github.com/mik3y/readais/internal/track"
)

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// harness runs a UI against an in-memory screen.
type harness struct {
	t      *testing.T
	ui     *UI
	screen tcell.SimulationScreen
	table  *track.Table
	now    time.Time
	done   chan error
	cancel context.CancelFunc
}

func start(t *testing.T, home *Position) *harness { return startSized(t, home, 150, nil) }

func startSized(t *testing.T, home *Position, width int, radio func() Radio) *harness {
	t.Helper()
	h := &harness{t: t, table: track.NewTable(), now: t0, done: make(chan error, 1)}
	h.screen = tcell.NewSimulationScreen("UTF-8")
	if err := h.screen.Init(); err != nil {
		t.Fatal(err)
	}
	h.screen.SetSize(width, 24)
	h.ui = New(h.table, Options{
		Version: "test", Source: "a test", MaxAge: 10 * time.Minute, Home: home,
		Screen: h.screen, Now: func() time.Time { return h.now },
		Clients: func() int { return 2 },
		Radio:   radio,
	})
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { h.done <- h.ui.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-h.done:
		case <-time.After(5 * time.Second):
			t.Error("UI did not stop")
		}
	})
	h.do(nil) // wait for the first draw, which is at the default size
	h.screen.SetSize(width, 24)
	h.do(nil)
	return h
}

// do runs f on the UI goroutine, redraws, and returns the screen as text.
func (h *harness) do(f func()) string {
	h.t.Helper()
	h.ui.app.QueueUpdateDraw(func() {
		if f != nil {
			f()
		}
		h.ui.refresh()
	})
	h.ui.app.QueueUpdateDraw(func() {}) // wait for the draw above
	cells, w, _ := h.screen.GetContents()
	var sb strings.Builder
	for i, c := range cells {
		if len(c.Runes) > 0 {
			sb.WriteRune(c.Runes[0])
		}
		if (i+1)%w == 0 {
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

// press sends a key and returns the screen afterwards.
func (h *harness) press(key tcell.Key, r rune) string {
	h.t.Helper()
	h.screen.InjectKey(key, r, tcell.ModNone)
	// The key is handled asynchronously; give it a moment, then sync up.
	time.Sleep(50 * time.Millisecond)
	return h.do(nil)
}

// line returns the first screen line containing want.
func line(t *testing.T, screen, want string) string {
	t.Helper()
	for _, l := range strings.Split(screen, "\n") {
		if strings.Contains(l, want) {
			return l
		}
	}
	t.Fatalf("%q is not on screen:\n%s", want, screen)
	return ""
}

func expect(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("%q is missing from:\n%s", want, text)
		}
	}
}

// populate adds a cargo ship under way, a moored tanker with no position
// and a buoy.
func populate(h *harness) {
	pos := ais.PositionReport{Valid: true, Sog: 12.3, Cog: 204.5, TrueHeading: 203, Latitude: 37.9, Longitude: -122.5}
	pos.MessageID, pos.UserID = 1, 366000001
	h.table.Update(h.now, 'A', 1, 366000001, pos, nil)
	static := ais.ShipStaticData{Valid: true, Name: "EVER FORWARD", CallSign: "WXYZ", Type: 71, ImoNumber: 9850551,
		Destination: "OAKLAND", Dimension: ais.FieldDimension{A: 200, B: 134, C: 20, D: 28}, MaximumStaticDraught: 12.5,
		Eta: ais.FieldETA{Month: 12, Day: 2, Hour: 6, Minute: 30}}
	static.MessageID, static.UserID = 5, 366000001
	h.table.Update(h.now, 'B', 5, 366000001, static, nil)

	tanker := ais.ShipStaticData{Valid: true, Name: "ALASKAN [EXPLORER]", Type: 80}
	tanker.MessageID, tanker.UserID = 5, 367000002
	h.table.Update(h.now.Add(-8*time.Minute), 'A', 5, 367000002, tanker, nil)

	buoy := ais.AidsToNavigationReport{Valid: true, Name: "SF BUOY", Type: 14, Latitude: 37.75, Longitude: -122.69}
	buoy.MessageID, buoy.UserID = 21, 993692001
	h.table.Update(h.now.Add(-90*time.Second), 'A', 21, 993692001, buoy, nil)
}

func TestEmptyScreen(t *testing.T) {
	h := start(t, nil)
	screen := h.do(nil)
	expect(t, screen, "readais test", "a test", "0 vessels", "Nothing heard yet", "q quit", "2 clients", " Log ")
	if strings.Contains(screen, "Range") {
		t.Errorf("range column shown without a home position:\n%s", screen)
	}
}

func TestVesselRows(t *testing.T) {
	h := start(t, &Position{Lat: 37.8, Lon: -122.4})
	screen := h.do(func() { populate(h) })
	t.Log("\n" + screen)

	expect(t, screen, "3 vessels", "4 msgs", "A 3 · B 1")
	expect(t, line(t, screen, "EVER FORWARD"),
		"366000001", "Cargo", "Under way", "37.9000°N 122.5000°W", "nm NW", "12.3 kn", "204° ↙", "OAKLAND", "0s")
	// Brackets in a name must not be taken for colour tags.
	expect(t, line(t, screen, "ALASKAN"), "ALASKAN [EXPLORER]", "Tanker", "8m00s")
	expect(t, line(t, screen, "SF BUOY"), "993692001", "Nav aid", "1m30s")

	// Sorted by range by default when the receiver's position is known:
	// the ship is nearer than the buoy, and the tanker has no position.
	ship, buoy, tanker := strings.Index(screen, "EVER FORWARD"), strings.Index(screen, "SF BUOY"), strings.Index(screen, "ALASKAN")
	if !(ship < buoy && buoy < tanker) {
		t.Errorf("rows are not in range order:\n%s", screen)
	}
}

func TestSortCycles(t *testing.T) {
	h := start(t, nil)
	screen := h.do(func() { populate(h) })
	expect(t, screen, "s sort: name")
	if !(strings.Index(screen, "ALASKAN") < strings.Index(screen, "EVER FORWARD")) {
		t.Errorf("rows are not in name order:\n%s", screen)
	}
	screen = h.press(tcell.KeyRune, 's')
	expect(t, screen, "s sort: last heard")
	if !(strings.Index(screen, "EVER FORWARD") < strings.Index(screen, "SF BUOY") &&
		strings.Index(screen, "SF BUOY") < strings.Index(screen, "ALASKAN")) {
		t.Errorf("rows are not in order of last heard:\n%s", screen)
	}
	screen = h.press(tcell.KeyRune, 's')
	expect(t, screen, "s sort: messages")
	// Range needs a home position, so the cycle skips it.
	expect(t, h.press(tcell.KeyRune, 's'), "s sort: name")
}

func TestDetailPane(t *testing.T) {
	h := start(t, &Position{Lat: 37.8, Lon: -122.4})
	h.do(func() { populate(h) })
	screen := h.press(tcell.KeyEnter, 0)
	t.Log("\n" + screen)
	expect(t, screen, " EVER FORWARD ", "Call sign", "WXYZ", "9850551", "Cargo (71)", "334 × 48 m", "12.5 m",
		"heading 203°", "ETA Dec 2 06:30 UTC", "2 msgs over 0s", "type 5 on B", "7.7 nm NW")

	// Moving the selection changes whose details are shown, and the
	// selection then follows that vessel when the order changes.
	screen = h.press(tcell.KeyDown, 0)
	expect(t, screen, " SF BUOY ")
	screen = h.press(tcell.KeyRune, 's') // re-sort by name
	expect(t, screen, " SF BUOY ")

	screen = h.press(tcell.KeyEscape, 0)
	if strings.Contains(screen, "Call sign") {
		t.Errorf("detail pane still open:\n%s", screen)
	}
}

func TestSignalQuality(t *testing.T) {
	h := startSized(t, nil, 150, func() Radio {
		return Radio{TunerError: 6075, TunerKnown: true, NoiseA: -50.6, NoiseB: -49.2}
	})
	screen := h.do(func() {
		pos := ais.PositionReport{Valid: true, Latitude: 37.9, Longitude: -122.5}
		pos.MessageID, pos.UserID = 1, 366000001
		h.table.Update(h.now, 'A', 1, 366000001, pos, &decode.Signal{Level: -32.4, Noise: -50.6, SNR: 18.2, FreqError: 6240})
	})
	expect(t, screen, "noise -51/-49 dBFS", "tuner +37.5 ppm")
	if strings.Contains(screen, "lost") {
		t.Errorf("reports lost samples when there are none:\n%s", screen)
	}
	expect(t, line(t, screen, "366000001"), "18 dB")
	screen = h.press(tcell.KeyEnter, 0)
	expect(t, screen, "18 dB over noise · -32 dBFS · +6240 Hz")

	// Lost samples are called out.
	behind := startSized(t, nil, 150, func() Radio { return Radio{NoiseA: -50, NoiseB: -50, Lost: 1.26} })
	expect(t, behind.do(nil), "lost 1.3 s")

	// Decoding from audio, there is nothing to say about the signal.
	plain := start(t, nil)
	screen = plain.do(func() { populate(plain) })
	for _, absent := range []string{"Signal", "noise", "tuner"} {
		if strings.Contains(screen, absent) {
			t.Errorf("%q shown without a radio:\n%s", absent, screen)
		}
	}
}

func TestLogPane(t *testing.T) {
	h := start(t, nil)
	h.ui.Log("receiving from a test")
	for i := 0; i < 20; i++ {
		h.ui.Log(fmt.Sprintf("!AIVDM,1,1,,A,message-%02d,0*00", i))
	}
	screen := h.do(func() { populate(h) })
	// The pane shows the newest lines that fit, each with the time.
	expect(t, screen, " Log ", "12:00:00 !AIVDM,1,1,,A,message-19,0*00", "message-14")
	if strings.Contains(screen, "message-13") || strings.Contains(screen, "receiving from") {
		t.Errorf("lines that should have scrolled away are showing:\n%s", screen)
	}

	// Side by side with the detail pane on a wide terminal: both titles
	// are on one line.
	screen = h.press(tcell.KeyEnter, 0)
	expect(t, line(t, screen, "─ ALASKAN [EXPLORER] ─"), " Log ")
	expect(t, screen, "message-19", "Tanker (80)")

	// l hides the log and gives the detail pane the full width.
	screen = h.press(tcell.KeyRune, 'l')
	if strings.Contains(screen, " Log ") || strings.Contains(screen, "message-19") {
		t.Errorf("log still showing after l:\n%s", screen)
	}
	expect(t, screen, "Tanker (80)")
	expect(t, h.press(tcell.KeyRune, 'l'), "message-19")

	// On a narrow terminal the detail pane replaces the log while open.
	narrow := startSized(t, nil, 90, nil)
	narrow.ui.Log("only line")
	screen = narrow.do(func() { populate(narrow) })
	expect(t, screen, "only line")
	screen = narrow.press(tcell.KeyEnter, 0)
	if strings.Contains(screen, "only line") {
		t.Errorf("log and detail both showing on a narrow terminal:\n%s", screen)
	}
	expect(t, screen, "Tanker (80)")
	expect(t, narrow.press(tcell.KeyEnter, 0), "only line")
}

func TestBordersAndShading(t *testing.T) {
	h := start(t, nil)
	screen := h.do(func() { populate(h) })
	// A heavy box around the header, light lines between the rows, and
	// junctions that join the two.
	expect(t, screen, "┏━", "┃ MMSI", "┡━", "╇", "┩", "├─", "┼", "│ 366000001 │")
	// b switches to the compact layout, with no lines at all.
	screen = h.press(tcell.KeyRune, 'b')
	// Between the header bar and the log pane, that is.
	table := screen[strings.Index(screen, "\n"):strings.Index(screen, "┌")]
	if strings.ContainsAny(table, "┃━│─┼") {
		t.Errorf("lines remain after b:\n%s", screen)
	}
	expect(t, screen, "366000001 EVER FORWARD")
	expect(t, h.press(tcell.KeyRune, 'b'), "┃ MMSI")

	// The header and footer bars are shaded; the table is not.
	cells, w, height := h.screen.GetContents()
	bg := func(x, y int) tcell.Color {
		_, c, _ := cells[y*w+x].Style.Decompose()
		return c
	}
	if bg(0, 0) != barColor || bg(w-1, 0) != barColor || bg(0, height-1) != barColor || bg(w-1, height-1) != barColor {
		t.Error("header or footer is not shaded across its full width")
	}
	if bg(2, 4) == barColor {
		t.Error("the table is shaded too")
	}

	// The selected row is highlighted from its first cell to its last,
	// but not the lines around or between its cells, nor anything else.
	row := -1
	for y := 0; y < height; y++ {
		if bg(2, y) == selectColor {
			if row >= 0 {
				t.Fatalf("lines %d and %d are both highlighted", row, y)
			}
			row = y
		}
	}
	if row < 0 {
		t.Fatal("no row is highlighted")
	}
	for x := 0; x < w; x++ {
		c := cells[row*w+x]
		isLine := len(c.Runes) > 0 && strings.ContainsRune(lightLines+heavyLines, c.Runes[0])
		if isLine && bg(x, row) == selectColor {
			t.Fatalf("the line at column %d of the selected row is highlighted", x)
		}
		for _, y := range []int{row - 1, row + 1} {
			if bg(x, y) == selectColor {
				t.Fatalf("highlight spills onto line %d at column %d", y, x)
			}
		}
	}
	// The header's heavy lines are plain yellow, whichever row is selected.
	for x := 0; x < w; x++ {
		for y := 1; y <= 3; y++ {
			c := cells[y*w+x]
			if len(c.Runes) > 0 && strings.ContainsRune(heavyLines, c.Runes[0]) {
				fg, back, attrs := c.Style.Decompose()
				if fg != tcell.ColorYellow || back != tcell.ColorDefault || attrs&tcell.AttrReverse != 0 {
					t.Fatalf("header line at %d,%d is styled %v on %v (attrs %v)", x, y, fg, back, attrs)
				}
			}
		}
	}
}

func TestLongSourceName(t *testing.T) {
	// A temporary file's path, as on macOS. It must not crowd out what
	// follows it in the header.
	h := &harness{t: t, table: track.NewTable(), now: t0, done: make(chan error, 1)}
	h.screen = tcell.NewSimulationScreen("UTF-8")
	h.screen.Init()
	h.ui = New(h.table, Options{
		Version: "test", MaxAge: time.Minute, Screen: h.screen, Now: func() time.Time { return h.now },
		Source: "/var/folders/q2/p1t6rgxj5fj32g1dc7dmd49r0000gn/T/TestTUI1889610401/001/capture.iq",
		Radio:  func() Radio { return Radio{NoiseA: -51, NoiseB: -51, TunerError: 162, TunerKnown: true} },
	})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { h.done <- h.ui.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-h.done })
	h.do(nil)
	h.screen.SetSize(140, 24)
	expect(t, h.do(nil), "…", "/001/capture.iq │", "noise -51/-51 dBFS", "tuner +1.0 ppm")
}

func TestNarrowTerminal(t *testing.T) {
	h := startSized(t, &Position{Lat: 37.8, Lon: -122.4}, 72, nil)
	screen := h.do(func() { populate(h) })
	t.Log("\n" + screen)
	// The essentials stay; the least important columns make room.
	expect(t, line(t, screen, "EVER FORWARD"), "366000001", "Cargo", "nm NW", "0s")
	for _, gone := range []string{"Destination", "Msgs", "Status", "Speed"} {
		if strings.Contains(screen, gone) {
			t.Errorf("column %q should have been dropped:\n%s", gone, screen)
		}
	}
	for _, l := range strings.Split(screen, "\n") {
		if strings.HasSuffix(strings.TrimRight(l, " "), "…") {
			t.Errorf("row is cut off: %q", l)
		}
	}
	// The detail pane stacks its two columns.
	screen = h.press(tcell.KeyEnter, 0)
	t.Log("\n" + screen)
	expect(t, screen, "334 × 48 m", "heading 203°", "type 5 on B")
}

func TestExpiryAndStatus(t *testing.T) {
	h := start(t, nil)
	h.do(func() { populate(h) })
	h.ui.SetStatus("input ended")
	screen := h.do(func() { h.now = h.now.Add(5 * time.Minute) })
	// The tanker was last heard 13 minutes ago and the limit is 10.
	expect(t, screen, "2 vessels", "input ended", "EVER FORWARD", "5m00s")
	if strings.Contains(screen, "ALASKAN") {
		t.Errorf("expired vessel still listed:\n%s", screen)
	}
}

func TestQuit(t *testing.T) {
	for name, key := range map[string]func(h *harness){
		"q":      func(h *harness) { h.screen.InjectKey(tcell.KeyRune, 'q', tcell.ModNone) },
		"ctrl-c": func(h *harness) { h.screen.InjectKey(tcell.KeyCtrlC, 0, tcell.ModNone) },
		"cancel": func(h *harness) { h.cancel() },
		"stop":   func(h *harness) { h.ui.Stop() },
	} {
		t.Run(name, func(t *testing.T) {
			h := start(t, nil)
			h.do(nil)
			key(h)
			select {
			case err := <-h.done:
				if err != nil {
					t.Error(err)
				}
				h.done <- nil // for the cleanup
			case <-time.After(5 * time.Second):
				t.Fatal("still running")
			}
		})
	}
}

func TestFormatting(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0: "0s", 59 * time.Second: "59s", 61 * time.Second: "1m01s", 3725 * time.Second: "1h02m", -time.Second: "0s",
	} {
		if got := age(d); got != want {
			t.Errorf("age(%v) = %q, want %q", d, got, want)
		}
	}
	if got := shorten("RTL-SDR device 0", 28); got != "RTL-SDR device 0" {
		t.Errorf("a short name was changed to %q", got)
	}
	long := "/var/folders/q2/p1t6rgxj5fj32g1dc7dmd49r0000gn/T/recordings/capture.iq"
	if got := shorten(long, 28); len([]rune(got)) != 28 || !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "/T/recordings/capture.iq") {
		t.Errorf("shorten(%q) = %q", long, got)
	}
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 1234567: "1,234,567"} {
		if got := commas(n); got != want {
			t.Errorf("commas(%d) = %q, want %q", n, got, want)
		}
	}
}
