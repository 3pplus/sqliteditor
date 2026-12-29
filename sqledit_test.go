package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func sqlText(m model) string { return m.sqlDlg.area.Value() }

func sendMsg(m model, msg tea.Msg) model {
	next, _ := m.Update(msg)
	return next.(model)
}

// setSQL replaces the text as if it had been typed.
func setSQL(m model, text string) model {
	m.sqlDlg.area.SetValue(text)
	return m
}

func hasEntry(m model, kind, name string) bool {
	for _, x := range m.tables {
		if x.Kind == kind && x.Name == name {
			return true
		}
	}
	return false
}

func TestSQLNewView(t *testing.T) {
	m := pressRun(t, onEntry(t, objectModel(t, false), kindTable, "orders"), "v")
	if want := "CREATE VIEW new_view AS\nSELECT *\nFROM orders"; m.dialog != dlgSQL || sqlText(m) != want {
		t.Fatalf("dialog %v: %s", m.dialog, sqlText(m))
	}
	m = pressRun(t, m, "_a") // the cursor is behind the name
	if !strings.HasPrefix(sqlText(m), "CREATE VIEW new_view_a AS\n") {
		t.Fatal(sqlText(m))
	}
	m = pressRun(t, m, "ctrl+s")
	if m.dialog != dlgNone || m.cur.Name != "new_view_a" || !m.loaded || len(m.rows) != 2 {
		t.Fatalf("after saving: %s, table %s", m.status, m.cur.Name)
	}

	// Without a table, and with names that are taken in any spelling.
	m.tables = []tableRef{{Name: "New_View", Kind: kindIndex}, {Name: "new_view_2", Kind: kindTable}, {Name: "new_view_3", Kind: kindTrigger}}
	next, _ := m.openNewView(tableRef{})
	if got := sqlText(next.(model)); got != "CREATE VIEW new_view_3 AS\nSELECT 1 AS example" {
		t.Error(got)
	}
}

func TestSQLNewTrigger(t *testing.T) {
	m := pressRun(t, onEntry(t, objectModel(t, false), kindTable, "orders"), "t")
	if !strings.HasPrefix(sqlText(m), "CREATE TRIGGER orders_after_update\nAFTER UPDATE ON orders\nBEGIN\n") {
		t.Fatal(sqlText(m))
	}
	// Without a statement nothing is sent to SQLite, renamed or not.
	for _, key := range []string{"ctrl+s", "2", ";"} {
		var cmd tea.Cmd
		m, _ = pressNew(m, key)
		m, cmd = pressNew(m, "ctrl+s")
		if m.loading || cmd != nil || !strings.Contains(m.viewSQL(), "between BEGIN and END") {
			t.Fatalf("empty body: %s", m.status)
		}
	}
	for _, event := range []string{"UPDATE", "INSERT", "DELETE"} {
		m := pressRun(t, onEntry(t, objectModel(t, false), kindTable, "orders"), "t")
		text := strings.Replace(sqlText(m), "UPDATE", event, 1)
		text = strings.Replace(text, "\nEND", "\n  INSERT INTO audit VALUES('x');\nEND", 1)
		m = pressRun(t, setSQL(m, text), "ctrl+s")
		if m.dialog != dlgNone || !hasEntry(m, kindTrigger, "orders_after_update") {
			t.Errorf("%s: %s", event, m.status)
		}
		// The next one gets another name.
		if m = pressRun(t, m, "t"); !strings.HasPrefix(sqlText(m), "CREATE TRIGGER orders_after_update_2\n") {
			t.Errorf("%s: %s", event, sqlText(m))
		}
	}
	m = pressRun(t, onEntry(t, objectModel(t, false), kindView, "big"), "t")
	if !strings.HasPrefix(sqlText(m), "CREATE TRIGGER big_instead_update\nINSTEAD OF UPDATE ON big\n") {
		t.Error(sqlText(m))
	}
}

// Every template must be valid SQL for unusual names too.
func TestSQLTemplateNames(t *testing.T) {
	for _, name := range []string{"order", `a "b"`, "日本語 表", "a\nb", "x'; --"} {
		path := t.TempDir() + "/o.db"
		db := newDB(t, path)
		mustExec(t, db, "CREATE TABLE "+quote(name)+"(a)")
		db.Close()
		m := newTableModel(t, path, false, 80, 24)
		m = pressRun(t, m, "v", "ctrl+s")
		if m.dialog != dlgNone || !hasEntry(m, kindView, "new_view") {
			t.Errorf("%q: %s", name, m.status)
			continue
		}
		m = pressRun(t, onEntry(t, m, kindTable, name), "t")
		m = pressRun(t, setSQL(m, strings.Replace(sqlText(m), "\nEND", "\nSELECT 1;\nEND", 1)), "ctrl+s")
		if m.dialog != dlgNone || !hasEntry(m, kindTrigger, name+"_after_update") {
			t.Errorf("%q: %s", name, m.status)
		}
	}
	// The editor would replace the tab: no dialog, but a reason.
	m := objectModel(t, false)
	next, _ := m.openNewView(tableRef{Name: "a\tb"})
	if m = next.(model); m.dialog != dlgNone || m.statusKind != stErr {
		t.Errorf("tab: dialog %v, %q", m.dialog, m.status)
	}
}

func TestSQLEdit(t *testing.T) {
	for _, x := range []struct{ kind, name, old, new string }{
		{kindView, "big", "> 6", "> 1"},
		{kindTrigger, "orders_after", "UPDATE", "DELETE"},
		{kindIndex, "orders_customer", "(customer)", "(total)"},
	} {
		m := pressRun(t, onEntry(t, objectModel(t, false), x.kind, x.name), "e")
		if m.dialog != dlgSQL || !strings.Contains(sqlText(m), x.old) {
			t.Fatalf("%s: %s", x.name, m.status)
		}
		if same := pressRun(t, m, "ctrl+s"); same.dialog != dlgNone || same.status != "No change." || same.dirty {
			t.Errorf("%s unchanged: %q", x.name, same.status)
		}
		m = pressRun(t, setSQL(m, strings.Replace(sqlText(m), x.old, x.new, 1)), "ctrl+s")
		if m.dialog != dlgNone || !strings.HasSuffix(m.status, " changed.") {
			t.Fatalf("%s: %s", x.name, m.status)
		}
		if m = pressRun(t, onEntry(t, m, x.kind, x.name), "e"); !strings.Contains(sqlText(m), x.new) {
			t.Errorf("%s: %s", x.name, sqlText(m))
		}
	}
	// A stored text that the editor would change.
	m := objectModel(t, false)
	mustExec(t, m.db, "CREATE VIEW ctl AS SELECT 'a\x01b' AS x")
	if m = pressRun(t, onEntry(t, pressRun(t, m, "r"), kindView, "ctl"), "e"); m.dialog != dlgNone || m.statusKind != stErr {
		t.Errorf("control character: dialog %v, %q", m.dialog, m.status)
	}
}

func TestSQLEsc(t *testing.T) {
	for _, key := range []string{"v", "t", "e"} {
		m := objectModel(t, false)
		m = pressRun(t, onEntry(t, m, kindTrigger, "orders_after"), key)
		if got := pressRun(t, m, "esc"); got.dialog != dlgNone {
			t.Errorf("%s: unchanged text asks", key)
		}
		m = pressRun(t, m, "z")
		text := sqlText(m)
		if m = pressRun(t, m, "esc"); !m.sqlDlg.confirm || m.sqlInput() {
			t.Fatalf("%s: no question", key)
		}
		if m = pressRun(t, m, "q", "n"); m.sqlDlg.confirm || sqlText(m) != text {
			t.Errorf("%s: after n: %s", key, sqlText(m))
		}
		m = pressRun(t, m, "z") // the editor takes text again
		if sqlText(m) == text {
			t.Errorf("%s: no input after n", key)
		}
		if m = pressRun(t, m, "esc", "y"); m.dialog != dlgNone {
			t.Errorf("%s: open after y", key)
		}
	}
}

func TestSQLFromIndexForm(t *testing.T) {
	open := func() model {
		m := pressRun(t, onEntry(t, objectModel(t, false), kindTable, "orders"), "i")
		m.dialog = dlgNewIndex
		next, _ := m.openIndexSQL("CREATE INDEX i ON orders(total)")
		return next.(model)
	}
	if m := pressRun(t, open(), "esc"); m.dialog != dlgNewIndex {
		t.Errorf("esc: dialog %v", m.dialog)
	}
	if m := pressRun(t, open(), " ", "esc", "y"); m.dialog != dlgNewIndex {
		t.Errorf("esc after an edit: dialog %v", m.dialog)
	}
	if m := pressRun(t, open(), "ctrl+s"); m.dialog != dlgNone || !hasEntry(m, kindIndex, "i") {
		t.Errorf("create: %s", m.status)
	}
	m := pressRun(t, onEntry(t, objectModel(t, false), kindTable, "orders"), "i")
	m.dialog = dlgNewIndex
	next, _ := m.openIndexSQL("CREATE INDEX i ON orders(\"a\tb\")")
	if m = next.(model); m.dialog != dlgNewIndex || m.statusKind != stErr {
		t.Errorf("refused text: dialog %v", m.dialog)
	}
}

func TestSQLPreview(t *testing.T) {
	run := func(p viewPreview, err error) model {
		t.Helper()
		m := pressRun(t, onEntry(t, objectModel(t, false), kindTable, "orders"), "v", "x")
		next, cmd := m.Update(special(tea.KeyCtrlP))
		m = next.(model)
		if !m.loading || cmd == nil || m.cancel == nil || !strings.Contains(m.viewSQL(), "Working... esc stops") {
			t.Fatal("no preview started")
		}
		m = sendMsg(m, previewMsg{Preview: p, Err: err})
		if m.loading || m.cancel != nil || m.dialog != dlgSQL {
			t.Fatal("still loading")
		}
		return m
	}
	for _, back := range []tea.KeyType{tea.KeyEsc, tea.KeyEnter, tea.KeyCtrlP} {
		m := run(viewPreview{Cols: []string{"a"}, Rows: [][]string{{"1"}}}, nil)
		if m.sqlInput() || !strings.Contains(m.viewSQL(), "1 row") {
			t.Fatalf("preview:\n%s", m.viewSQL())
		}
		m = pressRun(t, m, "zzz") // ignored
		m = sendMsg(m, special(back))
		if !m.sqlInput() || !strings.HasPrefix(sqlText(m), "CREATE VIEW new_viewx AS") {
			t.Fatalf("back: %s", sqlText(m))
		}
	}
	if m := pressRun(t, run(viewPreview{}, nil), "ctrl+s"); !hasEntry(m, kindView, "new_viewx") {
		t.Errorf("ctrl+s in the preview: %s", m.status)
	}
	if m := run(viewPreview{}, errors.New("no such column: x")); !m.sqlInput() || !strings.Contains(m.viewSQL(), "no such column: x") {
		t.Errorf("error is not shown:\n%s", m.viewSQL())
	}
	if m := run(viewPreview{}, fmt.Errorf("query: %w", context.Canceled)); m.status != "Preview stopped." {
		t.Error(m.status)
	}
	// Only views have a preview.
	m := pressRun(t, onEntry(t, objectModel(t, false), kindTable, "orders"), "t")
	if m = sendMsg(m, special(tea.KeyCtrlP)); m.loading {
		t.Error("preview of a trigger")
	}
}

func TestSQLPreviewTable(t *testing.T) {
	row := func(n int, s string) []string { return strings.Split(strings.Repeat(s+"|", n-1)+s, "|") }
	many := func(n int, r []string) (out [][]string) {
		for i := 0; i < n; i++ {
			out = append(out, r)
		}
		return out
	}
	for _, c := range []struct {
		p    viewPreview
		w, h int
		note string
	}{
		{viewPreview{Cols: []string{"a", "b"}}, 32, 3, "no rows"},
		{viewPreview{Cols: []string{"a"}, Rows: many(2, row(1, "x"))}, 32, 3, "2 rows"},
		{viewPreview{Cols: []string{"a"}, Rows: many(20, row(1, "x")), More: true}, 32, 30, "first 20 rows"},
		{viewPreview{Cols: []string{"a"}, Rows: many(20, row(1, "x"))}, 32, 3, "first 2 rows"},
		{viewPreview{Cols: row(12, "column"), Rows: many(1, row(12, "漢字漢字漢字"))}, 32, 3, "1 row, 4 of 12 columns"},
		{viewPreview{Cols: row(3, "c"), Rows: many(1, []string{"1", strings.Repeat("漢", 500), "end"})}, 32, 3, "1 row"},
		{viewPreview{Cols: []string{"\x1b[31mred"}, Rows: many(1, []string{"a\x1b]0;x\x07\nb"})}, 32, 3, "1 row"},
	} {
		lines, note := previewTable(c.p, c.w, c.h)
		if note != c.note || len(lines) != c.h {
			t.Errorf("%d lines, note %q, want %d, %q", len(lines), note, c.h, c.note)
		}
		for _, l := range lines {
			if width(l) > c.w || strings.ContainsAny(l, "\n\x07") || strings.Contains(l, "\x1b]") {
				t.Errorf("%d cells: %q", width(l), l)
			}
		}
	}
	lines, _ := previewTable(viewPreview{Cols: []string{"id", "text", "end"},
		Rows: [][]string{{"1", strings.Repeat("漢", 500), "x"}, {"200", "b", "y"}}}, 32, 3)
	if a, b := strings.Index(lines[2], "y"), width(strings.SplitN(lines[1], "x", 2)[0]); a != b {
		t.Errorf("not aligned:\n%s", strings.Join(lines, "\n"))
	}
}

// While a change runs only Esc does something, and a failure keeps the text.
func TestSQLWhileWorking(t *testing.T) {
	m := objectModel(t, false)
	m = setSQL(pressRun(t, onEntry(t, m, kindTable, "orders"), "v"), "CREATE VIEW v AS SELECT FROM nothing")
	m, cmd := pressNew(m, "ctrl+s")
	before := sqlText(m)
	if !m.loading || cmd == nil || !strings.Contains(m.viewSQL(), "Working... esc stops") {
		t.Fatal("no hint")
	}
	m, _ = pressNew(m, "x", "ctrl+s", "enter", "y")
	m = sendMsg(m, special(tea.KeyCtrlP))
	m = sendMsg(m, pasted("abc"))
	if sqlText(m) != before || !m.loading {
		t.Errorf("input while working: %s", sqlText(m))
	}
	m, _ = pressNew(m, "esc")
	if m.dialog != dlgSQL || !strings.Contains(m.viewSQL(), "Stopping...") {
		t.Errorf("esc: %q", m.status)
	}
	m = sendMsg(m, cmd())
	if m.loading || m.dialog != dlgSQL || !strings.Contains(m.viewSQL(), "Not created: ") || sqlText(m) != before {
		t.Fatalf("after stopping:\n%s", m.viewSQL())
	}
	m = pressRun(t, m, "ctrl+s")
	if m.dialog != dlgSQL || !strings.Contains(m.viewSQL(), "syntax error") {
		t.Fatalf("status %q", m.status)
	}
	if m = pressRun(t, m, "z"); sqlText(m) != before+"z" {
		t.Errorf("no input after the error: %s", sqlText(m))
	}
}

func TestSQLInput(t *testing.T) {
	m := pressRun(t, onEntry(t, objectModel(t, false), kindTable, "orders"), "v")
	m = sendMsg(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("esc")}) // arrived in one piece
	if !strings.HasPrefix(sqlText(m), "CREATE VIEW new_viewesc AS") {
		t.Fatal(sqlText(m))
	}
	before := sqlText(m)
	if m = sendMsg(m, pasted(strings.Repeat("\n", areaMaxLines+5))); sqlText(m) != before || m.statusKind != stErr {
		t.Errorf("long paste: %d lines, %q", m.sqlDlg.area.LineCount(), m.status)
	}
	if m = sendMsg(m, pasted("a\tb")); !strings.Contains(sqlText(m), "a    b") || !strings.Contains(m.status, "Tabs") {
		t.Errorf("tabs: %q", m.status)
	}
}

func TestSQLFits(t *testing.T) {
	defer func() { gl = unicodeGlyphs }()
	defer func(old styles) { st = old }(st)
	const mark = "\u2588" // drawn in place of the cursor
	long := "CREATE VIEW v AS SELECT '" + strings.Repeat("日本 ", 80) + "' AS a,\n" + strings.Repeat("'x' AS y,\n", 40) + "1 AS " + mark
	for _, g := range []glyphs{unicodeGlyphs, asciiGlyphs} {
		for _, pal := range []palette{darkPalette, lightPalette} {
			gl, st = g, newStyles(pal)
			for _, size := range [][2]int{{40, 10}, {41, 15}, {60, 16}, {80, 24}, {200, 60}} {
				m := objectModel(t, false)
				m.width, m.height = size[0], size[1]
				check := func(what string, want ...string) {
					t.Helper()
					d := m.viewSQL()
					if lipgloss.Width(d) > size[0] || lipgloss.Height(d) > size[1] {
						t.Errorf("%v %s: dialog %dx%d", size, what, lipgloss.Width(d), lipgloss.Height(d))
					}
					lines := strings.Split(m.View(), "\n")
					if len(lines) != size[1] {
						t.Errorf("%v %s: %d lines", size, what, len(lines))
					}
					for _, l := range lines {
						if width(l) != size[0] {
							t.Errorf("%v %s: %d cells: %s", size, what, width(l), l)
						}
					}
					for _, s := range want {
						if !strings.Contains(d, s) {
							t.Errorf("%v %s: %q not visible:\n%s", size, what, s, d)
						}
					}
				}
				m = pressRun(t, onEntry(t, m, kindTable, "orders"), "t")
				check("trigger", "orders_after_update", "INSERT or DELETE", "ctrl+s", "esc")
				m = pressRun(t, m, "esc", "v")
				check("view", "CREATE VIEW new_view AS", "ctrl+p", "ctrl+s", "esc")
				m.sqlDlg.area.SetValue("")
				m = sendMsg(m, pasted(long))
				check("long text", mark)
				// The error takes lines from the editor without a key press.
				m = sendMsg(m, schemaDoneMsg{Change: schemaChange{Kind: kindView, SQL: "x"}, Err: errors.New(strings.Repeat("long error ", 60))})
				check("error", mark, "Not created")
				m = sendMsg(m, schemaDoneMsg{Change: schemaChange{Kind: kindView, SQL: "x"}, Err: errors.New(`SQL logic error: near "wrong": syntax error (1)`)})
				check("short error", mark, "syntax", "error (1)")
				// Resizing wraps the lines anew.
				m = sendMsg(m, tea.WindowSizeMsg{Width: size[0] + 7, Height: size[1]})
				m = sendMsg(m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
				check("resized", mark)
				m = pressRun(t, m, "esc")
				check("question", "(y/n)")
				m = pressRun(t, m, "n")
				m.sqlDlg.preview = &viewPreview{Cols: strings.Split(strings.Repeat("漢字名,", 30)+"z", ","), More: true}
				for i := 0; i < 20; i++ {
					m.sqlDlg.preview.Rows = append(m.sqlDlg.preview.Rows, strings.Split(strings.Repeat("ünï,", 30)+"z", ","))
				}
				check("preview", "rows", "of 31 columns", "esc")
			}
		}
	}
}
