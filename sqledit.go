package main

// The SQL editor for views, triggers and indexes: one dialog for new objects,
// stored ones, and the statement from the index form. It looks and behaves
// like the SQL review of a new table.
//
//	editor  -- ctrl+s -->  changeSchema  (result: handleSchemaDone)
//	   ^ |
//	   | +---- ctrl+p -->  fetchPreview  -->  table (views only)
//	   +------------------ esc -------------------+
//
// The text area keeps the focus all the time and updateSQL holds keys back
// instead, so nothing has to be restored when a change fails.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
)

type sqlEditState struct {
	kind     string        // kindView, kindTrigger or kindIndex
	old      *schemaObject // the stored object; nil when creating
	fromForm bool          // Esc goes back to the index form
	title    string
	help     string

	area    textarea.Model
	orig    string       // the text at the start, to see if it was edited
	confirm bool         // Esc with edited text: waiting for y/n
	preview *viewPreview // shown instead of the editor
}

const (
	viewSQLHelp    = "ctrl+p shows the first rows; nothing is saved by that."
	triggerSQLHelp = "UPDATE can be INSERT or DELETE instead; then change the name too."
	indexSQLHelp   = "A WHERE at the end limits the index to some rows."
)

// typing reports whether typed text goes to the editor.
func (s *sqlEditState) typing() bool { return !s.confirm && s.preview == nil }

// openSQL shows the text with the cursor behind the first n characters. If
// the editor cannot hold the text unchanged, the current dialog stays.
func (m model) openSQL(s sqlEditState, text string, n int) (tea.Model, tea.Cmd) {
	s.area = newArea()
	s.area.SetValue(text)
	if s.area.Value() != text || s.area.LineCount() >= areaMaxLines {
		m.setStatus(stErr, "Cannot edit: the SQL is too long or has tabs or control characters.")
		return m, nil
	}
	s.orig = text
	cmd := s.area.Focus()
	s.area, _ = s.area.Update(tea.KeyMsg{Type: tea.KeyCtrlHome})
	s.area.SetCursor(n)
	m.sqlDlg = s
	m.dialog = dlgSQL
	m.setStatus(stInfo, "")
	return m, cmd
}

// freeName adds a number if the name is taken. Triggers have names of their
// own; tables, views and indexes share theirs.
func (m model) freeName(base, kind string) string {
	name := base
	for n := 2; ; n++ {
		taken := false
		for _, t := range m.tables {
			if (t.Kind == kindTrigger) == (kind == kindTrigger) && asciiLower(t.Name) == asciiLower(name) {
				taken = true
			}
		}
		if !taken {
			return name
		}
		name = fmt.Sprintf("%s_%d", base, n)
	}
}

func (m model) openNewView(from tableRef) (tea.Model, tea.Cmd) {
	start := "CREATE VIEW " + quoteName(m.freeName("new_view", kindView))
	text := start + " AS\nSELECT 1 AS example"
	if from.Name != "" {
		text = start + " AS\nSELECT *\nFROM " + quoteName(from.Name)
	}
	return m.openSQL(sqlEditState{kind: kindView, title: "New view", help: viewSQLHelp}, text, len([]rune(start)))
}

// openNewTrigger leaves the body empty: SQLite refuses that, so a trigger that
// does nothing cannot be created by accident.
func (m model) openNewTrigger(on tableRef) (tea.Model, tea.Cmd) {
	when, suffix := "AFTER", "_after_update"
	if on.Kind == kindView {
		when, suffix = "INSTEAD OF", "_instead_update"
	}
	start := "CREATE TRIGGER " + quoteName(m.freeName(on.Name+suffix, kindTrigger))
	text := start + "\n" + when + " UPDATE ON " + quoteName(on.Name) + `
BEGIN
  -- Write statements here, each with a semicolon at its end.
  -- NEW.column and OLD.column hold the values.
END`
	s := sqlEditState{kind: kindTrigger, title: "New trigger on " + on.Display(), help: triggerSQLHelp}
	return m.openSQL(s, text, len([]rune(start)))
}

func (m model) openEditObject(obj schemaObject) (tea.Model, tea.Cmd) {
	text, err := editableSQL(obj.SQL)
	if err != nil {
		m.setStatus(stErr, "Cannot edit: "+err.Error())
		return m, nil
	}
	help := map[string]string{kindView: viewSQLHelp, kindTrigger: triggerSQLHelp, kindIndex: indexSQLHelp}[obj.Ref.Kind]
	s := sqlEditState{kind: obj.Ref.Kind, old: &obj, title: "Edit " + obj.Ref.Kind + " " + obj.Ref.Display(), help: help}
	return m.openSQL(s, text, 0)
}

// openIndexSQL shows the statement from the index form. Esc goes back to the
// form (dialog dlgNewIndex), whose state is still in m.newIndex.
func (m model) openIndexSQL(text string) (tea.Model, tea.Cmd) {
	return m.openSQL(sqlEditState{kind: kindIndex, fromForm: true, title: "New index: SQL", help: indexSQLHelp}, text, 0)
}

// ---------- key handling ----------

func (m model) updateSQL(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := &m.sqlDlg
	if k.Type == tea.KeyRunes && len(k.Runes) > 1 {
		k.Paste = true // text that arrives in one piece, such as "esc", is not a key
	}
	key := k.String()
	if m.loading {
		if key == "esc" {
			m.stopChange()
		}
		return m, nil
	}
	if s.confirm {
		switch key {
		case "y", "Y":
			m = m.leaveSQL()
			return m, m.refocusDialog()
		case "n", "N", "esc":
			s.confirm = false
		}
		return m, nil
	}
	m.setStatus(stInfo, "")
	if key == "ctrl+s" {
		s.preview = nil // an error is shown below the SQL
		return m.saveSQL()
	}
	if s.preview != nil {
		if key == "esc" || key == "enter" || key == "ctrl+p" {
			s.preview = nil
		}
		return m, nil
	}
	switch {
	case key == "esc":
		if s.area.Value() == s.orig {
			m = m.leaveSQL()
			return m, m.refocusDialog()
		}
		s.confirm = true
		return m, nil
	case key == "ctrl+p" && s.kind == kindView:
		ctx, cancel := context.WithCancel(context.Background())
		m.cancel = cancel
		return m.startLoad(fetchPreview(ctx, m.db, s.area.Value(), s.old))
	}
	m.sizeSQL()
	return m, m.updateSQLArea(&s.area, k)
}

func (m model) leaveSQL() model {
	form := m.sqlDlg.fromForm
	m.closeDialog()
	m.sqlDlg = sqlEditState{}
	m.setStatus(stInfo, "")
	if form {
		m.dialog = dlgNewIndex
	}
	return m
}

func (m model) saveSQL() (tea.Model, tea.Cmd) {
	s := &m.sqlDlg
	text := s.area.Value()
	if s.old != nil && text == s.orig {
		m = m.leaveSQL()
		m.setStatus(stInfo, "No change.")
		return m, nil
	}
	if s.kind == kindTrigger && emptyBody(text) {
		m.setStatus(stErr, "The trigger does nothing yet: write a statement between BEGIN and END.")
		return m, nil
	}
	return m.startChange(schemaChange{Kind: s.kind, SQL: text, Old: s.old})
}

// emptyBody finds the one mistake the template leads to. SQLite would only
// say: near "END": syntax error.
func emptyBody(text string) bool {
	tokens, err := sqlTokens(text)
	for len(tokens) > 0 && tokens[len(tokens)-1].Text == ";" {
		tokens = tokens[:len(tokens)-1]
	}
	n := len(tokens)
	return err == nil && n >= 2 && tokens[n-2].is("BEGIN") && tokens[n-1].is("END")
}

func (m model) forwardSQL(msg tea.Msg) (tea.Model, tea.Cmd) {
	s := &m.sqlDlg
	p, ok := msg.(previewMsg)
	if !ok {
		var cmd tea.Cmd
		s.area, cmd = s.area.Update(msg)
		return m, cmd
	}
	m.loading = false
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	if m.quitting {
		return m, tea.Quit
	}
	switch {
	case errors.Is(p.Err, context.Canceled):
		m.setStatus(stErr, "Preview stopped.")
	case p.Err != nil:
		m.setStatus(stErr, "No preview: "+p.Err.Error())
	default:
		m.setStatus(stInfo, "")
		s.preview = &p.Preview
	}
	return m, nil
}

// focusSQL has nothing to do: the editor never loses the focus.
func (m model) focusSQL() tea.Cmd { return nil }

// ---------- drawing ----------

func (m model) sqlMessage(w int) []string {
	s := &m.sqlDlg
	if m.loading {
		text := "Working... esc stops"
		if m.status != "" {
			text = clean(m.status) // Stopping...
		}
		return []string{st.warn.Render(fit(text, w))}
	}
	question := "Discard your changes? (y/n)"
	if s.old == nil && !s.fromForm {
		question = "Discard this SQL? (y/n)"
	}
	// One line of the SQL stays; on a low screen the reason matters more.
	return m.editorMessage(w, m.newTableLines()-2, s.confirm, question, s.help)
}

func (m *model) sizeSQL() {
	w := m.dialogWidth(100) - 4
	m.sqlDlg.area.SetWidth(w)
	m.sqlDlg.area.SetHeight(maxInt(1, m.newTableLines()-1-len(m.sqlMessage(w))))
}

func (m model) viewSQL() string {
	s := &m.sqlDlg
	w := m.dialogWidth(100)
	save := "create"
	if s.old != nil {
		save = "save changes"
	}
	if s.preview != nil {
		lines, note := previewTable(*s.preview, w-4, m.newTableLines()-2)
		body := append(lines, "", st.muted.Render(fit(note, w-4)))
		return dialogBox(s.title+": preview", keyHints("esc", "back", "ctrl+s", save), body, w, st.dialogB)
	}

	// The height changes with the message, so scroll to the cursor again.
	// The text area does that within the lines of its last View.
	m.sizeSQL()
	s.area.View()
	s.area, _ = s.area.Update(nil)
	pairs := []string{"ctrl+s", save, "esc", "close"}
	if s.fromForm {
		pairs[3] = "back to the form"
	}
	if s.kind == kindView {
		pairs = append(pairs, "ctrl+p", "preview")
	}
	switch {
	case m.loading:
		pairs = []string{"esc", "stop"}
	case s.confirm:
		pairs = []string{"y", "discard", "n/esc", "continue"}
	}
	if m.loading || s.confirm {
		s.area.Blur() // this copy only: no cursor where typing does nothing
	}
	body := append(strings.Split(s.area.View(), "\n"), "")
	body = append(body, m.sqlMessage(w-4)...)
	return dialogBox(s.title, keyHints(pairs...), body, w, st.dialogB)
}

// previewTable draws the rows in exactly h lines of at most w cells. The note
// says what is not shown.
func previewTable(p viewPreview, w, h int) (lines []string, note string) {
	const gap, narrow = 2, 6 // a column is cut to narrow before another is left out
	var widths []int
	used := -gap
	for i, name := range p.Cols {
		cw := maxInt(1, width(clean(name)))
		for _, r := range p.Rows {
			cw = maxInt(cw, width(clean(r[i])))
		}
		if used += gap + minInt(cw, narrow); used > w && i > 0 {
			break
		}
		widths = append(widths, minInt(cw, w))
	}
	for { // take the space from the widest column
		sum, widest := gap*(len(widths)-1), 0
		for i, cw := range widths {
			sum += cw
			if cw > widths[widest] {
				widest = i
			}
		}
		if sum <= w {
			break
		}
		widths[widest]--
	}
	line := func(cells []string) string {
		var out []string
		for i, cw := range widths {
			out = append(out, fit(clean(cells[i]), cw))
		}
		return strings.Join(out, strings.Repeat(" ", gap))
	}

	lines = []string{st.header.Render(line(p.Cols))}
	n := clamp(h-1, 0, len(p.Rows))
	for _, r := range p.Rows[:n] {
		lines = append(lines, st.text.Render(line(r)))
	}
	for len(lines) < h {
		lines = append(lines, "")
	}
	note = fmt.Sprintf("%d rows", n)
	switch {
	case len(p.Rows) == 0:
		note = "no rows"
	case n < len(p.Rows) || p.More:
		note = fmt.Sprintf("first %d rows", n)
	case n == 1:
		note = "1 row"
	}
	if len(widths) < len(p.Cols) {
		note += fmt.Sprintf(", %d of %d columns", len(widths), len(p.Cols))
	}
	return lines, note
}
