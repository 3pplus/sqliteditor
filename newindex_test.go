package main

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

const indexSchema = `
CREATE TABLE orders(id INTEGER PRIMARY KEY, customer TEXT, created_at DATE, total REAL, twice AS (total * 2));
INSERT INTO orders(customer, created_at, total) VALUES('ann', '2026-01-01', 5), (NULL, NULL, 7), (NULL, NULL, 8);
CREATE TABLE "select ""x"""("group" TEXT, "a b" INT, "名前" TEXT, "a""b", "TRUE" INT, "line
break", "1st" INT, "it's" INT);
CREATE VIEW orders_customer AS SELECT 1;
CREATE TRIGGER orders_total AFTER DELETE ON orders BEGIN SELECT 1; END;`

func indexModel(t *testing.T, schema, table string, w, h int) model {
	t.Helper()
	path := t.TempDir() + "/i.db"
	db := newDB(t, path)
	mustExec(t, db, schema)
	db.Close()
	m := newTableModel(t, path, false, w, h)
	m = pressRun(t, onEntry(t, m, kindTable, table), "i")
	if m.dialog != dlgNewIndex {
		t.Fatalf("no form: %s", m.status)
	}
	return m
}

func TestNewIndexThroughKeys(t *testing.T) {
	m := indexModel(t, indexSchema, "orders", 110, 30)
	step := func(name, sql string, keys ...string) {
		t.Helper()
		m = pressRun(t, m, keys...)
		if got := m.newIndex.name.Value(); got != name {
			t.Errorf("after %q: name %q, want %q", keys, got, name)
		}
		if sql != "" && m.newIndex.sql() != sql {
			t.Errorf("after %q:\n got %s\nwant %s", keys, m.newIndex.sql(), sql)
		}
	}
	// A view has the first name; a trigger of the same name does not count.
	step("orders_customer_2", "CREATE INDEX orders_customer_2 ON orders (customer)", "down", " ")
	step("orders_customer_created_at", "CREATE INDEX orders_customer_created_at ON orders (customer, created_at DESC)", "down", " ", "right")
	step("orders_created_at", "CREATE INDEX orders_created_at ON orders (created_at DESC)", "up", " ")
	step("orders_created_at_customer", "CREATE INDEX orders_created_at_customer ON orders (created_at DESC, customer)", " ")
	step("orders_created_at_customer", "", "left", "left") // DESC and back
	// Tab leaves the list in one step and comes back to the same column.
	step("orders_created_at_customer", "CREATE INDEX orders_created_at_customer ON orders (created_at DESC, customer)\nWHERE total > 5", "tab", "total > 5")
	step("orders_created_at_customer", "", "shift+tab")
	if m.newIndex.row != 1 {
		t.Errorf("back in the list on row %d", m.newIndex.row)
	}
	step("orders_created_at_customerX", "", "shift+tab", " ", "shift+tab", "X")
	step("orders_created_at_customerX", "CREATE UNIQUE INDEX orders_created_at_customerX ON orders (created_at DESC)\nWHERE total > 5", "tab", "tab", " ")
	mustExec(t, m.db, m.newIndex.sql())

	// An emptied name follows the columns again.
	m.newIndex.name.SetValue("X")
	m.newIndex.row = rowIndexName
	m.newIndex.focus()
	m, _ = pressNew(m, "home")
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlU})
	m = next.(model)
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyCtrlK})
	m = next.(model)
	step("orders_created_at_total", "", "tab", "tab", "down", "down", " ")
}

// The statement runs in SQLite and indexes the columns, not text constants.
func TestNewIndexSQLRuns(t *testing.T) {
	for _, table := range []string{"orders", `select "x"`} {
		m := indexModel(t, indexSchema, table, 80, 24)
		s := &m.newIndex
		for i := range s.cols {
			s.keys = nil
			m.newIndex.row = i
			m = pressRun(t, m, " ", "right")
			s = &m.newIndex
			if err := s.check(); err != nil {
				t.Fatalf("%s: %s", s.name.Value(), err.Text)
			}
			mustExec(t, m.db, s.sql())
			var name string
			var desc int
			// A constant would have no name here.
			if err := m.db.QueryRow(`SELECT coalesce(name, ''), "desc" FROM pragma_index_xinfo(?) WHERE seqno = 0`, s.name.Value()).
				Scan(&name, &desc); err != nil || name != s.cols[i].Name || desc != 1 {
				t.Errorf("%s: column %q, desc %d, %v", s.sql(), name, desc, err)
			}
		}
	}

	// Several NULLs are allowed, as the help says; other duplicates are not.
	m := indexModel(t, indexSchema, "orders", 80, 24)
	m = pressRun(t, m, "down", " ", "shift+tab", " ")
	mustExec(t, m.db, m.newIndex.sql())
	mustExec(t, m.db, "INSERT INTO orders(customer) VALUES(NULL)")
	if _, err := m.db.Exec("INSERT INTO orders(customer) VALUES('ann')"); err == nil {
		t.Error("the index is not unique")
	}
}

func TestNewIndexChecks(t *testing.T) {
	start := indexModel(t, indexSchema, "orders", 80, 24)
	if m := pressRun(t, start, "ctrl+s"); m.newIndex.row != 0 || !strings.Contains(m.viewNewIndex(), "at least one column") {
		t.Errorf("no columns: row %d, %s", m.newIndex.row, m.status)
	}
	start = pressRun(t, start, " ")
	for _, c := range []struct{ name, where, want string }{
		{" ", "", "index name"},
		{"SQLite_x", "", "reserved"},
		{"x", "", ""},
		{"x", "(total > 1) AND customer <> ');('", ""},
		{"x", "total > 1 -- ; )", ""},
		{"x", "total > 1; DROP TABLE orders", "semicolon"},
		{"x", "total > 1)", "without"},
		{"x", ")total > 1(", "without"},
		{"x", "(total > 1", "missing"},
		{"x", "customer = 'a", "not closed"},
		{"x", "total > ?", "parameters"},
		{"x", "where total > 1", "WHERE"},
		{"x", "/* */", "comment"},
	} {
		m := start
		m.newIndex.name.SetValue(c.name)
		m.newIndex.where.SetValue(c.where)
		m = pressRun(t, m, "ctrl+s")
		if (c.want == "") != (m.status == "") || !strings.Contains(m.status, c.want) {
			t.Errorf("%q, %q: %q", c.name, c.where, m.status)
		}
		if c.want != "" {
			if !m.newIndex.typing() || !m.newIndex.input().Focused() {
				t.Errorf("%q, %q: the faulty field has no focus", c.name, c.where)
			}
		} else {
			mustExec(t, m.db, m.newIndex.sql())
			mustExec(t, m.db, "DROP INDEX x")
		}
	}
}

func TestNewIndexEsc(t *testing.T) {
	start := indexModel(t, indexSchema, "orders", 80, 24)
	if m := pressRun(t, start, " ", " ", "esc"); m.dialog != dlgNone {
		t.Error("Esc asks although nothing is entered")
	}
	for _, keys := range [][]string{{" "}, {"shift+tab", " "}, {"tab", "x"}, {"shift+tab", "shift+tab", "x"}} {
		m := pressRun(t, start, append(keys, "esc")...)
		if !m.newIndex.confirm || m.oneLineInput() || !strings.Contains(m.viewNewIndex(), "Discard") {
			t.Fatalf("%q: no question", keys)
		}
		before := m.newIndex.sql()
		m = pressRun(t, m, "x", "n")
		if m.dialog != dlgNewIndex || m.newIndex.confirm || m.newIndex.sql() != before {
			t.Errorf("%q: n does not continue", keys)
		}
		if ti := m.newIndex.input(); ti != nil && !ti.Focused() {
			t.Errorf("%q: no focus after n", keys)
		}
		if m = pressRun(t, m, "esc", "y"); m.dialog != dlgNone {
			t.Errorf("%q: y does not close", keys)
		}
	}
}

// The SQL editor lies over the form; the way back must find it as it was.
func TestNewIndexSurvivesSQLDialog(t *testing.T) {
	m := pressRun(t, indexModel(t, indexSchema, "orders", 80, 24), " ", "tab", "total > 1")
	before := m.newIndex.sql()
	m = pressRun(t, m, "ctrl+s")
	m.dialog = dlgNewIndex
	cmd := m.refocusDialog()
	if cmd == nil || !m.oneLineInput() {
		t.Fatal("no focus after coming back")
	}
	if m = pressRun(t, m, "0"); m.newIndex.sql() != before+"0" {
		t.Errorf("got %s", m.newIndex.sql())
	}
}

func TestNewIndexPaste(t *testing.T) {
	m := pressRun(t, indexModel(t, indexSchema, "orders", 80, 24), " ")
	if m.oneLineInput() {
		t.Error("the column list takes text")
	}
	m = pressRun(t, m, "tab")
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("esc"), Paste: true})
	m = next.(model)
	if m = pressRun(t, m, "up", "down", "down"); m.newIndex.where.Value() != "esc" {
		t.Errorf("pasted: %q", m.newIndex.where.Value())
	}
	if m = pressRun(t, m, "tab", "up"); m.newIndex.row != len(m.newIndex.cols)-1 {
		t.Errorf("row %d", m.newIndex.row)
	}
}

func TestNewIndexTableGone(t *testing.T) {
	m := objectModel(t, false)
	mustExec(t, m.db, "DROP TABLE audit")
	m = pressRun(t, onEntry(t, m, kindTable, "audit"), "i")
	if m.dialog != dlgNone || !strings.Contains(m.status, "no longer exists") {
		t.Errorf("%v %s", m.dialog, m.status)
	}
	if _, _, err := fetchColumns(context.Background(), m.db, tableRef{Name: "audit"}); err != nil {
		t.Errorf("a missing table is an error of its own: %v", err)
	}
}

func TestNewIndexFits(t *testing.T) {
	defer func() { gl, st = unicodeGlyphs, newStyles(darkPalette) }()
	cols := []string{"c0 INTEGER", `"` + strings.Repeat("名前", 60) + `" "` + strings.Repeat("LONG ", 40) + `"`, "\"esc\x1b[31m\ttab\" \"T\x1b[0m\""}
	for i := 3; i < 300; i++ {
		cols = append(cols, fmt.Sprintf("c%d TEXT", i))
	}
	table := strings.Repeat("表", 50) + "\x1b[2J"
	many := `CREATE TABLE "` + table + `"(` + strings.Join(cols, ",") + ")"
	for _, tc := range []struct{ schema, table string }{{many, table}, {"CREATE TABLE t(a)", "t"}} {
		start := indexModel(t, tc.schema, tc.table, 80, 24)
		for _, g := range []glyphs{unicodeGlyphs, asciiGlyphs} {
			for _, p := range []palette{darkPalette, lightPalette} {
				gl, st = g, newStyles(p)
				for w := 40; w <= 130; w += 15 {
					for h := 10; h <= 40; h += 1 + h/20*4 {
						m := start
						m.width, m.height = w, h
						check := func(what string) {
							t.Helper()
							dlg := m.viewNewIndex()
							lines := strings.Split(dlg, "\n")
							if len(lines) > h {
								t.Fatalf("%dx%d %s: %d lines", w, h, what, len(lines))
							}
							for _, l := range lines {
								if width(l) != m.dialogWidth(100) {
									t.Fatalf("%dx%d %s: %d cells: %s", w, h, what, width(l), l)
								}
							}
							if strings.Contains(dlg, "\x1b[2J") || strings.Contains(dlg, "\x1b[31m") {
								t.Fatalf("%dx%d %s: escape sequence from the database", w, h, what)
							}
						}
						for _, row := range []int{rowIndexName, rowUnique, 0, len(m.newIndex.cols) / 2, len(m.newIndex.cols) - 1, len(m.newIndex.cols)} {
							m.newIndex.row = row
							m.newIndex.focus()
							check(fmt.Sprint("row ", row))
							if m.newIndex.onColumn() {
								name := fit(clean(m.newIndex.cols[row].Name), 1)
								if !strings.Contains(m.viewNewIndex(), name) {
									t.Fatalf("%dx%d: column %d is not visible", w, h, row)
								}
							}
						}
						m, _ = pressNew(m, "x", "up", " ", "right")
						check("chosen")
						m.setStatus(stErr, strings.Repeat("long error ", 60))
						check("error")
						m, _ = pressNew(m, "esc")
						check("question")
					}
				}
			}
		}
	}
}
