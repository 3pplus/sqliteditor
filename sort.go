package main

import tea "github.com/charmbracelet/bubbletea"

// sortOrder is the user's sort; the zero value is the default order.
type sortOrder struct {
	Column string // column name; empty = default order
	Desc   bool
}

// checked returns the sort if its column still exists, else the default
// order. Another program may have changed the table since the last load.
func (s sortOrder) checked(cols []colInfo) sortOrder {
	for _, c := range cols {
		if c.Name == s.Column {
			return s
		}
	}
	return sortOrder{}
}

// orderBy returns one ORDER BY term, or "" for the default order.
//
// The "t." prefix makes an unknown name an error; a bare "name" would
// silently become a string literal.
func (s sortOrder) orderBy() string {
	switch {
	case s.Column == "":
		return ""
	case s.Desc:
		return "t." + quote(s.Column) + " DESC"
	}
	return "t." + quote(s.Column)
}

// arrow is the header marker of a column, or "" if it is not sorted.
func (s sortOrder) arrow(column string) string {
	switch {
	case s.Column == "" || s.Column != column:
		return ""
	case s.Desc:
		return gl.Down
	}
	return gl.Up
}

// next is the order after pressing s on a column.
func (s sortOrder) next(column string) sortOrder {
	switch {
	case s.Column != column:
		return sortOrder{Column: column}
	case !s.Desc:
		return sortOrder{Column: column, Desc: true}
	}
	return sortOrder{}
}

// cycleSort loads the first page in the next order. The sort
// changes only when the rows arrive (tableLoadedMsg): sorting can take long
// or fail, and until then the screen shows the old rows.
func (m model) cycleSort() (tea.Model, tea.Cmd) {
	if len(m.cols) == 0 {
		return m, nil
	}
	return m.startLoad(loadTable(m.db, m.cur, 0, m.search, m.sort.next(m.cols[m.colCur].Name)))
}

// headerMarks is the text after a column name: "*" for the primary key and
// the sort arrow.
func (m model) headerMarks(c colInfo) string {
	marks := ""
	if contains(m.pk, c.Name) {
		marks = "*"
	}
	if a := m.sort.arrow(c.Name); a != "" {
		marks += " " + a
	}
	return marks
}

// headerLabel shortens the name, never the marks, to at most w cells.
func (m model) headerLabel(c colInfo, w int) string {
	name, marks := clean(c.Name), m.headerMarks(c)
	if room := w - width(marks); width(name) > room {
		name = fit(name, room)
	}
	return name + marks
}
