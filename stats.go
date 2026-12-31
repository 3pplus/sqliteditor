package main

// Statistics (p): the size and shape of a table or an index, and the state of
// the whole database file. Nothing is changed, so it also works with
// --readonly.

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const (
	statsCountLimit = 3 * time.Second // counting rows reads the whole table
	statsSizeLimit  = 3 * time.Second // dbstat reads all pages of the table and its indexes
	tooLong         = "unknown; reading took too long"
)

// statLine is one line of the dialog. A line without a value is a heading.
type statLine struct{ Label, Value string }

type statsState struct {
	title string
	lines []statLine
	top   int // first visible line
}

type statsMsg struct {
	Ref   tableRef
	Lines []statLine
	Err   error
}

func (m model) handleStats(msg statsMsg) (tea.Model, tea.Cmd) {
	m.loading = false
	if msg.Err != nil {
		m.setStatus(stErr, "No statistics: "+msg.Err.Error())
		return m, nil
	}
	if m.dialog != dlgNone || m.filtering {
		return m, nil
	}
	title := "Statistics of " + msg.Ref.Display()
	if msg.Ref.Kind == kindView || msg.Ref.Kind == kindTrigger {
		title = "Statistics of the database" // they store no data
	}
	m.stats = statsState{title: title, lines: msg.Lines}
	m.setStatus(stInfo, "")
	m.dialog = dlgStats
	return m, nil
}

func fetchStats(db *sql.DB, ref tableRef) tea.Cmd {
	return func() tea.Msg {
		ctx := context.Background()
		var lines []statLine
		var err error
		switch ref.Kind {
		case kindIndex:
			lines, err = indexStats(ctx, db, ref)
		case kindView, kindTrigger:
			// They store no data; only the database part is shown.
		default:
			lines, err = tableStats(ctx, db, ref)
		}
		if err != nil {
			return statsMsg{Ref: ref, Err: err}
		}
		all, err := databaseStats(ctx, db)
		if err != nil {
			return statsMsg{Ref: ref, Err: err}
		}
		return statsMsg{Ref: ref, Lines: append(lines, all...)}
	}
}

// space is what dbstat knows about one table or index.
type space struct{ size, payload, unused int64 }

// readSpace reads one b-tree. With a name dbstat visits only the pages of it.
func readSpace(ctx context.Context, db *sql.DB, name string) (s space, err error) {
	err = db.QueryRowContext(ctx, `
		SELECT COALESCE(sum(pgsize), 0), COALESCE(sum(payload), 0), COALESCE(sum(unused), 0)
		FROM dbstat WHERE name = ? AND aggregate = TRUE`, name).Scan(&s.size, &s.payload, &s.unused)
	return s, err
}

func share(part, all int64) string {
	if all <= 0 {
		return formatSize(part)
	}
	return fmt.Sprintf("%s (%.0f%%)", formatSize(part), 100*float64(part)/float64(all))
}

func tableStats(ctx context.Context, db *sql.DB, ref tableRef) ([]statLine, error) {
	lines := []statLine{{"Table", ""}}
	one, cancel := context.WithTimeout(ctx, statsCountLimit)
	defer cancel()
	rows := int64(-1)
	count := tooLong
	switch err := db.QueryRowContext(one, "SELECT count(*) FROM "+qualified(ref)).Scan(&rows); {
	case err == nil:
		count = groupInt(rows)
	case one.Err() == nil:
		return nil, err
	default:
		rows = -1
	}
	lines = append(lines, statLine{"Rows", count})
	if ref.Kind == kindVirtual {
		return append(lines, statLine{"Size", "see its shadow tables, which hold the data"}), nil
	}

	names, err := tableIndexes(ctx, db, ref.Name)
	if err != nil {
		return nil, err
	}
	limited, cancelSizes := context.WithTimeout(ctx, statsSizeLimit)
	defer cancelSizes()
	s, err := readSpace(limited, db, ref.Name)
	switch {
	case err != nil && limited.Err() == nil:
		return nil, err
	case err != nil:
		lines = append(lines, statLine{"Table size", tooLong})
	default:
		average := "no rows"
		if rows > 0 {
			average = groupInt((s.payload+rows/2)/rows) + " bytes"
		} else if rows < 0 {
			average = "unknown; the rows were not counted"
		}
		lines = append(lines, statLine{"Table size", formatSize(s.size)},
			statLine{"Average row size", average}, statLine{"Unused space", share(s.unused, s.size)})
	}
	if len(names) == 0 {
		return append(lines, statLine{"Indexes", "none"}), nil
	}
	lines = append(lines, statLine{"Index sizes", ""})
	for _, name := range names {
		text := tooLong
		s, err := readSpace(limited, db, name)
		switch {
		case err == nil:
			text = formatSize(s.size)
		case limited.Err() == nil:
			return nil, err
		}
		lines = append(lines, statLine{name, text})
	}
	return lines, nil
}

// tableIndexes includes the indexes that SQLite made for UNIQUE and primary
// keys: they are not in the list on the left, but they use space.
func tableIndexes(ctx context.Context, db *sql.DB, table string) ([]string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT name FROM main.sqlite_schema
		WHERE type = 'index' AND tbl_name = ? COLLATE NOCASE ORDER BY name`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func indexStats(ctx context.Context, db *sql.DB, ref tableRef) ([]statLine, error) {
	var unique bool
	err := db.QueryRowContext(ctx, `SELECT "unique" FROM pragma_index_list(?, 'main') WHERE name = ? COLLATE NOCASE`,
		ref.Parent, ref.Name).Scan(&unique)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("%s no longer exists; press r in the table list", ref.Display())
	}
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT name, "desc" FROM pragma_index_xinfo(?, 'main') WHERE "key" = 1 ORDER BY seqno`, ref.Name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var name sql.NullString
		var desc bool
		if err := rows.Scan(&name, &desc); err != nil {
			return nil, err
		}
		col := name.String
		if !name.Valid {
			col = "(expression)"
		}
		if desc {
			col += " DESC"
		}
		cols = append(cols, col)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()

	limited, cancel := context.WithTimeout(ctx, statsSizeLimit)
	defer cancel()
	size, unused := tooLong, tooLong
	s, err := readSpace(limited, db, ref.Name)
	switch {
	case err == nil:
		size, unused = formatSize(s.size), share(s.unused, s.size)
	case limited.Err() == nil:
		return nil, err
	}
	return []statLine{{"Index", ""}, {"Table", ref.Parent}, {"Columns", strings.Join(cols, ", ")},
		{"Unique", map[bool]string{true: "yes", false: "no"}[unique]}, {"Size", size}, {"Unused space", unused}}, nil
}

func databaseStats(ctx context.Context, db *sql.DB) ([]statLine, error) {
	var pages, free, pageSize int64
	var journal, encoding string
	var analyzed bool
	err := db.QueryRowContext(ctx, `
		SELECT (SELECT page_count FROM pragma_page_count), (SELECT freelist_count FROM pragma_freelist_count),
		       (SELECT page_size FROM pragma_page_size), (SELECT journal_mode FROM pragma_journal_mode),
		       (SELECT encoding FROM pragma_encoding),
		       EXISTS (SELECT 1 FROM main.sqlite_schema WHERE name = 'sqlite_stat1')`).
		Scan(&pages, &free, &pageSize, &journal, &encoding, &analyzed)
	if err != nil {
		return nil, err
	}
	planner := "no (it improves query plans)"
	if analyzed {
		planner = "yes"
	}
	return []statLine{{"Database", ""}, {"File size", formatSize(pages * pageSize)},
		{"VACUUM would free", share(free*pageSize, pages*pageSize) + " or more"}, {"Page size", formatSize(pageSize)},
		{"Journal mode", journal}, {"Encoding", encoding}, {"ANALYZE was run", planner}}, nil
}

// ---------- dialog ----------

func (m model) statsRows() int { return maxInt(1, m.height-6) }

func (m model) updateStats(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := &m.stats
	page := m.statsRows()
	switch k.String() {
	case "esc", "q", "p", "enter":
		m.dialog = dlgNone
		return m, nil
	case "up", "k":
		s.top--
	case "down", "j":
		s.top++
	case "pgup":
		s.top -= page
	case "pgdown", " ":
		s.top += page
	case "home", "g":
		s.top = 0
	case "end", "G":
		s.top = len(s.lines)
	}
	s.top = clamp(s.top, 0, maxInt(0, len(s.lines)-page))
	return m, nil
}

func (m model) viewStats() string {
	s := m.stats
	w := m.dialogWidth(66)
	iw := w - 4
	labelW := 0
	for _, l := range s.lines {
		if l.Value != "" {
			labelW = maxInt(labelW, width(clean(l.Label))+2)
		}
	}
	labelW = minInt(labelW, iw/2)
	var body []string
	for _, l := range s.lines {
		if l.Value == "" {
			body = append(body, st.accent.Render(fit(clean(l.Label), iw)))
			continue
		}
		body = append(body, st.muted.Render(fit(clean(l.Label), labelW-1)+" ")+st.text.Render(fit(clean(l.Value), iw-labelW)))
	}
	hints := keyHints("esc", "close")
	if n := m.statsRows(); len(body) > n {
		top := clamp(s.top, 0, len(body)-n)
		body = body[top : top+n]
		hints = keyHints(gl.ArrowsUD, "scroll", "esc", "close")
	}
	return dialogBox(s.title, hints, body, w, st.dialogB)
}
