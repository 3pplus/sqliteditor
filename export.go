package main

// CSV export of the open table: all rows that match the search, in the order
// on screen, with all columns. SQLite has no CSV output of its own, so the
// file is written here, in the format of pgeditor. See DESIGN.md.

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

type exportState struct {
	input   textinput.Model
	confirm bool // the file exists: waiting for y/n
}

type exportMsg struct {
	Path string
	Rows int64
	Err  error
}

func (m model) openExport() (tea.Model, tea.Cmd) {
	if len(m.cols) == 0 {
		m.setStatus(stErr, "There is nothing to export.")
		return m, nil
	}
	m.export = exportState{input: newInput(0, "")}
	m.export.input.SetValue(filePath(m.dbName, m.cur, "csv"))
	m.export.input.CursorEnd()
	m.setStatus(stInfo, "")
	m.dialog = dlgExport
	return m, m.export.input.Focus()
}

func (m model) updateExport(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := &m.export
	if m.loading {
		if k.String() == "esc" {
			m.stopChange()
		}
		return m, nil
	}
	path := expandPath(s.input.Value())
	if s.confirm {
		switch k.String() {
		case "y", "Y":
			s.confirm = false
			return m.startExport(path, true)
		case "n", "N", "esc":
			s.confirm = false
			return m, s.input.Focus()
		}
		return m, nil
	}
	m.setStatus(stInfo, "")
	switch k.String() {
	case "esc":
		m.closeDialog()
		return m, nil
	case "enter":
		if path == "" {
			m.setStatus(stErr, "Please enter a file name.")
			return m, nil
		}
		_, old, err := checkTarget(path, m.path)
		if err != nil {
			m.setStatus(stErr, "Not exported: "+err.Error())
			return m, nil
		}
		if old != nil {
			s.confirm = true
			s.input.Blur()
			return m, nil
		}
		return m.startExport(path, false)
	}
	var cmd tea.Cmd
	s.input, cmd = s.input.Update(k)
	return m, cmd
}

func (m model) startExport(path string, overwrite bool) (tea.Model, tea.Cmd) {
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	query, args := exportQuery(m.cur, m.cols, m.pk, m.search, m.sort)
	return m.startLoad(exportCSV(ctx, m.db, m.path, m.cols, query, args, path, overwrite))
}

// exportQuery uses the same conditions and order as the pages. Text and
// numbers come as they are, BLOBs as hexadecimal text. The CASE also removes
// the declared type, see readPage.
func exportQuery(ref tableRef, cols []colInfo, pk []string, search string, sort sortOrder) (string, []any) {
	sel := make([]string, len(cols))
	for i, c := range cols {
		q := "t." + quote(c.Name)
		sel[i] = fmt.Sprintf(`CASE typeof(%s) WHEN 'blob' THEN '\x' || lower(hex(%s)) ELSE %s END`, q, q, q)
	}
	where, args := searchClause(cols, search)
	return "SELECT " + strings.Join(sel, ", ") + " FROM " + qualified(ref) + " AS t" + where + orderClause(ref, cols, pk, sort), args
}

func exportCSV(ctx context.Context, db *sql.DB, dbPath string, cols []colInfo, query string, args []any, path string, overwrite bool) tea.Cmd {
	return func() tea.Msg {
		target, old, err := checkTarget(path, dbPath)
		if err == nil && old != nil && !overwrite {
			err = errors.New("the file exists now")
		}
		if err != nil {
			return exportMsg{Path: path, Err: err}
		}
		var rows int64
		// The data can be confidential: a new file is only for its owner.
		err = writeFileWith(target, old, 0o600, func(w io.Writer) error {
			rows, err = writeCSV(ctx, w, db, cols, query, args)
			return err
		})
		switch {
		case err != nil && ctx.Err() != nil:
			return exportMsg{Path: path, Err: errors.New("stopped")}
		case err != nil:
			var pe *fs.PathError
			var le *os.LinkError
			if errors.As(err, &pe) || errors.As(err, &le) { // otherwise an error of the database
				err = fileError(target, err)
			}
			return exportMsg{Path: path, Err: err}
		}
		if abs, err := filepath.Abs(path); err == nil {
			path = abs
		}
		return exportMsg{Path: path, Rows: rows}
	}
}

func writeCSV(ctx context.Context, out io.Writer, db *sql.DB, cols []colInfo, query string, args []any) (int64, error) {
	w := bufio.NewWriterSize(out, 1<<16) // keeps the first error until Flush
	for i, c := range cols {
		if i > 0 {
			w.WriteByte(',')
		}
		w.WriteString(csvField(c.Name, len(cols) == 1))
	}
	w.WriteByte('\n')

	rs, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	defer rs.Close()
	values, ptrs := make([]any, len(cols)), make([]any, len(cols))
	for i := range values {
		ptrs[i] = &values[i]
	}
	var n int64
	for rs.Next() {
		if err := rs.Scan(ptrs...); err != nil {
			return n, err
		}
		for i, v := range values {
			if i > 0 {
				w.WriteByte(',')
			}
			if v != nil { // NULL is an empty field without quotes
				w.WriteString(csvField(plainText(v), len(cols) == 1))
			}
		}
		if err := w.WriteByte('\n'); err != nil {
			return n, err // for example a full disk: do not read on
		}
		n++
	}
	if err := rs.Err(); err != nil {
		return n, err
	}
	return n, w.Flush()
}

// csvField quotes like PostgreSQL's COPY: only where needed, and an empty
// text, which would otherwise be read as NULL. encoding/csv cannot do that.
// A line with nothing but \. would end the data in older PostgreSQL versions.
func csvField(s string, only bool) string {
	if s == "" || only && s == `\.` || strings.ContainsAny(s, ",\"\r\n") {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

func (m model) handleExport(msg exportMsg) (tea.Model, tea.Cmd) {
	m.loading = false
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	if m.quitting {
		return m, tea.Quit
	}
	if msg.Err != nil {
		m.setStatus(stErr, "Not exported: "+msg.Err.Error())
		return m, m.export.input.Focus()
	}
	m.closeDialog()
	unit := " rows"
	if msg.Rows == 1 {
		unit = " row"
	}
	m.setStatus(stOk, "Exported "+groupInt(msg.Rows)+unit+" to "+msg.Path)
	return m, nil
}

func (m model) viewExport() string {
	s := m.export
	w := m.dialogWidth(maxInt(72, minInt(m.width-4, width(s.input.Value())+8)))
	iw := w - 4
	ti := s.input
	sizeInput(&ti, iw-3)
	what := "All rows"
	if m.search != "" {
		what = "All rows that match the search"
	}
	body := []string{
		st.muted.Render(fit(what+", all columns; comma-separated, UTF-8.", iw)),
		"",
		inputLine(ti.View(), iw),
	}
	hints := keyHints("enter", "export", "esc", "cancel")
	switch {
	case m.loading:
		text := "Exporting" + gl.Ellipsis + " esc stops"
		if m.status != "" {
			text = m.status
		}
		body = append(body, "", st.warn.Render(fit(text, iw)))
		hints = keyHints("esc", "stop")
	case s.confirm:
		body = append(body, "", st.warn.Render("The file exists. Overwrite it? (y/n)"))
		hints = keyHints("y", "overwrite", "n/esc", "change name")
	case m.statusKind == stErr && m.status != "":
		body = append(append(body, ""), m.dialogError(iw)...)
	}
	return dialogBox("Export "+m.cur.Display()+" to CSV", hints, body, w, st.dialogB)
}
