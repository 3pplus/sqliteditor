package main

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testSchema = `
CREATE TABLE plain(id INTEGER PRIMARY KEY, name TEXT COLLATE NOCASE, amount REAL, born DATE, pic BLOB);
INSERT INTO plain VALUES (1,'Ärger',1.0,'2026-01-02',x'00112233445566778899'), (2,'abc',2.5,NULL,NULL), (3,'10%_x',1e300,'x',x'');
CREATE TABLE loose(a, b ANY);
INSERT INTO loose VALUES (5,'5'),('five',5.0),(NULL,x'41');
CREATE TABLE nokey(n INT, t TEXT);
INSERT INTO nokey VALUES (1,'same'),(1,'same');
CREATE TABLE worowid(k TEXT, v BLOB, n, PRIMARY KEY(k, v)) WITHOUT ROWID;
INSERT INTO worowid VALUES ('a',x'0102030405060708090A',1),('a',x'0102030405060708090B',2);
CREATE TABLE hidden(rowid TEXT, _rowid_ TEXT, oid TEXT);
INSERT INTO hidden VALUES ('x','y','z'),('dup','d','d'),('dup','d','d');
CREATE TABLE strict_t(i INTEGER, x ANY) STRICT;
INSERT INTO strict_t VALUES (1,'007');
CREATE TABLE gen(a INT, b INT GENERATED ALWAYS AS (a*2) VIRTUAL, c INT AS (a+1) STORED);
INSERT INTO gen(a) VALUES (4);
CREATE TABLE parent(id INTEGER PRIMARY KEY);
CREATE TABLE child(id INTEGER PRIMARY KEY, p INT REFERENCES parent(id));
INSERT INTO parent VALUES (1); INSERT INTO child VALUES (1,1);
CREATE TABLE "we""ird [n] ü;--"("sel""ect" TEXT, "a b" INT);
INSERT INTO "we""ird [n] ü;--" VALUES ('q',1);
CREATE INDEX idx_plain ON plain(name);
CREATE TRIGGER trg AFTER INSERT ON plain BEGIN SELECT 1; END;
CREATE VIEW good AS SELECT id, name FROM plain;
CREATE VIEW broken AS SELECT * FROM missing;
CREATE VIRTUAL TABLE fts USING fts5(body);
INSERT INTO fts VALUES ('hello');
CREATE TABLE many(id INTEGER PRIMARY KEY, v INT);
INSERT INTO many SELECT value, value FROM generate_series(1,250);
`

func testFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "te st#%?.db")
	if os.PathSeparator == '\\' {
		path = filepath.Join(t.TempDir(), "te st#%.db")
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	db := mustOpen(t, path, false)
	schema := strings.Replace(testSchema, "SELECT value, value FROM generate_series(1,250)",
		"WITH RECURSIVE s(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM s WHERE x<250) SELECT x, x FROM s", 1)
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustOpen(t *testing.T, path string, ro bool) *sql.DB {
	t.Helper()
	db, err := openDB(path, ro)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func find(t *testing.T, db *sql.DB, name string) tableRef {
	t.Helper()
	tables, err := fetchTables(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range tables {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("table %q not listed", name)
	return tableRef{}
}

func load(t *testing.T, db *sql.DB, name, search string) tableLoadedMsg {
	t.Helper()
	m := readPage(context.Background(), db, find(t, db, name), 0, search, sortOrder{})
	if m.Err != nil {
		t.Fatalf("%s: %v", name, m.Err)
	}
	return m
}

// edit types text into a cell the way the edit dialog does.
func edit(db *sql.DB, m tableLoadedMsg, r, c int, text string) opDoneMsg {
	v := typedInput(text, m.Rows[r].Cells[c].Class, m.Cols[c])
	return updateCell(db, m.Ref, m.Cols, m.PK, m.Rows[r], c, v)().(opDoneMsg)
}

func remove(db *sql.DB, m tableLoadedMsg, r int) opDoneMsg {
	return deleteRow(db, m.Ref, m.Cols, m.PK, m.Rows[r])().(opDoneMsg)
}

func TestOverview(t *testing.T) {
	path := testFile(t)
	msg := overview(mustOpen(t, path, true), path)
	if msg.Err != nil {
		t.Fatal(msg.Err)
	}
	want := map[string]string{"plain": kindTable, "good": kindView, "broken": kindView, "fts": kindVirtual, "fts_data": kindShadow}
	for _, r := range msg.Tables {
		if k, ok := want[r.Name]; ok && k != r.Kind {
			t.Errorf("%s: kind %s, want %s", r.Name, r.Kind, k)
		}
		if r.Name == "plain" && (r.Rows != 3 || r.Size != "8,192 bytes") {
			t.Errorf("plain: %d rows, size %q", r.Rows, r.Size)
		}
		if r.Name == "broken" && r.Rows != -1 {
			t.Errorf("broken view has a row count")
		}
		delete(want, r.Name)
	}
	if len(want) > 0 {
		t.Errorf("not listed: %v", want)
	}
}

func TestDisplay(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	m := load(t, db, "plain", "")
	got := []string{}
	for _, c := range m.Rows[0].Cells {
		got = append(got, c.text())
	}
	want := "1|Ärger|1.0|2026-01-02|BLOB 10 B: 0011223344556677..."
	if s := strings.Join(got, "|"); s != want {
		t.Errorf("got %s\nwant %s", s, want)
	}
	if s := m.Rows[2].Cells[4].text(); s != "BLOB 0 B" {
		t.Errorf("empty blob: %s", s)
	}
}

// Rows with every kind of value, key and name are found again and deleted.
func TestEveryRowIsFound(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	for _, name := range []string{"plain", "loose", "nokey", "worowid", "strict_t", "gen", `we"ird [n] ü;--`} {
		m := load(t, db, name, "")
		for r := range m.Rows {
			if op := remove(db, m, r); op.Err != nil {
				t.Errorf("%s row %d: %v", name, r, op.Err)
			}
		}
		if n := load(t, db, name, "").Total; n != 0 {
			t.Errorf("%s: %d rows left", name, n)
		}
	}
}

func TestDuplicateRowsWithoutRowidAccess(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	m := load(t, db, "hidden", "")
	for r, v := range m.Rows {
		op := remove(db, m, r)
		if dup := v.Cells[0].Raw == "dup"; dup != (op.Err != nil) {
			t.Errorf("row %d (%v): %v", r, v.Cells[0].Raw, op.Err)
		}
	}
	if n := load(t, db, "hidden", "").Total; n != 2 {
		t.Errorf("%d rows left, want the 2 duplicates", n)
	}
}

func TestTypesAreKept(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	for _, c := range []struct {
		table      string
		row, col   int
		text       string
		wantClass  string
		wantString string
	}{
		{"loose", 0, 0, "6", "integer", "6"},
		{"loose", 0, 1, "6", "text", "6"}, // typed ANY outside STRICT is NUMERIC, see below
		{"loose", 1, 1, "7", "integer", "7"},
		{"loose", 1, 0, "8", "text", "8"},
		{"loose", 2, 0, "9", "integer", "9"},
		{"strict_t", 0, 1, "008", "text", "008"},
		{"plain", 0, 1, "42", "text", "42"},
		{"plain", 0, 2, "3", "real", "3.0"},
		{"plain", 1, 3, "2026-12-26", "text", "2026-12-26"},
	} {
		m := load(t, db, c.table, "")
		if op := edit(db, m, c.row, c.col, c.text); op.Err != nil {
			t.Errorf("%s: %v", c.table, op.Err)
			continue
		}
		v := load(t, db, c.table, "").Rows[c.row].Cells[c.col]
		// ANY in an ordinary table has NUMERIC affinity: SQLite converts.
		if c.table == "loose" && c.col == 1 {
			c.wantClass = "integer"
		}
		if v.Class != c.wantClass || v.text() != c.wantString {
			t.Errorf("%s[%d][%d] = %s %q, want %s %q", c.table, c.row, c.col, v.Class, v.text(), c.wantClass, c.wantString)
		}
	}
	op := edit(db, load(t, db, "nokey", ""), 0, 0, "abc")
	if !strings.Contains(op.Info, "changed from integer to text") {
		t.Errorf("type change not reported: %+v", op)
	}
	if op := edit(db, load(t, db, "strict_t", ""), 0, 0, "abc"); op.Err == nil {
		t.Error("STRICT column accepted text")
	}
}

func TestStaleRowIsRefused(t *testing.T) {
	path := testFile(t)
	a, b := mustOpen(t, path, false), mustOpen(t, path, false)
	m := load(t, a, "plain", "")
	if _, err := b.Exec("UPDATE plain SET name='ABC' WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	if op := edit(a, m, 1, 2, "9"); op.Err == nil {
		t.Error("edit of a changed row was accepted (NOCASE column)")
	}
	if op := remove(a, m, 1); op.Err == nil {
		t.Error("delete of a changed row was accepted")
	}
}

func TestSearch(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	for term, want := range map[string]int{"äRG": 1, "%_": 1, "%": 1, "2.5": 1, "ABC": 1, "zzz": 0, "'": 0} {
		if n := load(t, db, "plain", term).Total; n != want {
			t.Errorf("search %q: %d rows, want %d", term, n, want)
		}
	}
	if n := load(t, db, "fts", "HELL").Total; n != 1 {
		t.Errorf("search in virtual table: %d", n)
	}
}

func TestPaging(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	m := readPage(context.Background(), db, find(t, db, "many"), 99, "", sortOrder{})
	if m.Page != 2 || len(m.Rows) != 50 || m.Rows[0].Rowid != 201 {
		t.Errorf("page %d, %d rows", m.Page, len(m.Rows))
	}
}

func TestInsertAndForeignKeys(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	if op := insertRow(db, find(t, db, "many"), nil, nil)().(opDoneMsg); op.Err != nil {
		t.Error(op.Err)
	}
	if op := insertRow(db, find(t, db, "child"), []string{"p"}, []any{"99"})().(opDoneMsg); op.Err == nil {
		t.Error("foreign key not enforced on insert")
	}
	if op := remove(db, load(t, db, "parent", ""), 0); op.Err == nil {
		t.Error("foreign key not enforced on delete")
	}
}

func TestReadonly(t *testing.T) {
	path := testFile(t)
	before, _ := os.ReadFile(path)
	db := mustOpen(t, path, true)
	m := load(t, db, "plain", "")
	if op := edit(db, m, 0, 1, "x"); op.Err == nil {
		t.Error("edit accepted")
	}
	if op := remove(db, m, 0); op.Err == nil {
		t.Error("delete accepted")
	}
	if op := insertRow(db, m.Ref, nil, nil)().(opDoneMsg); op.Err == nil {
		t.Error("insert accepted")
	}
	if _, err := db.Exec("PRAGMA query_only=0; CREATE TABLE evil(x)"); err == nil {
		t.Error("file is writable once query_only is off")
	}
	db.Close()
	if after, _ := os.ReadFile(path); string(before) != string(after) {
		t.Error("file changed")
	}
}

func TestReadonlyWAL(t *testing.T) {
	path := testFile(t)
	w := mustOpen(t, path, false)
	if _, err := w.Exec("PRAGMA journal_mode=WAL; INSERT INTO nokey VALUES (7,'wal')"); err != nil {
		t.Fatal(err)
	}
	if n := load(t, mustOpen(t, path, true), "nokey", "").Total; n != 3 {
		t.Errorf("%d rows, want 3 including the one in the log", n)
	}
}

func TestLockedFile(t *testing.T) {
	path := testFile(t)
	a, b := mustOpen(t, path, false), mustOpen(t, path, false)
	m := load(t, a, "plain", "")
	tx, err := b.Begin()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	op := edit(a, m, 0, 1, "x")
	if op.Err == nil || time.Since(start) < lockTimeout-time.Second {
		t.Errorf("after %v: %+v", time.Since(start), op)
	}
	tx.Rollback()
	if op := edit(a, m, 0, 1, "x"); op.Err != nil {
		t.Errorf("after unlock: %v", op.Err)
	}
}

func TestOpenErrors(t *testing.T) {
	dir := t.TempDir()
	missing, junk := filepath.Join(dir, "no.db"), filepath.Join(dir, "junk.db")
	os.WriteFile(junk, []byte(strings.Repeat("not a database ", 100)), 0o644)
	for _, p := range []string{missing, junk, dir} {
		if _, err := openDB(p, false); err == nil {
			t.Errorf("%s opened", p)
		}
	}
	if fileExists(missing) {
		t.Error("missing file was created")
	}
}

func TestDDL(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	for name, wants := range map[string][]string{
		"plain":           {"CREATE TABLE plain", "CREATE INDEX idx_plain", "CREATE TRIGGER trg", "END;"},
		"good":            {"CREATE VIEW good"},
		"fts":             {"CREATE VIRTUAL TABLE fts"},
		`we"ird [n] ü;--`: {`CREATE TABLE "we""ird`},
	} {
		text, err := buildDDL(context.Background(), db, "x.db", find(t, db, name))
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range wants {
			if !strings.Contains(text, w) {
				t.Errorf("%s: %q missing in\n%s", name, w, text)
			}
		}
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
