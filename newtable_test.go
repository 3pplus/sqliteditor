package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// ---------- helpers ----------

// newTableModel is the program after opening the file, on a screen of w x h.
func newTableModel(t *testing.T, path string, ro bool, w, h int) model {
	t.Helper()
	m := model{path: path, readonly: ro, loading: true, width: w, height: h}
	m.filterInput = newInput(100, "")
	next, _ := m.Update(overview(mustOpen(t, path, ro), path))
	return next.(model)
}

var testKeys = map[string]tea.KeyType{
	"tab": tea.KeyTab, "shift+tab": tea.KeyShiftTab, "enter": tea.KeyEnter, "esc": tea.KeyEsc,
	"up": tea.KeyUp, "down": tea.KeyDown, "left": tea.KeyLeft, "right": tea.KeyRight,
	"ctrl+a": tea.KeyCtrlA, "ctrl+d": tea.KeyCtrlD, "ctrl+s": tea.KeyCtrlS,
}

// pressNew sends keys and text without running the resulting commands.
func pressNew(m model, keys ...string) (model, tea.Cmd) {
	var cmd tea.Cmd
	for _, k := range keys {
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		if k == " " {
			msg.Type = tea.KeySpace
		}
		if typ, ok := testKeys[k]; ok {
			msg = tea.KeyMsg{Type: typ}
		}
		var next tea.Model
		next, cmd = m.Update(msg)
		m = next.(model)
	}
	return m, cmd
}

// pressRun also runs database commands, one after the other, to the end.
func pressRun(t *testing.T, m model, keys ...string) model {
	t.Helper()
	for _, k := range keys {
		var cmd tea.Cmd
		m, cmd = pressNew(m, k)
		for m.loading {
			if cmd == nil {
				t.Fatalf("after %q: loading without a command", k)
			}
			var next tea.Model
			next, cmd = m.Update(cmd())
			m = next.(model)
		}
	}
	return m
}

func review(t *testing.T, m model, sql string) model {
	t.Helper()
	m = pressRun(t, m, "n", "tmp", "ctrl+s")
	if !m.newTable.review {
		t.Fatalf("no review: %s", m.status)
	}
	m.newTable.area.SetValue(sql)
	return m
}

func fileBytes(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ---------- SQL generation ----------

func TestNewTableSQL(t *testing.T) {
	for _, c := range []struct {
		spec tableSpec
		want string
	}{
		{tableSpec{Name: "t", Cols: []columnSpec{
			{Name: "id", Type: "INTEGER", Key: true, Required: true, Unique: true},
			{Name: "name", Type: "VARCHAR(20)", Required: true, Unique: true, Default: "it's"},
			{Name: "any"},
		}}, "CREATE TABLE t (\n  id INTEGER PRIMARY KEY,\n  name VARCHAR(20) NOT NULL UNIQUE DEFAULT 'it''s',\n  any\n)"},
		{tableSpec{Name: "order", Strict: true, Cols: []columnSpec{
			{Name: "a b", Type: "INTEGER", Key: true}, {Name: `x"y`, Type: "TEXT", Key: true, Unique: true},
		}}, "CREATE TABLE \"order\" (\n  \"a b\" INTEGER NOT NULL,\n  \"x\"\"y\" TEXT NOT NULL UNIQUE,\n  PRIMARY KEY (\"a b\", \"x\"\"y\")\n) STRICT"},
		{tableSpec{Name: "1st", Cols: []columnSpec{{Name: "INT", Type: "INT", Key: true, Unique: true}}},
			"CREATE TABLE \"1st\" (\n  INT INT NOT NULL PRIMARY KEY\n)"},
	} {
		if err := c.spec.check(); err != nil {
			t.Errorf("%s: %s", c.spec.Name, err.Text)
		}
		if got := c.spec.sql(); got != c.want {
			t.Errorf("got\n%s\nwant\n%s", got, c.want)
		}
	}
}

// Every default is tried in a real table: the value SQLite inserts counts.
func TestNewTableDefaults(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	for i, c := range []struct{ typ, in, sql, class, text string }{
		{"INTEGER", "5", "5", "integer", "5"},
		{"INTEGER", " -5 ", "-5", "integer", "-5"},
		{"INTEGER", "0x1F", "0x1F", "integer", "31"},
		{"REAL", "1.5e3", "1.5e3", "real", "1500.0"},
		{"TEXT", "007", "'007'", "text", "007"},
		{"VARCHAR(9)", "1.50", "'1.50'", "text", "1.50"},
		{"BLOB", "007", "'007'", "text", "007"},
		{"", "007", "'007'", "text", "007"},
		{"", "7", "7", "integer", "7"},
		{"TEXT", "abc", "'abc'", "text", "abc"},
		{"TEXT", "'abc'", "'abc'", "text", "abc"},
		{"TEXT", "'", "''''", "text", "'"},
		{"TEXT", "'a' UNIQUE", "'''a'' UNIQUE'", "text", "'a' UNIQUE"},
		{"TEXT", `"abc"`, `'"abc"'`, "text", `"abc"`},
		{"TEXT", "a ", "'a '", "text", "a "},
		{"TEXT", "true", "'true'", "text", "true"},
		{"INTEGER", "true", "TRUE", "integer", "1"},
		{"INTEGER", "null", "NULL", "null", "NULL"},
		{"BLOB", "x'41'", "x'41'", "blob", "BLOB 1 B: 41"},
		{"INTEGER", "(1 + (2))", "(1 + (2))", "integer", "3"},
		{"TEXT", "(a) or (b)", "'(a) or (b)'", "text", "(a) or (b)"},
		{"TEXT", "(1) UNIQUE", "'(1) UNIQUE'", "text", "(1) UNIQUE"},
		{"TEXT", "(1 -- )", "'(1 -- )'", "text", "(1 -- )"},
		{"TEXT", "(1;2)", "'(1;2)'", "text", "(1;2)"},
		{"TEXT", "'\u00fc\U0001F600", "'''\u00fc\U0001F600'", "text", "'\u00fc\U0001F600"},
	} {
		if got := defaultSQL(c.in, c.typ); got != c.sql {
			t.Errorf("%s %q: %s, want %s", c.typ, c.in, got, c.sql)
		}
		name := "def" + string(rune('a'+i))
		s := tableSpec{Name: name, Cols: []columnSpec{{Name: "v", Type: c.typ, Default: c.in}}}
		if _, err := runCreateTable(context.Background(), db, s.sql()); err != nil {
			t.Errorf("%s: %v", s.sql(), err)
			continue
		}
		if op := insertRow(db, tableRef{Name: name}, nil, nil)().(opDoneMsg); op.Err != nil {
			t.Error(op.Err)
			continue
		}
		if v := load(t, db, name, "").Rows[0].Cells[0]; v.Class != c.class || v.text() != c.text {
			t.Errorf("%s %q: stored %s %q, want %s %q", c.typ, c.in, v.Class, v.text(), c.class, c.text)
		}
	}
	if got := defaultSQL("Now", "TEXT"); got != "CURRENT_TIMESTAMP" {
		t.Error(got)
	}
	if got := defaultSQL("  ", "TEXT"); got != "" {
		t.Error(got)
	}
}

// Every keyword works as a table and column name, and unusual names arrive
// unchanged.
func TestNewTableNames(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	names := []string{`a"b`, "a b", "Grüße", "a'b", "[x]", "a;--", "9", "a.b", "main.x", "a/*b"}
	for k := range sqliteKeywords {
		names = append(names, k)
	}
	if len(sqliteKeywords) != 149 {
		t.Errorf("%d keywords, want 147 and TRUE, FALSE", len(sqliteKeywords))
	}
	for _, n := range names {
		s := tableSpec{Name: n, Cols: []columnSpec{{Name: n, Type: "TEXT", Key: true}, {Name: "second", Type: "INT", Key: true}}}
		ref, err := runCreateTable(context.Background(), db, s.sql())
		if err != nil || ref.Name != n {
			t.Errorf("%s: created %q, %v", n, ref.Name, err)
			continue
		}
		cols, pk, err := fetchColumns(context.Background(), db, ref)
		if err != nil || cols[0].Name != n || !reflect.DeepEqual(pk, []string{n, "second"}) {
			t.Errorf("%s: columns %v, key %v, %v", n, cols, pk, err)
		}
	}
}

func TestNewTableFormChecks(t *testing.T) {
	col := func(name, typ string) []columnSpec { return []columnSpec{{Name: name, Type: typ}} }
	for _, c := range []struct {
		spec       tableSpec
		row, field int
	}{
		{tableSpec{Cols: col("a", "")}, rowTableName, 0},
		{tableSpec{Name: "SQLite_x", Cols: col("a", "")}, rowTableName, 0},
		{tableSpec{Name: "t", Cols: col("", "TEXT")}, 0, fieldName},
		{tableSpec{Name: "t", Cols: append(col("Ab", ""), col("aB", "")...)}, 1, fieldName},
		{tableSpec{Name: "t", Strict: true, Cols: col("a", "VARCHAR(20)")}, 0, fieldType},
		{tableSpec{Name: "t", Strict: true, Cols: col("a", "")}, 0, fieldType},
		{tableSpec{Name: "t", Cols: []columnSpec{{Name: "a", Type: "INTEGER", Key: true, Default: "1"}}}, 0, fieldDefault},
	} {
		if err := c.spec.check(); err == nil || err.Row != c.row || err.Field != c.field {
			t.Errorf("%+v: %+v", c.spec, err)
		}
	}
	for _, typ := range []string{
		"TEXT, b", "TEXT)", "TEXT); DROP TABLE plain", "TEXT NOT NULL", "TEXT unique", "INT PRIMARY KEY", "INT DEFAULT 5",
		"INT CHECK(1)", "INT(1) UNIQUE", "TEXT COLLATE NOCASE", "INT REFERENCES x", "INT AS (1)", "INT GENERATED ALWAYS",
		"TEXT -- x", "TEXT /* x */", `"TEXT"`, "'x'", "[x]", "(20)", "VARCHAR(20", "VARCHAR(a)", "VARCHAR(1,2,3)", "TEXT\n, b",
	} {
		if err := (tableSpec{Name: "t", Cols: col("a", typ)}).check(); err == nil {
			t.Errorf("type %q accepted", typ)
		}
	}
	db := mustOpen(t, testFile(t), false)
	for i, typ := range []string{"DATE", "VARCHAR(20)", "DECIMAL (10, -2)", "DOUBLE PRECISION", "TIMESTAMP WITH TIME ZONE", "UNSIGNED BIG INT"} {
		s := tableSpec{Name: "typ" + string(rune('a'+i)), Cols: col("a", typ)}
		if err := s.check(); err != nil {
			t.Errorf("type %q: %s", typ, err.Text)
		}
		if _, err := runCreateTable(context.Background(), db, s.sql()); err != nil {
			t.Errorf("type %q: %v", typ, err)
		}
	}
	// Names differing only in the case of a non-ASCII letter are two names.
	if err := (tableSpec{Name: "t", Cols: append(col("Ä", ""), col("ä", "")...)}).check(); err != nil {
		t.Error(err.Text)
	}
}

// ---------- creating ----------

func TestCreateRejections(t *testing.T) {
	path := testFile(t)
	db := mustOpen(t, path, false)
	before := fileBytes(t, path)
	other := filepath.Join(filepath.Dir(path), "other.db")
	for _, s := range []string{
		"",
		"-- only a comment",
		";",
		"CREATE TABLE n(a); CREATE TABLE n2(a)",
		"CREATE TABLE n(a); COMMIT; CREATE TABLE n2(a)",
		"CREATE TABLE n(a); ROLLBACK; CREATE TABLE n2(a)",
		"CREATE TABLE n(a); END",
		"CREATE TABLE n(a); PRAGMA user_version = 7",
		"CREATE TABLE n(a); ATTACH '" + other + "' AS o",
		"CREATE TABLE n(a); COMMIT; VACUUM",
		"CREATE TABLE n(a) /* ; */ ; -- ;\n DROP TABLE plain",
		"CREATE TABLE n(a DEFAULT ';'); DELETE FROM plain",
		"CREATE TABLE n(a DEFAULT 'it''s;'); DELETE FROM plain",
		"CREATE TABLE n([a'b]); DELETE FROM plain; --']",
		"CREATE TABLE n(`a'``b`); DELETE FROM plain; --'",
		`CREATE TABLE n("a'""b"); DELETE FROM plain; --'`,
		"CREATE TABLE n(a CHECK(a = $x('))); DELETE FROM plain; --')",
		"CREATE TABLE n(a DEFAULT 'open)",
		"CREATE TABLE n(a) /* open",
		"CREATE TABLE n(a) \x00; DELETE FROM plain",
		"; DELETE FROM plain",
		"CREATE TEMP TABLE n(a)",
		"create /**/ temporary table n(a)",
		"CREATE TABLE temp.n(a)",
		`CREATE TABLE "temp" . n(a)`,
		"CREATE TABLE other.n(a)",
		"CREATE VIRTUAL TABLE n USING fts5(a)",
		"CREATE VIEW n AS SELECT 1",
		"CREATE INDEX n ON plain(amount)",
		"CREATE TABLE n AS SELECT * FROM plain",
		"CREATE TABLE IF NOT EXISTS plain(a)",
		"CREATE TABLE IF NOT EXISTS good(a)",
		"CREATE TABLE PLAIN(a)",
		"CREATE TABLE idx_plain(a)",
		"CREATE TABLE sqlite_n(a)",
		"CREATE TABLE n(a, A)",
		"CREATE TABLE n(a VARCHAR) STRICT",
		"CREATE TABLE n(a nonsense nonsense(",
		"CREATE TABLE n(a CHECK(nofunction(a)))",
		"DROP TABLE plain",
		"PRAGMA user_version = 7",
		"EXPLAIN CREATE TABLE n(a)",
		"WITH x AS (SELECT 1) DELETE FROM plain",
	} {
		if ref, err := runCreateTable(context.Background(), db, s); err == nil {
			t.Errorf("accepted, created %q:\n%s", ref.Name, s)
		}
		if fileBytes(t, path) != before {
			t.Fatalf("file changed by:\n%s", s)
		}
	}
	if fileExists(other) {
		t.Error("ATTACH created a file")
	}
	// The connection is still usable and in its normal state.
	var fk, temp int
	if err := db.QueryRow("SELECT (SELECT foreign_keys FROM pragma_foreign_keys), (SELECT count(*) FROM temp.sqlite_schema)").Scan(&fk, &temp); err != nil || fk != 1 || temp != 0 {
		t.Errorf("foreign_keys %d, temp objects %d, %v", fk, temp, err)
	}
	if op := insertRow(db, tableRef{Name: "nokey"}, nil, nil)().(opDoneMsg); op.Err != nil {
		t.Error(op.Err)
	}
}

func TestCreateAccepted(t *testing.T) {
	for _, vacuum := range []string{"0", "1", "2"} {
		path := testFile(t)
		db := mustOpen(t, path, false)
		if _, err := db.Exec("PRAGMA auto_vacuum=" + vacuum + "; VACUUM"); err != nil {
			t.Fatal(err)
		}
		for s, want := range map[string]tableRef{
			"CREATE TABLE n1(a);":                                                                  {Name: "n1"},
			"-- first\nCREATE TABLE n2(a) ; ; -- last ;":                                           {Name: "n2"},
			"create table if not exists main.[n 3](a, b UNIQUE)":                                   {Name: "n 3"},
			"CREATE TABLE 'n4'(a TEXT PRIMARY KEY, b UNIQUE) WITHOUT ROWID":                        {Name: "n4", WithoutRowid: true},
			"CREATE TABLE n5(id INTEGER PRIMARY KEY AUTOINCREMENT)":                                {Name: "n5"},
			"CREATE TABLE n6(a INT REFERENCES parent(id), b AS (a*2), CHECK(a <> ';') /* ; ' */ )": {Name: "n6"},
			"CREATE TABLE \"n7;\"(\"a;\" DEFAULT ';--', x$y DEFAULT x'3B')":                        {Name: "n7;"},
		} {
			ref, err := runCreateTable(context.Background(), db, s)
			want.Kind = kindTable
			if err != nil || ref != want {
				t.Errorf("auto_vacuum %s: %s\n%+v %v", vacuum, s, ref, err)
				continue
			}
			if got := find(t, mustOpen(t, path, true), ref.Name); got != want {
				t.Errorf("listed as %+v", got)
			}
		}
	}
}

// The second line of defence works without the text check.
func TestNewTableIn(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	for s, ok := range map[string]bool{
		"CREATE TABLE n(a UNIQUE)":                          true,
		"CREATE TABLE n(a); CREATE TABLE n2(a)":             false,
		"CREATE TABLE n(a); CREATE INDEX i ON n(a)":         false,
		"CREATE TABLE n(a); CREATE TEMP TABLE x(a)":         false,
		"CREATE TABLE n(a); PRAGMA user_version=7":          false,
		"CREATE TABLE n(a); PRAGMA application_id=7":        false,
		"CREATE TABLE n(a); DROP TABLE loose":               false,
		"CREATE TABLE n(a); ALTER TABLE loose ADD COLUMN c": false,
		"CREATE VIRTUAL TABLE n USING fts5(a)":              false,
		"CREATE TEMP TABLE n(a)":                            false,
		"SELECT 1":                                          false,
	} {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		before, err1 := readSchema(context.Background(), tx)
		_, err2 := tx.Exec(s)
		after, err3 := readSchema(context.Background(), tx)
		if err1 != nil || err2 != nil || err3 != nil {
			t.Fatal(s, err1, err2, err3)
		}
		if _, err := newTableIn(before, after); (err == nil) != ok {
			t.Errorf("%s: %v", s, err)
		}
		tx.Rollback()
	}
}

// ---------- the dialog ----------

func TestNewTableThroughKeys(t *testing.T) {
	path := testFile(t)
	m := newTableModel(t, path, false, 80, 20)
	m = pressRun(t, m, "/", "plain", "enter") // opens it, the only match
	m = pressRun(t, m, "tab")
	m = pressRun(t, m, "n", "new one",
		"down", "down", "ctrl+a", "code", "tab", // type TEXT was picked: typing replaces it
		"D", "ATE", "tab", "tab", " ", "tab", "tab", "now",
		"ctrl+a", "n", "tab", "right", "tab", " ", " ", "tab", "tab", "tab", "x",
		"ctrl+s")
	want := "CREATE TABLE \"new one\" (\n  id INTEGER PRIMARY KEY,\n  code DATE NOT NULL DEFAULT CURRENT_TIMESTAMP,\n  n BLOB DEFAULT 'x'\n)"
	if got := m.newTable.area.Value(); got != want {
		t.Fatalf("status %q, got\n%s\nwant\n%s", m.status, got, want)
	}
	m = pressRun(t, m, "ctrl+s")
	if m.dialog != dlgNone || m.focus != focusGrid || !m.loaded || m.cur.Name != "new one" || len(m.cols) != 3 || m.loading {
		t.Fatalf("not open: %q, %+v", m.status, m.cur)
	}
	if m.statusKind != stOk || !strings.Contains(m.status, "created") {
		t.Errorf("status %q", m.status)
	}
	if ref, _ := m.cursorTable(); ref.Name != "new one" || m.filterInput.Value() != "" {
		t.Errorf("list cursor on %q, filter %q", ref.Name, m.filterInput.Value())
	}
	// The list built without reading the file is the one a refresh gives.
	names := func() (out []string) {
		for _, r := range m.tables {
			out = append(out, r.Name)
		}
		return
	}
	own := names()
	m = pressRun(t, m, "esc")
	if ref, _ := m.cursorTable(); m.dirty || ref.Name != "new one" || !reflect.DeepEqual(own, names()) {
		t.Errorf("after refresh: cursor %q\n%v\n%v", ref.Name, own, names())
	}
}

// A filter that matches the new table stays.
func TestNewTableKeepsFilter(t *testing.T) {
	m := newTableModel(t, testFile(t), false, 80, 20)
	m = pressRun(t, m, "/", "n", "tab", "n", "Nn", "ctrl+s", "ctrl+s")
	if ref, _ := m.cursorTable(); ref.Name != "Nn" || m.filterInput.Value() != "n" {
		t.Errorf("cursor %q, filter %q, status %q", ref.Name, m.filterInput.Value(), m.status)
	}
}

func TestNewTableErrorsKeepInput(t *testing.T) {
	path := testFile(t)
	m := newTableModel(t, path, false, 80, 20)
	before := fileBytes(t, path)

	m = pressRun(t, m, "n", "ctrl+s")
	if m.newTable.review || m.statusKind != stErr {
		t.Error("empty name accepted")
	}
	for _, name := range []string{"PLAIN", "good", "idx_plain"} {
		x := pressRun(t, m, name, "ctrl+s")
		if x.newTable.review || !strings.Contains(x.status, "already has") || x.newTable.name.Value() != name || !x.newTable.name.Focused() {
			t.Errorf("%s: %q", name, x.status)
		}
		m = pressRun(t, m, "esc", "y", "n")
	}
	if x := pressRun(t, m, "trg", "ctrl+s"); !x.newTable.review {
		t.Errorf("the name of a trigger is free: %q", x.status)
	}
	m = pressRun(t, m, "esc", "y")

	bad := "CREATE TABLE n(a); DROP TABLE plain"
	m = review(t, m, bad)
	m = pressRun(t, m, "ctrl+s")
	if m.dialog != dlgNewTable || m.newTable.area.Value() != bad || !m.newTable.area.Focused() || m.statusKind != stErr {
		t.Errorf("after an error: %q\n%s", m.status, m.newTable.area.Value())
	}
	// While a command runs, keys change nothing.
	m, _ = pressNew(m, "ctrl+s")
	if x, cmd := pressNew(m, "esc", "x", "ctrl+s"); cmd != nil || !x.newTable.review || x.newTable.area.Value() != bad || !x.loading {
		t.Error("keys work while loading")
	}
	if fileBytes(t, path) != before {
		t.Error("file changed")
	}
}

func TestNewTableEsc(t *testing.T) {
	m := newTableModel(t, testFile(t), false, 80, 20)
	if x := pressRun(t, m, "n", "down", "esc"); x.dialog != dlgNone {
		t.Error("untouched form asks")
	}
	m = pressRun(t, m, "n", "abc", "esc")
	if !m.newTable.confirm {
		t.Fatal("no question")
	}
	m = pressRun(t, m, "n", "d", "ctrl+s")
	if m.newTable.name.Value() != "abcd" || !m.newTable.review {
		t.Fatalf("input lost: %q", m.newTable.name.Value())
	}
	if x := pressRun(t, m, "esc"); x.newTable.review || x.newTable.confirm {
		t.Error("unchanged SQL asks")
	}
	m = pressRun(t, m, "x", "esc", "n")
	if !m.newTable.review || m.newTable.area.Value() == m.newTable.generated {
		t.Error("edited SQL lost after n")
	}
	m = pressRun(t, m, "esc", "y")
	if m.newTable.review || m.newTable.name.Value() != "abcd" || m.dialog != dlgNewTable {
		t.Error("not back in the form")
	}
}

func TestNewTableTypeField(t *testing.T) {
	m := newTableModel(t, testFile(t), false, 80, 20)
	typ := func(m model) string { return m.newTable.cols[m.newTable.row].typ.Value() }
	m = pressRun(t, m, "n", "tab", "tab", "tab") // type of id
	for _, c := range []struct{ key, want string }{
		{"left", "NUMERIC"}, {"right", "INTEGER"}, {"right", "REAL"}, {" ", "REAL"}, {"TEXT", "TEXT"}, {"(", "TEXT("}, {"9)", "TEXT(9)"},
		{"left", "TEXT(9)"}, {"8", "TEXT(98)"}, {" ", "TEXT(98 )"},
	} {
		if m = pressRun(t, m, c.key); typ(m) != c.want {
			t.Fatalf("after %q: %q, want %q", c.key, typ(m), c.want)
		}
	}
	m = pressRun(t, m, "up", " ", "down", "ctrl+a", "tab", "left") // STRICT: ANY instead of NUMERIC
	if typ(m) != "BLOB" && typ(m) != "REAL" {
		t.Error(typ(m))
	}
	if m = pressRun(t, m, "left", "left", "left"); typ(m) != "BLOB" || !m.newTable.strict {
		t.Error(typ(m), m.newTable.strict)
	}
	m = pressRun(t, m, "ctrl+d", "ctrl+d")
	if len(m.newTable.cols) != 1 || m.statusKind != stErr {
		t.Error("last column removed")
	}
}

func TestNewTableReadonly(t *testing.T) {
	path := testFile(t)
	before := fileBytes(t, path)
	m := pressRun(t, newTableModel(t, path, true, 80, 20), "n")
	if m.dialog != dlgNone || m.statusKind != stErr {
		t.Errorf("dialog %v, %q", m.dialog, m.status)
	}
	if _, err := runCreateTable(context.Background(), m.db, "CREATE TABLE n(a)"); err == nil {
		t.Error("created")
	}
	if fileBytes(t, path) != before {
		t.Error("file changed")
	}
}

// A failed load after the creation says that the table exists.
func TestNewTableLoadFailure(t *testing.T) {
	m := newTableModel(t, testFile(t), false, 80, 20)
	m = pressRun(t, m, "n", "fresh", "ctrl+s")
	m, cmd := pressNew(m, "ctrl+s")
	next, _ := m.Update(cmd())
	m = next.(model)
	next, _ = m.Update(tableLoadedMsg{Ref: m.cur, Err: errRowChanged})
	m = next.(model)
	if !strings.HasPrefix(m.status, "Table fresh was created, but") || !m.dirty || m.loading || m.focus != focusTables {
		t.Errorf("status %q", m.status)
	}
	if m = pressRun(t, m, "enter"); !m.loaded || m.cur.Name != "fresh" {
		t.Error("cannot be opened afterwards")
	}
}

// The dialog never exceeds the screen and always shows the current column.
func TestNewTableFits(t *testing.T) {
	defer func() { gl = unicodeGlyphs }()
	path := testFile(t)
	for _, g := range []glyphs{unicodeGlyphs, asciiGlyphs} {
		gl = g
		for _, size := range [][2]int{{40, 10}, {60, 14}, {80, 20}, {110, 26}, {200, 60}} {
			m := newTableModel(t, path, false, size[0], size[1])
			check := func(what string) {
				t.Helper()
				lines := strings.Split(m.viewNewTable(), "\n")
				if len(lines) > size[1] {
					t.Errorf("%v %s: %d lines", size, what, len(lines))
				}
				for _, l := range lines {
					if width(l) > size[0] {
						t.Errorf("%v %s: %d cells: %s", size, what, width(l), l)
						break
					}
				}
			}
			m = pressRun(t, m, "n", "big", "tab", "tab")
			for i := 0; i < 30; i++ {
				m = pressRun(t, m, "ctrl+a", "c"+strings.Repeat("x", i%3)+string(rune('A'+i)))
				if !strings.Contains(m.viewNewTable(), string(rune('A'+i))) {
					t.Errorf("%v: column %d not visible", size, i)
				}
				check("form")
			}
			m.setStatus(stErr, strings.Repeat("long error ", 60))
			check("form with error")
			m = pressRun(t, m, "ctrl+s")
			if !m.newTable.review {
				t.Fatal(m.status)
			}
			check("review")
			if !strings.Contains(m.viewNewTable(), "CREATE TABLE big") {
				t.Errorf("%v: the review does not start at the top", size)
			}
			m.setStatus(stErr, strings.Repeat("long error ", 60))
			check("review with error")
		}
	}
}

// Input that would hang or be cut by the text area, or be taken for a key.
func TestNewTableEditorInput(t *testing.T) {
	m := newTableModel(t, testFile(t), false, 80, 20)
	m = pressRun(t, m, "n")
	burst := func(m model, s string, paste bool) model {
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s), Paste: paste})
		return next.(model)
	}
	for _, s := range []string{"esc", "tab", "up"} {
		m = burst(m, s, false)
	}
	if m.newTable.name.Value() != "esctabup" {
		t.Errorf("name %q", m.newTable.name.Value())
	}
	m = pressRun(t, m, "ctrl+s")
	if !m.newTable.review {
		t.Fatal(m.status)
	}
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyLeft, Alt: true}) // would loop forever
	m = burst(burst(next.(model), "delete", false), "esc", false)
	if want := "deleteesc" + m.newTable.generated; m.newTable.area.Value() != want {
		t.Errorf("got %s", m.newTable.area.Value())
	}
	before := m.newTable.area.Value()
	m = burst(m, strings.Repeat("\n", areaMaxLines+5), true)
	if m.newTable.area.Value() != before || m.statusKind != stErr {
		t.Errorf("long paste: %d lines, %q", m.newTable.area.LineCount(), m.status)
	}
	m = burst(m, "a\tb", true)
	if !strings.Contains(m.newTable.area.Value(), "a    b") || !strings.Contains(m.status, "Tabs") {
		t.Errorf("tabs: %q", m.status)
	}
}
