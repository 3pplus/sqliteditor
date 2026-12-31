package main

// Layout and rendering.
//
//   ┌ header bar (1 line) ───────────────────────────────────────┐
//   │╭ Tables ──────╮╭ table ───────────────────────────────────╮│
//   ││ list         ││ grid                                     ││
//   │╰──────────────╯╰──────────────────────────────────────────╯│
//   │ status bar (1 line)                                         │
//   │ key hints (1 line)                                          │
//   └─────────────────────────────────────────────────────────────┘
//
// Dialogs are drawn on top of this frame with overlay() from text.go.
// Every line is padded to exactly m.width cells, so the frame never shifts.

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

const (
	chromeLines = 3 // header bar + status bar + key hints
	minSidebar  = 22
	maxSidebar  = 48
	maxColWidth = 32
)

// ---------- geometry (shared with update.go) ----------

func (m model) bodyHeight() int { return maxInt(6, m.height-chromeLines) }

func (m model) sidebarWidth() int {
	w := len("Tables") + 6
	for _, t := range m.tables {
		if t.child() && m.hideChildren {
			continue
		}
		tw := width(t.Display()) + width(formatCount(t)) + width(t.tag()) + 6
		w = maxInt(w, tw)
	}
	w = clamp(w, minSidebar, minInt(maxSidebar, maxInt(minSidebar, m.width*2/5)))
	return minInt(w, maxInt(10, m.width-20)) // the grid needs 20 cells
}

func (m model) gridWidth() int { return maxInt(20, m.width-m.sidebarWidth()) }

// filterLines is the number of lines the table filter takes in the sidebar.
func (m model) filterLines() int {
	if m.filtering || m.filterInput.Value() != "" {
		return 2
	}
	return 0
}

func (m model) tableListRows() int {
	return maxInt(1, m.bodyHeight()-2-m.filterLines())
}

// visibleRows is the number of data rows that fit in the grid pane
// (pane height minus two border lines, the header line and its rule).
func (m model) visibleRows() int { return maxInt(1, m.bodyHeight()-4) }

// availWidth is the usable width inside the grid pane borders.
func (m model) availWidth() int { return maxInt(10, m.gridWidth()-2) }

func (m model) colWidths() []int {
	widths := make([]int, len(m.cols))
	for i, c := range m.cols {
		widths[i] = width(clean(c.Name)) + width(m.headerMarks(c))
	}
	for _, row := range m.rows {
		for i, v := range row.Cells {
			if l := width(clean(v.text())); l > widths[i] {
				widths[i] = l
			}
		}
	}
	for i := range widths {
		widths[i] = clamp(widths[i], 3, maxColWidth)
	}
	return widths
}

// Each grid column takes its width plus one space of padding on each side;
// columns are separated by one separator character.
func visibleCols(widths []int, off, avail int) []int {
	var vis []int
	used := 0
	for i := off; i < len(widths); i++ {
		need := widths[i] + 2
		if len(vis) > 0 {
			need++
		}
		if len(vis) > 0 && used+need > avail {
			break
		}
		used += need
		vis = append(vis, i)
	}
	return vis
}

func (m *model) fixScroll() {
	vr := m.visibleRows()
	if m.rowCur < m.rowOff {
		m.rowOff = m.rowCur
	}
	if m.rowCur >= m.rowOff+vr {
		m.rowOff = m.rowCur - vr + 1
	}
	m.rowOff = clamp(m.rowOff, 0, maxInt(0, len(m.rows)-vr))

	if len(m.cols) == 0 {
		return
	}
	if m.colCur < m.colOff {
		m.colOff = m.colCur
	}
	widths := m.colWidths()
	for m.colOff < m.colCur {
		vis := visibleCols(widths, m.colOff, m.availWidth())
		if len(vis) > 0 && m.colCur <= vis[len(vis)-1] {
			break
		}
		m.colOff++
	}
}

func (m *model) fixTableScroll() {
	n := len(m.visibleTables())
	rows := m.tableListRows()
	m.tableCursor = clamp(m.tableCursor, 0, maxInt(0, n-1))
	if m.tableCursor < m.tableOff {
		m.tableOff = m.tableCursor
	}
	if m.tableCursor >= m.tableOff+rows {
		m.tableOff = m.tableCursor - rows + 1
	}
	m.tableOff = clamp(m.tableOff, 0, maxInt(0, n-rows))
}

// ---------- frame ----------

func (m model) View() string {
	if m.err != nil {
		return st.err.Render("Error: " + m.err.Error())
	}
	if m.width == 0 || m.height == 0 {
		return "Starting..."
	}
	if m.width < 40 || m.height < 10 {
		return st.warn.Render(fmt.Sprintf("Terminal too small (%dx%d). Need at least 40x10.", m.width, m.height))
	}

	left := m.viewTablePane()
	right := m.viewGridPane()
	body := lipgloss.JoinHorizontal(lipgloss.Top, left, right)

	frame := strings.Join([]string{
		m.viewHeaderBar(),
		body,
		m.viewStatusBar(),
		m.viewKeyHints(),
	}, "\n")

	if m.dialog == dlgNone {
		return frame
	}
	dlg := m.viewDialog()
	dw, dh := lipgloss.Width(dlg), lipgloss.Height(dlg)
	x := maxInt(0, (m.width-dw)/2)
	y := maxInt(0, (m.height-dh)/2)
	return overlay(frame, dlg, x, y, m.width)
}

func (m model) viewHeaderBar() string {
	left := st.badge.Render(" sqliteditor " + version + " ")
	parts := []string{}
	if m.dbName != "" {
		parts = append(parts, st.barText.Bold(true).Render(clean(m.dbName)))
		n := 0
		for _, t := range m.tables {
			if !t.child() {
				n++
			}
		}
		info := []string{m.dbSize, fmt.Sprintf("%d tables/views", n)}
		if m.sqliteVersion != "" {
			info = append(info, "SQLite "+m.sqliteVersion)
		}
		parts = append(parts, st.bar.Render(strings.Join(info, " "+gl.Dot+" ")))
	}
	mid := st.bar.Render(" ") + strings.Join(parts, st.bar.Render("  "))
	right := st.bar.Render(st.pal.Name + " ")
	if m.readonly {
		// On the right and before the theme name, so a long file name
		// does not push it out.
		right = st.warn.Background(lipgloss.Color(st.pal.BarBg)).Render(" READ-ONLY") + st.bar.Render("  ") + right
	}
	gap := m.width - width(left) - width(mid) - width(right)
	if gap < 1 {
		room := maxInt(0, m.width-width(left)-width(right))
		return padLine(left+padLine(mid, room)+right, m.width)
	}
	return left + mid + st.bar.Render(strings.Repeat(" ", gap)) + right
}

func (m model) mode() string {
	switch m.dialog {
	case dlgEdit:
		return "EDIT"
	case dlgInsert:
		return "ADD ROW"
	case dlgConfirm:
		return "DELETE"
	case dlgSearch:
		return "SEARCH"
	case dlgHelp:
		return "HELP"
	case dlgDDL:
		return "DDL"
	case dlgStats:
		return "STATISTICS"
	case dlgExport:
		return "EXPORT"
	case dlgSave:
		return "SAVE"
	case dlgMultiline:
		return "EDIT"
	case dlgBlob:
		return "BLOB"
	case dlgNewTable:
		return "NEW TABLE"
	case dlgNewIndex:
		return "NEW INDEX"
	case dlgSQL:
		return "SQL"
	case dlgDrop:
		return "DELETE"
	}
	if m.focus == focusTables {
		if m.filtering {
			return "FILTER"
		}
		return "TABLES"
	}
	return "DATA"
}

func (m model) viewStatusBar() string {
	badge := st.badge.Render(" " + m.mode() + " ")

	var info []string
	if m.focus == focusTables {
		if t, ok := m.cursorTable(); ok {
			info = append(info, t.Display())
			if !t.child() {
				info = append(info, formatCount(t)+" rows")
			}
			if t.Size != "" {
				info = append(info, t.Size)
			}
			if t.Kind != kindTable {
				info = append(info, t.description())
			}
		}
	} else if m.loaded {
		if len(m.rows) > 0 {
			info = append(info, fmt.Sprintf("row %s/%s", groupInt(int64(m.page*pageSize+m.rowCur+1)), groupInt(int64(m.total))))
		} else {
			info = append(info, "no rows")
		}
		if len(m.cols) > 0 {
			c := m.cols[m.colCur]
			info = append(info, fmt.Sprintf("col %s (%s)", clean(c.Name), c.typeDisplay()))
			if len(m.rows) > 0 {
				info = append(info, "value "+m.rows[m.rowCur].Cells[m.colCur].Class)
			}
		}
		info = append(info, fmt.Sprintf("page %d/%d", m.page+1, m.totalPages()))
		if m.search != "" {
			info = append(info, fmt.Sprintf("search %q", m.search))
		}
		if r := m.readOnlyReason(); r != "" {
			info = append(info, r)
		}
	}
	mid := st.bar.Render(" " + strings.Join(info, " "+gl.Dot+" ") + " ")

	msg := m.status
	if m.loading && msg == "" {
		msg = "Loading..."
	}
	msgStyle := st.barText
	switch m.statusKind {
	case stOk:
		msgStyle = st.ok.Background(lipgloss.Color(st.pal.BarBg))
	case stErr:
		msgStyle = st.err.Background(lipgloss.Color(st.pal.BarBg))
	}
	// The message has priority: the info text is shortened first.
	right := ""
	if msg != "" {
		msgW := minInt(width(clean(msg)), maxInt(10, m.width-width(badge)-2))
		right = msgStyle.Render(fit(clean(msg), msgW) + " ")
	}
	room := m.width - width(badge) - width(right)
	if a := m.sort.arrow(m.sort.Column); a != "" && m.focus == focusGrid && m.loaded {
		// The header shows the sort too, so it must not displace other
		// information; it helps when the sorted column is scrolled away.
		s := gl.Dot + " sort " + clean(m.sort.Column) + " " + a + " "
		if width(mid)+width(s) <= room {
			mid += st.bar.Render(s)
		}
	}
	if width(mid) > room {
		plain := " " + strings.Join(info, " "+gl.Dot+" ") + " "
		mid = st.bar.Render(fit(plain, maxInt(0, room-1)) + " ")
		if room <= 1 {
			mid = ""
		}
	}
	gap := m.width - width(badge) - width(mid) - width(right)
	return padLine(badge+mid+st.bar.Render(strings.Repeat(" ", maxInt(0, gap)))+right, m.width)
}

// keyHints renders "key desc" pairs separated by two spaces.
func keyHints(pairs ...string) string {
	var parts []string
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, st.helpKey.Render(pairs[i])+" "+st.helpDesc.Render(pairs[i+1]))
	}
	return " " + strings.Join(parts, "  ")
}

func (m model) viewKeyHints() string {
	var s string
	switch {
	case m.dialog != dlgNone:
		s = "" // dialogs show their own keys
	case m.focus == focusTables && m.filtering:
		s = keyHints("type", "filter", gl.ArrowsUD, "move", "enter", "done", "esc", "clear")
	case m.focus == focusTables && m.readonly:
		s = keyHints(gl.ArrowsUD, "move", "enter", "open", "/", "filter", "?", "help", "D", "DDL", "p", "statistics", "tab", "data", "o", "indexes/triggers", "r", "refresh", "q", "quit")
	case m.focus == focusTables:
		s = keyHints("enter", "open", "?", "help", "n", "new table", "v", "view", "i", "index", "t", "trigger", "e", "edit", "x", "delete", "/", "filter", "D", "DDL", "p", "statistics", "o", "hide", "q", "quit")
	case m.readOnlyReason() != "":
		s = keyHints(gl.Arrows, "move", "/", "search", "s", "sort", "?", "help", "< >", "page", "w", "CSV", "D", "DDL", "p", "statistics",
			"tab", "tables", "z", "zebra", "q", "quit")
	default:
		s = keyHints(gl.Arrows, "move", "enter", "edit", "a", "add", "x", "delete", "s", "sort", "/", "search", "?", "help", "< >", "page",
			"w", "CSV", "D", "DDL", "p", "statistics", "tab", "tables", "q", "quit")
	}
	return padLine(s, m.width)
}

// ---------- panes ----------

// box draws a rounded pane of exactly w x h cells around content lines.
// title is drawn into the top border, footer into the bottom border.
func box(title, footer string, lines []string, w, h int, focused bool) string {
	bs := st.border
	ts := st.muted
	if focused {
		bs = st.focusBorder
		ts = st.accent
	}
	iw := w - 2
	var out []string

	top := bs.Render(gl.TL + gl.H)
	if title != "" {
		t := " " + fit(title, minInt(width(title), maxInt(0, iw-4))) + " "
		top += ts.Render(t)
	}
	top += bs.Render(strings.Repeat(gl.H, maxInt(0, w-width(top)-1)) + gl.TR)
	out = append(out, top)

	for i := 0; i < h-2; i++ {
		l := ""
		if i < len(lines) {
			l = lines[i]
		}
		out = append(out, bs.Render(gl.V)+padLine(l, iw)+bs.Render(gl.V))
	}

	bot := bs.Render(gl.BL)
	if footer != "" {
		f := " " + fit(footer, minInt(width(footer), maxInt(0, iw-4))) + " "
		fill := maxInt(0, iw-width(f)-1)
		bot += bs.Render(strings.Repeat(gl.H, fill)) + st.muted.Render(f) + bs.Render(gl.H)
	} else {
		bot += bs.Render(strings.Repeat(gl.H, iw))
	}
	bot += bs.Render(gl.BR)
	out = append(out, bot)
	return strings.Join(out, "\n")
}

func (m model) viewTablePane() string {
	w, h := m.sidebarWidth(), m.bodyHeight()
	iw := w - 2
	focused := m.focus == focusTables && m.dialog == dlgNone
	var lines []string

	if m.filterLines() > 0 {
		fi := m.filterInput
		sizeInput(&fi, iw-4)
		prompt := st.muted.Render(" / ")
		if m.filtering {
			prompt = st.accent.Render(" / ")
		}
		lines = append(lines, prompt+fi.View())
		lines = append(lines, st.border.Render(strings.Repeat(gl.H, iw)))
	}

	vis := m.visibleTables()
	rows := m.tableListRows()
	end := minInt(len(vis), m.tableOff+rows)
	for i := m.tableOff; i < end; i++ {
		t := m.tables[vis[i]]
		count := formatCount(t)
		tag := t.tag()
		nameW := iw - 2 - width(count) - 1 - width(tag)
		lead := ""
		if t.child() {
			lead, tag = "  "+tag, ""
			nameW = iw - 3 - width(lead)
		}
		name := t.Display()
		if width(name) > nameW {
			name = fit(name, nameW)
		}
		isCur := i == m.tableCursor
		isOpen := m.loaded && t.same(m.cur)

		base := st.row
		if isCur && focused {
			base = st.rowSel
		} else if isCur {
			base = st.zebra
		}
		relSt := base
		if isOpen {
			relSt = relSt.Foreground(lipgloss.Color(st.pal.Accent))
		}
		if isCur && focused {
			relSt = relSt.Bold(true)
		}
		countSt := base.Foreground(lipgloss.Color(st.pal.Muted))

		pad := maxInt(0, nameW-width(name))
		line := base.Render(" ") + countSt.Render(lead) + relSt.Render(name) +
			countSt.Render(tag) + base.Render(strings.Repeat(" ", pad+1)) + countSt.Render(count) + base.Render(" ")
		lines = append(lines, padLine(line, iw))
	}
	if len(vis) == 0 {
		msg := "no tables"
		if m.filterInput.Value() != "" {
			msg = "no match"
		}
		if m.db == nil {
			msg = "opening..."
		}
		lines = append(lines, st.muted.Render(" "+msg))
	}

	footer := ""
	if len(vis) > rows {
		footer = fmt.Sprintf("%d/%d", m.tableCursor+1, len(vis))
	}
	return box("Tables", footer, lines, w, h, focused)
}

func (m model) viewGridPane() string {
	w, h := m.gridWidth(), m.bodyHeight()
	iw := w - 2
	focused := m.focus == focusGrid && m.dialog == dlgNone

	if !m.loaded {
		hint := []string{"", st.muted.Render("  Select a table on the left and press Enter.")}
		if m.loading {
			hint = []string{"", st.muted.Render("  Loading...")}
		}
		return box("Data", "", hint, w, h, focused)
	}

	title := m.cur.Display()
	if m.search != "" {
		title += fmt.Sprintf("  search %q", m.search)
	}
	var lines []string

	if len(m.cols) == 0 {
		lines = append(lines, st.muted.Render(" (table has no columns)"))
		return box(title, "", lines, w, h, focused)
	}
	widths := m.colWidths()
	vis := visibleCols(widths, m.colOff, m.availWidth())

	// header
	var hdr, rule []string
	for _, ci := range vis {
		c := m.cols[ci]
		// The current column's name is underlined (text only, not the
		// padding), so the column is visible even when the cursor row is
		// scrolled out of view.
		label := m.headerLabel(c, widths[ci])
		pad := strings.Repeat(" ", widths[ci]-width(label))
		hs := st.header
		if ci == m.colCur && focused {
			hs = hs.Underline(true)
		}
		cell := hs.Render(label) + pad
		if c.Numeric {
			cell = pad + hs.Render(label)
		}
		hdr = append(hdr, " "+cell+" ")
		rule = append(rule, strings.Repeat(gl.H, widths[ci]+2))
	}
	lines = append(lines, strings.Join(hdr, st.border.Render(gl.ColSep)))
	ruleLine := strings.Join(rule, gl.Cross)
	ruleLine += strings.Repeat(gl.H, maxInt(0, iw-width(ruleLine)))
	lines = append(lines, st.border.Render(ruleLine))

	// rows
	end := minInt(len(m.rows), m.rowOff+m.visibleRows())
	for i := m.rowOff; i < end; i++ {
		lines = append(lines, m.renderRow(i, vis, widths, iw, focused))
	}
	if len(m.rows) == 0 {
		msg := " (no rows)"
		if m.search != "" {
			msg = " (no rows match the search)"
		}
		lines = append(lines, st.muted.Render(msg))
	}

	// footer: column position and hidden columns
	footer := ""
	if len(vis) > 0 {
		hiddenL := vis[0]
		hiddenR := len(m.cols) - 1 - vis[len(vis)-1]
		if hiddenL > 0 || hiddenR > 0 {
			footer = fmt.Sprintf("cols %d-%d of %d", vis[0]+1, vis[len(vis)-1]+1, len(m.cols))
		}
	}
	return box(title, footer, lines, w, h, focused)
}

func (m model) renderRow(i int, vis, widths []int, iw int, focused bool) string {
	base := st.row
	switch {
	case i == m.rowCur:
		base = st.rowSel
	case m.zebra && i%2 == 1:
		base = st.zebra
	}
	sep := base.Foreground(lipgloss.Color(st.pal.Border)).Render(gl.ColSep)

	var b strings.Builder
	for k, ci := range vis {
		if k > 0 {
			b.WriteString(sep)
		}
		v := m.rows[i].Cells[ci]
		txt := clean(v.text())
		if v.number() {
			txt = fitRight(txt, widths[ci])
		} else {
			txt = fit(txt, widths[ci])
		}
		cs := base
		switch {
		case v.null():
			cs = cs.Foreground(lipgloss.Color(st.pal.Null)).Italic(true)
		case v.blob():
			cs = cs.Foreground(lipgloss.Color(st.pal.Muted))
		}
		if i == m.rowCur && ci == m.colCur {
			if focused {
				cs = st.cellSel
			} else {
				cs = base.Bold(true)
			}
		}
		b.WriteString(cs.Render(" " + txt + " "))
	}
	line := b.String()
	if pad := iw - width(line); pad > 0 {
		line += base.Render(strings.Repeat(" ", pad))
	}
	return padLine(line, iw)
}

// ---------- dialogs ----------

// dialogBox draws a dialog frame with a title in the top border and the key
// hints in the bottom border.
func dialogBox(title, hints string, body []string, w int, bs lipgloss.Style) string {
	iw := w - 2
	var out []string
	t := " " + fit(title, minInt(width(title), maxInt(0, iw-4))) + " "
	out = append(out, bs.Render(gl.TL+gl.H)+bs.Bold(true).Render(t)+bs.Render(strings.Repeat(gl.H, maxInt(0, iw-1-width(t)))+gl.TR))
	out = append(out, bs.Render(gl.V)+strings.Repeat(" ", iw)+bs.Render(gl.V))
	for _, l := range body {
		out = append(out, bs.Render(gl.V)+padLine(" "+l, iw)+bs.Render(gl.V))
	}
	out = append(out, bs.Render(gl.V)+strings.Repeat(" ", iw)+bs.Render(gl.V))
	if hints != "" {
		out = append(out, bs.Render(gl.V)+padLine(hints, iw)+bs.Render(gl.V))
	}
	out = append(out, bs.Render(gl.BL+strings.Repeat(gl.H, iw)+gl.BR))
	return strings.Join(out, "\n")
}

func (m model) dialogWidth(want int) int {
	return clamp(want, 30, maxInt(30, m.width-4))
}

func (m model) viewDialog() string {
	switch m.dialog {
	case dlgEdit:
		return m.viewEdit()
	case dlgInsert:
		return m.viewInsert()
	case dlgConfirm:
		return m.viewConfirm()
	case dlgSearch:
		return m.viewSearch()
	case dlgHelp:
		return m.viewHelp()
	case dlgDDL:
		return m.viewDDL()
	case dlgStats:
		return m.viewStats()
	case dlgExport:
		return m.viewExport()
	case dlgSave:
		return m.viewSave()
	case dlgMultiline:
		return m.viewMultiline()
	case dlgBlob:
		return m.viewBlob()
	case dlgNewTable:
		return m.viewNewTable()
	case dlgNewIndex:
		return m.viewNewIndex()
	case dlgSQL:
		return m.viewSQL()
	case dlgDrop:
		return m.viewDrop()
	}
	return ""
}

// sizeInput sets the width of the copy that is drawn. The input itself has no
// width, so the copy must scroll to the cursor for a long value.
func sizeInput(ti *textinput.Model, w int) {
	p := ti.Position()
	ti.Width = maxInt(1, w)
	ti.CursorEnd() // without this step the old visible part, the whole value, stays
	ti.SetCursor(p)
}

// inputLine renders a text input view behind an accent prompt.
func inputLine(view string, w int) string {
	return st.accent.Render(gl.Prompt+" ") + padLine(view, w-2)
}

// rowDescription names the row in the edit dialog: primary key, or rowid.
func (m model) rowDescription() string {
	r := m.rows[m.rowCur]
	var parts []string
	for _, p := range m.pk {
		for i, c := range m.cols {
			if c.Name == p {
				parts = append(parts, clean(p)+"="+clean(r.Cells[i].text()))
			}
		}
	}
	if len(parts) == 0 && r.HasRowid {
		return fmt.Sprintf("rowid=%d", r.Rowid)
	}
	return strings.Join(parts, ", ")
}

// dialogError wraps the last error message to at most four lines.
func (m model) dialogError(w int) []string {
	lines := strings.Split(ansi.Wrap(clean(m.status), w, ""), "\n")
	if len(lines) > 4 {
		lines = lines[:4]
		lines[3] = fit(lines[3], w-1) + gl.Ellipsis
	}
	for i := range lines {
		lines[i] = st.err.Render(lines[i])
	}
	return lines
}

func (m model) viewEdit() string {
	w := m.dialogWidth(72)
	iw := w - 4
	c := m.cols[m.colCur]
	ti := m.input
	sizeInput(&ti, iw-3)
	body := []string{
		st.muted.Render("Column  ") + st.text.Bold(true).Render(clean(c.Name)) + st.muted.Render("  "+c.typeDisplay()+", value is "+m.rows[m.rowCur].Cells[m.colCur].Class),
		st.muted.Render("Row     ") + st.text.Render(fit(m.rowDescription(), iw-8)),
		"",
		inputLine(ti.View(), iw),
	}
	if m.statusKind == stErr && m.status != "" {
		body = append(body, "")
		body = append(body, m.dialogError(iw)...)
	}
	hints := keyHints("enter", "save", "ctrl+n", "NULL", "esc", "cancel")
	return dialogBox("Edit "+m.cur.Display(), hints, body, w, st.dialogB)
}

func (m model) viewSearch() string {
	w := m.dialogWidth(64)
	iw := w - 4
	ti := m.searchInput
	sizeInput(&ti, iw-3)
	body := []string{
		st.muted.Render("Case-insensitive substring match across all columns."),
		"",
		inputLine(ti.View(), iw),
	}
	hints := keyHints("enter", "search (empty clears)", "esc", "cancel")
	return dialogBox("Search "+m.cur.Display(), hints, body, w, st.dialogB)
}

func (m model) viewInsert() string {
	w := m.dialogWidth(80)
	iw := w - 4
	var body []string
	if len(m.form) == 0 {
		body = append(body, st.muted.Render("No column can be filled in here; a row with default values will be inserted."))
	}

	labW := 0
	for _, ci := range m.formCols {
		labW = maxInt(labW, width(clean(m.cols[ci].Name)))
	}
	labW = minInt(labW, 24)
	typeW := 0
	for _, ci := range m.formCols {
		typeW = maxInt(typeW, width(m.cols[ci].typeDisplay()))
	}
	typeW = minInt(typeW, 12)
	inW := maxInt(8, iw-labW-typeW-6)

	// Scroll the field list when it does not fit on screen.
	maxFields := maxInt(3, m.height-12)
	start := 0
	if m.formIdx >= maxFields {
		start = m.formIdx - maxFields + 1
	}
	end := minInt(len(m.form), start+maxFields)
	if start > 0 {
		body = append(body, st.muted.Render(fmt.Sprintf("%s %d more", gl.Up, start)))
	}
	for i := start; i < end; i++ {
		c := m.cols[m.formCols[i]]
		lab := fit(clean(c.Name), labW)
		typ := fit(c.typeDisplay(), typeW)
		ti := m.form[i]
		sizeInput(&ti, inW-1)
		var labS string
		if i == m.formIdx {
			labS = st.accent.Render(lab)
		} else {
			labS = st.text.Render(lab)
		}
		body = append(body, labS+"  "+st.muted.Render(typ)+"  "+inputLine(ti.View(), inW+2))
	}
	if end < len(m.form) {
		body = append(body, st.muted.Render(fmt.Sprintf("%s %d more", gl.Down, len(m.form)-end)))
	}
	body = append(body, "", st.muted.Render("Empty fields get the column default or NULL. BLOB columns are not listed."))
	if m.statusKind == stErr && m.status != "" {
		body = append(body, m.dialogError(iw)...)
	}
	hints := keyHints("tab", "next", "shift+tab", "previous", "ctrl+s", "insert", "esc", "cancel")
	return dialogBox("Add row to "+m.cur.Display(), hints, body, w, st.dialogB)
}

func (m model) viewConfirm() string {
	w := m.dialogWidth(72)
	iw := w - 4
	labW := 0
	for _, c := range m.cols {
		labW = maxInt(labW, width(clean(c.Name)))
	}
	labW = minInt(labW, 24)

	var body []string
	maxLines := maxInt(3, m.height-12)
	for i, c := range m.cols {
		if i >= maxLines {
			body = append(body, st.muted.Render(fmt.Sprintf("%s %d more columns", gl.Ellipsis, len(m.cols)-i)))
			break
		}
		v := m.rows[m.rowCur].Cells[i]
		vs := st.text
		if v.null() {
			vs = st.null
		}
		body = append(body, st.muted.Render(fit(clean(c.Name), labW))+"  "+vs.Render(fit(clean(v.text()), iw-labW-2)))
	}
	if m.statusKind == stErr && m.status != "" {
		body = append(body, "")
		body = append(body, m.dialogError(iw)...)
	}
	body = append(body, "", st.err.Render("Delete this row permanently?"))
	hints := keyHints("y", "delete", "n/esc", "cancel")
	return dialogBox("Delete row from "+m.cur.Display(), hints, body, w, st.err)
}

func (m model) helpRows() int { return maxInt(1, m.height-6) }

func (m model) helpLines() []string {
	k := func(key, desc string) string {
		return st.helpKey.Render(fit(key, 16)) + st.text.Render(desc)
	}
	h := func(s string) string { return st.accent.Render(s) }
	return []string{
		h("Keys"),
		k("tab", "switch between table list and data"),
		k("c", "toggle dark / light theme"),
		k("z", "toggle zebra striping"),
		k("?", "this help"),
		k("q / ctrl+c", "quit"),
		k(gl.ArrowsUD+" j k", "move"),
		k("enter l", "open table or view, show index or trigger"),
		k("/", "filter tables (esc clears)"),
		k("r", "refresh counts and sizes"),
		k("n / v", "new table / new view"),
		k("i / t", "new index / trigger on the selected table"),
		k("e", "edit view, index or trigger"),
		k("x", "delete view, index or trigger"),
		k("o", "hide or show indexes and triggers"),
		k("d D", "show DDL of the entry under the cursor"),
		k("p", "statistics of the entry and the database"),
		k(gl.Arrows+" h j k l", "move cell cursor"),
		k("g G / 0 $", "first/last row, first/last column"),
		k("pgup pgdn", "one screen up/down"),
		k("< > , .", "previous / next page (100 rows)"),
		k("enter e", "edit cell, or save / replace a BLOB"),
		k("E", "edit text in the multi-line editor"),
		k("ctrl+n", "set NULL (in the edit dialogs)"),
		k("a / x", "add row / delete row"),
		k("/", "search all columns"),
		k("s", "sort by column: up, down, default"),
		k("w", "export all matching rows to a CSV file"),
		k("r", "reload page"),
		k("d D", "show DDL (w saves it to a file)"),
		k("p", "statistics of the table and the database"),
		k("esc", "clear search, then back to tables"),
		"--------",
		h("SPDX-License-Identifier: BSD-2-Clause"),
		h("(c) javor.evstatiev@3pplus.at"),
	}
}

func (m model) viewHelp() string {
	body, hints := m.helpLines(), keyHints("esc", "close")
	if n := m.helpRows(); len(body) > n {
		top := clamp(m.helpRow, 0, len(body)-n)
		body = body[top : top+n]
		hints = keyHints(gl.ArrowsUD, "scroll", "esc", "close")
	}
	return dialogBox("Help/About", hints, body, m.dialogWidth(66), st.dialogB)
}

// ---------- DDL dialog ----------

// DDL dialog geometry: almost full screen. dialogBox adds 5 lines (border,
// blank, blank, hints, border); one more line shows the position/status.
func (m model) ddlDialogWidth() int { return maxInt(30, m.width-6) }
func (m model) ddlViewRows() int    { return maxInt(1, m.height-4-6) }
func (m model) ddlViewCols() int    { return maxInt(10, m.ddlDialogWidth()-4) }

func (m model) ddlMaxWidth() int {
	w := 0
	for _, l := range m.ddlLines {
		w = maxInt(w, width(expandTabs(l)))
	}
	return w
}

func expandTabs(s string) string { return strings.ReplaceAll(s, "\t", "    ") }

func (m model) viewDDL() string {
	w := m.ddlDialogWidth()
	cols := m.ddlViewCols()
	rows := m.ddlViewRows()

	// The state is carried over lines, so a multi-line comment or
	// literal is coloured correctly even when scrolled into the middle.
	state := hlNone
	for i := 0; i < m.ddlRow && i < len(m.ddlLines); i++ {
		_, state = highlightSQL(expandTabs(m.ddlLines[i]), state)
	}
	var body []string
	end := minInt(len(m.ddlLines), m.ddlRow+rows)
	for i := m.ddlRow; i < end; i++ {
		var hl string
		hl, state = highlightSQL(clean(expandTabs(m.ddlLines[i])), state)
		if m.ddlCol > 0 {
			hl = ansi.Cut(hl, m.ddlCol, m.ddlCol+cols)
		} else {
			hl = ansi.Truncate(hl, cols, "")
		}
		body = append(body, hl)
	}
	for len(body) < rows {
		body = append(body, "")
	}

	// Position line, or the status message (for example the saved path).
	pos := fmt.Sprintf("lines %d-%d of %d", m.ddlRow+1, end, len(m.ddlLines))
	if mw := m.ddlMaxWidth(); mw > cols {
		pos += fmt.Sprintf("  %s  col %d of %d", gl.Dot, m.ddlCol+1, mw)
	}
	status := st.muted.Render(pos)
	switch {
	case m.status != "" && m.statusKind == stOk:
		status = st.ok.Render(fit(clean(m.status), cols))
	case m.status != "" && m.statusKind == stErr:
		status = st.err.Render(fit(clean(m.status), cols))
	}
	body = append(body, status)

	hints := keyHints(gl.ArrowsUD, "scroll", "pgup pgdn", "page", "g G", "top/end", gl.ArrowsLR, "sideways", "w", "save", "esc", "close")
	return dialogBox("DDL "+m.ddlRef.Display(), hints, body, w, st.dialogB)
}

func (m model) viewSave() string {
	w := m.dialogWidth(maxInt(72, minInt(m.width-4, width(m.saveInput.Value())+8)))
	iw := w - 4
	ti := m.saveInput
	sizeInput(&ti, iw-3)
	body := []string{
		st.muted.Render("Save the DDL of ") + st.text.Bold(true).Render(m.ddlRef.Display()) + st.muted.Render(" to:"),
		"",
		inputLine(ti.View(), iw),
	}
	hints := keyHints("enter", "save", "esc", "back")
	if m.saveConfirm {
		body = append(body, "", st.warn.Render("The file exists. Overwrite it? (y/n)"))
		hints = keyHints("y", "overwrite", "n/esc", "change name")
	} else if m.statusKind == stErr && m.status != "" {
		body = append(body, "")
		body = append(body, m.dialogError(iw)...)
	}
	return dialogBox("Save DDL", hints, body, w, st.dialogB)
}

// sqlKeywords are coloured in the DDL view. SQLite stores the statements as
// their author typed them, so the case is ignored. Words that are common
// column names (data, row, first, key alone and so on) are left out.
var sqlKeywords = map[string]bool{}

func init() {
	for _, k := range strings.Fields(`CREATE TABLE VIRTUAL TEMP VIEW INDEX UNIQUE ON USING
		PRIMARY KEY FOREIGN REFERENCES CHECK CONSTRAINT DEFAULT NOT NULL IF EXISTS
		GENERATED ALWAYS BY AS STORED COLLATE WITHOUT ROWID STRICT AUTOINCREMENT
		VALUES FROM TO IN WITH RECURSIVE TRIGGER BEFORE AFTER INSTEAD OF FOR EACH
		INSERT INTO UPDATE DELETE OR BEGIN END WHEN IS SELECT WHERE AND JOIN LEFT
		RIGHT INNER OUTER FULL CROSS NATURAL GROUP ORDER HAVING LIMIT OFFSET UNION
		ALL INTERSECT EXCEPT DISTINCT CASE THEN ELSE CASCADE RESTRICT SET
		DEFERRABLE INITIALLY DEFERRED IMMEDIATE ASC DESC LIKE GLOB BETWEEN CAST
		OVER PARTITION CONFLICT REPLACE IGNORE ABORT ROLLBACK RAISE RETURNING
		CURRENT_DATE CURRENT_TIMESTAMP CURRENT_TIME`) {
		sqlKeywords[k] = true
	}
}

// hlState is what a line starts or ends inside of.
type hlState int

const (
	hlNone    hlState = iota
	hlLiteral         // '...'
	hlComment         // /* ... */
)

// highlightSQL colours one line: keywords in the accent colour, '...'
// literals in the ok colour, comments muted. It takes the state at the start
// of the line and returns the state at its end.
func highlightSQL(line string, state hlState) (string, hlState) {
	var b strings.Builder
	// rest is the unprocessed part; take colours its first n bytes.
	rest := line
	take := func(n int, style lipgloss.Style) {
		b.WriteString(style.Render(rest[:n]))
		rest = rest[n:]
	}
	// upTo is the length up to and including the next end marker, or
	// everything when the marker is not on this line.
	upTo := func(from int, end string) (int, bool) {
		if i := strings.Index(rest[from:], end); i >= 0 {
			return from + i + len(end), true
		}
		return len(rest), false
	}
	for rest != "" {
		switch {
		case state == hlLiteral:
			// '' inside a literal ends it and starts the next one, which
			// gives the same colours.
			n, done := upTo(0, "'")
			take(n, st.ok)
			if done {
				state = hlNone
			}
		case state == hlComment:
			n, done := upTo(0, "*/")
			take(n, st.muted)
			if done {
				state = hlNone
			}
		case rest[0] == '\'':
			take(1, st.ok)
			state = hlLiteral
		case strings.HasPrefix(rest, "/*"):
			take(2, st.muted)
			state = hlComment
		case strings.HasPrefix(rest, "--"):
			take(len(rest), st.muted)
		case rest[0] == '"' || rest[0] == '`':
			n, _ := upTo(1, rest[:1])
			take(n, st.text)
		case rest[0] == '[':
			n, _ := upTo(1, "]")
			take(n, st.text)
		default:
			n := strings.IndexFunc(rest, func(r rune) bool { return !isWordRune(r) })
			if n < 0 {
				n = len(rest)
			}
			if n == 0 {
				_, n = utf8.DecodeRuneInString(rest)
				take(n, st.text)
			} else if sqlKeywords[strings.ToUpper(rest[:n])] {
				take(n, st.accent)
			} else {
				take(n, st.text)
			}
		}
	}
	return b.String(), state
}

func isWordRune(r rune) bool {
	return r == '_' || r >= 0x80 || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}
