package main

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func sorted(t *testing.T, db *sql.DB, name, search string, page int, s sortOrder) tableLoadedMsg {
	t.Helper()
	msg := readPage(context.Background(), db, find(t, db, name), page, search, s)
	if msg.Err != nil {
		t.Fatalf("%s %v: %v", name, s, msg.Err)
	}
	return msg
}

// column joins the values of one column; ci is its index.
func column(msg tableLoadedMsg, ci int) string {
	var out []string
	for _, r := range msg.Rows {
		out = append(out, r.Cells[ci].text())
	}
	return strings.Join(out, ",")
}

func mustExec(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.Exec(q); err != nil {
		t.Fatal(err)
	}
}

func TestSortOrder(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	mustExec(t, db, `
		CREATE TABLE mix(id INTEGER PRIMARY KEY, v);
		INSERT INTO mix VALUES (1,'10'),(2,x'00'),(3,9),(4,NULL),(5,2.5),(6,'9'),(7,NULL);
		CREATE TABLE coll(n TEXT COLLATE NOCASE, b TEXT);
		INSERT INTO coll VALUES ('b','b'),('A','A'),('a','a'),('B','B');
		CREATE VIEW vcoll AS SELECT n, b FROM coll;
		CREATE TABLE odd("a""b" INT, "x y" INT, "c`+"\x1b\n"+`d" INT, rowid INT, "t.x" INT, "sel;--" INT);
		INSERT INTO odd VALUES (1,2,1,2,1,2),(2,1,2,1,2,1);
		INSERT INTO fts VALUES ('zebra'),('apple')`)

	for _, c := range []struct {
		table  string
		col    int
		s      sortOrder
		search string
		want   string
	}{
		{"mix", 0, sortOrder{"v", false}, "", "4,7,5,3,1,6,2"},
		{"mix", 0, sortOrder{"v", true}, "", "2,6,1,3,5,4,7"},
		{"mix", 0, sortOrder{"v", false}, "9", "3,6"},
		{"coll", 0, sortOrder{"n", false}, "", "A,a,b,B"},
		{"coll", 0, sortOrder{"n", true}, "", "b,B,A,a"},
		{"coll", 1, sortOrder{"b", false}, "", "A,B,a,b"},
		{"vcoll", 0, sortOrder{"n", false}, "", "A,a,b,B"},
		{"fts", 0, sortOrder{"body", true}, "", "zebra,hello,apple"},
		{"worowid", 1, sortOrder{"v", true}, "", "BLOB 10 B: 0102030405060708...,BLOB 10 B: 0102030405060708..."},
		{"worowid", 2, sortOrder{"v", true}, "", "2,1"},
		{"worowid", 2, sortOrder{"k", true}, "", "1,2"},
		{"gen", 1, sortOrder{"b", true}, "", "8"},
	} {
		if got := column(sorted(t, db, c.table, c.search, 0, c.s), c.col); got != c.want {
			t.Errorf("%s %v search %q: %s, want %s", c.table, c.s, c.search, got, c.want)
		}
	}
	for ci, c := range sorted(t, db, "odd", "", 0, sortOrder{}).Cols {
		if got := column(sorted(t, db, "odd", "", 0, sortOrder{c.Name, false}), ci); got != "1,2" {
			t.Errorf("%q ascending: %s", c.Name, got)
		}
		if got := column(sorted(t, db, "odd", "", 0, sortOrder{c.Name, true}), ci); got != "2,1" {
			t.Errorf("%q descending: %s", c.Name, got)
		}
	}
}

// Every row must appear exactly once over all pages, also with equal values.
func TestSortPaging(t *testing.T) {
	path := testFile(t)
	db := mustOpen(t, path, false)
	mustExec(t, db, "UPDATE many SET v = id % 3")
	db.Close()
	db = mustOpen(t, path, true)
	for _, desc := range []bool{false, true} {
		seen := map[string]bool{}
		prev := ""
		for page := 0; page < 3; page++ {
			for _, r := range sorted(t, db, "many", "", page, sortOrder{"v", desc}).Rows {
				seen[r.Cells[0].text()] = true
				if v := r.Cells[1].text(); prev != "" && v != prev && (v < prev) != desc {
					t.Fatalf("desc=%v: %s after %s", desc, v, prev)
				} else {
					prev = v
				}
			}
		}
		if len(seen) != 250 {
			t.Errorf("desc=%v: %d different rows", desc, len(seen))
		}
	}
}

// These are the terms readPage builds; "rowid" after a rowid alias must not
// make SQLite sort.
func TestSortUsesIndex(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	mustExec(t, db, "CREATE INDEX i_v ON many(v)")
	for _, order := range []string{
		sortOrder{"id", false}.orderBy() + ", t.rowid",
		sortOrder{"id", true}.orderBy() + ", t.rowid",
		sortOrder{"v", false}.orderBy() + `, t."id", t.rowid`,
	} {
		rs, err := db.Query("EXPLAIN QUERY PLAN SELECT t.* FROM main.many AS t ORDER BY " + order + " LIMIT 100")
		if err != nil {
			t.Fatal(err)
		}
		plan := ""
		for rs.Next() {
			var a, b, c int
			var detail string
			if err := rs.Scan(&a, &b, &c, &detail); err != nil {
				t.Fatal(err)
			}
			plan += detail + "; "
		}
		rs.Close()
		if strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("%s: %s", order, plan)
		}
	}
}

// ---------- keys ----------

func gridModel(t *testing.T, db *sql.DB, name string) model {
	t.Helper()
	m := model{db: db, width: 110, height: 26}
	m.input, m.searchInput = newInput(0, ""), newInput(200, "")
	m.filterInput, m.saveInput = newInput(100, ""), newInput(0, "")
	next, cmd := m.openTable(find(t, db, name))
	return finish(t, next.(model), cmd)
}

// finish runs a database command and hands its result to the model.
func finish(t *testing.T, m model, cmd tea.Cmd) model {
	t.Helper()
	if cmd == nil {
		t.Fatal("no command started")
	}
	next, _ := m.Update(cmd())
	return next.(model)
}

func pressKey(m model, k string) (model, tea.Cmd) {
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)})
	return next.(model), cmd
}

func TestSortKey(t *testing.T) {
	m := gridModel(t, mustOpen(t, testFile(t), true), "many")
	m, cmd := pressKey(m, ">")
	m = finish(t, m, cmd)
	m.rowCur, m.colCur = 7, 1

	for i, want := range []sortOrder{{"v", false}, {"v", true}, {}, {"v", false}} {
		old := m.sort
		m, cmd = pressKey(m, "s")
		if m.sort != old || !m.loading {
			t.Fatalf("step %d: the sort changed before the rows arrived", i)
		}
		if busy, c := pressKey(m, "s"); c != nil || !strings.Contains(busy.status, "Busy") {
			t.Fatal("a second sort was started")
		}
		m.rowCur = 3 // moved while waiting
		m = finish(t, m, cmd)
		if m.sort != want || m.page != 0 || m.rowCur != 0 || m.rowOff != 0 || m.colCur != 1 {
			t.Fatalf("step %d: %v page %d row %d col %d", i, m.sort, m.page, m.rowCur, m.colCur)
		}
	}
	m.colCur = 0
	m, cmd = pressKey(m, "s")
	if m = finish(t, m, cmd); m.sort != (sortOrder{"id", false}) {
		t.Fatalf("other column: %v", m.sort)
	}
	m, cmd = pressKey(m, ">")
	if m = finish(t, m, cmd); m.page != 1 || m.sort.Column != "id" {
		t.Fatalf("paging lost the sort: %v page %d", m.sort, m.page)
	}
}

func TestSortFailureKeepsState(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	// SQLite refuses unknown collations in CREATE TABLE, but a file may
	// come from a program that defines its own.
	mustExec(t, db, "CREATE TABLE odd(id INTEGER PRIMARY KEY, a INT, b TEXT COLLATE NOCASE)")
	mustExec(t, db, "INSERT INTO odd SELECT id, -id, id FROM many")
	path := dbPath(t, db)
	conn := mustOpenRaw(t, db)
	mustExec(t, conn, "PRAGMA writable_schema=ON; UPDATE sqlite_schema SET sql = replace(sql, 'NOCASE', 'custom') WHERE name = 'odd'")
	conn.Close()
	db = mustOpen(t, path, false)

	m := gridModel(t, db, "odd")
	m.colCur = 1
	m, cmd := pressKey(m, "s")
	m = finish(t, m, cmd)
	m, cmd = pressKey(m, ">")
	m = finish(t, m, cmd)
	m.rowCur, m.colCur = 5, 2
	before := column(tableLoadedMsg{Rows: m.rows}, 0)
	m, cmd = pressKey(m, "s")
	m = finish(t, m, cmd)
	if m.statusKind != stErr || !strings.Contains(m.status, "custom") {
		t.Fatalf("status %q", m.status)
	}
	if m.sort != (sortOrder{"a", false}) || m.page != 1 || m.rowCur != 5 || column(tableLoadedMsg{Rows: m.rows}, 0) != before {
		t.Errorf("state changed: %v page %d row %d", m.sort, m.page, m.rowCur)
	}
}

func dbPath(t *testing.T, db *sql.DB) string {
	t.Helper()
	var path string
	if err := db.QueryRow("SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	return path
}

// mustOpenRaw opens the same file without the defensive setting.
func mustOpenRaw(t *testing.T, db *sql.DB) *sql.DB {
	t.Helper()
	path := dbPath(t, db)
	db.Close()
	dsn, err := dataSource(path, false)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", strings.Replace(dsn, "_defensive=1", "_defensive=0", 1))
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	return raw
}

func TestSortColumnGone(t *testing.T) {
	db := mustOpen(t, testFile(t), false)
	m := gridModel(t, db, "many")
	m.colCur = 1
	m, cmd := pressKey(m, "s")
	m = finish(t, m, cmd)
	mustExec(t, db, "DROP VIEW broken; ALTER TABLE many RENAME COLUMN v TO w")
	m, cmd = pressKey(m, "r")
	m = finish(t, m, cmd)
	if m.statusKind == stErr || m.sort != (sortOrder{}) || len(m.rows) != pageSize {
		t.Errorf("sort %v, %d rows, status %q", m.sort, len(m.rows), m.status)
	}
}

func TestSortHeader(t *testing.T) {
	defer func(g glyphs) { gl = g }(gl)
	long := strings.Repeat("long ", 10)
	for _, g := range []glyphs{unicodeGlyphs, asciiGlyphs} {
		gl = g
		for _, name := range []string{"a", "id", long, "日本" + long, "e\x1b[31m" + long} {
			for _, pk := range []bool{false, true} {
				for _, desc := range []bool{false, true} {
					m := model{cols: []colInfo{{Name: name}}, sort: sortOrder{name, desc}}
					want := " " + g.Up
					if desc {
						want = " " + g.Down
					}
					if pk {
						m.pk, want = []string{name}, "*"+want
					}
					w := m.colWidths()[0]
					l := m.headerLabel(m.cols[0], w)
					if !strings.HasSuffix(l, want) || width(l) > w || strings.Contains(l, "\x1b") {
						t.Errorf("%q in %d cells", l, w)
					}
					if w < maxColWidth && !strings.HasPrefix(l, name) {
						t.Errorf("%q was shortened to %q", name, l)
					}
				}
			}
		}
	}
}

// The status bar shows the sort only when everything else still fits.
func TestSortStatusBar(t *testing.T) {
	m := gridModel(t, mustOpen(t, testFile(t), true), "many")
	for w := 60; w <= 160; w++ {
		m.width, m.sort = w, sortOrder{}
		plain := strings.TrimRight(m.viewStatusBar(), " ")
		m.sort = sortOrder{"v", true}
		bar := m.viewStatusBar()
		if width(bar) != w || !strings.HasPrefix(bar, plain) {
			t.Fatalf("width %d: %q", w, bar)
		}
	}
	if !strings.Contains(m.viewStatusBar(), "sort v "+gl.Down) {
		t.Error("no sort in a wide status bar")
	}
}
