package main

// The form for a new index. Ctrl+S turns it into a CREATE INDEX statement and
// passes that to the SQL editor (sqledit.go), whose Esc comes back here.

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

// Rows of the form above the columns; a column's row is its index in the
// table, and the condition follows after the last one.
const (
	rowIndexName = -2
	rowUnique    = -1
)

// indexKey is a column of the index.
type indexKey struct {
	Col  int // index into the columns of the table
	Desc bool
}

type newIndexState struct {
	table       tableRef
	cols        []colInfo
	name, where textinput.Model
	unique      bool
	keys        []indexKey // in the order of the index

	row     int
	listRow int  // the last current column, for the way back into the list
	named   bool // the name was typed, so it no longer follows the columns
	confirm bool // Esc would lose input: waiting for y/n
}

// indexColumnsMsg brings the columns of the table; the form opens with them.
type indexColumnsMsg struct {
	Table tableRef
	Cols  []colInfo
	Err   error
}

// ---------- key handling ----------

func (m model) openNewIndex(table tableRef) (tea.Model, tea.Cmd) {
	return m.startLoad(fetchIndexColumns(m.db, table))
}

func fetchIndexColumns(db *sql.DB, table tableRef) tea.Cmd {
	return func() tea.Msg {
		cols, _, err := fetchColumns(context.Background(), db, table)
		if err == nil && len(cols) == 0 { // no error for an unknown table
			err = fmt.Errorf("the table %s no longer exists; press r in the table list", table.Name)
		}
		return indexColumnsMsg{Table: table, Cols: cols, Err: err}
	}
}

// handleIndexColumns opens the form. It starts in the column list: the name
// follows from the columns, and often nothing else is needed.
func (m model) handleIndexColumns(msg indexColumnsMsg) (tea.Model, tea.Cmd) {
	m.loading = false
	if msg.Err != nil {
		m.setStatus(stErr, "Failed: "+msg.Err.Error())
		return m, nil
	}
	if m.movedOn() {
		return m, nil
	}
	m.newIndex = newIndexState{table: msg.Table, cols: msg.Cols, name: newInput(0, ""), where: newInput(0, "")}
	m.setStatus(stInfo, "")
	m.dialog = dlgNewIndex
	return m, m.newIndex.focus()
}

// input is the text input under the cursor, or nil.
func (s *newIndexState) input() *textinput.Model {
	switch s.row {
	case rowIndexName:
		return &s.name
	case len(s.cols):
		return &s.where
	}
	return nil
}

// onColumn reports whether the cursor is in the column list.
func (s *newIndexState) onColumn() bool { return s.row >= 0 && s.row < len(s.cols) }

// typing reports whether typed text goes to a one-line input of the form.
func (s *newIndexState) typing() bool { return !s.confirm && s.input() != nil }

func (s *newIndexState) blurAll() {
	s.name.Blur()
	s.where.Blur()
}

func (s *newIndexState) focus() tea.Cmd {
	s.blurAll()
	if s.onColumn() {
		s.listRow = s.row
	}
	if ti := s.input(); ti != nil {
		return ti.Focus()
	}
	return nil
}

// moveField moves between name, Unique, column list and condition. The list
// counts as one field: a table can have hundreds of columns.
func (s *newIndexState) moveField(delta int) {
	fields := []int{rowIndexName, rowUnique, s.listRow, len(s.cols)}
	at := 2
	for i, row := range fields {
		if row == s.row {
			at = i
		}
	}
	s.row = fields[clamp(at+delta, 0, len(fields)-1)]
}

// position is the place of a column in the index, or -1.
func (s *newIndexState) position(col int) int {
	for i, k := range s.keys {
		if k.Col == col {
			return i
		}
	}
	return -1
}

func (m model) updateNewIndex(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := &m.newIndex
	if k.Type == tea.KeyRunes && len(k.Runes) > 1 {
		k.Paste = true // text that arrives in one piece, such as "up", is not a key
	}
	if s.confirm {
		switch k.String() {
		case "y", "Y":
			return m.closeNewIndex(), nil
		case "n", "N", "esc":
			s.confirm = false
			return m, s.focus()
		}
		return m, nil
	}
	m.setStatus(stInfo, "")

	switch k.String() {
	case "esc":
		if !s.named && !s.unique && len(s.keys) == 0 && s.where.Value() == "" {
			return m.closeNewIndex(), nil
		}
		s.blurAll()
		s.confirm = true
		return m, nil
	case "ctrl+s":
		if err := s.check(); err != nil {
			s.row = err.Row
			m.setStatus(stErr, err.Text)
			return m, s.focus()
		}
		return m.openIndexSQL(s.sql())
	case "tab", "enter":
		s.moveField(1)
		return m, s.focus()
	case "shift+tab":
		s.moveField(-1)
		return m, s.focus()
	case "up":
		s.row = maxInt(s.row-1, rowIndexName)
		return m, s.focus()
	case "down":
		s.row = minInt(s.row+1, len(s.cols))
		return m, s.focus()
	}

	if s.input() != nil {
		return m, s.typeInto(k)
	}
	if s.row == rowUnique {
		if k.String() == " " {
			s.unique = !s.unique
		}
		return m, nil
	}
	last := len(s.cols) - 1
	switch k.String() {
	case "pgup":
		s.row = maxInt(s.row-10, 0)
	case "pgdown":
		s.row = minInt(s.row+10, last)
	case "home":
		s.row = 0
	case "end":
		s.row = last
	case " ":
		if at := s.position(s.row); at >= 0 {
			s.keys = append(append([]indexKey{}, s.keys[:at]...), s.keys[at+1:]...)
		} else {
			s.keys = append(s.keys, indexKey{Col: s.row})
		}
		if !s.named {
			s.name.SetValue(m.suggestIndexName())
			s.name.CursorEnd()
		}
	case "left", "right":
		if at := s.position(s.row); at >= 0 {
			s.keys[at].Desc = !s.keys[at].Desc
		}
	}
	return m, s.focus()
}

// typeInto passes a message to the current text input. An emptied name
// follows the columns again.
func (s *newIndexState) typeInto(msg tea.Msg) tea.Cmd {
	ti := s.input()
	if ti == nil {
		return nil
	}
	before := s.name.Value()
	var cmd tea.Cmd
	*ti, cmd = ti.Update(msg)
	if v := s.name.Value(); v != before {
		s.named = strings.TrimSpace(v) != ""
	}
	return cmd
}

func (m model) closeNewIndex() model {
	m.closeDialog()
	m.newIndex = newIndexState{}
	m.setStatus(stInfo, "")
	return m
}

func (m model) forwardNewIndex(msg tea.Msg) (tea.Model, tea.Cmd) {
	return m, m.newIndex.typeInto(msg)
}

// ---------- name, checks and SQL ----------

// nameOwner is the kind of the listed object with this name, or "". The list
// can be out of date, so this only helps with the choice of a name; whether
// it is free is decided when the index is created.
func (m model) nameOwner(name string) string {
	for _, t := range m.tables {
		// Triggers have names of their own.
		if t.Kind != kindTrigger && asciiLower(t.Name) == asciiLower(name) {
			return t.Kind
		}
	}
	return ""
}

// suggestIndexName joins the table and the columns. Columns that would make
// the name long are left out.
func (m model) suggestIndexName() string {
	s := m.newIndex
	if len(s.keys) == 0 {
		return ""
	}
	base := s.table.Name
	for i, k := range s.keys {
		next := base + "_" + s.cols[k.Col].Name
		if i > 0 && utf8.RuneCountInString(next) > 60 {
			break
		}
		base = next
	}
	name := base
	for n := 2; m.nameOwner(name) != ""; n++ {
		name = base + "_" + strconv.Itoa(n)
	}
	return name
}

func (s *newIndexState) check() *formError {
	name := strings.TrimSpace(s.name.Value())
	switch {
	case len(s.keys) == 0: // first: the name follows from the columns
		return &formError{Text: "Choose at least one column.", Row: s.listRow}
	case name == "":
		return &formError{Text: "Please enter an index name.", Row: rowIndexName}
	case strings.HasPrefix(asciiLower(name), "sqlite_"):
		return &formError{Text: "Names starting with sqlite_ are reserved for SQLite.", Row: rowIndexName}
	}
	if err := checkCondition(s.where.Value()); err != "" {
		return &formError{Text: "Condition: " + err, Row: len(s.cols)}
	}
	return nil
}

// checkCondition finds what would change the statement around the condition.
// Everything else is left to SQLite.
func checkCondition(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	tokens, err := sqlTokens(text)
	switch {
	case err != nil:
		return err.Error() + "."
	case len(tokens) == 0:
		return "there is only a comment."
	case tokens[0].is("WHERE"):
		return "leave out the word WHERE, it is added."
	}
	depth := 0
	for _, t := range tokens {
		switch t.Text {
		case "(":
			depth++
		case ")":
			depth--
		case ";":
			return "a semicolon is not allowed."
		}
		if depth < 0 {
			return "there is a ) without a (."
		}
	}
	if depth > 0 {
		return "a ) is missing."
	}
	return ""
}

func (s *newIndexState) sql() string {
	var cols []string
	for _, k := range s.keys {
		c := quoteName(s.cols[k.Col].Name)
		if k.Desc {
			c += " DESC"
		}
		cols = append(cols, c)
	}
	text := "CREATE "
	if s.unique {
		text += "UNIQUE "
	}
	text += "INDEX " + quoteName(strings.TrimSpace(s.name.Value())) +
		" ON " + quoteName(s.table.Name) + " (" + strings.Join(cols, ", ") + ")"
	if w := strings.TrimSpace(s.where.Value()); w != "" {
		text += "\nWHERE " + w
	}
	return text
}

// ---------- drawing ----------

func (m model) viewNewIndex() string {
	s := m.newIndex
	w := m.dialogWidth(100)
	iw := w - 4
	lines := m.newTableLines()

	var msg []string
	switch {
	case s.confirm:
		msg = []string{st.warn.Render(fit("Discard this index? (y/n)", iw))}
	case m.statusKind == stErr && m.status != "":
		msg = m.dialogError(iw)
		msg = msg[:clamp(lines-4, 1, len(msg))]
	default:
		msg = []string{st.muted.Render(fit(m.indexHelp(), iw))}
	}

	// Lines that are always there: name, Unique, condition. With enough room
	// also the table, a gap, titles and the number of hidden columns.
	rows := lines - 3 - len(msg) - 4
	spaced := rows >= 3
	if !spaced {
		rows += 4
	}
	rows = clamp(rows, 1, len(s.cols))
	start := clamp(s.listRow-rows/2, 0, len(s.cols)-rows)
	labelW, where, minType, moreText := 17, "Only rows where", 14, " more"
	if iw < 64 {
		labelW, where, minType, moreText = 8, "Where", 7, ""
	}
	// How many columns are hidden above and below.
	var more []string
	for _, x := range []struct {
		glyph string
		n     int
	}{{gl.Up, start}, {gl.Down, len(s.cols) - start - rows}} {
		if x.n > 0 {
			more = append(more, fmt.Sprintf("%s %d%s", x.glyph, x.n, moreText))
		}
	}
	hidden := st.muted.Render("  " + strings.Join(more, "  "))

	label := func(text string) string { return st.muted.Render(fit(text, labelW)) }
	field := func(name string, row int) string {
		ti := s.name
		if row != rowIndexName {
			ti = s.where
		}
		return label(name) + st.accent.Render(gl.Prompt+" ") + inputCell(ti, s.row == row, iw-labelW-2)
	}

	title := "New index"
	unique := label("Unique") + checkbox(s.unique, s.row == rowUnique, false)
	var body []string
	if spaced {
		body = append(body, label("Table")+st.text.Render(fit(s.table.Display(), iw-labelW)))
	} else {
		title += " on " + s.table.Display()
		unique += hidden
	}
	body = append(body, field("Name", rowIndexName), unique)

	// The columns take only the width they need, so that name and type stay
	// close together. A long name leaves some room for the type.
	nameW, typeW := len("Column"), len("Type")
	for _, c := range s.cols {
		nameW = maxInt(nameW, width(clean(c.Name)))
		typeW = maxInt(typeW, width(c.typeDisplay()))
	}
	avail := iw - 2 - 4 - 1 - 1 - 4 // mark, position, gaps, order
	nameW = minInt(nameW, avail-minInt(typeW, minType))
	typeW = minInt(typeW, avail-nameW)
	if spaced {
		body = append(body, "", st.muted.Render("    # "+fit("Column", nameW)+" "+fit("Type", typeW)+" Order"))
	}
	for i := start; i < start+rows; i++ {
		c := s.cols[i]
		mark, num, order := "  ", "", ""
		if at := s.position(i); at >= 0 {
			num, order = strconv.Itoa(at+1), "ASC"
			if s.keys[at].Desc {
				order = "DESC"
			}
		}
		numStyle, nameStyle := st.accent, st.text
		if i == s.row {
			mark = st.accent.Render(gl.Prompt + " ")
			numStyle, nameStyle = st.cellSel, st.cellSel
		}
		body = append(body, mark+numStyle.Render(fitRight(num, 3)+" ")+nameStyle.Render(fit(clean(c.Name), nameW))+
			" "+st.muted.Render(fit(c.typeDisplay(), typeW))+" "+st.text.Render(order))
	}
	if spaced {
		body = append(body, hidden)
	}
	body = append(body, field(where, len(s.cols)))
	body = append(body, msg...)

	// The most important keys come first: a narrow dialog cuts the rest.
	hints := keyHints("ctrl+s", "SQL", "esc", "cancel", "tab", "next field", gl.ArrowsUD, "row", "space", "toggle")
	if s.confirm {
		hints = keyHints("y", "discard", "n/esc", "continue")
	}
	return dialogBox(title, hints, body, w, st.dialogB)
}

// indexHelp explains the current field in one line of at most 72 cells.
func (m model) indexHelp() string {
	s := &m.newIndex
	switch s.row {
	case rowIndexName:
		if kind := m.nameOwner(strings.TrimSpace(s.name.Value())); kind != "" {
			return "The list already has this name (" + kind + ")."
		}
		return "Index name. Follows the chosen columns until you change it."
	case rowUnique:
		return "No duplicates, but several NULLs are allowed. Space toggles."
	case len(s.cols):
		return "Optional SQL, such as total > 0. Only matching rows are indexed."
	}
	switch {
	case s.position(s.row) >= 0:
		return "Left/Right: ASC or DESC. Space removes the column."
	case s.cols[s.row].ReadOnly:
		return "Space adds the column. Generated columns can be indexed too."
	}
	return "Space adds the column. The numbers show the order in the index."
}
