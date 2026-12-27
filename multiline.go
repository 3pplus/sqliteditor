package main

// The multi-line cell editor.
//
// The textarea changes some input silently: it turns tabs into spaces, drops
// control characters and invalid UTF-8, and cuts at areaMaxLines. So a value
// is only edited if the textarea holds it unchanged, and inserted text is
// checked before it gets there.

import (
	"fmt"
	"reflect"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
)

type multilineState struct {
	area    textarea.Model
	orig    string // the text as loaded, with LF line breaks
	eol     string // line break of the stored value
	confirm bool   // Esc with changed text: waiting for y/n
	id      int    // counts opened dialogs, see multiPasteMsg
}

// multiPasteMsg is the result of reading the clipboard. The id keeps a slow
// clipboard from pasting into a dialog that was opened later.
type multiPasteMsg struct {
	id  int
	msg tea.Msg
}

// restyle has nothing to do: the theme cannot be changed while the dialog is
// open, and every dialog starts with a new textarea.
func (s *multilineState) restyle() {}

// blur also frees the text and the textarea's caches.
func (s *multilineState) blur() { *s = multilineState{id: s.id} }

// lineBreak returns the kind of line break used in s ("\n" if there is none),
// or false when s mixes several kinds.
func lineBreak(s string) (string, bool) {
	crlf := strings.Count(s, "\r\n")
	lf := strings.Count(s, "\n") - crlf
	cr := strings.Count(s, "\r") - crlf
	switch {
	case crlf > 0:
		return "\r\n", lf == 0 && cr == 0
	case cr > 0:
		return "\r", lf == 0
	}
	return "\n", true
}

// droppedRune reports characters that the textarea leaves out.
func droppedRune(r rune) bool {
	return r == utf8.RuneError || unicode.IsControl(r) && r != '\n' && r != '\t'
}

// openMultiline edits the current cell, whose text is val.
func (m model) openMultiline(val string) (tea.Model, tea.Cmd) {
	refuse := func(why string) (tea.Model, tea.Cmd) {
		m.setStatus(stErr, "Cannot edit: the value "+why+".")
		return m, nil
	}
	eol, ok := lineBreak(val)
	if !ok {
		return refuse("mixes different line breaks (CRLF, LF, CR)")
	}
	text := strings.ReplaceAll(val, eol, "\n")
	if strings.Count(text, "\n") >= areaMaxLines {
		return refuse("has more than " + groupInt(areaMaxLines) + " lines")
	}
	area := newArea()
	area.KeyMap.Paste.SetEnabled(false) // handled in updateMultiline
	area.SetValue(text)
	if area.Value() != text {
		if strings.ContainsRune(text, utf8.RuneError) {
			return refuse("has invalid UTF-8 or the character U+FFFD")
		}
		return refuse("has tabs or control characters")
	}
	m.multi = multilineState{area: area, orig: text, eol: eol, id: m.multi.id + 1}
	cmd := m.multi.area.Focus()
	m.multi.area, _ = m.multi.area.Update(tea.KeyMsg{Type: tea.KeyCtrlHome})
	m.resizeMultiline()
	m.setStatus(stInfo, "")
	m.dialog = dlgMultiline
	return m, cmd
}

// Dialog geometry: almost full screen. dialogBox adds 5 lines, and the head
// of the dialog has multiHead lines.
const multiHead = 4

func (m *model) resizeMultiline() {
	m.multi.area.SetWidth(maxInt(10, m.ddlDialogWidth()-4))
	m.multi.area.SetHeight(maxInt(1, m.height-4-5-multiHead))
	m.showCursor()
}

// showCursor scrolls to the cursor. The textarea scrolls within the lines of
// its last View, which are out of date after a resize or a large insertion.
func (m *model) showCursor() {
	m.multi.area.View()
	m.multi.area, _ = m.multi.area.Update(nil)
}

func (m model) updateMultiline(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := &m.multi
	if m.loading {
		// Also blocks Esc: the running command may still fail, and then the
		// text must be here.
		m.setStatus(stInfo, "Busy, please wait...")
		return m, nil
	}
	if s.confirm {
		switch k.String() {
		case "y", "Y":
			m.closeDialog()
		case "n", "N", "esc":
			s.confirm = false
		}
		return m, nil
	}
	m.setStatus(stInfo, "")

	// The type is compared, not the name: text that arrives in one piece,
	// such as "esc", has the same name as the key.
	switch k.Type {
	case tea.KeyRunes:
		if !k.Alt {
			m.insertMultiline(string(k.Runes))
			return m, nil
		}
	case tea.KeyEsc:
		if s.area.Value() != s.orig {
			s.confirm = true
			return m, nil
		}
		m.closeDialog()
		return m, nil
	case tea.KeyCtrlS:
		return m.saveMultiline()
	case tea.KeyCtrlN:
		return m.startLoad(updateCell(m.db, m.cur, m.cols, m.pk, m.rows[m.rowCur], m.colCur, nil))
	case tea.KeyCtrlV:
		id := s.id
		return m, func() tea.Msg { return multiPasteMsg{id, textarea.Paste()} }
	case tea.KeyTab:
		m.setStatus(stErr, "Tabs cannot be entered here.")
		return m, nil
	case tea.KeyEnter, tea.KeyCtrlJ:
		if s.area.LineCount() >= areaMaxLines {
			m.setStatus(stErr, "The editor is limited to "+groupInt(areaMaxLines)+" lines.")
			return m, nil
		}
	case tea.KeyPgUp, tea.KeyPgDown:
		for i := 0; i < s.area.Height(); i++ {
			if k.Type == tea.KeyPgUp {
				s.area.CursorUp()
			} else {
				s.area.CursorDown()
			}
		}
		m.showCursor()
		return m, nil
	}
	var cmd tea.Cmd
	s.area, cmd = updateArea(s.area, k)
	return m, cmd
}

func (m model) saveMultiline() (tea.Model, tea.Cmd) {
	v, old := m.multi.area.Value(), m.rows[m.rowCur].Cells[m.colCur]
	if v == m.multi.orig {
		m.closeDialog()
		m.setStatus(stInfo, "No change.")
		return m, nil
	}
	v = strings.ReplaceAll(v, "\n", m.multi.eol)
	nv := typedInput(v, old.Class, m.cols[m.colCur])
	return m.startLoad(updateCell(m.db, m.cur, m.cols, m.pk, m.rows[m.rowCur], m.colCur, nv))
}

// insertMultiline inserts typed or pasted text at the cursor. Text that would
// be cut is refused; other changes made by the textarea are reported.
func (m *model) insertMultiline(text string) {
	// The textarea would make two line breaks of CRLF.
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	area := &m.multi.area
	if area.LineCount()+strings.Count(text, "\n") > areaMaxLines {
		m.setStatus(stErr, "Not pasted: the text would have more than "+groupInt(areaMaxLines)+" lines.")
		return
	}
	switch tab, drop := strings.Contains(text, "\t"), strings.ContainsFunc(text, droppedRune); {
	case tab && drop:
		m.setStatus(stErr, "Pasted with 4 spaces for each tab and without control characters.")
	case tab:
		m.setStatus(stErr, "Pasted with 4 spaces for each tab.")
	case drop:
		m.setStatus(stErr, "Pasted without control characters.")
	}
	area.InsertString(text)
	area.Cursor.Blink = false // visible while typing
	if len(text) > utf8.UTFMax {
		m.showCursor()
	} else {
		*area, _ = area.Update(nil) // scrolls to the cursor
	}
}

func (m model) forwardMultiline(msg tea.Msg) (tea.Model, tea.Cmd) {
	if p, ok := msg.(multiPasteMsg); ok {
		if p.id != m.multi.id || m.multi.confirm {
			return m, nil
		}
		if m.loading {
			m.setStatus(stInfo, "Busy, please wait...")
			return m, nil
		}
		// The textarea does not export its two message types: an error, and
		// a string type.
		if err, ok := p.msg.(error); ok {
			m.setStatus(stErr, "Cannot read the clipboard: "+err.Error())
		} else if v := reflect.ValueOf(p.msg); v.Kind() == reflect.String {
			m.insertMultiline(v.String())
		}
		return m, nil
	}
	var cmd tea.Cmd
	m.multi.area, cmd = m.multi.area.Update(msg)
	return m, cmd
}

func (m model) viewMultiline() string {
	w := m.ddlDialogWidth()
	iw := w - 4
	c := m.cols[m.colCur]
	s := &m.multi

	pos := fmt.Sprintf("line %s of %s", groupInt(int64(s.area.Line()+1)), groupInt(int64(s.area.LineCount())))
	switch s.eol {
	case "\r\n":
		pos += "  " + gl.Dot + "  line breaks are CRLF"
	case "\r":
		pos += "  " + gl.Dot + "  line breaks are CR"
	}
	head := []string{
		st.muted.Render("Column  ") + st.text.Bold(true).Render(clean(c.Name)) + st.muted.Render("  "+c.typeDisplay()+", value is "+m.rows[m.rowCur].Cells[m.colCur].Class),
		st.muted.Render("Row     ") + st.text.Render(fit(m.rowDescription(), iw-8)),
		st.muted.Render(pos),
		"",
	}
	hints := keyHints("enter", "new line", "ctrl+s", "save", "ctrl+n", "NULL", "esc", "cancel")
	switch {
	case m.loading:
		head[2] = st.muted.Render("Saving...")
	case s.confirm:
		head[2] = st.warn.Render("Discard the changes? (y/n)")
		hints = keyHints("y", "discard", "n/esc", "keep editing")
	case m.statusKind == stErr && m.status != "":
		// A long error takes the place of the head, so that the text and
		// the size of the dialog stay as they are.
		e := m.dialogError(iw)
		copy(head[minInt(2, multiHead-len(e)):], e)
	}
	body := append(head, strings.Split(s.area.View(), "\n")...)
	return dialogBox("Edit "+m.cur.Display(), hints, body, w, st.dialogB)
}
