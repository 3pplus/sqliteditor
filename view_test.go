package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// A value longer than the field must scroll, so that the cursor and what is
// typed at the end can be seen.
func TestLongInputShowsCursor(t *testing.T) {
	for _, c := range []struct{ value, end string }{
		{strings.Repeat("a", 200) + "END", "END"},
		{strings.Repeat("漢", 100) + "字", "字"},
	} {
		ti := newInput(0, "")
		ti.SetValue(c.value)
		ti.Focus()
		ti.CursorEnd()
		sizeInput(&ti, 40)
		if v := ansi.Strip(ti.View()); !strings.Contains(v, c.end) || ansi.StringWidth(v) > 41 {
			t.Errorf("end of the value is hidden: %q", v)
		}
		ti.CursorStart()
		sizeInput(&ti, 40)
		if v := ansi.Strip(ti.View()); strings.Contains(v, c.end) || ansi.StringWidth(v) > 41 {
			t.Errorf("start of the value is hidden: %q", v)
		}
	}
}

// Page and search belong to the rows on screen, also when a load fails.
func TestFailedLoadKeepsPageAndSearch(t *testing.T) {
	path := testFile(t)
	if _, err := mustOpen(t, path, false).Exec(`CREATE TABLE pages(a);
		INSERT INTO pages WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 250) SELECT 'x' || i FROM n`); err != nil {
		t.Fatal(err)
	}
	m, db := openBlobModel(t, path, "pages", false)
	m.searchInput = newInput(0, "")
	m = pressBlob(m, ">")
	if m.page != 1 || len(m.rows) != 100 {
		t.Fatalf("page %d, %d rows", m.page, len(m.rows))
	}
	m.rowCur = 7
	if _, err := db.Exec("PRAGMA legacy_alter_table=1; ALTER TABLE pages RENAME TO gone"); err != nil {
		t.Fatal(err)
	}
	for _, keys := range [][]string{{">"}, {"<"}, {"/", "x1", "enter"}} {
		m = pressBlob(m, keys...)
		if m.statusKind != stErr || m.page != 1 || m.search != "" || m.rowCur != 7 || len(m.rows) != 100 {
			t.Errorf("%q: page %d, search %q, row %d, status %q", keys, m.page, m.search, m.rowCur, m.status)
		}
	}
	if _, err := db.Exec("PRAGMA legacy_alter_table=1; ALTER TABLE gone RENAME TO pages"); err != nil {
		t.Fatal(err)
	}
	if m = pressBlob(m, "/", "x25", "enter"); m.search != "x25" || m.page != 0 || m.rowCur != 0 || m.total != 2 {
		t.Errorf("search: %q page %d row %d total %d %s", m.search, m.page, m.rowCur, m.total, m.status)
	}
	if m = pressBlob(m, "esc"); m.search != "" || m.total != 250 {
		t.Errorf("clear: %q total %d", m.search, m.total)
	}
}

// Wherever the cursor is, the field shows it and the text next to it.
func TestLongInputAtEveryPosition(t *testing.T) {
	runes := []rune(strings.Repeat("abcde漢字fghij", 15))
	ti := newInput(0, "")
	ti.SetValue(string(runes))
	ti.Focus()
	for p := 0; p < len(runes); p++ {
		ti.SetCursor(p)
		c := ti
		sizeInput(&c, 30)
		c.Cursor.SetChar("") // View sets it to the character under the cursor
		v := ansi.Strip(c.View())
		around := string(runes[p : p+1])
		if c.Position() != p || !strings.Contains(v, around) || ansi.StringWidth(v) > 32 {
			t.Fatalf("position %d (%s): %q", p, around, v)
		}
		if start := maxInt(0, p-2); !strings.Contains(v, string(runes[start:p+1])) && !strings.Contains(v, string(runes[p:minInt(len(runes), p+3)])) {
			t.Fatalf("position %d is not in view: %q", p, v)
		}
	}
}

func openDDLSave(t *testing.T, path string, ro bool) model {
	t.Helper()
	m, _ := openBlobModel(t, path, "b", ro)
	m.saveInput = newInput(0, "")
	return pressBlob(m, "D", "w")
}

// The DDL must never replace the database, whatever name leads to it.
func TestDDLIsNotSavedOverTheDatabase(t *testing.T) {
	for _, ro := range []bool{false, true} {
		path := blobFile(t)
		before, _ := os.ReadFile(path)
		link := path + ".link"
		if err := os.Symlink(path, link); err != nil {
			t.Skip(err)
		}
		m := openDDLSave(t, path, ro)
		for _, name := range []string{path, link, path + "-journal", path + "-wal", filepath.Dir(path)} {
			m.saveInput.SetValue(name)
			m = pressBlob(m, "enter")
			if m.saveConfirm || m.dialog != dlgSave || m.statusKind != stErr {
				t.Errorf("%s: confirm %v, dialog %d, status %q", name, m.saveConfirm, m.dialog, m.status)
			}
			if msg := saveDDL(path, name, "x", true)().(savedMsg); msg.Err == nil {
				t.Errorf("%s: saveDDL accepted it", name)
			}
		}
		if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
			t.Error("the database has changed")
		}
		out := filepath.Join(t.TempDir(), "ddl.sql")
		m.saveInput.SetValue(out)
		if m = pressBlob(m, "enter"); m.statusKind != stOk || m.dialog != dlgDDL || !fileExists(out) {
			t.Errorf("normal save: %q", m.status)
		}
		m = pressBlob(m, "w")
		m.saveInput.SetValue(out)
		if m = pressBlob(m, "enter"); !m.saveConfirm {
			t.Error("no question before overwriting")
		}
		if m = pressBlob(m, "y"); m.statusKind != stOk || m.dialog != dlgDDL {
			t.Errorf("overwrite: %q", m.status)
		}
	}
}

// Keys must not leave a dialog whose change is still running.
func TestKeysWaitForRunningChange(t *testing.T) {
	m, _ := openBlobModel(t, blobFile(t), "b", false)
	for _, d := range []dialogKind{dlgEdit, dlgInsert, dlgConfirm, dlgSave} {
		c := m
		c.dialog, c.loading = d, true
		next, cmd := c.Update(tea.KeyMsg{Type: tea.KeyEsc})
		if next.(model).dialog != d || cmd != nil {
			t.Errorf("dialog %d was left", d)
		}
	}
}

func TestClipboardInOneLineInputs(t *testing.T) {
	m, _ := openBlobModel(t, blobFile(t), "b", false)
	m.input = newInput(0, "")
	m.input.Focus()
	m.dialog, m.keySeq = dlgEdit, 5
	next, _ := m.Update(clipMsg{seq: 5, text: "esc\ntwo\tx"})
	if got := next.(model); got.input.Value() != "esc two x" || got.dialog != dlgEdit || !strings.Contains(got.status, "replaced") {
		t.Errorf("paste: %q, status %q", got.input.Value(), got.status)
	}
	next, _ = m.Update(clipMsg{seq: 5, text: "plain"})
	if got := next.(model); got.input.Value() != "plain" || got.status != "" {
		t.Errorf("plain paste: %q, status %q", got.input.Value(), got.status)
	}
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	next, _ = next.Update(clipMsg{seq: 5, text: "late"})
	if got := next.(model); got.input.Value() != "a" || !strings.Contains(got.status, "Not pasted") {
		t.Errorf("late paste: %q, status %q", got.input.Value(), got.status)
	}
	next, _ = m.Update(clipMsg{seq: 5, err: os.ErrNotExist})
	if got := next.(model); !strings.Contains(got.status, "clipboard") {
		t.Errorf("error: %q", got.status)
	}
}

// On a low screen the BLOB questions must be complete.
func TestBlobQuestionsOnLowScreen(t *testing.T) {
	m, _ := openBlobModel(t, blobFile(t), "b", false)
	m.width, m.height, m.dialog = 40, 10, dlgBlob
	for i, c := range m.cols {
		if c.blob() {
			m.colCur = i
		}
	}
	m.blobDlg.path = "/" + strings.Repeat("long/", 20) + "end.bin"
	for _, step := range []blobStep{blobOverwrite, blobReplace, blobSetNull} {
		m.blobDlg.step = step
		lines := strings.Split(ansi.Strip(m.View()), "\n")
		v := strings.Join(lines, "\n")
		if len(lines) != 10 || !strings.Contains(v, "(y/n)") || step != blobSetNull && !strings.Contains(v, "end.bin") {
			t.Errorf("step %d:\n%s", step, v)
		}
	}
}
