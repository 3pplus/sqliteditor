package main

// Key handling and state changes.
//
// Input routing, in order:
//   1. Ctrl+C always quits.
//   2. An open dialog receives all keys.
//   3. The table filter, while being typed, receives all keys except
//      navigation keys.
//   4. Global keys (q, ?, Tab, c, z, d, D).
//   5. The focused pane.
//
// Only one database command runs at a time; m.loading guards this.

import (
	"strings"
	"unicode"

	"github.com/atotto/clipboard"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.fixScroll()
		m.fixTableScroll()
		if m.dialog == dlgMultiline {
			m.resizeMultiline()
		}
		return m, nil

	case openedMsg:
		m.loading = false
		if msg.Err != nil {
			if m.db == nil {
				m.err = msg.Err
				return m, tea.Quit
			}
			m.setStatus(stErr, "Refresh failed: "+msg.Err.Error())
			return m, nil
		}
		// Keep the cursor on the same table across refreshes.
		prev, _ := m.cursorTable()
		if m.db == nil {
			m.setStatus(stInfo, "")
		}
		m.db = msg.DB
		m.dirty = false
		m.tables = msg.Tables
		m.dbName, m.dbSize = msg.DBName, msg.DBSize
		m.sqliteVersion = msg.Version
		m.tableCursor = 0
		for i, ti := range m.visibleTables() {
			if m.tables[ti].same(prev) {
				m.tableCursor = i
			}
		}
		if len(m.tables) == 0 {
			m.setStatus(stInfo, "This database has no tables.")
		}
		m.fixTableScroll()
		return m, nil

	case tableLoadedMsg:
		m.loading = false
		created := m.newTable.takeCreated()
		if msg.Err != nil {
			m.setStatus(stErr, created+msg.Err.Error())
			if !m.loaded {
				m.focus = focusTables
			}
			return m, nil
		}
		if msg.Ref.Name != m.cur.Name {
			m.rowCur, m.colCur, m.rowOff, m.colOff = 0, 0, 0, 0
		}
		// Page, search and sort change only here, together with the rows.
		// After a failed load they still describe what is on screen.
		if msg.Page != m.page || msg.Search != m.search || msg.Sort != m.sort {
			m.rowCur, m.rowOff = 0, 0
		}
		m.cur, m.search, m.sort = msg.Ref, msg.Search, msg.Sort
		m.loaded = true
		m.cols, m.pk, m.rows = msg.Cols, msg.PK, msg.Rows
		m.page, m.total = msg.Page, msg.Total
		m.rowCur = clamp(m.rowCur, 0, maxInt(0, len(m.rows)-1))
		m.colCur = clamp(m.colCur, 0, maxInt(0, len(m.cols)-1))
		m.fixScroll()
		return m, nil

	case statsMsg:
		return m.handleStats(msg)

	case exportMsg:
		return m.handleExport(msg)

	case ddlMsg:
		m.loading = false
		if msg.Err != nil {
			m.setStatus(stErr, "DDL failed: "+msg.Err.Error())
			return m, nil
		}
		m.ddlRef = msg.Ref
		m.ddlLines = strings.Split(strings.TrimRight(msg.Text, "\n"), "\n")
		m.ddlRow, m.ddlCol = 0, 0
		m.setStatus(stInfo, "")
		m.dialog = dlgDDL
		return m, nil

	case savedMsg:
		m.loading = false
		if msg.Err != nil {
			m.setStatus(stErr, "Save failed: "+msg.Err.Error())
			m.dialog = dlgSave
			m.saveConfirm = false
			return m, m.saveInput.Focus()
		}
		m.saveInput.Blur()
		m.dialog = dlgDDL
		m.setStatus(stOk, "Saved to "+msg.Path)
		return m, nil

	case opDoneMsg:
		m.loading = false
		if msg.Err != nil {
			// Keep the dialog open so the input is not lost.
			m.setStatus(stErr, "Failed: "+msg.Err.Error())
			return m, m.refocusDialog()
		}
		m.closeDialog()
		m.dirty = true
		m.setStatus(stOk, msg.Info)
		return m.startLoad(m.reload())

	case blobMsg:
		return m.handleBlobMsg(msg)

	case objectMsg:
		return m.handleObject(msg)

	case indexColumnsMsg:
		return m.handleIndexColumns(msg)

	case schemaDoneMsg:
		return m.handleSchemaDone(msg)

	case tableCreatedMsg:
		return m.handleTableCreated(msg)

	case clipMsg:
		return m.handleClip(msg)

	case tea.KeyMsg:
		m.keySeq++
		if msg.String() == "ctrl+c" {
			if m.cancel != nil && !m.quitting {
				// Quitting now would leave a half-written change and its
				// journal on disk. A second Ctrl+C does not wait.
				m.quitting = true
				m.stopChange()
				return m, nil
			}
			return m, tea.Quit
		}
		if msg.String() == "ctrl+v" && !m.loading && (m.oneLineInput() || m.sqlInput()) {
			return m, readClipboard(m.keySeq)
		}
		if msg.Paste && m.oneLineInput() && strings.ContainsFunc(string(msg.Runes), unicode.IsControl) {
			next, cmd := m.updateKey(msg)
			m = next.(model)
			m.setStatus(stErr, "Line breaks and tabs in the pasted text were replaced by spaces.")
			return m, cmd
		}
		return m.updateKey(msg)
	}

	// Non-key messages (cursor blink and similar) go to the active input.
	return m.forwardToInput(msg)
}

func (m model) updateKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.dialog != dlgNone {
		return m.updateDialog(msg)
	}
	if m.focus == focusTables && m.filtering {
		return m.updateFilter(msg)
	}
	switch msg.String() {
	case "q":
		return m, tea.Quit
	case "?":
		m.dialog, m.helpRow = dlgHelp, 0
		return m, nil
	case "tab", "shift+tab":
		m.setStatus(stInfo, "")
		if m.focus == focusTables && m.loaded {
			m.focus = focusGrid
		} else {
			m.focus = focusTables
		}
		return m, nil
	case "c":
		m.toggleTheme()
		return m, nil
	case "z":
		m.zebra = !m.zebra
		return m, nil
	case "d", "D", "p":
		// Table pane: the table under the cursor. Grid: the open table.
		ref, ok := m.cur, m.loaded
		if m.focus == focusTables {
			ref, ok = m.cursorTable()
		}
		if !ok {
			return m, nil
		}
		m.setStatus(stInfo, "")
		if msg.String() == "p" {
			return m.startLoad(fetchStats(m.db, ref))
		}
		return m.startLoad(fetchDDL(m.db, m.dbName, ref))
	}
	if m.focus == focusTables {
		return m.updateTables(msg)
	}
	return m.updateGrid(msg)
}

// ---------- clipboard ----------

// clipMsg is the result of reading the clipboard, except in the multi-line
// cell editor, which has its own message. seq is the number of the key press
// that asked for it.
type clipMsg struct {
	seq  int
	text string
	err  error
}

func readClipboard(seq int) tea.Cmd {
	return func() tea.Msg {
		text, err := clipboard.ReadAll()
		return clipMsg{seq, text, err}
	}
}

// handleClip inserts the text only if no key was pressed in the meantime:
// a slow clipboard could otherwise paste into another dialog or row.
func (m model) handleClip(msg clipMsg) (tea.Model, tea.Cmd) {
	switch {
	case msg.seq != m.keySeq:
		m.setStatus(stErr, "Not pasted: a key was pressed before the clipboard answered.")
		return m, nil
	case msg.err != nil:
		m.setStatus(stErr, "Cannot read the clipboard: "+msg.err.Error())
		return m, nil
	case msg.text == "":
		return m, nil
	}
	return m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(msg.text), Paste: true})
}

// oneLineInput reports whether typed text goes to a one-line input.
func (m model) oneLineInput() bool {
	switch m.dialog {
	case dlgNone:
		return m.focus == focusTables && m.filtering
	case dlgEdit, dlgSearch:
		return true
	case dlgInsert:
		return len(m.form) > 0
	case dlgSave:
		return !m.saveConfirm
	case dlgExport:
		return !m.export.confirm
	case dlgBlob:
		return m.blobDlg.step == blobSaveName || m.blobDlg.step == blobOpenName
	case dlgNewTable:
		return !m.newTable.review && !m.newTable.confirm && m.newTable.input() != nil
	case dlgNewIndex:
		return m.newIndex.typing()
	}
	return false
}

// sqlInput reports whether typed text goes to an SQL editor.
func (m model) sqlInput() bool {
	return m.dialog == dlgNewTable && m.newTable.review && !m.newTable.confirm ||
		m.dialog == dlgSQL && m.sqlDlg.typing()
}

func (m *model) setStatus(k statusKind, s string) {
	m.statusKind, m.status = k, s
}

// startLoad runs a database command unless one is already running.
func (m model) startLoad(cmd tea.Cmd) (tea.Model, tea.Cmd) {
	if m.loading {
		m.setStatus(stInfo, "Busy, please wait...")
		return m, nil
	}
	m.loading = true
	return m, cmd
}

func (m *model) toggleTheme() {
	if st.pal.Name == "dark" {
		st = newStyles(lightPalette)
	} else {
		st = newStyles(darkPalette)
	}
	restyleInput(&m.input)
	restyleInput(&m.searchInput)
	restyleInput(&m.filterInput)
	restyleInput(&m.saveInput)
	restyleInput(&m.export.input)
	for i := range m.form {
		restyleInput(&m.form[i])
	}
	m.multi.restyle()
	m.blobDlg.restyle()
	m.newTable.restyle()
	m.setStatus(stInfo, "Theme: "+st.pal.Name)
}

// ---------- table pane ----------

// visibleTables returns indexes into m.tables that match the filter.
func (m model) visibleTables() []int {
	f := strings.ToLower(strings.TrimSpace(m.filterInput.Value()))
	out := make([]int, 0, len(m.tables))
	for i, t := range m.tables {
		if m.hideChildren && t.child() {
			continue
		}
		if f == "" || strings.Contains(strings.ToLower(t.Name), f) {
			out = append(out, i)
		}
	}
	return out
}

func (m model) cursorTable() (tableRef, bool) {
	vis := m.visibleTables()
	if m.tableCursor < 0 || m.tableCursor >= len(vis) {
		return tableRef{}, false
	}
	return m.tables[vis[m.tableCursor]], true
}

func (m *model) moveTableCursor(delta int) {
	n := len(m.visibleTables())
	m.tableCursor = clamp(m.tableCursor+delta, 0, maxInt(0, n-1))
	m.fixTableScroll()
}

func (m model) updateTables(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "up", "k":
		m.moveTableCursor(-1)
	case "down", "j":
		m.moveTableCursor(1)
	case "pgup":
		m.moveTableCursor(-m.tableListRows())
	case "pgdown":
		m.moveTableCursor(m.tableListRows())
	case "home", "g":
		m.moveTableCursor(-len(m.tables))
	case "end", "G":
		m.moveTableCursor(len(m.tables))
	case "/":
		m.filtering = true
		return m, m.filterInput.Focus()
	case "esc":
		if m.filterInput.Value() != "" {
			m.filterInput.SetValue("")
			m.tableCursor = 0
			m.fixTableScroll()
		}
	case "r":
		m.setStatus(stInfo, "")
		return m.startLoad(refreshTables(m.db, m.path))
	case "n":
		return m.openNewTable()
	case "v", "i", "t", "e", "x":
		return m.objectKey(k.String())
	case "o":
		return m.toggleChildren(), nil
	case "enter", "right", "l":
		t, ok := m.cursorTable()
		if !ok {
			return m, nil
		}
		if t.child() {
			m.setStatus(stInfo, "")
			return m.startLoad(fetchDDL(m.db, m.dbName, t))
		}
		if m.loaded && t.same(m.cur) {
			m.focus = focusGrid
			return m, nil
		}
		if m.loading {
			m.setStatus(stInfo, "Busy, please wait...")
			return m, nil
		}
		// Until the new table arrives nothing on screen belongs to it. If
		// loading fails, no edit can reach it with the old table's rows.
		return m.openTable(t)
	}
	return m, nil
}

// openTable shows a table in the grid. The caller has checked m.loading.
func (m model) openTable(t tableRef) (tea.Model, tea.Cmd) {
	m.cur, m.loaded = t, false
	m.cols, m.pk, m.rows, m.total = nil, nil, nil, 0
	m.rowCur, m.colCur, m.rowOff, m.colOff = 0, 0, 0, 0
	m.page, m.search, m.sort = 0, "", sortOrder{}
	m.setStatus(stInfo, "")
	m.focus = focusGrid
	return m.startLoad(m.reload())
}

func (m model) updateFilter(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "esc":
		m.filtering = false
		m.filterInput.Blur()
		m.filterInput.SetValue("")
		m.tableCursor = 0
		m.fixTableScroll()
		return m, nil
	case "enter", "tab":
		m.filtering = false
		m.filterInput.Blur()
		if k.String() == "enter" && len(m.visibleTables()) == 1 {
			return m.updateTables(k)
		}
		return m, nil
	case "up", "down", "pgup", "pgdown":
		return m.updateTables(k)
	}
	var cmd tea.Cmd
	before := m.filterInput.Value()
	m.filterInput, cmd = m.filterInput.Update(k)
	if m.filterInput.Value() != before {
		m.tableCursor = 0
		m.tableOff = 0
	}
	return m, cmd
}

// ---------- grid pane ----------

func (m model) updateGrid(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if !m.loaded {
		return m, nil
	}
	lastRow := maxInt(0, len(m.rows)-1)
	lastCol := maxInt(0, len(m.cols)-1)
	m.setStatus(stInfo, "")

	switch k.String() {
	case "enter", "e", "E", "a", "x":
		// A BLOB can be saved to a file even where nothing can be changed.
		if r := m.readOnlyReason(); r != "" && !(k.String() != "a" && k.String() != "x" && m.onBlob()) {
			m.setStatus(stErr, "Not possible: "+r+".")
			return m, nil
		}
	}
	// These keys start a database command or a dialog about the current
	// row; while a page is loading that row may be about to change.
	switch k.String() {
	case "enter", "e", "E", "a", "x", "s", "w", "esc", ">", ".", "<", ",", "/", "r":
		if m.loading {
			m.setStatus(stInfo, "Busy, please wait...")
			return m, nil
		}
	}

	switch k.String() {
	case "esc":
		if m.search != "" {
			return m.startLoad(loadTable(m.db, m.cur, 0, "", m.sort))
		}
		m.focus = focusTables
		if m.dirty {
			return m.startLoad(refreshTables(m.db, m.path))
		}
		return m, nil

	case "up", "k":
		m.rowCur = clamp(m.rowCur-1, 0, lastRow)
	case "down", "j":
		m.rowCur = clamp(m.rowCur+1, 0, lastRow)
	case "pgup":
		m.rowCur = clamp(m.rowCur-m.visibleRows(), 0, lastRow)
	case "pgdown":
		m.rowCur = clamp(m.rowCur+m.visibleRows(), 0, lastRow)
	case "g":
		m.rowCur = 0
	case "G":
		m.rowCur = lastRow
	case "left", "h":
		m.colCur = clamp(m.colCur-1, 0, lastCol)
	case "right", "l":
		m.colCur = clamp(m.colCur+1, 0, lastCol)
	case "home", "0":
		m.colCur = 0
	case "end", "$":
		m.colCur = lastCol

	case ">", ".":
		if m.page+1 >= m.totalPages() {
			m.setStatus(stInfo, "Already on the last page.")
			return m, nil
		}
		return m.startLoad(loadTable(m.db, m.cur, m.page+1, m.search, m.sort))

	case "<", ",":
		if m.page == 0 {
			m.setStatus(stInfo, "Already on the first page.")
			return m, nil
		}
		return m.startLoad(loadTable(m.db, m.cur, m.page-1, m.search, m.sort))

	case "/":
		m.searchInput.SetValue(m.search)
		m.searchInput.CursorEnd()
		m.setStatus(stInfo, "")
		m.dialog = dlgSearch
		return m, m.searchInput.Focus()

	case "r":
		return m.startLoad(m.reload())

	case "s":
		return m.cycleSort()

	case "w":
		return m.openExport()

	case "enter", "e", "E":
		if len(m.rows) == 0 {
			m.setStatus(stInfo, "No rows to edit. Press a to add one.")
			return m, nil
		}
		if m.onBlob() {
			return m.openBlob()
		}
		if m.cols[m.colCur].ReadOnly {
			m.setStatus(stErr, "Generated column: it cannot be edited.")
			return m, nil
		}
		c := m.rows[m.rowCur].Cells[m.colCur]
		val := plainText(c.Raw)
		if k.String() == "E" || strings.ContainsAny(val, "\r\n") {
			return m.openMultiline(val)
		}
		m.input.SetValue(val)
		if m.input.Value() != val {
			// The one-line input replaces tabs and other control
			// characters. Saving would damage the value.
			m.setStatus(stErr, "Value has tabs or control characters and cannot be edited here.")
			return m, nil
		}
		m.input.CursorEnd()
		m.setStatus(stInfo, "")
		m.dialog = dlgEdit
		return m, m.input.Focus()

	case "a":
		m.form, m.formCols, m.formIdx = nil, nil, 0
		for i, c := range m.cols {
			if c.ReadOnly || c.blob() {
				continue
			}
			ph := "empty = NULL"
			if c.Auto {
				ph = "empty = default"
			}
			m.form = append(m.form, newInput(0, ph))
			m.formCols = append(m.formCols, i)
		}
		m.setStatus(stInfo, "")
		m.dialog = dlgInsert
		if len(m.form) > 0 {
			return m, m.form[0].Focus()
		}
		return m, nil

	case "x":
		if len(m.rows) == 0 {
			return m, nil
		}
		m.setStatus(stInfo, "")
		m.dialog = dlgConfirm
		return m, nil

	default:
		return m, nil
	}

	m.fixScroll()
	return m, nil
}

// ---------- dialogs ----------

func (m *model) closeDialog() {
	m.dialog = dlgNone
	m.input.Blur()
	m.searchInput.Blur()
	m.saveInput.Blur()
	m.export.input.Blur()
	for i := range m.form {
		m.form[i].Blur()
	}
	m.multi.blur()
	m.blobDlg.blur()
	m.newTable.blur()
}

// refocusDialog restores input focus after a failed save, or when a dialog
// comes back from behind another one.
func (m model) refocusDialog() tea.Cmd {
	switch m.dialog {
	case dlgEdit:
		return m.input.Focus()
	case dlgInsert:
		if len(m.form) > 0 {
			return m.form[m.formIdx].Focus()
		}
	case dlgMultiline:
		return m.multi.area.Focus()
	case dlgNewIndex:
		return m.newIndex.focus()
	case dlgSQL:
		return m.focusSQL()
	}
	return nil
}

func (m model) updateDialog(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	// A running change cannot be taken back, so Esc must not look like it
	// does. The input also has to stay in case the change fails. The help
	// can be open while a page loads, and other dialogs check for themselves.
	switch m.dialog {
	case dlgEdit, dlgInsert, dlgConfirm, dlgSave:
		if m.loading {
			m.setStatus(stInfo, "Busy, please wait...")
			return m, nil
		}
	}
	switch m.dialog {
	case dlgHelp:
		switch k.String() {
		case "esc", "?", "q", "enter":
			m.dialog = dlgNone
		case "up", "k":
			m.helpRow--
		case "down", "j":
			m.helpRow++
		case "pgup":
			m.helpRow -= m.helpRows()
		case "pgdown", " ":
			m.helpRow += m.helpRows()
		}
		m.helpRow = clamp(m.helpRow, 0, maxInt(0, len(m.helpLines())-m.helpRows()))
		return m, nil

	case dlgMultiline:
		return m.updateMultiline(k)

	case dlgBlob:
		return m.updateBlob(k)

	case dlgNewTable:
		return m.updateNewTable(k)

	case dlgNewIndex:
		return m.updateNewIndex(k)

	case dlgSQL:
		return m.updateSQL(k)

	case dlgDrop:
		return m.updateDrop(k)

	case dlgDDL:
		return m.updateDDL(k)

	case dlgStats:
		return m.updateStats(k)

	case dlgExport:
		return m.updateExport(k)

	case dlgSave:
		return m.updateSave(k)

	case dlgSearch:
		switch k.String() {
		case "esc":
			m.closeDialog()
			return m, nil
		case "enter":
			m.closeDialog()
			return m.startLoad(loadTable(m.db, m.cur, 0, strings.TrimSpace(m.searchInput.Value()), m.sort))
		}
		var cmd tea.Cmd
		m.searchInput, cmd = m.searchInput.Update(k)
		return m, cmd

	case dlgEdit:
		switch k.String() {
		case "esc":
			m.closeDialog()
			return m, nil
		case "enter":
			v, old := m.input.Value(), m.rows[m.rowCur].Cells[m.colCur]
			if v == plainText(old.Raw) {
				m.closeDialog()
				m.setStatus(stInfo, "No change.")
				return m, nil
			}
			nv := typedInput(v, old.Class, m.cols[m.colCur])
			return m.startLoad(updateCell(m.db, m.cur, m.cols, m.pk, m.rows[m.rowCur], m.colCur, nv))
		case "ctrl+n":
			return m.startLoad(updateCell(m.db, m.cur, m.cols, m.pk, m.rows[m.rowCur], m.colCur, nil))
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(k)
		return m, cmd

	case dlgInsert:
		switch k.String() {
		case "esc":
			m.closeDialog()
			return m, nil
		case "ctrl+s":
			return m.submitInsert()
		case "enter":
			if len(m.form) == 0 || m.formIdx == len(m.form)-1 {
				return m.submitInsert()
			}
			return m.moveForm(1)
		case "tab", "down":
			return m.moveForm(1)
		case "shift+tab", "up":
			return m.moveForm(-1)
		}
		if len(m.form) == 0 {
			return m, nil
		}
		var cmd tea.Cmd
		m.form[m.formIdx], cmd = m.form[m.formIdx].Update(k)
		return m, cmd

	case dlgConfirm:
		switch k.String() {
		case "y", "Y":
			return m.startLoad(deleteRow(m.db, m.cur, m.cols, m.pk, m.rows[m.rowCur]))
		case "n", "N", "esc", "q":
			m.closeDialog()
		}
		return m, nil
	}
	return m, nil
}

func (m model) submitInsert() (tea.Model, tea.Cmd) {
	var names []string
	var values []any
	for i, ci := range m.formCols {
		if v := m.form[i].Value(); v != "" {
			names = append(names, m.cols[ci].Name)
			values = append(values, typedInput(v, "", m.cols[ci]))
		}
	}
	return m.startLoad(insertRow(m.db, m.cur, names, values))
}

func (m model) moveForm(delta int) (tea.Model, tea.Cmd) {
	if len(m.form) == 0 {
		return m, nil
	}
	m.form[m.formIdx].Blur()
	m.formIdx = clamp(m.formIdx+delta, 0, len(m.form)-1)
	return m, m.form[m.formIdx].Focus()
}

// forwardToInput passes non-key messages (for example cursor blinking) to
// whichever text input currently has focus.
func (m model) forwardToInput(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	var ti *textinput.Model
	switch {
	case m.dialog == dlgMultiline:
		return m.forwardMultiline(msg)
	case m.dialog == dlgBlob:
		return m.forwardBlob(msg)
	case m.dialog == dlgNewTable:
		return m.forwardNewTable(msg)
	case m.dialog == dlgNewIndex:
		return m.forwardNewIndex(msg)
	case m.dialog == dlgSQL:
		return m.forwardSQL(msg)
	case m.dialog == dlgEdit:
		ti = &m.input
	case m.dialog == dlgSearch:
		ti = &m.searchInput
	case m.dialog == dlgExport:
		ti = &m.export.input
	case m.dialog == dlgSave:
		ti = &m.saveInput
	case m.dialog == dlgInsert && len(m.form) > 0:
		ti = &m.form[m.formIdx]
	case m.filtering:
		ti = &m.filterInput
	default:
		return m, nil
	}
	*ti, cmd = ti.Update(msg)
	return m, cmd
}

// ---------- DDL dialog ----------

func (m model) updateDDL(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	page := maxInt(1, m.ddlViewRows())
	last := maxInt(0, len(m.ddlLines)-page)
	if k.String() != "w" {
		m.setStatus(stInfo, "") // the "Saved to" message gives way to the position line
	}
	switch k.String() {
	case "esc", "q", "d", "D":
		m.dialog = dlgNone
		m.setStatus(stInfo, "")
		return m, nil
	case "up", "k":
		m.ddlRow--
	case "down", "j":
		m.ddlRow++
	case "pgup":
		m.ddlRow -= page
	case "pgdown", " ":
		m.ddlRow += page
	case "home", "g":
		m.ddlRow = 0
	case "end", "G":
		m.ddlRow = last
	case "left", "h":
		m.ddlCol -= 8
	case "right", "l":
		m.ddlCol += 8
	case "0":
		m.ddlCol = 0
	case "w":
		m.saveInput.SetValue(defaultDDLPath(m.dbName, m.ddlRef))
		m.saveInput.CursorEnd()
		m.saveConfirm = false
		m.setStatus(stInfo, "")
		m.dialog = dlgSave
		return m, m.saveInput.Focus()
	}
	m.ddlRow = clamp(m.ddlRow, 0, last)
	m.ddlCol = clamp(m.ddlCol, 0, maxInt(0, m.ddlMaxWidth()-m.ddlViewCols()))
	return m, nil
}

func (m model) updateSave(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.saveConfirm {
		switch k.String() {
		case "y", "Y":
			m.saveConfirm = false
			return m.startLoad(saveDDL(m.path, expandPath(m.saveInput.Value()), m.ddlText(), true))
		case "n", "N", "esc":
			m.saveConfirm = false
			m.setStatus(stInfo, "")
			return m, m.saveInput.Focus()
		}
		return m, nil
	}
	switch k.String() {
	case "esc":
		m.saveInput.Blur()
		m.setStatus(stInfo, "")
		m.dialog = dlgDDL
		return m, nil
	case "enter":
		path := expandPath(m.saveInput.Value())
		if path == "" {
			m.setStatus(stErr, "Please enter a file name.")
			return m, nil
		}
		_, old, err := checkTarget(path, m.path)
		if err != nil {
			m.setStatus(stErr, "Save failed: "+err.Error())
			return m, nil
		}
		if old != nil {
			m.saveConfirm = true
			m.saveInput.Blur()
			return m, nil
		}
		return m.startLoad(saveDDL(m.path, path, m.ddlText(), false))
	}
	var cmd tea.Cmd
	m.saveInput, cmd = m.saveInput.Update(k)
	return m, cmd
}

func (m model) ddlText() string { return strings.Join(m.ddlLines, "\n") + "\n" }
