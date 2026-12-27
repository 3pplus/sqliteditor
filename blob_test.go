package main

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

const blobSchema = `
CREATE TABLE b(id INTEGER PRIMARY KEY, t TEXT, v BLOB, g BLOB AS (v) VIRTUAL, nn BLOB NOT NULL DEFAULT x'01');
INSERT INTO b(id, t, v) VALUES (1, x'c3a900', x'00112233445566778899'), (2, 'text', NULL), (3, 'e', x'');
CREATE TABLE dup(rowid TEXT, _rowid_ TEXT, oid BLOB);
INSERT INTO dup VALUES ('same', '', x'000000000000000001'), ('same', '', x'000000000000000001'),
	('diff', '', x'000000000000000001'), ('diff', '', x'000000000000000002');
CREATE VIEW bv AS SELECT t, v FROM b;
`

// openBlobModel opens a table in a model as if the user had done it.
func openBlobModel(t *testing.T, path, table string, ro bool) (model, *sql.DB) {
	t.Helper()
	db := mustOpen(t, path, ro)
	m := model{path: path, db: db, readonly: ro, width: 80, height: 20, dbName: "x.db", focus: focusGrid}
	m.cur = find(t, db, table)
	return settle(m.startLoad(m.reload())), db
}

// settle runs database and file commands until none is left. Other commands
// only make the cursor blink.
func settle(next tea.Model, cmd tea.Cmd) model {
	m := next.(model)
	for m.loading && cmd != nil {
		next, cmd = m.Update(cmd())
		m = next.(model)
	}
	return m
}

var blobKeys = map[string]tea.KeyType{"enter": tea.KeyEnter, "esc": tea.KeyEsc, "ctrl+n": tea.KeyCtrlN}

func pressBlob(m model, keys ...string) model {
	for _, k := range keys {
		msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		if kt, ok := blobKeys[k]; ok {
			msg = tea.KeyMsg{Type: kt}
		}
		next, cmd := m.Update(msg)
		m = settle(next, cmd)
	}
	return m
}

func at(m model, r, c int) model { m.rowCur, m.colCur = r, c; return m }

// typeName replaces the proposed file name.
func typeName(m model, name string) model { m.blobDlg.input.SetValue(name); return m }

func blobFile(t *testing.T) string {
	path := testFile(t)
	if _, err := mustOpen(t, path, false).Exec(blobSchema); err != nil {
		t.Fatal(err)
	}
	return path
}

func noTempFiles(t *testing.T, dir string) {
	t.Helper()
	if l, _ := filepath.Glob(filepath.Join(dir, ".sqliteditor-*")); len(l) > 0 {
		t.Errorf("temporary files left: %v", l)
	}
}

func TestBlobRoundTrip(t *testing.T) {
	big := make([]byte, 5<<20+3)
	for i := range big {
		big[i] = byte(i * i >> 7)
	}
	path, dir := blobFile(t), t.TempDir()
	m, db := openBlobModel(t, path, "b", false)
	cells := []struct{ row, col int }{{0, 2}, {1, 2}, {0, 1}} // BLOB, NULL, BLOB in a TEXT column
	for _, data := range [][]byte{{7}, {0, 0, 0}, big, {}, []byte("caf\xc3\xa9\r\n\x00x")} {
		for _, at0 := range cells {
			in, out := filepath.Join(dir, "in"), filepath.Join(dir, "out")
			os.WriteFile(in, data, 0o644)
			os.Remove(out)
			m = pressBlob(typeName(pressBlob(at(m, at0.row, at0.col), "enter", "o"), in), "enter")
			if m.blobDlg.step != blobReplace {
				t.Fatalf("no confirmation: %s", m.status)
			}
			if !strings.Contains(m.View(), blobSize(int64(len(data)))) {
				t.Error("new size not shown")
			}
			// Exactly the confirmed bytes are stored.
			os.WriteFile(in, []byte("changed later"), 0o644)
			m = pressBlob(m, "y")
			if m.dialog != dlgNone || m.status != "Cell updated." && !strings.HasPrefix(m.status, "Cell updated;") {
				t.Fatalf("not stored: %s", m.status)
			}
			var class string
			var n int
			q := quote(m.cols[at0.col].Name)
			if err := db.QueryRow("SELECT typeof("+q+"), length("+q+") FROM b WHERE id=?", at0.row+1).Scan(&class, &n); err != nil {
				t.Fatal(err)
			}
			if class != "blob" || n != len(data) {
				t.Errorf("stored %s with %d bytes, want blob with %d", class, n, len(data))
			}
			m = pressBlob(typeName(pressBlob(m, "e", "w"), out), "enter")
			if m.dialog != dlgBlob || m.blobDlg.step != blobInfo || !strings.Contains(m.status, out) {
				t.Fatalf("not saved: %s", m.status)
			}
			if got, err := os.ReadFile(out); err != nil || !bytes.Equal(got, data) {
				t.Errorf("%d bytes came back differently (%v)", len(data), err)
			}
			m = pressBlob(m, "esc")
		}
	}
	noTempFiles(t, dir)
}

func TestBlobKeyColumns(t *testing.T) {
	path, dir := blobFile(t), t.TempDir()
	m, db := openBlobModel(t, path, "worowid", false)
	in := filepath.Join(dir, "in")
	// The keys differ only after the first eight bytes.
	for i, last := range []byte{0x0A, 0x0B} {
		out := filepath.Join(dir, string('a'+rune(i)))
		m = pressBlob(typeName(pressBlob(at(m, i, 1), "enter", "w"), out), "enter", "esc")
		if got, _ := os.ReadFile(out); !bytes.Equal(got, []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, last}) {
			t.Errorf("row %d: % x", i, got)
		}
	}
	os.WriteFile(in, []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 0x0B}, 0o644)
	if m = pressBlob(typeName(pressBlob(at(m, 0, 1), "enter", "o"), in), "enter", "y"); m.statusKind != stErr || m.dialog != dlgBlob {
		t.Errorf("duplicate key accepted: %s", m.status)
	}
	if m.blobDlg.input.Value() != in {
		t.Error("file name lost after the failure")
	}
	os.WriteFile(in, nil, 0o644)
	m = pressBlob(m, "enter", "y")
	var n int
	db.QueryRow("SELECT count(*) FROM worowid WHERE v = x'' AND typeof(v) = 'blob' AND n = 1").Scan(&n)
	if n != 1 {
		t.Errorf("key not replaced by an empty BLOB: %s", m.status)
	}
	out := filepath.Join(dir, "empty")
	m = pressBlob(typeName(pressBlob(at(m, 0, 1), "enter", "w"), out), "enter")
	if fi, err := os.Stat(out); err != nil || fi.Size() != 0 {
		t.Errorf("empty key: %v %s", err, m.status)
	}
}

func TestBlobStaleRow(t *testing.T) {
	path, dir := blobFile(t), t.TempDir()
	m, _ := openBlobModel(t, path, "b", false)
	other := mustOpen(t, path, false)
	out, in := filepath.Join(dir, "out"), filepath.Join(dir, "in")
	os.WriteFile(out, []byte("old"), 0o644)
	os.WriteFile(in, []byte("new"), 0o644)
	m = pressBlob(typeName(pressBlob(at(m, 0, 2), "enter", "w"), out), "enter")
	if m.blobDlg.step != blobOverwrite {
		t.Fatal("no question before overwriting")
	}
	if _, err := other.Exec("UPDATE b SET v = x'0011223344556677889900' WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	m = pressBlob(m, "y")
	if m.statusKind != stErr || !strings.Contains(m.status, "no longer has the values") {
		t.Errorf("stale row: %s", m.status)
	}
	if b, _ := os.ReadFile(out); string(b) != "old" {
		t.Error("file overwritten although the row changed")
	}
	m = pressBlob(typeName(pressBlob(m, "esc", "o"), in), "enter", "y")
	if m.statusKind != stErr || m.dialog != dlgBlob {
		t.Errorf("stale row replaced: %s", m.status)
	}
	m = pressBlob(m, "esc", "ctrl+n", "y")
	if m.statusKind != stErr {
		t.Errorf("stale row set to NULL: %s", m.status)
	}
	noTempFiles(t, dir)
}

func TestBlobSeveralRows(t *testing.T) {
	path, dir := blobFile(t), t.TempDir()
	m, _ := openBlobModel(t, path, "dup", false)
	out := filepath.Join(dir, "out")
	m = pressBlob(typeName(pressBlob(at(m, 2, 2), "enter", "w"), out), "enter")
	if m.statusKind != stErr || fileExists(out) {
		t.Errorf("different BLOBs saved: %s", m.status)
	}
	m = pressBlob(m, "esc", "esc")
	m = pressBlob(typeName(pressBlob(at(m, 0, 2), "enter", "w"), out), "enter")
	if b, _ := os.ReadFile(out); !bytes.Equal(b, []byte{0, 0, 0, 0, 0, 0, 0, 0, 1}) {
		t.Errorf("equal BLOBs not saved: %s", m.status)
	}
}

func TestBlobReadonly(t *testing.T) {
	path, dir := blobFile(t), t.TempDir()
	before, _ := os.ReadFile(path)
	for _, c := range []struct {
		table          string
		ro             bool
		row, col, null int // null: a row with NULL in the same column
	}{{"b", true, 0, 2, 1}, {"bv", false, 0, 1, 1}, {"b", false, 0, 3, 1}} {
		m, _ := openBlobModel(t, path, c.table, c.ro)
		if n := pressBlob(at(m, c.null, c.col), "enter"); n.dialog != dlgNone || n.statusKind != stErr {
			t.Errorf("%s: NULL opened a dialog", c.table)
		}
		m = pressBlob(at(m, c.row, c.col), "enter")
		if v := m.View(); strings.Contains(v, "replace") || strings.Contains(v, "ctrl+n") || !strings.Contains(v, "save to file") {
			t.Errorf("%s: wrong keys offered", c.table)
		}
		for _, k := range []string{"o", "ctrl+n"} {
			if m = pressBlob(m, k); m.blobDlg.step != blobInfo || m.statusKind != stErr {
				t.Errorf("%s: %s accepted", c.table, k)
			}
		}
		out := filepath.Join(dir, "out")
		os.Remove(out)
		m = pressBlob(typeName(pressBlob(m, "w"), out), "enter")
		if b, _ := os.ReadFile(out); len(b) != 10 {
			t.Errorf("%s: not saved: %s", c.table, m.status)
		}
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Error("database file changed")
	}
}

func TestBlobNull(t *testing.T) {
	m, db := openBlobModel(t, blobFile(t), "b", false)
	m = pressBlob(at(m, 0, 4), "enter", "ctrl+n", "y")
	if m.dialog != dlgBlob || !strings.Contains(m.View(), "NOT NULL") {
		t.Errorf("NOT NULL error not visible in the dialog: %s", m.status)
	}
	m = pressBlob(m, "esc")
	m = pressBlob(at(m, 0, 2), "enter", "ctrl+n", "n", "esc", "enter", "ctrl+n", "esc", "esc")
	var n int
	if db.QueryRow("SELECT count(*) FROM b WHERE v IS NULL").Scan(&n); n != 1 {
		t.Error("set to NULL without a yes")
	}
	m = pressBlob(m, "enter", "ctrl+n", "y")
	if db.QueryRow("SELECT count(*) FROM b WHERE v IS NULL").Scan(&n); n != 2 || m.dialog != dlgNone {
		t.Errorf("not set to NULL: %s", m.status)
	}
	if m = pressBlob(m, "enter"); strings.Contains(m.View(), "save to file") {
		t.Error("saving offered for NULL")
	}
	if m = pressBlob(m, "w", "ctrl+n"); m.blobDlg.step != blobInfo {
		t.Error("w or ctrl+n accepted for NULL")
	}
}

func TestBlobOverwrite(t *testing.T) {
	path, dir := blobFile(t), t.TempDir()
	m, _ := openBlobModel(t, path, "b", false)
	out := filepath.Join(dir, "out")
	os.WriteFile(out, []byte("old"), 0o600)
	m = pressBlob(typeName(pressBlob(at(m, 0, 2), "enter", "w"), out), "enter", "n")
	if b, _ := os.ReadFile(out); string(b) != "old" || m.blobDlg.step != blobSaveName {
		t.Error("overwritten after no")
	}
	m = pressBlob(m, "enter")
	// A late paste must not redirect the confirmed file.
	m = pressBlob(typeName(m, filepath.Join(dir, "elsewhere")), "y")
	if b, _ := os.ReadFile(out); len(b) != 10 || fileExists(filepath.Join(dir, "elsewhere")) {
		t.Errorf("not overwritten: %s", m.status)
	}
	if fi, _ := os.Stat(out); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("permissions became %v", fi.Mode().Perm())
	}
	for _, name := range []string{dir, dir + string(os.PathSeparator), filepath.Join(dir, "none") + string(os.PathSeparator)} {
		m = pressBlob(typeName(pressBlob(m, "w"), name), "enter")
		if m.statusKind != stErr || !strings.Contains(m.status, "directory") {
			t.Errorf("%s: %s", name, m.status)
		}
		m = pressBlob(m, "esc")
	}
	noTempFiles(t, dir)
}

func TestBlobDatabaseFilesAreProtected(t *testing.T) {
	path, dir := blobFile(t), t.TempDir()
	w := mustOpen(t, path, false)
	if _, err := w.Exec("PRAGMA journal_mode=WAL; UPDATE b SET t='x' WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.db")
	hard := filepath.Join(dir, "hard.db")
	names := []string{path, path + "-wal", path + "-shm", path + "-journal"}
	if err := os.Symlink(path, link); err != nil {
		t.Logf("no symbolic links here: %v", err)
		link = path
	} else {
		names = append(names, link)
	}
	if os.Link(path, hard) == nil {
		names = append(names, hard)
	}
	for _, opened := range []string{path, link} {
		m, _ := openBlobModel(t, opened, "b", false)
		m = pressBlob(at(m, 0, 2), "enter")
		for _, name := range names {
			for _, key := range []string{"w", "o"} {
				if key == "o" && !fileExists(name) {
					continue
				}
				m = pressBlob(typeName(pressBlob(m, key), name), "enter")
				if m.statusKind != stErr || !strings.Contains(m.status, "open database") {
					t.Errorf("%s %s: %s", key, name, m.status)
				}
				m = pressBlob(m, "esc")
			}
		}
	}
	if fileExists(path + "-journal") {
		t.Error("journal created")
	}
	var ok string
	if w.QueryRow("PRAGMA integrity_check").Scan(&ok); ok != "ok" {
		t.Error(ok)
	}
}

func TestBlobSymlinkTarget(t *testing.T) {
	path, dir := blobFile(t), t.TempDir()
	target, link, broken := filepath.Join(dir, "target"), filepath.Join(dir, "link"), filepath.Join(dir, "broken")
	os.WriteFile(target, []byte("old"), 0o644)
	if err := os.Symlink(target, link); err != nil {
		t.Skip(err)
	}
	os.Symlink(filepath.Join(dir, "nothing"), broken)
	m, _ := openBlobModel(t, path, "b", false)
	m = pressBlob(typeName(pressBlob(at(m, 0, 2), "enter", "w"), link), "enter", "y")
	if b, _ := os.ReadFile(target); len(b) != 10 {
		t.Errorf("target not written: %s", m.status)
	}
	if li, _ := os.Lstat(link); li.Mode()&os.ModeSymlink == 0 {
		t.Error("link replaced by a file")
	}
	if m = pressBlob(typeName(pressBlob(m, "w"), broken), "enter"); m.statusKind != stErr {
		t.Error("broken link accepted")
	}
}

func TestBlobSizeLimit(t *testing.T) {
	defer func(n int64) { blobFileLimit = n }(blobFileLimit)
	blobFileLimit = 1000
	path, dir := blobFile(t), t.TempDir()
	in := filepath.Join(dir, "in")
	os.WriteFile(in, make([]byte, 1000), 0o644)
	if data, err := readRegular(path, in); err != nil || len(data) != 1000 {
		t.Errorf("file at the limit: %v", err)
	}
	os.WriteFile(in, make([]byte, 1001), 0o644)
	m, _ := openBlobModel(t, path, "b", false)
	m = pressBlob(typeName(pressBlob(at(m, 0, 2), "enter", "o"), in), "enter")
	if m.statusKind != stErr || m.blobDlg.step != blobOpenName || !strings.Contains(m.status, "larger than") {
		t.Errorf("file over the limit: %s", m.status)
	}
	// Files in /proc report a size of 0, so only the limit while reading helps.
	if fi, err := os.Stat("/proc/cpuinfo"); err == nil && fi.Size() == 0 {
		blobFileLimit = 10
		if _, err := readRegular(path, "/proc/cpuinfo"); err == nil {
			t.Error("limit not enforced while reading")
		}
	}
}

func TestBlobFileErrors(t *testing.T) {
	path, dir := blobFile(t), t.TempDir()
	m, _ := openBlobModel(t, path, "b", false)
	m = pressBlob(at(m, 0, 2), "enter")
	refuse := func(key, name string) {
		t.Helper()
		m = pressBlob(typeName(pressBlob(m, key), name), "enter")
		if m.statusKind != stErr || m.loading || m.blobDlg.input.Value() != name {
			t.Errorf("%s %s: %q", key, name, m.status)
		}
		if strings.Contains(m.status, ".tmp") {
			t.Errorf("temporary name shown: %s", m.status)
		}
		m = pressBlob(m, "esc")
	}
	refuse("o", "")
	refuse("w", "")
	refuse("o", dir)
	refuse("o", filepath.Join(dir, "missing"))
	refuse("w", filepath.Join(dir, "missing", "file"))
	if runtime.GOOS == "windows" {
		return
	}
	refuse("o", "/dev/null")
	refuse("w", "/dev/null")
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	locked := filepath.Join(dir, "locked")
	os.WriteFile(locked, []byte("old"), 0o400)
	refuse("w", locked)
	os.Chmod(locked, 0)
	refuse("o", locked)
	sub := filepath.Join(dir, "sub")
	os.Mkdir(sub, 0o755)
	kept := filepath.Join(sub, "kept")
	os.WriteFile(kept, []byte("old"), 0o644)
	os.Chmod(sub, 0o555)
	defer os.Chmod(sub, 0o755)
	refuse("w", filepath.Join(sub, "new"))
	m = pressBlob(typeName(pressBlob(m, "w"), kept), "enter", "y")
	if b, _ := os.ReadFile(kept); m.statusKind != stErr || string(b) != "old" {
		t.Errorf("folder without write access: %s", m.status)
	}
	noTempFiles(t, dir)
}

// While a command runs, no key may change what it relates to.
func TestBlobKeysWhileBusy(t *testing.T) {
	path, dir := blobFile(t), t.TempDir()
	m, _ := openBlobModel(t, path, "b", false)
	out := filepath.Join(dir, "out")
	m = typeName(pressBlob(at(m, 0, 2), "enter", "w"), out)
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(model)
	for _, k := range []tea.KeyMsg{{Type: tea.KeyEsc}, {Type: tea.KeyEnter}, {Type: tea.KeyRunes, Runes: []rune("y")}} {
		n, c := m.Update(k)
		if m = n.(model); c != nil || m.dialog != dlgBlob || m.blobDlg.step != blobSaveName || !m.loading {
			t.Errorf("%s changed the state", k)
		}
	}
	m = settle(m, cmd)
	if m.loading || m.statusKind != stOk || !fileExists(out) {
		t.Errorf("not saved: %s", m.status)
	}
}

func TestBlobDefaultPath(t *testing.T) {
	p := defaultBlobPath("a b.db", tableRef{Name: `x/..\y:` + strings.Repeat("ü", 300)}, "c\x1b\u009b?"+strings.Repeat("z", 300))
	name := filepath.Base(p)
	if filepath.Dir(p) != filepath.Clean(os.TempDir()) || len(name) > 255 || !strings.HasSuffix(name, ".bin") ||
		strings.ContainsAny(name, "<>:\"/\\|?* \x1b\u009b") {
		t.Errorf("unsafe name %q", p)
	}
}

func TestBlobDialogFits(t *testing.T) {
	path := blobFile(t)
	m, _ := openBlobModel(t, path, "b", false)
	long := filepath.Join(t.TempDir(), strings.Repeat("long name ", 40))
	for _, keys := range [][]string{{}, {"w"}, {"o"}, {"ctrl+n"}} {
		n := pressBlob(pressBlob(at(m, 0, 2), "enter"), keys...)
		n.blobDlg.path = long
		n.setStatus(stErr, strings.Repeat("a long message ", 60))
		for step := blobInfo; step <= blobSetNull; step++ {
			n.blobDlg.step = step
			lines := strings.Split(n.viewBlob(), "\n")
			for _, l := range lines {
				if width(l) != width(lines[0]) || width(l) > 80 {
					t.Fatalf("step %d: line of %d cells", step, width(l))
				}
			}
			if len(lines) > 20 {
				t.Errorf("step %d: %d lines", step, len(lines))
			}
		}
	}
}
