package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func exportFile(t *testing.T) string {
	t.Helper()
	path := testFile(t)
	db := mustOpen(t, path, false)
	for _, q := range []string{
		`CREATE TABLE csv (id INTEGER PRIMARY KEY, "a,b" TEXT, d DATETIME, r REAL, x BLOB)`,
		`INSERT INTO csv VALUES
			(1, NULL, '2026-12-31', 1, x'00FF'),
			(2, '', '2026-12-31 08:00:00', 0.5, x''),
			(3, 'say "hi"', 'not a date', NULL, NULL),
			(4, 'a,b', NULL, 1e20, 'text'),
			(5, 'one' || char(10) || 'two', NULL, -2.25, 7),
			(6, 'cr' || char(13), NULL, 3, NULL),
			(7, '\.', NULL, 3, NULL),
			(8, ' =1+1; é', NULL, 3, NULL)`,
		`CREATE VIEW csvv AS SELECT id, "a,b" AS v FROM csv WHERE id < 3`,
		`CREATE TABLE csvmany (n INTEGER PRIMARY KEY, g INTEGER)`,
		`WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM c WHERE n < 2500) INSERT INTO csvmany SELECT n, n % 3 FROM c`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	db.Close()
	return path
}

func export(m model, file string, keys ...string) model {
	m = pressBlob(m, "w")
	m.export.input.SetValue(file)
	return pressBlob(m, append([]string{"enter"}, keys...)...)
}

func content(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const csvWant = `id,"a,b",d,r,x
1,,2026-12-31,1.0,\x00ff
2,"",2026-12-31 08:00:00,0.5,\x
3,"say ""hi""",not a date,,
4,"a,b",,1e+20,text
5,"one
two",,-2.25,7
6,"cr` + "\r" + `",,3.0,
7,\.,,3.0,
8, =1+1; é,,3.0,
`

func TestExportFormat(t *testing.T) {
	path, dir := exportFile(t), t.TempDir()
	for _, ro := range []bool{false, true} {
		out := filepath.Join(dir, fmt.Sprint(ro, ".csv"))
		m, _ := openBlobModel(t, path, "csv", ro)
		m = export(m, out)
		if m.dialog != dlgNone || m.loading || m.cancel != nil || !strings.HasPrefix(m.status, "Exported 8 rows to ") {
			t.Fatalf("dialog %v, status %q", m.dialog, m.status)
		}
		if got := content(t, out); got != csvWant {
			t.Errorf("got:\n%q\nwant:\n%q", got, csvWant)
		}
		if fi, _ := os.Stat(out); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
			t.Errorf("mode %v", fi.Mode())
		}
		m, _ = openBlobModel(t, path, "csvv", ro)
		export(m, out, "y")
		if got := content(t, out); got != "id,v\n1,\n2,\"\"\n" {
			t.Errorf("view: %q", got)
		}
	}
	noTempFiles(t, dir)
}

func TestCSVField(t *testing.T) {
	if a, b := csvField(`\.`, true), csvField(`\.`, false); a != `"\."` || b != `\.` {
		t.Error(a, b)
	}
}

func TestExportSearchSort(t *testing.T) {
	path, out := exportFile(t), filepath.Join(t.TempDir(), "o.csv")
	m, _ := openBlobModel(t, path, "csvmany", false)
	export(m, out)
	if got := content(t, out); strings.Count(got, "\n") != 2501 || !strings.HasSuffix(got, "\n2500,1\n") {
		t.Errorf("all pages: %d lines", strings.Count(got, "\n"))
	}
	m.search, m.sort = "249", sortOrder{Column: "n", Desc: true}
	m = settle(m.startLoad(m.reload()))
	m = export(m, out, "y")
	var want strings.Builder
	want.WriteString("n,g\n")
	for n := 2499; n >= 1; n-- {
		if strings.Contains(fmt.Sprint(n), "249") {
			fmt.Fprintf(&want, "%d,%d\n", n, n%3)
		}
	}
	if got := content(t, out); got != want.String() || strings.Count(got, "\n")-1 != m.total {
		t.Errorf("got %q, want %q, total %d", got, want.String(), m.total)
	}
	m.search = "nothing matches"
	m = settle(m.startLoad(m.reload()))
	export(m, out, "y")
	if got := content(t, out); got != "n,g\n" {
		t.Errorf("empty: %q", got)
	}
}

func TestExportTargets(t *testing.T) {
	path, dir := exportFile(t), t.TempDir()
	m, _ := openBlobModel(t, path, "csv", false)
	before := content(t, path)
	for _, f := range []string{path, path + "-wal", filepath.Join(dir, "no", "x.csv"), dir, ""} {
		if e := export(m, f); e.dialog != dlgExport || e.statusKind != stErr || e.export.confirm {
			t.Errorf("%q: %q", f, e.status)
		}
	}
	if content(t, path) != before {
		t.Error("the database was changed")
	}
	out := filepath.Join(dir, "o.csv")
	os.WriteFile(out, []byte("old"), 0o640)
	e := export(m, out)
	if !e.export.confirm {
		t.Fatal("no question before overwriting")
	}
	if e = pressBlob(e, "n"); e.export.confirm || e.dialog != dlgExport || content(t, out) != "old" {
		t.Error("n must keep the file and the dialog")
	}
	// A file that appears after the check is not overwritten either.
	q, args := exportQuery(m.cur, m.cols, m.pk, "", sortOrder{})
	msg := exportCSV(t.Context(), m.db, m.path, m.cols, q, args, out, false)().(exportMsg)
	if msg.Err == nil || content(t, out) != "old" {
		t.Error("overwrote a new file")
	}
	pressBlob(e, "enter", "y")
	if content(t, out) != csvWant {
		t.Error("not overwritten")
	}
	if fi, _ := os.Stat(out); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", fi.Mode())
	}
	noTempFiles(t, dir)
}

func TestExportStop(t *testing.T) {
	path, dir := exportFile(t), t.TempDir()
	out := filepath.Join(dir, "o.csv")
	os.WriteFile(out, []byte("old"), 0o600)
	for _, key := range []tea.KeyType{tea.KeyEsc, tea.KeyCtrlC} {
		m, db := openBlobModel(t, path, "csvv", false)
		if _, err := db.Exec(`DROP VIEW csvv`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`CREATE VIEW csvv AS WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM c) SELECT n AS id, 'x' AS v FROM c`); err != nil {
			t.Fatal(err)
		}
		m = pressBlob(m, "w")
		m.export.input.SetValue(out)
		m = pressBlob(m, "enter")
		next, cmd := m.Update(typed("y"))
		done := make(chan tea.Msg, 1)
		go func() { done <- cmd() }()
		time.Sleep(100 * time.Millisecond)
		next, _ = next.(model).Update(tea.KeyMsg{Type: key})
		select {
		case msg := <-done:
			next, cmd = next.(model).Update(msg)
		case <-time.After(5 * time.Second):
			t.Fatal("does not stop")
		}
		m = next.(model)
		if key == tea.KeyCtrlC {
			if cmd == nil || cmd() != tea.Quit() {
				t.Error("Ctrl+C must quit")
			}
		} else if m.loading || m.dialog != dlgExport || m.status != "Not exported: stopped" {
			t.Errorf("status %q", m.status)
		}
		if content(t, out) != "old" {
			t.Error("the old file was changed")
		}
		noTempFiles(t, dir)
		if _, err := db.Exec(`DROP VIEW csvv`); err != nil { // the connection still works
			t.Fatal(err)
		}
		db.Exec(`CREATE VIEW csvv AS SELECT 1 AS id, 2 AS v`)
	}
}

func TestExportScreen(t *testing.T) {
	path, dir := exportFile(t), t.TempDir()
	out := filepath.Join(dir, "o.csv")
	os.WriteFile(out, nil, 0o600)
	for _, size := range [][2]int{{100, 24}, {40, 10}} {
		m, _ := openBlobModel(t, path, "csv", false)
		m.width, m.height = size[0], size[1]
		check := func(m model, want string) {
			t.Helper()
			v := m.View()
			if lipgloss.Width(v) != m.width || lipgloss.Height(v) != m.height {
				t.Errorf("%v: screen is %dx%d", size, lipgloss.Width(v), lipgloss.Height(v))
			}
			if !strings.Contains(v, want) {
				t.Errorf("%v: %q is missing:\n%s", size, want, v)
			}
		}
		m = pressBlob(m, "w")
		check(m, "Export csv to CSV")
		m.export.input.SetValue(out)
		m = pressBlob(m, "enter")
		check(m, "Overwrite it?")
		next, _ := m.Update(typed("y"))
		check(next.(model), "Exporting")
	}
}
