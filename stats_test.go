package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func statValue(lines []statLine, label string) string {
	for _, l := range lines {
		if l.Label == label && l.Value != "" {
			return l.Value
		}
	}
	return "(missing)"
}

func TestStats(t *testing.T) {
	path := testFile(t)
	db := mustOpen(t, path, false)
	if _, err := db.Exec(`
		CREATE TABLE st(id INTEGER PRIMARY KEY, a TEXT UNIQUE, b INT);
		WITH RECURSIVE s(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM s WHERE x<5000) INSERT INTO st SELECT x, 'text ' || x, x FROM s;
		CREATE UNIQUE INDEX st_b ON st(b DESC, lower(a));
		CREATE TABLE gone(x); WITH RECURSIVE s(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM s WHERE x<100) INSERT INTO gone SELECT zeroblob(4000) FROM s; DROP TABLE gone;`); err != nil {
		t.Fatal(err)
	}
	get := func(name string) []statLine {
		t.Helper()
		msg := fetchStats(db, find(t, db, name))().(statsMsg)
		if msg.Err != nil {
			t.Fatalf("%s: %v", name, msg.Err)
		}
		return msg.Lines
	}
	lines := get("st")
	for label, want := range map[string]string{"Rows": "5,000", "Average row size": "15 bytes", "ANALYZE was run": "no (it improves query plans)", "Journal mode": "delete", "Encoding": "UTF-8", "Page size": "4,096 bytes"} {
		if got := statValue(lines, label); got != want {
			t.Errorf("%s: %q, want %q", label, got, want)
		}
	}
	for _, label := range []string{"Table size", "st_b", "sqlite_autoindex_st_1", "File size"} {
		if got := statValue(lines, label); !strings.HasSuffix(got, "kB") {
			t.Errorf("%s: %q", label, got)
		}
	}
	if got := statValue(lines, "VACUUM would free"); !strings.HasPrefix(got, "4") || !strings.Contains(got, "%") {
		t.Errorf("free space: %q", got)
	}
	lines = get("st_b")
	if statValue(lines, "Columns") != "b DESC, (expression)" || statValue(lines, "Unique") != "yes" || statValue(lines, "Table") != "st" {
		t.Errorf("index: %v", lines)
	}
	if got := get("good"); got[0].Label != "Database" {
		t.Errorf("view: %v", got)
	}
	if _, err := db.Exec("ANALYZE"); err != nil {
		t.Fatal(err)
	}
	if got := statValue(get("st"), "ANALYZE was run"); got != "yes" {
		t.Errorf("after ANALYZE: %q", got)
	}
}

// TestStatsEverywhere opens the dialog on every entry, read-only and in small
// terminals, and checks the size of the screen.
func TestStatsEverywhere(t *testing.T) {
	path := testFile(t)
	before, _ := os.ReadFile(path)
	m, _ := openBlobModel(t, path, "plain", true)
	list, err := fetchTables(t.Context(), m.db)
	if err != nil {
		t.Fatal(err)
	}
	m.tables = list
	check := func(m model) {
		t.Helper()
		lines := strings.Split(m.View(), "\n")
		if len(lines) != m.height {
			t.Fatalf("%d lines instead of %d", len(lines), m.height)
		}
		for _, l := range lines {
			if width(l) != m.width {
				t.Fatalf("%d cells instead of %d: %q", width(l), m.width, l)
			}
		}
	}
	for _, size := range [][2]int{{40, 10}, {80, 24}} {
		m.width, m.height = size[0], size[1]
		for i := range m.visibleTables() {
			m.focus, m.tableCursor = focusTables, i
			check(m)
			m = pressBlob(m, "p")
			if m.dialog != dlgStats {
				ref, _ := m.cursorTable()
				t.Fatalf("%s: %s", ref.Display(), m.status)
			}
			check(m)
			m = pressBlob(m, "G")
			check(m)
			if m = pressBlob(m, "esc"); m.dialog != dlgNone {
				t.Fatal("esc does not close")
			}
		}
	}
	m.focus = focusGrid
	if m = pressBlob(m, "p"); m.dialog != dlgStats || !strings.Contains(m.stats.title, "plain") {
		t.Errorf("grid: %q %s", m.stats.title, m.status)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Error("the file was changed")
	}
}
