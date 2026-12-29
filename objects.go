package main

// Indexes, triggers and views as objects of their own: their place in the
// table list, and the way from a key press to a changed schema.
//
//   v, t         -->  SQL editor (sqledit.go)  -- ctrl+s --+
//   i            -->  form (newindex.go)  -->  SQL editor --+-->  changeSchema
//   e, x         -->  fetchObject  -->  editor or question --+    (schemachange.go)
//
// handleSchemaDone receives the result of all of them.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// child reports whether the entry stands below its table in the list.
func (t tableRef) child() bool { return t.Kind == kindIndex || t.Kind == kindTrigger }

// same reports whether two entries mean the same object. Triggers have names
// of their own: a trigger can be called like a table.
func (t tableRef) same(o tableRef) bool {
	return t.Name == o.Name && (t.Kind == kindTrigger) == (o.Kind == kindTrigger)
}

// description is the kind in words, for example "index on orders".
func (t tableRef) description() string {
	if t.child() {
		return t.Kind + " on " + clean(t.Parent)
	}
	return t.Kind
}

// addChildren puts indexes and triggers behind their tables. Automatic
// indexes have no SQL and belong to a constraint in the table's DDL.
func addChildren(ctx context.Context, db *sql.DB, tables []tableRef) ([]tableRef, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT name, type, tbl_name FROM main.sqlite_schema
		WHERE type IN ('index', 'trigger') AND sql IS NOT NULL
		ORDER BY type, name COLLATE NOCASE
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	children := map[string][]tableRef{}
	for rows.Next() {
		t := tableRef{Rows: -1}
		if err := rows.Scan(&t.Name, &t.Kind, &t.Parent); err != nil {
			return nil, err
		}
		key := asciiLower(t.Parent)
		children[key] = append(children[key], t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []tableRef
	for _, t := range tables {
		out = append(out, t)
		for _, c := range children[asciiLower(t.Name)] {
			c.Parent = t.Name // the spelling in tbl_name can differ
			out = append(out, c)
		}
	}
	return out, nil
}

// putObject updates the list after a change without reading it again, which
// takes seconds in a large file. old or ref can be nil.
func putObject(tables []tableRef, old, ref *tableRef) []tableRef {
	var out, moved []tableRef
	for _, t := range tables {
		switch {
		case old != nil && t.same(*old), ref != nil && t.same(*ref):
		case old != nil && !old.child() && t.child() && t.Parent == old.Name:
			// The triggers of a changed view stay, those of a deleted
			// one are gone.
			if ref != nil {
				t.Parent = ref.Name
				moved = append(moved, t)
			}
		default:
			out = append(out, t)
		}
	}
	if ref == nil {
		return out
	}
	before := func(t tableRef) bool { // t comes before ref
		if !ref.child() {
			group := t.Name
			if t.child() {
				group = t.Parent
			}
			return asciiLower(group) < asciiLower(ref.Name)
		}
		if t.Kind != ref.Kind {
			return t.Kind < ref.Kind
		}
		return asciiLower(t.Name) < asciiLower(ref.Name)
	}
	at := 0
	if ref.child() {
		for i, t := range out {
			if !t.child() && asciiLower(t.Name) == asciiLower(ref.Parent) {
				at = i + 1
			}
		}
		for at < len(out) && out[at].child() && before(out[at]) {
			at++
		}
	} else {
		for at < len(out) && before(out[at]) {
			at++
		}
	}
	list := append([]tableRef{}, out[:at]...)
	list = append(list, *ref)
	list = append(list, moved...)
	return append(list, out[at:]...)
}

// selectTable moves the cursor of the list to an entry and makes sure that it
// can be seen.
func (m *model) selectTable(ref tableRef) {
	if !strings.Contains(strings.ToLower(ref.Name), strings.ToLower(strings.TrimSpace(m.filterInput.Value()))) {
		m.filterInput.SetValue("") // the filter would hide it
	}
	if ref.child() {
		m.hideChildren = false
	}
	for i, ti := range m.visibleTables() {
		if m.tables[ti].same(ref) {
			m.tableCursor = i
		}
	}
	m.fixTableScroll()
}

func (m model) toggleChildren() model {
	ref, ok := m.cursorTable()
	m.hideChildren = !m.hideChildren
	text := "Indexes and triggers are shown."
	if m.hideChildren {
		text = "Indexes and triggers are hidden."
		if ref.child() {
			ref = tableRef{Name: ref.Parent}
		}
	}
	m.tableCursor = 0
	if ok {
		for i, ti := range m.visibleTables() {
			if m.tables[ti].same(ref) {
				m.tableCursor = i
			}
		}
	}
	m.fixTableScroll()
	m.setStatus(stInfo, text)
	return m
}

// ---------- keys of the table list ----------

// objectKey handles v, i, t, e and x in the table list.
func (m model) objectKey(k string) (tea.Model, tea.Cmd) {
	refuse := func(text string) (tea.Model, tea.Cmd) {
		m.setStatus(stErr, text)
		return m, nil
	}
	if m.readonly {
		return refuse("Not possible: opened with --readonly.")
	}
	if m.loading {
		m.setStatus(stInfo, "Busy, please wait...")
		return m, nil
	}
	m.setStatus(stInfo, "")
	ref, ok := m.cursorTable()

	if k == "e" || k == "x" {
		what := map[string]string{"e": "changed", "x": "deleted"}[k]
		switch {
		case !ok:
			return m, nil
		case ref.Kind != kindView && !ref.child():
			return refuse("Tables cannot be " + what + " here; only views, indexes and triggers.")
		}
		return m.startLoad(fetchObject(m.db, ref, k))
	}

	// New objects belong to the table under the cursor, or to the table of
	// the index or trigger there.
	if ok && ref.child() {
		for _, t := range m.tables {
			if !t.child() && t.Name == ref.Parent {
				ref = t
			}
		}
	}
	switch k {
	case "v":
		return m.openNewView(ref) // ref may be empty
	case "i":
		if !ok || ref.Kind != kindTable {
			return refuse("An index needs an ordinary table; select one first.")
		}
		return m.openNewIndex(ref)
	}
	if !ok || ref.Kind != kindTable && ref.Kind != kindView {
		return refuse("A trigger needs an ordinary table or a view; select one first.")
	}
	return m.openNewTrigger(ref)
}

// ---------- existing objects ----------

// schemaObject is an index, trigger or view as it is stored. A change is
// refused if the stored object is no longer the same.
type schemaObject struct {
	Ref      tableRef
	SQL      string
	Triggers []string // of a view, by name; they are deleted with it
}

// objectMsg is the answer to fetchObject. Key says what to do with it.
type objectMsg struct {
	Obj schemaObject
	Key string // e or x
	Err error
}

func fetchObject(db *sql.DB, ref tableRef, key string) tea.Cmd {
	return func() tea.Msg {
		obj, err := readObject(context.Background(), db, ref)
		return objectMsg{Obj: obj, Key: key, Err: err}
	}
}

// querier is a database or a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func readObject(ctx context.Context, q querier, ref tableRef) (schemaObject, error) {
	obj := schemaObject{Ref: ref}
	err := q.QueryRowContext(ctx, `SELECT sql FROM main.sqlite_schema WHERE type = ? AND name = ? AND sql IS NOT NULL`,
		ref.Kind, ref.Name).Scan(&obj.SQL)
	if errors.Is(err, sql.ErrNoRows) {
		return obj, fmt.Errorf("the %s %s no longer exists; press r in the table list", ref.Kind, ref.Name)
	}
	if err != nil || ref.Kind != kindView {
		return obj, err
	}
	rows, err := q.QueryContext(ctx, `SELECT name FROM main.sqlite_schema
		WHERE type = 'trigger' AND tbl_name = ? COLLATE NOCASE ORDER BY rowid`, ref.Name)
	if err != nil {
		return obj, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return obj, err
		}
		obj.Triggers = append(obj.Triggers, name)
	}
	return obj, rows.Err()
}

// movedOn reports that the user did something else while a dialog of the table
// list was loading. It must not open then: typed text would answer it.
func (m model) movedOn() bool {
	return m.dialog != dlgNone || m.filtering || m.focus != focusTables
}

func (m model) handleObject(msg objectMsg) (tea.Model, tea.Cmd) {
	m.loading = false
	if msg.Err != nil {
		m.setStatus(stErr, "Failed: "+msg.Err.Error())
		return m, nil
	}
	if m.movedOn() {
		return m, nil
	}
	if msg.Key == "x" {
		m.dropObj = msg.Obj
		m.dialog = dlgDrop
		return m, nil
	}
	return m.openEditObject(msg.Obj)
}

// ---------- changing ----------

// startChange runs a schema change that Esc can stop (see stopChange).
func (m model) startChange(c schemaChange) (tea.Model, tea.Cmd) {
	if m.loading {
		m.setStatus(stInfo, "Busy, please wait...")
		return m, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	return m.startLoad(changeSchema(ctx, m.db, c))
}

// stopChange asks SQLite to stop. The dialog stays until the answer arrives:
// the change may be complete already.
func (m *model) stopChange() {
	if m.cancel != nil {
		m.cancel()
		m.setStatus(stInfo, "Stopping...")
	}
}

func (m model) handleSchemaDone(msg schemaDoneMsg) (tea.Model, tea.Cmd) {
	m.loading = false
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	if m.quitting {
		return m, tea.Quit
	}
	old, kind := msg.Change.Old, msg.Change.Kind
	if msg.Err != nil {
		what := "Not created: "
		switch {
		case msg.Change.SQL == "":
			what = "Not deleted: "
		case old != nil:
			what = "Not changed: "
		}
		text := msg.Err.Error()
		if errors.Is(msg.Err, context.Canceled) {
			text = "stopped."
		}
		m.setStatus(stErr, what+text)
		return m, m.refocusDialog()
	}

	m.closeDialog()
	m.dirty = true
	title := strings.ToUpper(kind[:1]) + kind[1:]
	if msg.Change.SQL == "" {
		m.tables = putObject(m.tables, &old.Ref, nil)
		if m.cur.same(old.Ref) {
			m.cur, m.loaded = tableRef{}, false
			m.cols, m.pk, m.rows, m.total = nil, nil, nil, 0
			m.search, m.sort = "", sortOrder{}
		}
		m.moveTableCursor(0) // the list is shorter
		m.setStatus(stOk, title+" "+old.Ref.Name+" deleted.")
		return m, nil
	}

	var oldRef *tableRef
	done := " created."
	if old != nil {
		oldRef, done = &old.Ref, " changed."
	}
	m.tables = putObject(m.tables, oldRef, &msg.Ref)
	m.selectTable(msg.Ref)
	var cmd tea.Cmd
	if kind == kindView {
		var next tea.Model
		next, cmd = m.openTable(msg.Ref)
		m = next.(model)
	}
	m.setStatus(stOk, title+" "+msg.Ref.Name+done)
	return m, cmd
}

// ---------- deleting ----------

func (m model) updateDrop(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.loading {
		if k.String() == "esc" {
			m.stopChange()
		}
		return m, nil
	}
	switch k.String() {
	case "y", "Y":
		m.setStatus(stInfo, "")
		return m.startChange(schemaChange{Kind: m.dropObj.Ref.Kind, Old: &m.dropObj})
	case "n", "N", "esc", "q":
		m.closeDialog()
		m.setStatus(stInfo, "")
	}
	return m, nil
}

func (m model) viewDrop() string {
	w := m.dialogWidth(80)
	iw := w - 4
	obj := m.dropObj
	var end []string
	if n := len(obj.Triggers); n > 0 {
		text := fmt.Sprintf("Its %d triggers are deleted too: ", n)
		if n == 1 {
			text = "Its trigger is deleted too: "
		}
		end = append(end, st.warn.Render(fit(text+clean(strings.Join(obj.Triggers, ", ")), iw)))
	}
	if m.statusKind == stErr && m.status != "" {
		end = append(end, m.dialogError(iw)...)
	}
	if m.loading {
		end = append(end, st.muted.Render(fit("Working"+gl.Ellipsis+" esc stops", iw)))
	} else {
		end = append(end, st.err.Render(fit("Delete the "+obj.Ref.description()+"? There is no undo.", iw)))
	}

	body := []string{st.text.Bold(true).Render(fit(obj.Ref.Display(), iw)), ""}
	lines := strings.Split(strings.ReplaceAll(obj.SQL, "\r\n", "\n"), "\n")
	room := maxInt(1, m.height-9-len(end))
	state := hlNone
	for i, l := range lines {
		if i == room-1 && len(lines) > room {
			body = append(body, st.muted.Render(fmt.Sprintf("%s %d more lines", gl.Ellipsis, len(lines)-i)))
			break
		}
		var hl string
		hl, state = highlightSQL(fit(clean(expandTabs(l)), iw), state)
		body = append(body, hl)
	}
	if m.height >= 14 {
		body = append(body, "")
	}
	body = append(body, end...)
	hints := keyHints("y", "delete", "n/esc", "cancel")
	if m.loading {
		hints = keyHints("esc", "stop")
	}
	return dialogBox("Delete "+obj.Ref.Kind, hints, body, w, st.err)
}
