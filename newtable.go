package main

// Creating a table: a form for the common cases, then the SQL in an editor
// for everything the form does not offer, then CREATE TABLE.
//
//   form  -- ctrl+s -->  name check  -->  SQL review  -- ctrl+s -->  create
//
// The SQL in the review can be anything, so createTable accepts exactly one
// CREATE TABLE statement and commits only if one new table is all it caused.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// Rows of the form above the columns; a column's row is its index.
const (
	rowTableName = -2
	rowStrict    = -1
)

// Fields of a column in the form.
const (
	fieldName = iota
	fieldType
	fieldKey
	fieldRequired
	fieldUnique
	fieldDefault
	fieldCount
)

type newColumn struct {
	name, typ, def        textinput.Model
	key, required, unique bool
	// picked: the type was chosen, not typed, so typing replaces it.
	picked bool
}

type newTableState struct {
	name   textinput.Model
	strict bool
	cols   []newColumn
	row    int // rowTableName, rowStrict or a column
	field  int // field within a column

	initial tableSpec // the untouched form, to see if anything was entered
	confirm bool      // Esc would lose input: waiting for y/n

	review    bool // the SQL is shown instead of the form
	area      textarea.Model
	generated string // SQL from the form, to see if it was edited

	created string // table created a moment ago and not yet loaded
}

// The state is built anew each time the dialog opens, and the theme key does
// not work inside it, so there is nothing to restyle or to blur afterwards.
func (s *newTableState) restyle() {}
func (s *newTableState) blur()    {}

// takeCreated returns an introduction for a load error of a table that was
// just created, so that the error does not look like the creation failed.
func (s *newTableState) takeCreated() string {
	name := s.created
	s.created = ""
	if name == "" {
		return ""
	}
	return "Table " + name + " was created, but cannot be shown: "
}

// tableCreatedMsg reports the result of CREATE TABLE.
type tableCreatedMsg struct {
	Name         string
	WithoutRowid bool
	Err          error
}

// nameCheckedMsg says whether the table name is free. Taken is the type of
// the object that has it. It arrives through forwardNewTable.
type nameCheckedMsg struct {
	Taken string
	Err   error
}

// ---------- key handling ----------

func (m model) openNewTable() (tea.Model, tea.Cmd) {
	if m.readonly {
		m.setStatus(stErr, "Not possible: "+m.readOnlyReason()+".")
		return m, nil
	}
	if m.loading {
		m.setStatus(stInfo, "Busy, please wait...")
		return m, nil
	}
	id := newFormColumn("id", "INTEGER")
	id.key = true
	m.newTable = newTableState{name: newInput(0, ""), cols: []newColumn{id}, row: rowTableName}
	m.newTable.initial = m.newTable.spec()
	m.setStatus(stInfo, "")
	m.dialog = dlgNewTable
	return m, m.newTable.focus()
}

func newFormColumn(name, typ string) newColumn {
	c := newColumn{name: newInput(0, ""), typ: newInput(0, ""), def: newInput(0, "")}
	c.name.SetValue(name)
	c.typ.SetValue(typ)
	return c
}

func (s *newTableState) spec() tableSpec {
	t := tableSpec{Name: strings.TrimSpace(s.name.Value()), Strict: s.strict}
	for _, c := range s.cols {
		t.Cols = append(t.Cols, columnSpec{
			Name: strings.TrimSpace(c.name.Value()), Type: strings.TrimSpace(c.typ.Value()), Default: c.def.Value(),
			Key: c.key, Required: c.required, Unique: c.unique,
		})
	}
	return t
}

// input is the text input under the cursor, or nil on a checkbox.
func (s *newTableState) input() *textinput.Model {
	switch {
	case s.row == rowTableName:
		return &s.name
	case s.row == rowStrict:
		return nil
	}
	c := &s.cols[s.row]
	switch s.field {
	case fieldName:
		return &c.name
	case fieldType:
		return &c.typ
	case fieldDefault:
		return &c.def
	}
	return nil
}

func (s *newTableState) onType() bool { return s.row >= 0 && s.field == fieldType }

// blurAll stops all input: a paste can arrive as a message of its own while
// a question or a database command is open.
func (s *newTableState) blurAll() {
	s.name.Blur()
	for i := range s.cols {
		s.cols[i].name.Blur()
		s.cols[i].typ.Blur()
		s.cols[i].def.Blur()
	}
	if s.review {
		s.area.Blur()
	}
}

func (s *newTableState) focus() tea.Cmd {
	s.blurAll()
	if s.review {
		return s.area.Focus()
	}
	if s.onType() {
		c := &s.cols[s.row]
		c.picked = listedType(c.typ.Value())
		c.typ.CursorEnd()
	}
	if ti := s.input(); ti != nil {
		return ti.Focus()
	}
	return nil
}

// moveField moves through all fields in reading order.
func (s *newTableState) moveField(delta int) {
	pos := s.row - rowTableName
	if s.row >= 0 {
		pos = 2 + s.row*fieldCount + s.field
	}
	pos = clamp(pos+delta, 0, 1+len(s.cols)*fieldCount)
	if pos < 2 {
		s.row, s.field = pos+rowTableName, fieldName
	} else {
		s.row, s.field = (pos-2)/fieldCount, (pos-2)%fieldCount
	}
}

func (s *newTableState) toggle() {
	if s.row == rowStrict {
		s.strict = !s.strict
		return
	}
	c := &s.cols[s.row]
	switch s.field {
	case fieldKey:
		c.key = !c.key
	case fieldRequired:
		if !c.key { // implied by the key
			c.required = !c.required
		}
	case fieldUnique:
		if s.row != s.spec().singleKey() { // implied by the key
			c.unique = !c.unique
		}
	}
}

func (m model) updateNewTable(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := &m.newTable
	if k.Type == tea.KeyRunes && len(k.Runes) > 1 {
		k.Paste = true // text that arrives in one piece, such as "up", is not a key
	}
	if m.loading {
		m.setStatus(stInfo, "Busy, please wait...")
		return m, nil
	}
	if s.confirm {
		switch k.String() {
		case "y", "Y":
			s.confirm = false
			if !s.review {
				return m.closeNewTable(), nil
			}
			s.review = false
			return m, s.focus()
		case "n", "N", "esc":
			s.confirm = false
			return m, s.focus()
		}
		return m, nil
	}
	m.setStatus(stInfo, "")
	if s.review {
		return m.updateReview(k)
	}

	switch k.String() {
	case "esc":
		if s.spec().equal(s.initial) {
			return m.closeNewTable(), nil
		}
		s.blurAll()
		s.confirm = true
		return m, nil
	case "ctrl+s":
		t := s.spec()
		if err := t.check(); err != nil {
			s.row, s.field = err.Row, err.Field
			m.setStatus(stErr, err.Text)
			return m, s.focus()
		}
		s.blurAll()
		return m.startLoad(checkTableName(m.db, t.Name))
	case "tab", "enter":
		s.moveField(1)
		return m, s.focus()
	case "shift+tab":
		s.moveField(-1)
		return m, s.focus()
	case "up":
		s.row = clamp(s.row-1, rowTableName, len(s.cols)-1)
		return m, s.focus()
	case "down":
		s.row = clamp(s.row+1, rowTableName, len(s.cols)-1)
		return m, s.focus()
	case "ctrl+a":
		at := len(s.cols) // from the table name: at the end
		if s.row >= 0 {
			at = s.row + 1
		}
		cols := append([]newColumn{}, s.cols[:at]...)
		cols = append(cols, newFormColumn("", "TEXT"))
		s.cols = append(cols, s.cols[at:]...)
		s.row, s.field = at, fieldName
		return m, s.focus()
	case "ctrl+d":
		if s.row < 0 {
			return m, nil
		}
		if len(s.cols) == 1 {
			m.setStatus(stErr, "A table needs at least one column.")
			return m, nil
		}
		s.cols = append(append([]newColumn{}, s.cols[:s.row]...), s.cols[s.row+1:]...)
		s.row = minInt(s.row, len(s.cols)-1)
		return m, s.focus()
	}

	if s.input() == nil {
		if k.String() == " " {
			s.toggle()
		}
		return m, nil
	}
	if s.onType() {
		c := &s.cols[s.row]
		v := c.typ.Value()
		switch key := k.String(); {
		case (key == "left" || key == "right") && (v == "" || listedType(v)):
			c.typ.SetValue(nextType(v, key == "right", s.strict))
			c.typ.CursorEnd()
			c.picked = true
			return m, nil
		case key == " " && c.picked:
			return m, nil // Space means nothing here, and would clear the type
		}
	}
	return m, s.typeInto(k)
}

// typeInto passes a message to the current text input. Text typed or pasted
// onto a chosen type replaces it.
func (s *newTableState) typeInto(msg tea.Msg) tea.Cmd {
	ti := s.input()
	if ti == nil {
		return nil
	}
	before := ti.Value()
	var cmd tea.Cmd
	*ti, cmd = ti.Update(msg)
	if s.onType() && ti.Value() != before {
		c := &s.cols[s.row]
		if added, ok := strings.CutPrefix(ti.Value(), before); ok && c.picked {
			ti.SetValue(added)
			ti.CursorEnd()
		}
		c.picked = false
	}
	return cmd
}

func (m model) closeNewTable() model {
	m.closeDialog()
	m.newTable = newTableState{}
	m.setStatus(stInfo, "")
	return m
}

func (m model) updateReview(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := &m.newTable
	switch k.String() {
	case "esc":
		if s.area.Value() == s.generated {
			s.review = false
			return m, s.focus()
		}
		s.blurAll()
		s.confirm = true
		return m, nil
	case "ctrl+s":
		s.blurAll()
		return m.startLoad(createTable(m.db, s.area.Value()))
	}
	return m, m.sendToArea(k)
}

// sendToArea sizes the editor first, because its Update scrolls to the
// cursor. Input beyond the editor's line limit is refused: the editor would
// cut it silently.
func (m *model) sendToArea(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	s := &m.newTable
	m.sizeArea()
	before := s.area.Value()
	if k, ok := msg.(tea.KeyMsg); ok {
		if k.Paste && strings.ContainsRune(string(k.Runes), '\t') {
			m.setStatus(stErr, "Tabs in the pasted text were replaced by spaces.")
		}
		s.area, cmd = updateArea(s.area, k)
	} else {
		s.area, cmd = s.area.Update(msg)
	}
	if s.area.LineCount() >= areaMaxLines {
		s.area.SetValue(before)
		m.setStatus(stErr, fmt.Sprintf("Refused: the SQL must have fewer than %s lines.", groupInt(areaMaxLines)))
	}
	return cmd
}

func (m model) forwardNewTable(msg tea.Msg) (tea.Model, tea.Cmd) {
	s := &m.newTable
	if msg, ok := msg.(nameCheckedMsg); ok {
		m.loading = false
		if msg.Err != nil || msg.Taken != "" {
			text := fmt.Sprintf("The database already has a %s with this name.", msg.Taken)
			if msg.Err != nil {
				text = "Cannot check the table name: " + msg.Err.Error()
			}
			m.setStatus(stErr, text)
			s.row, s.field = rowTableName, fieldName
			return m, s.focus()
		}
		m.setStatus(stInfo, "")
		text := s.spec().sql()
		s.area = newArea()
		s.area.SetValue(text)
		if s.generated = s.area.Value(); s.generated != text {
			m.setStatus(stErr, "The SQL is too long for the editor.")
			return m, s.focus()
		}
		s.review = true
		// Start reading at the top.
		return m, tea.Batch(s.focus(), m.sendToArea(tea.KeyMsg{Type: tea.KeyCtrlHome}))
	}
	if s.review {
		return m, m.sendToArea(msg)
	}
	return m, s.typeInto(msg)
}

func (m model) handleTableCreated(msg tableCreatedMsg) (tea.Model, tea.Cmd) {
	m.loading = false
	if msg.Err != nil {
		m.setStatus(stErr, "Not created: "+msg.Err.Error())
		return m, tea.Batch(m.newTable.focus(), m.sendToArea(nil))
	}
	m = m.closeNewTable()
	m.newTable.created = msg.Name

	// The new table is empty, so it can be listed without reading the list
	// again, which takes seconds in a large file and can fail. m.dirty
	// brings the sizes up to date on the way back from the grid.
	ref := tableRef{Name: msg.Name, Kind: kindTable, WithoutRowid: msg.WithoutRowid}
	m.dirty = true
	m.tables = listTable(m.tables, ref)
	if !strings.Contains(strings.ToLower(ref.Name), strings.ToLower(strings.TrimSpace(m.filterInput.Value()))) {
		m.filterInput.SetValue("") // the filter would hide it
	}
	for i, ti := range m.visibleTables() {
		if m.tables[ti].Name == ref.Name {
			m.tableCursor = i
		}
	}
	m.fixTableScroll()

	next, cmd := m.openTable(ref)
	m = next.(model)
	m.setStatus(stOk, "Table "+ref.Name+" created.")
	return m, cmd
}

// listTable adds a table in the order fetchTables uses. An entry with the
// same name is out of date and replaced.
func listTable(tables []tableRef, ref tableRef) []tableRef {
	var out []tableRef
	name, done := asciiLower(ref.Name), false
	for _, t := range tables {
		n := asciiLower(t.Name)
		if !done && n >= name {
			out, done = append(out, ref), true
		}
		if n != name {
			out = append(out, t)
		}
	}
	if !done {
		out = append(out, ref)
	}
	return out
}

// ---------- drawing ----------

// newTableLines is the number of lines between the dialog's borders. A small
// margin shows that this is a dialog, unless the screen is very low.
func (m model) newTableLines() int {
	if m.height < 16 {
		return maxInt(1, m.height-5)
	}
	return m.height - 7
}

// newTableMessage is what stands below the form or the SQL: a question, an
// error or help. It leaves room for at least one line above.
func (m model) newTableMessage(w int, question, help string) []string {
	switch {
	case m.newTable.confirm:
		return []string{st.warn.Render(fit(question, w))}
	case m.statusKind == stErr && m.status != "":
		lines := m.dialogError(w)
		return lines[:clamp(m.newTableLines()-4, 1, len(lines))]
	}
	return []string{st.muted.Render(fit(help, w))}
}

func (m model) viewNewTable() string {
	if m.newTable.review {
		return m.viewReview()
	}
	s := m.newTable
	w := m.dialogWidth(100)
	iw := w - 4
	msg := m.newTableMessage(iw, "Discard this table? (y/n)", s.help())

	// Lines that are always there: name, STRICT, column titles.
	rows := m.newTableLines() - 3 - len(msg) - 2
	spaced := rows >= 3
	if !spaced {
		rows += 2
	}
	rows = clamp(rows, 1, len(s.cols))
	start := clamp(s.row-rows/2, 0, len(s.cols)-rows)

	name := st.accent.Render(gl.Prompt+" ") + inputCell(s.name, s.row == rowTableName, iw-14)
	body := []string{
		st.muted.Render("Table name  ") + name,
		st.muted.Render("Options     ") + checkbox(s.strict, s.row == rowStrict, false) + st.text.Render(" STRICT") +
			st.muted.Render("  needs SQLite 3.37 or newer to open this file"),
	}
	if spaced {
		body = append(body, "")
	}

	titles := []string{"Name", "Type", "Key", "Required", "Unique", "Default"}
	typeW, gap := 14, "  "
	if iw < 64 {
		titles[fieldRequired], titles[fieldUnique] = "Req", "Unq"
		typeW, gap = 7, " "
	}
	widths := make([]int, fieldCount)
	rest := iw - 2 - (fieldCount-1)*len(gap) - typeW
	for f := fieldKey; f <= fieldUnique; f++ {
		widths[f] = len(titles[f])
		rest -= widths[f]
	}
	rest = maxInt(rest, 6)
	widths[fieldName], widths[fieldType], widths[fieldDefault] = rest-rest/2, typeW, rest/2

	line := func(cells []string) string { return strings.Join(cells, gap) }
	cells := make([]string, fieldCount)
	for f, t := range titles {
		style := st.muted
		if s.row >= 0 && f == s.field {
			style = st.header.Underline(true)
		}
		cells[f] = style.Render(t) + strings.Repeat(" ", maxInt(0, widths[f]-len(t)))
	}
	body = append(body, "  "+line(cells))

	single := s.spec().singleKey()
	for i := start; i < start+rows; i++ {
		c := s.cols[i]
		on := func(f int) bool { return i == s.row && f == s.field }
		cells := []string{
			inputCell(c.name, on(fieldName), widths[fieldName]),
			inputCell(c.typ, on(fieldType), widths[fieldType]),
			checkbox(c.key, on(fieldKey), false),
			checkbox(c.required || c.key, on(fieldRequired), c.key),
			checkbox(c.unique || i == single, on(fieldUnique), i == single),
			inputCell(c.def, on(fieldDefault), widths[fieldDefault]),
		}
		for f := fieldKey; f <= fieldUnique; f++ {
			cells[f] = padLine(cells[f], widths[f])
		}
		mark := "  "
		if i == s.row {
			mark = st.accent.Render(gl.Prompt + " ")
		}
		body = append(body, mark+line(cells))
	}
	if spaced {
		var more []string
		if start > 0 {
			more = append(more, fmt.Sprintf("%s %d more", gl.Up, start))
		}
		if n := len(s.cols) - start - rows; n > 0 {
			more = append(more, fmt.Sprintf("%s %d more", gl.Down, n))
		}
		body = append(body, st.muted.Render("  "+strings.Join(more, "   ")))
	}
	body = append(body, msg...)

	hints := keyHints("tab", "next", gl.ArrowsUD, "row", "ctrl+a", "add", "ctrl+d", "remove", "ctrl+s", "SQL", "esc", "cancel")
	if s.confirm {
		hints = keyHints("y", "discard", "n/esc", "continue")
	}
	return dialogBox("New table", hints, body, w, st.dialogB)
}

// inputCell draws an input in w cells; only the current one has a cursor.
func inputCell(ti textinput.Model, current bool, w int) string {
	if !current {
		return st.text.Render(fit(clean(ti.Value()), w))
	}
	sizeInput(&ti, w-1)
	return padLine(ti.View(), w)
}

// checkbox draws a box; implied ones follow from another setting.
func checkbox(on, current, implied bool) string {
	s := "[ ]"
	if on {
		s = "[x]"
	}
	var style lipgloss.Style
	switch {
	case current:
		style = st.cellSel
	case implied:
		style = st.muted
	default:
		style = st.text
	}
	return style.Render(s)
}

// help explains the current field in one line of at most 72 cells.
func (s *newTableState) help() string {
	switch s.row {
	case rowTableName:
		return "Name of the new table. Tab moves on."
	case rowStrict:
		return "Space toggles. STRICT refuses values that do not fit the column type."
	}
	t := s.spec()
	c := t.Cols[s.row]
	switch s.field {
	case fieldName:
		return "Column name. ctrl+a adds a column below, ctrl+d removes this one."
	case fieldType:
		if c.Type == "" || listedType(c.Type) {
			return "Left/Right choose a type. Or type one, such as DATE or VARCHAR(20)."
		}
		return "Your own type. Clear it to choose with Left/Right again."
	case fieldKey:
		if t.autoKey() == s.row {
			return "Space toggles. A single INTEGER key is numbered automatically."
		}
		return "Space toggles. Several ticked columns form one key together."
	case fieldRequired:
		if c.Key {
			return "Follows from the key: key columns always have a value."
		}
		return "Space toggles. NOT NULL: the column must have a value."
	case fieldUnique:
		if t.singleKey() == s.row {
			return "Follows from the key: a single key column is always unique."
		}
		return "Space toggles. No two rows may have the same value."
	}
	return "Empty = none. now = current UTC time. (...) = expression. Else a value."
}

const reviewHelp = "Foreign keys, CHECK and generated columns can be added here."

func (m *model) sizeArea() {
	w := m.dialogWidth(100) - 4
	m.newTable.area.SetWidth(w)
	m.newTable.area.SetHeight(maxInt(1, m.newTableLines()-1-len(m.newTableMessage(w, "", ""))))
}

func (m model) viewReview() string {
	w := m.dialogWidth(100)
	m.sizeArea()
	body := strings.Split(m.newTable.area.View(), "\n")
	body = append(body, "")
	body = append(body, m.newTableMessage(w-4, "Your changes to the SQL will be lost. Go back to the form? (y/n)", reviewHelp)...)
	hints := keyHints("ctrl+s", "create the table", "esc", "back to the form")
	if m.newTable.confirm {
		hints = keyHints("y", "go back", "n/esc", "continue")
	}
	return dialogBox("New table: SQL", hints, body, w, st.dialogB)
}

// ---------- types ----------

var (
	formTypes   = []string{"INTEGER", "REAL", "TEXT", "BLOB", "NUMERIC"}
	strictTypes = []string{"INTEGER", "REAL", "TEXT", "BLOB", "ANY"}

	// A type name as in SQLite's grammar: words, then one or two numbers.
	typeRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*( +[A-Za-z_][A-Za-z0-9_]*)*( *\( *[+-]?[0-9]+ *(, *[+-]?[0-9]+ *)?\))?$`)
	wordRe = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
)

// listedType reports whether Left and Right can choose the type.
func listedType(s string) bool {
	s = strings.ToUpper(strings.TrimSpace(s))
	return contains(formTypes, s) || contains(strictTypes, s)
}

func nextType(cur string, forward, strict bool) string {
	list := formTypes
	if strict {
		list = strictTypes
	}
	n := len(list)
	for i, t := range list {
		if strings.EqualFold(t, strings.TrimSpace(cur)) {
			if forward {
				return list[(i+1)%n]
			}
			return list[(i+n-1)%n]
		}
	}
	if forward {
		return list[0]
	}
	return list[n-1]
}

// affinity applies SQLite's rules, in SQLite's order.
func affinity(typ string) string {
	typ = strings.ToUpper(typ)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(typ, w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("INT"):
		return "INTEGER"
	case has("CHAR", "CLOB", "TEXT"):
		return "TEXT"
	case typ == "" || has("BLOB"):
		return "BLOB"
	case has("REAL", "FLOA", "DOUB"):
		return "REAL"
	}
	return "NUMERIC"
}

// ---------- SQL generation ----------

type columnSpec struct {
	Name, Type, Default   string
	Key, Required, Unique bool
}

type tableSpec struct {
	Name   string
	Strict bool
	Cols   []columnSpec
}

func (t tableSpec) equal(o tableSpec) bool {
	if t.Name != o.Name || t.Strict != o.Strict || len(t.Cols) != len(o.Cols) {
		return false
	}
	for i := range t.Cols {
		if t.Cols[i] != o.Cols[i] {
			return false
		}
	}
	return true
}

// singleKey is the only key column, or -1 when there is none or several.
func (t tableSpec) singleKey() int {
	at := -1
	for i, c := range t.Cols {
		if c.Key {
			if at >= 0 {
				return -1
			}
			at = i
		}
	}
	return at
}

// autoKey is the column that becomes the rowid, or -1. SQLite does this only
// for the exact type INTEGER, not for INT.
func (t tableSpec) autoKey() int {
	if i := t.singleKey(); i >= 0 && strings.EqualFold(t.Cols[i].Type, "INTEGER") {
		return i
	}
	return -1
}

// formError is a mistake in the form and the field to go to.
type formError struct {
	Text       string
	Row, Field int
}

func (t tableSpec) check() *formError {
	switch {
	case t.Name == "":
		return &formError{"Please enter a table name.", rowTableName, 0}
	case strings.HasPrefix(asciiLower(t.Name), "sqlite_"):
		return &formError{"Names starting with sqlite_ are reserved for SQLite.", rowTableName, 0}
	}
	seen := map[string]bool{}
	for i, c := range t.Cols {
		if c.Name == "" {
			return &formError{fmt.Sprintf("Column %d has no name. Enter one, or remove the column with ctrl+d.", i+1), i, fieldName}
		}
		// SQLite ignores case only for ASCII letters in names.
		if seen[asciiLower(c.Name)] {
			return &formError{fmt.Sprintf("Column %s exists twice.", c.Name), i, fieldName}
		}
		seen[asciiLower(c.Name)] = true
		if err := checkType(c, t.Strict); err != "" {
			return &formError{err, i, fieldType}
		}
		if i == t.autoKey() && strings.TrimSpace(c.Default) != "" {
			return &formError{fmt.Sprintf("Column %s is numbered automatically; SQLite would ignore the default.", c.Name), i, fieldDefault}
		}
	}
	return nil
}

func checkType(c columnSpec, strict bool) string {
	if strict {
		switch strings.ToUpper(c.Type) {
		case "INT", "INTEGER", "REAL", "TEXT", "BLOB", "ANY":
			return ""
		}
		return fmt.Sprintf("Column %s: STRICT tables allow only INT, INTEGER, REAL, TEXT, BLOB and ANY.", c.Name)
	}
	if c.Type == "" {
		return ""
	}
	if !typeRe.MatchString(c.Type) {
		return fmt.Sprintf("Column %s: a type is one or more words, optionally with a length such as (20) or (10,2).", c.Name)
	}
	// A keyword would end the type and start a constraint, for example
	// TEXT UNIQUE. The exceptions are for TIMESTAMP WITH TIME ZONE.
	for _, w := range wordRe.FindAllString(c.Type, -1) {
		if u := strings.ToUpper(w); sqliteKeywords[u] && u != "WITH" && u != "WITHOUT" {
			return fmt.Sprintf("Column %s: %s is not part of a type. Constraints can be added in the next step.", c.Name, u)
		}
	}
	return ""
}

// sql writes the statement, one column per line. It has no semicolon, so that
// table options can be added at the end.
func (t tableSpec) sql() string {
	var lines, keys []string
	auto, single := t.autoKey(), t.singleKey()
	for i, c := range t.Cols {
		l := quoteName(c.Name)
		if c.Type != "" {
			l += " " + c.Type
		}
		if i == auto {
			lines = append(lines, l+" PRIMARY KEY")
			continue
		}
		// Without NOT NULL SQLite accepts NULL in key columns.
		if c.Key || c.Required {
			l += " NOT NULL"
		}
		switch {
		case i == single:
			l += " PRIMARY KEY"
		case c.Unique:
			l += " UNIQUE"
		}
		if d := defaultSQL(c.Default, c.Type); d != "" {
			l += " DEFAULT " + d
		}
		if c.Key && single < 0 {
			keys = append(keys, quoteName(c.Name))
		}
		lines = append(lines, l)
	}
	if len(keys) > 0 {
		lines = append(lines, "PRIMARY KEY ("+strings.Join(keys, ", ")+")")
	}
	s := "CREATE TABLE " + quoteName(t.Name) + " (\n  " + strings.Join(lines, ",\n  ") + "\n)"
	if t.Strict {
		s += " STRICT"
	}
	return s
}

var (
	plainNameRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	textLiteralRe = regexp.MustCompile(`^'([^']|'')*'$`)
	blobLiteralRe = regexp.MustCompile(`^[xX]'([0-9A-Fa-f]{2})*'$`)
	hexNumberRe   = regexp.MustCompile(`^[+-]?0[xX][0-9A-Fa-f]{1,16}$`)
)

// quoteName quotes only where SQLite needs it: the statement is stored as
// written and stays readable in the DDL view.
func quoteName(s string) string {
	if plainNameRe.MatchString(s) && !sqliteKeywords[strings.ToUpper(s)] {
		return s
	}
	return quote(s)
}

// defaultSQL turns the Default field into SQL; "" means no default. SQLite
// takes a bare word as text without complaint, so text is always quoted.
func defaultSQL(s, typ string) string {
	v := strings.TrimSpace(s)
	aff := affinity(typ)
	upper := strings.ToUpper(v)
	switch upper {
	case "":
		return ""
	case "NOW":
		return "CURRENT_TIMESTAMP"
	case "NULL", "CURRENT_TIMESTAMP", "CURRENT_DATE", "CURRENT_TIME":
		return upper
	case "TRUE", "FALSE":
		if aff != "TEXT" { // would become 1 or 0 there
			return upper
		}
	}
	if textLiteralRe.MatchString(v) || blobLiteralRe.MatchString(v) || parenthesised(v) {
		return v
	}
	switch {
	case aff == "TEXT":
		// Unquoted, 007 would become 7.
	case aff == "BLOB" || strings.EqualFold(typ, "ANY"):
		// Such columns keep what they get. As in typedInput, only text
		// that is exactly how a number is written is a number.
		if n, ok := parseNumber(v); ok && plainText(n) == v {
			return v
		}
	case integerRe.MatchString(v) || realRe.MatchString(v) || hexNumberRe.MatchString(v):
		return v
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// parenthesised reports whether s is one expression in parentheses. "(a) or
// (b)" is not.
func parenthesised(s string) bool {
	tokens, err := sqlTokens(s)
	if err != nil || len(tokens) < 3 || tokens[0].Text != "(" {
		return false
	}
	depth := 0
	for i, t := range tokens {
		switch t.Text {
		case "(":
			depth++
		case ")":
			depth--
		case ";":
			return false
		}
		if depth == 0 {
			return i == len(tokens)-1 && t.Pos+1 == len(s)
		}
	}
	return false
}

func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// sqliteKeywords is the list from sqlite.org/lang_keywords.html, with TRUE
// and FALSE, which mean a value wherever no column has that name.
var sqliteKeywords = map[string]bool{"TRUE": true, "FALSE": true}

func init() {
	for _, k := range strings.Fields(`ABORT ACTION ADD AFTER ALL ALTER ALWAYS ANALYZE
		AND AS ASC ATTACH AUTOINCREMENT BEFORE BEGIN BETWEEN BY CASCADE CASE CAST
		CHECK COLLATE COLUMN COMMIT CONFLICT CONSTRAINT CREATE CROSS CURRENT
		CURRENT_DATE CURRENT_TIME CURRENT_TIMESTAMP DATABASE DEFAULT DEFERRABLE
		DEFERRED DELETE DESC DETACH DISTINCT DO DROP EACH ELSE END ESCAPE EXCEPT
		EXCLUDE EXCLUSIVE EXISTS EXPLAIN FAIL FILTER FIRST FOLLOWING FOR FOREIGN
		FROM FULL GENERATED GLOB GROUP GROUPS HAVING IF IGNORE IMMEDIATE IN INDEX
		INDEXED INITIALLY INNER INSERT INSTEAD INTERSECT INTO IS ISNULL JOIN KEY
		LAST LEFT LIKE LIMIT MATCH MATERIALIZED NATURAL NO NOT NOTHING NOTNULL NULL
		NULLS OF OFFSET ON OR ORDER OTHERS OUTER OVER PARTITION PLAN PRAGMA
		PRECEDING PRIMARY QUERY RAISE RANGE RECURSIVE REFERENCES REGEXP REINDEX
		RELEASE RENAME REPLACE RESTRICT RETURNING RIGHT ROLLBACK ROW ROWS SAVEPOINT
		SELECT SET TABLE TEMP TEMPORARY THEN TIES TO TRANSACTION TRIGGER UNBOUNDED
		UNION UNIQUE UPDATE USING VACUUM VALUES VIEW VIRTUAL WHEN WHERE WINDOW WITH
		WITHOUT`) {
		sqliteKeywords[k] = true
	}
}

// ---------- checking the statement ----------

type sqlToken struct {
	Text string
	Pos  int
}

func (t sqlToken) is(word string) bool { return strings.EqualFold(t.Text, word) }

// sqlTokens splits SQL like SQLite's own tokenizer, without spaces and
// comments. Where the two could disagree about the end of a token it returns
// an error, so nothing can hide from the checks below.
func sqlTokens(s string) ([]sqlToken, error) {
	var out []sqlToken
	for i := 0; i < len(s); {
		start, c := i, s[i]
		// skip moves behind the next end marker.
		skip := func(from int, end, what string) error {
			n := strings.Index(s[from:], end)
			if n < 0 {
				return fmt.Errorf("%s is not closed", what)
			}
			i = from + n + len(end)
			return nil
		}
		var err error
		switch {
		case strings.IndexByte(" \t\n\f\r", c) >= 0:
			i++
			continue
		case strings.HasPrefix(s[i:], "--"):
			if skip(i, "\n", "") != nil {
				i = len(s)
			}
			continue
		case strings.HasPrefix(s[i:], "/*"):
			if err = skip(i+2, "*/", "a comment"); err != nil {
				return nil, err
			}
			continue
		case c == '\'' || c == '"' || c == '`':
			// A doubled quote stands for the character itself.
			for i++; ; i++ {
				if err = skip(i, s[start:start+1], "a quote ("+string(rune(c))+")"); err != nil {
					return nil, err
				}
				if i >= len(s) || s[i] != c {
					break
				}
			}
		case c == '[':
			err = skip(i+1, "]", "a bracket ([)")
		case c == '?' || c == ':' || c == '@' || c == '#' || c == '$':
			// SQLite reads $x(') as one token, quote included.
			return nil, fmt.Errorf("%q is not allowed here: parameters have no value", c)
		case c == 0:
			return nil, errors.New("the text contains a zero byte")
		case isWordByte(c):
			for i < len(s) && (isWordByte(s[i]) || s[i] == '$') {
				i++
			}
		default:
			i++
		}
		if err != nil {
			return nil, err
		}
		out = append(out, sqlToken{s[start:i], start})
	}
	return out, nil
}

func isWordByte(c byte) bool {
	return c == '_' || c >= 0x80 || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// checkCreateTable returns the statement without the semicolon and what
// follows it, or an error if the text is not a single CREATE TABLE in main.
//
// This has to happen before execution: the driver runs all statements of a
// text, and a COMMIT among them would end the transaction that createTable
// relies on.
func checkCreateTable(text string) (string, error) {
	tokens, err := sqlTokens(text)
	if err != nil {
		return "", err
	}
	stmt := text
	for i, t := range tokens {
		if t.Text != ";" {
			continue
		}
		for _, rest := range tokens[i:] {
			if rest.Text != ";" {
				return "", errors.New("only one statement can be run; there is more after the semicolon")
			}
		}
		stmt, tokens = text[:t.Pos], tokens[:i]
		break
	}
	// at avoids index checks: behind the end there is an empty token.
	at := func(i int) sqlToken {
		if i < len(tokens) {
			return tokens[i]
		}
		return sqlToken{}
	}
	switch {
	case at(0).is("CREATE") && (at(1).is("TEMP") || at(1).is("TEMPORARY")):
		return "", errors.New("a temporary table would be gone after closing the program")
	case at(0).is("CREATE") && at(1).is("VIRTUAL"):
		return "", errors.New("virtual tables cannot be created here")
	case !at(0).is("CREATE") || !at(1).is("TABLE"):
		return "", errors.New("only a CREATE TABLE statement can be run here")
	}
	name := 2
	if at(2).is("IF") && at(3).is("NOT") && at(4).is("EXISTS") {
		name = 5
	}
	if at(name+1).Text == "." {
		if schema := strings.Trim(at(name).Text, "\"'`[]"); !strings.EqualFold(schema, "main") {
			return "", fmt.Errorf("the table must be in the open database (main), not in %s", schema)
		}
		name += 2
	}
	switch {
	case at(name + 1).is("AS"):
		// The copy would have no keys, constraints or defaults, and a
		// long SELECT could not be stopped.
		return "", errors.New("CREATE TABLE ... AS SELECT is not supported; it would lose keys, constraints and defaults")
	case at(name+1).Text != "(":
		return "", errors.New("the table name must be followed by a list of columns in parentheses")
	}
	return stmt, nil
}

// ---------- creating ----------

func checkTableName(db *sql.DB, name string) tea.Cmd {
	return func() tea.Msg {
		// Triggers have names of their own.
		var kind string
		err := db.QueryRow(`SELECT type FROM main.sqlite_schema
			WHERE name = ? COLLATE NOCASE AND type <> 'trigger'`, name).Scan(&kind)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
		return nameCheckedMsg{Taken: kind, Err: err}
	}
}

func createTable(db *sql.DB, text string) tea.Cmd {
	return func() tea.Msg {
		ref, err := runCreateTable(context.Background(), db, text)
		return tableCreatedMsg{Name: ref.Name, WithoutRowid: ref.WithoutRowid, Err: err}
	}
}

// runCreateTable commits only if the statement added one table and nothing
// else changed.
func runCreateTable(ctx context.Context, db *sql.DB, text string) (tableRef, error) {
	fail := func(err error) (tableRef, error) { return tableRef{}, err }
	stmt, err := checkCreateTable(text)
	if err != nil {
		return fail(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	defer tx.Rollback()
	before, err := readSchema(ctx, tx)
	if err != nil {
		return fail(err)
	}
	if _, err := tx.ExecContext(ctx, stmt); err != nil {
		return fail(err)
	}
	after, err := readSchema(ctx, tx)
	if err != nil {
		return fail(err)
	}
	name, err := newTableIn(before, after)
	if err != nil {
		return fail(err)
	}
	ref := tableRef{Name: name, Kind: kindTable}
	if err := tx.QueryRowContext(ctx, `SELECT wr FROM pragma_table_list WHERE schema = 'main' AND name = ?`,
		name).Scan(&ref.WithoutRowid); err != nil {
		return fail(err)
	}
	return ref, tx.Commit()
}

type schemaRow struct {
	Type, Name, Table string
	Root              int64
	SQL               sql.NullString
}

// schemaState is everything a CREATE TABLE could change by mistake.
type schemaState struct {
	Rows     map[schemaRow]int
	Settings string
}

func readSchema(ctx context.Context, tx *sql.Tx) (schemaState, error) {
	s := schemaState{Rows: map[schemaRow]int{}}
	var b strings.Builder
	// The temporary schema comes first: reading it can add "temp" to the
	// database list.
	for _, q := range []string{
		"SELECT count(*) FROM temp.sqlite_schema",
		"SELECT group_concat(name || '=' || file, '|') FROM pragma_database_list",
		"PRAGMA main.user_version", "PRAGMA main.application_id", "PRAGMA main.journal_mode",
		"PRAGMA main.synchronous", "PRAGMA main.auto_vacuum", "PRAGMA foreign_keys",
		"PRAGMA defer_foreign_keys", "PRAGMA recursive_triggers", "PRAGMA writable_schema",
		"PRAGMA query_only",
	} {
		var v any
		if err := tx.QueryRowContext(ctx, q).Scan(&v); err != nil {
			return s, err
		}
		fmt.Fprintf(&b, "%s: %v\n", q, v)
	}
	s.Settings = b.String()

	rows, err := tx.QueryContext(ctx, "SELECT type, name, tbl_name, COALESCE(rootpage, 0), sql FROM main.sqlite_schema")
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var r schemaRow
		if err := rows.Scan(&r.Type, &r.Name, &r.Table, &r.Root, &r.SQL); err != nil {
			return s, err
		}
		s.Rows[r]++
	}
	return s, rows.Err()
}

// newTableIn returns the table that is new in after. Its automatic indexes
// and sqlite_sequence, which SQLite adds for the first AUTOINCREMENT, may be
// new too; any other difference is an error.
func newTableIn(before, after schemaState) (string, error) {
	other := errors.New("the statement did more than create one table; nothing was changed")
	if before.Settings != after.Settings {
		return "", other
	}
	for r, n := range before.Rows {
		if after.Rows[r] != n {
			return "", other
		}
	}
	name := ""
	var indexes []schemaRow
	for r := range after.Rows {
		switch {
		case before.Rows[r] > 0:
		case r.Type == "table" && r.Name == "sqlite_sequence" && r.SQL.String == "CREATE TABLE sqlite_sequence(name,seq)":
		case r.Type == "table" && name == "" && r.Root > 0:
			name = r.Name
		case r.Type == "index" && !r.SQL.Valid && strings.HasPrefix(r.Name, "sqlite_autoindex_"):
			indexes = append(indexes, r)
		default:
			return "", other
		}
	}
	if name == "" {
		return "", errors.New("a table or view with this name already exists")
	}
	for _, r := range indexes {
		if r.Table != name {
			return "", other
		}
	}
	return name, nil
}
