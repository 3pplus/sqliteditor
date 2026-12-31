package main

// BLOBs to and from files.
//
// The grid only holds the length and the first bytes of a BLOB. The full
// value is read for one save and dropped again. File and database access
// happens in commands, never in Update.

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// blobFileLimit is the largest file that can be stored. The file is held in
// memory until the change is confirmed. A variable for the tests.
var blobFileLimit int64 = 100 << 20

type blobStep int

const (
	blobInfo      blobStep = iota
	blobSaveName           // asks for the file to write
	blobOverwrite          // that file exists: waiting for y/n
	blobOpenName           // asks for the file to read
	blobReplace            // that file was read: waiting for y/n
	blobSetNull            // waiting for y/n
)

type blobState struct {
	step  blobStep
	input textinput.Model
	path  string // the file that is being confirmed, whatever the input says now
	data  []byte // content of path, waiting for confirmation
}

func (s *blobState) restyle() { restyleInput(&s.input) }

// blur also drops the file content, which can be large.
func (s *blobState) blur() {
	s.input.Blur()
	s.data = nil
}

// ask shows one of the two file name prompts.
func (s *blobState) ask(step blobStep, value string) tea.Cmd {
	s.step = step
	s.input = newInput(0, "file name")
	s.input.SetValue(value)
	s.input.CursorEnd()
	return s.input.Focus()
}

// blobMsg reports that a BLOB was saved to a file, that the file exists and
// needs a confirmation, or that a file was read for storing.
type blobMsg struct {
	Path   string
	Size   int64
	Exists bool
	Read   bool
	Data   []byte
	Err    error
}

// onBlob reports whether the cell cursor is on a BLOB, or on a NULL in a
// column declared as BLOB.
func (m model) onBlob() bool {
	if len(m.rows) == 0 || len(m.cols) == 0 {
		return false
	}
	c := m.rows[m.rowCur].Cells[m.colCur]
	return c.blob() || c.null() && m.cols[m.colCur].blob()
}

// blobLocked says why the cell cannot be changed, or returns "".
func (m model) blobLocked() string {
	if r := m.readOnlyReason(); r != "" {
		return "Not possible: " + r + "."
	}
	if m.cols[m.colCur].ReadOnly {
		return "Generated column: it cannot be edited."
	}
	return ""
}

func (m model) openBlob() (tea.Model, tea.Cmd) {
	if r := m.blobLocked(); r != "" && m.rows[m.rowCur].Cells[m.colCur].null() {
		m.setStatus(stErr, r) // neither saving nor changing is possible
		return m, nil
	}
	m.blobDlg = blobState{}
	m.setStatus(stInfo, "")
	m.dialog = dlgBlob
	return m, nil
}

func (m model) updateBlob(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	// The running command belongs to this dialog and its row.
	if m.loading {
		m.setStatus(stInfo, "Busy, please wait...")
		return m, nil
	}
	s := &m.blobDlg
	r := m.rows[m.rowCur]
	old := r.Cells[m.colCur]
	key := k.String()

	switch s.step {
	case blobInfo:
		switch key {
		case "esc":
			m.closeDialog()
			m.setStatus(stInfo, "")
		case "w":
			if old.null() {
				m.setStatus(stErr, "The value is NULL; there is nothing to save.")
				return m, nil
			}
			m.setStatus(stInfo, "")
			return m, s.ask(blobSaveName, defaultBlobPath(m.dbName, m.cur, m.cols[m.colCur].Name))
		case "o", "ctrl+n":
			if reason := m.blobLocked(); reason != "" {
				m.setStatus(stErr, reason)
				return m, nil
			}
			m.setStatus(stInfo, "")
			if key == "o" {
				return m, s.ask(blobOpenName, "")
			}
			if old.null() {
				m.setStatus(stInfo, "The value is NULL already.")
				return m, nil
			}
			s.step = blobSetNull
		}
		return m, nil

	case blobSaveName, blobOpenName:
		switch key {
		case "esc":
			s.blur()
			s.step = blobInfo
			m.setStatus(stInfo, "")
			return m, nil
		case "enter":
			path := expandPath(s.input.Value())
			if path == "" {
				m.setStatus(stErr, "Please enter a file name.")
				return m, nil
			}
			s.path = path
			m.setStatus(stInfo, "")
			if s.step == blobOpenName {
				return m.startLoad(readBlobFile(m.path, path))
			}
			return m.startLoad(saveBlob(m.db, m.path, m.cur, m.cols, m.pk, r, m.colCur, path, false))
		}
		var cmd tea.Cmd
		s.input, cmd = s.input.Update(k)
		return m, cmd
	}

	// The remaining steps wait for y/n.
	switch key {
	case "y", "Y":
		m.setStatus(stInfo, "")
		switch s.step {
		case blobOverwrite:
			s.step = blobSaveName
			return m.startLoad(saveBlob(m.db, m.path, m.cur, m.cols, m.pk, r, m.colCur, s.path, true))
		case blobReplace:
			// If this fails, the file name is still there to try again.
			data := s.data
			s.step, s.data = blobOpenName, nil
			return m.startLoad(updateCell(m.db, m.cur, m.cols, m.pk, r, m.colCur, data))
		case blobSetNull:
			s.step = blobInfo
			return m.startLoad(updateCell(m.db, m.cur, m.cols, m.pk, r, m.colCur, nil))
		}
	case "n", "N", "esc":
		m.setStatus(stInfo, "")
		s.data = nil
		switch s.step {
		case blobOverwrite:
			s.step = blobSaveName
		case blobReplace:
			s.step = blobOpenName
		default:
			s.step = blobInfo
		}
	}
	return m, nil
}

func (m model) forwardBlob(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	m.blobDlg.input, cmd = m.blobDlg.input.Update(msg)
	return m, cmd
}

func (m model) handleBlobMsg(msg blobMsg) (tea.Model, tea.Cmd) {
	m.loading = false
	s := &m.blobDlg
	switch {
	case msg.Err != nil && msg.Read:
		m.setStatus(stErr, "Cannot use this file: "+msg.Err.Error())
	case msg.Err != nil:
		m.setStatus(stErr, "Save failed: "+msg.Err.Error())
	case msg.Read:
		s.data = msg.Data
		s.step = blobReplace
		m.setStatus(stInfo, "")
	case msg.Exists:
		s.step = blobOverwrite
		m.setStatus(stInfo, "")
	default:
		s.blur()
		s.step = blobInfo
		m.setStatus(stOk, fmt.Sprintf("Saved %s to %s", blobSize(msg.Size), msg.Path))
	}
	return m, nil
}

// ---------- drawing ----------

// blobSize shows the exact size, and a rounded one for large values.
func blobSize(n int64) string {
	s := groupInt(n) + " B"
	if n >= 10*1024 {
		s += " (" + formatSize(n) + ")"
	}
	return s
}

func (m model) viewBlob() string {
	s := m.blobDlg
	w := 72
	if s.step != blobInfo && s.step != blobSetNull {
		w = maxInt(w, minInt(m.width-4, maxInt(width(s.input.Value()), width(clean(s.path)))+8))
	}
	w = m.dialogWidth(w)
	iw := w - 4
	c, v := m.cols[m.colCur], m.rows[m.rowCur].Cells[m.colCur]

	field := func(name, value string) string {
		return st.muted.Render(fit(name, 13)) + st.text.Render(fit(value, iw-13))
	}
	size := "NULL"
	if v.blob() {
		size = blobSize(v.BlobLen)
	}
	where := m.rowDescription()
	if where == "" { // a view, or a table whose rowid is hidden
		where = "no. " + groupInt(int64(m.page*pageSize+m.rowCur+1)) + " in the grid"
	}
	// On a low screen the question matters more than the context.
	low := m.height < 16 && s.step != blobInfo
	var body, blank []string
	if !low {
		blank = []string{""}
		body = []string{
			field("Column", clean(c.Name)+" ("+c.typeDisplay()+")"),
			field("Row", where),
			"",
		}
	}
	path := func() []string {
		p := clean(s.path)
		if low && width(p) > iw { // the end tells more than the start
			return []string{st.text.Render(ansi.TruncateLeft(p, width(p)-iw+1, gl.Ellipsis))}
		}
		return wrapLines(p, iw, st.text)
	}
	ti := s.input
	sizeInput(&ti, iw-3)
	bs, hints := st.dialogB, ""

	switch s.step {
	case blobInfo:
		body[2] = field("Size", size)
		if v.blob() {
			var hex []string
			for i := 0; i+1 < len(v.BlobHead); i += 2 {
				hex = append(hex, v.BlobHead[i:i+2])
			}
			head := strings.Join(hex, " ")
			switch {
			case head == "":
				head = "none (empty BLOB)"
			case v.BlobLen > blobHeadBytes:
				head += " " + gl.Ellipsis
			}
			body = append(body, field("First bytes", head))
		}
		var keys []string
		if !v.null() {
			keys = append(keys, "w", "save to file")
		}
		if m.blobLocked() == "" {
			keys = append(keys, "o", "replace from file")
			if !v.null() {
				keys = append(keys, "ctrl+n", "NULL")
			}
		}
		hints = keyHints(append(keys, "esc", "close")...)
	case blobSaveName:
		body = append(body, st.muted.Render("Save the BLOB to:"), inputLine(ti.View(), iw))
		hints = keyHints("enter", "save", "esc", "back")
	case blobOpenName:
		body = append(body, st.muted.Render("Replace the value with the content of (at most "+formatSize(blobFileLimit)+"):"), inputLine(ti.View(), iw))
		hints = keyHints("enter", "read", "esc", "back")
	case blobOverwrite:
		body = append(append(body, path()...), blank...)
		body = append(body, wrapLines("The file exists. Overwrite it? (y/n)", iw, st.warn)...)
		hints = keyHints("y", "overwrite", "n/esc", "change name")
	case blobReplace:
		size2 := blobSize(int64(len(s.data)))
		if len(s.data) == 0 {
			size2 += ", an empty BLOB"
		}
		if !low {
			body = body[:2]
		}
		body = append(body, field("Old size", size), field("New size", size2))
		body = append(append(append(body, blank...), path()...), blank...)
		body = append(body, wrapLines("Replace the value with this file? (y/n)", iw, st.warn)...)
		hints = keyHints("y", "replace", "n/esc", "change name")
	case blobSetNull:
		if !low {
			body = body[:2]
		}
		body = append(append(body, field("Size", size)), blank...)
		body = append(body, wrapLines("Set to NULL? The BLOB is lost for good. (y/n)", iw, st.err)...)
		hints = keyHints("y", "set NULL", "n/esc", "back")
		bs = st.err
	}
	asking := s.step == blobOverwrite || s.step == blobReplace || s.step == blobSetNull
	if m.status != "" && m.statusKind != stInfo && !asking {
		style := st.err
		if m.statusKind == stOk {
			style = st.ok
		}
		body = append(body, "")
		body = append(body, wrapLines(m.status, iw, style)...)
	}
	return dialogBox("BLOB in "+m.cur.Display(), hints, body, w, bs)
}

// wrapLines is dialogError for any text and style: at most four lines.
func wrapLines(s string, w int, style lipgloss.Style) []string {
	lines := strings.Split(ansi.Wrap(clean(s), w, ""), "\n")
	if len(lines) > 4 {
		lines = lines[:4]
		lines[3] = fit(lines[3], w-1) + gl.Ellipsis
	}
	for i := range lines {
		lines[i] = style.Render(lines[i])
	}
	return lines
}

// ---------- reading the BLOB ----------

var errBlobStale = errors.New("the row no longer has the values shown here; nothing was written. Close this dialog and press r to reload")

// readBlob returns the full BLOB of the row on screen. Without a rowid or a
// key several rows can match; that is harmless only if their BLOBs are equal.
func readBlob(db *sql.DB, ref tableRef, cols []colInfo, pk []string, r row, col int) ([]byte, error) {
	where, args := matchRow(ref, cols, pk, r)
	rs, err := db.Query(fmt.Sprintf("SELECT %s FROM %s WHERE %s", quote(cols[col].Name), qualified(ref), where), args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var data []byte
	for n := 0; rs.Next(); n++ {
		var b []byte
		if err := rs.Scan(&b); err != nil {
			return nil, err
		}
		if n > 0 && !bytes.Equal(b, data) {
			return nil, errors.New("several rows have the values shown here but different BLOBs, and nothing tells them apart; nothing was written")
		}
		if b == nil {
			b = []byte{}
		}
		data = b
	}
	if err := rs.Err(); err != nil {
		return nil, err
	}
	if data == nil || int64(len(data)) != r.Cells[col].BlobLen {
		return nil, errBlobStale
	}
	return data, nil
}

// ---------- files ----------

// defaultBlobPath is defaultDDLPath with the column name and ".bin". Long
// names are cut, because file systems allow about 255 bytes.
func defaultBlobPath(dbName string, ref tableRef, col string) string {
	short := func(s string) string {
		s = strings.Map(func(r rune) rune {
			if r == utf8.RuneError || r >= 0x7f && r < 0xa0 {
				return '_'
			}
			return r
		}, s)
		for len(s) > 60 {
			_, n := utf8.DecodeLastRuneInString(s)
			s = s[:len(s)-n]
		}
		return s
	}
	p := defaultDDLPath(short(dbName), tableRef{Name: short(ref.Name) + "-" + short(col)})
	return strings.TrimSuffix(p, ".sql") + ".bin"
}

// fileError names the file the user gave instead of the temporary one.
func fileError(path string, err error) error {
	var pe *fs.PathError
	var le *os.LinkError
	switch {
	case errors.As(err, &pe):
		err = pe.Err
	case errors.As(err, &le):
		err = le.Err
	}
	return fmt.Errorf("%s: %w", path, err)
}

// isDatabaseFile reports whether path is the open database or one of the
// files SQLite keeps next to it. They count even if they do not exist now:
// SQLite would take a new file with the name of its journal for a journal.
func isDatabaseFile(path, dbPath string) bool {
	names := []string{dbPath}
	if real, err := filepath.EvalSymlinks(dbPath); err == nil {
		names = append(names, real) // SQLite puts its files next to the real one
	}
	fi, err := os.Stat(path)
	dir, dirErr := os.Stat(filepath.Dir(path))
	for _, name := range names {
		dbDir, dbDirErr := os.Stat(filepath.Dir(name))
		sameDir := dirErr == nil && dbDirErr == nil && os.SameFile(dir, dbDir)
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			if sameDir && strings.EqualFold(filepath.Base(path), filepath.Base(name)+suffix) {
				return true
			}
			if err != nil {
				continue
			}
			if other, err := os.Stat(name + suffix); err == nil && os.SameFile(fi, other) {
				return true
			}
		}
	}
	return false
}

// checkTarget looks at the file to be written. It returns the path behind a
// symbolic link, so that the link is kept, and the existing file or nil.
func checkTarget(path, dbPath string) (string, os.FileInfo, error) {
	if os.IsPathSeparator(path[len(path)-1]) {
		return "", nil, errors.New("that is a directory; please add a file name")
	}
	if li, err := os.Lstat(path); err == nil && li.Mode()&os.ModeSymlink != 0 {
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", nil, fmt.Errorf("%s is a symbolic link that leads nowhere", path)
		}
		path = real
	}
	if isDatabaseFile(path, dbPath) {
		return "", nil, errors.New("this file belongs to the open database")
	}
	fi, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		dir := filepath.Dir(path)
		if _, err := os.Stat(dir); err != nil {
			return "", nil, fileError(dir, err)
		}
		return path, nil, nil
	case err != nil:
		return "", nil, fileError(path, err)
	case fi.IsDir():
		return "", nil, errors.New("that is a directory; please add a file name")
	case !fi.Mode().IsRegular():
		return "", nil, fmt.Errorf("%s is not a regular file", path)
	}
	// Renaming could replace a write-protected file, so ask the system.
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return "", nil, fileError(path, err)
	}
	f.Close()
	return path, fi, nil
}

// saveBlob writes the BLOB of one row to a file. Without overwrite it only
// reports an existing file.
func saveBlob(db *sql.DB, dbPath string, ref tableRef, cols []colInfo, pk []string, r row, col int, path string, overwrite bool) tea.Cmd {
	return func() tea.Msg {
		fail := func(err error) tea.Msg { return blobMsg{Path: path, Err: err} }
		_, fi, err := checkTarget(path, dbPath)
		if err != nil {
			return fail(err)
		}
		if fi != nil && !overwrite {
			return blobMsg{Path: path, Exists: true}
		}
		data, err := readBlob(db, ref, cols, pk, r, col)
		if err != nil {
			return fail(err)
		}
		// Reading can take a while: look at the file again.
		target, fi, err := checkTarget(path, dbPath)
		if err != nil {
			return fail(err)
		}
		if fi != nil && !overwrite {
			return blobMsg{Path: path, Exists: true}
		}
		if err := writeFile(target, data, fi); err != nil {
			return fail(fileError(target, err))
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			abs = path
		}
		return blobMsg{Path: abs, Size: int64(len(data))}
	}
}

func writeFile(path string, data []byte, old os.FileInfo) error {
	return writeFileWith(path, old, 0o644, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

// writeFileWith writes to a temporary file in the same folder and renames it,
// so that a full disk, an error or Esc leaves an existing file as it was. The
// new file gets the permissions of the old one, or perm.
func writeFileWith(path string, old os.FileInfo, perm os.FileMode, write func(io.Writer) error) (err error) {
	if old != nil {
		perm = 0o600 // until the old permissions are set
	}
	tmp := filepath.Join(filepath.Dir(path), fmt.Sprintf(".sqliteditor-%d-%d.tmp", os.Getpid(), time.Now().UnixNano()))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err = write(f); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if old != nil {
		if err = os.Chmod(tmp, old.Mode().Perm()); err != nil {
			return err
		}
	}
	return os.Rename(tmp, path)
}

// readBlobFile reads a file that is to replace a value.
func readBlobFile(dbPath, path string) tea.Cmd {
	return func() tea.Msg {
		data, err := readRegular(dbPath, path)
		return blobMsg{Path: path, Read: true, Data: data, Err: err}
	}
}

func readRegular(dbPath, path string) ([]byte, error) {
	// Checked before opening: opening a fifo would wait for a writer.
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fileError(path, err)
	}
	if fi.IsDir() {
		return nil, errors.New("that is a directory")
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	// On Unix, closing any handle of a file drops all locks this process
	// has on it, including SQLite's own.
	if isDatabaseFile(path, dbPath) {
		return nil, errors.New("this file belongs to the open database")
	}
	tooLarge := fmt.Errorf("%s is larger than %s", path, formatSize(blobFileLimit))
	if fi.Size() > blobFileLimit {
		return nil, tooLarge
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fileError(path, err)
	}
	defer f.Close()
	// The file can grow, and some systems report 0 for special files.
	data, err := io.ReadAll(io.LimitReader(f, blobFileLimit+1))
	if err != nil {
		return nil, fileError(path, err)
	}
	if int64(len(data)) > blobFileLimit {
		return nil, tooLarge
	}
	if data == nil {
		data = []byte{} // nil would be stored as NULL
	}
	return data, nil
}
