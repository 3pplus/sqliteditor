package main

import (
	"database/sql"
	"errors"
	"math/rand"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// multiModel shows table ml, whose only row has val in column v.
func multiModel(t *testing.T, val any) (model, *sql.DB) {
	t.Helper()
	st = newStyles(darkPalette)
	db := mustOpen(t, testFile(t), false)
	if _, err := db.Exec("CREATE TABLE ml(id INTEGER PRIMARY KEY, v); INSERT INTO ml VALUES (1, ?)", val); err != nil {
		t.Fatal(err)
	}
	m := model{db: db, width: 80, height: 20, focus: focusGrid, input: newInput(0, "")}
	next, _ := m.Update(load(t, db, "ml", ""))
	m = next.(model)
	m.colCur = 1
	return m, db
}

func press(m model, keys ...tea.KeyMsg) (model, tea.Cmd) {
	var cmd tea.Cmd
	for _, k := range keys {
		var next tea.Model
		next, cmd = m.Update(k)
		m = next.(model)
	}
	return m, cmd
}

func typed(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }
func pasted(s string) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s), Paste: true}
}
func special(k tea.KeyType) tea.KeyMsg { return tea.KeyMsg{Type: k} }
func stored(t *testing.T, db *sql.DB) (class, hex string) {
	t.Helper()
	if err := db.QueryRow("SELECT typeof(v), hex(v) FROM ml").Scan(&class, &hex); err != nil {
		t.Fatal(err)
	}
	return
}

func hexOf(t *testing.T, db *sql.DB, s string) (h string) {
	t.Helper()
	if err := db.QueryRow("SELECT hex(?)", s).Scan(&h); err != nil {
		t.Fatal(err)
	}
	return
}

// save presses Ctrl+S and runs the resulting database command.
func save(t *testing.T, m model) model {
	t.Helper()
	m, cmd := press(m, special(tea.KeyCtrlS))
	if !m.loading || cmd == nil {
		t.Fatalf("nothing saved: %q", m.status)
	}
	next, _ := m.Update(cmd())
	return next.(model)
}

func TestMultilineRoundTrip(t *testing.T) {
	big := strings.Repeat("a line of text, 漢字\n", 9999)
	for name, val := range map[string]string{
		"lf": "a\nb", "crlf": "a\r\nb\r\n", "cr": "a\rb\r", "trailing": "a\n", "only breaks": "\n\n\n", "crlf only": "\r\n",
		"spaces": "  a  \n   \n b ", "separators": "a\u2028b\u2029c\u00a0d\u3000e\n", "bom": "\ufeffa\nb\u200b\u202e",
		"wide": "漢字かな\n👨‍👩‍👧 ❤️ e\u0301\n", "single": "one line", "empty": "", "10,000 lines": big,
		"long": strings.Repeat("0123456789", 50000) + "\n",
	} {
		m, db := multiModel(t, val)
		before := hexOf(t, db, val)
		open := typed("E")
		if strings.ContainsAny(val, "\r\n") {
			open = special(tea.KeyEnter)
		}
		m, _ = press(m, open)
		if m.dialog != dlgMultiline {
			t.Errorf("%s: not opened: %s", name, m.status)
			continue
		}
		same, _ := press(m, special(tea.KeyCtrlS))
		if same.dialog != dlgNone || same.loading || same.status != "No change." {
			t.Errorf("%s: unchanged text: %q", name, same.status)
		}
		// Insert X in front, then remove it again in a second edit.
		m, _ = multiModelReopen(t, db)
		m, _ = press(m, typed("X"))
		m = save(t, m)
		if m.statusKind != stOk {
			t.Fatalf("%s: %s", name, m.status)
		}
		if _, h := stored(t, db); h != "58"+before {
			t.Errorf("%s: damaged after insert", name)
		}
		m, _ = multiModelReopen(t, db)
		m, _ = press(m, special(tea.KeyDelete))
		m = save(t, m)
		if class, h := stored(t, db); h != before || class != "text" {
			t.Errorf("%s: not the original after two edits (%s)", name, class)
		}
	}
}

// multiModelReopen loads ml again and opens the editor.
func multiModelReopen(t *testing.T, db *sql.DB) (model, tea.Cmd) {
	t.Helper()
	m := model{db: db, width: 80, height: 20, focus: focusGrid, input: newInput(0, "")}
	next, _ := m.Update(load(t, db, "ml", ""))
	m = next.(model)
	m.colCur = 1
	return press(m, typed("E"))
}

func TestMultilineNewBreaksKeepStyle(t *testing.T) {
	m, db := multiModel(t, "a\r\nb")
	m, _ = press(m, special(tea.KeyEnter), typed("x"), special(tea.KeyEnter), special(tea.KeyCtrlJ), pasted("p\r\nq\rr\ns"))
	save(t, m)
	if _, h := stored(t, db); h != hexOf(t, db, "x\r\n\r\np\r\nq\r\nr\r\nsa\r\nb") {
		t.Errorf("stored %s", h)
	}
}

func TestMultilineRefused(t *testing.T) {
	for val, want := range map[string]string{
		"a\r\nb\nc": "mixes", "a\rb\nc": "mixes", "a\n\rb": "mixes", "a\r\r\nb": "mixes",
		"a\tb": "tabs or control", "a\n\x1b[31m": "tabs or control", "a\x00b": "tabs or control", "a\u0085b": "tabs or control",
		"a\n\xff": "UTF-8", "a\ufffdb": "UTF-8",
		strings.Repeat("\n", 10000): "10,000 lines",
	} {
		m, _ := multiModel(t, val)
		m, _ = press(m, typed("E"))
		if m.dialog != dlgNone || m.statusKind != stErr || !strings.Contains(m.status, want) {
			t.Errorf("%.20q: dialog %d, %q", val, m.dialog, m.status)
		}
		if w := width(m.status); w > 72 {
			t.Errorf("%q does not fit the status bar", m.status)
		}
	}
}

func TestMultilineTypesAndNull(t *testing.T) {
	m, db := multiModel(t, nil)
	m, _ = press(m, typed("E"))
	if m.multi.area.Value() != "" {
		t.Error("NULL is not empty")
	}
	m, _ = press(m, special(tea.KeyCtrlS))
	if class, _ := stored(t, db); class != "null" || m.status != "No change." {
		t.Errorf("NULL became %s", class)
	}
	m, _ = press(m, typed("E"), typed("12"))
	save(t, m)
	if class, _ := stored(t, db); class != "integer" {
		t.Errorf("12 stored as %s", class)
	}
	m, _ = multiModelReopen(t, db)
	m, _ = press(m, special(tea.KeyEnter))
	m = save(t, m)
	if !strings.Contains(m.status, "from integer to text") {
		t.Errorf("type change: %q", m.status)
	}
	m, _ = multiModelReopen(t, db)
	m, cmd := press(m, special(tea.KeyCtrlN))
	m.Update(cmd())
	if class, _ := stored(t, db); class != "null" {
		t.Errorf("Ctrl+N stored %s", class)
	}
}

func TestMultilineCancel(t *testing.T) {
	m, _ := multiModel(t, "a\nb")
	open, _ := press(m, special(tea.KeyEnter))
	if c, _ := press(open, special(tea.KeyEsc)); c.dialog != dlgNone {
		t.Error("Esc without changes asks")
	}
	// Bubble Tea may deliver fast typing in one piece.
	m, _ = press(open, typed("esc"), typed("up"))
	if got := m.multi.area.Value(); got != "escupa\nb" {
		t.Errorf("typed key names: %q", got)
	}
	m, _ = press(m, special(tea.KeyEsc))
	if !m.multi.confirm || !strings.Contains(m.View(), "Discard the changes?") {
		t.Fatal("not asked")
	}
	ignored, _ := press(m, typed("x"), pasted("y"), special(tea.KeyCtrlS))
	if !ignored.multi.confirm || ignored.loading {
		t.Error("a key other than y/n was accepted")
	}
	n, _ := press(m, typed("n"))
	if n.dialog != dlgMultiline || n.multi.confirm || n.multi.area.Value() != "escupa\nb" {
		t.Error("n lost the text")
	}
	if y, _ := press(m, typed("y")); y.dialog != dlgNone {
		t.Error("y did not close")
	}
}

func TestMultilineWhileSaving(t *testing.T) {
	m, db := multiModel(t, "a\nb")
	m, _ = press(m, special(tea.KeyEnter), typed("X"))
	m, cmd := press(m, special(tea.KeyCtrlS))
	busy, _ := press(m, typed("Y"), special(tea.KeyEnter), special(tea.KeyBackspace), special(tea.KeyEsc), special(tea.KeyCtrlN), special(tea.KeyCtrlS))
	next, _ := busy.Update(multiPasteMsg{busy.multi.id, errors.New("x")})
	busy = next.(model)
	if busy.dialog != dlgMultiline || busy.multi.area.Value() != "Xa\nb" || busy.multi.confirm {
		t.Error("state changed while saving")
	}
	// Another program changes the row first: the text must stay.
	if _, err := db.Exec("UPDATE ml SET v = 'other'"); err != nil {
		t.Fatal(err)
	}
	next, _ = busy.Update(cmd())
	m = next.(model)
	if m.dialog != dlgMultiline || m.statusKind != stErr || m.multi.area.Value() != "Xa\nb" {
		t.Errorf("after a failed save: %d %q", m.dialog, m.status)
	}
	checkFrame(t, m)
	if m, _ = press(m, typed("Z")); m.multi.area.Value() != "XZa\nb" {
		t.Errorf("cannot continue: %q", m.multi.area.Value())
	}
}

func TestMultilineLineLimit(t *testing.T) {
	m, _ := multiModel(t, strings.Repeat("\n", 9998))
	m, _ = press(m, special(tea.KeyEnter))
	before := m.multi.area.Value()
	over, _ := press(m, pasted("a\nb\nc"))
	if over.multi.area.Value() != before || over.statusKind != stErr {
		t.Error("too large paste was not refused as a whole")
	}
	m, _ = press(m, pasted("a\nb"))
	if m.multi.area.LineCount() != 10000 || m.status != "" {
		t.Errorf("%d lines, %q", m.multi.area.LineCount(), m.status)
	}
	m, _ = press(m, special(tea.KeyEnter), special(tea.KeyCtrlJ), typed("c"))
	if m.multi.area.LineCount() != 10000 || !strings.HasPrefix(m.multi.area.Value(), "a\nbc\n") {
		t.Error("Enter or typing at the limit")
	}
}

func TestMultilinePaste(t *testing.T) {
	m, _ := multiModel(t, "")
	m, _ = press(m, typed("E"), pasted("a\tb\x07"))
	if m.multi.area.Value() != "a    b" || !strings.Contains(m.status, "tab") || !strings.Contains(m.status, "control") {
		t.Errorf("%q %q", m.multi.area.Value(), m.status)
	}
	type clip string // like the textarea's own type
	next, _ := m.Update(multiPasteMsg{m.multi.id - 1, clip("old")})
	next, _ = next.Update(multiPasteMsg{m.multi.id, clip("\r\nnew")})
	if got := next.(model).multi.area.Value(); got != "a    b\nnew" {
		t.Errorf("clipboard: %q", got)
	}
	next, _ = m.Update(multiPasteMsg{m.multi.id, errors.New("no tool")})
	if !strings.Contains(next.(model).status, "no tool") {
		t.Error("clipboard error not shown")
	}
}

// checkFrame checks that every line has the full width and that the cursor's
// line is inside the visible part.
func checkFrame(t *testing.T, m model) {
	t.Helper()
	lines := strings.Split(m.View(), "\n")
	if len(lines) != m.height {
		t.Fatalf("%dx%d: %d lines", m.width, m.height, len(lines))
	}
	for i, l := range lines {
		if width(l) != m.width {
			t.Fatalf("%dx%d: line %d is %d wide: %q", m.width, m.height, i, width(l), l)
		}
	}
	d := m.viewMultiline()
	if w, h := lipgloss.Width(d), lipgloss.Height(d); w > m.width || h > m.height {
		t.Fatalf("dialog %dx%d on %dx%d", w, h, m.width, m.height)
	}
}

func TestMultilineResizeKeepsCursorVisible(t *testing.T) {
	m, _ := multiModel(t, strings.Repeat("some words that wrap in a narrow window\n", 300))
	m, _ = press(m, special(tea.KeyEnter), special(tea.KeyCtrlEnd), pasted(strings.Repeat("z\n", 200)+"MARK"))
	for _, s := range [][2]int{{80, 20}, {40, 10}, {200, 60}, {45, 12}, {110, 26}} {
		next, _ := m.Update(tea.WindowSizeMsg{Width: s[0], Height: s[1]})
		m = next.(model)
		checkFrame(t, m)
		if !strings.Contains(m.viewMultiline(), "MARK") {
			t.Errorf("%v: cursor not visible", s)
		}
	}
	for i := 0; i < 100; i++ {
		m, _ = press(m, special(tea.KeyPgUp))
	}
	if m.multi.area.Line() != 0 {
		t.Errorf("PgUp stops at line %d", m.multi.area.Line())
	}
}

// Random edits are compared with a simple reference, which would also show
// stale state from copying the model.
func TestMultilineRandomEdits(t *testing.T) {
	parts := []string{"a", " ", "漢", "👨‍👩‍👧", "❤️", "e\u0301", "\u2028", "\u3000", "word", "one two three four five six seven"}
	for seed := int64(0); seed < 20; seed++ {
		r := rand.New(rand.NewSource(seed))
		m, _ := multiModel(t, "x\ny")
		m.width, m.height = 40+r.Intn(30), 10+r.Intn(12)
		m, _ = press(m, special(tea.KeyEnter))
		ref, at := []rune("x\ny"), 0
		insert := func(s string) {
			ref = []rune(string(ref[:at]) + s + string(ref[at:]))
			at += len([]rune(s))
		}
		for i := 0; i < 120; i++ {
			old := m
			_ = old.View()
			switch r.Intn(10) {
			case 0:
				m, _ = press(m, special(tea.KeyEnter))
				insert("\n")
			case 1:
				m, _ = press(m, special(tea.KeyBackspace))
				if at > 0 {
					ref = append(ref[:at-1], ref[at:]...)
					at--
				}
			case 2:
				m, _ = press(m, special(tea.KeyLeft))
				at = maxInt(0, at-1)
			case 3:
				m, _ = press(m, special(tea.KeyRight))
				at = minInt(len(ref), at+1)
			case 4:
				s := parts[r.Intn(len(parts))] + "\n" + parts[r.Intn(len(parts))]
				m, _ = press(m, pasted(s))
				insert(s)
			case 5:
				m, _ = press(m, special(tea.KeyDelete))
				if at < len(ref) {
					ref = append(ref[:at], ref[at+1:]...)
				}
			default:
				s := parts[r.Intn(len(parts))]
				m, _ = press(m, typed(s))
				insert(s)
			}
			if got := m.multi.area.Value(); got != string(ref) {
				t.Fatalf("seed %d step %d:\n got %q\nwant %q", seed, i, got, string(ref))
			}
			checkFrame(t, m)
		}
	}
}

func TestMultilineSpeed(t *testing.T) {
	for name, val := range map[string]string{
		"5000 lines": strings.Repeat("the quick brown fox jumps over it\n", 4999),
		"1 MB":       strings.Repeat(strings.Repeat("lorem ip ", 13)+"\n", 9000),
		"1 MB line":  strings.Repeat("lorem ip ", 116000),
	} {
		m, db := multiModel(t, val)
		t0 := time.Now()
		m, _ = press(m, typed("E"))
		m.View()
		t1 := time.Now()
		m, _ = press(m, special(tea.KeyCtrlEnd))
		m.View()
		t2 := time.Now()
		m, _ = press(m, typed("X"))
		m.View()
		t3 := time.Now()
		m, _ = press(m, special(tea.KeyPgUp))
		m.View()
		t4 := time.Now()
		save(t, m)
		t.Logf("%s: open %v, end %v, key %v, page %v, save %v", name, t1.Sub(t0), t2.Sub(t1), t3.Sub(t2), t4.Sub(t3), time.Since(t4))
		if _, h := stored(t, db); h != hexOf(t, db, val+"X") {
			t.Errorf("%s: damaged", name)
		}
	}
}

// Alt+Left hangs in the textarea when no word is before the cursor.
func TestMultilineWordLeft(t *testing.T) {
	altLeft := tea.KeyMsg{Type: tea.KeyLeft, Alt: true}
	for text, want := range map[string]string{"": "X", "  ": "X  ", " \n\n ": "X \n\n ", " \nab ": " \nXab ", "a b": "a Xb"} {
		m, _ := multiModel(t, text)
		m, _ = press(m, typed("E"), special(tea.KeyCtrlEnd), altLeft, typed("X"))
		if got := m.multi.area.Value(); got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}
