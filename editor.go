package main

// The multi-line text editor, shared by the cell editor (multiline.go) and
// the SQL review of a new table (newtable.go).

import (
	"strings"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
)

// areaMaxLines is the fixed limit inside bubbles' textarea. Beyond it, SetValue
// and pasting cut the text silently and typed characters are dropped.
const areaMaxLines = 10000

func newArea() textarea.Model {
	ta := textarea.New()
	ta.Prompt = ""
	ta.ShowLineNumbers = false
	// 0 = no limits: a limit would silently cut long values.
	ta.CharLimit, ta.MaxHeight, ta.MaxWidth = 0, 0, 0
	// Some terminals send a line feed for a pasted line break; the textarea
	// would drop it.
	ta.KeyMap.InsertNewline.SetKeys("enter", "ctrl+m", "ctrl+j")
	restyleArea(&ta)
	return ta
}

func restyleArea(ta *textarea.Model) {
	for _, s := range []*textarea.Style{&ta.FocusedStyle, &ta.BlurredStyle} {
		s.Base, s.Prompt = st.text, st.text
		s.Text, s.CursorLine = st.inputText, st.inputText
		s.EndOfBuffer, s.Placeholder = st.faint, st.faint
	}
	ta.Cursor.Style = st.accent
}

// updateArea passes a key to the textarea and works around two errors in
// bubbles 1.0.0. Use it instead of ta.Update for keys.
func updateArea(ta textarea.Model, k tea.KeyMsg) (textarea.Model, tea.Cmd) {
	pos := func() (row, col int) {
		li := ta.LineInfo()
		return ta.Line(), li.StartColumn + li.ColumnOffset
	}
	switch {
	case key.Matches(k, ta.KeyMap.DeleteCharacterForward):
		// Deleting the last character of a line would also delete the line
		// break after it. One step right and backspace is the same without
		// that error.
		row, col := pos()
		ta, _ = ta.Update(tea.KeyMsg{Type: tea.KeyRight})
		if r, c := pos(); r == row && c == col {
			return ta, nil // end of the text
		}
		k = tea.KeyMsg{Type: tea.KeyBackspace}
	case key.Matches(k, ta.KeyMap.WordBackward):
		// Without a word before the cursor this would loop forever.
		row, col := pos()
		lines := strings.SplitN(ta.Value(), "\n", row+2)
		before := strings.Join(lines[:row], "") + string([]rune(lines[row])[:col])
		if strings.TrimSpace(before) == "" {
			k = tea.KeyMsg{Type: tea.KeyCtrlHome}
		}
	}
	return ta.Update(k)
}
