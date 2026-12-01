// Package tui is the full-screen terminal display: a live table of the
// vessels being heard.
package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/mik3y/readais/internal/track"
)

const (
	refreshInterval = 500 * time.Millisecond
	// A row is highlighted for this long after its vessel is heard from.
	flashFor = 2 * time.Second
	// Class A ships under way report every few seconds and everything else
	// at least every six minutes, so a vessel silent for longer than this
	// has probably gone out of range.
	staleAfter = 7 * time.Minute
)

// Position is a point on the earth in decimal degrees.
type Position struct{ Lat, Lon float64 }

// Radio is the state of the receiver as a whole.
type Radio struct {
	// TunerError is the tuner's measured frequency error in Hz, which is
	// being corrected for. TunerKnown is false until it has been measured.
	TunerError float64
	TunerKnown bool
	// NoiseA and NoiseB are the noise levels on the two channels in dBFS.
	NoiseA, NoiseB float64
}

// Options configures a UI.
type Options struct {
	Version string
	// Source names where samples come from, for the header.
	Source string
	// MaxAge is how long a silent vessel stays listed.
	MaxAge time.Duration
	// Home is the receiver's position. When set, each vessel's range and
	// bearing from it are shown.
	Home *Position
	// Radio reports on the receiver. Optional; without it nothing about
	// signal quality is shown. It is called from the UI goroutine.
	Radio func() Radio
	// Clients reports how many socket clients are connected. Optional.
	Clients func() int
	// Now replaces time.Now. Optional.
	Now func() time.Time
	// Screen replaces the terminal, for tests. Optional.
	Screen tcell.Screen
}

// UI is the terminal display. Create one with New and call Run.
type UI struct {
	opts  Options
	table *track.Table

	app    *tview.Application
	header *tview.TextView
	grid   *tview.Table
	detail *tview.TextView
	footer *tview.TextView
	layout *tview.Flex

	// The fields below belong to the UI goroutine.
	rows       []track.Vessel // what the grid is showing, in order
	selected   uint32         // MMSI of the highlighted row; 0 before any
	sortBy     sortMode
	showDetail bool
	rebuilding bool
	width      int // of the terminal, as of the last draw

	mu     sync.Mutex
	status string
}

// New returns a display of the vessels in table.
func New(table *track.Table, opts Options) *UI {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	u := &UI{opts: opts, table: table}
	if opts.Home != nil {
		u.sortBy = sortRange
	}

	// Draw on the terminal's own background instead of painting it black.
	tview.Styles.PrimitiveBackgroundColor = tcell.ColorDefault
	tview.Styles.ContrastBackgroundColor = tcell.ColorDefault

	u.app = tview.NewApplication()
	if opts.Screen != nil {
		u.app.SetScreen(opts.Screen)
	}
	u.header = tview.NewTextView().SetDynamicColors(true)
	u.footer = tview.NewTextView().SetDynamicColors(true)
	u.detail = tview.NewTextView().SetDynamicColors(true).SetWrap(false)
	u.detail.SetBorder(true).SetBorderColor(tcell.ColorGray).SetBorderPadding(0, 0, 1, 1)

	u.grid = tview.NewTable().SetFixed(1, 0).SetSelectable(true, false).SetSeparator(' ')
	u.grid.SetSelectedStyle(tcell.StyleDefault.Reverse(true))
	u.grid.SetSelectionChangedFunc(func(row, _ int) {
		if !u.rebuilding && row >= 1 && row <= len(u.rows) {
			u.selected = u.rows[row-1].MMSI
			u.drawDetail(u.opts.Now())
		}
	})

	u.layout = tview.NewFlex().SetDirection(tview.FlexRow)
	u.arrange()
	u.app.SetRoot(u.layout, true).SetFocus(u.grid)
	u.app.SetInputCapture(u.key)
	u.width = 80
	u.app.SetBeforeDrawFunc(func(screen tcell.Screen) bool {
		if w, _ := screen.Size(); w != u.width {
			// Lay out again for the new width, in this same draw.
			u.width = w
			u.refresh()
		}
		return false
	})
	return u
}

// arrange lays out the screen, with or without the detail pane.
func (u *UI) arrange() {
	u.layout.Clear()
	u.layout.AddItem(u.header, 1, 0, false)
	u.layout.AddItem(u.grid, 0, 1, true)
	if u.showDetail {
		u.layout.AddItem(u.detail, u.detailHeight(), 0, false)
	}
	u.layout.AddItem(u.footer, 1, 0, false)
}

func (u *UI) key(ev *tcell.EventKey) *tcell.EventKey {
	switch {
	case ev.Key() == tcell.KeyCtrlC || ev.Rune() == 'q':
		u.app.Stop()
		return nil
	case ev.Key() == tcell.KeyEscape:
		if !u.showDetail {
			u.app.Stop()
			return nil
		}
		u.showDetail = false
	case ev.Key() == tcell.KeyEnter || ev.Rune() == 'd':
		u.showDetail = !u.showDetail
	case ev.Rune() == 's':
		u.sortBy = u.sortBy.next(u.opts.Home != nil)
	case ev.Key() == tcell.KeyCtrlL:
		// Repaint everything, in case something else wrote to the terminal.
		u.app.Sync()
		return nil
	default:
		return ev // navigation keys go to the table
	}
	u.refresh()
	return nil
}

// SetStatus shows a one-line message at the bottom of the screen. It may
// be called from any goroutine.
func (u *UI) SetStatus(msg string) {
	u.mu.Lock()
	u.status = msg
	u.mu.Unlock()
}

// Stop ends Run. It may be called from any goroutine, before or after Run
// starts.
func (u *UI) Stop() {
	// Queued rather than called directly so that it also works when Run
	// has not started drawing yet. QueueUpdate waits for the UI goroutine,
	// which may already be gone, hence the extra goroutine.
	go u.app.QueueUpdate(u.app.Stop)
}

// Run takes over the terminal until the user quits or ctx is cancelled.
func (u *UI) Run(ctx context.Context) error {
	u.refresh()
	done := make(chan struct{})
	go func() {
		tick := time.NewTicker(refreshInterval)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				u.app.QueueUpdateDraw(u.refresh)
			case <-ctx.Done():
				u.Stop()
				return
			case <-done:
				return
			}
		}
	}()
	err := u.app.Run()
	close(done)
	return err
}

// refresh brings every part of the screen up to date. It must run on the
// UI goroutine.
func (u *UI) refresh() {
	now := u.opts.Now()
	u.table.Expire(now, u.opts.MaxAge)
	u.rows = u.table.Snapshot()
	u.sortRows()
	u.drawHeader(now)
	u.drawGrid(now)
	u.drawDetail(now)
	u.drawFooter()
	u.arrange()
}

// wide reports whether there is room for the detail pane's two columns.
func (u *UI) wide() bool { return u.width >= 110 }

func (u *UI) detailHeight() int {
	if u.wide() {
		return 8 // six lines and the border
	}
	return 14
}

func (u *UI) drawHeader(now time.Time) {
	s := u.table.Stats(now)
	parts := []string{
		"[green::b]readais[-::-] " + tview.Escape(u.opts.Version),
		tview.Escape(u.opts.Source),
		fmt.Sprintf("[::b]%d[::-] %s", len(u.rows), plural(len(u.rows), "vessel")),
		fmt.Sprintf("[::b]%s[::-] msgs · %d/min", commas(s.Messages), s.PerMinute),
		fmt.Sprintf("A %s · B %s", commas(s.ChannelA), commas(s.ChannelB)),
	}
	if u.opts.Radio != nil {
		radio := u.opts.Radio()
		parts = append(parts, fmt.Sprintf("noise %.0f/%.0f dBFS", radio.NoiseA, radio.NoiseB))
		if radio.TunerKnown {
			// 1 ppm of the 162 MHz the tuner is set to is 162 Hz.
			parts = append(parts, fmt.Sprintf("tuner %+.1f ppm", radio.TunerError/162))
		}
	}
	if u.opts.Clients != nil {
		if n := u.opts.Clients(); n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, plural(n, "client")))
		}
	}
	u.header.SetText(strings.Join(parts, " [gray]│[-] "))
}

func (u *UI) drawFooter() {
	u.mu.Lock()
	status := u.status
	u.mu.Unlock()
	text := "[gray]↑↓ select · ⏎ details · s sort ([-]" + u.sortBy.String() + "[gray]) · q quit[-]"
	if status != "" {
		text += " [gray]│[-] " + tview.Escape(status)
	}
	u.footer.SetText(text)
}

// column describes one column of the grid.
type column struct {
	title     string
	align     int
	expansion int // share of spare width; 0 means fit the content
	maxWidth  int
	// drop ranks the column for removal when the terminal is too narrow:
	// the highest goes first, and 0 is never removed.
	drop int
	text func(u *UI, v *track.Vessel, now time.Time) string
}

var columns = []column{
	{title: "MMSI", text: func(_ *UI, v *track.Vessel, _ time.Time) string { return fmt.Sprintf("%09d", v.MMSI) }},
	{title: "Name", expansion: 2, maxWidth: 20, text: func(_ *UI, v *track.Vessel, _ time.Time) string { return v.Name }},
	{title: "Type", text: func(_ *UI, v *track.Vessel, _ time.Time) string { return v.TypeName() }},
	{title: "Status", drop: 6, text: func(_ *UI, v *track.Vessel, _ time.Time) string { return v.StatusName() }},
	{title: "Position", drop: 4, text: func(_ *UI, v *track.Vessel, _ time.Time) string {
		if !v.HasPosition {
			return ""
		}
		return track.FormatPosition(v.Lat, v.Lon)
	}},
	{title: "Range", drop: 1, align: tview.AlignRight, text: func(u *UI, v *track.Vessel, _ time.Time) string {
		if nm, brg, ok := u.rangeTo(v); ok {
			return fmt.Sprintf("%.1f nm %-2s", nm, track.CompassPoint(brg))
		}
		return ""
	}},
	{title: "Speed", drop: 3, align: tview.AlignRight, text: func(_ *UI, v *track.Vessel, _ time.Time) string {
		if !v.HasSOG {
			return ""
		}
		return fmt.Sprintf("%.1f kn", v.SOG)
	}},
	{title: "Course", drop: 5, align: tview.AlignRight, text: func(_ *UI, v *track.Vessel, _ time.Time) string {
		// A course is noise when the vessel is not moving.
		if !v.HasCOG || (v.HasSOG && v.SOG < 0.5) {
			return ""
		}
		return fmt.Sprintf("%03.0f° %s", v.COG, track.CompassArrow(v.COG))
	}},
	{title: "Signal", drop: 2, align: tview.AlignRight, text: func(_ *UI, v *track.Vessel, _ time.Time) string {
		if v.Signal == nil {
			return ""
		}
		return fmt.Sprintf("%.0f dB", v.Signal.SNR)
	}},
	{title: "Destination", drop: 7, expansion: 1, maxWidth: 20, text: func(_ *UI, v *track.Vessel, _ time.Time) string { return v.Destination }},
	{title: "Msgs", drop: 8, align: tview.AlignRight, text: func(_ *UI, v *track.Vessel, _ time.Time) string { return commas(v.Messages) }},
	{title: "Seen", align: tview.AlignRight, text: func(_ *UI, v *track.Vessel, now time.Time) string { return age(now.Sub(v.LastSeen)) }},
}

func (u *UI) drawGrid(now time.Time) {
	u.rebuilding = true
	defer func() { u.rebuilding = false }()

	col := 0
	for _, c := range u.visibleColumns(now) {
		u.grid.SetCell(0, col, tview.NewTableCell(c.title).
			SetTextColor(tcell.ColorYellow).SetAttributes(tcell.AttrBold).
			SetAlign(c.align).SetExpansion(c.expansion).SetSelectable(false))
		for i := range u.rows {
			v := &u.rows[i]
			cell := tview.NewTableCell(tview.Escape(c.text(u, v, now))).
				SetAlign(c.align).SetExpansion(c.expansion).SetMaxWidth(c.maxWidth)
			silent := now.Sub(v.LastSeen)
			switch {
			case silent < flashFor:
				cell.SetAttributes(tcell.AttrBold)
			case silent > staleAfter:
				cell.SetTextColor(tcell.ColorGray)
			}
			if c.title == "Type" && silent <= staleAfter {
				cell.SetTextColor(typeColor(v))
			}
			u.grid.SetCell(i+1, col, cell)
		}
		col++
	}
	for u.grid.GetColumnCount() > col {
		u.grid.RemoveColumn(u.grid.GetColumnCount() - 1)
	}
	for u.grid.GetRowCount() > len(u.rows)+1 {
		u.grid.RemoveRow(u.grid.GetRowCount() - 1)
	}

	if len(u.rows) == 0 {
		u.grid.SetCell(1, 0, tview.NewTableCell("").SetSelectable(false))
		u.grid.SetCell(1, 1, tview.NewTableCell("Listening on 161.975 and 162.025 MHz. Nothing heard yet.").
			SetTextColor(tcell.ColorGray).SetSelectable(false))
		return
	}
	// Keep the highlight on the same vessel as rows move around it.
	row := 1
	for i := range u.rows {
		if u.rows[i].MMSI == u.selected {
			row = i + 1
		}
	}
	u.selected = u.rows[row-1].MMSI
	u.grid.Select(row, 0)
}

// visibleColumns returns the columns that fit the terminal, giving up the
// least important ones first.
func (u *UI) visibleColumns(now time.Time) []column {
	type sized struct {
		column
		width int
	}
	var cols []sized
	total := 0
	for _, c := range columns {
		if c.title == "Range" && u.opts.Home == nil || c.title == "Signal" && u.opts.Radio == nil {
			continue
		}
		w := tview.TaggedStringWidth(c.title)
		for i := range u.rows {
			w = max(w, tview.TaggedStringWidth(c.text(u, &u.rows[i], now)))
		}
		if c.maxWidth > 0 {
			w = min(w, c.maxWidth)
		}
		cols = append(cols, sized{c, w})
		total += w + 1 // and the separator
	}
	for total-1 > u.width {
		worst := -1
		for i, c := range cols {
			if c.drop > 0 && (worst < 0 || c.drop > cols[worst].drop) {
				worst = i
			}
		}
		if worst < 0 {
			break
		}
		total -= cols[worst].width + 1
		cols = append(cols[:worst], cols[worst+1:]...)
	}
	out := make([]column, len(cols))
	for i, c := range cols {
		out[i] = c.column
	}
	return out
}

func (u *UI) drawDetail(now time.Time) {
	if !u.showDetail {
		return
	}
	var v *track.Vessel
	for i := range u.rows {
		if u.rows[i].MMSI == u.selected {
			v = &u.rows[i]
		}
	}
	if v == nil {
		u.detail.SetTitle("")
		u.detail.SetText("[gray]No vessel selected.")
		return
	}
	title := v.Name
	if title == "" {
		title = fmt.Sprintf("MMSI %09d", v.MMSI)
	}
	u.detail.SetTitle(" " + tview.Escape(title) + " ")

	var left, right []string
	add := func(side *[]string, label, value string) {
		if value != "" {
			*side = append(*side, fmt.Sprintf("[gray]%-12s[-] %s", label, tview.Escape(value)))
		}
	}
	typeName := v.TypeName()
	if v.ShipType != 0 {
		typeName = fmt.Sprintf("%s (%d)", typeName, v.ShipType)
	}
	add(&left, "MMSI", fmt.Sprintf("%09d", v.MMSI))
	add(&left, "Call sign", v.CallSign)
	if v.IMO != 0 {
		add(&left, "IMO", fmt.Sprint(v.IMO))
	}
	add(&left, "Type", typeName)
	if v.Length > 0 || v.Beam > 0 {
		add(&left, "Size", fmt.Sprintf("%d × %d m", v.Length, v.Beam))
	}
	if v.Draught > 0 {
		add(&left, "Draught", fmt.Sprintf("%.1f m", v.Draught))
	}

	add(&right, "Status", v.StatusName())
	if v.HasPosition {
		pos := track.FormatPosition(v.Lat, v.Lon)
		if nm, brg, ok := u.rangeTo(v); ok {
			pos += fmt.Sprintf("  (%.1f nm, %03.0f° %s)", nm, brg, track.CompassPoint(brg))
		}
		add(&right, "Position", pos)
	}
	var motion []string
	if v.HasSOG {
		motion = append(motion, fmt.Sprintf("%.1f kn", v.SOG))
	}
	if v.HasCOG {
		motion = append(motion, fmt.Sprintf("course %03.0f°", v.COG))
	}
	if v.HasHeading {
		motion = append(motion, fmt.Sprintf("heading %03d°", v.Heading))
	}
	add(&right, "Motion", strings.Join(motion, ", "))
	dest := v.Destination
	if v.HasETA {
		dest = strings.TrimSpace(fmt.Sprintf("%s  ETA %s %d %02d:%02d UTC", dest,
			time.Month(v.ETA.Month).String()[:3], v.ETA.Day, v.ETA.Hour%24, v.ETA.Minute%60))
	}
	add(&right, "Destination", dest)
	if sig := v.Signal; sig != nil {
		add(&right, "Signal", fmt.Sprintf("%.0f dB over noise (%.0f dBFS), %+.0f Hz", sig.SNR, sig.Level, sig.FreqError))
	}
	add(&right, "Heard", fmt.Sprintf("%s msgs over %s, last %s ago (type %d, channel %c)",
		commas(v.Messages), age(v.LastSeen.Sub(v.FirstSeen)), age(now.Sub(v.LastSeen)), v.LastType, v.Channel))

	var sb strings.Builder
	if !u.wide() {
		for _, l := range append(left, right...) {
			sb.WriteString(l)
			sb.WriteByte('\n')
		}
	} else {
		// Two columns side by side. Colour tags take no room on screen,
		// so pad by what is visible.
		for i := 0; i < max(len(left), len(right)); i++ {
			var l, r string
			if i < len(left) {
				l = left[i]
			}
			if i < len(right) {
				r = right[i]
			}
			sb.WriteString(l)
			sb.WriteString(strings.Repeat(" ", max(2, 36-tview.TaggedStringWidth(l))))
			sb.WriteString(r)
			sb.WriteByte('\n')
		}
	}
	u.detail.SetText(sb.String())
}

// rangeTo returns the distance and bearing from the receiver to v, if both
// positions are known.
func (u *UI) rangeTo(v *track.Vessel) (nm, bearing float64, ok bool) {
	if u.opts.Home == nil || !v.HasPosition {
		return 0, 0, false
	}
	nm, bearing = track.RangeBearing(u.opts.Home.Lat, u.opts.Home.Lon, v.Lat, v.Lon)
	return nm, bearing, true
}

// typeColor follows the convention of the popular ship-tracking maps.
func typeColor(v *track.Vessel) tcell.Color {
	switch v.Kind {
	case track.BaseStation, track.NavAid:
		return tcell.ColorGray
	case track.Aircraft:
		return tcell.ColorYellow
	}
	switch {
	case v.ShipType/10 == 7:
		return tcell.ColorGreen
	case v.ShipType/10 == 8:
		return tcell.ColorRed
	case v.ShipType/10 == 6:
		return tcell.ColorBlue
	case v.ShipType == 30:
		return tcell.ColorOrange
	case v.ShipType == 36 || v.ShipType == 37:
		return tcell.ColorFuchsia
	case v.ShipType/10 == 3 || v.ShipType/10 == 5:
		return tcell.ColorAqua
	case v.ShipType/10 == 4:
		return tcell.ColorYellow
	}
	return tcell.ColorDefault
}

type sortMode int

const (
	sortName sortMode = iota
	sortRecent
	sortMessages
	sortRange
	numSortModes
)

func (m sortMode) String() string {
	return [...]string{"name", "last heard", "messages", "range"}[m]
}

func (m sortMode) next(haveHome bool) sortMode {
	m = (m + 1) % numSortModes
	if m == sortRange && !haveHome {
		m = (m + 1) % numSortModes
	}
	return m
}

func (u *UI) sortRows() {
	// The fallback order: named vessels alphabetically, then the rest by
	// MMSI. It is stable from one refresh to the next.
	byName := func(a, b *track.Vessel) bool {
		if (a.Name == "") != (b.Name == "") {
			return a.Name != ""
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.MMSI < b.MMSI
	}
	sort.Slice(u.rows, func(i, j int) bool {
		a, b := &u.rows[i], &u.rows[j]
		switch u.sortBy {
		case sortRecent:
			if !a.LastSeen.Equal(b.LastSeen) {
				return a.LastSeen.After(b.LastSeen)
			}
		case sortMessages:
			if a.Messages != b.Messages {
				return a.Messages > b.Messages
			}
		case sortRange:
			// Nearest first; vessels without a position last.
			ra, _, oka := u.rangeTo(a)
			rb, _, okb := u.rangeTo(b)
			if oka != okb {
				return oka
			}
			if oka && ra != rb {
				return ra < rb
			}
		}
		return byName(a, b)
	})
}

// age formats how long ago something happened, compactly.
func age(d time.Duration) string {
	s := int(d.Seconds())
	switch {
	case s < 0:
		return "0s"
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm%02ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh%02dm", s/3600, s/60%60)
}

// commas writes n with thousands separators.
func commas(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
